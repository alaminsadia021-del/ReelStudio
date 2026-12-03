package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---------- job creation ----------

func saveUploadedFile(r *http.Request, field, dest string) (bool, error) {
	f, hdr, err := r.FormFile(field)
	if err != nil {
		return false, nil
	}
	defer f.Close()
	if hdr.Size == 0 {
		return false, nil
	}
	out, err := os.Create(dest)
	if err != nil {
		return false, err
	}
	defer out.Close()
	if _, err := io.Copy(out, f); err != nil {
		return false, err
	}
	return true, nil
}

func handleCreateJob(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	// Stream the multipart form straight to disk so multi-GB movie uploads
	// work without memory limits or double copying.
	storeMu.Lock()
	jobID := store.NextJobID
	store.NextJobID++
	storeMu.Unlock()
	jobDir := filepath.Join(jobsDir, strconv.Itoa(jobID))
	_ = os.MkdirAll(jobDir, 0o755)
	cleanup := func() { _ = os.RemoveAll(jobDir) }

	fields := map[string]string{}
	hasVideo := false
	musicFile, logoFile, subFile := "", "", ""
	mr, err := r.MultipartReader()
	if err != nil {
		cleanup()
		writeErr(w, 400, "ফর্ম পড়া যায়নি")
		return
	}
	fileTargets := map[string]string{
		"videoFile": filepath.Join(jobDir, "upload.mp4"),
		"musicFile": filepath.Join(jobDir, "music.mp3"),
		"logoFile":  filepath.Join(jobDir, "logo.png"),
		"subFile":   filepath.Join(jobDir, "subs-upload.srt"),
	}
	for {
		part, perr := mr.NextPart()
		if perr == io.EOF {
			break
		}
		if perr != nil {
			cleanup()
			writeErr(w, 400, "ফর্ম পড়া যায়নি")
			return
		}
		name := part.FormName()
		if dest, isFile := fileTargets[name]; isFile && part.FileName() != "" {
			out, ferr := os.Create(dest)
			if ferr != nil {
				part.Close()
				cleanup()
				writeErr(w, 500, "ফাইল সেভ করা যায়নি")
				return
			}
			n, cerr := io.Copy(out, part)
			out.Close()
			if cerr != nil {
				part.Close()
				cleanup()
				writeErr(w, 500, "ফাইল সেভ করা যায়নি")
				return
			}
			if n > 0 {
				switch name {
				case "videoFile":
					hasVideo = true
				case "musicFile":
					musicFile = dest
				case "logoFile":
					logoFile = dest
				case "subFile":
					subFile = dest
				}
			}
		} else {
			b, _ := io.ReadAll(io.LimitReader(part, 1<<20))
			fields[name] = strings.TrimSpace(string(b))
		}
		part.Close()
	}
	get := func(k string) string { return fields[k] }
	getInt := func(k string, def int) int {
		if v, err := strconv.Atoi(get(k)); err == nil {
			return v
		}
		return def
	}
	getFloat := func(k string, def float64) float64 {
		if v, err := strconv.ParseFloat(get(k), 64); err == nil {
			return v
		}
		return def
	}

	lim := limitsFor(u)
	mode := get("mode")
	if mode != "story" {
		mode = "reels"
	}
	if mode == "story" && !storyAllowed(u) {
		cleanup()
		writeErr(w, 403, "স্টোরি সামারি (লম্বা নাটক/মুভির মূল অংশ) শুধু Agency Unlimited প্যাকেজ ও সুপার অ্যাডমিনদের জন্য। Plans থেকে আপগ্রেড করুন।")
		return
	}
	// daily quota
	storeMu.Lock()
	today := time.Now().Format("2006-01-02")
	countToday := 0
	for _, j := range store.Jobs {
		if j.UserID == u.ID && strings.HasPrefix(j.CreatedAt, today) && j.Status != "cancelled" {
			countToday++
		}
	}
	storeMu.Unlock()
	if countToday >= lim.DailyJobs {
		cleanup()
		writeErr(w, 429, fmt.Sprintf("আজকের লিমিট শেষ (%dটি ভিডিও)। কাল আবার চেষ্টা করুন অথবা প্ল্যান আপগ্রেড করুন।", lim.DailyJobs))
		return
	}

	url := get("url")
	sourceType := "url"
	source := url
	title := get("title")
	if hasVideo {
		sourceType = "file"
		source = filepath.Join(jobDir, "upload.mp4")
		if title == "" {
			title = "আপলোড করা ভিডিও"
		}
	} else if !strings.HasPrefix(strings.ToLower(url), "http") {
		cleanup()
		writeErr(w, 400, "ভিডিওর লিংক দিন অথবা ভিডিও ফাইল আপলোড করুন")
		return
	}

	quality := getInt("quality", 720)
	if quality > lim.MaxQuality {
		quality = lim.MaxQuality
	}
	if quality != 480 && quality != 720 && quality != 1080 {
		quality = 720
	}
	reelCount := getInt("reelCount", lim.MaxReels)
	if reelCount < 1 {
		reelCount = 1
	}
	if reelCount > lim.MaxReels {
		reelCount = lim.MaxReels
	}
	reelLen := getInt("reelLen", 35)
	if reelLen < 10 {
		reelLen = 10
	}
	if reelLen > 90 {
		reelLen = 90
	}
	storyMins := getInt("storyMins", 12)
	if storyMins < 2 {
		storyMins = 2
	}
	if storyMins > 30 {
		storyMins = 30
	}
	aspect := get("aspect")
	if aspect != "16:9" && aspect != "1:1" && aspect != "4:5" {
		aspect = "9:16"
	}
	fit := get("fit")
	if fit != "blurpad" {
		fit = "crop"
	}
	logoPos := get("logoPos")
	if logoPos == "" {
		logoPos = "br"
	}
	textPos := get("textPos")
	if textPos != "top" && textPos != "center" {
		textPos = "bottom"
	}

	job := Job{
		ID: jobID, UserID: u.ID, SourceType: sourceType, Source: source,
		Title: title, Platform: platformOf(url), Mode: mode, Aspect: aspect,
		Quality: quality, ReelLen: reelLen, ReelCount: reelCount, StoryMins: storyMins,
		Fit: fit, CropX: get("cropX"),
		MusicFile: musicFile, MusicVol: getFloat("musicVol", 0.25),
		KeepAudio: get("keepAudio") != "0",
		LogoFile: logoFile, LogoPos: logoPos, LogoSize: getInt("logoSize", 18),
		LogoOpacity: getFloat("logoOpacity", 1),
		TextOverlay: get("textOverlay"), TextPos: textPos,
		LiveMinutes: getInt("liveMinutes", 0),
		Eco:         get("eco") == "1" || u.Settings.Eco,
		Status:      "queued", Stage: "সারিতে আছে…",
		CreatedAt: time.Now().Format("2006-01-02 15:04"),
	}
	if job.CropX != "left" && job.CropX != "right" {
		job.CropX = "center"
	}
	job.Subtitles = get("subtitles") == "1"
	job.SubLang = get("subLang")
	if job.SubLang != "bn" && job.SubLang != "en" {
		job.SubLang = "auto"
	}
	job.SubFile = subFile
	job.Speed = getFloat("speed", 1)
	if job.Speed < 0.5 || job.Speed > 2 {
		job.Speed = 1
	}
	job.Zoom = get("zoom") == "1"
	job.Enhance = get("enhance") == "1"
	job.Fade = get("fade") == "1"
	job.SilenceCut = get("silenceCut") == "1"
	feats := featuresFor(u)
	if get("useBrand") == "1" && feats.BrandKit {
		storeMu.Lock()
		if b := findBrand(u.ID); b != nil {
			if job.LogoFile == "" {
				job.LogoFile = b.LogoFile
			}
			if job.MusicFile == "" {
				job.MusicFile = b.MusicFile
			}
			if job.TextOverlay == "" {
				job.TextOverlay = b.TextOverlay
			}
			job.LogoPos = b.LogoPos
			job.LogoSize = b.LogoSize
			job.LogoOpacity = b.LogoOpacity
			if job.MusicFile != "" {
				job.MusicVol = b.MusicVol
			}
		}
		storeMu.Unlock()
	}
	if job.LogoSize < 5 || job.LogoSize > 60 {
		job.LogoSize = 18
	}
	if job.MusicVol < 0 || job.MusicVol > 1 {
		job.MusicVol = 0.25
	}

	applyFeatures(&job, featuresFor(u))
	storeMu.Lock()
	store.Jobs = append(store.Jobs, job)
	notifyLocked(u.ID, "job", "নতুন কাজ সারিতে যোগ হয়েছে — অফলাইনে গেলেও কাজ চলতে থাকবে।")
	saveStoreLocked()
	storeMu.Unlock()
	writeJSON(w, 200, map[string]any{"job": job})
}

