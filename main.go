// ReelStudio AI — long video / live link থেকে AI হাইলাইট খুঁজে রিলস ও
// স্টোরি-সামারি ভিডিও বানানোর ডেস্কটপ অ্যাপ।
// Engine: yt-dlp (link download) + ffmpeg (analysis + render). UI: local web UI
// in a native WebView2 window. All data stays on this PC, encrypted at rest.
package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/index.html web/icon.png web/fonts web/fonts_ttf
var webFS embed.FS

//go:embed icon.ico
var iconICO []byte

var version = "1.0.0"

// buildCode is the internal build number (Android versionCode). The public
// version stays 1.0.0; the build number is what tells one build apart from
// another — it is shown in the app (login screen, Settings) and sent to
// /api/me and /api/health so a stale cached page can be identified.
// Set at build time: go build -ldflags "-X main.buildCode=4".
var buildCode = "0"

// Super-admin accounts are recognized by email hash only — the actual
// admin email addresses never appear in any shipped file or binary.
var superAdminEmailHashes = map[string]bool{
	"6fed535e30489e7274dea619d8b8a32810f297beaefda46f6fbc145c58eabfce": true,
	"0000af652c8a026aa87ce282bb80bd5c1a7fa1a33cf30a1423276be5d98e7135": true,
	"bb478e74bda61e6591d6375d09c6c165395ab538c9689eafe3f781f645dfbb33": true,
}

func isSuperAdminEmail(email string) bool {
	return superAdminEmailHashes[sha256Hex(strings.ToLower(strings.TrimSpace(email)))]
}

var (
	exeDir      string
	dataDir     string
	jobsDir     string
	outputRoot  string
	portable    bool
	fontPath    string
	ytdlpPath   string
	ffmpegPath  string
	store       *Store
	storeMu     sync.Mutex
	sessions    = map[string]int{} // token -> userID
	sessMu      sync.Mutex
	cancels     = map[int]context.CancelFunc{}
	cancelMu    sync.Mutex
	syncPassMem string // last cloud-sync password, memory only
)

// ---------- data model ----------

type UserSettings struct {
	Theme        string `json:"theme"`
	Accent       string `json:"accent"`
	Lang         string `json:"lang"`
	Eco          bool   `json:"eco"`
	NotifySound  bool   `json:"notifySound"`
	OutputFolder string `json:"outputFolder,omitempty"`
}

type WebAuthnCred struct {
	CredID string `json:"credId"` // base64url
	X      string `json:"x"`      // base64url
	Y      string `json:"y"`      // base64url
}

type User struct {
	ID             int           `json:"id"`
	Name           string        `json:"name"`
	Email          string        `json:"email"`
	PassHash       string        `json:"passHash"`
	Role           string        `json:"role"` // superadmin, admin, user
	Plan           string        `json:"plan"` // free, pro, agency
	PlanExpiry     string        `json:"planExpiry"`
	Suspended      bool          `json:"suspended"`
	CompFree       bool          `json:"compFree"` // admin-granted free access
	PinHash        string        `json:"pinHash,omitempty"`
	RecoveryHash   string        `json:"recoveryHash,omitempty"`
	MustChangePass bool          `json:"mustChangePass,omitempty"`
	WebAuthn       *WebAuthnCred `json:"webauthn,omitempty"`
	Settings       UserSettings  `json:"settings"`
	CreatedAt      string        `json:"createdAt"`
}

type Payment struct {
	ID         int    `json:"id"`
	UserID     int    `json:"userId"`
	UserEmail  string `json:"userEmail"`
	Plan       string `json:"plan"`
	Amount     int    `json:"amount"`
	Method     string `json:"method"` // bkash, nagad, stripe, card
	TrxID      string `json:"trxId"`
	Status     string `json:"status"` // pending, approved, rejected
	CreatedAt  string `json:"createdAt"`
	ReviewedBy string `json:"reviewedBy,omitempty"`
}

type Output struct {
	File    string  `json:"file"`
	Thumb   string  `json:"thumb"`
	Start   float64 `json:"start"`
	End     float64 `json:"end"`
	Score   float64 `json:"score"`
	Rank    int     `json:"rank"`
	Label   string  `json:"label"`
	Caption string  `json:"caption"`
}

