package main

// Opens the browser's extensions page so the user can enable the
// ReelStudio extension. Chrome shows externally-added extensions as
// disabled with a "not listed in the Chrome Web Store" notice until the
// user turns them on — landing directly on that page makes the one
// required click obvious.

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

type extBrowser struct {
	name string
	exe  string
	page string
}

func detectExtBrowsers() []extBrowser {
	if runtime.GOOS != "windows" {
		return nil
	}
	pf := os.Getenv("ProgramFiles")
	pf86 := os.Getenv("ProgramFiles(x86)")
	la := os.Getenv("LOCALAPPDATA")
	cands := []extBrowser{
		{"Google Chrome", filepath.Join(pf, "Google", "Chrome", "Application", "chrome.exe"), "chrome://extensions"},
		{"Microsoft Edge", filepath.Join(pf86, "Microsoft", "Edge", "Application", "msedge.exe"), "edge://extensions"},
		{"Brave", filepath.Join(pf, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"), "brave://extensions"},
	}
	cands[0].exe = firstExistingPath(cands[0].exe, filepath.Join(la, "Google", "Chrome", "Application", "chrome.exe"))
	cands[2].exe = firstExistingPath(cands[2].exe, filepath.Join(la, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"))
	var out []extBrowser
	for _, c := range cands {
		if _, err := os.Stat(c.exe); err == nil {
			out = append(out, c)
		}
	}
	return out
}

func firstExistingPath(paths ...string) string {
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return paths[0]
}

func handleOpenExtPage(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	browsers := detectExtBrowsers()
	if len(browsers) == 0 {
		writeErr(w, 404, "Chrome/Edge/Brave পাওয়া যায়নি — ব্রাউজারে chrome://extensions লিখে খুলুন")
		return
	}
	b := browsers[0]
	cmd := exec.Command(b.exe, b.page)
	hideWindow(cmd)
	if err := cmd.Start(); err != nil {
		writeErr(w, 500, "ব্রাউজার খোলা যায়নি — ব্রাউজারে "+b.page+" লিখে খুলুন")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "browser": b.name, "page": b.page})
}