func jobVisible(u *User, j *Job) bool {
	return j.UserID == u.ID || isAdmin(u)
}

func handleListJobs(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	var out []Job
	for _, j := range store.Jobs {
		if jobVisible(u, &j) {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i].ID > out[k].ID })
	if len(out) > 100 {
		out = out[:100]
	}
	writeJSON(w, 200, map[string]any{"jobs": out})
}

func handleGetJob(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	storeMu.Lock()
	defer storeMu.Unlock()
	j := findJob(id)
	if j == nil || !jobVisible(u, j) {
		writeErr(w, 404, "কাজ পাওয়া যায়নি")
		return
	}
	writeJSON(w, 200, map[string]any{"job": *j})
}

func handleCancelJob(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	cancelMu.Lock()
	if c, ok := cancels[id]; ok {
		c()
	}
	cancelMu.Unlock()
	storeMu.Lock()
	defer storeMu.Unlock()
	j := findJob(id)
	if j == nil || !jobVisible(u, j) {
		writeErr(w, 404, "কাজ পাওয়া যায়নি")
		return
	}
	j.Status = "cancelled"
	j.Stage = "বাতিল করা হয়েছে"
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func handleRetryJob(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	storeMu.Lock()
	defer storeMu.Unlock()
	j := findJob(id)
	if j == nil || !jobVisible(u, j) {
		writeErr(w, 404, "কাজ পাওয়া যায়নি")
		return
	}
	j.Status = "queued"
	j.Stage = "আবার সারিতে আছে…"
	j.Error = ""
	j.Progress = 0
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func handleDeleteJob(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	storeMu.Lock()
	j := findJob(id)
	if j == nil || !jobVisible(u, j) {
		storeMu.Unlock()
		writeErr(w, 404, "কাজ পাওয়া যায়নি")
		return
	}
	var kept []Job
	for _, x := range store.Jobs {
		if x.ID != id {
			kept = append(kept, x)
		}
	}
	store.Jobs = kept
	saveStoreLocked()
	storeMu.Unlock()
	_ = os.RemoveAll(filepath.Join(jobsDir, strconv.Itoa(id)))
	writeJSON(w, 200, map[string]any{"ok": true})
}

func outputFilePath(jobID, idx int, j *Job) (string, bool) {
	if idx < 0 || idx >= len(j.Outputs) {
		return "", false
	}
	return j.Outputs[idx].File, true
}

func handleOutputStream(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	idx, _ := strconv.Atoi(r.PathValue("idx"))
	storeMu.Lock()
	j := findJob(id)
	if j == nil || !jobVisible(u, j) {
		storeMu.Unlock()
		writeErr(w, 404, "পাওয়া যায়নি")
		return
	}
	p, ok := outputFilePath(id, idx, j)
	storeMu.Unlock()
	if !ok {
		writeErr(w, 404, "পাওয়া যায়নি")
		return
	}
	f, err := os.Open(p)
	if err != nil {
		writeErr(w, 404, "ফাইল নেই")
		return
	}
	defer f.Close()
	st, _ := f.Stat()
	w.Header().Set("Content-Type", "video/mp4")
	http.ServeContent(w, r, filepath.Base(p), st.ModTime(), f)
}

func handleOutputDownload(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	idx, _ := strconv.Atoi(r.PathValue("idx"))
	storeMu.Lock()
	j := findJob(id)
	if j == nil || !jobVisible(u, j) {
		storeMu.Unlock()
		writeErr(w, 404, "পাওয়া যায়নি")
		return
	}
	p, ok := outputFilePath(id, idx, j)
	label := ""
	if ok {
		label = j.Outputs[idx].Label
	}
	storeMu.Unlock()
	if !ok {
		writeErr(w, 404, "পাওয়া যায়নি")
		return
	}
	name := fmt.Sprintf("ReelStudio-%d-%s.mp4", id, strings.ReplaceAll(label, " ", "-"))
	w.Header().Set("Content-Disposition", "attachment; filename=\""+name+"\"")
	http.ServeFile(w, r, p)
}

func handleOutputThumb(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	idx, _ := strconv.Atoi(r.PathValue("idx"))
	storeMu.Lock()
	j := findJob(id)
	if j == nil || !jobVisible(u, j) || idx < 0 || idx >= len(j.Outputs) {
		storeMu.Unlock()
		writeErr(w, 404, "পাওয়া যায়নি")
		return
	}
	p := j.Outputs[idx].Thumb
	storeMu.Unlock()
	if p == "" {
		writeErr(w, 404, "পাওয়া যায়নি")
		return
	}
	http.ServeFile(w, r, p)
}

func handleOpenJobFolder(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	storeMu.Lock()
	j := findJob(id)
	if j == nil || !jobVisible(u, j) {
		storeMu.Unlock()
		writeErr(w, 404, "পাওয়া যায়নি")
		return
	}
	outDir := jobOutDir(j)
	storeMu.Unlock()
	openFolderPath(outDir)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func handleRerender(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	var req struct {
		Idx         int     `json:"idx"`
		Start       float64 `json:"start"`
		End         float64 `json:"end"`
		Aspect      string  `json:"aspect"`
		TextOverlay string  `json:"textOverlay"`
		LogoPos     string  `json:"logoPos"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	storeMu.Lock()
	j := findJob(id)
	if j == nil || !jobVisible(u, j) || req.Idx < 0 || req.Idx >= len(j.Outputs) {
		storeMu.Unlock()
		writeErr(w, 404, "পাওয়া যায়নি")
		return
	}
	if j.Status == "rendering" || j.Status == "downloading" || j.Status == "analyzing" {
		storeMu.Unlock()
		writeErr(w, 409, "কাজ চলছে — শেষ হলে এডিট করুন")
		return
	}
	src := filepath.Join(jobsDir, strconv.Itoa(id), "src.mp4")
	if _, err := os.Stat(src); err != nil {
		storeMu.Unlock()
		writeErr(w, 409, "মূল ভিডিও আর নেই — নতুন কাজ তৈরি করুন")
		return
	}
	// apply edits to a copy of job options for this output
	editJob := *j
	if req.Aspect != "" {
		editJob.Aspect = req.Aspect
	}
	editJob.TextOverlay = req.TextOverlay
	if req.LogoPos != "" {
		editJob.LogoPos = req.LogoPos
	}
	start, end := req.Start, req.End
	if end <= start {
		end = start + float64(editJob.ReelLen)
	}
	if end-start > 180 {
		end = start + 180
	}
	out := j.Outputs[req.Idx]
	j.Status = "rendering"
	j.Stage = "এডিট করা অংশ আবার রেন্ডার হচ্ছে…"
	saveStoreLocked()
	storeMu.Unlock()

	go func() {
		ctx := context.Background()
		tmp := out.File + ".tmp.mp4"
		applyFeatures(&editJob, featuresFor(u))
	err := renderSegment(ctx, &editJob, src, start, end-start, tmp, loadCues(id), func(p float64) {
			setJobProgress(id, "rendering", "এডিট করা অংশ রেন্ডার হচ্ছে…", p)
		})
		storeMu.Lock()
		defer storeMu.Unlock()
		jj := findJob(id)
		if jj == nil {
			return
		}
		if err != nil {
			jj.Status = "error"
			jj.Error = "রেন্ডার ব্যর্থ: " + err.Error()
			_ = os.Remove(tmp)
		} else {
			_ = os.Rename(tmp, out.File)
			jj.Outputs[req.Idx].Start = start
			jj.Outputs[req.Idx].End = end
			makeThumb(out.File, jj.Outputs[req.Idx].Thumb)
			jj.Status = "done"
			jj.Stage = "সম্পন্ন"
			jj.Progress = 100
			notifyLocked(jj.UserID, "render", "এডিট করা ভিডিও তৈরি হয়ে গেছে।")
		}
		saveStoreLocked()
	}()
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- worker / pipeline ----------

func setJobProgress(id int, status, stage string, progress float64) {
	storeMu.Lock()
	defer storeMu.Unlock()
	j := findJob(id)
	if j == nil {
		return
	}
	if j.Status == "cancelled" {
		return
	}
	j.Status = status
	j.Stage = stage
	if progress >= 0 {
		j.Progress = progress
	}
	saveStoreLocked()
}

func workerLoop() {
	for {
		time.Sleep(800 * time.Millisecond)
		storeMu.Lock()
		var next *Job
		bestScore := -1
		for i := range store.Jobs {
			j := &store.Jobs[i]
			if j.Status != "queued" {
				continue
			}
			score := 0
			if owner := findUser(j.UserID); owner != nil {
				if effectivePlan(owner) == "agency" || owner.Role == "superadmin" {
					score = 10
				} else if effectivePlan(owner) == "pro" {
					score = 5
				}
			}
			if next == nil || score > bestScore || (score == bestScore && j.ID < next.ID) {
				next = j
				bestScore = score
			}
		}
		if next == nil {
			storeMu.Unlock()
			continue
		}
		jobCopy := *next
		next.Status = "downloading"
		next.Stage = "শুরু হচ্ছে…"
		saveStoreLocked()
		storeMu.Unlock()
		processJob(jobCopy)
	}
}

func processJob(job Job) {
	ctx, cancel := context.WithCancel(context.Background())
	cancelMu.Lock()
	cancels[job.ID] = cancel
	cancelMu.Unlock()
	defer func() {
		cancelMu.Lock()
		delete(cancels, job.ID)
		cancelMu.Unlock()
		cancel()
	}()

	jobDir := filepath.Join(jobsDir, strconv.Itoa(job.ID))
	_ = os.MkdirAll(jobDir, 0o755)
	src := filepath.Join(jobDir, "src.mp4")

	fail := func(msg string) {
		storeMu.Lock()
		defer storeMu.Unlock()
		j := findJob(job.ID)
		if j == nil || j.Status == "cancelled" {
			return
		}
		j.Status = "error"
		j.Error = msg
		j.Stage = "সমস্যা হয়েছে"
		notifyLocked(j.UserID, "error", "একটি কাজে সমস্যা হয়েছে: "+msg)
		saveStoreLocked()
	}
	cancelled := func() bool {
		select {
		case <-ctx.Done():
			return true
		default:
			return false
		}
	}

	// 1) get source video
	if _, err := os.Stat(src); err != nil {
		if job.SourceType == "file" {
			setJobProgress(job.ID, "downloading", "আপলোড করা ভিডিও প্রস্তুত হচ্ছে…", 5)
			if err := copyFile(job.Source, src); err != nil {
				fail("ভিডিও ফাইল পড়া যায়নি")
				return
			}
		} else {
			if err := downloadSource(ctx, &job, src); err != nil {
				if cancelled() {
					return
				}
				fail(err.Error())
				return
			}
		}
	}
	if cancelled() {
		return
	}

	// 2) probe + analysis
	setJobProgress(job.ID, "analyzing", "ভিডিও বিশ্লেষণ হচ্ছে (সিন + সংলাপ খোঁজা হচ্ছে)…", 10)
	dur, hasAudio := probeVideo(src)
	if dur <= 0 {
		fail("ভিডিও পড়া যায়নি — ফাইল/লিংক ঠিক আছে কিনা দেখুন")
		return
	}
	if job.Title == "" {
		job.Title = "ভিডিও"
	}
	scenes := sceneCuts(ctx, src, dur, func(p float64) {
		setJobProgress(job.ID, "analyzing", "সিন বিশ্লেষণ হচ্ছে…", 10+p*0.25)
	})
	if cancelled() {
		return
	}
	var energyDB []float64
	if hasAudio {
		energyDB = audioEnergyDB(ctx, src, dur, func(p float64) {
			setJobProgress(job.ID, "analyzing", "সংলাপ ও অডিও বিশ্লেষণ হচ্ছে…", 35+p*0.25)
		})
	} else {
		energyDB = make([]float64, int(dur)+1)
		for i := range energyDB {
			energyDB[i] = -40
		}
	}
	if cancelled() {
		return
	}
	// downsampled energy for UI timeline
	uiEnergy := downsampleEnergy(energyDB, 600)

	storeMu.Lock()
	if j := findJob(job.ID); j != nil {
		j.Duration = dur
		j.Scenes = scenes
		j.Energy = uiEnergy
		saveStoreLocked()
	}
	storeMu.Unlock()

	// subtitles (for burn-in + caption generation)
	var cues []Cue
	if job.Subtitles || job.SubFile != "" {
		setJobProgress(job.ID, "analyzing", "সাবটাইটেল খোঁজা হচ্ছে…", 60)
		cues = fetchSubtitles(ctx, &job)
		if len(cues) > 0 {
			saveCues(job.ID, cues)
			job.Transcript = cuesTranscript(cues)
			storeMu.Lock()
			if j := findJob(job.ID); j != nil {
				j.Transcript = job.Transcript
				saveStoreLocked()
			}
			storeMu.Unlock()
		}
	}

	// 3) pick segments
	setJobProgress(job.ID, "analyzing", "AI সেরা হাইলাইট বেছে নিচ্ছে…", 62)
	var segments []segment
	if job.Mode == "story" {
		segments = pickStorySegments(energyDB, scenes, dur, job.StoryMins)
	} else {
		segments = pickReelSegments(energyDB, scenes, dur, job.ReelLen, job.ReelCount)
	}
	if len(segments) == 0 {
		fail("হাইলাইট খুঁজে পাওয়া যায়নি — আরেকটি ভিডিও দিয়ে চেষ্টা করুন")
		return
	}

	// 4) render
	storeMu.Lock()
	jobUser := findUser(job.UserID)
	outRoot := outputRoot
	if jobUser != nil {
		outRoot = outputRootFor(jobUser)
	}
	storeMu.Unlock()
	outDir := filepath.Join(outRoot, strconv.Itoa(job.ID))
	if err := ensureWritableDir(outDir); err != nil {
		// Custom folder became unavailable (drive removed etc.) — fall
		// back to the default folder so the job still completes.
		outDir = filepath.Join(outputRoot, strconv.Itoa(job.ID))
		_ = os.MkdirAll(outDir, 0o755)
	}
	storeMu.Lock()
	if jj := findJob(job.ID); jj != nil {
		jj.OutputDir = outDir
		saveStoreLocked()
	}
	storeMu.Unlock()
	var outputs []Output
	if job.Mode == "story" {
		setJobProgress(job.ID, "rendering", fmt.Sprintf("স্টোরি সামারি বানানো হচ্ছে (%dটি মূল অংশ)…", len(segments)), 65)
		out, err := renderStory(ctx, &job, src, segments, outDir, cues, func(p float64) {
			setJobProgress(job.ID, "rendering", "স্টোরি সামারি রেন্ডার হচ্ছে…", 65+p*0.33)
		})
		if err != nil {
			if cancelled() {
				return
			}
			fail("রেন্ডার ব্যর্থ: " + err.Error())
			return
		}
		outputs = append(outputs, out)
		// also produce the top 4 moments as reels for agency users
		reelSegs := pickReelSegments(energyDB, scenes, dur, job.ReelLen, 4)
		for i, seg := range reelSegs {
			if cancelled() {
				return
			}
			setJobProgress(job.ID, "rendering", fmt.Sprintf("বোনাস রিলস %d/%d রেন্ডার হচ্ছে…", i+1, len(reelSegs)), 98)
			o, err := renderOneOutput(ctx, &job, src, seg, outDir, cues, i+2, fmt.Sprintf("রিলস %d", i+1))
			if err == nil {
				outputs = append(outputs, o)
			}
		}
	} else {
		for i, seg := range segments {
			if cancelled() {
				return
			}
			base := 65 + float64(i)/float64(len(segments))*33
			setJobProgress(job.ID, "rendering", fmt.Sprintf("রিলস %d/%d রেন্ডার হচ্ছে…", i+1, len(segments)), base)
			o, err := renderOneOutput(ctx, &job, src, seg, outDir, cues, i+1, fmt.Sprintf("রিলস %d", i+1))
			if err != nil {
				log.Printf("job %d reel %d render failed: %v", job.ID, i+1, err)
				continue
			}
			outputs = append(outputs, o)
		}
	}
	if len(outputs) == 0 {
		fail("রেন্ডার ব্যর্থ হয়েছে — আবার চেষ্টা করুন")
		return
	}
	// rank by score for reels
	if job.Mode == "reels" {
		order := make([]int, len(outputs))
		for i := range order {
			order[i] = i
		}
		sort.Slice(order, func(a, b int) bool { return outputs[order[a]].Score > outputs[order[b]].Score })
		for rank, idx := range order {
			outputs[idx].Rank = rank + 1
		}
	}
	aiCap := true
	storeMu.Lock()
	if ju := findUser(job.UserID); ju != nil {
		aiCap = featuresFor(ju).AICaption
	}
	storeMu.Unlock()
	for i := range outputs {
		if aiCap {
			outputs[i].Caption = generateCaptions(job.Title, job.Transcript, job.Platform, outputs[i].Label)[0]
		} else {
			outputs[i].Caption = cleanTitle(job.Title)
		}
	}

	storeMu.Lock()
	j := findJob(job.ID)
	if j != nil && j.Status != "cancelled" {
		j.Outputs = outputs
		j.Status = "done"
		j.Stage = "সম্পন্ন"
		j.Progress = 100
		j.FinishedAt = time.Now().Format("2006-01-02 15:04")
		if job.Mode == "story" {
			notifyLocked(j.UserID, "done", fmt.Sprintf("স্টোরি সামারি তৈরি! %s — মূল অংশ দিয়ে %d মিনিটের ভিডিও + বোনাস রিলস।", job.Title, job.StoryMins))
		} else {
			notifyLocked(j.UserID, "done", fmt.Sprintf("%dটি রিলস তৈরি! %s", len(outputs), job.Title))
		}
		saveStoreLocked()
	}
	storeMu.Unlock()
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func friendlyDownloadError(msg string) string {
	m := msg
	switch {
	case strings.Contains(m, "Private video"):
		return "ভিডিওটা প্রাইভেট — ডাউনলোড করা যাবে না।"
	case strings.Contains(m, "Sign in") || strings.Contains(m, "login required") || strings.Contains(m, "requires authentication"):
		return "এই ভিডিও দেখতে লগইন লাগে, তাই নামানো যাচ্ছে না।"
	case strings.Contains(m, "age-restricted") || strings.Contains(m, "Age-restricted"):
		return "বয়স-সীমাবদ্ধ ভিডিও — লগইন ছাড়া নামানো যাবে না।"
	case strings.Contains(m, "Video unavailable") || strings.Contains(m, "unavailable") || strings.Contains(m, "removed"):
		return "ভিডিওটা এখন পাওয়া যাচ্ছে না (মুছে ফেলা বা বন্ধ থাকতে পারে)।"
	case strings.Contains(m, "Unsupported URL"):
		return "এই লিংক থেকে ভিডিও পাওয়া যায়নি। ভিডিওর পেজের লিংক (address bar) দিন।"
	case strings.Contains(m, "HTTP Error 403"):
		return "সাইট ডাউনলোড আটকে দিয়েছে (403)। কিছুক্ষণ পরে আবার চেষ্টা করুন।"
	case strings.Contains(m, "HTTP Error 404"):
		return "লিংকটা পাওয়া যায়নি (404)। লিংক ঠিক আছে কিনা দেখুন।"
	}
	m = strings.TrimSpace(strings.TrimPrefix(m, "ERROR:"))
	if len(m) > 240 {
		m = m[:240]
	}
	return "ডাউনলোড ব্যর্থ: " + m
}

func isNetworkError(msg string) bool {
	for _, s := range []string{"urlopen error", "Unable to download", "Connection", "Temporary failure", "timed out", "Network is unreachable", "HTTP Error 503", "HTTP Error 502", "EOF occurred"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

func downloadSource(ctx context.Context, job *Job, src string) error {
	if ytdlpPath == "" {
		return fmt.Errorf("ডাউনলোড ইঞ্জিন (yt-dlp) পাওয়া যায়নি — অ্যাপ আবার ইনস্টল করুন")
	}
	// fetch title first (fast)
	setJobProgress(job.ID, "downloading", "ভিডিওর তথ্য নেওয়া হচ্ছে…", 2)
	if job.Title == "" {
		titleCmd := exec.CommandContext(ctx, ytdlpPath, "--no-warnings", "--no-playlist", "--print", "%(title)s", job.Source)
		hideWindow(titleCmd)
		if out, err := titleCmd.Output(); err == nil {
			t := strings.TrimSpace(string(out))
			if t != "" {
				job.Title = t
				storeMu.Lock()
				if j := findJob(job.ID); j != nil {
					j.Title = t
					saveStoreLocked()
				}
				storeMu.Unlock()
			}
		}
	}
	if job.LiveMinutes > 0 {
		return recordLive(ctx, job, src)
	}
	maxH := job.Quality
	if maxH < 720 {
		maxH = 720
	}
	format := fmt.Sprintf("bv*[height<=%d]+ba/b[height<=%d]/b", maxH, maxH)
	attempt := 0
	for {
		attempt++
		setJobProgress(job.ID, "downloading", "ভিডিও ডাউনলোড হচ্ছে…", 5)
		cmd := exec.CommandContext(ctx, ytdlpPath,
			"--no-warnings", "--no-playlist", "--newline",
			"-f", format, "--merge-output-format", "mp4",
			"--ffmpeg-location", ffmpegPath,
			"-o", src, job.Source)
		hideWindow(cmd)
		var errBuf strings.Builder
		cmd.Stderr = &errBuf
		stdout, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("ডাউনলোড শুরু করা যায়নি")
		}
		pctRe := regexp.MustCompile(`\[download\]\s+([0-9.]+)%`)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 1024*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if m := pctRe.FindStringSubmatch(line); m != nil {
				if p, err := strconv.ParseFloat(m[1], 64); err == nil {
					setJobProgress(job.ID, "downloading", "ভিডিও ডাউনলোড হচ্ছে…", 5+p*0.05)
				}
			}
		}
		err := cmd.Wait()
		if err == nil {
			if _, serr := os.Stat(src); serr == nil {
				return nil
			}
			// yt-dlp may have produced a different extension; find it
			matches, _ := filepath.Glob(strings.TrimSuffix(src, ".mp4") + ".*")
			for _, m := range matches {
				if strings.HasSuffix(m, ".mp4") || strings.HasSuffix(m, ".mkv") || strings.HasSuffix(m, ".webm") {
					if m != src {
						_ = os.Rename(m, src)
					}
					return nil
				}
			}
			return fmt.Errorf("ডাউনলোড করা ফাইল পাওয়া যায়নি")
		}
		select {
		case <-ctx.Done():
			killTree(cmd)
			return fmt.Errorf("বাতিল করা হয়েছে")
		default:
		}
		errText := errBuf.String()
		if isNetworkError(errText) && attempt < 120 {
			setJobProgress(job.ID, "downloading", "ইন্টারনেট নেই/ধীর — সংযোগ ফিরলেই অটো রিজিউম হবে…", 5)
			select {
			case <-ctx.Done():
				return fmt.Errorf("বাতিল করা হয়েছে")
			case <-time.After(30 * time.Second):
			}
			continue
		}
		return fmt.Errorf("%s", friendlyDownloadError(errText))
	}
}

func recordLive(ctx context.Context, job *Job, src string) error {
	setJobProgress(job.ID, "downloading", fmt.Sprintf("লাইভ ভিডিও রেকর্ড হচ্ছে (%d মিনিট)…", job.LiveMinutes), 5)
	// get direct stream URL
	cmd := exec.CommandContext(ctx, ytdlpPath, "--no-warnings", "--no-playlist", "-g", "-f", "b[height<=720]/b", job.Source)
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("লাইভ স্ট্রিম পাওয়া যায়নি — লাইভ চলছে কিনা দেখুন")
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	streamURL := strings.TrimSpace(lines[len(lines)-1])
	secs := job.LiveMinutes * 60
	ff := exec.CommandContext(ctx, ffmpegPath, "-y", "-i", streamURL, "-t", strconv.Itoa(secs), "-c", "copy", src)
	hideWindow(ff)
	if err := ff.Run(); err != nil {
		ff2 := exec.CommandContext(ctx, ffmpegPath, "-y", "-i", streamURL, "-t", strconv.Itoa(secs), "-c:v", "libx264", "-preset", "veryfast", "-c:a", "aac", src)
		hideWindow(ff2)
		if err2 := ff2.Run(); err2 != nil {
			return fmt.Errorf("লাইভ রেকর্ড করা যায়নি")
		}
	}
	return nil
}

// ---------- analysis ----------

func probeVideo(path string) (float64, bool) {
	cmd := exec.Command(ffmpegPath, "-i", path)
	hideWindow(cmd)
	out, _ := cmd.CombinedOutput()
	s := string(out)
	dur := 0.0
	if m := regexp.MustCompile(`Duration: (\d+):(\d+):([0-9.]+)`).FindStringSubmatch(s); m != nil {
		h, _ := strconv.Atoi(m[1])
		mi, _ := strconv.Atoi(m[2])
		sec, _ := strconv.ParseFloat(m[3], 64)
		dur = float64(h*3600+mi*60) + sec
	}
	hasAudio := strings.Contains(s, "Audio:")
	return dur, hasAudio
}

func runFFmpegProgress(ctx context.Context, dur float64, args []string, onProgress func(float64)) (string, error) {
	full := append([]string{"-progress", "pipe:1", "-nostats"}, args...)
	cmd := exec.CommandContext(ctx, ffmpegPath, full...)
	hideWindow(cmd)
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	timeRe := regexp.MustCompile(`^out_time=(\d+):(\d+):([0-9.]+)`)
	for sc.Scan() {
		line := sc.Text()
		if onProgress != nil && dur > 0 {
			if m := timeRe.FindStringSubmatch(line); m != nil {
				h, _ := strconv.Atoi(m[1])
				mi, _ := strconv.Atoi(m[2])
				sec, _ := strconv.ParseFloat(m[3], 64)
				p := (float64(h*3600+mi*60) + sec) / dur * 100
				if p > 100 {
					p = 100
				}
				onProgress(p)
			}
		}
	}
	err = cmd.Wait()
	return errBuf.String(), err
}

func sceneCuts(ctx context.Context, src string, dur float64, onProgress func(float64)) []float64 {
	// fps=2 + tiny scale keeps 3-hour movies fast; timestamps stay on the real timeline.
	// Collect every frame's scene score, then pick cuts with an adaptive threshold
	// so both hard cuts and softer drama transitions are found.
	args := []string{"-i", src, "-vf", "fps=2,scale=320:-2,select='gte(scene,0)',metadata=print:key=lavfi.scene_score:file=-", "-f", "null", "-"}
	cmd := exec.CommandContext(ctx, ffmpegPath, append([]string{"-progress", "pipe:2", "-nostats"}, args...)...)
	hideWindow(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil
	}
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		return nil
	}
	type scored struct {
		t     float64
		score float64
	}
	var all []scored
	var curT float64
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "frame:") {
			if m := regexp.MustCompile(`pts_time:([0-9.]+)`).FindStringSubmatch(line); m != nil {
				curT, _ = strconv.ParseFloat(m[1], 64)
			}
		} else if strings.HasPrefix(line, "lavfi.scene_score=") {
			if v, err := strconv.ParseFloat(strings.TrimPrefix(line, "lavfi.scene_score="), 64); err == nil {
				all = append(all, scored{curT, v})
			}
			if onProgress != nil && dur > 0 && len(all)%60 == 0 {
				onProgress(math.Min(100, curT/dur*100))
			}
		}
	}
	_ = cmd.Wait()
	if len(all) == 0 {
		return nil
	}
	// adaptive threshold: mean + 3*std, clamped to [0.18, 0.5]
	var mean, sq float64
	for _, s := range all {
		mean += s.score
	}
	mean /= float64(len(all))
	for _, s := range all {
		sq += (s.score - mean) * (s.score - mean)
	}
	std := math.Sqrt(sq / float64(len(all)))
	thr := mean + 3*std
	if thr < 0.12 {
		thr = 0.12
	}
	if thr > 0.5 {
		thr = 0.5
	}
	var cuts []float64
	for i, s := range all {
		if s.score < thr || s.t < 0.5 || s.t > dur-1 {
			continue
		}
		// local maximum within ±1 frame
		if i > 0 && all[i-1].score > s.score {
			continue
		}
		if i+1 < len(all) && all[i+1].score > s.score {
			continue
		}
		if len(cuts) > 0 && s.t-cuts[len(cuts)-1] < 1.0 {
			continue
		}
		cuts = append(cuts, s.t)
	}
	sort.Float64s(cuts)
	return cuts
}

func audioEnergyDB(ctx context.Context, src string, dur float64, onProgress func(float64)) []float64 {
	// asetnsamples forces exactly 1-second frames so astats reset=1 yields a
	// true per-second RMS; values are additionally bucketed by pts_time.
	args := []string{"-i", src, "-vn", "-af", "aresample=8000,asetnsamples=n=8000,astats=metadata=1:reset=1,ametadata=print:key=lavfi.astats.Overall.RMS_level:file=-", "-f", "null", "-"}
	cmd := exec.CommandContext(ctx, ffmpegPath, append([]string{"-progress", "pipe:2", "-nostats"}, args...)...)
	hideWindow(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil
	}
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		return nil
	}
	nSecs := int(dur) + 2
	sumLin := make([]float64, nSecs)
	count := make([]int, nSecs)
	var curT float64
	seen := 0
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "frame:") {
			if m := regexp.MustCompile(`pts_time:([0-9.]+)`).FindStringSubmatch(line); m != nil {
				curT, _ = strconv.ParseFloat(m[1], 64)
			}
		} else if strings.HasPrefix(line, "lavfi.astats.Overall.RMS_level=") {
			v := strings.TrimPrefix(line, "lavfi.astats.Overall.RMS_level=")
			db := -70.0
			if v != "-inf" && v != "inf" {
				if f, err := strconv.ParseFloat(v, 64); err == nil {
					db = f
				}
			}
			sec := int(curT)
			if sec >= 0 && sec < nSecs {
				sumLin[sec] += math.Pow(10, db/10) // power-domain average
				count[sec]++
				seen++
			}
			if onProgress != nil && dur > 0 && seen%30 == 0 {
				onProgress(math.Min(100, curT/dur*100))
			}
		}
	}
	_ = cmd.Wait()
	vals := make([]float64, nSecs)
	last := -70.0
	for i := 0; i < nSecs; i++ {
		if count[i] > 0 {
			p := sumLin[i] / float64(count[i])
			if p <= 0 {
				vals[i] = -70
			} else {
				vals[i] = 10 * math.Log10(p)
			}
			last = vals[i]
		} else {
			vals[i] = last
		}
	}
	if seen == 0 {
		for i := range vals {
			vals[i] = -40
		}
	}
	return vals
}

func downsampleEnergy(db []float64, maxPoints int) []float64 {
	if len(db) == 0 {
		return nil
	}
	out := make([]float64, 0, maxPoints)
	step := float64(len(db)) / float64(maxPoints)
	if step < 1 {
		step = 1
	}
	for i := 0; i < len(db); i += int(step) {
		end := i + int(step)
		if end > len(db) {
			end = len(db)
		}
		maxV := -70.0
		for k := i; k < end; k++ {
			if db[k] > maxV {
				maxV = db[k]
			}
		}
		// normalize -60..0 dB -> 0..1
		v := (maxV + 60) / 60
		if v < 0 {
			v = 0
		}
		if v > 1 {
			v = 1
		}
		out = append(out, math.Round(v*1000)/1000)
	}
	return out
}

type segment struct {
	Start float64
	End   float64
	Score float64
}

// energyNorm returns the 90th-percentile per-second linear energy, used to
// normalize scores so loud dialogue stands out against quiet parts of the
// same video regardless of overall recording level.
func energyNorm(db []float64) float64 {
	if len(db) == 0 {
		return 1
	}
	lin := make([]float64, len(db))
	for i, v := range db {
		lin[i] = math.Pow(10, v/20)
	}
	sort.Float64s(lin)
	n := lin[int(float64(len(lin))*0.9)]
	if n <= 0 {
		n = lin[len(lin)-1]
	}
	if n <= 0 {
		n = 1
	}
	return n
}

// windowScore scores [start, start+len) using dialogue energy + scene activity.
// Dialogue = sustained moderate loudness (speech), not silence and not just noise peaks.
func windowScore(db []float64, scenes []float64, start, length, norm float64) float64 {
	s := int(start)
	e := int(start + length)
	if s < 0 {
		s = 0
	}
	if e > len(db) {
		e = len(db)
	}
	if e <= s {
		return 0
	}
	var sumLin, peak, dialogueSecs, silentSecs, sumSq float64
	for i := s; i < e; i++ {
		lin := math.Pow(10, db[i]/20)
		sumLin += lin
		sumSq += lin * lin
		if lin > peak {
			peak = lin
		}
		if db[i] >= -42 && db[i] <= -8 {
			dialogueSecs++
		}
		if db[i] < -50 {
			silentSecs++
		}
	}
	n := float64(e - s)
	mean := sumLin / n
	variance := sumSq/n - mean*mean
	if variance < 0 {
		variance = 0
	}
	dynamics := math.Min(1, math.Sqrt(variance)/norm) // speech has ups and downs
	dialogueRatio := dialogueSecs / n
	silenceRatio := silentSecs / n
	sceneCount := 0
	for _, c := range scenes {
		if c >= start && c < start+length {
			sceneCount++
		}
	}
	sceneScore := math.Min(1, float64(sceneCount)/6)
	score := (mean/norm)*1.7 + (peak/norm)*0.35 + dialogueRatio*0.5 + dynamics*0.3 + sceneScore*0.3 - silenceRatio*0.35
	if silenceRatio > 0.4 {
		score *= 0.4
	}
	if score < 0 {
		score = 0
	}
	return score
}

func snapToScene(scenes []float64, start float64) float64 {
	best := start
	for _, c := range scenes {
		if c <= start && start-c <= 3.0 {
			best = c
		}
		if c > start {
			break
		}
	}
	if best < 0 {
		best = 0
	}
	return best
}

func pickReelSegments(db []float64, scenes []float64, dur float64, reelLen, count int) []segment {
	norm := energyNorm(db)
	length := float64(reelLen)
	if dur < length {
		length = dur
	}
	if length <= 0 {
		return nil
	}
	type cand struct {
		start float64
		score float64
	}
	var cands []cand
	step := 5.0
	for s := 0.0; s+length <= dur+0.5; s += step {
		cands = append(cands, cand{s, windowScore(db, scenes, s, length, norm)})
	}
	if len(cands) == 0 {
		return []segment{{Start: 0, End: dur, Score: 1}}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
	var picked []segment
	for _, c := range cands {
		if len(picked) >= count {
			break
		}
		overlap := false
		for _, p := range picked {
			if c.start < p.End+8 && c.start+length > p.Start-8 {
				overlap = true
				break
			}
		}
		if overlap {
			continue
		}
		st := snapToScene(scenes, c.start)
		picked = append(picked, segment{Start: st, End: st + length, Score: c.score})
	}
	sort.Slice(picked, func(i, j int) bool { return picked[i].Start < picked[j].Start })
	return picked
}

// pickStorySegments: divide the whole timeline (even a 3-hour movie) into equal
// chapters and take the best dialogue scene from each — main story points in order.
func pickStorySegments(db []float64, scenes []float64, dur float64, storyMins int) []segment {
	norm := energyNorm(db)
	target := float64(storyMins * 60)
	if target >= dur {
		return []segment{{Start: 0, End: dur, Score: 1}}
	}
	segLen := 45.0
	parts := int(math.Round(target / segLen))
	if parts < 4 {
		parts = 4
	}
	if parts > 40 {
		parts = 40
	}
	segLen = target / float64(parts)
	partDur := dur / float64(parts)
	var segs []segment
	for i := 0; i < parts; i++ {
		partStart := float64(i) * partDur
		partEnd := partStart + partDur
		bestStart := partStart
		bestScore := -1.0
		for s := partStart; s+segLen <= partEnd+1; s += 5 {
			sc := windowScore(db, scenes, s, segLen, norm)
			if sc > bestScore {
				bestScore = sc
				bestStart = s
			}
		}
		st := snapToScene(scenes, bestStart)
		if st+segLen > dur {
			st = dur - segLen
		}
		segs = append(segs, segment{Start: st, End: st + segLen, Score: bestScore})
	}
	return segs
}

// ---------- rendering ----------

func dimsFor(aspect string, quality int) (int, int) {
	switch aspect {
	case "16:9":
		if quality >= 1080 {
			return 1920, 1080
		} else if quality >= 720 {
			return 1280, 720
		}
		return 854, 480
	case "1:1":
		if quality >= 1080 {
			return 1080, 1080
		} else if quality >= 720 {
			return 720, 720
		}
		return 480, 480
	case "4:5":
		if quality >= 1080 {
			return 1080, 1350
		} else if quality >= 720 {
			return 720, 900
		}
		return 480, 600
	default: // 9:16
		if quality >= 1080 {
			return 1080, 1920
		} else if quality >= 720 {
			return 720, 1280
		}
		return 480, 854
	}
}

func escFilterPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.ReplaceAll(p, ":", "\\:")
	p = strings.ReplaceAll(p, "'", "\\'")
	return p
}

func logoOverlayXY(pos string) (string, string) {
	m := 24
	switch pos {
	case "tl":
		return fmt.Sprintf("%d", m), fmt.Sprintf("%d", m)
	case "tr":
		return fmt.Sprintf("W-w-%d", m), fmt.Sprintf("%d", m)
	case "bl":
		return fmt.Sprintf("%d", m), fmt.Sprintf("H-h-%d", m)
	case "tc":
		return "(W-w)/2", fmt.Sprintf("%d", m)
	case "bc":
		return "(W-w)/2", fmt.Sprintf("H-h-%d", m)
	case "center":
		return "(W-w)/2", "(H-h)/2"
	default: // br
		return fmt.Sprintf("W-w-%d", m), fmt.Sprintf("H-h-%d", m)
	}
}

func renderSegment(ctx context.Context, job *Job, src string, start, length float64, outPath string, cues []Cue, onProgress func(float64)) error {
	W, H := dimsFor(job.Aspect, job.Quality)
	_, hasAudio := probeVideo(src)
	speed := job.Speed
	if speed < 0.5 || speed > 2 {
		speed = 1
	}
	outLen := length / speed
	args := []string{"-y", "-ss", strconv.FormatFloat(start, 'f', 2, 64), "-t", strconv.FormatFloat(length, 'f', 2, 64), "-i", src}
	inputIdx := 1
	musicIdx, logoIdx := -1, -1
	if job.MusicFile != "" {
		if _, err := os.Stat(job.MusicFile); err == nil {
			args = append(args, "-stream_loop", "-1", "-i", job.MusicFile)
			musicIdx = inputIdx
			inputIdx++
		}
	}
	if job.LogoFile != "" {
		if _, err := os.Stat(job.LogoFile); err == nil {
			args = append(args, "-i", job.LogoFile)
			logoIdx = inputIdx
			inputIdx++
		}
	}
	// shaped-text PNG inputs (subtitles + overlay text)
	type cueInput struct {
		idx    int
		cs, ce float64
	}
	var cueInputs []cueInput
	textIdx := -1
	outDir := filepath.Dir(outPath)
	if job.Subtitles && len(cues) > 0 {
		fs := W / 16
		if fs < 26 {
			fs = 26
		}
		if fs > 60 {
			fs = 60
		}
		ci := 0
		for _, c := range cues {
			cs := (c.Start - start) / speed
			ce := (c.End - start) / speed
			if ce <= 0 || cs >= outLen {
				continue
			}
			if cs < 0 {
				cs = 0
			}
			if ce > outLen {
				ce = outLen
			}
			if ce-cs < 0.25 {
				continue
			}
			pngPath := filepath.Join(outDir, fmt.Sprintf("cue-%d-%d.png", int(start*10), ci))
			if _, _, ok := renderTextPNG(c.Text, fs, W-70, pngPath); !ok {
				continue
			}
			args = append(args, "-loop", "1", "-t", strconv.FormatFloat(outLen, 'f', 2, 64), "-i", pngPath)
			cueInputs = append(cueInputs, cueInput{inputIdx, cs, ce})
			inputIdx++
			ci++
			if ci >= 40 {
				break
			}
		}
	}
	if strings.TrimSpace(job.TextOverlay) != "" {
		fs := W / 18
		if fs < 24 {
			fs = 24
		}
		pngPath := filepath.Join(outDir, "overlay-text.png")
		if _, _, ok := renderTextPNG(job.TextOverlay, fs, W-70, pngPath); ok {
			args = append(args, "-loop", "1", "-t", strconv.FormatFloat(outLen, 'f', 2, 64), "-i", pngPath)
			textIdx = inputIdx
			inputIdx++
		}
	}
	if !hasAudio && musicIdx < 0 {
		args = append(args, "-f", "lavfi", "-i", "anullsrc=channel_layout=stereo:sample_rate=48000")
		inputIdx++
	}

	// video filter chain
	var vf strings.Builder
	cropXExpr := "(iw-ow)/2"
	if job.CropX == "left" {
		cropXExpr = "0"
	} else if job.CropX == "right" {
		cropXExpr = "iw-ow"
	}
	if job.Fit == "blurpad" {
		fmt.Fprintf(&vf, "[0:v]split=2[bgs][fgs];[bgs]scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d,gblur=sigma=40[bg];[fgs]scale=%d:%d:force_original_aspect_ratio=decrease[fg];[bg][fg]overlay=(W-w)/2:(H-h)/2,fps=30,format=yuv420p[v0]", W, H, W, H, W, H)
	} else {
		fmt.Fprintf(&vf, "[0:v]scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d:%s:0,fps=30,format=yuv420p[v0]", W, H, W, H, cropXExpr)
	}
	cur := "v0"
	step := 1
	nextLabel := func() string {
		l := fmt.Sprintf("v%d", step)
		step++
		return l
	}
	if job.Zoom {
		nl := nextLabel()
		fmt.Fprintf(&vf, ";[%s]zoompan=z='1+0.10*min(on/180,1)':x='iw/2-(iw/zoom/2)':y='ih/2-(ih/zoom/2)':d=1:s=%dx%d:fps=30[%s]", cur, W, H, nl)
		cur = nl
	}
	if job.Enhance {
		nl := nextLabel()
		fmt.Fprintf(&vf, ";[%s]eq=contrast=1.06:brightness=0.02:saturation=1.18,unsharp=5:5:0.6[%s]", cur, nl)
		cur = nl
	}
	if job.Fade {
		nl := nextLabel()
		fadeOut := outLen - 0.4
		if fadeOut < 0.4 {
			fadeOut = 0.4
		}
		fmt.Fprintf(&vf, ";[%s]fade=t=in:st=0:d=0.4,fade=t=out:st=%.2f:d=0.4[%s]", cur, fadeOut, nl)
		cur = nl
	}
	if speed != 1 {
		nl := nextLabel()
		fmt.Fprintf(&vf, ";[%s]setpts=PTS/%.3f[%s]", cur, speed, nl)
		cur = nl
	}
	for _, ci := range cueInputs {
		subY := "H-h-70"
		if textIdx >= 0 && job.TextPos == "bottom" {
			subY = "H-h-170"
		}
		subX := "(W-w)/2"
		if logoIdx >= 0 && job.LogoPos == "br" {
			subX = "(W-w)/2-45"
		} else if logoIdx >= 0 && job.LogoPos == "bl" {
			subX = "(W-w)/2+45"
		}
		nl := nextLabel()
		fmt.Fprintf(&vf, ";[%s][%d:v]overlay=%s:%s:enable='between(t,%.2f,%.2f)'[%s]", cur, ci.idx, subX, subY, ci.cs, ci.ce, nl)
		cur = nl
	}
	if logoIdx >= 0 {
		lw := W * job.LogoSize / 100
		if lw < 40 {
			lw = 40
		}
		x, y := logoOverlayXY(job.LogoPos)
		nl := nextLabel()
		fmt.Fprintf(&vf, ";[%d:v]scale=%d:-1,format=rgba,colorchannelmixer=aa=%.2f[lg];[%s][lg]overlay=%s:%s[%s]", logoIdx, lw, job.LogoOpacity, cur, x, y, nl)
		cur = nl
	}
	if textIdx >= 0 {
		yExpr := "H-h-50"
		if job.TextPos == "top" {
			yExpr = "50"
		} else if job.TextPos == "center" {
			yExpr = "(H-h)/2"
		}
		nl := nextLabel()
		fmt.Fprintf(&vf, ";[%s][%d:v]overlay=(W-w)/2:%s[%s]", cur, textIdx, yExpr, nl)
		cur = nl
	}
	vf.WriteString(";")
	// audio filter (atempo applies the speed change)
	fadeOutStart := outLen - 2
	if fadeOutStart < 0 {
		fadeOutStart = 0
	}
	tempo := ""
	if speed != 1 {
		tempo = fmt.Sprintf(",atempo=%.3f", speed)
	}
	switch {
	case hasAudio && musicIdx >= 0 && job.KeepAudio:
		fmt.Fprintf(&vf, "[0:a]aresample=48000%s,volume=1.0[a0];[%d:a]atrim=0:%.2f,asetpts=PTS-STARTPTS,aresample=48000,volume=%.2f,afade=t=in:st=0:d=1,afade=t=out:st=%.2f:d=2[a1];[a0][a1]amix=inputs=2:duration=first:normalize=0,loudnorm=I=-16:TP=-1.5:LRA=11[aout]", tempo, musicIdx, outLen, job.MusicVol, fadeOutStart)
	case musicIdx >= 0:
		fmt.Fprintf(&vf, "[%d:a]atrim=0:%.2f,asetpts=PTS-STARTPTS,aresample=48000,volume=%.2f,afade=t=in:st=0:d=1,afade=t=out:st=%.2f:d=2,loudnorm=I=-16:TP=-1.5:LRA=11[aout]", musicIdx, outLen, math.Max(job.MusicVol, 0.6), fadeOutStart)
	case hasAudio:
		fmt.Fprintf(&vf, "[0:a]aresample=48000%s,loudnorm=I=-16:TP=-1.5:LRA=11[aout]", tempo)
	default:
		fmt.Fprintf(&vf, "[%d:a]atrim=0:%.2f[aout]", inputIdx-1, outLen)
	}

	preset := "veryfast"
	threads := "0"
	if job.Eco {
		preset = "faster"
		threads = "2"
	}
	crf := "21"
	if job.Quality <= 480 {
		crf = "26"
	} else if job.Quality <= 720 {
		crf = "23"
	}
	args = append(args,
		"-filter_complex", vf.String(),
		"-map", "["+cur+"]", "-map", "[aout]",
		"-c:v", "libx264", "-preset", preset, "-crf", crf, "-threads", threads,
		"-c:a", "aac", "-b:a", "160k", "-ar", "48000",
		"-t", strconv.FormatFloat(outLen, 'f', 2, 64),
		"-movflags", "+faststart", outPath)
	errText, err := runFFmpegProgress(ctx, outLen, args, onProgress)
	if err != nil {
		tail := errText
		if len(tail) > 400 {
			tail = tail[len(tail)-400:]
		}
		return fmt.Errorf("%s", strings.TrimSpace(tail))
	}
	return nil
}

func makeThumb(videoPath, thumbPath string) {
	cmd := exec.Command(ffmpegPath, "-y", "-ss", "1", "-i", videoPath, "-frames:v", "1", "-vf", "scale=360:-2", thumbPath)
	hideWindow(cmd)
	_ = cmd.Run()
}

func renderOneOutput(ctx context.Context, job *Job, src string, seg segment, outDir string, cues []Cue, num int, label string) (Output, error) {
	outPath := filepath.Join(outDir, fmt.Sprintf("reel-%d.mp4", num))
	thumbPath := filepath.Join(outDir, fmt.Sprintf("reel-%d.jpg", num))
	err := renderSegment(ctx, job, src, seg.Start, seg.End-seg.Start, outPath, cues, nil)
	if err != nil {
		return Output{}, err
	}
	if job.SilenceCut {
		silenceCutFile(ctx, outPath)
	}
	makeThumb(outPath, thumbPath)
	return Output{File: outPath, Thumb: thumbPath, Start: seg.Start, End: seg.End, Score: seg.Score, Label: label}, nil
}

func renderStory(ctx context.Context, job *Job, src string, segs []segment, outDir string, cues []Cue, onProgress func(float64)) (Output, error) {
	tmpDir := filepath.Join(jobsDir, strconv.Itoa(job.ID), "storytmp")
	_ = os.MkdirAll(tmpDir, 0o755)
	var listLines []string
	for i, seg := range segs {
		segPath := filepath.Join(tmpDir, fmt.Sprintf("seg-%03d.mp4", i))
		base := float64(i) / float64(len(segs)) * 90
		span := 90 / float64(len(segs))
		err := renderSegment(ctx, job, src, seg.Start, seg.End-seg.Start, segPath, cues, func(p float64) {
			if onProgress != nil {
				onProgress(base + p/100*span)
			}
		})
		if err != nil {
			return Output{}, fmt.Errorf("অংশ %d রেন্ডার ব্যর্থ: %w", i+1, err)
		}
		abs, _ := filepath.Abs(segPath)
		listLines = append(listLines, fmt.Sprintf("file '%s'", strings.ReplaceAll(abs, "'", "'\\''")))
	}
	listFile := filepath.Join(tmpDir, "concat.txt")
	_ = os.WriteFile(listFile, []byte(strings.Join(listLines, "\n")), 0o644)
	outPath := filepath.Join(outDir, "story-summary.mp4")
	thumbPath := filepath.Join(outDir, "story-summary.jpg")
	_, err := runFFmpegProgress(ctx, float64(job.StoryMins*60), []string{"-y", "-f", "concat", "-safe", "0", "-i", listFile, "-c", "copy", "-movflags", "+faststart", outPath}, func(p float64) {
		if onProgress != nil {
			onProgress(90 + p*0.1)
		}
	})
	if err != nil {
		// fallback re-encode concat
		_, err2 := runFFmpegProgress(ctx, float64(job.StoryMins*60), []string{"-y", "-f", "concat", "-safe", "0", "-i", listFile, "-c:v", "libx264", "-preset", "veryfast", "-crf", "21", "-c:a", "aac", "-movflags", "+faststart", outPath}, nil)
		if err2 != nil {
			return Output{}, err2
		}
	}
	makeThumb(outPath, thumbPath)
	total := 0.0
	for _, s := range segs {
		total += s.End - s.Start
	}
	return Output{
		File: outPath, Thumb: thumbPath, Start: 0, End: total, Score: 1,
		Label: fmt.Sprintf("স্টোরি সামারি (%dটি মূল অংশ)", len(segs)),
	}, nil
}
