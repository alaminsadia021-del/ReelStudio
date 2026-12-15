package main

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	xdraw "golang.org/x/image/draw"
)

// ---------- subtitles ----------

type Cue struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

var (
	srtTimeRe = regexp.MustCompile(`(\d+):(\d+):(\d+)[,.](\d+)\s*-->\s*(\d+):(\d+):(\d+)[,.](\d+)`)
	tagRe     = regexp.MustCompile(`<[^>]+>`)
)

func parseSubTime(h, m, s, ms string) float64 {
	hh, _ := strconv.Atoi(h)
	mm, _ := strconv.Atoi(m)
	ss, _ := strconv.Atoi(s)
	msv, _ := strconv.Atoi(ms)
	return float64(hh*3600+mm*60+ss) + float64(msv)/1000.0
}

// parseSubtitles parses SRT or VTT content into cues.
func parseSubtitles(content string) []Cue {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	var cues []Cue
	blocks := strings.Split(content, "\n\n")
	for _, b := range blocks {
		lines := strings.Split(strings.TrimSpace(b), "\n")
		var start, end float64
		var textLines []string
		found := false
		for _, ln := range lines {
			if m := srtTimeRe.FindStringSubmatch(ln); m != nil {
				start = parseSubTime(m[1], m[2], m[3], m[4])
				end = parseSubTime(m[5], m[6], m[7], m[8])
				found = true
				continue
			}
			if !found {
				continue // index / WEBVTT header / cue id
			}
			t := strings.TrimSpace(tagRe.ReplaceAllString(ln, ""))
			if t != "" {
				textLines = append(textLines, t)
			}
		}
		if found && len(textLines) > 0 && end > start {
			text := strings.Join(textLines, " ")
			// de-duplicate rolling auto-caption repeats
			if n := len(cues); n > 0 && cues[n-1].Text == text {
				cues[n-1].End = end
				continue
			}
			cues = append(cues, Cue{Start: start, End: end, Text: text})
		}
	}
	sort.Slice(cues, func(i, j int) bool { return cues[i].Start < cues[j].Start })
	return cues
}

func cuesTranscript(cues []Cue) string {
	var parts []string
	for _, c := range cues {
		parts = append(parts, c.Text)
	}
	t := strings.Join(parts, " ")
	if len(t) > 20000 {
		t = t[:20000]
	}
	return t
}

func saveCues(jobID int, cues []Cue) {
	b, _ := json.Marshal(cues)
	_ = os.WriteFile(filepath.Join(jobsDir, strconv.Itoa(jobID), "cues.json"), b, 0o644)
}

func loadCues(jobID int) []Cue {
	b, err := os.ReadFile(filepath.Join(jobsDir, strconv.Itoa(jobID), "cues.json"))
	if err != nil {
		return nil
	}
	var cues []Cue
	_ = json.Unmarshal(b, &cues)
	return cues
}

// fetchSubtitles downloads captions for a URL job or reads an uploaded file.
func fetchSubtitles(ctx context.Context, job *Job) []Cue {
	jobDir := filepath.Join(jobsDir, strconv.Itoa(job.ID))
	if job.SubFile != "" {
		if b, err := os.ReadFile(job.SubFile); err == nil {
			return parseSubtitles(string(b))
		}
		return nil
	}
	if job.SourceType != "url" {
		return nil
	}
	if ytdlpPath == "" {
		if isYouTubeURL(job.Source) {
			return fetchYouTubeCaptions(ctx, job.Source, job.SubLang)
		}
		return nil
	}
	langs := "bn.*,en.*"
	if job.SubLang == "bn" {
		langs = "bn.*,en.*"
	} else if job.SubLang == "en" {
		langs = "en.*,bn.*"
	}
	out := filepath.Join(jobDir, "subs")
	cmd := exec.CommandContext(ctx, ytdlpPath,
		"--no-warnings", "--no-playlist", "--skip-download",
		"--write-subs", "--write-auto-subs",
		"--sub-langs", langs, "--sub-format", "vtt/srt/best",
		"-o", out, job.Source)
	hideWindow(cmd)
	_ = cmd.Run()
	matches, _ := filepath.Glob(out + ".*")
	// prefer bn when requested
	sort.Slice(matches, func(i, j int) bool {
		bi := strings.Contains(matches[i], ".bn")
		bj := strings.Contains(matches[j], ".bn")
		if job.SubLang == "en" {
			return !bi && bj
		}
		return bi && !bj
	})
	for _, m := range matches {
		if strings.HasSuffix(m, ".vtt") || strings.HasSuffix(m, ".srt") {
			if b, err := os.ReadFile(m); err == nil {
				if cues := parseSubtitles(string(b)); len(cues) > 0 {
					return cues
				}
			}
		}
	}
	return nil
}

