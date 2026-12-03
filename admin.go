package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---------- plans & payments ----------

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		return "-" + string(b)
	}
	return string(b)
}

func joinComma(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += ", "
		}
		out += p
	}
	return out
}

func handlePlans(w http.ResponseWriter, r *http.Request) {
	storeMu.Lock()
	defer storeMu.Unlock()
	s := store.Settings
	cfg := planConfigs()
	featText := func(c PlanConfig) []string {
		daily := "আনলিমিটেড ভিডিও"
		if c.DailyJobs < 9999 {
			daily = "দিনে " + itoa(c.DailyJobs) + "টি ভিডিও"
		}
		out := []string{"প্রতি ভিডিওতে " + itoa(c.MaxReels) + "টি রিলস", daily, itoa(c.MaxQuality) + "p কোয়ালিটি"}
		if c.Story {
			out = append(out, "স্টোরি সামারি — ৩ ঘণ্টার মুভি থেকেও মূল অংশের ভিডিও")
		}
		f := c.Features
		var on []string
		if f.Subtitles {
			on = append(on, "সাবটাইটেল")
		}
		if f.Music {
			on = append(on, "মিউজিক")
		}
		if f.Logo {
			on = append(on, "লোগো")
		}
		if f.AICaption {
			on = append(on, "AI ক্যাপশন")
		}
		if f.Effects {
			on = append(on, "ইফেক্ট")
		}
		if f.Batch {
			on = append(on, "ব্যাচ মোড")
		}
		if len(on) > 0 {
			out = append(out, "ফিচার: "+joinComma(on))
		}
		return out
	}
	writeJSON(w, 200, map[string]any{
		"plans": []map[string]any{
			{"id": "free", "name": "Free", "price": 0, "features": featText(cfg["free"])},
			{"id": "pro", "name": "Pro", "price": s.ProPrice, "features": featText(cfg["pro"])},
			{"id": "agency", "name": "Agency Unlimited", "price": s.AgencyPrice, "features": featText(cfg["agency"])},
		},
		"payment": map[string]any{
			"bkashNumber": s.BkashNumber, "nagadNumber": s.NagadNumber, "stripeLink": s.StripeLink,
		},
	})
}

