package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

type settings struct {
	Server string  `json:"server"`
	Size   float64 `json:"size"`
	X      int32   `json:"x"`
	Y      int32   `json:"y"`
	Placed bool    `json:"placed"`
}

type src struct {
	OK    bool     `json:"ok"`
	Watts *float64 `json:"watts"`
}
type status struct {
	App   string   `json:"app"`
	EZ1   src      `json:"ez1"`
	Eco   src      `json:"eco"`
	EZ1Wh float64  `json:"ez1_wh"`
	EcoWh float64  `json:"eco_wh"`
	Soc   *float64 `json:"soc"`
	Grid  struct {
		src
		Configured bool `json:"configured"`
	} `json:"grid"`
	Exporting bool `json:"exporting"`
}

var (
	cfg     = settings{Size: 1}
	cfgPath string
	mu      sync.Mutex
	cur     *status // nil = no connection
	started bool
	hwnd    uintptr
	scale   = 1.0
	inMenu  bool
	hasGrid bool
)

var (
	u32  = syscall.NewLazyDLL("user32.dll")
	g32  = syscall.NewLazyDLL("gdi32.dll")
	k32  = syscall.NewLazyDLL("kernel32.dll")
	dwm  = syscall.NewLazyDLL("dwmapi.dll")
	call = func(d *syscall.LazyDLL, n string, a ...uintptr) uintptr {
		p := d.NewProc(n)
		if p.Find() != nil {
			return 0
		}
		r, _, _ := p.Call(a...)
		return r
	}
)

type rect struct{ L, T, R, B int32 }
type point struct{ X, Y int32 }
type msg struct {
	H    uintptr
	M    uint32
	W, L uintptr
	T    uint32
	P    point
}
type wndclass struct {
	Size, Style            uint32
	Proc                   uintptr
	ClsX, WndX             int32
	Inst, Icon, Cursor, Bg uintptr
	Menu, Name             *uint16
	IconSm                 uintptr
}
type monitorInfo struct {
	Size      uint32
	Mon, Work rect
	Flags     uint32
}
type paintstruct struct {
	DC      uintptr
	Erase   int32
	R       rect
	Restore int32
	Upd     int32
	Res     [32]byte
}

func w(s string) *uint16      { p, _ := syscall.UTF16PtrFromString(s); return p }
func ptr[T any](p *T) uintptr { return uintptr(unsafe.Pointer(p)) }
func n(v int32) uintptr       { return uintptr(uint32(v)) }
func px(v float64) int32      { return int32(math.Round(v * scale)) }
func signed(v uintptr) int32  { return int32(uint32(v)) }

const (
	baseW   = 214.0
	wmData  = 0x8001
	topmost = ^uintptr(0)
)

// baseH is the panel height: one row taller once the server reports the grid.
func baseH() float64 {
	mu.Lock()
	defer mu.Unlock()
	if hasGrid {
		return 133
	}
	return 110
}

func save() {
	if b, err := json.Marshal(cfg); err == nil {
		os.MkdirAll(filepath.Dir(cfgPath), 0o700)
		os.WriteFile(cfgPath, b, 0o600)
	}
}

func fetch(c *http.Client) (*status, error) {
	r, err := c.Get(cfg.Server + "/api/status")
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	var s status
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&s); err != nil {
		return nil, err
	}
	if s.App != "solar-monitor" {
		return nil, errors.New("not Solar Monitor")
	}
	return &s, nil
}

func poll() {
	c := &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{Proxy: nil}}
	fails := 0
	for {
		s, err := fetch(c)
		mu.Lock()
		if err == nil {
			cur, fails, started = s, 0, true
			hasGrid = s.Grid.Configured
		} else if fails++; fails >= 3 {
			cur, started = nil, true
		}
		mu.Unlock()
		call(u32, "PostMessageW", hwnd, wmData, 0, 0)
		time.Sleep(5 * time.Second)
	}
}

func rgb(h uint32) uintptr { return uintptr(h>>16&255 | h&0xff00 | h&255<<16) }

