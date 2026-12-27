package main

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"
)

type Config struct {
	EZ1IP       string `json:"ez1_ip"`
	EZ1ID       string `json:"ez1_id"`
	APUser      string `json:"ap_user"` // set = read the EZ1 through the APsystems account
	APSecret    string `json:"ap_secret"`
	APPassword  string `json:"-"`
	EcoEmail    string `json:"eco_email"`
	EcoSerial   string `json:"eco_serial"`
	EcoSecret   string `json:"eco_secret"` // encrypted by Windows for this user
	EcoPassword string `json:"-"`
	InstallID   string `json:"install_id"`
}

// Day is one day's record. Points are [minute of day, EZ1 W, EcoFlow W, grid W]; null = no
// reading. Days saved before version 1.2 have no grid column.
type Day struct {
	Date    string       `json:"date"`
	EZ1Wh   float64      `json:"ez1_wh"`
	EcoWh   float64      `json:"eco_wh"`
	EZ1Life float64      `json:"ez1_life"` // last lifetime counter seen, kWh
	GridIn  float64      `json:"grid_in_wh"`
	GridOut float64      `json:"grid_out_wh"`
	LastIn  float64      `json:"last_in"` // meter counters last seen, kWh
	LastOut float64      `json:"last_out"`
	HasGrid bool         `json:"has_grid"`
	Points  [][]*float64 `json:"points"`
}

type source struct {
	Configured bool     `json:"configured"`
	OK         bool     `json:"ok"`
	Watts      *float64 `json:"watts"`
	Message    string   `json:"message"`
	seen       time.Time
}

type avg struct{ sum, n float64 }

func (v *avg) add(x float64) { v.sum += x; v.n++ }
func (v *avg) take() *float64 {
	if v.n == 0 {
		return nil
	}
	r := math.Round(v.sum/v.n*10) / 10
	*v = avg{}
	return &r
}

type App struct {
	mu        sync.Mutex
	dir       string
	cfg       Config
	stop      chan struct{}
	ez1, eco  source
	grid      source
	exporting int // readings in a row that showed power going out
	aGr       avg
	p1, p2    float64
	ecoVals   map[int]float64
	day       Day
	aEZ, aEc  avg
	minute    int
	lastEco   time.Time
	now       func() time.Time
}

const freshFor = 90 * time.Second

func newApp(dir string) *App {
	a := &App{dir: dir, now: time.Now, minute: -1, ecoVals: map[int]float64{}}
	os.MkdirAll(filepath.Join(dir, "days"), 0o700)
	if b, err := os.ReadFile(filepath.Join(dir, "settings.json")); err == nil {
		json.Unmarshal(b, &a.cfg)
		a.cfg.EcoPassword = unprotect(a.cfg.EcoSecret)
		a.cfg.APPassword = unprotect(a.cfg.APSecret)
	}
	if a.cfg.InstallID == "" {
		a.cfg.InstallID = newInstallID()
	}
	a.day = a.loadDay(a.now().Format("2006-01-02"))
	return a
}

func writeFile(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err = os.WriteFile(path+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func (a *App) saveConfig() error {
	a.cfg.EcoSecret = protect(a.cfg.EcoPassword)
	a.cfg.APSecret = protect(a.cfg.APPassword)
	if (a.cfg.EcoPassword != "" && a.cfg.EcoSecret == "") || (a.cfg.APPassword != "" && a.cfg.APSecret == "") {
		return errors.New("a password couldn't be encrypted, so you'll need to enter it again next time")
	}
	return writeFile(filepath.Join(a.dir, "settings.json"), a.cfg)
}

func (a *App) dayPath(d string) string { return filepath.Join(a.dir, "days", d+".json") }

func (a *App) loadDay(d string) Day {
	day := Day{Date: d}
	if b, err := os.ReadFile(a.dayPath(d)); err == nil {
		if json.Unmarshal(b, &day) != nil {
			os.Rename(a.dayPath(d), a.dayPath(d)+".damaged")
			day = Day{}
		}
	}
	day.Date = d
	if day.Points == nil {
		day.Points = [][]*float64{}
	}
	return day
}

// restart (re)starts both readers with the current settings.
func (a *App) restart() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stop != nil {
		close(a.stop)
	}
	a.stop = make(chan struct{})
	a.ez1 = source{Configured: a.cfg.EZ1IP != "" || a.cfg.APUser != "", Message: "Connecting…"}
	a.eco = source{Configured: a.cfg.EcoEmail != "" && a.cfg.EcoSerial != "" && a.cfg.EcoPassword != "", Message: "Connecting…"}
	a.grid, a.exporting = source{}, 0
	a.ecoVals = map[int]float64{}
	a.lastEco = time.Time{}
	if a.cfg.APUser != "" {
		go a.runAP(a.cfg, a.stop)
	} else if a.ez1.Configured {
		go a.runEZ1(a.cfg, a.stop)
	}
	if a.eco.Configured {
		go a.runEco(a.cfg, a.stop)
	}
}

func (a *App) rememberEZ1(ip, id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cfg.EZ1IP, a.cfg.EZ1ID = ip, id
	a.saveConfig()
}

func (a *App) ez1Update(r ez1Reading) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.roll()
	w := r.P1 + r.P2
	a.p1, a.p2 = r.P1, r.P2
	a.ez1.OK, a.ez1.Watts, a.ez1.Message, a.ez1.seen = true, &w, "", a.now()
	a.aEZ.add(w)
	life := r.T1 + r.T2
	switch {
	case a.day.EZ1Life == 0: // first reading today: the inverter's count since it woke up
		a.day.EZ1Wh = (r.E1 + r.E2) * 1000
	case life > a.day.EZ1Life:
		a.day.EZ1Wh += (life - a.day.EZ1Life) * 1000
	}
	a.day.EZ1Life = life
}