func handleSubmitPayment(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	var req struct {
		Plan   string `json:"plan"`
		Method string `json:"method"`
		TrxID  string `json:"trxId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	if req.Plan != "pro" && req.Plan != "agency" {
		writeErr(w, 400, "প্ল্যান বেছে নিন")
		return
	}
	if strings.TrimSpace(req.TrxID) == "" {
		writeErr(w, 400, "পেমেন্টের TrxID / রেফারেন্স দিন")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	amount := store.Settings.ProPrice
	if req.Plan == "agency" {
		amount = store.Settings.AgencyPrice
	}
	p := Payment{
		ID: store.NextPayID, UserID: u.ID, UserEmail: u.Email, Plan: req.Plan,
		Amount: amount, Method: req.Method, TrxID: strings.TrimSpace(req.TrxID),
		Status: "pending", CreatedAt: time.Now().Format("2006-01-02 15:04"),
	}
	store.NextPayID++
	store.Payments = append(store.Payments, p)
	// notify admins
	for _, adm := range store.Users {
		if isAdmin(&adm) {
			notifyLocked(adm.ID, "payment", fmt.Sprintf("নতুন পেমেন্ট যাচাই বাকি: %s — %s (%d৳, TrxID %s)", u.Email, req.Plan, amount, p.TrxID))
		}
	}
	notifyLocked(u.ID, "payment", "পেমেন্ট জমা হয়েছে — অ্যাডমিন যাচাই করলেই প্ল্যান চালু হবে।")
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"payment": p})
}

func handleMyPayments(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	var out []Payment
	for _, p := range store.Payments {
		if p.UserID == u.ID {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	writeJSON(w, 200, map[string]any{"payments": out})
}

// ---------- admin ----------

func requireAdmin(w http.ResponseWriter, r *http.Request) *User {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return nil
	}
	if !isAdmin(u) {
		writeErr(w, 403, "শুধু অ্যাডমিনদের জন্য")
		return nil
	}
	return u
}

func handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	if requireAdmin(w, r) == nil {
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	var out []map[string]any
	for i := range store.Users {
		u := &store.Users[i]
		jobs := 0
		for _, j := range store.Jobs {
			if j.UserID == u.ID {
				jobs++
			}
		}
		m := publicUser(u)
		m["jobs"] = jobs
		out = append(out, m)
	}
	writeJSON(w, 200, map[string]any{"users": out})
}

func handleAdminUpdateUser(w http.ResponseWriter, r *http.Request) {
	adm := requireAdmin(w, r)
	if adm == nil {
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	var req struct {
		Plan       *string `json:"plan"`
		Role       *string `json:"role"`
		Suspended  *bool   `json:"suspended"`
		CompFree   *bool   `json:"compFree"`
		ExpiryDays *int    `json:"expiryDays"`
		StopSub    bool    `json:"stopSubscription"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	u := findUser(id)
	if u == nil {
		writeErr(w, 404, "ইউজার পাওয়া যায়নি")
		return
	}
	if u.Role == "superadmin" && adm.Role != "superadmin" {
		writeErr(w, 403, "সুপার অ্যাডমিনকে বদলানো যাবে না")
		return
	}
	if req.StopSub {
		u.Plan = "free"
		u.PlanExpiry = ""
		u.CompFree = false
		notifyLocked(u.ID, "plan", "আপনার সাবস্ক্রিপশন অ্যাডমিন বন্ধ করে দিয়েছেন — এখন Free প্ল্যানে আছেন।")
	}
	if req.Plan != nil {
		if *req.Plan == "free" || *req.Plan == "pro" || *req.Plan == "agency" {
			u.Plan = *req.Plan
			if *req.Plan != "free" && u.PlanExpiry == "" {
				u.PlanExpiry = time.Now().AddDate(0, 1, 0).Format("2006-01-02")
			}
			notifyLocked(u.ID, "plan", fmt.Sprintf("আপনার প্ল্যান এখন: %s", *req.Plan))
		}
	}
	if req.Role != nil && adm.Role == "superadmin" {
		if *req.Role == "user" || *req.Role == "admin" {
			u.Role = *req.Role
		}
	}
	if req.Suspended != nil {
		u.Suspended = *req.Suspended
	}
	if req.CompFree != nil {
		u.CompFree = *req.CompFree
		if *req.CompFree {
			notifyLocked(u.ID, "plan", "অভিনন্দন! অ্যাডমিন আপনাকে ফ্রি প্রিমিয়াম (Agency) অ্যাক্সেস দিয়েছেন।")
		}
	}
	if req.ExpiryDays != nil {
		u.PlanExpiry = time.Now().AddDate(0, 0, *req.ExpiryDays).Format("2006-01-02")
	}
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"user": publicUser(u)})
}

