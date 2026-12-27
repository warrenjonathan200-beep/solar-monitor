package main

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	crypt32  = syscall.NewLazyDLL("crypt32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	user32   = syscall.NewLazyDLL("user32.dll")
	pProtect = crypt32.NewProc("CryptProtectData")
	pUnprot  = crypt32.NewProc("CryptUnprotectData")
	pFree    = kernel32.NewProc("LocalFree")
	pMessage = user32.NewProc("MessageBoxW")
)

type blob struct {
	n uint32
	p *byte
}

func dpapi(p *syscall.LazyProc, in []byte) []byte {
	if len(in) == 0 {
		return nil
	}
	i, o := blob{uint32(len(in)), &in[0]}, blob{}
	r, _, _ := p.Call(uintptr(unsafe.Pointer(&i)), 0, 0, 0, 0, 1, uintptr(unsafe.Pointer(&o)))
	if r == 0 || o.p == nil {
		return nil
	}
	out := append([]byte(nil), unsafe.Slice(o.p, o.n)...)
	pFree.Call(uintptr(unsafe.Pointer(o.p)))
	return out
}

func protect(s string) string { return base64.StdEncoding.EncodeToString(dpapi(pProtect, []byte(s))) }
func unprotect(s string) string {
	b, _ := base64.StdEncoding.DecodeString(s)
	return string(dpapi(pUnprot, b))
}

func alert(s string) {
	t, _ := syscall.UTF16PtrFromString(s)
	c, _ := syscall.UTF16PtrFromString("Solar Monitor")
	pMessage.Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), 0x40)
}

func openWindow(url string) {
	for _, v := range []string{"ProgramFiles(x86)", "ProgramFiles"} {
		e := filepath.Join(os.Getenv(v), "Microsoft", "Edge", "Application", "msedge.exe")
		if _, err := os.Stat(e); err == nil && exec.Command(e, "--app="+url, "--window-size=1100,900").Start() == nil {
			return
		}
	}
	exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

const runKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`

func reg(args ...string) error {
	c := exec.Command("reg", args...)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	return c.Run()
}

func autostartOn() bool { return reg("query", runKey, "/v", "SolarMonitor") == nil }

func setAutostart(on bool) error {
	if !on {
		if !autostartOn() {
			return nil
		}
		return reg("delete", runKey, "/v", "SolarMonitor", "/f")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return reg("add", runKey, "/v", "SolarMonitor", "/t", "REG_SZ", "/d", `"`+exe+`" --background`, "/f")
}