func text(dc uintptr, s string, size float64, weight uintptr, color uint32, x, y, wd, ht float64, right bool) {
	f := call(g32, "CreateFontW", n(-px(size)), 0, 0, 0, weight, 0, 0, 0, 1, 0, 0, 5, 0, ptr(w("Segoe UI")))
	old := call(g32, "SelectObject", dc, f)
	call(g32, "SetTextColor", dc, rgb(color))
	r := rect{px(x), px(y), px(x + wd), px(y + ht)}
	fl := uintptr(0x20 | 0x4 | 0x800) // single line, centred vertically, no prefix
	if right {
		fl |= 2
	}
	call(u32, "DrawTextW", dc, ptr(w(s)), ^uintptr(0), ptr(&r), fl)
	call(g32, "SelectObject", dc, old)
	call(g32, "DeleteObject", f)
}

func dot(dc uintptr, color uint32, x, y, d float64) {
	b := call(g32, "CreateSolidBrush", rgb(color))
	r := rect{px(x), px(y), px(x + d), px(y + d)}
	call(u32, "FillRect", dc, ptr(&r), b)
	call(g32, "DeleteObject", b)
}

func watts(s src) string {
	if !s.OK || s.Watts == nil {
		return "–"
	}
	return fmt.Sprintf("%.0f W", *s.Watts)
}

func draw(dc uintptr, W, H int32) {
	b := call(g32, "CreateSolidBrush", rgb(0x191919))
	r := rect{0, 0, W, H}
	call(u32, "FillRect", dc, ptr(&r), b)
	call(g32, "DeleteObject", b)
	call(g32, "SetBkMode", dc, 1)
	mu.Lock()
	s, ready := cur, started
	mu.Unlock()
	const ink, dim = 0xefefef, 0xa8a8a8
	if s == nil {
		t, m := "Solar", "Connecting…"
		if ready {
			m = "Can't reach the server"
		}
		text(dc, t, 20, 600, ink, 14, 18, 186, 30, false)
		text(dc, m, 15, 400, dim, 14, 54, 190, 24, false)
		return
	}
	total := "–"
	if s.EZ1.OK || s.Eco.OK {
		v := 0.0
		for _, x := range []src{s.EZ1, s.Eco} {
			if x.OK && x.Watts != nil {
				v += *x.Watts
			}
		}
		total = fmt.Sprintf("%.0f W", v)
	}
	text(dc, total, 32, 600, ink, 13, 6, 130, 42, false)
	text(dc, fmt.Sprintf("%.2f kWh", (s.EZ1Wh+s.EcoWh)/1000), 13, 400, ink, 120, 9, 80, 18, true)
	text(dc, "today", 13, 400, dim, 120, 25, 80, 18, true)
	dot(dc, 0x338ced, 14, 61, 9)
	text(dc, "EZ1", 15, 400, dim, 30, 54, 80, 23, false)
	text(dc, watts(s.EZ1), 15, 600, ink, 90, 54, 110, 23, true)
	dot(dc, 0xe76624, 14, 84, 9)
	text(dc, "Delta 3", 15, 400, dim, 30, 77, 80, 23, false)
	e := watts(s.Eco)
	if s.Soc != nil {
		e += fmt.Sprintf(" · %.0f%%", *s.Soc)
	}
	text(dc, e, 15, 600, ink, 80, 77, 120, 23, true)
	if !s.Grid.Configured {
		return
	}
	g, c := "–", uint32(ink)
	if s.Grid.OK && s.Grid.Watts != nil {
		g = fmt.Sprintf("%.0f W in", *s.Grid.Watts)
		if *s.Grid.Watts < 0 {
			g = fmt.Sprintf("%.0f W out", -*s.Grid.Watts)
		}
		if s.Exporting {
			g, c = "! "+g, 0xff7b7b
		}
	}
	dot(dc, 0x00a888, 14, 107, 9)
	text(dc, "Grid", 15, 400, dim, 30, 100, 80, 23, false)
	text(dc, g, 15, 600, c, 80, 100, 120, 23, true)
}

func paint(h uintptr) {
	var ps paintstruct
	dc := call(u32, "BeginPaint", h, ptr(&ps))
	var r rect
	call(u32, "GetClientRect", h, ptr(&r))
	m := call(g32, "CreateCompatibleDC", dc)
	bm := call(g32, "CreateCompatibleBitmap", dc, n(r.R), n(r.B))
	old := call(g32, "SelectObject", m, bm)
	draw(m, r.R, r.B)
	call(g32, "BitBlt", dc, 0, 0, n(r.R), n(r.B), m, 0, 0, 0xCC0020)
	call(g32, "SelectObject", m, old)
	call(g32, "DeleteObject", bm)
	call(g32, "DeleteDC", m)
	call(u32, "EndPaint", h, ptr(&ps))
}