type Job struct {
	ID            int          `json:"id"`
	UserID        int          `json:"userId"`
	SourceType    string       `json:"sourceType"` // url, file
	Source        string       `json:"source"`
	Title         string       `json:"title"`
	Platform      string       `json:"platform"`
	Mode          string       `json:"mode"` // reels, story, storyvideo
	Aspect        string       `json:"aspect"`
	Quality       int          `json:"quality"`
	StoryScenes   []StoryScene `json:"storyScenes,omitempty"`
	StoryVoice    string       `json:"storyVoice,omitempty"`
	StoryVoiceExt string       `json:"storyVoiceExt,omitempty"`
	StoryStyle    string       `json:"storyStyle,omitempty"`    // 2d (cartoon) or motion (motion graphics); storyvideo only
	MotionTemplate string      `json:"motionTemplate,omitempty"` // motion-graphics template id; storyvideo+motion only
	ReelLen       int          `json:"reelLen"`
	ReelCount     int          `json:"reelCount"`
	StoryMins     int          `json:"storyMins"`
	Fit           string       `json:"fit"` // crop, blurpad
	CropX         string       `json:"cropX"`
	MusicFile     string       `json:"musicFile,omitempty"`
	MusicVol      float64      `json:"musicVol"`
	KeepAudio     bool         `json:"keepAudio"`
	LogoFile      string       `json:"logoFile,omitempty"`
	LogoPos       string       `json:"logoPos"`
	LogoSize      int          `json:"logoSize"`
	LogoOpacity   float64      `json:"logoOpacity"`
	TextOverlay   string       `json:"textOverlay,omitempty"`
	TextPos       string       `json:"textPos"`
	LiveMinutes   int          `json:"liveMinutes"`
	Eco           bool         `json:"eco"`
	Subtitles     bool         `json:"subtitles"`
	SubLang       string       `json:"subLang"`
	SubFile       string       `json:"subFile,omitempty"`
	Transcript    string       `json:"transcript,omitempty"`
	Speed         float64      `json:"speed"`
	Zoom          bool         `json:"zoom"`
	Enhance       bool         `json:"enhance"`
	Fade          bool         `json:"fade"`
	SilenceCut    bool         `json:"silenceCut"`
	Status        string       `json:"status"` // queued, downloading, analyzing, rendering, done, error, cancelled
	Stage         string       `json:"stage"`
	Progress      float64      `json:"progress"`
	Error         string       `json:"error,omitempty"`
	Duration      float64      `json:"duration"`
	Energy        []float64    `json:"energy,omitempty"`
	Scenes        []float64    `json:"scenes,omitempty"`
	OutputDir     string       `json:"outputDir,omitempty"`
	OutputFolder  string       `json:"outputFolder,omitempty"` // per-job save folder override
	CropFrac      []float64    `json:"cropFrac,omitempty"`     // detected picture area inside black bars
	Streamed      bool         `json:"streamed"`               // analyzed directly from stream (no download)
	ETASeconds    int          `json:"etaSeconds"`             // server-estimated seconds remaining (0 = unknown)
	Outputs       []Output     `json:"outputs,omitempty"`
	CreatedAt     string       `json:"createdAt"`
	FinishedAt    string       `json:"finishedAt,omitempty"`
}

type Notif struct {
	ID     int    `json:"id"`
	UserID int    `json:"userId"`
	Kind   string `json:"kind"`
	Text   string `json:"text"`
	Read   bool   `json:"read"`
	At     string `json:"at"`
}

type PublishItem struct {
	ID          int    `json:"id"`
	UserID      int    `json:"userId"`
	JobID       int    `json:"jobId"`
	OutputIdx   int    `json:"outputIdx"`
	Platform    string `json:"platform"`
	Caption     string `json:"caption"`
	Hashtags    string `json:"hashtags"`
	ScheduledAt string `json:"scheduledAt"`
	Status      string `json:"status"` // queued, due, published
	Views       int    `json:"views"`
	Likes       int    `json:"likes"`
	Comments    int    `json:"comments"`
	CreatedAt   string `json:"createdAt"`
}

type Brand struct {
	UserID      int     `json:"userId"`
	LogoFile    string  `json:"logoFile,omitempty"`
	MusicFile   string  `json:"musicFile,omitempty"`
	TextOverlay string  `json:"textOverlay,omitempty"`
	LogoPos     string  `json:"logoPos"`
	LogoSize    int     `json:"logoSize"`
	LogoOpacity float64 `json:"logoOpacity"`
	MusicVol    float64 `json:"musicVol"`
	UpdatedAt   string  `json:"updatedAt"`
}