func (a *App) ez1Down(msg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ez1.OK, a.ez1.Watts, a.ez1.Message = false, nil, msg
}

func (a *App) ecoMsg(msg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.eco.Message = msg
}

func (a *App) ecoQuiet(msg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.now().Sub(a.eco.seen) > freshFor {
		a.eco.Message = msg
	}
}

func (a *App) ecoUpdate(v map[int]float64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.roll()
	for k, x := range v {
		a.ecoVals[k] = x // reports only carry what changed
	}
	now := a.now()
	a.eco.seen = now
	pv, has := a.ecoVals[fPv]
	if !has {
		a.eco.Message = "The Delta 3 is answering. Waiting for its first solar reading…"
		return
	}
	w := math.Max(0, pv) + math.Max(0, a.ecoVals[fPv2])
	// Energy: the previous reading held until now.
	if a.eco.Watts != nil && !a.lastEco.IsZero() {
		if dt := now.Sub(a.lastEco); dt > 0 && dt <= freshFor {
			a.day.EcoWh += *a.eco.Watts * dt.Hours()
		}
	}
	a.lastEco = now
	a.eco.OK, a.eco.Watts, a.eco.Message = true, &w, ""
	a.aEc.add(w)
}

// roll starts a new day at midnight. Caller holds mu.
func (a *App) roll() {
	d := a.now().Format("2006-01-02")
	if d != a.day.Date {
		writeFile(a.dayPath(a.day.Date), a.day)
		old := a.day
		a.day = a.loadDay(d)
		if old.HasGrid && !a.day.HasGrid { // keep counting across midnight
			a.day.HasGrid, a.day.LastIn, a.day.LastOut = true, old.LastIn, old.LastOut
		}
		a.aEZ, a.aEc, a.aGr = avg{}, avg{}, avg{}
		a.minute = -1
	}
}

// tick runs every few seconds: ages out stale readings and stores one point a minute.
func (a *App) tick() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.roll()
	now := a.now()
	if a.eco.OK && now.Sub(a.eco.seen) > freshFor {
		a.eco.OK, a.eco.Watts = false, nil
		a.eco.Message = "The Delta 3 stopped answering. It may be off, asleep or off Wi-Fi."
	}
	ezFresh := freshFor
	if a.cfg.APUser != "" {
		ezFresh = 5 * time.Minute
	}
	if a.ez1.OK && now.Sub(a.ez1.seen) > ezFresh {
		a.ez1.OK, a.ez1.Watts, a.ez1.Message = false, nil, "The EZ1 stopped answering, retrying…"
	}
	if a.grid.OK && now.Sub(a.grid.seen) > 5*time.Minute {
		a.grid.OK, a.grid.Watts, a.grid.Message = false, nil, "The meter stopped answering, retrying…"
		a.exporting = 0
	}
	m := now.Hour()*60 + now.Minute()
	if a.minute == -1 {
		a.minute = m
	}
	if m != a.minute {
		e, c, g := a.aEZ.take(), a.aEc.take(), a.aGr.take()
		if e != nil || c != nil || g != nil {
			f := float64(a.minute)
			a.day.Points = append(a.day.Points, []*float64{&f, e, c, g})
			writeFile(a.dayPath(a.day.Date), a.day)
		}
		a.minute = m
	}
}

func (a *App) flush() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.day.Points) > 0 || a.day.EZ1Life > 0 || a.day.EcoWh > 0 || a.day.HasGrid {
		writeFile(a.dayPath(a.day.Date), a.day)
	}
}

type total struct {
	Date string  `json:"date"`
	EZ1  float64 `json:"ez1"`
	Eco  float64 `json:"eco"`
	In   float64 `json:"grid_in"`
	Out  float64 `json:"grid_out"`
	Grid bool    `json:"has_grid"`
}

var dateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func (a *App) history() []total {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := []total{}
	files, _ := filepath.Glob(filepath.Join(a.dir, "days", "*.json"))
	for _, f := range files {
		d := filepath.Base(f)
		d = d[:len(d)-5]
		if !dateRe.MatchString(d) || d == a.day.Date {
			continue
		}
		var x Day
		if b, err := os.ReadFile(f); err == nil && json.Unmarshal(b, &x) == nil {
			out = append(out, total{d, x.EZ1Wh, x.EcoWh, x.GridIn, x.GridOut, x.HasGrid})
		}
	}
	out = append(out, total{a.day.Date, a.day.EZ1Wh, a.day.EcoWh, a.day.GridIn, a.day.GridOut, a.day.HasGrid})
	sort.Slice(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out
}
