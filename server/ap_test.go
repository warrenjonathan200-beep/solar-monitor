package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/tls"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAPCloud(t *testing.T) {
	logins, mode := 0, "ok"
	h := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/token") {
			r.ParseForm()
			if len(r.Form.Get("key")) != 344 || len(r.Form.Get("username")) != 32 {
				t.Error("bad login form", r.Form)
			}
			if logins++; mode == "bad" {
				io.WriteString(w, `{"code":2005,"data":null}`)
				return
			}
			io.WriteString(w, `{"code":0,"data":{"access_token":"T","user_id":"U1"}}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer T" {
			t.Error("no token")
		}
		switch p := strings.TrimPrefix(r.URL.Path, "/aps-api-web/api/v2/"); {
		case mode == "expired":
			io.WriteString(w, `{"code":2006}`)
		case p == "user/ezUser/U1":
			io.WriteString(w, `{"code":0,"data":{"systemInfo":[{"system_id":"S1"}]}}`)
		case p == "device/ezInverter/inverterList/S1":
			io.WriteString(w, `{"code":0,"data":{"inverter":[{"inverter_dev_id":"M000TEST","type":"SEM"},{"inverter_dev_id":"E000TEST","type":"EZ1-LV"}]}}`)
		case strings.Contains(p, "statistic/E000TEST"):
			io.WriteString(w, `{"code":0,"data":{"todayEnergy":"0.21","lifetimeEnergy":3.4,"lastPower":"160"}}`)
		case strings.Contains(p, "realTime/M000TEST"):
			io.WriteString(w, `{"code":0,"data":{"p":"223.4","iE":7.78,"eE":"0"}}`)
		case strings.Contains(p, "status/E000TEST"):
			io.WriteString(w, `{"code":0,"data":{"httpServer":"1"}}`)
		case strings.Contains(p, "realTime/E000TEST") && mode == "off":
			io.WriteString(w, `{"code":1001}`)
		case strings.Contains(p, "realTime/E000TEST"):
			io.WriteString(w, `{"code":0,"data":{"power":"157","power1":157,"power2":"0"}}`)
		default:
			t.Error("unexpected", p)
		}
	}))
	defer h.Close()
	apHost, apHTTP = h.URL, h.Client()
	var s apSession
	if err := s.login("a@b.c", "pw"); err != nil {
		t.Fatal(err)
	}
	if err := s.find(); err != nil {
		t.Fatal(err)
	}
	if s.inverter != "E000TEST" || s.meter != "M000TEST" || !s.localModeOn() {
		t.Fatal(s)
	}
	r, err := s.read()
	if err != nil || r.W != 157 || r.Today != .21 || r.Life != 3.4 {
		t.Fatal(r, err)
	}
	mode = "off"
	if _, err = s.read(); err != errAPOffline {
		t.Fatal(err)
	}
	mode = "expired"
	if _, err = s.read(); err != errAPToken {
		t.Fatal(err)
	}
	mode = "bad"
	if err = s.login("a", "b"); err == nil {
		t.Fatal("accepted")
	}
	// totals never go backwards when the account lags the local readings
	a := newApp(t.TempDir())
	a.ez1Update(ez1Reading{P1: 100, E1: .3, T1: 3.5})
	a.apUpdate(apReading{W: 157, Today: .21, Life: 3.4})
	if a.day.EZ1Wh != 300 || *a.ez1.Watts != 157 {
		t.Fatal(a.day.EZ1Wh)
	}
	mode = "ok"
	a.cfg.APUser, a.cfg.APPassword = "a@b.c", "pw"
	a.restart()
	time.Sleep(time.Second)
	a.mu.Lock()
	if !a.ez1.OK {
		t.Error(a.ez1.Message)
	}
	if !a.grid.OK || *a.grid.Watts != 223.4 {
		t.Error("grid", a.grid)
	}
	a.mu.Unlock()
	close(a.stop)
	a.stop = nil
	// an untrusted certificate must be refused before anything is sent
	apHTTP = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{}}}
	n := logins
	if err := s.login("a", "b"); err == nil || logins != n {
		t.Fatal("sent credentials to an untrusted server")
	}
}

func TestAPAES(t *testing.T) {
	key, iv := strings.Repeat("ab", 16), "0123456789012345"
	b, _ := hex.DecodeString(apAES("exactly16bytes!!", key, iv))
	c, _ := aes.NewCipher([]byte(key))
	cipher.NewCBCDecrypter(c, []byte(iv)).CryptBlocks(b, b)
	if len(b) != 32 || string(b[:16]) != "exactly16bytes!!" || b[16] != 0 {
		t.Fatal(b)
	}
}

func TestGrid(t *testing.T) {
	a := newApp(t.TempDir())
	now := time.Date(2026, 12, 22, 23, 50, 0, 0, time.Local)
	a.now = func() time.Time { return now }
	a.day = a.loadDay("2026-12-22")
	a.gridUpdate(meterReading{W: 200, In: 7, Out: 0, Totals: true})
	a.gridUpdate(meterReading{W: 200, In: 7.5, Out: 0, Totals: true})
	a.gridUpdate(meterReading{W: 200, In: 0, Out: 0, Totals: true}) // glitch
	a.gridUpdate(meterReading{W: 200, In: 7.6, Out: 0, Totals: true})
	if d := a.day.GridIn - 600; d > .01 || d < -.01 {
		t.Fatal(a.day.GridIn)
	}
	now = now.Add(20 * time.Minute)
	a.gridUpdate(meterReading{W: -90, In: 7.7, Out: .01, Totals: true})
	if d := a.day.GridIn - 100; a.day.Date != "2026-12-23" || d > .01 || d < -.01 || a.exporting != 1 {
		t.Fatal(a.day, a.exporting)
	}
	a.gridUpdate(meterReading{W: -90, In: 7.7, Out: .02, Totals: true})
	if a.exporting != 2 {
		t.Fatal("no export warning")
	}
	now = now.Add(10 * time.Minute)
	a.tick()
	if a.grid.OK || a.exporting != 0 {
		t.Fatal("stale grid shown as live")
	}
	if h := a.history(); len(h) != 2 || h[0].In < 599 || !h[1].Grid {
		t.Fatal(h)
	}
}
