// ReelStudio-Setup: installs or updates ReelStudio, creates Desktop +
// Start Menu shortcuts, registers an uninstaller, optionally auto-adds
// the browser extension (Chrome/Edge/Brave via the documented Windows
// registry external-extension mechanism), then launches ReelStudio.
//
// The user chooses the install folder (any drive): Enter accepts the
// default (%LOCALAPPDATA%\ReelStudio, or the existing install folder on
// update), or they type a path like D:\ReelStudio. Silent installs can
// pass /DIR=<path> (and /NOEXT to skip the extension step).
//
// If ReelStudio is already installed in the chosen folder it offers an
// in-place update: the running app is asked to close politely, and a
// still-locked exe is renamed aside so the update never fails with
// "file in use".
package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	_ "embed"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

//go:embed payload.zip
var payload []byte

// Injected at build time: -X main.setupVersion=1.0.0 -X main.extID=<id> -X main.extVersion=1.0.0
var setupVersion = "1.0.0"
var extID = ""
var extVersion = "1.0.0"

var stdin = bufio.NewReader(os.Stdin)

func ask(prompt string) string {
	fmt.Print(prompt)
	ans, _ := stdin.ReadString('\n')
	return strings.TrimSpace(ans)
}

func main() {
	fmt.Println("==========================================")
	fmt.Println(" ReelStudio — AI রিলস মেকার সেটআপ")
	fmt.Println("==========================================")

	dir := chooseInstallDir()
	exePath := filepath.Join(dir, "ReelStudio.exe")
	_, statErr := os.Stat(exePath)
	isUpdate := statErr == nil
	if isUpdate {
		cur := strings.TrimSpace(readFileString(filepath.Join(dir, "version.txt")))
		if cur == "" {
			cur = "আগের সংস্করণ"
		}
		fmt.Println()
		fmt.Printf("আগের সংস্করণ পাওয়া গেছে (%s)। আনইনস্টল করার দরকার নেই —\n", cur)
		fmt.Printf("সরাসরি আপডেট করা হবে v%s-এ। আপনার অ্যাকাউন্ট ও ভিডিও ঠিক থাকবে।\n", setupVersion)
		ans := strings.ToLower(ask("আপডেট শুরু করব? [Enter = হ্যাঁ / n = না]: "))
		if ans == "n" || ans == "no" {
			fmt.Println("আপডেট বাতিল করা হয়েছে।")
			ask("বন্ধ করতে Enter চাপুন... ")
			return
		}
		fmt.Println("আপডেট হচ্ছে...")
		closeRunning()
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		fail(err)
	}
	cleanupOld(dir)
	if err := extract(dir); err != nil {
		fail(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "version.txt"), []byte(setupVersion), 0o644)
	writeUninstaller(dir)
	if runtime.GOOS == "windows" {
		createShortcuts(dir)
		registerUninstall(dir)
		regAdd(`HKCU\Software\ReelStudio`, "InstallDir", dir)
	}
	fmt.Println()
	if isUpdate {
		fmt.Printf("✓ আপডেট সম্পন্ন! এখন v%s চলবে।\n", setupVersion)
	} else {
		fmt.Println("✓ ইনস্টল সম্পন্ন! / Install complete!")
	}
	fmt.Println("ইনস্টল ফোল্ডার:", dir)

	if runtime.GOOS == "windows" {
		setupExtension(dir)
	}

	fmt.Println()
	fmt.Println("ReelStudio ডেস্কটপ অ্যাপ চালু হচ্ছে...")
	fmt.Println("পরের বার ডেস্কটপের ReelStudio আইকন থেকে চালান।")
	launch(dir)
	fmt.Println()
	ask("বন্ধ করতে Enter চাপুন... ")
}

func fail(err error) {
	fmt.Println("✗ সমস্যা হয়েছে / Error:", err)
	ask("বন্ধ করতে Enter চাপুন... ")
	os.Exit(1)
}

