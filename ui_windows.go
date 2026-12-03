//go:build windows

package main

import (
	"encoding/binary"
	"log"
	"syscall"
	"unsafe"

	"github.com/jchv/go-webview2"
)

var (
	user32                    = syscall.NewLazyDLL("user32.dll")
	procCreateIconFromResEx   = user32.NewProc("CreateIconFromResourceEx")
	procSendMessageW          = user32.NewProc("SendMessageW")
)

const (
	wmSetIcon  = 0x0080
	iconSmall  = 0
	iconBig    = 1
	lrDefault  = 0x0000
	iconVer    = 0x00030000
)

// icoEntry returns the image bytes of the ICO entry closest to want px.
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

func makeIcon(want int) uintptr {
	b := icoEntry(iconICO, want)
	if b == nil {
		return 0
	}
	h, _, _ := procCreateIconFromResEx.Call(
		uintptr(unsafe.Pointer(&b[0])),
		uintptr(len(b)),
		1, // fIcon = TRUE
		iconVer,
		uintptr(want), uintptr(want),
		lrDefault,
	)
	return h
}

// setWindowIcon puts the ReelStudio logo on the window title bar and taskbar.
// WebView2 windows do not pick up the exe icon on their own, so set it
// explicitly with WM_SETICON.
func setWindowIcon(hwnd unsafe.Pointer) {
	if hwnd == nil {
		return
	}
	if big := makeIcon(32); big != 0 {
		procSendMessageW.Call(uintptr(hwnd), wmSetIcon, iconBig, big)
	}
	if small := makeIcon(16); small != 0 {
		procSendMessageW.Call(uintptr(hwnd), wmSetIcon, iconSmall, small)
	}
}

// runUI opens ReelStudio as a native desktop window (WebView2).
// If the WebView2 runtime is unavailable it falls back to the browser.
func runUI(url string, noBrowser, browserMode bool) {
	if noBrowser {
		select {}
	}
	if browserMode {
		openBrowser(url)
		select {}
	}
	w := webview2.New(false)
	if w == nil {
		log.Printf("WebView2 unavailable, falling back to browser")
		openBrowser(url)
		select {}
	}
	defer w.Destroy()
	w.SetTitle("ReelStudio AI — লং ভিডিও থেকে রিলস")
	w.SetSize(1280, 860, webview2.HintNone)
	setWindowIcon(w.Window())
	w.Navigate(url)
	w.Run()
}
