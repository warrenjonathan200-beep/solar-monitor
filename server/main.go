package main

import (
	_ "embed"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const port = "8377"

//go:embed index.html
var page []byte

//go:embed icon.png
var icon []byte

func lanIP() string {
	c, err := net.Dial("udp4", "192.0.2.1:9") // picks the outgoing address; sends nothing
	if err != nil {
		return ""
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}

func isLocal(r *http.Request) bool {
	h, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// guard blocks other websites from reaching the program through the browser.
func guard(next http.Handler) http.Handler {
	name, _ := os.Hostname()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Host
		if x, _, err := net.SplitHostPort(h); err == nil {
			h = x
		}
		h = strings.ToLower(strings.Trim(h, "[]"))
		if net.ParseIP(h) == nil && h != "localhost" && h != strings.ToLower(name) && h != strings.ToLower(name)+".local" {
			http.Error(w, "unknown host", 403)
			return
		}
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
			http.Error(w, "wrong origin", 403)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

var serialRe = regexp.MustCompile(`^[A-Z0-9]{10,24}$`)

func (a *App) routes(quit func()) http.Handler {
	mux := http.NewServeMux()
	pcOnly := func(method string, f http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !isLocal(r) {
				http.Error(w, "Settings can only be changed on the PC running Solar Monitor.", 403)
				return
			}
			if r.Method != method || (method == "POST" && r.Header.Get("Content-Type") != "application/json") {
				http.Error(w, "bad request", 400)
				return
			}
			f(w, r)
		}
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
	})
	mux.HandleFunc("GET /icon.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(icon)
	})
	mux.HandleFunc("GET /manifest.json", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"name": "Solar Monitor", "short_name": "Solar", "start_url": "/", "display": "standalone",
			"background_color": "#0b0b0b", "theme_color": "#0b0b0b",
			"icons": []any{map[string]string{"src": "/icon.png", "sizes": "256x256", "type": "image/png"}}})
	})
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.roll()
		val := func(k int) *float64 {
			if v, ok := a.ecoVals[k]; ok && a.eco.OK {
				return &v
			}
			return nil
		}
		soc := val(fCmsSoc)
		if soc == nil {
			soc = val(fBmsSoc)
		}
		reply(w, map[string]any{
			"app": "solar-monitor", "pc": isLocal(r), "date": a.day.Date,
			"ez1": a.ez1, "eco": a.eco, "ez1_wh": a.day.EZ1Wh, "eco_wh": a.day.EcoWh,
			"p1": a.p1, "p2": a.p2, "life_kwh": a.day.EZ1Life,
			"grid": a.grid, "grid_in_wh": a.day.GridIn, "grid_out_wh": a.day.GridOut, "exporting": a.exporting >= 2,
			"soc": soc, "eco_out": val(fOutSum), "eco_acin": val(fAcIn),
		})
	})
	mux.HandleFunc("GET /api/today", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.roll()
		reply(w, a.day.Points)
	})
	mux.HandleFunc("GET /api/history", func(w http.ResponseWriter, r *http.Request) { reply(w, a.history()) })
	mux.HandleFunc("GET /solar-history.csv", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", `attachment; filename="solar-history.csv"`)
		c := csv.NewWriter(w)
		c.Write([]string{"date", "ez1_kwh", "delta3_kwh", "total_kwh", "grid_bought_kwh", "grid_sent_kwh"})
		for _, d := range a.history() {
			in, out := "", ""
			if d.Grid {
				in, out = fmt.Sprintf("%.3f", d.In/1000), fmt.Sprintf("%.3f", d.Out/1000)
			}
			c.Write([]string{d.Date, fmt.Sprintf("%.3f", d.EZ1/1000), fmt.Sprintf("%.3f", d.Eco/1000), fmt.Sprintf("%.3f", (d.EZ1+d.Eco)/1000), in, out})
		}
		c.Flush()
	})
	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			pcOnly("POST", a.saveSettings)(w, r)
			return
		}
		pcOnly("GET", func(w http.ResponseWriter, r *http.Request) {
			a.mu.Lock()
			defer a.mu.Unlock()
			phone := ""
			if ip := lanIP(); ip != "" {
				phone = "http://" + ip + ":" + port
			}
			reply(w, map[string]any{"version": "1.2", "ap_user": a.cfg.APUser, "has_ap_password": a.cfg.APPassword != "", "ez1_ip": a.cfg.EZ1IP, "eco_email": a.cfg.EcoEmail, "eco_serial": a.cfg.EcoSerial,
				"has_password": a.cfg.EcoPassword != "", "autostart": autostartOn(), "phone": phone})
		})(w, r)
	})
	mux.HandleFunc("/api/scan", pcOnly("POST", func(w http.ResponseWriter, r *http.Request) { reply(w, ez1Scan()) }))
	mux.HandleFunc("/api/quit", pcOnly("POST", func(w http.ResponseWriter, r *http.Request) {
		reply(w, true)
		go func() { time.Sleep(300 * time.Millisecond); quit() }()
	}))
	return guard(mux)
}