type GlobalSettings struct {
	BkashNumber string                `json:"bkashNumber"`
	NagadNumber string                `json:"nagadNumber"`
	StripeLink  string                `json:"stripeLink"`
	ProPrice    int                   `json:"proPrice"`
	AgencyPrice int                   `json:"agencyPrice"`
	SyncFolder  string                `json:"syncFolder"`
	Plans       map[string]PlanConfig `json:"plans,omitempty"`
}

type Store struct {
	Users        []User         `json:"users"`
	Payments     []Payment      `json:"payments"`
	Jobs         []Job          `json:"jobs"`
	Notifs       []Notif        `json:"notifs"`
	Publish      []PublishItem  `json:"publish"`
	Brands       []Brand        `json:"brands"`
	PendingLinks []string       `json:"pendingLinks"`
	Settings     GlobalSettings `json:"settings"`
	NextUserID   int            `json:"nextUserId"`
	NextJobID    int            `json:"nextJobId"`
	NextPayID    int            `json:"nextPayId"`
	NextNotifID  int            `json:"nextNotifId"`
	NextPubID    int            `json:"nextPubId"`
}

// ---------- crypto / store ----------

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func hashPassword(pass string) string {
	salt := randHex(16)
	h := sha256.Sum256([]byte(salt + "|" + pass))
	for i := 0; i < 50000; i++ {
		h = sha256.Sum256(h[:])
	}
	return salt + "$" + hex.EncodeToString(h[:])
}

func verifyPassword(pass, stored string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 2 {
		return false
	}
	h := sha256.Sum256([]byte(parts[0] + "|" + pass))
	for i := 0; i < 50000; i++ {
		h = sha256.Sum256(h[:])
	}
	return hex.EncodeToString(h[:]) == parts[1]
}

func deriveKey(pass string, salt []byte) []byte {
	buf := make([]byte, 0, len(salt)+len(pass))
	buf = append(buf, salt...)
	buf = append(buf, pass...)
	h := sha256.Sum256(buf)
	for i := 0; i < 100000; i++ {
		h = sha256.Sum256(h[:])
	}
	return h[:]
}

