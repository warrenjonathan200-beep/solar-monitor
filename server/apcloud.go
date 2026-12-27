package main

// Reads the EZ1 through the owner's APsystems account, the way the AP EasyPower
// app does, so the inverter can stay in cloud mode and keep its export limit.
// Read-only: nothing here changes a setting.
//
// Protocol details from github.com/Meyblaubaer/apsystems-easypower-ha
// (MIT License, Copyright (c) 2025 Sven Meyhöfer) and, for the meter,
// github.com/msterrek/solar-dashboard (MIT License, Copyright (c) 2026 msterrek).

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const apKey = "MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAgdwBhVodMQ84lYZhDSGOUDQAks+NMa7WQ83mR1OyHiIWtZ1wWAh4H7fclkdNS3lWCmDH9ldF7Kf6JlEvZTc0Textv+YMLXO2gdDIoBvg7vlhY4HxOjXUIFQ+s7cWRrmEIgVVnTBLZU1GMC8zld7WH9v9EYCAqK7rvGJP0STZ/g6BP8RGJKhdpY6b+ndMXRUBYwkqy8m1SDJHm1FeHSLQWTaWbP5pz1yrGkkwvx+pib6wli+WE70/uPHp0zXZK5iUwmRQfOkTjDOGJyEE1dqkfHDTqne5ED81M4fCIEFYhyvnr1rifVJKHCDRGYQpJ0CiffjjH1ZOGSIN4JPG1EEIjQIDAQAB"

var apHost = "https://app.api.apsystemsema.com:9223"
var apHTTP = &http.Client{Timeout: 25 * time.Second}

const (
	apAppID     = "4029817264d4821d0164d4821dd80015"
	apAppSecret = "EZAd2023"
)

var errAPOffline = errors.New("offline")

type apSession struct{ token, user, inverter, meter string }

func apRSA(s string) (string, error) {
	der, err := base64.StdEncoding.DecodeString(apKey)
	if err != nil {
		return "", err
	}
	k, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return "", err
	}
	out, err := rsa.EncryptPKCS1v15(rand.Reader, k.(*rsa.PublicKey), []byte(s))
	return base64.StdEncoding.EncodeToString(out), err
}

func apAES(s, key, iv string) string {
	b := append([]byte(s), bytes.Repeat([]byte{0}, 16-len(s)%16)...)
	c, _ := aes.NewCipher([]byte(key)) // key is always 32 bytes
	cipher.NewCBCEncrypter(c, []byte(iv)).CryptBlocks(b, b)
	return hex.EncodeToString(b)
}

func apCall(req *http.Request) (int, json.RawMessage, error) {
	req.Header.Set("Accept-Language", "en")
	resp, err := apHTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, nil, fmt.Errorf("can't reach APsystems (%v)", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, nil, fmt.Errorf("APsystems answered with error %d", resp.StatusCode)
	}
	var j struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&j) != nil || j.Code == nil {
		return 0, nil, errors.New("APsystems sent a reply I couldn't read")
	}
	return *j.Code, j.Data, nil
}

func (s *apSession) login(user, pass string) error {
	kb := make([]byte, 16)
	rand.Read(kb)
	key := hex.EncodeToString(kb)
	n, _ := rand.Int(rand.Reader, big.NewInt(1e16))
	iv := fmt.Sprintf("%016d", n)
	ek, err := apRSA(key)
	if err != nil {
		return err
	}
	ev, err := apRSA(iv)
	if err != nil {
		return err
	}
	f := url.Values{"app_id": {apAppID}, "app_secret": {apAppSecret}, "key": {ek}, "version": {ev},
		"username": {apAES(user, key, iv)}, "password": {apAES(pass, key, iv)}}
	req, _ := http.NewRequest("POST", apHost+"/api/token/generateToken/user/loginEncrypt", strings.NewReader(f.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	code, data, err := apCall(req)
	if err != nil {
		return err
	}
	if code != 0 {
		return authError{fmt.Sprintf("APsystems didn't accept the sign-in (code %d)", code)}
	}
	var d map[string]any
	json.Unmarshal(data, &d)
	s.token, s.user = str(d["access_token"]), str(d["user_id"])
	if s.token == "" || s.user == "" {
		return errors.New("APsystems' sign-in reply was missing details")
	}
	return nil
}

var errAPToken = errors.New("sign-in expired")

func (s *apSession) get(path string, out any) error {
	req, _ := http.NewRequest("GET", apHost+"/aps-api-web/api/v2/"+path, nil)
	req.Header.Set("Authorization", "Bearer "+s.token)
	code, data, err := apCall(req)
	if err != nil {
		return err
	}
	switch code {
	case 0:
		if json.Unmarshal(data, out) != nil {
			return errors.New("APsystems sent a reply I couldn't read")
		}
		return nil
	case 1001:
		return errAPOffline
	case 2006, 3000, 3001, 3002, 3003, 3004, 5000:
		return errAPToken
	}
	return fmt.Errorf("APsystems answered with code %d", code)
}

func (s *apSession) find() error {
	var u struct {
		Sys json.RawMessage `json:"systemInfo"`
	}
	if err := s.get("user/ezUser/"+url.PathEscape(s.user), &u); err != nil {
		return err
	}
	var list []map[string]any
	if json.Unmarshal(u.Sys, &list) != nil {
		var one map[string]any
		if json.Unmarshal(u.Sys, &one) == nil {
			list = []map[string]any{one}
		}
	}
	for _, sys := range list {
		id := str(sys["system_id"])
		if id == "" {
			continue
		}
		var l struct {
			Inv []map[string]any `json:"inverter"`
		}
		if err := s.get("device/ezInverter/inverterList/"+url.PathEscape(id), &l); err != nil {
			return err
		}
		for _, i := range l.Inv {
			d := str(i["inverter_dev_id"])
			isMeter := strings.EqualFold(str(i["type"]), "SEM") || strings.HasPrefix(d, "M")
			if isMeter && s.meter == "" {
				s.meter = d
			} else if !isMeter && s.inverter == "" {
				s.inverter = d
			}
		}
		if s.inverter != "" {
			return nil
		}
		s.meter = ""
	}
	return errors.New("no EZ1 found in that APsystems account")
}

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil && f == f
	}
	return 0, false
}

