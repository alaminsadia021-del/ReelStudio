package main

// User-chosen output folder: each user can set where finished videos are
// saved (any drive/folder). Empty setting = default (Videos\ReelStudio,
// or the portable folder's Videos in portable mode). Each job records
// the folder it rendered into, so changing the setting never breaks
// downloads or thumbnails of older jobs.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// normalizeOutputPath cleans a user-typed folder path. Empty stays empty
// (meaning "use the default"). A bare Windows drive ("D:" / "D:\")
// becomes "D:\ReelStudio". Relative paths are rejected.
func normalizeOutputPath(input string) (string, error) {
	input = strings.Trim(strings.TrimSpace(input), "\"")
	if input == "" {
		return "", nil
	}
	if len(input) >= 2 && input[1] == ':' && isDriveLetter(input[0]) {
		rest := strings.Trim(input[2:], "\\/")
		if rest == "" {
			return input[:2] + "\\ReelStudio", nil
		}
		return input[:2] + "\\" + strings.ReplaceAll(rest, "/", "\\"), nil
	}
	clean := filepath.Clean(input)
	if !filepath.IsAbs(clean) {
		return "", fmt.Errorf("পুরো পথ দিন (যেমন D:\\ReelStudio বা /home/user/Videos)")
	}
	return clean, nil
}

func isDriveLetter(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func ensureWritableDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("ওই ফোল্ডার তৈরি করা যায়নি: %s", dir)
	}
	probe := filepath.Join(dir, ".rs-write-test")
	if err := os.WriteFile(probe, []byte("ok"), 0o644); err != nil {
		return fmt.Errorf("ওই ফোল্ডারে লেখা যাচ্ছে না: %s — অন্য ফোল্ডার বেছে নিন", dir)
	}
	_ = os.Remove(probe)
	return nil
}

// outputRootFor returns the effective output root for a user.
func outputRootFor(u *User) string {
	if u != nil && u.Settings.OutputFolder != "" {
		return u.Settings.OutputFolder
	}
	return outputRoot
}

// jobOutDir returns the folder a job's outputs live in.
func jobOutDir(j *Job) string {
	if j != nil && j.OutputDir != "" {
		return j.OutputDir
	}
	id := 0
	if j != nil {
		id = j.ID
	}
	return filepath.Join(outputRoot, strconv.Itoa(id))
}

// handlePickFolder opens the native Windows folder picker and returns
// the chosen path. On other platforms it reports that the path should
// be typed instead.
func handlePickFolder(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	if runtime.GOOS != "windows" {
		writeErr(w, 501, "এই সিস্টেমে ফোল্ডার পিকার নেই — পথটি লিখে দিন")
		return
	}
	ps := "Add-Type -AssemblyName System.Windows.Forms; " +
		"$d = New-Object System.Windows.Forms.FolderBrowserDialog; " +
		"$d.Description = 'ReelStudio: ভিডিও সেভের ফোল্ডার বেছে নিন'; " +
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
	writeJSON(w, 200, map[string]any{"ok": true, "path": path})
}

func handleOpenOutputFolder(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	dir := outputRootFor(u)
	var req struct {
		Folder string `json:"folder"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err == nil && req.Folder != "" {
		if norm, nerr := normalizeOutputPath(req.Folder); nerr == nil && norm != "" {
			dir = norm
		}
	}
	_ = os.MkdirAll(dir, 0o755)
	openFolderPath(dir)
	writeJSON(w, 200, map[string]any{"ok": true, "path": dir})
}

// handleSaveOutputTo copies a finished output into a folder the user
// picks at download time (any drive/folder).
func handleSaveOutputTo(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	idx, _ := strconv.Atoi(r.PathValue("idx"))
	var req struct {
		Folder string `json:"folder"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	folder, err := normalizeOutputPath(req.Folder)
	if err != nil || folder == "" {
		writeErr(w, 400, "সঠিক ফোল্ডারের পথ দিন (যেমন D:\\Videos)")
		return
	}
	storeMu.Lock()
	j := findJob(id)
	if j == nil || !jobVisible(u, j) || idx < 0 || idx >= len(j.Outputs) {
		storeMu.Unlock()
		writeErr(w, 404, "ভিডিও পাওয়া যায়নি")
		return
	}
	srcFile := j.Outputs[idx].File
	title := cleanTitle(j.Title)
	label := j.Outputs[idx].Label
	storeMu.Unlock()
	if err := ensureWritableDir(folder); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	base := sanitizeFileName(title + " - " + label)
	if base == "" {
		base = "ReelStudio-video"
	}
	dest := filepath.Join(folder, base+".mp4")
	for n := 2; ; n++ {
		if _, err := os.Stat(dest); os.IsNotExist(err) {
			break
		}
		dest = filepath.Join(folder, fmt.Sprintf("%s (%d).mp4", base, n))
	}
	if err := copyFile(srcFile, dest); err != nil {
		writeErr(w, 500, "সেভ করা যায়নি — ফোল্ডারটি ঠিক আছে কিনা দেখুন")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "path": dest, "folder": folder})
}

func sanitizeFileName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == ' ', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		case r > 127: // keep Bengali etc.
			b.WriteRune(r)
		default:
			b.WriteRune(' ')
		}
	}
	out := strings.Join(strings.Fields(b.String()), " ")
	if len([]rune(out)) > 80 {
		out = string([]rune(out)[:80])
	}
	return strings.TrimSpace(out)
}
