//go:build !windows

package main

// Development build only; the shipped program is the Windows one.
import (
	"encoding/base64"
	"log"
)

func protect(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
func unprotect(s string) string {
	b, _ := base64.StdEncoding.DecodeString(s)
	return string(b)
}
func alert(s string)             { log.Println(s) }
func openWindow(string)          {}
func autostartOn() bool          { return false }
func setAutostart(on bool) error { return nil }
