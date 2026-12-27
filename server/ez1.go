package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// The EZ1's Local Mode API is documented at
// github.com/SonnenladenGmbH/APsystems-EZ1-API (MIT License, Copyright (c) 2023 Sonnenladen GmbH).
var ez1Port = "8050"

type ez1Reading struct {
	P1, P2, E1, E2, T1, T2 float64
	ID                     string
}

var ez1HTTP = &http.Client{Timeout: 6 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}

func ez1Get(c *http.Client, ip, path string, out any) (string, error) {
	resp, err := c.Get("http://" + net.JoinHostPort(ip, ez1Port) + "/" + path)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var j struct {
		Data     json.RawMessage `json:"data"`
		Message  string          `json:"message"`
		DeviceID string          `json:"deviceId"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&j); err != nil {
		return "", err
	}
	if j.Message != "SUCCESS" || j.DeviceID == "" {
		return "", errors.New("the inverter reported a failure")
	}
	return j.DeviceID, json.Unmarshal(j.Data, out)
}

func ez1Read(ip string) (r ez1Reading, err error) {
	var d struct{ P1, P2, E1, E2, Te1, Te2 *float64 }
	r.ID, err = ez1Get(ez1HTTP, ip, "getOutputData", &d)
	if err != nil {
		return
	}
	for _, p := range []*float64{d.P1, d.P2, d.E1, d.E2, d.Te1, d.Te2} {
		if p == nil || *p < 0 {
			return r, errors.New("the inverter's reply was incomplete")
		}
	}
	r.P1, r.P2, r.E1, r.E2, r.T1, r.T2 = *d.P1, *d.P2, *d.E1, *d.E2, *d.Te1, *d.Te2
	return
}

type found struct {
	IP string `json:"ip"`
	ID string `json:"id"`
}

// ez1Scan looks for an EZ1 on this PC's own network (up to a /22, which some mesh routers use).
func ez1Scan() []found {
	ips := map[string]bool{}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		as, _ := i.Addrs()
		for _, a := range as {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil || !n.IP.IsPrivate() {
				continue
			}
			mask := n.Mask
			if ones, _ := mask.Size(); ones < 22 {
				mask = net.CIDRMask(22, 32)
			}
			ip := n.IP.To4().Mask(mask)
			for nn := (&net.IPNet{IP: ip, Mask: mask}); nn.Contains(ip); {
				ips[ip.String()] = true
				next := net.IPv4(ip[0], ip[1], ip[2], ip[3]).To4()
				for k := 3; k >= 0; k-- {
					next[k]++
					if next[k] != 0 {
						break
					}
				}
				ip = next
			}
		}
	}
	return ez1Probe(ips)
}

func ez1Probe(ips map[string]bool) []found {
	var mu sync.Mutex
	var wg sync.WaitGroup
	out := []found{}
	sem := make(chan struct{}, 128)
	for ip := range ips {
		wg.Add(1)
		sem <- struct{}{}
		go func(ip string) {
			defer func() { <-sem; wg.Done() }()
			c, err := net.DialTimeout("tcp", net.JoinHostPort(ip, ez1Port), 900*time.Millisecond)
			if err != nil {
				return
			}
			c.Close()
			var d struct{}
			if id, err := ez1Get(ez1HTTP, ip, "getDeviceInfo", &d); err == nil {
				mu.Lock()
				out = append(out, found{ip, id})
				mu.Unlock()
			}
		}(ip)
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out
}

func (a *App) runEZ1(cfg Config, stop chan struct{}) {
	ip, fails := cfg.EZ1IP, 0
	lastScan := time.Now()
	for {
		r, err := ez1Read(ip)
		select {
		case <-stop:
			return
		default:
		}
		if err == nil {
			fails = 0
			a.ez1Update(r)
			if cfg.EZ1ID != r.ID || cfg.EZ1IP != ip {
				cfg.EZ1ID, cfg.EZ1IP = r.ID, ip
				a.rememberEZ1(ip, r.ID)
			}
		} else {
			fails++
			if fails >= 3 {
				msg := "Can't reach the EZ1. That's normal after dark, because it runs off the panels."
				if strings.Contains(err.Error(), "refused") {
					msg = fmt.Sprintf("Something answers at %s but not as an EZ1. Check that Local Mode is on and set to Continuous.", ip)
				}
				a.ez1Down(msg)
			}
			// The router may have given it a new address: look for the same inverter.
			if fails >= 6 && cfg.EZ1ID != "" && time.Since(lastScan) > 15*time.Minute {
				lastScan = time.Now()
				for _, f := range ez1Scan() {
					if f.ID == cfg.EZ1ID {
						ip = f.IP
					}
				}
			}
		}
		select {
		case <-stop:
			return
		case <-time.After(10 * time.Second):
		}
	}
}