func assTime(sec float64) string {
	if sec < 0 {
		sec = 0
	}
	h := int(sec) / 3600
	m := (int(sec) % 3600) / 60
	s := sec - float64(h*3600+m*60)
	return fmt.Sprintf("%d:%02d:%05.2f", h, m, s)
}

// writeASS builds a styled ASS subtitle file for one segment (times shifted).
func writeASS(path string, cues []Cue, segStart, segLen float64, W, H int) bool {
	fs := W / 16
	if fs < 28 {
		fs = 28
	}
	if fs > 64 {
		fs = 64
	}
	mv := H / 11
	var b strings.Builder
	fmt.Fprintf(&b, "[Script Info]\nScriptType: v4.00+\nPlayResX: %d\nPlayResY: %d\nWrapStyle: 0\n\n", W, H)
	b.WriteString("[V4+ Styles]\nFormat: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding\n")
	fmt.Fprintf(&b, "Style: Default,Hind Siliguri,%d,&H00FFFFFF,&H000000FF,&H00000000,&H64000000,-1,0,0,0,100,100,0,0,1,3,1,2,36,36,%d,1\n\n", fs, mv)
	b.WriteString("[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n")
	n := 0
	for _, c := range cues {
		s := c.Start - segStart
		e := c.End - segStart
		if e <= 0 || s >= segLen {
			continue
		}
		if s < 0 {
			s = 0
		}
		if e > segLen {
			e = segLen
		}
		if e-s < 0.25 {
			continue
		}
		text := strings.ReplaceAll(c.Text, "{", "(")
		text = strings.ReplaceAll(text, "}", ")")
		text = strings.ReplaceAll(text, "\n", "\\N")
		fmt.Fprintf(&b, "Dialogue: 0,%s,%s,Default,,0,0,0,,%s\n", assTime(s), assTime(e), text)
		n++
	}
	if n == 0 {
		return false
	}
	return os.WriteFile(path, []byte(b.String()), 0o644) == nil
}

// ---------- AI caption generator ----------

var stopwords = map[string]bool{
	"এবং": true, "করে": true, "হয়": true, "আমি": true, "তুমি": true, "সে": true, "এটা": true, "ওটা": true,
	"না": true, "কি": true, "কেন": true, "আর": true, "তো": true, "যে": true, "থেকে": true, "জন্য": true,
	"ছিল": true, "হবে": true, "আছে": true, "এই": true, "ওই": true, "একটা": true, "খুব": true, "আরো": true,
	"কিন্তু": true, "যদি": true, "তাহলে": true, "আমার": true, "তোমার": true, "তার": true, "কোন": true,
	"the": true, "a": true, "an": true, "and": true, "or": true, "to": true, "of": true, "in": true,
	"is": true, "it": true, "you": true, "i": true, "that": true, "this": true, "for": true, "on": true,
	"with": true, "are": true, "was": true, "be": true, "have": true, "not": true, "my": true, "me": true,
	"video": true, "new": true, "full": true, "hd": true, "2024": true, "2025": true, "2026": true,
}

func extractKeywords(text string, n int) []string {
	counts := map[string]int{}
	order := map[string]int{}
	seq := 0
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if len([]rune(w)) < 3 || stopwords[w] {
			continue
		}
		if _, ok := order[w]; !ok {
			order[w] = seq
			seq++
		}
		counts[w]++
	}
	type kv struct {
		w string
		c int
		o int
	}
	var list []kv
	for w, c := range counts {
		list = append(list, kv{w, c, order[w]})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].c != list[j].c {
			return list[i].c > list[j].c
		}
		return list[i].o < list[j].o
	})
	var out []string
	for i := 0; i < len(list) && i < n; i++ {
		out = append(out, list[i].w)
	}
	return out
}

