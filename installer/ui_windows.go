//go:build windows

package main

import (
	_ "embed"
	"encoding/binary"
	"os/exec"
	"syscall"
	"unsafe"

	"github.com/jchv/go-webview2"
)

//go:embed web/icon.ico
var iconICO []byte

var (
	user32                  = syscall.NewLazyDLL("user32.dll")
	procCreateIconFromResEx = user32.NewProc("CreateIconFromResourceEx")
	procSendMessageW        = user32.NewProc("SendMessageW")
)

const (
	wmSetIcon = 0x0080
	iconSmall = 0
	iconBig   = 1
	iconVer   = 0x00030000
)

func icoEntry(ico []byte, want int) []byte {
	if len(ico) < 6 {
		return nil
	}
	count := int(binary.LittleEndian.Uint16(ico[4:6]))
	best, bestDiff := -1, 1<<30
	for i := 0; i < count; i++ {
		off := 6 + i*16
		if off+16 > len(ico) {
			break
		}
		w := int(ico[off])
		if w == 0 {
			w = 256
		}
		diff := w - want
		if diff < 0 {
			diff = -diff
		}
		if diff < bestDiff {
			best, bestDiff = i, diff
		}
	}
	if best < 0 {
		return nil
	}
	off := 6 + best*16
	size := int(binary.LittleEndian.Uint32(ico[off+8:]))
	start := int(binary.LittleEndian.Uint32(ico[off+12:]))
	if start+size > len(ico) || size <= 0 {
		return nil
	}
	return ico[start : start+size]
}

func setWindowIcon(w webview2.WebView) {
	hwnd := w.Window()
	if hwnd == nil {
		return
	}
	for _, spec := range []struct {
		which uintptr
		px    int
	}{{iconSmall, 16}, {iconBig, 32}} {
		img := icoEntry(iconICO, spec.px)
		if img == nil {
			continue
		}
		hicon, _, _ := procCreateIconFromResEx.Call(
			uintptr(unsafe.Pointer(&img[0])), uintptr(len(img)), 1, iconVer,
			uintptr(spec.px), uintptr(spec.px), 0)
		if hicon != 0 {
			procSendMessageW.Call(uintptr(hwnd), wmSetIcon, spec.which, hicon)
		}
	}
}

// showWindow opens the installer wizard in a native WebView2 window.
// If WebView2 is unavailable it falls back to the default browser.
func showWindow(url string) {
	w := webview2.New(false)
	if w == nil {
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
		select {} // server keeps running; /api/quit exits the process
	}
	defer w.Destroy()
	w.SetTitle("ReelStudio সেটআপ")
	w.SetSize(700, 640, webview2.HintNone)
	w.Navigate(url)
	setWindowIcon(w)
	w.Run()
}

func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}
