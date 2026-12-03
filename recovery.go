package main

// Password recovery, three ways so nobody is ever locked out:
//  1. Recovery code — shown once at registration (and on regeneration);
//     only its SHA-256 hash is stored. Login page → "পাসওয়ার্ড ভুলে
//     গেছেন?" → email + code + new password. The code rotates after use.
//  2. Admin reset — an admin/superadmin resets a user's password from
//     the admin panel and gets a one-time temporary password to share.
//  3. Owner emergency reset — whoever owns the PC can create
//     password-reset.txt (containing the account email) in the app data
//     folder; on next start the app writes a temporary password to
//     password-reset-result.txt and deletes the request file. This does
//     not weaken security: anyone with access to that folder could
//     already delete the local store and re-register.

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const recoveryAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // no 0/O/1/I

func genRecoveryCode() string {
	raw := randHex(32)
	var chars []byte
	for i := 0; i+1 < len(raw) && len(chars) < 16; i += 2 {
		n, _ := strconv.ParseUint(raw[i:i+2], 16, 8)
		chars = append(chars, recoveryAlphabet[int(n)%len(recoveryAlphabet)])
	}
	s := string(chars)
	return s[0:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:16]
}

func normalizeRecoveryCode(code string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(code) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func hashRecoveryCode(code string) string {
	h := sha256Hex(normalizeRecoveryCode(code))
	return h
}

func genTempPassword() string {
	raw := randHex(16)
	var chars []byte
	for i := 0; i+1 < len(raw) && len(chars) < 10; i += 2 {
		n, _ := strconv.ParseUint(raw[i:i+2], 16, 8)
		chars = append(chars, recoveryAlphabet[int(n)%len(recoveryAlphabet)])
	}
	return string(chars)
}

func dropSessionsFor(userID int, keep string) {
	sessMu.Lock()
	for tok, uid := range sessions {
		if uid == userID && tok != keep {
			delete(sessions, tok)
		}
	}
	sessMu.Unlock()
}

// ---------- recovery attempt throttling ----------

type recoverAttempt struct {
	fails int
	until time.Time
}

var (
	recoverMu       sync.Mutex
	recoverAttempts = map[string]*recoverAttempt{}
)

func recoverLocked(email string) bool {
	recoverMu.Lock()
	defer recoverMu.Unlock()
	a := recoverAttempts[email]
	return a != nil && time.Now().Before(a.until)
}

func recoverFailed(email string) {
	recoverMu.Lock()
	defer recoverMu.Unlock()
	a := recoverAttempts[email]
	if a == nil {
		a = &recoverAttempt{}
		recoverAttempts[email] = a
	}
	a.fails++
	if a.fails >= 5 {
		a.until = time.Now().Add(15 * time.Minute)
		a.fails = 0
	}
}

func recoverSucceeded(email string) {
	recoverMu.Lock()
	delete(recoverAttempts, email)
	recoverMu.Unlock()
}

// ---------- account info file ----------

// writeAccountInfoFile saves the user's recovery code as a text file in
// the install folder (falling back to the data folder), so the user can
// always find it. The password itself is never written anywhere — the
// recovery code resets it safely. Returns the path written, "" on failure.
func writeAccountInfoFile(u *User, code string) string {
	safe := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		return '_'
	}, strings.ToLower(u.Email))
	name := "ReelStudio-Account-" + safe + ".txt"
	content := fmt.Sprintf("ReelStudio AI — আমার অ্যাকাউন্ট তথ্য\n================================\nনাম: %s\nইমেইল: %s\nরিকভারি কোড: %s\nতৈরি: %s\n\nপাসওয়ার্ড ভুলে গেলে:\n1. ReelStudio খুলুন, লগইন পেজে \"পাসওয়ার্ড ভুলে গেছেন?\" চাপুন\n2. ইমেইল ও এই রিকভারি কোড দিয়ে নতুন পাসওয়ার্ড সেট করুন\n3. রিসেটের পর নতুন কোড আসবে — এই ফাইলটি তখন আপডেট হয়ে যাবে\n\nনিরাপত্তার জন্য আপনার পাসওয়ার্ড এই ফাইলে লেখা হয় না — রিকভারি কোড দিয়েই পাসওয়ার্ড বদলানো যায়।\nএই ফাইলটি অন্য কাউকে দেবেন না।\n",
		u.Name, u.Email, code, time.Now().Format("2006-01-02 15:04"))
	for _, dir := range []string{exeDir, dataDir} {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err == nil {
			return p
		}
	}
	return ""
}

// ---------- handlers ----------