func categoryHashtags(text string) []string {
	l := strings.ToLower(text)
	var tags []string
	add := func(cond bool, ts ...string) {
		if cond {
			tags = append(tags, ts...)
		}
	}
	add(strings.Contains(l, "নাটক") || strings.Contains(l, "natok"), "#banglanatok", "#natok")
	add(strings.Contains(l, "প্রেম") || strings.Contains(l, "ভালোবাসা") || strings.Contains(l, "love") || strings.Contains(l, "romantic"), "#love", "#romantic")
	add(strings.Contains(l, "হাসি") || strings.Contains(l, "funny") || strings.Contains(l, "কমেডি") || strings.Contains(l, "comedy"), "#funny", "#comedy")
	add(strings.Contains(l, "গান") || strings.Contains(l, "song") || strings.Contains(l, "music"), "#song", "#music")
	add(strings.Contains(l, "মুভি") || strings.Contains(l, "movie") || strings.Contains(l, "film") || strings.Contains(l, "সিনেমা"), "#movie", "#banglamovie")
	add(strings.Contains(l, "মোটিভেশন") || strings.Contains(l, "সফল") || strings.Contains(l, "motivation"), "#motivation", "#success")
	add(strings.Contains(l, "রান্না") || strings.Contains(l, "recipe") || strings.Contains(l, "খাবার"), "#recipe", "#food")
	add(strings.Contains(l, "ক্রিকেট") || strings.Contains(l, "cricket") || strings.Contains(l, "খেলা"), "#cricket", "#sports")
	return tags
}

func cleanTitle(title string) string {
	t := strings.TrimSpace(title)
	if idx := strings.Index(t, "|"); idx > 0 {
		t = strings.TrimSpace(t[:idx])
	}
	r := []rune(t)
	if len(r) > 60 {
		t = string(r[:60])
	}
	if t == "" {
		t = "ভিডিও"
	}
	return t
}

