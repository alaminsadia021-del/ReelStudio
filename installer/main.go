// ReelStudio-Setup: a graphical installer (WebView2 window, no console).
// Steps: choose install folder (any drive) -> install with progress ->
// auto-add the browser extension (Chrome/Edge/Brave registry external
// install) -> launch ReelStudio. Silent installs: /SILENT [/DIR=<path>]
// [/NOEXT] run the same flow without a window and log to %TEMP%.
package main

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

//go:embed payload.zip
var payload []byte

//go:embed web/index.html
var indexHTML []byte

//go:embed web/HindSiliguri.ttf
var fontTTF []byte

// Injected at build time: -X main.setupVersion=1.0.0 -X main.extID=<id> -X main.extVersion=1.0.0
var setupVersion = "1.0.0"
var extID = ""
var extVersion = "1.0.0"

// ---------- installer state ----------

type setupState struct {
	mu         sync.Mutex
	phase      string // idle, installing, installed, error
	phaseLabel string
	percent    int
	current    string
	log        []string
	err        string
	dir        string
	dataDir    string
	isUpdate   bool
	launched   bool
}

var st = &setupState{phase: "idle"}

func (s *setupState) addLog(line string) {
	s.mu.Lock()
	s.log = append(s.log, line)
	s.mu.Unlock()
}

func (s *setupState) setProgress(pct int, current string) {
	s.mu.Lock()
	s.percent = pct
	s.current = current
	s.mu.Unlock()
}

func (s *setupState) snapshot() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	logCopy := append([]string{}, s.log...)
	return map[string]any{
		"phase": s.phase, "phaseLabel": s.phaseLabel, "percent": s.percent,
		"current": s.current, "log": logCopy, "error": s.err,
		"dir": s.dir, "dataDir": s.dataDir, "isUpdate": s.isUpdate,
	}
}

func main() {
	if hasArg("SILENT") {
		runSilent()
		return
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return
	}
	url := "http://" + ln.Addr().String() + "/"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(indexHTML)
	})
	mux.HandleFunc("GET /font.ttf", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "font/ttf")
		_, _ = w.Write(fontTTF)
	})
	mux.HandleFunc("GET /api/state", handleState)
	mux.HandleFunc("POST /api/pick-folder", handlePickFolder)
	mux.HandleFunc("POST /api/install", handleInstall)
	mux.HandleFunc("GET /api/progress", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, st.snapshot())
	})
	mux.HandleFunc("POST /api/extension", handleExtension)
	mux.HandleFunc("POST /api/open-browser", handleOpenBrowser)
	mux.HandleFunc("POST /api/launch", handleLaunch)
	mux.HandleFunc("POST /api/quit", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true})
		go func() { time.Sleep(300 * time.Millisecond); os.Exit(0) }()
	})
	go func() { _ = http.Serve(ln, mux) }()
	showWindow(url) // blocks until the window closes (or serves in fallback)
}

// ---------- HTTP handlers ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}

func handleState(w http.ResponseWriter, r *http.Request) {
	def := defaultInstallDir()
	existing := map[string]any{"found": false}
	if _, err := os.Stat(filepath.Join(def, "ReelStudio.exe")); err == nil {
		cur := strings.TrimSpace(readFileString(filepath.Join(def, "version.txt")))
		if cur == "" {
			cur = "আগের সংস্করণ"
		}
		existing = map[string]any{"found": true, "dir": def, "version": cur}
	}
	type binfo struct {
		Name string `json:"name"`
		Icon string `json:"icon"`
	}
	browsers := []binfo{}
	for _, b := range detectBrowsers() {
		browsers = append(browsers, binfo{Name: b.name, Icon: b.icon})
	}
	writeJSON(w, 200, map[string]any{
		"version": setupVersion, "defaultDir": def, "existing": existing,
		"browsers": browsers, "extAvailable": extID != "",
		"drives": listDrives(), "dataDir": currentDataDir(),
		"dataInInstallFolder": dataInInstallFolder(),
	})
}