func handleRecover(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email       string `json:"email"`
		Code        string `json:"code"`
		NewPassword string `json:"newPassword"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if len(req.NewPassword) < 6 {
		writeErr(w, 400, "নতুন পাসওয়ার্ড কমপক্ষে ৬ অক্ষরের হতে হবে")
		return
	}
	if recoverLocked(email) {
		writeErr(w, 429, "অনেকবার ভুল চেষ্টা হয়েছে — ১৫ মিনিট পর আবার চেষ্টা করুন")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	u := findUserByEmail(email)
	ok := u != nil && u.RecoveryHash != "" &&
		subtle.ConstantTimeCompare([]byte(hashRecoveryCode(req.Code)), []byte(u.RecoveryHash)) == 1
	if !ok {
		recoverFailed(email)
		writeErr(w, 401, "ইমেইল বা রিকভারি কোড মিলছে না")
		return
	}
	recoverSucceeded(email)
	u.PassHash = hashPassword(req.NewPassword)
	u.MustChangePass = false
	newCode := genRecoveryCode()
	u.RecoveryHash = hashRecoveryCode(newCode)
	saveStoreLocked()
	dropSessionsFor(u.ID, "")
	notifyLocked(u.ID, "security", "আপনার পাসওয়ার্ড রিকভারি কোড দিয়ে রিসেট করা হয়েছে।")
	saveStoreLocked()
	infoPath := writeAccountInfoFile(u, newCode)
	writeJSON(w, 200, map[string]any{"ok": true, "recoveryCode": newCode, "accountInfoPath": infoPath})
}

func handleChangePassword(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	if len(req.New) < 6 {
		writeErr(w, 400, "নতুন পাসওয়ার্ড কমপক্ষে ৬ অক্ষরের হতে হবে")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	real := findUser(u.ID)
	if real == nil || !verifyPassword(req.Current, real.PassHash) {
		writeErr(w, 401, "বর্তমান পাসওয়ার্ড মিলছে না")
		return
	}
	real.PassHash = hashPassword(req.New)
	real.MustChangePass = false
	saveStoreLocked()
	keep := ""
	if c, err := r.Cookie("rs_session"); err == nil {
		keep = c.Value
	}
	dropSessionsFor(real.ID, keep)
	writeJSON(w, 200, map[string]any{"ok": true, "user": publicUser(real)})
}

func handleRegenerateRecovery(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	storeMu.Lock()
	defer storeMu.Unlock()
	real := findUser(u.ID)
	if real == nil || !verifyPassword(req.Password, real.PassHash) {
		writeErr(w, 401, "পাসওয়ার্ড মিলছে না")
		return
	}
	code := genRecoveryCode()
	real.RecoveryHash = hashRecoveryCode(code)
	saveStoreLocked()
	infoPath := writeAccountInfoFile(real, code)
	writeJSON(w, 200, map[string]any{"ok": true, "recoveryCode": code, "accountInfoPath": infoPath, "user": publicUser(real)})
}

func handleAdminResetPassword(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil || (u.Role != "admin" && u.Role != "superadmin") {
		writeErr(w, 403, "অ্যাডমিন অ্যাক্সেস নেই")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	storeMu.Lock()
	defer storeMu.Unlock()
	target := findUser(id)
	if target == nil {
		writeErr(w, 404, "ইউজার পাওয়া যায়নি")
		return
	}
	if target.Role == "superadmin" && u.Role != "superadmin" {
		writeErr(w, 403, "সুপার অ্যাডমিনের পাসওয়ার্ড শুধু সুপার অ্যাডমিন রিসেট করতে পারবেন")
		return
	}
	temp := genTempPassword()
	target.PassHash = hashPassword(temp)
	target.MustChangePass = true
	saveStoreLocked()
	dropSessionsFor(target.ID, "")
	notifyLocked(target.ID, "security", "অ্যাডমিন আপনার পাসওয়ার্ড রিসেট করেছেন। অস্থায়ী পাসওয়ার্ড দিয়ে লগইন করে নতুন পাসওয়ার্ড সেট করুন।")
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"ok": true, "tempPassword": temp, "email": target.Email})
}

// ---------- owner emergency reset (data-folder file) ----------

func processEmergencyReset() {
	reqPath := filepath.Join(dataDir, "password-reset.txt")
	b, err := os.ReadFile(reqPath)
	if err != nil {
		return
	}
	email := strings.ToLower(strings.TrimSpace(strings.Split(string(b), "\n")[0]))
	resultPath := filepath.Join(dataDir, "password-reset-result.txt")
	_ = os.Remove(reqPath)
	storeMu.Lock()
	defer storeMu.Unlock()
	u := findUserByEmail(email)
	if u == nil {
		_ = os.WriteFile(resultPath, []byte(fmt.Sprintf("ReelStudio জরুরি পাসওয়ার্ড রিসেট\nএই ইমেইলে কোনো অ্যাকাউন্ট পাওয়া যায়নি: %s\nইমেইলটি ঠিক লিখে password-reset.txt ফাইলটি আবার তৈরি করে অ্যাপ রিস্টার্ট করুন।\n", email)), 0o600)
		log.Printf("emergency reset: no account for %s", email)
		return
	}
	temp := genTempPassword()
	u.PassHash = hashPassword(temp)
	u.MustChangePass = true
	saveStoreLocked()
	dropSessionsFor(u.ID, "")
	msg := fmt.Sprintf("ReelStudio জরুরি পাসওয়ার্ড রিসেট সম্পন্ন\nইমেইল: %s\nঅস্থায়ী পাসওয়ার্ড: %s\n\nএই পাসওয়ার্ড দিয়ে লগইন করুন — অ্যাপ নিজে নতুন পাসওয়ার্ড সেট করতে বলবে।\nলগইনের পর এই ফাইলটি মুছে ফেলুন।\n", email, temp)
	_ = os.WriteFile(resultPath, []byte(msg), 0o600)
	log.Printf("emergency reset done for %s", email)
}