// transcriptSlice returns the spoken text inside [start,end) from cues.
func transcriptSlice(cues []Cue, start, end float64) string {
	var parts []string
	for _, c := range cues {
		if c.End > start && c.Start < end {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, " ")
}

var captionHooks = []string{
	"শেষ পর্যন্ত দেখুন, মিস করবেন না! 😍",
	"এই দৃশ্যটা দেখে অবাক হবেন! 😲",
	"মন ছুঁয়ে যাওয়া মুহূর্ত ❤️",
	"কী হলো এরপর? দেখুন! 👀",
	"এমন দৃশ্য বারবার দেখতে ইচ্ছে করে 🔥",
	"আপনার মতামত জানান কমেন্টে! 💬",
	"শেয়ার করুন প্রিয়জনদের সাথে 🤝",
	"আজকের সেরা মুহূর্ত ✨",
	"এই অংশটা সবার দেখা উচিত! 🙌",
	"চোখ সরানো যাচ্ছে না! 😮",
}

// generateCaptions builds 3 caption variants from THIS output's own
// transcript slice. The seed rotates hooks/keywords/templates so every
// "AI ক্যাপশন বানাও" click produces fresh variants.
func generateCaptions(title, transcript, platform, label string, seed int64) []string {
	ct := cleanTitle(title)
	kws := extractKeywords(title+" "+transcript, 8)
	tags := []string{"#reels", "#viral", "#trending", "#bangla"}
	switch platform {
	case "YouTube":
		tags = append(tags, "#shorts", "#youtubeshorts")
	case "Facebook":
		tags = append(tags, "#facebookreels")
	case "TikTok":
		tags = append(tags, "#fyp", "#tiktok")
	case "Instagram":
		tags = append(tags, "#instagramreels")
	}
	tags = append(tags, categoryHashtags(title+" "+transcript)...)
	seen := map[string]bool{}
	var uniq []string
	for _, t := range tags {
		if !seen[t] {
			seen[t] = true
			uniq = append(uniq, t)
		}
	}
	// rotate tag order by seed so variants differ between clicks
	if len(uniq) > 4 {
		rot := int(seed % int64(len(uniq)))
		if rot < 0 {
			rot = -rot
		}
		uniq = append(uniq[rot:], uniq[:rot]...)
	}
	tagStr := strings.Join(uniq, " ")
	kwLine := func(off int) string {
		if len(kws) < 2 {
			return ""
		}
		a := kws[off%len(kws)]
		b := kws[(off+1)%len(kws)]
		return fmt.Sprintf("\n%s · %s", a, b)
	}
	hook := func(off int) string {
		idx := (int(seed) + off) % len(captionHooks)
		if idx < 0 {
			idx = -idx
		}
		return captionHooks[idx]
	}
	templates := []func(int) string{
		func(i int) string { return fmt.Sprintf("🔥 %s\n%s%s\n\n%s", ct, hook(i), kwLine(i), tagStr) },
		func(i int) string {
			return fmt.Sprintf("আপনার মতে কেমন হলো? 🤔 কমেন্টে জানান!\n%s%s\n\n%s", ct, kwLine(i+1), tagStr)
		},
		func(i int) string { return fmt.Sprintf("✨ %s\n%s\n%s\n\n%s", ct, label, hook(i+2), tagStr) },
		func(i int) string { return fmt.Sprintf("%s\n%s%s\n\n%s", hook(i+3), ct, kwLine(i+2), tagStr) },
		func(i int) string { return fmt.Sprintf("🎬 %s\n%s\n\n%s", ct, hook(i+4), tagStr) },
		func(i int) string { return fmt.Sprintf("💥 %s%s\n%s\n\n%s", ct, kwLine(i+3), hook(i+5), tagStr) },
	}
	var out []string
	used := map[string]bool{}
	for k := 0; len(out) < 3 && k < 12; k++ {
		t := templates[(int(seed)+k*2)%len(templates)]
		c := t(k)
		if !used[c] {
			used[c] = true
			out = append(out, c)
		}
	}
	return out
}

func handleCaptions(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	if !featuresFor(u).AICaption {
		writeErr(w, 403, "AI ক্যাপশন আপনার প্ল্যানে বন্ধ আছে — আপগ্রেড করলে চালু হবে")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	var req struct {
		Idx int `json:"idx"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	storeMu.Lock()
	j := findJob(id)
	if j == nil || !jobVisible(u, j) {
		storeMu.Unlock()
		writeErr(w, 404, "কাজ পাওয়া যায়নি")
		return
	}
	label := ""
	slice := j.Transcript
	if req.Idx >= 0 && req.Idx < len(j.Outputs) {
		label = j.Outputs[req.Idx].Label
		if s := transcriptSlice(loadCues(id), j.Outputs[req.Idx].Start, j.Outputs[req.Idx].End); s != "" {
			slice = s
		}
	}
	seed := time.Now().UnixNano() + int64(req.Idx*7919)
	caps := generateCaptions(j.Title, slice, j.Platform, label, seed)
	storeMu.Unlock()
	writeJSON(w, 200, map[string]any{"captions": caps})
}

// ---------- silence auto-cut ----------

type interval struct{ Start, End float64 }

func detectSilences(ctx context.Context, path string) []interval {
	cmd := exec.CommandContext(ctx, ffmpegPath, "-i", path, "-af", "silencedetect=noise=-40dB:d=0.45", "-f", "null", "-")
	hideWindow(cmd)
	out, _ := cmd.CombinedOutput()
	s := string(out)
	startRe := regexp.MustCompile(`silence_start: ([0-9.]+)`)
	endRe := regexp.MustCompile(`silence_end: ([0-9.]+)`)
	starts := startRe.FindAllStringSubmatch(s, -1)
	ends := endRe.FindAllStringSubmatch(s, -1)
	var ivs []interval
	for i := 0; i < len(starts) && i < len(ends); i++ {
		st, _ := strconv.ParseFloat(starts[i][1], 64)
		en, _ := strconv.ParseFloat(ends[i][1], 64)
		if en > st {
			ivs = append(ivs, interval{st, en})
		}
	}
	return ivs
}

func keepIntervals(silences []interval, dur float64) []interval {
	if len(silences) == 0 {
		return nil
	}
	var keeps []interval
	prev := 0.0
	for _, s := range silences {
		if s.Start > prev {
			keeps = append(keeps, interval{prev, s.Start})
		}
		if s.End > prev {
			prev = s.End
		}
	}
	if prev < dur {
		keeps = append(keeps, interval{prev, dur})
	}
	// pad keeps by 0.12s into the silences and merge
	var padded []interval
	for _, k := range keeps {
		k.Start -= 0.12
		if k.Start < 0 {
			k.Start = 0
		}
		k.End += 0.12
		if k.End > dur {
			k.End = dur
		}
		if k.End-k.Start < 0.3 {
			continue
		}
		if n := len(padded); n > 0 && k.Start <= padded[n-1].End {
			if k.End > padded[n-1].End {
				padded[n-1].End = k.End
			}
			continue
		}
		padded = append(padded, k)
	}
	return padded
}

// silenceCutFile removes long silent gaps from a rendered reel. Returns true if applied.
func silenceCutFile(ctx context.Context, path string) bool {
	dur, _ := probeVideo(path)
	if dur <= 0 {
		return false
	}
	keeps := keepIntervals(detectSilences(ctx, path), dur)
	if len(keeps) == 0 {
		return false
	}
	total := 0.0
	for _, k := range keeps {
		total += k.End - k.Start
	}
	if total >= dur*0.96 {
		return false // not worth cutting
	}
	var fc strings.Builder
	for i, k := range keeps {
		fmt.Fprintf(&fc, "[0:v]trim=start=%.2f:end=%.2f,setpts=PTS-STARTPTS[v%d];[0:a]atrim=start=%.2f:end=%.2f,asetpts=PTS-STARTPTS[a%d];", k.Start, k.End, i, k.Start, k.End, i)
	}
	for i := range keeps {
		fmt.Fprintf(&fc, "[v%d][a%d]", i, i)
	}
	fmt.Fprintf(&fc, "concat=n=%d:v=1:a=1[v][a]", len(keeps))
	tmp := path + ".cut.mp4"
	_, err := runFFmpegProgress(ctx, total, []string{
		"-y", "-i", path, "-filter_complex", fc.String(),
		"-map", "[v]", "-map", "[a]",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "21",
		"-c:a", "aac", "-b:a", "160k", "-movflags", "+faststart", tmp,
	}, nil)
	if err != nil {
		_ = os.Remove(tmp)
		return false
	}
	return os.Rename(tmp, path) == nil
}

// ---------- thumbnail maker ----------

func handleMakeThumbnail(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	if !featuresFor(u).Thumbnail {
		writeErr(w, 403, "থাম্বনেইল মেকার আপনার প্ল্যানে বন্ধ আছে — আপগ্রেড করলে চালু হবে")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	idx, _ := strconv.Atoi(r.PathValue("idx"))
	var req struct {
		Text string `json:"text"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	storeMu.Lock()
	j := findJob(id)
	if j == nil || !jobVisible(u, j) || idx < 0 || idx >= len(j.Outputs) {
		storeMu.Unlock()
		writeErr(w, 404, "পাওয়া যায়নি")
		return
	}
	jobCopy := *j
	out := j.Outputs[idx]
	storeMu.Unlock()

	text := strings.TrimSpace(req.Text)
	if text == "" {
		text = cleanTitle(jobCopy.Title)
	}
	src := filepath.Join(jobsDir, strconv.Itoa(id), "src.mp4")
	at := out.Start + 2
	if _, err := os.Stat(src); err != nil {
		src = out.File
		at = 1
	}
	thumbPath := filepath.Join(jobOutDir(&jobCopy), fmt.Sprintf("thumb-%d.jpg", idx))
	_ = os.MkdirAll(filepath.Dir(thumbPath), 0o755)
	framePath := filepath.Join(jobsDir, strconv.Itoa(id), "thumbframe.png")
	tctx, tcancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer tcancel()
	cmd := exec.CommandContext(tctx, ffmpegPath, "-y", "-ss", strconv.FormatFloat(at, 'f', 2, 64), "-i", src,
		"-frames:v", "1", "-vf", "scale=1280:720:force_original_aspect_ratio=increase,crop=1280:720,eq=contrast=1.08:saturation=1.2", framePath)
	hideWindow(cmd)
	if err := cmd.Run(); err != nil {
		writeErr(w, 500, "থাম্বনেইল বানানো যায়নি")
		return
	}
	// composite shaped text + logo in Go (correct Bengali shaping)
	frameFile, err := os.Open(framePath)
	if err != nil {
		writeErr(w, 500, "থাম্বনেইল বানানো যায়নি")
		return
	}
	frameImg, err := png.Decode(frameFile)
	frameFile.Close()
	if err != nil {
		writeErr(w, 500, "থাম্বনেইল বানানো যায়নি")
		return
	}
	canvas := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	draw.Draw(canvas, canvas.Bounds(), frameImg, image.Point{}, draw.Src)
	textPNG := filepath.Join(jobsDir, strconv.Itoa(id), "thumbtext.png")
	if tw, th, ok := renderTextPNG(text, 64, 1100, textPNG); ok {
		if tf, err := os.Open(textPNG); err == nil {
			if tImg, err := png.Decode(tf); err == nil {
				draw.Draw(canvas, image.Rect((1280-tw)/2, 720-th-40, (1280-tw)/2+tw, 720-40), tImg, image.Point{}, draw.Over)
			}
			tf.Close()
		}
	}
	if jobCopy.LogoFile != "" {
		if lf, err := os.Open(jobCopy.LogoFile); err == nil {
			if lImg, err := png.Decode(lf); err == nil {
				lw := 170
				lh := lw * lImg.Bounds().Dy() / max(1, lImg.Bounds().Dx())
				scaled := image.NewRGBA(image.Rect(0, 0, lw, lh))
				xdraw.ApproxBiLinear.Scale(scaled, scaled.Bounds(), lImg, lImg.Bounds(), draw.Over, nil)
				draw.Draw(canvas, image.Rect(1280-lw-30, 30, 1280-30, 30+lh), scaled, image.Point{}, draw.Over)
			}
			lf.Close()
		}
	}
	outFile, err := os.Create(thumbPath)
	if err != nil {
		writeErr(w, 500, "থাম্বনেইল বানানো যায়নি")
		return
	}
	defer outFile.Close()
	if err := jpeg.Encode(outFile, canvas, &jpeg.Options{Quality: 88}); err != nil {
		writeErr(w, 500, "থাম্বনেইল বানানো যায়নি")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "url": fmt.Sprintf("/api/jobs/%d/outputs/%d/thumbnail", id, idx)})
}

func handleGetThumbnail(w http.ResponseWriter, r *http.Request) {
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
	outDir := jobOutDir(j)
	storeMu.Unlock()
	p := filepath.Join(outDir, fmt.Sprintf("thumb-%d.jpg", idx))
	if r.URL.Query().Get("dl") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"ReelStudio-thumb-%d.jpg\"", idx+1))
	}
	http.ServeFile(w, r, p)
}

