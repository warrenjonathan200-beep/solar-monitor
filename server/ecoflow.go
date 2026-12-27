package main

// Reads an EcoFlow Delta 3 through the owner's EcoFlow account, the way the phone app does.
//
// Written from scratch in Go, using the sign-in steps, message topics, message layout and
// field numbers worked out by github.com/tolwi/hassio-ecoflow-cloud (Apache License 2.0).

import (
	"bufio"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ---------- protobuf wire format (only what we need) ----------

type field struct {
	num  int
	wire int
	val  uint64
	data []byte
}

func parseFields(b []byte) ([]field, error) {
	var out []field
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 || tag>>3 == 0 {
			return nil, errors.New("bad tag")
		}
		b = b[n:]
		f := field{num: int(tag >> 3), wire: int(tag & 7)}
		switch f.wire {
		case 0:
			v, n := binary.Uvarint(b)
			if n <= 0 {
				return nil, errors.New("bad varint")
			}
			f.val, b = v, b[n:]
		case 1:
			if len(b) < 8 {
				return nil, errors.New("short")
			}
			f.val, b = binary.LittleEndian.Uint64(b), b[8:]
		case 2:
			l, n := binary.Uvarint(b)
			if n <= 0 || l > uint64(len(b)-n) {
				return nil, errors.New("bad length")
			}
			f.data, b = b[n:n+int(l)], b[n+int(l):]
		case 5:
			if len(b) < 4 {
				return nil, errors.New("short")
			}
			f.val, b = uint64(binary.LittleEndian.Uint32(b)), b[4:]
		default:
			return nil, errors.New("bad wire type")
		}
		out = append(out, f)
	}
	return out, nil
}

// Field numbers in the Delta 3 family "display" report (cmd 254/21).
const (
	fInSum  = 3
	fOutSum = 4
	fAcIn   = 54
	fPv2    = 70
	fBmsSoc = 242
	fCmsSoc = 262
	fPv     = 361
)

// decodeEco returns the display values found in one MQTT payload, and whether
// the payload was a well-formed report from the power station at all.
func decodeEco(raw []byte) (map[int]float64, bool) {
	if d, err := base64.StdEncoding.Strict().DecodeString(string(raw)); err == nil && len(d) > 0 {
		raw = d
	}
	headers, err := parseFields(raw)
	if err != nil || len(headers) == 0 {
		return nil, false
	}
	out := map[int]float64{}
	valid := false
	for _, h := range headers {
		if h.num != 1 || h.wire != 2 {
			continue
		}
		hf, err := parseFields(h.data)
		if err != nil {
			continue
		}
		var pdata []byte
		var src, enc, fn, id, seq uint64
		for _, f := range hf {
			switch f.num {
			case 1:
				pdata = f.data
			case 2:
				src = f.val
			case 6:
				enc = f.val
			case 8:
				fn = f.val
			case 9:
				id = f.val
			case 14:
				seq = f.val
			}
		}
		if len(pdata) == 0 {
			continue
		}
		valid = true
		if fn != 254 || id != 21 {
			continue
		}
		if enc == 1 && src != 32 {
			p := make([]byte, len(pdata))
			for i := range pdata {
				p[i] = pdata[i] ^ byte(seq)
			}
			pdata = p
		}
		pf, err := parseFields(pdata)
		if err != nil {
			continue
		}
		for _, f := range pf {
			if f.wire != 5 {
				continue
			}
			switch f.num {
			case fInSum, fOutSum, fAcIn, fPv, fPv2, fBmsSoc, fCmsSoc:
				v := float64(math.Float32frombits(uint32(f.val)))
				if !math.IsNaN(v) && !math.IsInf(v, 0) && math.Abs(v) < 20000 {
					out[f.num] = v
				}
			}
		}
	}
	return out, valid
}

// ecoGetAll is the read-only "send me everything" request the phone app uses.
func ecoGetAll(seq uint32) []byte {
	var h []byte
	h = append(h, 2<<3, 32) // src
	h = append(h, 3<<3, 32) // dest
	h = append(h, 14<<3)
	h = binary.AppendUvarint(h, uint64(seq&0x7fffffff))
	h = binary.AppendUvarint(h, 23<<3|2)
	h = append(h, 7)
	h = append(h, "Android"...)
	return append([]byte{1<<3 | 2, byte(len(h))}, h...)
}

// ---------- minimal MQTT 3.1.1 client ----------