func machineKey() []byte {
	p := filepath.Join(dataDir, "key.bin")
	if b, err := os.ReadFile(p); err == nil && len(b) == 32 {
		return b
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	_ = os.WriteFile(p, b, 0o600)
	return b
}

func encryptWith(key, plain []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	_, _ = rand.Read(nonce)
	return g.Seal(nonce, nonce, plain, nil), nil
}

func decryptWith(key, data []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(data) < g.NonceSize() {
		return nil, fmt.Errorf("data too short")
	}
	return g.Open(nil, data[:g.NonceSize()], data[g.NonceSize():], nil)
}

func saveStoreLocked() {
	b, err := json.Marshal(store)
	if err != nil {
		return
	}
	enc, err := encryptWith(machineKey(), b)
	if err != nil {
		return
	}
	tmp := filepath.Join(dataDir, "store.enc.tmp")
	if err := os.WriteFile(tmp, enc, 0o600); err == nil {
		_ = os.Rename(tmp, filepath.Join(dataDir, "store.enc"))
	}
	if syncPassMem != "" && store.Settings.SyncFolder != "" {
		writeSyncBackupLocked()
	}
}

func loadStore() {
	store = &Store{
		Settings: GlobalSettings{
			BkashNumber: "01XXXXXXXXX",
			NagadNumber: "01XXXXXXXXX",
			ProPrice:    499,
			AgencyPrice: 1499,
		},
		NextUserID: 1, NextJobID: 1, NextPayID: 1, NextNotifID: 1, NextPubID: 1,
	}
	b, err := os.ReadFile(filepath.Join(dataDir, "store.enc"))
	if err != nil {
		return
	}
	plain, err := decryptWith(machineKey(), b)
	if err != nil {
		log.Printf("store decrypt failed: %v", err)
		return
	}
	var s Store
	if err := json.Unmarshal(plain, &s); err == nil {
		store = &s
	}
	if store.NextUserID == 0 {
		store.NextUserID = 1
	}
	if store.NextJobID == 0 {
		store.NextJobID = 1
	}
	if store.NextPayID == 0 {
		store.NextPayID = 1
	}
	if store.NextNotifID == 0 {
		store.NextNotifID = 1
	}
	if store.NextPubID == 0 {
		store.NextPubID = 1
	}
}

// ---------- plans / entitlement ----------

func effectivePlan(u *User) string {
	if u.Role == "superadmin" {
		return "agency"
	}
	if u.CompFree {
		return "agency"
	}
	if u.PlanExpiry != "" {
		if exp, err := time.Parse("2006-01-02", u.PlanExpiry); err == nil && time.Now().After(exp.Add(24*time.Hour)) {
			return "free"
		}
	}
	if u.Plan == "" {
		return "free"
	}
	return u.Plan
}

func storyAllowed(u *User) bool {
	return u.Role == "superadmin" || planConfigFor(u).Story
}

type Limits struct {
	DailyJobs  int
	MaxReels   int
	MaxQuality int
	Story      bool
}

func limitsFor(u *User) Limits {
	c := planConfigFor(u)
	return Limits{DailyJobs: c.DailyJobs, MaxReels: c.MaxReels, MaxQuality: c.MaxQuality, Story: c.Story}
}

func notifyLocked(userID int, kind, text string) {
	store.Notifs = append(store.Notifs, Notif{
		ID: store.NextNotifID, UserID: userID, Kind: kind, Text: text,
		At: time.Now().Format("2006-01-02 15:04"),
	})
	store.NextNotifID++
	if len(store.Notifs) > 500 {
		store.Notifs = store.Notifs[len(store.Notifs)-500:]
	}
}

func findUser(id int) *User {
	for i := range store.Users {
		if store.Users[i].ID == id {
			return &store.Users[i]
		}
	}
	return nil
}

func findUserByEmail(email string) *User {
	email = strings.ToLower(strings.TrimSpace(email))
	for i := range store.Users {
		if store.Users[i].Email == email {
			return &store.Users[i]
		}
	}
	return nil
}

func findJob(id int) *Job {
	for i := range store.Jobs {
		if store.Jobs[i].ID == id {
			return &store.Jobs[i]
		}
	}
	return nil
}

func publicUser(u *User) map[string]any {
	return map[string]any{
		"id": u.ID, "name": u.Name, "email": u.Email, "role": u.Role,
		"plan": effectivePlan(u), "rawPlan": u.Plan, "planExpiry": u.PlanExpiry,
		"suspended": u.Suspended, "compFree": u.CompFree,
		"storyAllowed": storyAllowed(u), "limits": limitsFor(u), "features": featuresFor(u),
		"hasPin": u.PinHash != "", "hasBiometric": u.WebAuthn != nil,
		"hasRecoveryCode": u.RecoveryHash != "", "mustChangePass": u.MustChangePass,
		"settings": u.Settings, "createdAt": u.CreatedAt,
	}
}

// ---------- http helpers ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// API responses are never cached: a stale /api/me must never decide
	// whether the login screen or the app shows.
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}

func authUser(r *http.Request) *User {
	c, err := r.Cookie("rs_session")
	if err != nil {
		return nil
	}
	sessMu.Lock()
	uid, ok := sessions[c.Value]
	sessMu.Unlock()
	if !ok {
		return nil
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	u := findUser(uid)
	if u == nil || u.Suspended {
		return nil
	}
	cp := *u
	return &cp
}

func setSession(w http.ResponseWriter, userID int) {
	tok := randHex(32)
	sessMu.Lock()
	sessions[tok] = userID
	sessMu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: "rs_session", Value: tok, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, MaxAge: 30 * 24 * 3600,
	})
}

func isAdmin(u *User) bool { return u.Role == "admin" || u.Role == "superadmin" }

func platformOf(url string) string {
	l := strings.ToLower(url)
	switch {
	case strings.Contains(l, "youtube.com") || strings.Contains(l, "youtu.be"):
		return "YouTube"
	case strings.Contains(l, "facebook.com") || strings.Contains(l, "fb.watch"):
		return "Facebook"
	case strings.Contains(l, "instagram.com"):
		return "Instagram"
	case strings.Contains(l, "tiktok.com"):
		return "TikTok"
	case strings.Contains(l, "vimeo.com"):
		return "Vimeo"
	default:
		return "Web"
	}
}