// ---------- engine update ----------

func engineVersion(path string, args ...string) string {
	if path == "" {
		return ""
	}
	// Bounded: a hung engine binary used to block the /api/engine
	// handler (and the UI that waits on it) forever.
	ectx, ecancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer ecancel()
	cmd := exec.CommandContext(ectx, path, args...)
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(lines[0])
}

func handleEngineInfo(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	writeJSON(w, 200, map[string]any{
		"ytdlp":   engineVersion(ytdlpPath, "--version"),
		"ffmpeg":  engineVersion(ffmpegPath, "-version"),
		"encoder": encoderLabel(),
	})
}

func handleEngineUpdate(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	if ytdlpPath == "" {
		writeErr(w, 500, "এই সংস্করণে ইঞ্জিন অ্যাপের সাথেই আপডেট হয় — আলাদা আপডেট লাগে না")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ytdlpPath, "-U")
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if len(text) > 500 {
		text = text[len(text)-500:]
	}
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "message": "আপডেট হয়নি: " + text, "ytdlp": engineVersion(ytdlpPath, "--version")})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": text, "ytdlp": engineVersion(ytdlpPath, "--version")})
}

// ---------- brand kit ----------

func findBrand(userID int) *Brand {
	for i := range store.Brands {
		if store.Brands[i].UserID == userID {
			return &store.Brands[i]
		}
	}
	return nil
}