type apReading struct{ W, P1, P2, Today, Life float64 }

func (s *apSession) read() (r apReading, err error) {
	id := url.PathEscape(s.inverter)
	var st, rt map[string]any
	if err = s.get("data/device/ezInverter/statistic/"+id, &st); err != nil {
		return
	}
	if err = s.get("data/device/ezInverter/realTime/"+id, &rt); err != nil {
		return
	}
	var ok bool
	r.P1, _ = num(rt["power1"])
	r.P2, _ = num(rt["power2"])
	if r.W, ok = num(rt["power"]); !ok {
		return r, errors.New("APsystems sent no live power reading")
	}
	r.Today, _ = num(st["todayEnergy"])
	r.Life, _ = num(st["lifetimeEnergy"])
	return
}

type meterReading struct {
	W       float64 // positive = buying from the grid
	In, Out float64 // lifetime kWh
	Totals  bool
}

func (s *apSession) readMeter() (r meterReading, err error) {
	var m map[string]any
	if err = s.get("data/device/ezInverter/realTime/"+url.PathEscape(s.meter), &m); err != nil {
		return
	}
	var ok, ok2 bool
	if r.W, ok = num(m["p"]); !ok {
		return r, errors.New("the meter sent no live reading")
	}
	r.In, ok = num(m["iE"])
	r.Out, ok2 = num(m["eE"])
	r.Totals = ok && ok2
	return
}

// localModeOn reports whether the inverter says it is in Local Mode.
func (s *apSession) localModeOn() bool {
	var m map[string]any
	if s.get("data/device/ezInverter/status/"+url.PathEscape(s.inverter), &m) != nil {
		return false
	}
	v, ok := num(m["httpServer"])
	return ok && v == 1
}

func (a *App) runAP(cfg Config, stop chan struct{}) {
	var s apSession
	stopped := func() bool {
		select {
		case <-stop:
			return true
		default:
			return false
		}
	}
	for {
		wait := time.Minute
		var err error
		if s.token == "" {
			err = s.login(cfg.APUser, cfg.APPassword)
		}
		if err == nil && s.inverter == "" {
			err = s.find()
		}
		if err == nil {
			var r apReading
			r, err = s.read()
			if stopped() {
				return
			}
			if err == nil {
				a.apUpdate(r)
			} else if errors.Is(err, errAPOffline) {
				msg := "APsystems says the EZ1 is offline. That's normal after dark."
				if s.localModeOn() {
					msg = "Local Mode is on, so zero export isn't working. Turn it off in AP EasyPower."
				}
				a.ez1Down(msg)
				err = nil
			}
		}
		if err == nil && s.meter != "" { // the meter keeps reading after dark
			m, merr := s.readMeter()
			if stopped() {
				return
			}
			switch {
			case merr == nil:
				a.gridUpdate(m)
			case errors.Is(merr, errAPToken):
				err = merr
			case errors.Is(merr, errAPOffline):
				a.gridDown("APsystems says the meter is offline.")
			default:
				a.gridDown("Couldn't read the meter, retrying: " + merr.Error())
			}
		}
		if stopped() {
			return
		}
		var ae authError
		switch {
		case err == nil:
		case errors.Is(err, errAPToken):
			s.token = ""
		case errors.As(err, &ae):
			a.ez1Down(ae.msg + ". Check the name and password in Settings.")
			wait = 30 * time.Minute // never hammer a rejected password
		default:
			a.ez1Down("Couldn't read the EZ1, retrying: " + err.Error())
			wait = 3 * time.Minute
		}
		select {
		case <-stop:
			return
		case <-time.After(wait):
		}
	}
}

func (a *App) gridDown(msg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.grid.Configured, a.grid.OK, a.grid.Watts, a.grid.Message = true, false, nil, msg
	a.exporting = 0
}

func (a *App) gridUpdate(r meterReading) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.roll()
	w := r.W
	a.grid = source{Configured: true, OK: true, Watts: &w, seen: a.now()}
	a.aGr.add(w)
	if w < -20 { // a few watts either way is meter noise
		a.exporting++
	} else {
		a.exporting = 0
	}
	if !r.Totals {
		return
	}
	d := &a.day
	if d.HasGrid { // counters only ever go up; ignore a glitch that says otherwise
		d.GridIn += max(0, r.In-d.LastIn) * 1000
		d.GridOut += max(0, r.Out-d.LastOut) * 1000
	}
	if !d.HasGrid || r.In > d.LastIn {
		d.LastIn = r.In
	}
	if !d.HasGrid || r.Out > d.LastOut {
		d.LastOut = r.Out
	}
	d.HasGrid = true
}

func (a *App) apUpdate(r apReading) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.roll()
	w := r.W
	a.p1, a.p2 = r.P1, r.P2
	a.ez1.OK, a.ez1.Watts, a.ez1.Message, a.ez1.seen = true, &w, "", a.now()
	a.aEZ.add(w)
	// The account can lag or miss time spent in Local Mode, so totals never go down.
	a.day.EZ1Wh = max(a.day.EZ1Wh, r.Today*1000)
	a.day.EZ1Life = max(a.day.EZ1Life, r.Life)
}
