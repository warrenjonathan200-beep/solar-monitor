package main

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func un(s string) []byte { b, _ := hex.DecodeString(s); return b }

func TestDecode(t *testing.T) {
	v, ok := decodeEco(un(v1))
	if !ok || v[fPv] != 287.5 || math.Abs(v[fCmsSoc]-64.2) > .01 || v[fOutSum] != 41 {
		t.Fatal(v, ok)
	}
	v, _ = decodeEco(un(v2))
	if x, has := v[fPv]; !has || x != 0 {
		t.Fatal("explicit zero lost", v)
	}
	if hex.EncodeToString(ecoGetAll(123456789)) != v3 {
		t.Fatal("request differs from reference")
	}
	for _, s := range []string{"", "{}", `{"a":1}`, "\x0a\xff\xff\xff\xff\xff\xff\xff\xff\xff\x01"} {
		if _, ok := decodeEco([]byte(s)); ok {
			t.Fatal("accepted junk", s)
		}
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(un(v1))
	f.Fuzz(func(t *testing.T, b []byte) { decodeEco(b) })
}

func TestEcoEndToEnd(t *testing.T) {
	var broker net.Listener
	h := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/auth/login") {
			var b map[string]string
			json.NewDecoder(r.Body).Decode(&b)
			if b["password"] != "cHc=" {
				io.WriteString(w, `{"code":"2026","message":"Wrong password"}`)
				return
			}
			io.WriteString(w, `{"code":"0","message":"Success","data":{"token":"T","user":{"userId":1799999999999999999}}}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer T" {
			w.WriteHeader(401)
			return
		}
		_, p, _ := net.SplitHostPort(broker.Addr().String())
		io.WriteString(w, `{"message":"Success","data":{"url":"127.0.0.1","port":"`+p+`","certificateAccount":"u","certificatePassword":"p"}}`)
	}))
	defer h.Close()
	broker, _ = tls.Listen("tcp", "127.0.0.1:0", h.TLS)
	got := make(chan string, 9)
	go func() {
		c, err := broker.Accept()
		if err != nil {
			return
		}
		s := &mqttConn{c: c, r: bufio.NewReader(c)}
		s.read()
		s.send(0x20, []byte{0, 0})
		for {
			hd, b, err := s.read()
			if err != nil {
				return
			}
			switch hd >> 4 {
			case 8:
				got <- string(b)
				s.send(0x90, []byte{b[0], b[1], 1, 1})
			case 3:
				got <- string(b)
				s.publish("/app/1799999999999999999/D3TESTSERIAL01/thing/property/get_reply", un(v1))
			case 12:
				s.send(0xD0, nil)
			}
		}
	}()
	ecoHost = h.URL
	pool := x509.NewCertPool()
	pool.AddCert(h.Certificate())
	http.DefaultTransport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: pool}
	http.DefaultTransport.(*http.Transport).Proxy = nil
	ecoTLS = func(host string) *tls.Config { return &tls.Config{ServerName: host, RootCAs: pool} }
	if _, err := ecoLogin("e", "bad", "I"); err == nil || !strings.Contains(err.Error(), "Wrong password") {
		t.Fatal(err)
	}
	a := newApp(t.TempDir())
	a.cfg.EcoEmail, a.cfg.EcoPassword, a.cfg.EcoSerial = "e", "pw", "D3TESTSERIAL01"
	a.restart()
	for i := 0; i < 50; i++ {
		time.Sleep(100 * time.Millisecond)
		a.mu.Lock()
		ok := a.eco.OK
		a.mu.Unlock()
		if ok {
			break
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.eco.OK || *a.eco.Watts != 287.5 {
		t.Fatalf("%+v", a.eco)
	}
	if s := <-got; !strings.Contains(s, "/app/device/property/D3TESTSERIAL01") {
		t.Fatal(s)
	}
	close(a.stop)
	a.stop = nil
}

func TestEnergyAndDays(t *testing.T) {
	a := newApp(t.TempDir())
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.Local)
	a.now = func() time.Time { return now }
	a.day = a.loadDay("2026-12-22")
	a.ez1Update(ez1Reading{P1: 200, P2: 100, E1: .3, E2: .2, T1: 10, T2: 5})
	a.ecoUpdate(map[int]float64{fPv: 360})
	for i := 0; i < 180; i++ { // one hour, 20 s apart
		now = now.Add(20 * time.Second)
		a.ecoUpdate(map[int]float64{fCmsSoc: 50})
		a.tick()
	}
	if math.Abs(a.day.EcoWh-360) > .01 {
		t.Fatal(a.day.EcoWh)
	}
	// inverter rebooted: its daily counter reset, lifetime went on
	a.ez1Update(ez1Reading{E1: .01, T1: 10.4, T2: 5.1})
	if math.Abs(a.day.EZ1Wh-1000) > .01 {
		t.Fatal(a.day.EZ1Wh)
	}
	if len(a.day.Points) != 60 {
		t.Fatal(len(a.day.Points))
	}
	// a long silence must not be counted as sunshine
	now = now.Add(2 * time.Hour)
	a.tick()
	if a.eco.OK {
		t.Fatal("stale reading shown as live")
	}
	a.ecoUpdate(map[int]float64{fPv: 360})
	if math.Abs(a.day.EcoWh-360) > .01 {
		t.Fatal(a.day.EcoWh)
	}
	now = now.Add(24 * time.Hour)
	a.ez1Update(ez1Reading{E1: .1, T1: 10.5, T2: 5.1})
	h := a.history()
	if len(h) != 2 || math.Abs(h[0].EZ1-1000) > .01 || math.Abs(h[1].EZ1-100) > .01 {
		t.Fatal(h)
	}
}

func TestGuards(t *testing.T) {
	a := newApp(t.TempDir())
	h := a.routes(func() {})
	try := func(method, path, host, from, origin, body string) int {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Host, r.RemoteAddr = host, from
		r.Header.Set("Content-Type", "application/json")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for _, c := range []struct {
		m, p, h, f, o, b string
		want             int
	}{
		{"GET", "/api/status", "192.168.1.2:8377", "192.168.1.9:1", "", "", 200},
		{"GET", "/api/settings", "192.168.1.2:8377", "192.168.1.9:1", "", "", 403},
		{"POST", "/api/quit", "192.168.1.2:8377", "192.168.1.9:1", "", "", 403},
		{"GET", "/api/settings", "localhost:8377", "127.0.0.1:1", "", "", 200},
		{"GET", "/api/status", "evil.example:8377", "127.0.0.1:1", "", "", 403},
		{"POST", "/api/settings", "localhost:8377", "127.0.0.1:1", "http://evil.example", "{}", 403},
		{"POST", "/api/settings", "localhost:8377", "127.0.0.1:1", "http://localhost:8377", `{"ez1_ip":"8.8.8.8"}`, 400},
		{"POST", "/api/settings", "localhost:8377", "127.0.0.1:1", "", `{"eco_email":"x"}`, 400},
	} {
		if got := try(c.m, c.p, c.h, c.f, c.o, c.b); got != c.want {
			t.Errorf("%v got %d", c, got)
		}
	}
}