func handlePickFolder(w http.ResponseWriter, r *http.Request) {
	if runtime.GOOS != "windows" {
		writeErr(w, 501, "এই সিস্টেমে ফোল্ডার পিকার নেই — পথটি লিখে দিন")
		return
	}
	ps := "Add-Type -AssemblyName System.Windows.Forms; " +
		"$d = New-Object System.Windows.Forms.FolderBrowserDialog; " +
		"$d.Description = 'ReelStudio কোথায় ইনস্টল করবেন?'; " +
		"if ($d.ShowDialog() -eq [System.Windows.Forms.DialogResult]::OK) { $d.SelectedPath }"
	cmd := exec.Command("powershell", "-NoProfile", "-STA", "-ExecutionPolicy", "Bypass", "-Command", ps)
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		writeErr(w, 500, "ফোল্ডার পিকার খোলা যায়নি — পথটি লিখে দিন")
		return
	}
	path := strings.TrimSpace(string(out))
	if path == "" {
		writeJSON(w, 200, map[string]any{"ok": false, "cancelled": true})
		return
	}
	// If the user picked a parent folder, install into a ReelStudio subfolder
	// unless the picked folder already is (or ends with) ReelStudio.
	if !strings.EqualFold(filepath.Base(path), "ReelStudio") {
		if _, err := os.Stat(filepath.Join(path, "ReelStudio.exe")); err != nil {
			path = filepath.Join(path, "ReelStudio")
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true, "path": path})
}

func handleInstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Dir          string `json:"dir"`
		DataInFolder bool   `json:"dataInFolder"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	def := defaultInstallDir()
	dir := normalizeDir(req.Dir, def)
	if !writableDir(dir) {
		writeErr(w, 400, "ওই ফোল্ডারে লেখা যাচ্ছে না: "+dir+" — অন্য ফোল্ডার বেছে নিন")
		return
	}
	st.mu.Lock()
	if st.phase == "installing" {
		st.mu.Unlock()
		writeErr(w, 409, "ইনস্টল চলছে…")
		return
	}
	st.phase = "installing"
	st.phaseLabel = "ইনস্টল হচ্ছে…"
	st.percent = 0
	st.log = nil
	st.err = ""
	st.dir = dir
	st.mu.Unlock()
	go runInstall(dir, req.DataInFolder)
	writeJSON(w, 200, map[string]any{"ok": true, "dir": dir})
}

func handleExtension(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Browsers []string `json:"browsers"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	st.mu.Lock()
	dir := st.dir
	st.mu.Unlock()
	results, msg := registerExtension(dir, req.Browsers)
	writeJSON(w, 200, map[string]any{"ok": true, "results": results, "message": msg})
}