// ---------- main ----------

func findTool(name string) string {
	if name == "ffmpeg" {
		if p := os.Getenv("RS_FFMPEG"); p != "" {
			return p
		}
	}
	if name == "yt-dlp" {
		if p := os.Getenv("RS_YTDLP"); p != "" {
			return p
		}
	}
	for _, cand := range []string{
		filepath.Join(exeDir, name+".exe"),
		filepath.Join(exeDir, name),
		filepath.Join(exeDir, name+"_linux"),
	} {
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	return ""
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	hideWindow(cmd)
	_ = cmd.Start()
}

func openFolderPath(dir string) {
	if runtime.GOOS == "android" {
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("explorer", dir)
	case "darwin":
		cmd = exec.Command("open", dir)
	default:
		cmd = exec.Command("xdg-open", dir)
	}
	hideWindow(cmd)
	_ = cmd.Start()
}

func listenFree(port int) (net.Listener, error) {
	for p := port; p < port+20; p++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err == nil {
			return ln, nil
		}
	}
	return net.Listen("tcp", "127.0.0.1:0")
}

func main() {
	port := flag.Int("port", 8770, "port to listen on")
	noBrowser := flag.Bool("no-browser", false, "do not open any window on start")
	browserMode := flag.Bool("browser", false, "open in the browser instead of the desktop window")
	dataFlag := flag.String("data", "", "data folder (testing)")
	flag.Parse()

	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
	} else {
		exeDir, _ = os.Getwd()
	}
	// Portable mode: portable.txt beside the exe (or RS_PORTABLE=1) keeps
	// all data and outputs inside the exe folder — no install needed.
	if _, err := os.Stat(filepath.Join(exeDir, "portable.txt")); err == nil || os.Getenv("RS_PORTABLE") == "1" {
		portable = true
	}
	home, _ := os.UserHomeDir()
	if *dataFlag != "" {
		dataDir = *dataFlag
	} else if portable {
		dataDir = filepath.Join(exeDir, "data")
	} else if la := os.Getenv("LOCALAPPDATA"); la != "" {
		dataDir = filepath.Join(la, "ReelStudio")
	} else {
		dataDir = filepath.Join(home, ".reelstudio")
	}
	jobsDir = filepath.Join(dataDir, "jobs")
	if envOut := os.Getenv("RS_OUTPUT_ROOT"); envOut != "" {
		outputRoot = envOut
	} else if portable {
		outputRoot = filepath.Join(exeDir, "Videos")
	} else {
		outputRoot = filepath.Join(home, "Videos", "ReelStudio")
		if _, err := os.Stat(filepath.Join(home, "Videos")); err != nil {
			outputRoot = filepath.Join(home, "Downloads", "ReelStudio")
		}
	}
	_ = os.MkdirAll(jobsDir, 0o755)
	_ = os.MkdirAll(outputRoot, 0o755)

	if lf, err := os.OpenFile(filepath.Join(dataDir, "app.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		log.SetOutput(lf)
	}
	// extract bundled font for burned-in text
	fontPath = filepath.Join(dataDir, "HindSiliguri.ttf")
	if b, err := webFS.ReadFile("web/fonts_ttf/HindSiliguri.ttf"); err == nil {
		_ = os.WriteFile(fontPath, b, 0o644)
	}
	ytdlpPath = findTool("yt-dlp")
	ffmpegPath = findTool("ffmpeg")
	go detectEncoder() // warm up GPU-encoder probe in background
	log.Printf("ReelStudio %s starting. data=%s yt-dlp=%s ffmpeg=%s", version, dataDir, ytdlpPath, ffmpegPath)

	loadStore()
	processEmergencyReset()
	// resume interrupted jobs (offline-safe queue)
	storeMu.Lock()
	for i := range store.Jobs {
		st := store.Jobs[i].Status
		if st == "downloading" || st == "analyzing" || st == "rendering" {
			store.Jobs[i].Status = "queued"
			store.Jobs[i].Stage = "আবার শুরু হবে (অটো রিজিউম)"
			store.Jobs[i].Progress = 0
		}
	}
	saveStoreLocked()
	storeMu.Unlock()

	go workerLoop()
	go publishSchedulerLoop()

	mux := http.NewServeMux()
	if fontsFS, err := fs.Sub(webFS, "web/fonts"); err == nil {
		mux.Handle("/fonts/", http.StripPrefix("/fonts/", http.FileServer(http.FS(fontsFS))))
	}
	mux.HandleFunc("/icon.png", func(w http.ResponseWriter, r *http.Request) {
		b, _ := webFS.ReadFile("web/icon.png")
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "max-age=86400")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		b, _ := webFS.ReadFile("web/icon.png")
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		b, _ := webFS.ReadFile("web/index.html")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// The app shell must never be served from cache: an Android WebView
		// kept showing the previous build's page (old bottom nav) after an
		// APK update because this response carried no cache headers.
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("Expires", "0")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "app": "ReelStudio", "version": version, "build": buildCode, "portable": portable})
	})
	mux.HandleFunc("POST /api/register", handleRegister)
	mux.HandleFunc("POST /api/login", handleLogin)
	mux.HandleFunc("POST /api/auth/recover", handleRecover)
	mux.HandleFunc("POST /api/auth/change-password", handleChangePassword)
	mux.HandleFunc("POST /api/auth/recovery/regenerate", handleRegenerateRecovery)
	mux.HandleFunc("POST /api/admin/users/{id}/reset-password", handleAdminResetPassword)
	mux.HandleFunc("POST /api/logout", handleLogout)
	mux.HandleFunc("GET /api/me", handleMe)
	mux.HandleFunc("POST /api/settings", handleUserSettings)
	mux.HandleFunc("POST /api/settings/pick-folder", handlePickFolder)
	mux.HandleFunc("POST /api/ext/open-page", handleOpenExtPage)
	mux.HandleFunc("POST /api/settings/open-folder", handleOpenOutputFolder)
	mux.HandleFunc("POST /api/jobs/{id}/outputs/{idx}/save", handleSaveOutputTo)
	mux.HandleFunc("POST /api/pin/set", handlePinSet)
	mux.HandleFunc("POST /api/pin/unlock", handlePinUnlock)
	mux.HandleFunc("GET /api/notifications", handleNotifs)
	mux.HandleFunc("POST /api/notifications/read", handleNotifsRead)
	mux.HandleFunc("POST /api/jobs", handleCreateJob)
	mux.HandleFunc("POST /api/jobs/batch", handleBatchJobs)
	mux.HandleFunc("POST /api/jobs/{id}/captions", handleCaptions)
	mux.HandleFunc("POST /api/jobs/{id}/outputs/{idx}/thumbnail", handleMakeThumbnail)
	mux.HandleFunc("GET /api/jobs/{id}/outputs/{idx}/thumbnail", handleGetThumbnail)
	mux.HandleFunc("GET /api/engine", handleEngineInfo)
	mux.HandleFunc("POST /api/engine/update", handleEngineUpdate)
	mux.HandleFunc("GET /api/admin/plans", handleAdminGetPlans)
	mux.HandleFunc("POST /api/admin/plans", handleAdminSavePlans)
	mux.HandleFunc("GET /api/brand", handleGetBrand)
	mux.HandleFunc("POST /api/brand", handleSaveBrand)
	mux.HandleFunc("GET /api/jobs", handleListJobs)
	mux.HandleFunc("GET /api/jobs/{id}", handleGetJob)
	mux.HandleFunc("POST /api/jobs/{id}/cancel", handleCancelJob)
	mux.HandleFunc("POST /api/jobs/{id}/retry", handleRetryJob)
	mux.HandleFunc("DELETE /api/jobs/{id}", handleDeleteJob)
	mux.HandleFunc("POST /api/jobs/{id}/rerender", handleRerender)
	mux.HandleFunc("GET /api/jobs/{id}/outputs/{idx}/stream", handleOutputStream)
	mux.HandleFunc("GET /api/jobs/{id}/outputs/{idx}/download", handleOutputDownload)
	mux.HandleFunc("GET /api/jobs/{id}/outputs/{idx}/thumb", handleOutputThumb)
	mux.HandleFunc("POST /api/jobs/{id}/openfolder", handleOpenJobFolder)
	mux.HandleFunc("GET /api/plans", handlePlans)
	mux.HandleFunc("POST /api/payments", handleSubmitPayment)
	mux.HandleFunc("GET /api/payments/mine", handleMyPayments)
	mux.HandleFunc("GET /api/admin/users", handleAdminUsers)
	mux.HandleFunc("POST /api/admin/users/{id}", handleAdminUpdateUser)
	mux.HandleFunc("GET /api/admin/payments", handleAdminPayments)
	mux.HandleFunc("POST /api/admin/payments/{id}/review", handleAdminReviewPayment)
	mux.HandleFunc("GET /api/admin/settings", handleAdminGetSettings)
	mux.HandleFunc("POST /api/admin/settings", handleAdminSaveSettings)
	mux.HandleFunc("GET /api/admin/stats", handleAdminStats)
	mux.HandleFunc("POST /api/publish", handleCreatePublish)
	mux.HandleFunc("GET /api/publish", handleListPublish)
	mux.HandleFunc("POST /api/publish/{id}/done", handlePublishDone)
	mux.HandleFunc("POST /api/publish/{id}/stats", handlePublishStats)
	mux.HandleFunc("DELETE /api/publish/{id}", handleDeletePublish)
	mux.HandleFunc("GET /api/analytics", handleAnalytics)
	mux.HandleFunc("POST /api/backup/export", handleBackupExport)
	mux.HandleFunc("POST /api/backup/import", handleBackupImport)
	mux.HandleFunc("POST /api/backup/sync", handleBackupSync)
	mux.HandleFunc("POST /api/webauthn/register/begin", handleWebAuthnRegisterBegin)
	mux.HandleFunc("POST /api/webauthn/register/finish", handleWebAuthnRegisterFinish)
	mux.HandleFunc("POST /api/webauthn/login/begin", handleWebAuthnLoginBegin)
	mux.HandleFunc("POST /api/webauthn/login/finish", handleWebAuthnLoginFinish)
	mux.HandleFunc("POST /api/ext/job", handleExtJob)
	mux.HandleFunc("GET /api/pending-links", handlePendingLinks)
	mux.HandleFunc("POST /api/pending-links/clear", handleClearPendingLinks)
	registerStoryRoutes(mux)
	mux.HandleFunc("POST /api/quit", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true})
		go func() { time.Sleep(300 * time.Millisecond); os.Exit(0) }()
	})

	ln, err := listenFree(*port)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port
	url := fmt.Sprintf("http://localhost:%d/", actualPort)
	log.Printf("ReelStudio UI at %s", url)
	fmt.Println("ReelStudio running at", url)
	go func() { log.Fatal(http.Serve(ln, cors(mux))) }()
	runUI(url, *noBrowser, *browserMode)
}