func (a *App) saveSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		EZ1IP     string `json:"ez1_ip"`
		APUser    string `json:"ap_user"`
		APPass    string `json:"ap_password"`
		Email     string `json:"eco_email"`
		Password  string `json:"eco_password"`
		Serial    string `json:"eco_serial"`
		Autostart bool   `json:"autostart"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&in) != nil {
		http.Error(w, "Couldn't read those settings.", 400)
		return
	}
	in.EZ1IP, in.Email, in.APUser = strings.TrimSpace(in.EZ1IP), strings.TrimSpace(in.Email), strings.TrimSpace(in.APUser)
	in.Serial = strings.ToUpper(strings.ReplaceAll(in.Serial, " ", ""))
	if ip := net.ParseIP(in.EZ1IP); in.EZ1IP != "" && (ip == nil || ip.To4() == nil || !(ip.IsPrivate() || ip.IsLoopback())) {
		http.Error(w, "The EZ1 address should look like 192.168.1.25.", 400)
		return
	}
	if in.Serial != "" && !serialRe.MatchString(in.Serial) {
		http.Error(w, "That serial number doesn't look right. It's letters and numbers only.", 400)
		return
	}
	a.mu.Lock()
	havePw := in.Password != "" || (a.cfg.EcoPassword != "" && in.Email == a.cfg.EcoEmail)
	if (in.Email != "" || in.Serial != "" || in.Password != "") && !(in.Email != "" && in.Serial != "" && havePw) {
		a.mu.Unlock()
		http.Error(w, "EcoFlow needs all three: email, password and serial number.", 400)
		return
	}
	if (in.APUser != "" && in.APPass == "" && (a.cfg.APPassword == "" || in.APUser != a.cfg.APUser)) || (in.APUser == "" && in.APPass != "") {
		a.mu.Unlock()
		http.Error(w, "APsystems needs both the account name and the password.", 400)
		return
	}
	if in.APUser == "" {
		a.cfg.APPassword = ""
	} else if in.APPass != "" {
		a.cfg.APPassword = in.APPass
	}
	a.cfg.APUser = in.APUser
	if in.EZ1IP != a.cfg.EZ1IP {
		a.cfg.EZ1IP, a.cfg.EZ1ID = in.EZ1IP, ""
	}
	if in.Email == "" {
		a.cfg.EcoPassword = ""
	} else if in.Password != "" {
		a.cfg.EcoPassword = in.Password
	}
	a.cfg.EcoEmail, a.cfg.EcoSerial = in.Email, in.Serial
	err := a.saveConfig()
	a.mu.Unlock()
	if err == nil {
		err = setAutostart(in.Autostart)
	}
	a.restart()
	if err != nil {
		http.Error(w, "Saved for now, but Windows blocked part of it: "+err.Error(), 500)
		return
	}
	reply(w, true)
}

func main() {
	background := len(os.Args) > 1 && os.Args[1] == "--background"
	home := "http://localhost:" + port
	ln, err := net.Listen("tcp", ":"+port)
	if err != nil {
		// Already running: just show the window.
		c := http.Client{Timeout: 3 * time.Second}
		if resp, e := c.Get(home + "/api/status"); e == nil {
			defer resp.Body.Close()
			var j struct{ App string }
			if json.NewDecoder(resp.Body).Decode(&j) == nil && j.App == "solar-monitor" {
				if !background {
					openWindow(home)
				}
				return
			}
		}
		alert("Solar Monitor couldn't start because another program is using port " + port + ".")
		return
	}
	base, err := os.UserConfigDir()
	if err != nil {
		alert("Solar Monitor couldn't find a place to save its data.")
		return
	}
	a := newApp(filepath.Join(base, "SolarMonitor"))
	if autostartOn() {
		setAutostart(true) // keeps the path right if the program was moved
	}
	a.restart()
	go func() {
		for range time.Tick(5 * time.Second) {
			a.tick()
		}
	}()
	if !background {
		go openWindow(home)
	}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second}
	srv.Handler = a.routes(func() { a.flush(); os.Exit(0) })
	if err := srv.Serve(ln); err != nil {
		alert("Solar Monitor stopped: " + err.Error())
	}
}