func handleOpenBrowser(w http.ResponseWriter, r *http.Request) {
	browsers := detectBrowsers()
	if len(browsers) > 0 {
		b := browsers[0]
		page := "chrome://extensions"
		switch b.name {
		case "Microsoft Edge":
			page = "edge://extensions"
		case "Brave":
			page = "brave://extensions"
		}
		_ = exec.Command(b.exe, page).Start()
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func handleLaunch(w http.ResponseWriter, r *http.Request) {
	st.mu.Lock()
	dir := st.dir
	already := st.launched
	st.launched = true
	st.mu.Unlock()
	if dir == "" {
		writeErr(w, 400, "আগে ইনস্টল শেষ করুন")
		return
	}
	if !already {
		launch(dir)
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- install flow ----------

func runInstall(dir string, dataInFolder bool) {
	fail := func(err error) {
		st.mu.Lock()
		st.phase = "error"
		st.err = err.Error()
		st.mu.Unlock()
		st.addLog("✗ " + err.Error())
	}
	_, statErr := os.Stat(filepath.Join(dir, "ReelStudio.exe"))
	isUpdate := statErr == nil
	st.mu.Lock()
	st.isUpdate = isUpdate
	st.mu.Unlock()
	if isUpdate {
		st.addLog("আগের সংস্করণ আপডেট করা হচ্ছে…")
		closeRunning()
	}
	st.addLog("ইনস্টল ফোল্ডার: " + dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fail(err)
		return
	}
	cleanupOld(dir)
	if err := extract(dir, func(pct int, name string) {
		st.setProgress(pct, name)
	}); err != nil {
		fail(err)
		return
	}
	_ = os.WriteFile(filepath.Join(dir, "version.txt"), []byte(setupVersion), 0o644)
	writeUninstaller(dir)
	finalData := applyDataLocation(dir, dataInFolder)
	st.mu.Lock()
	st.dataDir = finalData
	st.mu.Unlock()
	st.addLog("ডেটা ফোল্ডার: " + finalData)
	if runtime.GOOS == "windows" {
		st.addLog("শর্টকাট তৈরি হচ্ছে…")
		createShortcuts(dir)
		registerUninstall(dir)
		regAdd(`HKCU\Software\ReelStudio`, "InstallDir", dir)
	}
	st.setProgress(100, "")
	st.addLog("✓ ইনস্টল সম্পন্ন")
	st.mu.Lock()
	st.phase = "installed"
	st.phaseLabel = "ইনস্টল সম্পন্ন"
	st.mu.Unlock()
}

// registerExtension writes the registry external-extension entries for the
// chosen browsers and returns per-browser results plus a user message.
func registerExtension(dir string, chosen []string) ([]map[string]any, string) {
	results := []map[string]any{}
	if extID == "" {
		return results, "এক্সটেনশন অটো যোগ করা যাচ্ছে না — ইনস্টল ফোল্ডারের extension ফোল্ডারটি chrome://extensions থেকে Load unpacked করুন।"
	}
	crx := filepath.Join(dir, "extension", "ReelStudio-Extension.crx")
	if _, err := os.Stat(crx); err != nil {
		return results, "এক্সটেনশন ফাইল পাওয়া যায়নি — ইনস্টল ফোল্ডারের extension ফোল্ডারটি chrome://extensions থেকে Load unpacked করুন।"
	}
	want := map[string]bool{}
	for _, n := range chosen {
		want[n] = true
	}
	browsers := detectBrowsers()
	// Remove a stale registration from an older build (different ID).
	if old := regQuery(`HKCU\Software\ReelStudio`, "ExtensionID"); old != "" && old != extID {
		for _, b := range browsers {
			_ = exec.Command("reg", "delete", b.regKey+`\`+old, "/f").Run()
		}
	}
	okCount := 0
	for _, b := range browsers {
		if len(chosen) > 0 && !want[b.name] {
			results = append(results, map[string]any{"name": b.name, "ok": false, "skipped": true})
			continue
		}
		key := b.regKey + `\` + extID
		ok := regAdd(key, "path", crx) && regAdd(key, "version", extVersion)
		results = append(results, map[string]any{"name": b.name, "ok": ok})
		if ok {
			okCount++
		}
	}
	if okCount > 0 {
		regAdd(`HKCU\Software\ReelStudio`, "ExtensionID", extID)
		return results, "এক্সটেনশন যোগ করা হয়েছে। ব্রাউজারের এক্সটেনশন পেজে ReelStudio কার্ডের টগলটি চালু করুন (বা \"Add extension\" প্রম্পটে ক্লিক করুন)। \"not listed in the Chrome Web Store\" সতর্কবার্তা দেখালে ভয় নেই — টগল চালু করলেই চলবে।"
	}
	return results, "এক্সটেনশন যোগ করা যায়নি — ইনস্টল ফোল্ডারের extension ফোল্ডারটি chrome://extensions থেকে Load unpacked করুন।"
}

// ---------- data location ----------

func listDrives() []string {
	if runtime.GOOS != "windows" {
		return nil
	}
	var out []string
	for _, d := range []string{"C", "D", "E", "F", "G", "H"} {
		root := d + ":\\"
		if _, err := os.Stat(root); err == nil {
			out = append(out, d)
		}
	}
	return out
}

func appDataDefault() string {
	if runtime.GOOS == "windows" {
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			home, _ := os.UserHomeDir()
			base = filepath.Join(home, "AppData", "Local")
		}
		return filepath.Join(base, "ReelStudio")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "ReelStudio")
}

// currentDataDir reports where the app's data lives right now.
func currentDataDir() string {
	def := defaultInstallDir()
	if _, err := os.Stat(filepath.Join(def, "portable.txt")); err == nil {
		return filepath.Join(def, "data")
	}
	return appDataDefault()
}

func dataInInstallFolder() bool {
	def := defaultInstallDir()
	_, err := os.Stat(filepath.Join(def, "portable.txt"))
	return err == nil
}

// applyDataLocation honors the "keep data in the install folder" choice:
// writes/removes portable.txt and migrates existing data when needed.
// Returns the final data directory.
func applyDataLocation(dir string, inFolder bool) string {
	target := appDataDefault()
	if inFolder {
		target = filepath.Join(dir, "data")
		_ = os.WriteFile(filepath.Join(dir, "portable.txt"), []byte("ReelStudio data stays in this folder.\r\n"), 0o644)
	} else {
		_ = os.Remove(filepath.Join(dir, "portable.txt"))
	}
	// Migrate existing data into the target if the target has none yet.
	if _, err := os.Stat(filepath.Join(target, "store.enc")); err != nil {
		for _, src := range []string{appDataDefault(), filepath.Join(defaultInstallDir(), "data"), filepath.Join(dir, "data")} {
			if src == target {
				continue
			}
			if _, err := os.Stat(filepath.Join(src, "store.enc")); err == nil {
				st.addLog("আগের ডেটা নতুন ফোল্ডারে আনা হচ্ছে…")
				if err := copyDir(src, target); err == nil {
					st.addLog("✓ ডেটা আনা হয়েছে (আগের কপি ব্যাকআপ হিসেবে রয়ে গেছে)")
				}
				break
			}
		}
	}
	_ = os.MkdirAll(target, 0o755)
	return target
}

func copyDir(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		_ = os.MkdirAll(filepath.Dir(target), 0o755)
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}

// ---------- silent mode ----------

func runSilent() {
	logPath := filepath.Join(os.TempDir(), "ReelStudio-Setup.log")
	lf, _ := os.Create(logPath)
	logf := func(format string, args ...any) {
		if lf != nil {
			fmt.Fprintf(lf, format+"\n", args...)
		}
	}
	dir := normalizeDir(argValue("DIR"), defaultInstallDir())
	logf("ReelStudio Setup v%s silent install to %s", setupVersion, dir)
	if !writableDir(dir) {
		logf("ERROR: folder not writable: %s", dir)
		os.Exit(1)
	}
	if _, err := os.Stat(filepath.Join(dir, "ReelStudio.exe")); err == nil {
		closeRunning()
	}
	_ = os.MkdirAll(dir, 0o755)
	cleanupOld(dir)
	if err := extract(dir, nil); err != nil {
		logf("ERROR: %v", err)
		os.Exit(1)
	}
	_ = os.WriteFile(filepath.Join(dir, "version.txt"), []byte(setupVersion), 0o644)
	writeUninstaller(dir)
	applyDataLocation(dir, hasArg("DATAINFOLDER"))
	if runtime.GOOS == "windows" {
		createShortcuts(dir)
		registerUninstall(dir)
		regAdd(`HKCU\Software\ReelStudio`, "InstallDir", dir)
		if !hasArg("NOEXT") {
			_, msg := registerExtension(dir, nil)
			logf("extension: %s", msg)
		}
	}
	logf("install complete")
	launch(dir)
	if lf != nil {
		lf.Close()
	}
}

// ---------- shared helpers ----------

func readFileString(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

func argValue(name string) string {
	prefix := "/" + name + "="
	for _, a := range os.Args[1:] {
		if strings.HasPrefix(strings.ToUpper(a), prefix) {
			return a[len(prefix):]
		}
	}
	return ""
}

func hasArg(name string) bool {
	for _, a := range os.Args[1:] {
		if strings.EqualFold(a, "/"+name) {
			return true
		}
	}
	return false
}

func isDriveLetter(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// normalizeDir cleans a user-typed install path. A bare drive ("D:" or
// "D:\") becomes "<drive>:\ReelStudio"; a relative name is placed under
// the default base. Pure function (unit-tested).
func normalizeDir(input, def string) string {
	input = strings.Trim(strings.TrimSpace(input), "\"")
	if input == "" {
		return def
	}
	if len(input) >= 2 && input[1] == ':' && isDriveLetter(input[0]) {
		rest := strings.Trim(input[2:], "\\/")
		if rest == "" {
			return input[:2] + "\\ReelStudio"
		}
		return input[:2] + "\\" + strings.ReplaceAll(rest, "/", "\\")
	}
	clean := filepath.Clean(input)
	if !filepath.IsAbs(clean) {
		return filepath.Join(filepath.Dir(def), clean)
	}
	return clean
}

func defaultInstallDir() string {
	if runtime.GOOS == "windows" {
		if d := regQuery(`HKCU\Software\ReelStudio`, "InstallDir"); d != "" {
			if _, err := os.Stat(filepath.Join(d, "ReelStudio.exe")); err == nil {
				return d
			}
		}
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			home, _ := os.UserHomeDir()
			base = filepath.Join(home, "AppData", "Local")
		}
		return filepath.Join(base, "ReelStudio")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "ReelStudio")
}

func writableDir(dir string) bool {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	probe := filepath.Join(dir, ".rs-write-test")
	if err := os.WriteFile(probe, []byte("ok"), 0o644); err != nil {
		return false
	}
	_ = os.Remove(probe)
	return true
}

type browserInfo struct {
	name   string
	icon   string
	regKey string
	exe    string
}

func detectBrowsers() []browserInfo {
	if runtime.GOOS != "windows" {
		return nil
	}
	pf := os.Getenv("ProgramFiles")
	pf86 := os.Getenv("ProgramFiles(x86)")
	la := os.Getenv("LOCALAPPDATA")
	cands := []browserInfo{
		{"Google Chrome", "🌐", `HKCU\Software\Google\Chrome\Extensions`, filepath.Join(pf, "Google", "Chrome", "Application", "chrome.exe")},
		{"Microsoft Edge", "🌊", `HKCU\Software\Microsoft\Edge\Extensions`, filepath.Join(pf86, "Microsoft", "Edge", "Application", "msedge.exe")},
		{"Brave", "🦁", `HKCU\Software\BraveSoftware\Brave-Browser\Extensions`, filepath.Join(pf, "BraveSoftware", "Brave-Browser", "Application", "brave.exe")},
	}
	cands[0].exe = firstExisting(cands[0].exe, filepath.Join(la, "Google", "Chrome", "Application", "chrome.exe"))
	cands[2].exe = firstExisting(cands[2].exe, filepath.Join(la, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"))
	var out []browserInfo
	for _, c := range cands {
		if _, err := os.Stat(c.exe); err == nil {
			out = append(out, c)
		}
	}
	return out
}

func firstExisting(paths ...string) string {
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return paths[0]
}

func regAdd(key, name, val string) bool {
	return exec.Command("reg", "add", key, "/v", name, "/t", "REG_SZ", "/d", val, "/f").Run() == nil
}

func regQuery(key, name string) string {
	out, err := exec.Command("reg", "query", key, "/v", name).Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, name) {
			parts := strings.Fields(line)
			if len(parts) >= 3 {
				return strings.Join(parts[2:], " ")
			}
		}
	}
	return ""
}

// closeRunning politely asks a running ReelStudio to quit via its local API.
func closeRunning() {
	client := &http.Client{Timeout: 700 * time.Millisecond}
	closed := false
	for port := 8770; port <= 8789; port++ {
		hresp, herr := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/health", port))
		if herr != nil {
			continue
		}
		body, _ := io.ReadAll(hresp.Body)
		hresp.Body.Close()
		if !strings.Contains(string(body), "ReelStudio") {
			continue
		}
		resp, err := client.Post(fmt.Sprintf("http://127.0.0.1:%d/api/quit", port), "application/json", strings.NewReader("{}"))
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				closed = true
			}
		}
	}
	if closed {
		st.addLog("চালু থাকা ReelStudio বন্ধ করা হয়েছে")
		time.Sleep(1500 * time.Millisecond)
	}
}

func cleanupOld(dir string) {
	matches, _ := filepath.Glob(filepath.Join(dir, "*.old"))
	for _, m := range matches {
		_ = os.Remove(m)
	}
}

// extract unpacks the payload, reporting size-weighted progress.
func extract(dir string, onProgress func(pct int, name string)) error {
	r, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		return err
	}
	var total uint64
	for _, f := range r.File {
		total += f.UncompressedSize64
	}
	var done uint64
	for _, f := range r.File {
		target := filepath.Join(dir, f.Name)
		if !strings.HasPrefix(target, filepath.Clean(dir)+string(os.PathSeparator)) {
			continue
		}
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(target, 0o755)
			continue
		}
		_ = os.MkdirAll(filepath.Dir(target), 0o755)
		rc, err := f.Open()
		if err != nil {
			return err
		}
		err = writeFileSmart(target, rc)
		rc.Close()
		if err != nil {
			return err
		}
		done += f.UncompressedSize64
		if onProgress != nil && total > 0 {
			onProgress(int(done*100/total), f.Name)
		}
	}
	return nil
}

// writeFileSmart writes rc to target, renaming a locked old file aside.
func writeFileSmart(target string, rc io.Reader) error {
	data, err := io.ReadAll(rc)
	if err != nil {
		return err
	}
	if err := os.WriteFile(target, data, 0o755); err == nil {
		return nil
	}
	old := target + ".old"
	_ = os.Remove(old)
	if err := os.Rename(target, old); err != nil {
		return fmt.Errorf("%s লেখা যায়নি — ReelStudio চালু থাকলে বন্ধ করে আবার চেষ্টা করুন", filepath.Base(target))
	}
	return os.WriteFile(target, data, 0o755)
}

func writeUninstaller(dir string) {
	var extCleanup string
	if extID != "" {
		extCleanup = "reg delete \"HKCU\\Software\\Google\\Chrome\\Extensions\\" + extID + "\" /f >nul 2>&1\r\n" +
			"reg delete \"HKCU\\Software\\Microsoft\\Edge\\Extensions\\" + extID + "\" /f >nul 2>&1\r\n" +
			"reg delete \"HKCU\\Software\\BraveSoftware\\Brave-Browser\\Extensions\\" + extID + "\" /f >nul 2>&1\r\n"
	}
	bat := "@echo off\r\n" +
		"echo ReelStudio সরানো হচ্ছে...\r\n" +
		"taskkill /IM ReelStudio.exe /F >nul 2>&1\r\n" +
		"timeout /t 2 >nul\r\n" +
		"reg delete \"HKCU\\Software\\Microsoft\\Windows\\CurrentVersion\\Uninstall\\ReelStudio\" /f >nul 2>&1\r\n" +
		extCleanup +
		"reg delete \"HKCU\\Software\\ReelStudio\" /f >nul 2>&1\r\n" +
		"del \"%USERPROFILE%\\Desktop\\ReelStudio.lnk\" >nul 2>&1\r\n" +
		"del \"%APPDATA%\\Microsoft\\Windows\\Start Menu\\Programs\\ReelStudio.lnk\" >nul 2>&1\r\n" +
		"cd /d \"%TEMP%\"\r\n" +
		"rmdir /s /q \"" + dir + "\"\r\n" +
		"echo ReelStudio সরানো সম্পন্ন। ব্রাউজার থেকে এক্সটেনশনটি chrome://extensions পেজে গিয়ে সরিয়ে দিন।\r\npause\r\n"
	_ = os.WriteFile(filepath.Join(dir, "uninstall.bat"), []byte(bat), 0o644)
}

func createShortcuts(dir string) {
	target := filepath.Join(dir, "ReelStudio.exe")
	desktop, _ := os.UserHomeDir()
	desktop = filepath.Join(desktop, "Desktop")
	startMenu := filepath.Join(os.Getenv("APPDATA"), "Microsoft", "Windows", "Start Menu", "Programs")
	for _, loc := range []string{desktop, startMenu} {
		lnk := filepath.Join(loc, "ReelStudio.lnk")
		ps := fmt.Sprintf("$ws=New-Object -ComObject WScript.Shell; $s=$ws.CreateShortcut('%s'); $s.TargetPath='%s'; $s.WorkingDirectory='%s'; $s.Description='ReelStudio - AI Reels Maker'; $s.Save()",
			strings.ReplaceAll(lnk, "'", "''"), strings.ReplaceAll(target, "'", "''"), strings.ReplaceAll(dir, "'", "''"))
		cmd := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", ps)
		hideWindow(cmd)
		_ = cmd.Run()
	}
}

func registerUninstall(dir string) {
	key := `HKCU\Software\Microsoft\Windows\CurrentVersion\Uninstall\ReelStudio`
	add := func(name, val string) {
		_ = exec.Command("reg", "add", key, "/v", name, "/t", "REG_SZ", "/d", val, "/f").Run()
	}
	add("DisplayName", "ReelStudio - AI Reels Maker")
	add("DisplayVersion", setupVersion)
	add("Publisher", "ReelStudio")
	add("InstallLocation", dir)
	add("UninstallString", filepath.Join(dir, "uninstall.bat"))
	add("DisplayIcon", filepath.Join(dir, "ReelStudio.exe"))
}

func launch(dir string) {
	exe := filepath.Join(dir, "ReelStudio.exe")
	if runtime.GOOS != "windows" {
		exe = filepath.Join(dir, "ReelStudio")
	}
	cmd := exec.Command(exe)
	cmd.Dir = dir
	_ = cmd.Start()
}