type mqttConn struct {
	c   net.Conn
	r   *bufio.Reader
	mu  sync.Mutex
	pid uint16
}

func mstr(s string) []byte {
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(s))), s...)
}

func (m *mqttConn) send(hdr byte, body []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := binary.AppendUvarint([]byte{hdr}, uint64(len(body))) // same encoding as MQTT lengths
	m.c.SetWriteDeadline(time.Now().Add(15 * time.Second))
	_, err := m.c.Write(append(p, body...))
	return err
}

func (m *mqttConn) read() (byte, []byte, error) {
	h, err := m.r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	l, err := binary.ReadUvarint(m.r)
	if err != nil {
		return 0, nil, err
	}
	if l > 4<<20 {
		return 0, nil, errors.New("oversized packet")
	}
	b := make([]byte, l)
	_, err = io.ReadFull(m.r, b)
	return h, b, err
}

var errMqttAuth = errors.New("EcoFlow refused the live data connection")

func mqttDial(addr, clientID, user, pass string, tc *tls.Config) (*mqttConn, error) {
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 15 * time.Second}, "tcp", addr, tc)
	if err != nil {
		return nil, err
	}
	m := &mqttConn{c: c, r: bufio.NewReader(c)}
	b := append(mstr("MQTT"), 4, 0xC2, 0, 30)
	b = append(b, mstr(clientID)...)
	b = append(b, mstr(user)...)
	b = append(b, mstr(pass)...)
	if err = m.send(0x10, b); err == nil {
		c.SetReadDeadline(time.Now().Add(15 * time.Second))
		var h byte
		var r []byte
		h, r, err = m.read()
		if err == nil && (h != 0x20 || len(r) != 2) {
			err = errors.New("unexpected reply from EcoFlow")
		} else if err == nil && r[1] != 0 {
			err = errMqttAuth
		}
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return m, nil
}

func (m *mqttConn) nextID() []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pid++
	if m.pid == 0 {
		m.pid = 1
	}
	return binary.BigEndian.AppendUint16(nil, m.pid)
}

func (m *mqttConn) subscribe(topics ...string) error {
	b := m.nextID()
	for _, t := range topics {
		b = append(append(b, mstr(t)...), 1)
	}
	return m.send(0x82, b)
}

func (m *mqttConn) publish(topic string, payload []byte) error {
	b := append(mstr(topic), m.nextID()...)
	return m.send(0x32, append(b, payload...))
}

// next returns the next published message; other packets are handled here.
func (m *mqttConn) next() (string, []byte, error) {
	for {
		m.c.SetReadDeadline(time.Now().Add(75 * time.Second))
		h, b, err := m.read()
		if err != nil {
			return "", nil, err
		}
		if h>>4 != 3 {
			continue
		}
		if len(b) < 2 {
			return "", nil, errors.New("bad publish")
		}
		n := int(binary.BigEndian.Uint16(b)) + 2
		qos := (h >> 1) & 3
		if len(b) < n || (qos > 0 && len(b) < n+2) {
			return "", nil, errors.New("bad publish")
		}
		topic, rest := string(b[2:n]), b[n:]
		if qos > 0 {
			if err := m.send(0x40, rest[:2]); err != nil {
				return "", nil, err
			}
			rest = rest[2:]
		}
		return topic, rest, nil
	}
}

// ---------- EcoFlow account ----------

type authError struct{ msg string }

func (e authError) Error() string { return e.msg }

var ecoHost = "https://api.ecoflow.com"
var ecoTLS = func(host string) *tls.Config { return &tls.Config{ServerName: host} }

type ecoSession struct{ addr, host, user, pass, clientID, userID string }