func workArea(h uintptr) rect {
	mi := monitorInfo{}
	mi.Size = uint32(unsafe.Sizeof(mi))
	call(u32, "GetMonitorInfoW", call(u32, "MonitorFromWindow", h, 1), ptr(&mi))
	return mi.Work
}

func setScale() {
	d := call(u32, "GetDpiForWindow", hwnd)
	if d == 0 {
		d = 96
	}
	scale = float64(d) / 96 * cfg.Size
}

func place(x, y int32) {
	call(u32, "SetWindowPos", hwnd, topmost, n(x), n(y), n(px(baseW)), n(px(baseH())), 0x10|0x40)
	call(u32, "InvalidateRect", hwnd, 0, 0)
}

// corner: bit 0 = right, bit 1 = bottom.
func corner(c int) {
	setScale()
	a, gap := workArea(hwnd), px(12)
	x, y := a.L+gap, a.T+gap
	if c&1 != 0 {
		x = a.R - px(baseW) - gap
	}
	if c&2 != 0 {
		y = a.B - px(baseH()) - gap
	}
	place(x, y)
	remember()
}

func remember() {
	var r rect
	call(u32, "GetWindowRect", hwnd, ptr(&r))
	cfg.X, cfg.Y, cfg.Placed = r.L, r.T, true
	save()
}

// keepVisible pulls the panel back if its monitor went away or it grew off the edge.
func keepVisible() {
	var r rect
	call(u32, "GetWindowRect", hwnd, ptr(&r))
	a := workArea(hwnd)
	x, y := min(r.L, a.R-px(baseW)), min(r.T, a.B-px(baseH()))
	place(max(x, a.L), max(y, a.T))
}

const runKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`

func reg(a ...string) error {
	c := exec.Command("reg", a...)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	return c.Run()
}
func autostart() bool { return reg("query", runKey, "/v", "SolarCorner") == nil }
func setAutostart(on bool) {
	if !on {
		reg("delete", runKey, "/v", "SolarCorner", "/f")
	} else if exe, err := os.Executable(); err == nil {
		reg("add", runKey, "/v", "SolarCorner", "/t", "REG_SZ", "/d", `"`+exe+`"`, "/f")
	}
}

func openPage() {
	exec.Command("rundll32", "url.dll,FileProtocolHandler", cfg.Server).Start()
}

var sizes = []struct {
	name string
	v    float64
}{{"Small", 1}, {"Medium", 1.3}, {"Large", 1.7}}

func menu() {
	inMenu = true
	defer func() { inMenu = false }()
	m := call(u32, "CreatePopupMenu")
	item := func(id uintptr, s string, checked bool) {
		f := uintptr(0)
		if checked {
			f = 8
		}
		call(u32, "AppendMenuW", m, f, id, ptr(w(s)))
	}
	line := func() { call(u32, "AppendMenuW", m, 0x800, 0, 0) }
	auto := autostart()
	item(1, "Open full page", false)
	line()
	for i, s := range sizes {
		item(uintptr(10+i), s.name, cfg.Size == s.v)
	}
	line()
	for i, s := range []string{"Top left", "Top right", "Bottom left", "Bottom right"} {
		item(uintptr(20+i), s, false)
	}
	line()
	item(2, "Start with Windows", auto)
	item(3, "Close", false)
	var p point
	call(u32, "GetCursorPos", ptr(&p))
	call(u32, "SetForegroundWindow", hwnd)
	id := int(call(u32, "TrackPopupMenu", m, 0x100, n(p.X), n(p.Y), 0, hwnd, 0))
	call(u32, "DestroyMenu", m)
	switch {
	case id == 1:
		openPage()
	case id == 2:
		setAutostart(!auto)
	case id == 3:
		call(u32, "DestroyWindow", hwnd)
	case id >= 10 && id < 13:
		cfg.Size = sizes[id-10].v
		setScale()
		keepVisible()
		remember()
	case id >= 20 && id < 24:
		corner(id - 20)
	}
}

func proc(h, m, wp, lp uintptr) uintptr {
	switch m {
	case 0x0F:
		paint(h)
		return 0
	case 0x14:
		return 1
	case 0x84: // whole panel drags like a title bar
		return 2
	case 0xA3: // double-click
		openPage()
		return 0
	case 0xA4:
		return 0
	case 0xA5, 0x7B:
		if !inMenu {
			menu()
		}
		return 0
	case 0x232: // finished dragging
		remember()
		return 0
	case 0x2E0: // moved to a monitor with different scaling
		setScale()
		r := (*rect)(*(*unsafe.Pointer)(unsafe.Pointer(&lp)))
		place(r.L, r.T)
		return 0
	case 0x7E:
		setScale()
		keepVisible()
	case wmData:
		var r rect
		call(u32, "GetWindowRect", h, ptr(&r))
		if d := px(baseH()) - (r.B - r.T); d != 0 && !inMenu { // grow away from the nearer edge
			a, y := workArea(h), r.T
			if a.B-r.B < r.T-a.T {
				y -= d
			}
			place(r.L, max(y, a.T))
			remember()
		}
		call(u32, "InvalidateRect", h, 0, 0)
		if !inMenu {
			call(u32, "SetWindowPos", h, topmost, 0, 0, 0, 0, 0x13)
		}
		return 0
	case 2:
		call(u32, "PostQuitMessage", 0)
		return 0
	}
	return call(u32, "DefWindowProcW", h, m, wp, lp)
}

func main() {
	runtime.LockOSThread()
	mx := k32.NewProc("CreateMutexW")
	if _, _, e := mx.Call(0, 0, ptr(w("SolarCornerPanel"))); e == syscall.Errno(183) {
		return // already on screen
	}
	base, _ := os.UserConfigDir()
	cfgPath = filepath.Join(base, "SolarCorner", "settings.json")
	if b, err := os.ReadFile(cfgPath); err == nil {
		json.Unmarshal(b, &cfg)
	}
	if len(os.Args) > 1 { // SolarCorner.exe http://192.168.1.10:8377
		if u, err := url.Parse(os.Args[1]); err == nil && u.Scheme == "http" && u.Host != "" {
			cfg.Server = "http://" + u.Host
			save()
		}
	}
	if cfg.Server == "" {
		call(u32, "MessageBoxW", 0, ptr(w("Tell Solar Corner where Solar Monitor is running. Start it once like this:\n\nSolarCorner.exe http://192.168.1.10:8377\n\nUse the address shown at the bottom of Solar Monitor's Settings. It's remembered after that.")), ptr(w("Solar Corner")), 0x40)
		return
	}
	if !(cfg.Size >= 0.5 && cfg.Size <= 4) {
		cfg.Size = 1
	}
	call(u32, "SetProcessDpiAwarenessContext", ^uintptr(3)) // per-monitor v2
	inst := call(k32, "GetModuleHandleW", 0)
	wc := wndclass{Proc: syscall.NewCallback(proc), Inst: inst, Name: w("SolarCorner"),
		Icon: call(u32, "LoadIconW", inst, 1), Cursor: call(u32, "LoadCursorW", 0, 32512)}
	wc.Size = uint32(unsafe.Sizeof(wc))
	call(u32, "RegisterClassExW", ptr(&wc))
	// topmost, no taskbar button, never steals focus from a game
	hwnd = call(u32, "CreateWindowExW", 0x8|0x80|0x08000000, ptr(wc.Name), ptr(w("Solar")), 0x80000000,
		n(cfg.X), n(cfg.Y), 10, 10, 0, 0, inst, 0)
	if hwnd == 0 {
		return
	}
	round := int32(2)
	call(dwm, "DwmSetWindowAttribute", hwnd, 33, ptr(&round), 4)
	setScale()
	if cfg.Placed {
		keepVisible()
	} else {
		corner(1)
	}
	go poll()
	var m msg
	for signed(call(u32, "GetMessageW", ptr(&m), 0, 0, 0)) > 0 {
		call(u32, "TranslateMessage", ptr(&m))
		call(u32, "DispatchMessageW", ptr(&m))
	}
}