func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---------- auth handlers ----------

type authReq struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

func handleRegister(w http.ResponseWriter, r *http.Request) {
	var req authReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || !strings.Contains(req.Email, "@") || len(req.Password) < 6 {
		writeErr(w, 400, "নাম, সঠিক ইমেইল ও কমপক্ষে ৬ অক্ষরের পাসওয়ার্ড দিন")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	if findUserByEmail(req.Email) != nil {
		writeErr(w, 409, "এই ইমেইলে আগেই অ্যাকাউন্ট আছে — লগইন করুন")
		return
	}
	role := "user"
	plan := "free"
	if isSuperAdminEmail(req.Email) {
		role = "superadmin"
		plan = "agency"
	}
	recoveryCode := genRecoveryCode()
	u := User{
		ID: store.NextUserID, Name: req.Name, Email: req.Email,
		PassHash: hashPassword(req.Password), RecoveryHash: hashRecoveryCode(recoveryCode), Role: role, Plan: plan,
		Settings:  UserSettings{Theme: "light", Accent: "#0b7cff", Lang: "bn", NotifySound: true},
		CreatedAt: time.Now().Format("2006-01-02"),
	}
	store.NextUserID++
	store.Users = append(store.Users, u)
	notifyLocked(u.ID, "welcome", "ReelStudio-তে স্বাগতম! প্রথম ভিডিও লিংক দিয়ে ৪টি ফ্রি রিলস বানিয়ে দেখুন।")
	saveStoreLocked()
	setSession(w, u.ID)
	infoPath := writeAccountInfoFile(&u, recoveryCode)
	writeJSON(w, 200, map[string]any{"user": publicUser(&u), "recoveryCode": recoveryCode, "accountInfoPath": infoPath})
}

func handleLogin(w http.ResponseWriter, r *http.Request) {
	var req authReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	u := findUserByEmail(req.Email)
	if u == nil || !verifyPassword(req.Password, u.PassHash) {
		writeErr(w, 401, "ইমেইল বা পাসওয়ার্ড ভুল")
		return
	}
	if u.Suspended {
		writeErr(w, 403, "আপনার অ্যাকাউন্ট সাময়িকভাবে বন্ধ করা হয়েছে। অ্যাডমিনের সাথে যোগাযোগ করুন।")
		return
	}
	setSession(w, u.ID)
	writeJSON(w, 200, map[string]any{"user": publicUser(u)})
}

func handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("rs_session"); err == nil {
		sessMu.Lock()
		delete(sessions, c.Value)
		sessMu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: "rs_session", Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func handleMe(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeJSON(w, 200, map[string]any{"user": nil, "version": version, "build": buildCode, "outputRoot": outputRoot, "defaultOutputRoot": outputRoot, "dataDir": dataDir})
		return
	}
	writeJSON(w, 200, map[string]any{"user": publicUser(u), "version": version, "build": buildCode, "outputRoot": outputRootFor(u), "defaultOutputRoot": outputRoot, "dataDir": dataDir})
}

func handleUserSettings(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	var s UserSettings
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	real := findUser(u.ID)
	if real == nil {
		writeErr(w, 404, "ইউজার পাওয়া যায়নি")
		return
	}
	if s.Theme != "light" {
		s.Theme = "dark"
	}
	if s.Lang != "en" {
		s.Lang = "bn"
	}
	if s.Accent == "" {
		s.Accent = "#8b5cf6"
	}
	norm, nerr := normalizeOutputPath(s.OutputFolder)
	if nerr != nil {
		writeErr(w, 400, nerr.Error())
		return
	}
	if norm != "" {
		if err := ensureWritableDir(norm); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
	}
	s.OutputFolder = norm
	real.Settings = s
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"user": publicUser(real)})
}