func handleGetBrand(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	b := findBrand(u.ID)
	if b == nil {
		writeJSON(w, 200, map[string]any{"brand": nil})
		return
	}
	writeJSON(w, 200, map[string]any{"brand": map[string]any{
		"hasLogo": b.LogoFile != "", "hasMusic": b.MusicFile != "",
		"textOverlay": b.TextOverlay, "logoPos": b.LogoPos, "logoSize": b.LogoSize,
		"logoOpacity": b.LogoOpacity, "musicVol": b.MusicVol,
	}})
}

func handleSaveBrand(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	if !featuresFor(u).BrandKit {
		writeErr(w, 403, "ব্র্যান্ড কিট আপনার প্ল্যানে বন্ধ আছে — আপগ্রেড করলে চালু হবে")
		return
	}
	brandDir := filepath.Join(dataDir, "brand", strconv.Itoa(u.ID))
	_ = os.MkdirAll(brandDir, 0o755)
	mr, err := r.MultipartReader()
	if err != nil {
		writeErr(w, 400, "ফর্ম পড়া যায়নি")
		return
	}
	fields := map[string]string{}
	var logoFile, musicFile string
	for {
		part, perr := mr.NextPart()
		if perr == io.EOF {
			break
		}
		if perr != nil {
			writeErr(w, 400, "ফর্ম পড়া যায়নি")
			return
		}
		name := part.FormName()
		if (name == "logoFile" || name == "musicFile") && part.FileName() != "" {
			dest := filepath.Join(brandDir, map[string]string{"logoFile": "logo.png", "musicFile": "music.mp3"}[name])
			out, ferr := os.Create(dest)
			if ferr != nil {
				part.Close()
				writeErr(w, 500, "ফাইল সেভ করা যায়নি")
				return
			}
			n, _ := io.Copy(out, part)
			out.Close()
			if n > 0 {
				if name == "logoFile" {
					logoFile = dest
				} else {
					musicFile = dest
				}
			}
		} else {
			b, _ := io.ReadAll(io.LimitReader(part, 1<<20))
			fields[name] = strings.TrimSpace(string(b))
		}
		part.Close()
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	b := findBrand(u.ID)
	if b == nil {
		store.Brands = append(store.Brands, Brand{UserID: u.ID, LogoPos: "br", LogoSize: 18, LogoOpacity: 1, MusicVol: 0.25})
		b = findBrand(u.ID)
	}
	if logoFile != "" {
		b.LogoFile = logoFile
	}
	if musicFile != "" {
		b.MusicFile = musicFile
	}
	if v, ok := fields["textOverlay"]; ok {
		b.TextOverlay = v
	}
	if v := fields["logoPos"]; v != "" {
		b.LogoPos = v
	}
	if v, err := strconv.Atoi(fields["logoSize"]); err == nil && v >= 5 && v <= 60 {
		b.LogoSize = v
	}
	if v, err := strconv.ParseFloat(fields["logoOpacity"], 64); err == nil && v > 0 && v <= 1 {
		b.LogoOpacity = v
	}
	if v, err := strconv.ParseFloat(fields["musicVol"], 64); err == nil && v >= 0 && v <= 1 {
		b.MusicVol = v
	}
	b.UpdatedAt = time.Now().Format("2006-01-02 15:04")
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- batch jobs ----------

type batchReq struct {
	URLs        []string `json:"urls"`
	Mode        string   `json:"mode"`
	Aspect      string   `json:"aspect"`
	Quality     int      `json:"quality"`
	ReelLen     int      `json:"reelLen"`
	StoryMins   int      `json:"storyMins"`
	Fit         string   `json:"fit"`
	Subtitles   bool     `json:"subtitles"`
	SubLang     string   `json:"subLang"`
	Speed       float64  `json:"speed"`
	Zoom        bool     `json:"zoom"`
	Enhance     bool     `json:"enhance"`
	Fade        bool     `json:"fade"`
	SilenceCut  bool     `json:"silenceCut"`
	UseBrand    bool     `json:"useBrand"`
	LiveMinutes int      `json:"liveMinutes"`
}

func handleBatchJobs(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	var req batchReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	var urls []string
	for _, x := range req.URLs {
		x = strings.TrimSpace(x)
		if strings.HasPrefix(strings.ToLower(x), "http") {
			urls = append(urls, x)
		}
	}
	if len(urls) == 0 {
		writeErr(w, 400, "কমপক্ষে একটি সঠিক লিংক দিন")
		return
	}
	if len(urls) > 20 {
		urls = urls[:20]
	}
	feats := featuresFor(u)
	if !feats.Batch {
		writeErr(w, 403, "ব্যাচ মোড আপনার প্ল্যানে বন্ধ আছে — আপগ্রেড করলে চালু হবে")
		return
	}
	mode := req.Mode
	if mode != "story" {
		mode = "reels"
	}
	if mode == "story" && !storyAllowed(u) {
		writeErr(w, 403, "স্টোরি সামারি শুধু Agency Unlimited ও সুপার অ্যাডমিনদের জন্য")
		return
	}
	lim := limitsFor(u)
	storeMu.Lock()
	today := time.Now().Format("2006-01-02")
	countToday := 0
	for _, j := range store.Jobs {
		if j.UserID == u.ID && strings.HasPrefix(j.CreatedAt, today) && j.Status != "cancelled" {
			countToday++
		}
	}
	if countToday+len(urls) > lim.DailyJobs {
		storeMu.Unlock()
		writeErr(w, 429, fmt.Sprintf("আজকের লিমিটে আর %dটি ভিডিও করা যাবে — লিংক কমিয়ে আবার চেষ্টা করুন", lim.DailyJobs-countToday))
		return
	}
	brand := findBrand(u.ID)
	var created []int
	for _, url := range urls {
		quality := req.Quality
		if quality != 480 && quality != 720 && quality != 1080 {
			quality = 720
		}
		if quality > lim.MaxQuality {
			quality = lim.MaxQuality
		}
		reelLen := req.ReelLen
		if reelLen < 10 || reelLen > 90 {
			reelLen = 35
		}
		storyMins := req.StoryMins
		if storyMins < 2 || storyMins > 30 {
			storyMins = 12
		}
		aspect := req.Aspect
		if aspect != "16:9" && aspect != "1:1" && aspect != "4:5" {
			aspect = "9:16"
		}
		fit := req.Fit
		if fit != "blurpad" {
			fit = "crop"
		}
		speed := req.Speed
		if speed < 0.5 || speed > 2 {
			speed = 1
		}
		job := Job{
			ID: store.NextJobID, UserID: u.ID, SourceType: "url", Source: url,
			Platform: platformOf(url), Mode: mode, Aspect: aspect, Quality: quality,
			ReelLen: reelLen, ReelCount: lim.MaxReels, StoryMins: storyMins, Fit: fit, CropX: "center",
			MusicVol: 0.25, KeepAudio: true, LogoPos: "br", LogoSize: 18, LogoOpacity: 1,
			TextPos: "bottom", LiveMinutes: req.LiveMinutes,
			Subtitles: req.Subtitles, SubLang: req.SubLang, Speed: speed,
			Zoom: req.Zoom, Enhance: req.Enhance, Fade: req.Fade, SilenceCut: req.SilenceCut,
			Status: "queued", Stage: "সারিতে আছে…",
			CreatedAt: time.Now().Format("2006-01-02 15:04"),
		}
		if req.UseBrand && feats.BrandKit && brand != nil {
			if brand.LogoFile != "" {
				job.LogoFile = brand.LogoFile
			}
			if brand.MusicFile != "" {
				job.MusicFile = brand.MusicFile
			}
			job.TextOverlay = brand.TextOverlay
			job.LogoPos = brand.LogoPos
			job.LogoSize = brand.LogoSize
			job.LogoOpacity = brand.LogoOpacity
			job.MusicVol = brand.MusicVol
		}
		applyFeatures(&job, feats)
		store.NextJobID++
		store.Jobs = append(store.Jobs, job)
		created = append(created, job.ID)
	}
	notifyLocked(u.ID, "job", fmt.Sprintf("ব্যাচে %dটি ভিডিও সারিতে যোগ হয়েছে।", len(created)))
	saveStoreLocked()
	storeMu.Unlock()
	writeJSON(w, 200, map[string]any{"jobs": created})
}