func ecoCall(req *http.Request) (map[string]any, string, error) {
	req.Header.Set("lang", "en_US")
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // drop the URL from what the user sees
		}
		return nil, "", fmt.Errorf("can't reach EcoFlow (%v)", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, "", fmt.Errorf("EcoFlow answered with error %d", resp.StatusCode)
	}
	var j struct {
		Code    any            `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	d := json.NewDecoder(io.LimitReader(resp.Body, 1<<20))
	d.UseNumber()
	if err := d.Decode(&j); err != nil {
		return nil, "", errors.New("EcoFlow sent a reply I couldn't read")
	}
	if !strings.EqualFold(j.Message, "success") {
		return nil, j.Message, nil
	}
	return j.Data, "", nil
}

func ecoLogin(email, password, install string) (*ecoSession, error) {
	body, _ := json.Marshal(map[string]string{
		"email": email, "password": base64.StdEncoding.EncodeToString([]byte(password)),
		"scene": "IOT_APP", "userType": "ECOFLOW",
	})
	req, _ := http.NewRequest("POST", ecoHost+"/auth/login", strings.NewReader(string(body)))
	d, bad, err := ecoCall(req)
	if err != nil {
		return nil, err
	}
	if bad != "" {
		return nil, authError{"EcoFlow didn't accept the sign-in: " + bad}
	}
	token := str(d["token"])
	u, _ := d["user"].(map[string]any)
	uid := str(u["userId"])
	if token == "" || uid == "" {
		return nil, errors.New("EcoFlow's sign-in reply was missing details")
	}
	req, _ = http.NewRequest("GET", ecoHost+"/iot-auth/app/certification?userId="+url.QueryEscape(uid), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	d, bad, err = ecoCall(req)
	if err != nil {
		return nil, err
	}
	if bad != "" {
		return nil, fmt.Errorf("EcoFlow wouldn't open live data: %s", bad)
	}
	s := &ecoSession{host: str(d["url"]), user: str(d["certificateAccount"]), pass: str(d["certificatePassword"]),
		userID: uid, clientID: "ANDROID_" + install + "_" + uid}
	if s.host == "" || s.user == "" {
		return nil, errors.New("EcoFlow's live data reply was missing details")
	}
	s.addr = net.JoinHostPort(s.host, str(d["port"]))
	return s, nil
}

func str(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func newInstallID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return strings.ToUpper(hex.EncodeToString(b))
}

// runEco keeps the EcoFlow connection alive until stop closes.
func (a *App) runEco(cfg Config, stop chan struct{}) {
	wait := 15 * time.Second
	var s *ecoSession
	fails := 0
	for {
		var err error
		if s == nil {
			a.ecoMsg("Signing in to EcoFlow…")
			s, err = ecoLogin(cfg.EcoEmail, cfg.EcoPassword, cfg.InstallID)
			var ae authError
			if errors.As(err, &ae) {
				select {
				case <-stop: // settings changed while signing in
					return
				default:
				}
				a.ecoMsg(ae.msg + ". Fix it in Settings.") // never hammer a rejected password
				return
			}
		}
		if err == nil {
			start := time.Now()
			err = a.ecoStream(s, cfg.EcoSerial, stop)
			if time.Since(start) > 2*time.Minute {
				wait, fails = 15*time.Second, 0
			}
			fails++
			if fails >= 3 {
				s, fails = nil, 0 // refresh the credentials
			}
		}
		select {
		case <-stop:
			return
		default:
		}
		a.ecoMsg(fmt.Sprintf("Lost the EcoFlow connection, retrying (%v)", err))
		select {
		case <-stop:
			return
		case <-time.After(wait):
		}
		if wait *= 2; wait > 5*time.Minute {
			wait = 5 * time.Minute
		}
	}
}

func (a *App) ecoStream(s *ecoSession, sn string, stop chan struct{}) error {
	m, err := mqttDial(s.addr, s.clientID, s.user, s.pass, ecoTLS(s.host))
	if err != nil {
		return err
	}
	done := make(chan struct{})
	defer close(done)
	defer m.c.Close()
	base := "/app/" + s.userID + "/" + sn + "/thing/property/"
	if err := m.subscribe("/app/device/property/"+sn, base+"get_reply"); err != nil {
		return err
	}
	a.ecoMsg("Connected to EcoFlow, waiting for the Delta 3 to answer…")
	go func() {
		start := time.Now()
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			if m.publish(base+"get", ecoGetAll(uint32(time.Now().UnixMilli()))) != nil || m.send(0xC0, nil) != nil {
				m.c.Close()
				return
			}
			if time.Since(start) > 70*time.Second {
				a.ecoQuiet("No answer from the Delta 3. Check that it's switched on and on Wi-Fi, and that the serial number is right.")
			}
			select {
			case <-stop:
				m.c.Close()
				return
			case <-done:
				return
			case <-t.C:
			}
		}
	}()
	for {
		_, p, err := m.next()
		if err != nil {
			return err
		}
		if v, ok := decodeEco(p); ok {
			a.ecoUpdate(v)
		}
	}
}