func handlePinSet(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	var req struct {
		Pin string `json:"pin"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	storeMu.Lock()
	defer storeMu.Unlock()
	real := findUser(u.ID)
	if req.Pin == "" {
		real.PinHash = ""
	} else {
		if len(req.Pin) < 4 || len(req.Pin) > 8 {
			writeErr(w, 400, "PIN ৪–৮ সংখ্যার হতে হবে")
			return
		}
		real.PinHash = hashPassword(req.Pin)
	}
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"ok": true, "hasPin": real.PinHash != ""})
}

func handlePinUnlock(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	var req struct {
		Pin string `json:"pin"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if u.PinHash == "" || verifyPassword(req.Pin, u.PinHash) {
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	writeErr(w, 401, "PIN ভুল")
}

func handleNotifs(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	var out []Notif
	for _, n := range store.Notifs {
		if n.UserID == u.ID {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	if len(out) > 50 {
		out = out[:50]
	}
	unread := 0
	for _, n := range out {
		if !n.Read {
			unread++
		}
	}
	writeJSON(w, 200, map[string]any{"notifications": out, "unread": unread})
}

func handleNotifsRead(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	for i := range store.Notifs {
		if store.Notifs[i].UserID == u.ID {
			store.Notifs[i].Read = true
		}
	}
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func handleExtJob(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !strings.HasPrefix(strings.ToLower(req.URL), "http") {
		writeErr(w, 400, "সঠিক লিংক দিন")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	// avoid duplicates
	for _, p := range store.PendingLinks {
		if p == req.URL {
			writeJSON(w, 200, map[string]any{"ok": true, "pending": len(store.PendingLinks)})
			return
		}
	}
	store.PendingLinks = append(store.PendingLinks, req.URL)
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"ok": true, "pending": len(store.PendingLinks)})
}

func handlePendingLinks(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	writeJSON(w, 200, map[string]any{"links": store.PendingLinks})
}

func handleClearPendingLinks(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	store.PendingLinks = nil
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"ok": true})
}

// b64url helpers used by webauthn
func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
func b64urlDecode(s string) ([]byte, error) {
	s = strings.TrimRight(s, "=")
	return base64.RawURLEncoding.DecodeString(s)
}

var _ = bytes.MinRead
var _ = strconv.Itoa