func readFileString(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

// ---------- install folder choice ----------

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

// normalizeDir cleans a user-typed install path. A bare drive ("D:" or
// "D:\") becomes "<drive>:\ReelStudio"; a relative name is placed under
// the default base. Pure function (unit-tested).
func isDriveLetter(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func normalizeDir(input, def string) string {
	input = strings.Trim(strings.TrimSpace(input), "\"")
	if input == "" {
		return def
	}
	// Windows drive paths (the installer ships for Windows):
	// "D:" / "D:\" -> "D:\ReelStudio"; "D:\Apps\RS" stays as typed.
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
	// Existing install (registry) wins, then the legacy default folder.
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

func chooseInstallDir() string {
	def := defaultInstallDir()
	if d := argValue("DIR"); d != "" {
		dir := normalizeDir(d, def)
		fmt.Println("ইনস্টল ফোল্ডার / Installing to:", dir)
		return dir
	}
	for {
		fmt.Println()
		fmt.Println("কোথায় ইনস্টল করবেন?")
		fmt.Println("  ডিফল্ট ফোল্ডার:", def)
		ans := ask("Enter = ডিফল্ট ফোল্ডার / অন্য ড্রাইভে করতে চাইলে পথ লিখুন (যেমন D:\\ReelStudio): ")
		dir := normalizeDir(ans, def)
		if writableDir(dir) {
			fmt.Println("ইনস্টল ফোল্ডার / Installing to:", dir)
			return dir
		}
		fmt.Println("✗ ওই ফোল্ডারে লেখা যাচ্ছে না:", dir)
		fmt.Println("  অন্য পথ দিন, অথবা Enter চেপে ডিফল্ট ফোল্ডার ব্যবহার করুন।")
	}
}

// ---------- browser extension auto-install ----------

type browserInfo struct {
	name    string
	regKey  string // HKCU\Software\<...>\Extensions
	exe     string
	extPage string
}

func detectBrowsers() []browserInfo {
	pf := os.Getenv("ProgramFiles")
	pf86 := os.Getenv("ProgramFiles(x86)")
	la := os.Getenv("LOCALAPPDATA")
	cands := []browserInfo{
		{"Google Chrome", `HKCU\Software\Google\Chrome\Extensions`, filepath.Join(pf, "Google", "Chrome", "Application", "chrome.exe"), "chrome://extensions"},
		{"Microsoft Edge", `HKCU\Software\Microsoft\Edge\Extensions`, filepath.Join(pf86, "Microsoft", "Edge", "Application", "msedge.exe"), "edge://extensions"},
		{"Brave", `HKCU\Software\BraveSoftware\Brave-Browser\Extensions`, filepath.Join(pf, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"), "brave://extensions"},
	}
	// Per-user Chrome/Brave installs live under LOCALAPPDATA.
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

func setupExtension(dir string) {
	crx := filepath.Join(dir, "extension", "ReelStudio-Extension.crx")
	fmt.Println()
	fmt.Println("🧩 ব্রাউজার এক্সটেনশন")
	if hasArg("NOEXT") {
		fmt.Println("   (/NOEXT — এক্সটেনশন ধাপ বাদ দেওয়া হয়েছে)")
		return
	}
	if extID == "" {
		printManualExtensionSteps(dir)
		return
	}
	if _, err := os.Stat(crx); err != nil {
		printManualExtensionSteps(dir)
		return
	}
	browsers := detectBrowsers()
	if len(browsers) == 0 {
		fmt.Println("   Chrome/Edge/Brave পাওয়া যায়নি — ম্যানুয়াল নিয়ম নিচে দেওয়া হলো।")
		printManualExtensionSteps(dir)
		return
	}
	names := []string{}
	for _, b := range browsers {
		names = append(names, b.name)
	}
	fmt.Println("   পাওয়া গেছে:", strings.Join(names, ", "))
	ans := strings.ToLower(ask("   এই ব্রাউজারগুলোতে ReelStudio এক্সটেনশন অটো যোগ করব? [Enter = হ্যাঁ / n = না]: "))
	if ans == "n" || ans == "no" {
		printManualExtensionSteps(dir)
		return
	}
	// Remove a stale registration from an older build (different ID).
	if old := regQuery(`HKCU\Software\ReelStudio`, "ExtensionID"); old != "" && old != extID {
		for _, b := range browsers {
			_ = exec.Command("reg", "delete", b.regKey+`\`+old, "/f").Run()
		}
	}
	okCount := 0
	for _, b := range browsers {
		key := b.regKey + `\` + extID
		if regAdd(key, "path", crx) && regAdd(key, "version", extVersion) {
			fmt.Println("   ✓", b.name, "— এক্সটেনশন যোগ করা হয়েছে")
			okCount++
		} else {
			fmt.Println("   ✗", b.name, "— যোগ করা যায়নি")
		}
	}
	if okCount > 0 {
		regAdd(`HKCU\Software\ReelStudio`, "ExtensionID", extID)
		fmt.Println("   ব্রাউজার রিস্টার্ট করলেই এক্সটেনশন যোগ করার প্রম্পট আসবে —")
		fmt.Println("   \"Add extension\" / \"এক্সটেনশন যোগ করুন\" বোতামে ক্লিক করুন।")
		ans2 := strings.ToLower(ask("   এখন ব্রাউজার খুলব যাতে প্রম্পটটা আসে? [Enter = হ্যাঁ / n = না]: "))
		if ans2 != "n" && ans2 != "no" {
			_ = exec.Command(browsers[0].exe).Start()
		}
	}
}

func printManualExtensionSteps(dir string) {
	extDir := filepath.Join(dir, "extension")
	fmt.Println("   ম্যানুয়ালি যোগ করতে:")
	fmt.Println("   ১) ব্রাউজারে chrome://extensions (Edge হলে edge://extensions) খুলুন")
	fmt.Println("   ২) Developer mode চালু করুন")
	fmt.Println("   ৩) \"Load unpacked\" চেপে এই ফোল্ডারটা বেছে নিন:")
	fmt.Println("      " + extDir)
}

// ---------- registry helpers (reg.exe, no extra deps) ----------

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

// ---------- install mechanics (unchanged behavior) ----------

// closeRunning politely asks a running ReelStudio to quit via its local API,
// so its files are free to replace. If it does not answer, extract() falls
// back to renaming the locked exe aside.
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
			continue // some other app (e.g. FastGrab) — leave it alone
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
		fmt.Println("  • চালু থাকা ReelStudio বন্ধ করা হয়েছে")
		time.Sleep(1500 * time.Millisecond)
	}
}

// cleanupOld removes leftovers from earlier updates (renamed locked exes).
func cleanupOld(dir string) {
	matches, _ := filepath.Glob(filepath.Join(dir, "*.old"))
	for _, m := range matches {
		_ = os.Remove(m)
	}
}

func extract(dir string) error {
	r, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		return err
	}
	for _, f := range r.File {
		target := filepath.Join(dir, f.Name)
		if !strings.HasPrefix(target, filepath.Clean(dir)+string(os.PathSeparator)) {
			continue
		}
		fmt.Printf("  • %s\n", f.Name)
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
	}
	return nil
}

// writeFileSmart writes rc to target. If the file is locked by a running
// process (Windows refuses to overwrite a running exe), the old file is
// renamed to "<name>.old" — allowed even while it runs — and the write is
// retried, so updates succeed without manual uninstall/close steps.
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
		return fmt.Errorf("%s লেখা যায়নি — ReelStudio চালু থাকলে বন্ধ করে আবার চেষ্টা করুন (%v)", filepath.Base(target), err)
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
		if err := cmd.Run(); err != nil {
			fmt.Println("  (শর্টকাট তৈরি হয়নি / shortcut skipped:", loc, ")")
		}
	}
	fmt.Println("  • ডেস্কটপ ও Start Menu শর্টকাট তৈরি হয়েছে")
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
