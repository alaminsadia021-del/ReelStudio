// ReelStudio-Setup: installs or updates ReelStudio in %LOCALAPPDATA%\ReelStudio,
// creates Desktop + Start Menu shortcuts, registers an uninstaller, then launches ReelStudio.
// If an older ReelStudio is already installed it offers an in-place update:
// the running app is asked to close politely, and a still-locked exe is
// renamed aside so the update never fails with "file in use".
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

// setupVersion can be overridden at build time: -ldflags "-X main.setupVersion=2.1.0"
var setupVersion = "1.0.0"

func main() {
	fmt.Println("==========================================")
	fmt.Println(" ReelStudio — AI রিলস মেকার সেটআপ")
	fmt.Println("==========================================")
	dir := installDir()
	fmt.Println("ইনস্টল ফোল্ডার / Installing to:", dir)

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
		fmt.Printf("সরাসরি আপডেট করা হবে v%s-এ। আপনার ডাউনলোড করা ফাইল ঠিক থাকবে।\n", setupVersion)
		fmt.Print("আপডেট শুরু করব? [Enter = হ্যাঁ / n = না]: ")
		reader := bufio.NewReader(os.Stdin)
		ans, _ := reader.ReadString('\n')
		ans = strings.ToLower(strings.TrimSpace(ans))
		if ans == "n" || ans == "no" {
			fmt.Println("আপডেট বাতিল করা হয়েছে।")
			fmt.Print("বন্ধ করতে Enter চাপুন... ")
			_, _ = fmt.Scanln()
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
	}
	fmt.Println()
	if isUpdate {
		fmt.Printf("✓ আপডেট সম্পন্ন! এখন v%s চলবে।\n", setupVersion)
	} else {
		fmt.Println("✓ ইনস্টল সম্পন্ন! / Install complete!")
	}
	fmt.Println("ReelStudio ডেস্কটপ অ্যাপ চালু হচ্ছে...")
	fmt.Println("পরের বার ডেস্কটপের ReelStudio আইকন থেকে চালান।")
	fmt.Println()
	fmt.Println("🧩 ব্রাউজার এক্সটেনশন (ঐচ্ছিক): অ্যাপের ভেতরে 'ব্রাউজার এক্সটেনশন যোগ করো'")
	fmt.Println("   বোতামে ক্লিক করলে ধাপে ধাপে নিয়ম দেখতে পাবেন।")
	launch(dir)
	fmt.Println()
	fmt.Print("বন্ধ করতে Enter চাপুন... ")
	_, _ = fmt.Scanln()
}

func fail(err error) {
	fmt.Println("✗ সমস্যা হয়েছে / Error:", err)
	fmt.Print("বন্ধ করতে Enter চাপুন... ")
	_, _ = fmt.Scanln()
	os.Exit(1)
}

func readFileString(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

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

func installDir() string {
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
	bat := "@echo off\r\n" +
		"echo ReelStudio সরানো হচ্ছে...\r\n" +
		"taskkill /IM ReelStudio.exe /F >nul 2>&1\r\n" +
		"timeout /t 2 >nul\r\n" +
		"reg delete \"HKCU\\Software\\Microsoft\\Windows\\CurrentVersion\\Uninstall\\ReelStudio\" /f >nul 2>&1\r\n" +
		"del \"%USERPROFILE%\\Desktop\\ReelStudio.lnk\" >nul 2>&1\r\n" +
		"del \"%APPDATA%\\Microsoft\\Windows\\Start Menu\\Programs\\ReelStudio.lnk\" >nul 2>&1\r\n" +
		"cd /d \"%TEMP%\"\r\n" +
		"rmdir /s /q \"" + dir + "\"\r\n" +
		"echo ReelStudio সরানো সম্পন্ন।\r\npause\r\n"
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
