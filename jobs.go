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
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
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
	storyMins := getInt("storyMins", 0) // 0 = auto by duration
	if storyMins < 0 {
		storyMins = 0
	}
	if storyMins > 60 {
		storyMins = 60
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

	outFolder := ""
	if of := get("outputFolder"); of != "" {
		if norm, nerr := normalizeOutputPath(of); nerr == nil && norm != "" {
			outFolder = norm
		}
	}

	job := Job{
		ID: jobID, UserID: u.ID, SourceType: sourceType, Source: source, OutputFolder: outFolder,
		Title: title, Platform: platformOf(url), Mode: mode, Aspect: aspect,
		Quality: quality, ReelLen: reelLen, ReelCount: reelCount, StoryMins: storyMins,
		Fit: fit, CropX: get("cropX"),
		MusicFile: musicFile, MusicVol: getFloat("musicVol", 0.25),
		KeepAudio: get("keepAudio") != "0",
		LogoFile:  logoFile, LogoPos: logoPos, LogoSize: getInt("logoSize", 18),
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
	var rms *mediaSource
	if _, err := os.Stat(src); err == nil {
		d, ha := probeVideo(src)
		rms = fileSource(src, d, ha)
	} else if j.SourceType == "url" && j.LiveMinutes == 0 {
		// streamed job: re-fetch stream URLs for the edit
		if info, ferr := fetchStreamInfo(r.Context(), j.Source); ferr == nil {
			rms = info.renderSource(j.Quality)
		}
	}
	if rms == nil {
		storeMu.Unlock()
		writeErr(w, 409, "মূল ভিডিও আর নেই — নতুন কাজ তৈরি করুন")
		return
	}
	if len(j.CropFrac) == 4 {
		rms.crop = &cropFrac{W: j.CropFrac[0], H: j.CropFrac[1], X: j.CropFrac[2], Y: j.CropFrac[3]}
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
		err := renderSegment(ctx, &editJob, rms, start, end-start, tmp, loadCues(id), func(p float64) {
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

// estimateETA converts elapsed time + completed fraction into a sane
// remaining-seconds estimate (0 = not enough data yet). extra adds a
// fixed estimate for upcoming phases (e.g. rendering after analysis).
func estimateETA(elapsed, frac, extra float64) int {
	if frac < 0.03 || elapsed < 4 {
		return 0
	}
	eta := elapsed*(1-frac)/frac + extra
	if eta < 5 {
		eta = 5
	}
	if eta > 7200 {
		eta = 7200
	}
	return int(eta)
}

func updateJobETA(id int, eta int) {
	storeMu.Lock()
	defer storeMu.Unlock()
	if j := findJob(id); j != nil {
		j.ETASeconds = eta
		saveStoreLocked()
	}
}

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
	if status == "done" || status == "error" || status == "cancelled" {
		j.ETASeconds = 0
	}
	saveStoreLocked()
}

// renderSem caps concurrent x264 encodes across all jobs (CPU-bound).
var renderSem = make(chan struct{}, 4)

// runningJobs counts in-flight processJob goroutines (guarded by storeMu).
var runningJobs int

const maxConcurrentJobs = 3

func workerLoop() {
	for {
		time.Sleep(400 * time.Millisecond)
		storeMu.Lock()
		if runningJobs >= maxConcurrentJobs {
			storeMu.Unlock()
			continue
		}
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
		runningJobs++
		saveStoreLocked()
		storeMu.Unlock()
		go func(jc Job) {
			defer func() {
				storeMu.Lock()
				runningJobs--
				storeMu.Unlock()
			}()
			processJob(jc)
		}(jobCopy)
	}
}

func processJob(job Job) {
	// A job must never hang forever: 90 minutes is far beyond any
	// legitimate phone job (a 3-hour movie summary renders in well
	// under an hour); on deadline the job fails fast with a clear
	// Bengali reason instead of sitting on one stage forever.
	// (Previously the context never expired, so one stalled network
	// read or hung ffmpeg left the job — and the UI — stuck.)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Minute)
	cancelMu.Lock()
	cancels[job.ID] = cancel
	cancelMu.Unlock()
	defer func() {
		cancelMu.Lock()
		delete(cancels, job.ID)
		cancelMu.Unlock()
		cancel()
		if ctx.Err() == context.DeadlineExceeded {
			storeMu.Lock()
			if j := findJob(job.ID); j != nil && j.Status != "done" && j.Status != "cancelled" && j.Status != "error" {
				j.Status = "error"
				j.Error = "সময় শেষ হয়েছে — ভিডিওটি প্রসেস করা যায়নি। ছোট ভিডিও দিয়ে আবার চেষ্টা করুন।"
				j.Stage = "সমস্যা হয়েছে"
				saveStoreLocked()
			}
			storeMu.Unlock()
		}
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

	// story videos need no source video: render straight from scenes.
	if job.Mode == "storyvideo" {
		processStoryVideoJob(ctx, job, jobDir, fail, cancelled)
		return
	}

	// 1) obtain the media source — URL jobs stream directly (no full
	// download); file/live jobs use a local file. Streaming failures
	// fall back to the classic download path.
	var ms *mediaSource
	var sInfo *streamInfo
	var chapters []chapterRange
	streamMode := false
	dur := 0.0
	downloadToFile := func() bool {
		if _, err := os.Stat(src); err != nil {
			if err := downloadSource(ctx, &job, src); err != nil {
				if cancelled() {
					return false
				}
				fail(err.Error())
				return false
			}
		}
		d, ha := probeVideo(src)
		dur = d
		ms = fileSource(src, d, ha)
		streamMode = false
		return true
	}
	if job.SourceType == "file" {
		if _, err := os.Stat(src); err != nil {
			setJobProgress(job.ID, "downloading", "আপলোড করা ভিডিও প্রস্তুত হচ্ছে…", 5)
			if err := copyFile(job.Source, src); err != nil {
				fail("ভিডিও ফাইল পড়া যায়নি")
				return
			}
		}
		d, ha := probeVideo(src)
		dur = d
		ms = fileSource(src, d, ha)
	} else if job.LiveMinutes > 0 {
		if _, err := os.Stat(src); err != nil {
			if err := recordLive(ctx, &job, src); err != nil {
				if cancelled() {
					return
				}
				fail(err.Error())
				return
			}
		}
		d, ha := probeVideo(src)
		dur = d
		ms = fileSource(src, d, ha)
	} else if _, err := os.Stat(src); err == nil {
		// resumed job with an already-downloaded source
		d, ha := probeVideo(src)
		dur = d
		ms = fileSource(src, d, ha)
	} else {
		setJobProgress(job.ID, "analyzing", "ভিডিওর তথ্য নেওয়া হচ্ছে…", 3)
		info, ferr := fetchStreamInfo(ctx, job.Source)
		if ferr == nil && info.Duration <= 0 && !info.IsLive {
			if d, ha := probeStreamDuration(info); d > 0 {
				info.Duration = d
				info.HasAudio = ha
			}
		}
		if ferr == nil && !info.IsLive && info.Duration > 0 {
			sInfo = info
			dur = info.Duration
			chapters = info.Chapters
			if job.Title == "" && info.Title != "" {
				job.Title = info.Title
				storeMu.Lock()
				if j := findJob(job.ID); j != nil {
					j.Title = info.Title
					saveStoreLocked()
				}
				storeMu.Unlock()
			}
			if ams := info.analysisSource(); ams != nil {
				ms = ams
				streamMode = true
			}
		}
		if ms == nil {
			if !downloadToFile() {
				return
			}
		}
	}
	if cancelled() {
		return
	}
	if dur <= 0 {
		fail("ভিডিও পড়া যায়নি — ফাইল/লিংক ঠিক আছে কিনা দেখুন")
		return
	}
	if job.Title == "" {
		job.Title = "ভিডিও"
	}

	// 2) one-pass analysis: scene cuts + dialogue/speech energy
	analyzeLabel := "ভিডিও বিশ্লেষণ হচ্ছে (সিন + সংলাপ খোঁজা হচ্ছে)…"
	if streamMode {
		analyzeLabel = "সরাসরি স্ট্রিম থেকে AI বিশ্লেষণ হচ্ছে (ডাউনলোড ছাড়াই)…"
	}
	setJobProgress(job.ID, "analyzing", analyzeLabel, 8)
	anWorkers := 8
	if job.Eco {
		anWorkers = 3
	}
	// Phones are weak: 8–12 concurrent ffmpeg processes thrash a
	// 4GB phone (OOM risk, UI starvation). On ≤4 CPUs cap analysis
	// to 2 workers — slower per job, but the app stays alive and
	// responsive. Desktops keep the full pool.
	if runtime.NumCPU() <= 4 && anWorkers > 2 {
		anWorkers = 2
	}
	setStreamed := func(v bool) {
		storeMu.Lock()
		if j := findJob(job.ID); j != nil {
			j.Streamed = v
			saveStoreLocked()
		}
		storeMu.Unlock()
		job.Streamed = v
	}
	setStreamed(streamMode)
	// subtitles fetch in parallel with analysis (independent network work)
	var cueCh chan []Cue
	if job.Subtitles || job.SubFile != "" {
		cueCh = make(chan []Cue, 1)
		go func() { cueCh <- fetchSubtitles(ctx, &job) }()
	}
	var cached *analysisCache
	if streamMode {
		cached = loadAnalysisCache(job.Source, dur)
	}
	var scenes, energyDB, speechDB []float64
	var anErr error
	renderEst := float64(job.ReelCount*job.ReelLen) * 0.7
	if job.Mode == "story" {
		renderEst = float64(resolveStoryMins(dur, job.StoryMins)) * 60 * 0.7
	}
	anStart := time.Now()
	etaEMA := 0.0
	anProgress := func(p float64) {
		setJobProgress(job.ID, "analyzing", analyzeLabel, 8+p*0.42)
		if eta := estimateETA(time.Since(anStart).Seconds(), p, renderEst); eta > 0 {
			if etaEMA == 0 {
				etaEMA = float64(eta)
			} else {
				etaEMA = etaEMA*0.6 + float64(eta)*0.4
			}
			updateJobETA(job.ID, int(etaEMA))
		}
	}
	if cached != nil {
		scenes, energyDB, speechDB = cached.Scenes, cached.Energy, cached.Speech
		setJobProgress(job.ID, "analyzing", "আগের বিশ্লেষণ পাওয়া গেছে — সরাসরি রেন্ডারে যাচ্ছে…", 50)
		updateJobETA(job.ID, int(renderEst))
	} else {
		scenes, energyDB, speechDB, anErr = analyzeMedia(ctx, ms, dur, jobDir, anWorkers, anProgress)
	}
	if cancelled() {
		return
	}
	streamFailed := func() bool {
		return anErr != nil || (len(scenes) == 0 && energyAllFlat(energyDB))
	}
	if streamMode && cached == nil && streamFailed() {
		// retry once with fresh stream URLs and the alternate format
		// family (some progressive formats are unreadable by ffmpeg)
		setJobProgress(job.ID, "analyzing", "স্ট্রিম আবার চেষ্টা করা হচ্ছে…", 10)
		if info2, ferr := fetchStreamInfo(ctx, job.Source); ferr == nil {
			if ams2 := info2.analysisSourceAlt(false); ams2 != nil {
				sInfo = info2
				ms = ams2
				scenes, energyDB, speechDB, anErr = analyzeMedia(ctx, ms, dur, jobDir, anWorkers, anProgress)
				if cancelled() {
					return
				}
			}
		}
	}
	if streamMode && cached == nil && streamFailed() {
		// streaming analysis failed — fall back to download + local analysis
		setJobProgress(job.ID, "downloading", "সরাসরি স্ট্রিমে সমস্যা — ডাউনলোড করে করা হচ্ছে…", 12)
		if !downloadToFile() {
			return
		}
		setStreamed(false)
		if dur <= 0 {
			fail("ভিডিও পড়া যায়নি — ফাইল/লিংক ঠিক আছে কিনা দেখুন")
			return
		}
		scenes, energyDB, speechDB, anErr = analyzeMedia(ctx, ms, dur, jobDir, anWorkers, func(p float64) {
			setJobProgress(job.ID, "analyzing", "ভিডিও বিশ্লেষণ হচ্ছে (সিন + সংলাপ খোঁজা হচ্ছে)…", 15+p*0.4)
		})
		if cancelled() {
			return
		}
	}
	if anErr != nil {
		fail("বিশ্লেষণ ব্যর্থ: " + anErr.Error())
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

	// blocked ranges: SponsorBlock (ads/intro/outro) + speech-free edges
	var blocked []timeRange
	if job.SourceType == "url" {
		blocked = append(blocked, fetchSponsorRanges(ctx, job.Source)...)
	}
	blocked = append(blocked, edgeSpeechRanges(energyDB, speechDB, dur)...)

	// black-bar detection: render the real picture area full-screen
	if cached != nil && len(cached.CropFrac) == 4 {
		cf := &cropFrac{W: cached.CropFrac[0], H: cached.CropFrac[1], X: cached.CropFrac[2], Y: cached.CropFrac[3]}
		ms.crop = cf
		job.CropFrac = cached.CropFrac
		storeMu.Lock()
		if j := findJob(job.ID); j != nil {
			j.CropFrac = job.CropFrac
			saveStoreLocked()
		}
		storeMu.Unlock()
	} else if cf := detectContentCrop(ctx, ms, dur); cf != nil {
		ms.crop = cf
		job.CropFrac = []float64{cf.W, cf.H, cf.X, cf.Y}
		storeMu.Lock()
		if j := findJob(job.ID); j != nil {
			j.CropFrac = job.CropFrac
			saveStoreLocked()
		}
		storeMu.Unlock()
		log.Printf("job %d: black bars detected, content crop w=%.2f h=%.2f x=%.2f y=%.2f", job.ID, cf.W, cf.H, cf.X, cf.Y)
	}

	// subtitles (for burn-in + caption generation) — fetched in parallel above
	var cues []Cue
	if cueCh != nil {
		cues = <-cueCh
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
		job.StoryMins = resolveStoryMins(dur, job.StoryMins)
		storeMu.Lock()
		if j := findJob(job.ID); j != nil {
			j.StoryMins = job.StoryMins
			saveStoreLocked()
		}
		storeMu.Unlock()
		segments = pickStorySegments(energyDB, speechDB, scenes, dur, job.StoryMins, chapters, blocked)
	} else {
		segments = pickReelSegments(energyDB, speechDB, scenes, dur, job.ReelLen, job.ReelCount, blocked)
	}
	if len(segments) == 0 {
		fail("হাইলাইট খুঁজে পাওয়া যায়নি — আরেকটি ভিডিও দিয়ে চেষ্টা করুন")
		return
	}
	// Log the picked segments with their source times: the story
	// summary must be whole scenes, so the boundaries are the proof —
	// each segment must start/end on a scene cut or a quiet-run end.
	for i, sg := range segments {
		log.Printf("job %d: segment %d [%.1f-%.1f] (%.1fs) score=%.2f", job.ID, i+1, sg.Start, sg.End, sg.End-sg.Start, sg.Score)
	}
	// audio-first analysis: verify segment boundaries against real scene
	// cuts fetched only around the boundaries (tiny transfer)
	if streamMode && cached == nil && ms.isStream() && ms.audioURL != "" {
		setJobProgress(job.ID, "analyzing", "সিনের সীমানা যাচাই হচ্ছে…", 66)
		var cuts []float64
		segments, cuts = refineWithScenes(ctx, ms, segments, energyDB, dur, jobDir)
		if len(cuts) > 0 {
			scenes = cuts
			storeMu.Lock()
			if j := findJob(job.ID); j != nil {
				j.Scenes = scenes
				saveStoreLocked()
			}
			storeMu.Unlock()
		}
		if cancelled() {
			return
		}
	}
	if streamMode && cached == nil && anErr == nil {
		saveAnalysisCache(job.Source, &analysisCache{
			Dur: dur, Scenes: scenes, Energy: energyDB, Speech: speechDB,
			CropFrac: job.CropFrac, HasAudio: ms.hasAudio,
		})
	}

	// 4) render
	storeMu.Lock()
	jobUser := findUser(job.UserID)
	outRoot := outputRoot
	if jobUser != nil {
		outRoot = outputRootFor(jobUser)
	}
	if job.OutputFolder != "" {
		outRoot = job.OutputFolder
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

	// 4) render — stream mode renders segments straight from the
	// high-quality stream; on failure it refreshes stream URLs once,
	// then falls back to downloading the source and rendering locally.
	var err error
	renderAll := func(rms *mediaSource) ([]Output, error) {
		var outs []Output
		if job.Mode == "story" {
			setJobProgress(job.ID, "rendering", fmt.Sprintf("স্টোরি সামারি বানানো হচ্ছে (%dটি মূল অংশ)…", len(segments)), 65)
			storyRenderStart := time.Now()
			out, err := renderStory(ctx, &job, rms, segments, outDir, cues, func(p float64) {
				setJobProgress(job.ID, "rendering", "স্টোরি সামারি রেন্ডার হচ্ছে…", 65+p*0.33)
				if eta := estimateETA(time.Since(storyRenderStart).Seconds(), p/100, 0); eta > 0 {
					updateJobETA(job.ID, eta)
				}
			})
			if err != nil {
				return nil, err
			}
			outs = append(outs, out)
			return outs, nil
		}
		// reels: render in parallel (4 at a time unless Eco)
		workers := 4
		if job.Eco {
			workers = 1
		}
		sem := make(chan struct{}, workers)
		renderStart := time.Now()
		results := make([]*Output, len(segments))
		doneCount := 0
		var mu sync.Mutex
		var wg sync.WaitGroup
		for i, seg := range segments {
			wg.Add(1)
			go func(i int, seg segment) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				if cancelled() {
					return
				}
				o, err := renderOneOutput(ctx, &job, rms, seg, outDir, cues, i+1, fmt.Sprintf("রিলস %d", i+1))
				mu.Lock()
				doneCount++
				setJobProgress(job.ID, "rendering", fmt.Sprintf("রিলস রেন্ডার হচ্ছে (%d/%d)…", doneCount, len(segments)), 65+float64(doneCount)/float64(len(segments))*33)
				if eta := estimateETA(time.Since(renderStart).Seconds(), float64(doneCount)/float64(len(segments)), 0); eta > 0 {
					updateJobETA(job.ID, eta)
				}
				mu.Unlock()
				if err != nil {
					log.Printf("job %d reel %d render failed: %v", job.ID, i+1, err)
					return
				}
				results[i] = &o
			}(i, seg)
		}
		wg.Wait()
		for _, r := range results {
			if r != nil {
				outs = append(outs, *r)
			}
		}
		if len(outs) == 0 {
			return nil, fmt.Errorf("সব রিলস রেন্ডার ব্যর্থ")
		}
		return outs, nil
	}

	var outputs []Output
	if streamMode && sInfo != nil {
		rms := sInfo.renderSource(job.Quality)
		if rms != nil {
			rms.crop = ms.crop
		}
		if rms != nil {
			setJobProgress(job.ID, "rendering", "সরাসরি স্ট্রিম থেকে ফুল কোয়ালিটিতে রেন্ডার হচ্ছে…", 63)
			outputs, err = renderAll(rms)
			if err != nil && !cancelled() {
				// stream URLs may have expired — refresh once and retry
				if info2, ferr := fetchStreamInfo(ctx, job.Source); ferr == nil {
					sInfo = info2
					if rms2 := info2.renderSource(job.Quality); rms2 != nil {
						rms2.crop = ms.crop
						outputs, err = renderAll(rms2)
					}
				}
			}
		} else {
			err = fmt.Errorf("রেন্ডার স্ট্রিম পাওয়া যায়নি")
		}
		if err != nil && !cancelled() {
			setJobProgress(job.ID, "downloading", "স্ট্রিম রেন্ডারে সমস্যা — ডাউনলোড করে রেন্ডার করা হচ্ছে…", 63)
			if downloadToFile() {
				outputs, err = renderAll(ms)
			}
		}
	} else {
		outputs, err = renderAll(ms)
	}
	if cancelled() {
		return
	}
	if err != nil {
		fail("রেন্ডার ব্যর্থ: " + err.Error())
		return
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
			slice := transcriptSlice(cues, outputs[i].Start, outputs[i].End)
			if slice == "" {
				slice = job.Transcript
			}
			outputs[i].Caption = generateCaptions(job.Title, slice, job.Platform, outputs[i].Label, int64(job.ID*100+i))[0]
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
			notifyLocked(j.UserID, "done", fmt.Sprintf("স্টোরি সামারি তৈরি! %s — মূল অংশ দিয়ে %d মিনিটের ভিডিও।", job.Title, job.StoryMins))
		} else {
			notifyLocked(j.UserID, "done", fmt.Sprintf("%dটি রিলস তৈরি! %s", len(outputs), job.Title))
		}
		saveStoreLocked()
	}
	storeMu.Unlock()
}

// joinWithCrossfade joins story parts with 0.4s video/audio crossfades.
func joinWithCrossfade(ctx context.Context, job *Job, segs []segment, tmpDir, outPath string, onProgress func(float64)) error {
	speed := job.Speed
	if speed < 0.5 || speed > 2 {
		speed = 1
	}
	args := []string{"-y"}
	for i := range segs {
		args = append(args, "-i", filepath.Join(tmpDir, fmt.Sprintf("seg-%03d.mp4", i)))
	}
	const fade = 0.4
	var fc strings.Builder
	offset := 0.0
	curV, curA := "[0:v]", "[0:a]"
	total := 0.0
	for i, sg := range segs {
		d := (sg.End - sg.Start) / speed
		total += d
		if i == 0 {
			offset = d - fade
			continue
		}
		nv := fmt.Sprintf("[vx%d]", i)
		na := fmt.Sprintf("[ax%d]", i)
		fmt.Fprintf(&fc, "%s[%d:v]xfade=transition=fade:duration=%.2f:offset=%.2f%s;", curV, i, fade, offset, nv)
		fmt.Fprintf(&fc, "%s[%d:a]acrossfade=d=%.2f%s;", curA, i, fade, na)
		curV, curA = nv, na
		offset += d - fade
	}
	total -= fade * float64(len(segs)-1)
	args = append(args, "-filter_complex", strings.TrimSuffix(fc.String(), ";"),
		"-map", curV, "-map", curA,
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "21",
		"-c:a", "aac", "-b:a", "160k", "-ar", "48000",
		"-movflags", "+faststart", outPath)
	_, err := runFFmpegProgress(ctx, total, args, onProgress)
	return err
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
		return downloadNative(ctx, job, src)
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
		// Cap retries: previously 120 attempts × 30s sleeps could keep
		// a job "downloading" for up to an hour on a dead network.
		// 6 attempts (~3 min) is enough for a transient outage; after
		// that the job fails fast with a clear Bengali reason.
		if isNetworkError(errText) && attempt < 6 {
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
	var streamURL string
	if ytdlpPath == "" {
		info, ierr := fetchStreamInfoNative(ctx, job.Source)
		if ierr != nil {
			return fmt.Errorf("লাইভ স্ট্রিম পাওয়া যায়নি — লাইভ চলছে কিনা দেখুন")
		}
		return recordLiveFromInfo(ctx, job, src, info)
	}
	cmd := exec.CommandContext(ctx, ytdlpPath, "--no-warnings", "--no-playlist", "-g", "-f", "b[height<=720]/b", job.Source)
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("লাইভ স্ট্রিম পাওয়া যায়নি — লাইভ চলছে কিনা দেখুন")
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	streamURL = strings.TrimSpace(lines[len(lines)-1])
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
	pctx, pcancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer pcancel()
	cmd := exec.CommandContext(pctx, ffmpegPath, "-i", path)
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
	return runFFmpegProgressDir(ctx, dur, "", args, onProgress)
}

// runFFmpegProgressDir runs ffmpeg with an optional working directory
// (used so filter file= options can use bare relative filenames).
func runFFmpegProgressDir(ctx context.Context, dur float64, dir string, args []string, onProgress func(float64)) (string, error) {
	full := append([]string{"-progress", "pipe:1", "-nostats"}, args...)
	cmd := exec.CommandContext(ctx, ffmpegPath, full...)
	if dir != "" {
		cmd.Dir = dir
	}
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

// energyAllFlat reports whether an energy track carries no signal at all
// (used to detect a failed streaming analysis).
func energyAllFlat(db []float64) bool {
	for _, v := range db {
		if v > -65 {
			return false
		}
	}
	return true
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
	Start   float64
	End     float64
	Score   float64
	ThumbAt float64 // absolute time of the strongest speech second (thumbnail)
}

// energyNorm returns the 90th-percentile per-second linear energy, used to
// normalize scores so loud dialogue stands out against quiet parts of the
// same video regardless of overall recording level.
func energyNormP(db []float64, p float64) float64 {
	if len(db) == 0 {
		return 1
	}
	lin := make([]float64, len(db))
	for i, v := range db {
		lin[i] = math.Pow(10, v/20)
	}
	sort.Float64s(lin)
	n := lin[int(float64(len(lin))*p)]
	if n <= 0 {
		n = lin[len(lin)-1]
	}
	if n <= 0 {
		n = 1
	}
	return n
}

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
// Dialogue is detected primarily in the speech band (300–3400 Hz) so music and
// noise peaks do not outrank real conversation; broadband energy supports it.
func windowScore(db, speech []float64, scenes []float64, start, length, norm, speechNorm float64, blocked []timeRange) float64 {
	if overlapFrac(blocked, start, start+length) > 0.15 {
		return 0.001 // ads / intro / credits — never a highlight
	}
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
	var speechSum, speechDialogueSecs, speechSq float64
	hasSpeech := len(speech) >= e && speechNorm > 0
	for i := s; i < e; i++ {
		lin := math.Pow(10, db[i]/20)
		sumLin += lin
		sumSq += lin * lin
		if lin > peak {
			peak = lin
		}
		if db[i] >= -48 && db[i] <= -8 {
			dialogueSecs++
		}
		if db[i] < -50 {
			silentSecs++
		}
		if hasSpeech {
			sl := math.Pow(10, speech[i]/20)
			speechSum += sl
			speechSq += sl * sl
			// talking = the speech band carries a good share of the total
			// energy (voice-like spectrum), even when the dialogue is quiet;
			// bass-heavy music fails this test.
			if speech[i] >= db[i]-6 && sl >= 0.12*speechNorm && db[i] > -55 {
				speechDialogueSecs++
			}
		}
	}
	n := float64(e - s)
	mean := sumLin / n
	variance := sumSq/n - mean*mean
	if variance < 0 {
		variance = 0
	}
	dynamics := math.Min(1, math.Sqrt(variance)/norm)
	dialogueRatio := dialogueSecs / n
	silenceRatio := silentSecs / n
	sceneCount := 0
	for _, c := range scenes {
		if c >= start && c < start+length {
			sceneCount++
		}
	}
	sceneScore := math.Min(1, float64(sceneCount)/6)
	score := math.Min(mean/norm, 1.2)*1.2 + math.Min(peak/norm, 1.5)*0.25 + dialogueRatio*0.4 + dynamics*0.25 + sceneScore*0.3 - silenceRatio*0.35
	if hasSpeech {
		speechMean := speechSum / n
		speechVar := speechSq/n - speechMean*speechMean
		if speechVar < 0 {
			speechVar = 0
		}
		speechDynamics := math.Min(1, math.Sqrt(speechVar)/speechNorm)
		speechDialogueRatio := speechDialogueSecs / n
		score += (speechMean/speechNorm)*1.4 + speechDialogueRatio*0.7 + speechDynamics*0.2
		// windows with almost no speech are not dialogue highlights
		if speechDialogueRatio < 0.15 {
			score *= 0.35
		}
	}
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

// snapEndToScene nudges a segment end to a nearby scene cut so dialogue
// is not cut mid-scene when a clean boundary is close.
func snapEndToScene(scenes []float64, end, dur float64) float64 {
	best := end
	bestDist := 3.5
	for _, c := range scenes {
		if c >= end-2 && c <= end+3.5 {
			if d := math.Abs(c - end); d < bestDist {
				bestDist = d
				best = c
			}
		}
	}
	if best > dur {
		best = dur
	}
	return best
}

// refineSegment moves segment boundaries to natural speech boundaries:
// start just after a silence dip / scene cut, end at the next silence dip
// or scene cut, so dialogue is not cut mid-sentence.
func refineSegment(seg segment, db, scenes []float64, dur float64) segment {
	start, end := seg.Start, seg.End
	// start: latest silence-dip end or scene cut within [start-4, start+1]
	bestStart := start
	for i := int(start) - 4; i <= int(start)+1; i++ {
		if i >= 0 && i+1 < len(db) && db[i] < -48 && db[i+1] >= -48 {
			if float64(i+1) > bestStart || bestStart == start {
				bestStart = float64(i + 1)
			}
		}
	}
	for _, c := range scenes {
		if c >= start-3 && c <= start+1 && c > bestStart {
			bestStart = c
		}
	}
	if bestStart < 0 {
		bestStart = 0
	}
	// end: first silence dip within [end-1, end+8], else scene cut in [end-2, end+4]
	bestEnd := end
	found := false
	for i := int(end) - 1; i <= int(end)+8 && i+1 < len(db); i++ {
		if i >= 0 && db[i] < -48 && db[i+1] < -48 {
			bestEnd = float64(i) + 0.4
			found = true
			break
		}
	}
	// Never extend past the next scene cut: the scene ended there, and
	// the silence after it belongs to the NEXT scene's opening, not to
	// this segment. Without this, a segment could swallow the start of
	// the following scene.
	if found {
		for _, c := range scenes {
			if c > end && c < bestEnd {
				bestEnd = c
				break
			}
		}
	}
	if !found {
		for _, c := range scenes {
			if c >= end-2 && c <= end+4 {
				bestEnd = c
				break
			}
		}
	}
	if bestEnd > dur {
		bestEnd = dur
	}
	if bestEnd-bestStart < 8 {
		return seg
	}
	return segment{Start: bestStart, End: bestEnd, Score: seg.Score, ThumbAt: seg.ThumbAt}
}

// speechPeakAt returns the second with the strongest speech energy in [s,e).
func speechPeakAt(speech []float64, s, e float64) float64 {
	best, bestV := s, -1e9
	for i := int(s); i < int(e) && i < len(speech); i++ {
		if i >= 0 && speech[i] > bestV {
			bestV = speech[i]
			best = float64(i)
		}
	}
	return best
}

func pickReelSegments(db, speech []float64, scenes []float64, dur float64, reelLen, count int, blocked []timeRange) []segment {
	norm := energyNorm(db)
	speechNorm := energyNormP(speech, 0.75)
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
		cands = append(cands, cand{s, windowScore(db, speech, scenes, s, length, norm, speechNorm, blocked)})
	}
	if len(cands) == 0 {
		return []segment{{Start: 0, End: dur, Score: 1}}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
	// quality floor: never pad the list with silence/music windows just to
	// reach the requested count — fewer good reels beat more bad ones.
	floor := 0.22 * cands[0].score
	var picked []segment
	for _, c := range cands {
		if len(picked) >= count {
			break
		}
		if len(picked) > 0 && c.score < floor {
			continue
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
		// A reel must open on a finished line, never mid-sentence: snap
		// the start to the nearest place dialogue resumes (a line start
		// or scene cut) within 15s. Snapping to a quiet-run *start*
		// would be wrong here — it would open the reel on dead air.
		if b := nearestResumeBoundary(db, scenes, st, 15); b >= 0 {
			st = b
		}
		seg := segment{Start: st, End: snapEndToScene(scenes, st+length, dur), Score: c.score}
		seg = refineSegment(seg, db, scenes, dur)
		// If the end still lands mid-dialogue (no silence was reachable
		// ahead), pull it back to the last natural boundary so the reel
		// closes on a finished line instead of cutting one off.
		if b := prevNaturalBoundary(db, scenes, seg.End, 10); b >= 0 && seg.End-b > 1 && b-seg.Start >= 8 {
			seg.End = b
		}
		// Snapping can move two candidates onto the same boundary, so
		// re-check overlap after snapping.
		overlap = false
		for _, p := range picked {
			if seg.Start < p.End-1 && seg.End > p.Start+1 {
				overlap = true
				break
			}
		}
		if overlap {
			continue
		}
		seg.ThumbAt = speechPeakAt(speech, seg.Start, seg.End)
		picked = append(picked, seg)
	}
	sort.Slice(picked, func(i, j int) bool { return picked[i].Start < picked[j].Start })
	return picked
}

// ---------- whole-scene units (story summary must never cut mid-scene) ----------
//
// A natok/movie scene is a continuous stretch of dialogue/action that
// ends at a NATURAL boundary: a shot/scene change (ffmpeg scene cut) or
// the pause after a finished line (a run of quiet seconds). The old
// story picker sliced fixed-length windows on a 5-second grid and only
// nudged the ends a few seconds, so a summary routinely jumped to the
// next scene before the current one finished — mid-sentence, mid-action.
// The fix builds the summary from WHOLE scene units: every output
// segment starts and ends exactly on a unit boundary, so each scene
// plays to its natural end before the next one begins. Units are never
// clipped, truncated or extended past a boundary to fit a target length.

type sceneUnit struct {
	Start, End float64
	Score      float64
}

// silenceEnds returns the boundary time of every quiet run of at least
// minQuiet seconds (broadband energy below -48 dB): 0.4s into the run,
// the same convention refineSegment uses — the dialogue has stopped,
// the next line has not started yet.
func silenceEnds(db []float64, minQuiet float64) []float64 {
	var out []float64
	run := 0
	for i := 0; i < len(db); i++ {
		if db[i] < -48 {
			run++
			continue
		}
		if run > 0 && float64(run) >= minQuiet {
			out = append(out, float64(i-run)+0.4)
		}
		run = 0
	}
	if run > 0 && float64(run) >= minQuiet {
		out = append(out, float64(len(db)-run)+0.4)
	}
	return out
}

// buildSceneUnits splits the timeline into complete scene units whose
// boundaries are scene cuts or the ends of quiet runs. Units shorter
// than 8s are merged into the following unit (they are lead-ins, not
// scenes of their own). Each unit is scored by its dialogue content
// (windowScore over the unit's exact span) so the best whole scenes win.
func buildSceneUnits(db, speech []float64, scenes []float64, dur float64, blocked []timeRange) []sceneUnit {
	if dur <= 0 || len(db) == 0 {
		return nil
	}
	norm := energyNorm(db)
	speechNorm := energyNormP(speech, 0.75)
	// candidate boundaries: scene cuts (preferred) + quiet-run ends
	type cand struct {
		t     float64
		isCut bool
	}
	var cands []cand
	for _, c := range scenes {
		if c > 0 && c < dur {
			cands = append(cands, cand{c, true})
		}
	}
	for _, s := range silenceEnds(db, 1.5) {
		if s > 0 && s < dur {
			cands = append(cands, cand{s, false})
		}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].t < cands[j].t })
	// merge boundaries closer than 6s apart, preferring scene cuts
	var bounds []float64
	for _, c := range cands {
		if len(bounds) == 0 {
			bounds = append(bounds, c.t)
			continue
		}
		last := bounds[len(bounds)-1]
		if c.t-last < 6 {
			// too close: keep the scene cut if this one is and the
			// kept one is not; otherwise drop this candidate
			if c.isCut {
				// is the kept boundary a cut? cuts are the only ones
				// we would replace — approximate by replacing when
				// the kept boundary is not in the scenes list
				keptIsCut := false
				for _, s := range scenes {
					if math.Abs(s-last) < 0.01 {
						keptIsCut = true
						break
					}
				}
				if !keptIsCut {
					bounds[len(bounds)-1] = c.t
				}
			}
			continue
		}
		bounds = append(bounds, c.t)
	}
	bounds = append([]float64{0}, bounds...)
	bounds = append(bounds, dur)
	// raw units
	var units []sceneUnit
	for i := 0; i+1 < len(bounds); i++ {
		s, e := bounds[i], bounds[i+1]
		if e-s < 1 {
			continue
		}
		units = append(units, sceneUnit{Start: s, End: e})
	}
	// merge units shorter than 8s into their neighbour: a 3-second
	// fragment is not a scene, it is the lead-in to the next one.
	// (Fold into the previous unit; a short FIRST unit folds into the
	// unit after it.)
	var final []sceneUnit
	for _, u := range units {
		if u.End-u.Start < 8 && len(final) > 0 {
			final[len(final)-1].End = u.End
			continue
		}
		final = append(final, u)
	}
	if len(final) > 1 && final[0].End-final[0].Start < 8 {
		final[1].Start = final[0].Start
		final = final[1:]
	}
	for i := range final {
		u := &final[i]
		// Score with blocked=nil on purpose: windowScore zeroes any
		// window overlapping a blocked range by >15%, and a unit that
		// merely STARTS in the silence before its dialogue (e.g. the
		// first dialogue unit after a speech-free intro edge) would be
		// zeroed even though most of it is dialogue. Intro/credits
		// exclusion happens at selection time instead: a unit mostly
		// inside a blocked range (overlap > 0.6) is never picked.
		u.Score = windowScore(db, speech, scenes, u.Start, u.End-u.Start, norm, speechNorm, nil)
	}
	return final
}

// prevNaturalBoundary returns the latest natural boundary (scene cut or
// quiet-run end) at or before t, or -1 if none within maxBack seconds.
// Used to close a reel on a finished line when no silence is reachable
// ahead of its end.
func prevNaturalBoundary(db []float64, scenes []float64, t, maxBack float64) float64 {
	best := -1.0
	for _, c := range scenes {
		if c <= t+0.5 && t-c <= maxBack && c > best {
			best = c
		}
	}
	for _, s := range silenceEnds(db, 1.5) {
		if s <= t+0.5 && t-s <= maxBack && s > best {
			best = s
		}
	}
	return best
}

// nearestNaturalBoundary returns the closest natural boundary (scene cut
// or quiet-run end) to t within maxDist seconds either way, or -1.
func nearestNaturalBoundary(db []float64, scenes []float64, t, maxDist float64) float64 {
	best, bestD := -1.0, maxDist+1.0
	consider := func(b float64) {
		if b < 0 {
			return
		}
		if d := math.Abs(b - t); d <= maxDist && d < bestD {
			best, bestD = b, d
		}
	}
	for _, c := range scenes {
		consider(c)
	}
	for _, s := range silenceEnds(db, 1.5) {
		consider(s)
	}
	return best
}

// silenceResumes returns the time each quiet run ends, i.e. the moment
// the next line starts — the natural place for a reel to open, so the
// first line plays whole instead of starting mid-sentence or on dead air.
func silenceResumes(db []float64, minQuiet float64) []float64 {
	var out []float64
	run := 0
	for i := 0; i < len(db); i++ {
		if db[i] < -48 {
			run++
			continue
		}
		if run > 0 && float64(run) >= minQuiet {
			out = append(out, float64(i))
		}
		run = 0
	}
	return out
}

// nearestResumeBoundary returns the closest place dialogue resumes (a
// line start after a quiet run, or a scene cut) to t within maxDist
// seconds either way, or -1.
func nearestResumeBoundary(db []float64, scenes []float64, t, maxDist float64) float64 {
	best, bestD := -1.0, maxDist+1.0
	consider := func(b float64) {
		if b < 0 {
			return
		}
		if d := math.Abs(b - t); d <= maxDist && d < bestD {
			best, bestD = b, d
		}
	}
	for _, c := range scenes {
		consider(c)
	}
	for _, s := range silenceResumes(db, 1.5) {
		consider(s)
	}
	return best
}

// nextNaturalBoundary returns the first natural boundary (scene cut,
// else quiet-run end) strictly after t, or -1 if none within 60s.
// Used when de-overlapping segments so a start is never truncated to
// an arbitrary mid-scene time.
func nextNaturalBoundary(db []float64, scenes []float64, t, dur float64) float64 {
	for _, c := range scenes {
		if c > t+0.5 && c < dur {
			return c
		}
	}
	for _, s := range silenceEnds(db, 1.5) {
		if s > t+0.5 && s < dur && s-t <= 60 {
			return s
		}
	}
	return -1
}

// pickStorySegments takes the best dialogue scene from each chapter of the
// timeline so the main story points stay in order. Real chapters (from the
// platform) are used when available; otherwise the timeline is split into
// equal chapters. Works for 3-hour movies with 30–45 minute summaries.
//
// Whole-scene rule: segments are WHOLE scene units (see buildSceneUnits).
// A unit is never clipped to fit a chapter share — if it does not fit,
// a smaller unit from the same chapter is taken instead, so every scene
// in the summary plays to its natural end before the next one begins.
func pickStorySegments(db, speech []float64, scenes []float64, dur float64, storyMins int, chapters []chapterRange, blocked []timeRange) []segment {
	target := float64(storyMins * 60)
	if target >= dur {
		return []segment{{Start: 0, End: dur, Score: 1}}
	}
	type part struct{ start, end, segLen float64 }
	var parts []part
	// chapter-aware parts when chapters cover most of the timeline
	validChapters := 0
	covered := 0.0
	for _, ch := range chapters {
		if ch.End > ch.Start && ch.Start >= 0 && ch.End <= dur+2 {
			validChapters++
			covered += ch.End - ch.Start
		}
	}
	if validChapters >= 4 && covered >= dur*0.8 {
		// proportional share per chapter, min 15s, scaled to target
		var shares []float64
		sum := 0.0
		for _, ch := range chapters {
			if ch.End <= ch.Start || ch.Start < 0 || ch.End > dur+2 {
				continue
			}
			share := target * (ch.End - ch.Start) / dur
			if share < 15 {
				share = 15
			}
			if share > ch.End-ch.Start {
				share = ch.End - ch.Start
			}
			shares = append(shares, share)
			sum += share
		}
		scale := 1.0
		if sum > 0 {
			scale = target / sum
		}
		k := 0
		for _, ch := range chapters {
			if ch.End <= ch.Start || ch.Start < 0 || ch.End > dur+2 {
				continue
			}
			segLen := shares[k] * scale
			k++
			if segLen > ch.End-ch.Start {
				segLen = ch.End - ch.Start
			}
			if segLen < 10 {
				continue
			}
			parts = append(parts, part{ch.Start, ch.End, segLen})
		}
	}
	if len(parts) == 0 {
		n := int(math.Round(target / 60))
		if n < 4 {
			n = 4
		}
		if n > 60 {
			n = 60
		}
		segLen := target / float64(n)
		partDur := dur / float64(n)
		for i := 0; i < n; i++ {
			parts = append(parts, part{float64(i) * partDur, float64(i+1) * partDur, segLen})
		}
	}
	// Whole-scene selection: build complete scene units once, then take
	// the best whole units from each part. If too few natural boundaries
	// exist (no scene cuts and no quiet runs — e.g. continuous music),
	// fall back to the old fixed-window picker.
	units := buildSceneUnits(db, speech, scenes, dur, blocked)
	if len(units) < 3 {
		return pickStorySegmentsFixed(db, speech, scenes, dur, storyMins, chapters, blocked)
	}
	globalBest := 0.0
	for _, u := range units {
		if u.Score > globalBest {
			globalBest = u.Score
		}
	}
	// a unit far weaker than the best dialogue unit is not a scene worth
	// keeping (silence, music, intro) — it must never be picked just
	// because it fits a share
	weakFloor := 0.12 * globalBest
	// assign each unit to the part containing its midpoint
	partUnits := make([][]sceneUnit, len(parts))
	for _, u := range units {
		mid := (u.Start + u.End) / 2
		for i, p := range parts {
			if mid >= p.start && (mid < p.end || i == len(parts)-1) {
				partUnits[i] = append(partUnits[i], u)
				break
			}
		}
	}
	// Per part, take the best CONTIGUOUS run(s) of whole units whose
	// total fits the part's share. A run is a continuous stretch of the
	// story — so the summary plays one scene through to its natural end
	// before moving to the next, instead of jumping between isolated
	// slices. A part whose units are all too big for its share stays
	// empty here and is handled by the starved-part pass below (one
	// whole scene beats no scene).
	type partPick struct {
		p     part
		units []sceneUnit
		score float64 // best unit score in the part
	}
	var picks []partPick
	for i, p := range parts {
		us := partUnits[i] // already in Start order
		best := 0.0
		for _, u := range us {
			if u.Score > best {
				best = u.Score
			}
		}
		var chosen []sceneUnit
		filled := 0.0
		taken := map[int]bool{}
		for filled < p.segLen {
			remaining := p.segLen*1.25 - filled
			// best contiguous run of untaken units within the budget
			bestRunStart, bestRunEnd, bestRunScore, bestRunLen := -1, -1, -1.0, 0.0
			for a := 0; a < len(us); a++ {
				if taken[a] {
					continue
				}
				tot, wsum := 0.0, 0.0
				hasGood := false
				for b := a; b < len(us); b++ {
					if taken[b] {
						break
					}
					l := us[b].End - us[b].Start
					if tot+l > remaining {
						break
					}
					tot += l
					wsum += us[b].Score * l
					if us[b].Score >= weakFloor && overlapFrac(blocked, us[b].Start, us[b].End) <= 0.6 {
						hasGood = true
					}
					if hasGood {
						sc := wsum / tot
						if sc > bestRunScore {
							bestRunStart, bestRunEnd, bestRunScore, bestRunLen = a, b, sc, tot
						}
					}
				}
			}
			if bestRunStart < 0 {
				break
			}
			for k := bestRunStart; k <= bestRunEnd; k++ {
				taken[k] = true
				chosen = append(chosen, us[k])
			}
			filled += bestRunLen
		}
		picks = append(picks, partPick{p, chosen, best})
	}
	total := func(ps []partPick) float64 {
		t := 0.0
		for _, pk := range ps {
			for _, u := range pk.units {
				t += u.End - u.Start
			}
		}
		return t
	}
	// Starved parts (every unit too big for the share): take the part's
	// single best unit whole, if the running total stays within 1.3x of
	// the target. Parts are visited in SPREAD order — each new pick is
	// taken from the starved part farthest from the scenes already
	// picked — so the summary samples the beginning, middle and end of
	// the story instead of spending the whole budget on the opening.
	// (Filling in timeline order used to exhaust the budget on the
	// first parts and drop the story's second half entirely.)
	pickedMids := []float64{}
	for _, pk := range picks {
		for _, u := range pk.units {
			pickedMids = append(pickedMids, (u.Start+u.End)/2)
		}
	}
	var starved []int
	for i := range picks {
		if len(picks[i].units) == 0 && len(partUnits[i]) > 0 {
			starved = append(starved, i)
		}
	}
	for len(starved) > 0 {
		// farthest starved part from anything picked so far
		bestIdx, bestDist := -1, -1.0
		for _, i := range starved {
			us := partUnits[i]
			mid := 0.0
			for _, u := range us {
				mid = (u.Start + u.End) / 2
				break
			}
			// distance to the nearest picked scene (or +inf if none)
			d := math.Inf(1)
			if len(pickedMids) == 0 {
				// nothing picked yet: the story's opening comes first
				d = -float64(i)
			} else {
				for _, pm := range pickedMids {
					if dd := math.Abs(mid - pm); dd < d {
						d = dd
					}
				}
			}
			if d > bestDist {
				bestDist, bestIdx = d, i
			}
		}
		if bestIdx < 0 {
			break
		}
		us := partUnits[bestIdx]
		sorted := append([]sceneUnit(nil), us...)
		sort.Slice(sorted, func(a, b int) bool { return sorted[a].Score > sorted[b].Score })
		took := false
		for _, u := range sorted {
			if u.Score < weakFloor {
				continue
			}
			if overlapFrac(blocked, u.Start, u.End) > 0.6 {
				continue
			}
			if total(picks)+u.End-u.Start <= target*1.3 {
				picks[bestIdx].units = []sceneUnit{u}
				pickedMids = append(pickedMids, (u.Start+u.End)/2)
				took = true
				break
			}
			// too big for the remaining budget — try a smaller unit
		}
		_ = took
		// remove bestIdx from starved
		for k, v := range starved {
			if v == bestIdx {
				starved = append(starved[:k], starved[k+1:]...)
				break
			}
		}
	}
	// skip parts that are intro/credits/ads: mostly blocked, or far
	// weaker than the best dialogue part. Always keep at least 3 parts.
	keep := make([]bool, len(picks))
	kept := 0
	for i, pk := range picks {
		blockedPart := overlapFrac(blocked, pk.p.start, pk.p.end) > 0.6
		weakPart := globalBest > 0 && pk.score < weakFloor
		if !blockedPart && !weakPart && len(pk.units) > 0 {
			keep[i] = true
			kept++
		}
	}
	if kept < 3 {
		order := make([]int, len(picks))
		for i := range order {
			order[i] = i
		}
		sort.Slice(order, func(a, b int) bool { return picks[order[a]].score > picks[order[b]].score })
		for _, idx := range order {
			if kept >= 3 {
				break
			}
			if !keep[idx] && len(picks[idx].units) > 0 {
				keep[idx] = true
				kept++
			}
		}
	}
	var segs []segment
	for i, pk := range picks {
		if !keep[i] {
			continue
		}
		for _, u := range pk.units {
			// WHOLE unit — boundaries are exactly the unit's natural
			// boundaries. No snap, no refine, no truncation.
			seg := segment{Start: u.Start, End: u.End, Score: u.Score}
			seg.ThumbAt = speechPeakAt(speech, seg.Start, seg.End)
			segs = append(segs, seg)
		}
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i].Start < segs[j].Start })
	// Merge adjacent picked units into one continuous segment: a run
	// of neighbouring units is one unbroken stretch of the story.
	var merged []segment
	for _, sg := range segs {
		if n := len(merged); n > 0 && math.Abs(sg.Start-merged[n-1].End) < 0.01 {
			merged[n-1].End = sg.End
			if sg.Score > merged[n-1].Score {
				merged[n-1].Score = sg.Score
			}
			continue
		}
		merged = append(merged, sg)
	}
	segs = merged
	// global trim: if whole scenes overshot the target by more than
	// 30%, drop the lowest-scoring whole segments (never clip one).
	for len(segs) > 3 {
		tot := 0.0
		for _, sg := range segs {
			tot += sg.End - sg.Start
		}
		if tot <= target*1.3 {
			break
		}
		worst := 0
		for i := range segs {
			if segs[i].Score < segs[worst].Score {
				worst = i
			}
		}
		segs = append(segs[:worst], segs[worst+1:]...)
	}
	// top-up: if the summary is far short of the target, add the best
	// remaining whole units (any part) until ~target is reached,
	// preferring units that extend an existing segment contiguously.
	if len(segs) > 0 {
		tot := 0.0
		for _, sg := range segs {
			tot += sg.End - sg.Start
		}
		if tot < target*0.6 {
			taken := map[float64]bool{}
			for _, sg := range segs {
				taken[sg.Start] = true
			}
			rest := append([]sceneUnit(nil), units...)
			sort.Slice(rest, func(a, b int) bool { return rest[a].Score > rest[b].Score })
			for _, u := range rest {
				if tot >= target*0.9 {
					break
				}
				if taken[u.Start] || u.Score < weakFloor {
					continue
				}
				if overlapFrac(blocked, u.Start, u.End) > 0.6 {
					continue
				}
				if tot+u.End-u.Start > target*1.3 {
					continue
				}
				// extend a neighbouring segment when adjacent, else add
				placed := false
				for k := range segs {
					if math.Abs(segs[k].End-u.Start) < 0.01 {
						segs[k].End = u.End
						placed = true
						break
					}
					if math.Abs(u.End-segs[k].Start) < 0.01 {
						segs[k].Start = u.Start
						placed = true
						break
					}
				}
				if !placed {
					segs = append(segs, segment{Start: u.Start, End: u.End, Score: u.Score, ThumbAt: speechPeakAt(speech, u.Start, u.End)})
				}
				tot += u.End - u.Start
			}
			sort.Slice(segs, func(i, j int) bool { return segs[i].Start < segs[j].Start })
		}
	}
	// units partition the timeline, so segments cannot overlap; the
	// safety pass below only drops (never truncates) if they ever do.
	var out []segment
	for _, sg := range segs {
		if len(out) > 0 && sg.Start < out[len(out)-1].End {
			continue // overlapped — drop it rather than cutting mid-scene
		}
		if sg.End-sg.Start >= 8 {
			out = append(out, sg)
		}
	}
	return out
}

// pickStorySegmentsFixed is the old fixed-window story picker, kept only
// as a fallback when the timeline has too few natural boundaries to
// build whole scene units (e.g. continuous music with no scene cuts and
// no quiet runs). It still snaps and refines boundaries where it can.
func pickStorySegmentsFixed(db, speech []float64, scenes []float64, dur float64, storyMins int, chapters []chapterRange, blocked []timeRange) []segment {
	norm := energyNorm(db)
	speechNorm := energyNormP(speech, 0.75)
	target := float64(storyMins * 60)
	if target >= dur {
		return []segment{{Start: 0, End: dur, Score: 1}}
	}
	type part struct{ start, end, segLen float64 }
	var parts []part
	validChapters := 0
	covered := 0.0
	for _, ch := range chapters {
		if ch.End > ch.Start && ch.Start >= 0 && ch.End <= dur+2 {
			validChapters++
			covered += ch.End - ch.Start
		}
	}
	if validChapters >= 4 && covered >= dur*0.8 {
		var shares []float64
		sum := 0.0
		for _, ch := range chapters {
			if ch.End <= ch.Start || ch.Start < 0 || ch.End > dur+2 {
				continue
			}
			share := target * (ch.End - ch.Start) / dur
			if share < 15 {
				share = 15
			}
			if share > ch.End-ch.Start {
				share = ch.End - ch.Start
			}
			shares = append(shares, share)
			sum += share
		}
		scale := 1.0
		if sum > 0 {
			scale = target / sum
		}
		k := 0
		for _, ch := range chapters {
			if ch.End <= ch.Start || ch.Start < 0 || ch.End > dur+2 {
				continue
			}
			segLen := shares[k] * scale
			k++
			if segLen > ch.End-ch.Start {
				segLen = ch.End - ch.Start
			}
			if segLen < 10 {
				continue
			}
			parts = append(parts, part{ch.Start, ch.End, segLen})
		}
	}
	if len(parts) == 0 {
		n := int(math.Round(target / 60))
		if n < 4 {
			n = 4
		}
		if n > 60 {
			n = 60
		}
		segLen := target / float64(n)
		partDur := dur / float64(n)
		for i := 0; i < n; i++ {
			parts = append(parts, part{float64(i) * partDur, float64(i+1) * partDur, segLen})
		}
	}
	// first pass: best window per part
	type partBest struct {
		p     part
		start float64
		score float64
	}
	var bests []partBest
	globalBest := 0.0
	for _, p := range parts {
		bestStart := p.start
		bestScore := -1.0
		for s := p.start; s+p.segLen <= p.end+1; s += 5 {
			sc := windowScore(db, speech, scenes, s, p.segLen, norm, speechNorm, blocked)
			if sc > bestScore {
				bestScore = sc
				bestStart = s
			}
		}
		bests = append(bests, partBest{p, bestStart, bestScore})
		if bestScore > globalBest {
			globalBest = bestScore
		}
	}
	// skip parts that are intro/credits/ads: mostly blocked, or far weaker
	// than the best dialogue part. Always keep at least 3 parts.
	keep := make([]bool, len(bests))
	kept := 0
	for i, b := range bests {
		blockedPart := overlapFrac(blocked, b.p.start, b.p.end) > 0.6
		weakPart := globalBest > 0 && b.score < 0.12*globalBest
		if !blockedPart && !weakPart {
			keep[i] = true
			kept++
		}
	}
	if kept < 3 {
		order := make([]int, len(bests))
		for i := range order {
			order[i] = i
		}
		sort.Slice(order, func(a, b int) bool { return bests[order[a]].score > bests[order[b]].score })
		for _, idx := range order {
			if kept >= 3 {
				break
			}
			if !keep[idx] {
				keep[idx] = true
				kept++
			}
		}
	}
	var segs []segment
	for i, b := range bests {
		if !keep[i] {
			continue
		}
		st := snapToScene(scenes, b.start)
		if st < b.p.start {
			st = b.p.start
		}
		end := snapEndToScene(scenes, st+b.p.segLen, dur)
		if end > dur {
			end = dur
		}
		if end-st < 8 {
			continue
		}
		seg := refineSegment(segment{Start: st, End: end, Score: b.score}, db, scenes, dur)
		seg.ThumbAt = speechPeakAt(speech, seg.Start, seg.End)
		segs = append(segs, seg)
	}
	// de-overlap neighbours after refinement: move the later start to
	// the next natural boundary instead of truncating mid-scene.
	sort.Slice(segs, func(i, j int) bool { return segs[i].Start < segs[j].Start })
	var out []segment
	for _, sg := range segs {
		if len(out) > 0 && sg.Start < out[len(out)-1].End {
			if nb := nextNaturalBoundary(db, scenes, out[len(out)-1].End, dur); nb > 0 && nb < sg.End {
				sg.Start = nb
			} else {
				continue
			}
		}
		if sg.End-sg.Start >= 8 {
			out = append(out, sg)
		}
	}
	return out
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

func renderSegment(ctx context.Context, job *Job, ms *mediaSource, start, length float64, outPath string, cues []Cue, onProgress func(float64)) error {
	W, H := dimsFor(job.Aspect, job.Quality)
	hasAudio := ms.hasAudio
	speed := job.Speed
	if speed < 0.5 || speed > 2 {
		speed = 1
	}
	outLen := length / speed
	inArgs, vIdx, aIdx, inputIdx := ms.inputArgs(start, length)
	args := append([]string{"-y"}, inArgs...)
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
	cropPrefix := ""
	if ms.crop != nil {
		cropPrefix = ms.crop.filter() + ","
	}
	if job.Fit == "blurpad" {
		fmt.Fprintf(&vf, "[%d:v]%ssplit=2[bgs][fgs];[bgs]scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d,gblur=sigma=40[bg];[fgs]scale=%d:%d:force_original_aspect_ratio=decrease[fg];[bg][fg]overlay=(W-w)/2:(H-h)/2,fps=30,format=yuv420p[v0]", vIdx, cropPrefix, W, H, W, H, W, H)
	} else {
		fmt.Fprintf(&vf, "[%d:v]%sscale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d:%s:0,fps=30,format=yuv420p[v0]", vIdx, cropPrefix, W, H, W, H, cropXExpr)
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
		fmt.Fprintf(&vf, "[%d:a]aresample=48000%s,volume=1.0[a0];[%d:a]atrim=0:%.2f,asetpts=PTS-STARTPTS,aresample=48000,volume=%.2f,afade=t=in:st=0:d=1,afade=t=out:st=%.2f:d=2[a1];[a0][a1]amix=inputs=2:duration=first:normalize=0,dynaudnorm=f=150:g=15:m=10:s=12[aout]", aIdx, tempo, musicIdx, outLen, job.MusicVol, fadeOutStart)
	case musicIdx >= 0:
		fmt.Fprintf(&vf, "[%d:a]atrim=0:%.2f,asetpts=PTS-STARTPTS,aresample=48000,volume=%.2f,afade=t=in:st=0:d=1,afade=t=out:st=%.2f:d=2,dynaudnorm=f=150:g=15:m=10:s=12[aout]", musicIdx, outLen, math.Max(job.MusicVol, 0.6), fadeOutStart)
	case hasAudio:
		fmt.Fprintf(&vf, "[%d:a]aresample=48000%s,dynaudnorm=f=150:g=15:m=10:s=12[aout]", aIdx, tempo)
	default:
		fmt.Fprintf(&vf, "[%d:a]atrim=0:%.2f[aout]", inputIdx-1, outLen)
	}

	preset := "superfast"
	threads := "0"
	if job.Eco {
		preset = "faster"
		threads = "2"
	}
	crf := 20
	if job.Quality <= 480 {
		crf = 25
	} else if job.Quality <= 720 {
		crf = 22
	}
	args = append(args,
		"-filter_complex", vf.String(),
		"-map", "["+cur+"]", "-map", "[aout]")
	args = append(args, detectEncoder().args(crf, preset, threads)...)
	args = append(args,
		"-c:a", "aac", "-b:a", "160k", "-ar", "48000",
		"-t", strconv.FormatFloat(outLen, 'f', 2, 64))
	if job.Mode != "story" {
		// story segments are intermediates (joined next) — faststart's
		// file rewrite is wasted work there; the join applies it once
		args = append(args, "-movflags", "+faststart")
	}
	args = append(args, outPath)
	renderSem <- struct{}{}
	errText, err := runFFmpegProgress(ctx, outLen, args, onProgress)
	<-renderSem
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
	makeThumbAt(videoPath, thumbPath, 1)
}

func makeThumbAt(videoPath, thumbPath string, t float64) {
	if t < 0 {
		t = 0
	}
	cmd := exec.Command(ffmpegPath, "-y", "-ss", strconv.FormatFloat(t, 'f', 2, 64), "-i", videoPath, "-frames:v", "1", "-vf", "scale=360:-2", thumbPath)
	hideWindow(cmd)
	_ = cmd.Run()
}

func renderOneOutput(ctx context.Context, job *Job, ms *mediaSource, seg segment, outDir string, cues []Cue, num int, label string) (Output, error) {
	outPath := filepath.Join(outDir, fmt.Sprintf("reel-%d.mp4", num))
	thumbPath := filepath.Join(outDir, fmt.Sprintf("reel-%d.jpg", num))
	err := renderSegment(ctx, job, ms, seg.Start, seg.End-seg.Start, outPath, cues, nil)
	if err != nil {
		return Output{}, err
	}
	if job.SilenceCut {
		silenceCutFile(ctx, outPath)
	}
	thumbT := 1.0
	if seg.ThumbAt > seg.Start {
		speed := job.Speed
		if speed < 0.5 || speed > 2 {
			speed = 1
		}
		thumbT = (seg.ThumbAt - seg.Start) / speed
		if maxT := (seg.End - seg.Start) / speed; thumbT > maxT-0.5 {
			thumbT = maxT - 0.5
		}
		if thumbT < 0 {
			thumbT = 0
		}
	}
	makeThumbAt(outPath, thumbPath, thumbT)
	return Output{File: outPath, Thumb: thumbPath, Start: seg.Start, End: seg.End, Score: seg.Score, Label: label}, nil
}

func renderStory(ctx context.Context, job *Job, ms *mediaSource, segs []segment, outDir string, cues []Cue, onProgress func(float64)) (Output, error) {
	tmpDir := filepath.Join(jobsDir, strconv.Itoa(job.ID), "storytmp")
	_ = os.MkdirAll(tmpDir, 0o755)
	// render parts in parallel (4 at a time unless Eco), keep order for concat
	workers := 4
	if job.Eco {
		workers = 1
	}
	sem := make(chan struct{}, workers)
	errs := make([]error, len(segs))
	doneCount := 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i, seg := range segs {
		wg.Add(1)
		go func(i int, seg segment) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			segPath := filepath.Join(tmpDir, fmt.Sprintf("seg-%03d.mp4", i))
			errs[i] = renderSegment(ctx, job, ms, seg.Start, seg.End-seg.Start, segPath, cues, nil)
			mu.Lock()
			doneCount++
			if onProgress != nil {
				onProgress(float64(doneCount) / float64(len(segs)) * 90)
			}
			mu.Unlock()
		}(i, seg)
	}
	wg.Wait()
	var listLines []string
	for i := range segs {
		if errs[i] != nil {
			return Output{}, fmt.Errorf("অংশ %d রেন্ডার ব্যর্থ: %w", i+1, errs[i])
		}
		segPath := filepath.Join(tmpDir, fmt.Sprintf("seg-%03d.mp4", i))
		abs, _ := filepath.Abs(segPath)
		listLines = append(listLines, fmt.Sprintf("file '%s'", strings.ReplaceAll(abs, "'", "'\\''")))
	}
	listFile := filepath.Join(tmpDir, "concat.txt")
	_ = os.WriteFile(listFile, []byte(strings.Join(listLines, "\n")), 0o644)
	outPath := filepath.Join(outDir, "story-summary.mp4")
	thumbPath := filepath.Join(outDir, "story-summary.jpg")
	totalDur := 0.0
	for _, sg := range segs {
		totalDur += sg.End - sg.Start
	}
	// Fast join: stream-copy concat (segments share encoder params and
	// boundaries sit at silence/scene cuts, so joins stay clean). Falls
	// back to crossfade re-encode, then plain re-encode concat.
	joined := false
	if _, err := runFFmpegProgress(ctx, totalDur, []string{"-y", "-f", "concat", "-safe", "0", "-i", listFile, "-c", "copy", "-movflags", "+faststart", outPath}, func(p float64) {
		if onProgress != nil {
			onProgress(90 + p*0.1)
		}
	}); err == nil {
		joined = true
	}
	if !joined && len(segs) >= 2 {
		if err := joinWithCrossfade(ctx, job, segs, tmpDir, outPath, func(p float64) {
			if onProgress != nil {
				onProgress(90 + p*0.1)
			}
		}); err == nil {
			joined = true
		}
	}
	if !joined {
		joinArgs := []string{"-y", "-f", "concat", "-safe", "0", "-i", listFile}
		joinArgs = append(joinArgs, detectEncoder().args(20, "superfast", "0")...)
		joinArgs = append(joinArgs, "-c:a", "aac", "-movflags", "+faststart", outPath)
		_, err2 := runFFmpegProgress(ctx, totalDur, joinArgs, nil)
		if err2 != nil {
			return Output{}, err2
		}
	}
	makeThumbAt(outPath, thumbPath, totalDur*0.3)
	total := 0.0
	for _, s := range segs {
		total += s.End - s.Start
	}
	return Output{
		File: outPath, Thumb: thumbPath, Start: 0, End: total, Score: 1,
		Label: fmt.Sprintf("স্টোরি সামারি (%dটি মূল অংশ)", len(segs)),
	}, nil
}