func handleAdminPayments(w http.ResponseWriter, r *http.Request) {
	if requireAdmin(w, r) == nil {
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	out := append([]Payment{}, store.Payments...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	writeJSON(w, 200, map[string]any{"payments": out})
}

func handleAdminReviewPayment(w http.ResponseWriter, r *http.Request) {
	adm := requireAdmin(w, r)
	if adm == nil {
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	var req struct {
		Approve bool `json:"approve"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	storeMu.Lock()
	defer storeMu.Unlock()
	for i := range store.Payments {
		p := &store.Payments[i]
		if p.ID != id {
			continue
		}
		if p.Status != "pending" {
			writeErr(w, 409, "এই পেমেন্ট আগেই যাচাই করা হয়েছে")
			return
		}
		p.ReviewedBy = adm.Email
		if req.Approve {
			p.Status = "approved"
			if u := findUser(p.UserID); u != nil {
				u.Plan = p.Plan
				u.PlanExpiry = time.Now().AddDate(0, 1, 0).Format("2006-01-02")
				notifyLocked(u.ID, "plan", fmt.Sprintf("পেমেন্ট অনুমোদিত! %s প্ল্যান চালু হয়েছে (মেয়াদ %s পর্যন্ত)।", p.Plan, u.PlanExpiry))
			}
		} else {
			p.Status = "rejected"
			notifyLocked(p.UserID, "payment", "আপনার পেমেন্ট যাচাই করা যায়নি — TrxID ঠিক আছে কিনা দেখে আবার জমা দিন।")
		}
		saveStoreLocked()
		writeJSON(w, 200, map[string]any{"payment": *p})
		return
	}
	writeErr(w, 404, "পেমেন্ট পাওয়া যায়নি")
}

func handleAdminGetSettings(w http.ResponseWriter, r *http.Request) {
	if requireAdmin(w, r) == nil {
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	writeJSON(w, 200, map[string]any{"settings": store.Settings})
}

func handleAdminSaveSettings(w http.ResponseWriter, r *http.Request) {
	if requireAdmin(w, r) == nil {
		return
	}
	var s GlobalSettings
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	if s.ProPrice <= 0 {
		s.ProPrice = store.Settings.ProPrice
	}
	if s.AgencyPrice <= 0 {
		s.AgencyPrice = store.Settings.AgencyPrice
	}
	s.SyncFolder = store.Settings.SyncFolder // managed by cloud-sync endpoint
	store.Settings = s
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"settings": store.Settings})
}

func handleAdminStats(w http.ResponseWriter, r *http.Request) {
	if requireAdmin(w, r) == nil {
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	stats := map[string]any{
		"users": len(store.Users), "jobs": len(store.Jobs),
		"payments": len(store.Payments), "pendingPayments": 0, "revenue": 0,
		"outputs": 0, "planCounts": map[string]int{"free": 0, "pro": 0, "agency": 0},
	}
	planCounts := stats["planCounts"].(map[string]int)
	for i := range store.Users {
		planCounts[effectivePlan(&store.Users[i])]++
	}
	for _, p := range store.Payments {
		if p.Status == "pending" {
			stats["pendingPayments"] = stats["pendingPayments"].(int) + 1
		}
		if p.Status == "approved" {
			stats["revenue"] = stats["revenue"].(int) + p.Amount
		}
	}
	for _, j := range store.Jobs {
		stats["outputs"] = stats["outputs"].(int) + len(j.Outputs)
	}
	writeJSON(w, 200, stats)
}

// ---------- publish scheduler ----------

func handleCreatePublish(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	var req struct {
		JobID       int    `json:"jobId"`
		OutputIdx   int    `json:"outputIdx"`
		Platform    string `json:"platform"`
		Caption     string `json:"caption"`
		Hashtags    string `json:"hashtags"`
		ScheduledAt string `json:"scheduledAt"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	j := findJob(req.JobID)
	if j == nil || !jobVisible(u, j) || req.OutputIdx < 0 || req.OutputIdx >= len(j.Outputs) {
		writeErr(w, 404, "ভিডিও পাওয়া যায়নি")
		return
	}
	status := "queued"
	if req.ScheduledAt == "" || req.ScheduledAt <= time.Now().Format("2006-01-02T15:04") {
		status = "due"
	}
	p := PublishItem{
		ID: store.NextPubID, UserID: u.ID, JobID: req.JobID, OutputIdx: req.OutputIdx,
		Platform: req.Platform, Caption: req.Caption, Hashtags: req.Hashtags,
		ScheduledAt: req.ScheduledAt, Status: status,
		CreatedAt: time.Now().Format("2006-01-02 15:04"),
	}
	store.NextPubID++
	store.Publish = append(store.Publish, p)
	// save caption back to output
	j.Outputs[req.OutputIdx].Caption = req.Caption
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"publish": p})
}

func handleListPublish(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	var out []PublishItem
	for _, p := range store.Publish {
		if p.UserID == u.ID || isAdmin(u) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	writeJSON(w, 200, map[string]any{"publish": out})
}

func handlePublishDone(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	storeMu.Lock()
	defer storeMu.Unlock()
	for i := range store.Publish {
		if store.Publish[i].ID == id && (store.Publish[i].UserID == u.ID || isAdmin(u)) {
			store.Publish[i].Status = "published"
			saveStoreLocked()
			writeJSON(w, 200, map[string]any{"ok": true})
			return
		}
	}
	writeErr(w, 404, "পাওয়া যায়নি")
}

func handlePublishStats(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	var req struct {
		Views    int `json:"views"`
		Likes    int `json:"likes"`
		Comments int `json:"comments"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	storeMu.Lock()
	defer storeMu.Unlock()
	for i := range store.Publish {
		if store.Publish[i].ID == id && (store.Publish[i].UserID == u.ID || isAdmin(u)) {
			store.Publish[i].Views = req.Views
			store.Publish[i].Likes = req.Likes
			store.Publish[i].Comments = req.Comments
			saveStoreLocked()
			writeJSON(w, 200, map[string]any{"ok": true})
			return
		}
	}
	writeErr(w, 404, "পাওয়া যায়নি")
}

func handleDeletePublish(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	storeMu.Lock()
	defer storeMu.Unlock()
	var kept []PublishItem
	for _, p := range store.Publish {
		if !(p.ID == id && (p.UserID == u.ID || isAdmin(u))) {
			kept = append(kept, p)
		}
	}
	store.Publish = kept
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func publishSchedulerLoop() {
	for {
		time.Sleep(30 * time.Second)
		storeMu.Lock()
		now := time.Now().Format("2006-01-02T15:04")
		changed := false
		for i := range store.Publish {
			p := &store.Publish[i]
			if p.Status == "queued" && p.ScheduledAt != "" && p.ScheduledAt <= now {
				p.Status = "due"
				notifyLocked(p.UserID, "publish", fmt.Sprintf("%s-এ পোস্ট করার সময় হয়েছে! Publish পেজ থেকে এক ক্লিকে আপলোড করুন।", p.Platform))
				changed = true
			}
		}
		if changed {
			saveStoreLocked()
		}
		storeMu.Unlock()
	}
}

// ---------- analytics ----------

func handleAnalytics(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	totalJobs, doneJobs, totalOutputs := 0, 0, 0
	perDay := map[string]int{}
	platformJobs := map[string]int{}
	for _, j := range store.Jobs {
		if j.UserID != u.ID && !isAdmin(u) {
			continue
		}
		totalJobs++
		if j.Status == "done" {
			doneJobs++
		}
		totalOutputs += len(j.Outputs)
		day := j.CreatedAt
		if len(day) >= 10 {
			perDay[day[:10]]++
		}
		platformJobs[j.Platform]++
	}
	days := []map[string]any{}
	for i := 6; i >= 0; i-- {
		d := time.Now().AddDate(0, 0, -i).Format("2006-01-02")
		days = append(days, map[string]any{"day": d, "count": perDay[d]})
	}
	pubStats := map[string]map[string]int{}
	totalViews, totalLikes, published := 0, 0, 0
	for _, p := range store.Publish {
		if p.UserID != u.ID && !isAdmin(u) {
			continue
		}
		if pubStats[p.Platform] == nil {
			pubStats[p.Platform] = map[string]int{"posts": 0, "views": 0, "likes": 0}
		}
		pubStats[p.Platform]["posts"]++
		pubStats[p.Platform]["views"] += p.Views
		pubStats[p.Platform]["likes"] += p.Likes
		totalViews += p.Views
		totalLikes += p.Likes
		if p.Status == "published" {
			published++
		}
	}
	successRate := 0
	if totalJobs > 0 {
		successRate = doneJobs * 100 / totalJobs
	}
	writeJSON(w, 200, map[string]any{
		"totalJobs": totalJobs, "doneJobs": doneJobs, "totalOutputs": totalOutputs,
		"successRate": successRate, "perDay": days, "platformJobs": platformJobs,
		"publishStats": pubStats, "totalViews": totalViews, "totalLikes": totalLikes,
		"published": published,
	})
}

// ---------- backup / cloud sync ----------

const backupMagic = "RSBAK1"

func makeBackupBytes(password string) ([]byte, error) {
	plain, err := json.Marshal(store)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	key := deriveKey(password, salt)
	enc, err := encryptWith(key, plain)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	buf.WriteString(backupMagic)
	buf.Write(salt)
	buf.Write(enc)
	return buf.Bytes(), nil
}

func parseBackupBytes(data []byte, password string) (*Store, error) {
	if len(data) < len(backupMagic)+16 || string(data[:len(backupMagic)]) != backupMagic {
		return nil, fmt.Errorf("এটা ReelStudio ব্যাকআপ ফাইল নয়")
	}
	salt := data[len(backupMagic) : len(backupMagic)+16]
	enc := data[len(backupMagic)+16:]
	key := deriveKey(password, salt)
	plain, err := decryptWith(key, enc)
	if err != nil {
		return nil, fmt.Errorf("পাসওয়ার্ড ভুল অথবা ফাইল নষ্ট")
	}
	var s Store
	if err := json.Unmarshal(plain, &s); err != nil {
		return nil, fmt.Errorf("ব্যাকআপ পড়া যায়নি")
	}
	return &s, nil
}

func writeSyncBackupLocked() {
	if store.Settings.SyncFolder == "" || syncPassMem == "" {
		return
	}
	data, err := makeBackupBytes(syncPassMem)
	if err != nil {
		return
	}
	_ = os.MkdirAll(store.Settings.SyncFolder, 0o755)
	_ = os.WriteFile(filepath.Join(store.Settings.SyncFolder, "ReelStudio-backup.rsbak"), data, 0o600)
}

func handleBackupExport(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if len(req.Password) < 6 {
		writeErr(w, 400, "ব্যাকআপ পাসওয়ার্ড কমপক্ষে ৬ অক্ষরের দিন")
		return
	}
	storeMu.Lock()
	data, err := makeBackupBytes(req.Password)
	storeMu.Unlock()
	if err != nil {
		writeErr(w, 500, "ব্যাকআপ বানানো যায়নি")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename=\"ReelStudio-backup.rsbak\"")
	_, _ = w.Write(data)
}

func handleBackupImport(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeErr(w, 400, "ফর্ম পড়া যায়নি")
		return
	}
	password := r.FormValue("password")
	f, _, err := r.FormFile("file")
	if err != nil {
		// try sync folder restore
		storeMu.Lock()
		syncFile := filepath.Join(store.Settings.SyncFolder, "ReelStudio-backup.rsbak")
		storeMu.Unlock()
		data, rerr := os.ReadFile(syncFile)
		if rerr != nil {
			writeErr(w, 400, "ব্যাকআপ ফাইল বেছে নিন")
			return
		}
		s, perr := parseBackupBytes(data, password)
		if perr != nil {
			writeErr(w, 400, perr.Error())
			return
		}
		storeMu.Lock()
		store = s
		saveStoreLocked()
		storeMu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		writeErr(w, 400, "ফাইল পড়া যায়নি")
		return
	}
	s, perr := parseBackupBytes(data, password)
	if perr != nil {
		writeErr(w, 400, perr.Error())
		return
	}
	storeMu.Lock()
	store = s
	saveStoreLocked()
	storeMu.Unlock()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func handleBackupSync(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	var req struct {
		Folder   string `json:"folder"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	if len(req.Password) < 6 {
		writeErr(w, 400, "সিঙ্ক পাসওয়ার্ড কমপক্ষে ৬ অক্ষরের দিন")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	if req.Folder != "" {
		store.Settings.SyncFolder = req.Folder
	}
	if store.Settings.SyncFolder == "" {
		writeErr(w, 400, "ক্লাউড ফোল্ডারের পথ দিন (যেমন Google Drive / OneDrive ফোল্ডার)")
		return
	}
	syncPassMem = req.Password
	writeSyncBackupLocked()
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"ok": true, "folder": store.Settings.SyncFolder})
}
