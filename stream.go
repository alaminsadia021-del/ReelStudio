package main

// Streaming pipeline: for URL jobs the app no longer downloads the whole
// video first. It fetches stream info with yt-dlp (-j), analyzes a
// low-resolution stream directly (scene cuts + dialogue/speech energy in
// one ffmpeg pass), then renders each chosen segment by seeking into the
// high-quality stream — only the needed seconds are transferred, at full
// quality. Any streaming failure falls back to the classic download path.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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

// ---------- media source ----------

type mediaSource struct {
	file     string // local file (download/upload path)
	videoURL string // stream mode
	audioURL string // stream mode; "" = combined stream
	headers  map[string]string
	hasAudio bool
	dur      float64
	crop     *cropFrac // detected picture area inside black bars (nil = full frame)
}

func fileSource(path string, dur float64, hasAudio bool) *mediaSource {
	return &mediaSource{file: path, hasAudio: hasAudio, dur: dur}
}

func (m *mediaSource) isStream() bool { return m.file == "" }

func (m *mediaSource) headerArgs() []string {
	if !m.isStream() || len(m.headers) == 0 {
		return nil
	}
	var lines []string
	for k, v := range m.headers {
		lines = append(lines, k+": "+v)
	}
	sort.Strings(lines)
	return []string{"-headers", strings.Join(lines, "\r\n") + "\r\n"}
}

func (m *mediaSource) reconnectArgs() []string {
	if !m.isStream() {
		return nil
	}
	args := []string{"-reconnect", "1", "-reconnect_streamed", "1", "-reconnect_delay_max", "5", "-rw_timeout", "20000000"}
	// Android's bundled ffmpeg has no system CA store at the usual path;
	// the shell app points RS_CA_FILE at a bundled CA bundle.
	if ca := os.Getenv("RS_CA_FILE"); ca != "" {
		args = append(args, "-ca_file", ca)
	}
	if px := os.Getenv("RS_HTTP_PROXY"); px != "" {
		args = append(args, "-http_proxy", px)
	}
	return args
}

// inputArgs builds ffmpeg input arguments for [start, start+length).
// Returns args plus the video/audio stream indices and next free index.
func (m *mediaSource) inputArgs(start, length float64) ([]string, int, int, int) {
	seek := []string{"-ss", strconv.FormatFloat(start, 'f', 2, 64), "-t", strconv.FormatFloat(length, 'f', 2, 64)}
	if !m.isStream() {
		args := append(append([]string{}, seek...), "-i", m.file)
		return args, 0, 0, 1
	}
	args := append(append([]string{}, m.headerArgs()...), m.reconnectArgs()...)
	args = append(args, "-probesize", "2097152", "-analyzeduration", "2000000")
	args = append(args, seek...)
	args = append(args, "-i", m.videoURL)
	if m.audioURL == "" {
		return args, 0, 0, 1
	}
	args = append(args, m.headerArgs()...)
	args = append(args, m.reconnectArgs()...)
	args = append(args, "-probesize", "2097152", "-analyzeduration", "2000000")
	args = append(args, seek...)
	args = append(args, "-i", m.audioURL)
	return args, 0, 1, 2
}

// fullInputArgs builds input arguments for a full-timeline analysis pass.
func (m *mediaSource) fullInputArgs() ([]string, int, int) {
	if !m.isStream() {
		return []string{"-i", m.file}, 0, 0
	}
	args := append(append([]string{}, m.headerArgs()...), m.reconnectArgs()...)
	args = append(args, "-i", m.videoURL)
	if m.audioURL == "" {
		return args, 0, 0
	}
	args = append(args, m.headerArgs()...)
	args = append(args, m.reconnectArgs()...)
	args = append(args, "-i", m.audioURL)
	return args, 0, 1
}

// ---------- yt-dlp stream info ----------

type ytFormat struct {
	FormatID string  `json:"format_id"`
	URL      string  `json:"url"`
	Height   int     `json:"height"`
	VCodec   string  `json:"vcodec"`
	ACodec   string  `json:"acodec"`
	TBR      float64 `json:"tbr"`
	ABR      float64 `json:"abr"`
	Protocol string  `json:"protocol"`
	Ext      string  `json:"ext"`
}

func (f ytFormat) hasVideo() bool { return f.VCodec != "" && f.VCodec != "none" }
func (f ytFormat) hasAudio() bool { return f.ACodec != "" && f.ACodec != "none" }
func (f ytFormat) combined() bool {
	if f.VCodec == "" && f.ACodec == "" {
		return true // generic extractor: assume combined
	}
	return f.hasVideo() && f.hasAudio()
}
func (f ytFormat) usable() bool {
	if !strings.HasPrefix(f.URL, "http") {
		return false
	}
	switch f.Protocol {
	case "", "https", "http", "m3u8_native", "m3u8":
		return true
	}
	return false
}

type chapterRange struct {
	Start float64 `json:"start_time"`
	End   float64 `json:"end_time"`
	Title string  `json:"title"`
}

type streamInfo struct {
	Title    string
	Duration float64
	IsLive   bool
	Formats  []ytFormat
	Chapters []chapterRange
	Headers  map[string]string
	HasAudio bool
}

func fetchStreamInfo(ctx context.Context, url string) (*streamInfo, error) {
	if ytdlpPath == "" {
		return fetchStreamInfoNative(ctx, url)
	}
	cmd := exec.CommandContext(ctx, ytdlpPath, "--no-warnings", "--no-playlist", "-j", url)
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("স্ট্রিম তথ্য পাওয়া যায়নি")
	}
	var raw struct {
		Title       string            `json:"title"`
		Duration    float64           `json:"duration"`
		IsLive      bool              `json:"is_live"`
		Formats     []ytFormat        `json:"formats"`
		Chapters    []chapterRange    `json:"chapters"`
		HTTPHeaders map[string]string `json:"http_headers"`
		URL         string            `json:"url"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("স্ট্রিম তথ্য পড়া যায়নি")
	}
	info := &streamInfo{
		Title: raw.Title, Duration: raw.Duration, IsLive: raw.IsLive,
		Chapters: raw.Chapters, Headers: raw.HTTPHeaders,
	}
	for _, f := range raw.Formats {
		if f.usable() {
			info.Formats = append(info.Formats, f)
			if f.hasAudio() || f.combined() {
				info.HasAudio = true
			}
		}
	}
	if len(info.Formats) == 0 && raw.URL != "" {
		info.Formats = append(info.Formats, ytFormat{URL: raw.URL})
		info.HasAudio = true
	}
	if len(info.Formats) == 0 {
		return nil, fmt.Errorf("কোনো স্ট্রিম ফরম্যাট পাওয়া যায়নি")
	}
	return info, nil
}

// analysisFormats picks a light stream for analysis: combined ≤360p if
// available, else the smallest video + a light audio track. With alt=true
// the preference flips (separate pair first) — used when the first choice
// proves unreadable by ffmpeg (e.g. some YouTube progressive formats).
func (info *streamInfo) analysisFormats() (string, string) {
	// pair-first: a 144p video-only + low-bitrate audio pair transfers far
	// fewer bytes than a combined 360p stream, so analysis is much faster
	return info.analysisFormatsAlt(true)
}

func (info *streamInfo) analysisFormatsAlt(alt bool) (string, string) {
	var combined, videos, audios []ytFormat
	for _, f := range info.Formats {
		switch {
		case f.combined():
			combined = append(combined, f)
		case f.hasVideo():
			videos = append(videos, f)
		case f.hasAudio():
			audios = append(audios, f)
		}
	}
	pickCombined := func() (string, bool) {
		if len(combined) == 0 {
			return "", false
		}
		sort.Slice(combined, func(i, j int) bool { return combined[i].Height < combined[j].Height })
		best := combined[0]
		for _, f := range combined {
			if f.Height > 0 && f.Height <= 360 {
				best = f
			}
		}
		return best.URL, true
	}
	if !alt {
		if u, ok := pickCombined(); ok {
			return u, ""
		}
	}
	if len(videos) == 0 {
		// no separate video track (e.g. generic/DASH-manifest formats):
		// fall back to a combined stream
		if u, ok := pickCombined(); ok {
			return u, ""
		}
		return "", ""
	}
	sort.Slice(videos, func(i, j int) bool {
		hi, hj := videos[i].Height, videos[j].Height
		if hi == 0 {
			hi = 9999
		}
		if hj == 0 {
			hj = 9999
		}
		return hi < hj
	})
	// smallest video (144p is plenty for scene cuts) + smallest audio
	// (energy analysis needs no fidelity) — fewest bytes, fastest analysis
	v := videos[0]
	a := ""
	if len(audios) > 0 {
		sort.Slice(audios, func(i, j int) bool {
			ai, aj := audios[i].ABR, audios[j].ABR
			if ai == 0 {
				ai = 9999
			}
			if aj == 0 {
				aj = 9999
			}
			return ai < aj
		})
		a = audios[0].URL
	}
	if a != "" || !alt {
		return v.URL, a
	}
	if u, ok := pickCombined(); ok {
		return u, ""
	}
	return v.URL, a
}

// renderFormats picks full-quality streams for segment rendering.
func (info *streamInfo) renderFormats(quality int) (string, string) {
	var combined, videos, audios []ytFormat
	for _, f := range info.Formats {
		switch {
		case f.combined():
			combined = append(combined, f)
		case f.hasVideo():
			videos = append(videos, f)
		case f.hasAudio():
			audios = append(audios, f)
		}
	}
	pickVideo := func(list []ytFormat) (ytFormat, bool) {
		var best ytFormat
		found := false
		for _, f := range list {
			h := f.Height
			if h == 0 {
				h = quality
			}
			if h > quality {
				continue
			}
			if !found || h > best.Height ||
				(h == best.Height && strings.HasPrefix(f.VCodec, "avc") && !strings.HasPrefix(best.VCodec, "avc")) ||
				(h == best.Height && f.TBR > best.TBR) {
				best, found = f, true
			}
		}
		return best, found
	}
	if v, ok := pickVideo(videos); ok && len(audios) > 0 {
		bestA := audios[0]
		for _, f := range audios {
			score := func(x ytFormat) float64 {
				s := x.ABR
				if strings.Contains(x.ACodec, "mp4a") || x.Ext == "m4a" {
					s += 1000
				}
				return s
			}
			if score(f) > score(bestA) {
				bestA = f
			}
		}
		return v.URL, bestA.URL
	}
	if c, ok := pickVideo(combined); ok {
		return c.URL, ""
	}
	// last resort: anything
	if len(videos) > 0 {
		return videos[0].URL, ""
	}
	if len(combined) > 0 {
		return combined[0].URL, ""
	}
	return "", ""
}

// probeStreamDuration asks ffmpeg for the duration/audio of a stream URL
// (some extractors do not report duration in -j output).
func probeStreamDuration(info *streamInfo) (float64, bool) {
	v, _ := info.analysisFormats()
	if v == "" {
		return 0, false
	}
	ms := &mediaSource{videoURL: v, headers: info.Headers}
	args := append(append([]string{}, ms.headerArgs()...), ms.reconnectArgs()...)
	args = append(args, "-i", v)
	// Bounded: previously no timeout — a stalled stream probe blocked
	// the whole job forever.
	pctx, pcancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer pcancel()
	cmd := exec.CommandContext(pctx, ffmpegPath, args...)
	hideWindow(cmd)
	out, _ := cmd.CombinedOutput()
	str := string(out)
	dur := 0.0
	if m := regexp.MustCompile(`Duration: (\d+):(\d+):([0-9.]+)`).FindStringSubmatch(str); m != nil {
		h, _ := strconv.Atoi(m[1])
		mi, _ := strconv.Atoi(m[2])
		sec, _ := strconv.ParseFloat(m[3], 64)
		dur = float64(h*3600+mi*60) + sec
	}
	return dur, strings.Contains(str, "Audio:")
}

func (info *streamInfo) analysisSource() *mediaSource {
	return info.analysisSourceAlt(true) // pair-first (fewest bytes)
}

func (info *streamInfo) analysisSourceAlt(alt bool) *mediaSource {
	v, a := info.analysisFormatsAlt(alt)
	if v == "" {
		return nil
	}
	return &mediaSource{videoURL: v, audioURL: a, headers: info.Headers, hasAudio: info.HasAudio, dur: info.Duration}
}

func (info *streamInfo) renderSource(quality int) *mediaSource {
	v, a := info.renderFormats(quality)
	if v == "" {
		return nil
	}
	return &mediaSource{videoURL: v, audioURL: a, headers: info.Headers, hasAudio: info.HasAudio, dur: info.Duration}
}

// ---------- one-pass analysis ----------

type sceneScore struct {
	t     float64
	score float64
}

// parseSceneScores reads ffmpeg scene-score metadata; offset shifts the
// chunk-local timestamps to absolute timeline seconds.
func parseSceneScores(content string, offset float64) []sceneScore {
	var all []sceneScore
	var curT float64
	frameRe := regexp.MustCompile(`pts_time:([0-9.]+)`)
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "frame:") {
			if m := frameRe.FindStringSubmatch(line); m != nil {
				curT, _ = strconv.ParseFloat(m[1], 64)
			}
		} else if strings.HasPrefix(line, "lavfi.scene_score=") {
			if v, err := strconv.ParseFloat(strings.TrimPrefix(line, "lavfi.scene_score="), 64); err == nil {
				all = append(all, sceneScore{offset + curT, v})
			}
		}
	}
	return all
}

// pickSceneCuts thresholds raw scene scores into cut times (adaptive:
// mean+3σ, clamped), keeping local maxima at least 1s apart.
func pickSceneCuts(all []sceneScore, dur float64) []float64 {
	if len(all) == 0 {
		return nil
	}
	sort.Slice(all, func(i, j int) bool { return all[i].t < all[j].t })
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

func parseSceneMetadata(content string, dur float64) []float64 {
	return pickSceneCuts(parseSceneScores(content, 0), dur)
}

// parseEnergyWindow parses astats RMS metadata for one chunk into
// per-second values aligned to the chunk start (index 0 = first second).
func parseEnergyWindow(content string, spanSecs int) []float64 {
	if spanSecs < 2 {
		spanSecs = 2
	}
	sumLin := make([]float64, spanSecs)
	count := make([]int, spanSecs)
	var curT float64
	frameRe := regexp.MustCompile(`pts_time:([0-9.]+)`)
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "frame:") {
			if m := frameRe.FindStringSubmatch(line); m != nil {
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
			if db < -100 {
				db = -100
			}
			if db > 0 {
				db = 0
			}
			sec := int(curT)
			if sec >= 0 && sec < spanSecs {
				sumLin[sec] += math.Pow(10, db/10)
				count[sec]++
			}
		}
	}
	vals := make([]float64, spanSecs)
	last := -70.0
	for i := 0; i < spanSecs; i++ {
		if count[i] > 0 {
			avg := sumLin[i] / float64(count[i])
			if avg > 0 {
				last = 10 * math.Log10(avg)
			}
		}
		vals[i] = last
	}
	return vals
}

func parseEnergyMetadata(content string, dur float64) []float64 {
	return parseEnergyWindow(content, int(dur)+2)
}

// ---------- chunked analysis ----------
//
// Analysis runs in 120-second chunks fetched with input seeking. For
// streams each chunk becomes HTTP range requests — YouTube throttles (and
// sometimes blocks) one long sequential read, which used to make the
// single-pass analysis fail and fall back to downloading. Chunks also run
// in parallel, so analysis is several times faster than before.

// analysisSem caps concurrent analysis ffmpeg processes across all jobs
// (analysis is network-bound; ~12 parallel range readers saturate most
// connections without thrashing).
var analysisSem = make(chan struct{}, 12)

type chunkAnalysis struct {
	start  float64
	scenes []sceneScore
	energy []float64 // per-second, aligned to int(start)
	speech []float64
}

// mergeChunkAnalysis stitches chunk results into full-timeline arrays.
func mergeChunkAnalysis(chunks []chunkAnalysis, dur float64, hasAudio bool) ([]float64, []float64, []float64) {
	nSecs := int(dur) + 2
	if nSecs < 2 {
		nSecs = 2
	}
	energy := make([]float64, nSecs)
	speech := make([]float64, nSecs)
	seenE := make([]bool, nSecs)
	seenS := make([]bool, nSecs)
	for i := range energy {
		energy[i] = -70
		speech[i] = -70
	}
	var scores []sceneScore
	for _, c := range chunks {
		scores = append(scores, c.scenes...)
		base := int(c.start)
		for i, v := range c.energy {
			if base+i < nSecs {
				energy[base+i] = v
				seenE[base+i] = true
			}
		}
		for i, v := range c.speech {
			if base+i < nSecs {
				speech[base+i] = v
				seenS[base+i] = true
			}
		}
	}
	fill := func(vals []float64, seen []bool) {
		last := -70.0
		for i := range vals {
			if seen[i] {
				last = vals[i]
			} else {
				vals[i] = last
			}
		}
	}
	fill(energy, seenE)
	fill(speech, seenS)
	if !hasAudio {
		for i := range energy {
			energy[i] = -40
			speech[i] = -70
		}
	}
	// dedupe scene scores from chunk overlaps (keep the stronger score)
	sort.Slice(scores, func(i, j int) bool { return scores[i].t < scores[j].t })
	var dedup []sceneScore
	for _, sc := range scores {
		if n := len(dedup); n > 0 && sc.t-dedup[n-1].t < 0.6 {
			if sc.score > dedup[n-1].score {
				dedup[n-1] = sc
			}
			continue
		}
		dedup = append(dedup, sc)
	}
	return pickSceneCuts(dedup, dur), energy, speech
}

// analyzeChunk analyzes [start, start+length): scene scores (with 1s of
// video overlap so boundary cuts are seen), broadband + speech-band energy.
func analyzeChunk(ctx context.Context, ms *mediaSource, start, length float64, jobDir string, idx int, fps int, withVideo bool, onProgress func(float64)) (chunkAnalysis, error) {
	res := chunkAnalysis{start: start}
	vStart := start
	if start > 0 {
		vStart = start - 1
	}
	vLen := length + (start - vStart)
	// Bare filenames + ffmpeg working directory = jobDir. Absolute paths
	// carry a Windows drive-letter colon that breaks ffmpeg's filter
	// parser ("Invalid argument"), so never put them in filter args.
	sceneName := fmt.Sprintf("an-%d-scenes.txt", idx)
	energyName := fmt.Sprintf("an-%d-energy.txt", idx)
	speechName := fmt.Sprintf("an-%d-speech.txt", idx)
	sceneFile := filepath.Join(jobDir, sceneName)
	energyFile := filepath.Join(jobDir, energyName)
	speechFile := filepath.Join(jobDir, speechName)
	defer os.Remove(sceneFile)
	defer os.Remove(energyFile)
	defer os.Remove(speechFile)

	seek := func(at, ln float64) []string {
		return []string{"-ss", strconv.FormatFloat(at, 'f', 2, 64), "-t", strconv.FormatFloat(ln, 'f', 2, 64)}
	}
	var args []string
	args = append(args, "-y")
	vIdx, aIdx := 0, 1
	if !withVideo {
		aIdx = 0
	}
	if ms.isStream() {
		if withVideo {
			args = append(args, ms.headerArgs()...)
			args = append(args, ms.reconnectArgs()...)
			args = append(args, "-probesize", "2097152", "-analyzeduration", "2000000")
			args = append(args, seek(vStart, vLen)...)
			args = append(args, "-i", ms.videoURL)
		}
		if ms.hasAudio {
			aURL := ms.audioURL
			if aURL == "" {
				aURL = ms.videoURL
			}
			args = append(args, ms.headerArgs()...)
			args = append(args, ms.reconnectArgs()...)
			args = append(args, "-probesize", "2097152", "-analyzeduration", "2000000")
			args = append(args, seek(start, length)...)
			args = append(args, "-i", aURL)
		}
	} else {
		if withVideo {
			args = append(args, seek(vStart, vLen)...)
			args = append(args, "-i", ms.file)
		}
		if ms.hasAudio {
			args = append(args, seek(start, length)...)
			args = append(args, "-i", ms.file)
		}
	}
	var fc strings.Builder
	if withVideo {
		fmt.Fprintf(&fc, "[%d:v]fps=%d,scale=256:-2,select='gte(scene,0)',metadata=print:key=lavfi.scene_score:file=%s[vout]", vIdx, fps, sceneName)
	}
	if ms.hasAudio {
		if withVideo {
			fc.WriteString(";")
		}
		fmt.Fprintf(&fc, "[%d:a]asplit=2[ae][as]", aIdx)
		fmt.Fprintf(&fc, ";[ae]aresample=8000,asetnsamples=n=8000,astats=metadata=1:reset=1,ametadata=print:key=lavfi.astats.Overall.RMS_level:file=%s[aout]", energyName)
		fmt.Fprintf(&fc, ";[as]aresample=8000,highpass=f=300,lowpass=f=3400,asetnsamples=n=8000,astats=metadata=1:reset=1,ametadata=print:key=lavfi.astats.Overall.RMS_level:file=%s[sout]", speechName)
	}
	args = append(args, "-filter_complex", fc.String())
	if withVideo {
		args = append(args, "-map", "[vout]", "-f", "null", "-")
	}
	if ms.hasAudio {
		args = append(args, "-map", "[aout]", "-f", "null", "-", "-map", "[sout]", "-f", "null", "-")
	}
	errText, err := runFFmpegProgressDir(ctx, length, jobDir, args, onProgress)
	if err != nil {
		// keep the raw ffmpeg output in a log for support; the user sees
		// a clean message, not a filter-graph dump
		_ = os.WriteFile(filepath.Join(jobDir, "analysis-error.log"), []byte(errText), 0o644)
		return res, fmt.Errorf("ভিডিও বিশ্লেষণ করা যায়নি — আবার চেষ্টা করুন")
	}
	read := func(p string) string {
		b, _ := os.ReadFile(p)
		return string(b)
	}
	res.scenes = parseSceneScores(read(sceneFile), vStart)
	span := int(length) + 2
	if ms.hasAudio {
		res.energy = parseEnergyWindow(read(energyFile), span)
		res.speech = parseEnergyWindow(read(speechFile), span)
	}
	return res, nil
}

// planChunks splits [0,dur) into chunkLen windows; a tiny tail (<5s) is
// merged into the previous chunk (a 0.02s chunk makes ffmpeg EOF-fail).
func planChunks(dur, chunkLen float64) [][2]float64 {
	if dur <= 0 {
		return [][2]float64{{0, 0}}
	}
	var chunks [][2]float64
	for start := 0.0; start < dur; start += chunkLen {
		length := chunkLen
		if start+length > dur {
			length = dur - start
		}
		chunks = append(chunks, [2]float64{start, length})
	}
	if n := len(chunks); n > 1 && chunks[n-1][1] < 5 {
		chunks[n-2][1] += chunks[n-1][1]
		chunks = chunks[:n-1]
	}
	return chunks
}

// analyzeMedia produces scene cuts, per-second broadband energy and
// per-second speech-band (300–3400 Hz) energy via parallel chunks.
func analyzeMedia(ctx context.Context, ms *mediaSource, dur float64, jobDir string, workers int, onProgress func(float64)) ([]float64, []float64, []float64, error) {
	fps := 1 // 1 frame/sec is plenty for scene cuts; boundaries refine by silence
	if workers < 1 {
		workers = 1
	}
	// Pair streams (separate audio track): analyze AUDIO ONLY — dialogue
	// picking needs energy/speech, not pixels. This transfers ~70% fewer
	// bytes; scene cuts are fetched afterwards just around the chosen
	// segment boundaries (refineWithScenes).
	audioOnly := ms.isStream() && ms.audioURL != "" && ms.hasAudio
	chunkLen := 60.0
	if audioOnly {
		chunkLen = 180.0
		workers = workers * 2
		if workers > 12 {
			workers = 12
		}
	}
	// Phones are weak: the job already caps workers to 2 on ≤4 CPUs,
	// but audio-only doubling would undo it — re-apply the cap here
	// so a phone never runs more than 2 analysis ffmpeg processes.
	if runtime.NumCPU() <= 4 && workers > 2 {
		workers = 2
	}
	chunks := planChunks(dur, chunkLen)
	nChunks := len(chunks)
	results := make([]chunkAnalysis, nChunks)
	fracs := make([]float64, nChunks)
	var mu sync.Mutex
	report := func() {
		if onProgress == nil {
			return
		}
		mu.Lock()
		sum := 0.0
		for _, f := range fracs {
			sum += f
		}
		mu.Unlock()
		onProgress(sum / float64(nChunks))
	}
	sem := make(chan struct{}, workers)
	_ = sem
	var wg sync.WaitGroup
	var firstErr error
	var errOnce sync.Once
	failedChunks := 0
	for i := 0; i < nChunks; i++ {
		start, length := chunks[i][0], chunks[i][1]
		wg.Add(1)
		go func(idx int, start, length float64) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			analysisSem <- struct{}{}
			defer func() { <-analysisSem }()
			prog := func(p float64) {
				mu.Lock()
				fracs[idx] = p
				mu.Unlock()
				report()
			}
			res, err := analyzeChunk(ctx, ms, start, length, jobDir, idx, fps, !audioOnly, prog)
			if err != nil && ctx.Err() == nil {
				// one retry — transient network stalls are common
				res, err = analyzeChunk(ctx, ms, start, length, jobDir, idx, fps, !audioOnly, prog)
			}
			if err != nil {
				// tolerate a failed chunk (odd stream ranges, audio
				// ending early): it contributes silence, not failure
				mu.Lock()
				failedChunks++
				mu.Unlock()
				errOnce.Do(func() { firstErr = err })
				return
			}
			results[idx] = res
			mu.Lock()
			fracs[idx] = 1
			mu.Unlock()
			report()
		}(i, start, length)
	}
	wg.Wait()
	if firstErr != nil && failedChunks >= nChunks {
		return nil, nil, nil, firstErr
	}
	scenes, energy, speech := mergeChunkAnalysis(results, dur, ms.hasAudio)
	return scenes, energy, speech, nil
}

// refineWithScenes fetches scene cuts only in small windows around the
// chosen segment boundaries (a few seconds each) and re-refines the
// boundaries with them — the video data transferred is tiny compared to
// a full-timeline scene scan. Returns refined segments + the cuts found.
func refineWithScenes(ctx context.Context, ms *mediaSource, segs []segment, energy []float64, dur float64, jobDir string) ([]segment, []float64) {
	if !ms.isStream() || ms.videoURL == "" || len(segs) == 0 {
		return segs, nil
	}
	type win struct{ s, e float64 }
	var wins []win
	for _, sg := range segs {
		for _, t := range []float64{sg.Start, sg.End} {
			w := win{math.Max(0, t-6), math.Min(dur, t+6)}
			if w.e-w.s >= 2 {
				wins = append(wins, w)
			}
		}
	}
	sort.Slice(wins, func(i, j int) bool { return wins[i].s < wins[j].s })
	var merged []win
	for _, w := range wins {
		if n := len(merged); n > 0 && w.s <= merged[n-1].e {
			if w.e > merged[n-1].e {
				merged[n-1].e = w.e
			}
			continue
		}
		merged = append(merged, w)
	}
	var mu sync.Mutex
	var scores []sceneScore
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, w := range merged {
		wg.Add(1)
		go func(idx int, w win) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			name := fmt.Sprintf("sc-%d.txt", idx)
			path := filepath.Join(jobDir, name)
			defer os.Remove(path)
			args := []string{"-y"}
			args = append(args, ms.headerArgs()...)
			args = append(args, ms.reconnectArgs()...)
			args = append(args, "-probesize", "2097152", "-analyzeduration", "2000000")
			args = append(args, "-ss", strconv.FormatFloat(w.s, 'f', 2, 64), "-t", strconv.FormatFloat(w.e-w.s, 'f', 2, 64), "-i", ms.videoURL)
			args = append(args, "-vf", fmt.Sprintf("fps=2,scale=256:-2,select='gte(scene,0)',metadata=print:key=lavfi.scene_score:file=%s", name), "-map", "0:v", "-f", "null", "-")
			if _, err := runFFmpegProgressDir(ctx, w.e-w.s, jobDir, args, nil); err != nil {
				return
			}
			b, _ := os.ReadFile(path)
			mu.Lock()
			scores = append(scores, parseSceneScores(string(b), w.s)...)
			mu.Unlock()
		}(i, w)
	}
	wg.Wait()
	cuts := pickSceneCuts(scores, dur)
	if len(cuts) == 0 {
		return segs, nil
	}
	out := make([]segment, 0, len(segs))
	for _, sg := range segs {
		r := refineSegment(sg, energy, cuts, dur)
		r.ThumbAt = sg.ThumbAt
		if r.ThumbAt < r.Start || r.ThumbAt > r.End {
			r.ThumbAt = (r.Start + r.End) / 2
		}
		out = append(out, r)
	}
	// de-overlap after refinement: move the later start to the next
	// natural boundary (scene cut / quiet-run end) instead of truncating
	// it mid-scene to the previous segment's end.
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	var final []segment
	for _, sg := range out {
		if n := len(final); n > 0 && sg.Start < final[n-1].End {
			if nb := nextNaturalBoundary(energy, cuts, final[n-1].End, dur); nb > 0 && nb < sg.End {
				sg.Start = nb
			} else {
				continue
			}
			if sg.End-sg.Start < 8 {
				continue
			}
		}
		final = append(final, sg)
	}
	if len(final) == 0 {
		return segs, cuts
	}
	return final, cuts
}

// ---------- analysis cache ----------
//
// Re-running the same link should not re-analyze: scenes/energy/crop are
// cached per URL (video content at a URL is immutable; live excluded).

type analysisCache struct {
	Dur      float64   `json:"dur"`
	Scenes   []float64 `json:"scenes"`
	Energy   []float64 `json:"energy"`
	Speech   []float64 `json:"speech"`
	CropFrac []float64 `json:"cropFrac,omitempty"`
	HasAudio bool      `json:"hasAudio"`
	TS       int64     `json:"ts"`
}

func analysisCachePath(url string) string {
	sum := sha256.Sum256([]byte(url))
	return filepath.Join(dataDir, "analysis-cache", hex.EncodeToString(sum[:])+".json")
}

func loadAnalysisCache(url string, dur float64) *analysisCache {
	b, err := os.ReadFile(analysisCachePath(url))
	if err != nil {
		return nil
	}
	var c analysisCache
	if json.Unmarshal(b, &c) != nil {
		return nil
	}
	if math.Abs(c.Dur-dur) > 3 || len(c.Energy) < 10 || len(c.Speech) < 10 {
		return nil
	}
	return &c
}

func saveAnalysisCache(url string, c *analysisCache) {
	c.TS = time.Now().Unix()
	b, err := json.Marshal(c)
	if err != nil {
		return
	}
	p := analysisCachePath(url)
	if os.MkdirAll(filepath.Dir(p), 0o755) == nil {
		_ = os.WriteFile(p, b, 0o644)
	}
}

// ---------- story length ----------

// resolveStoryMins: requested>0 is honored (clamped 2–60); 0 = auto by
// duration — a 3-hour movie gets a ~35-minute summary (30–45 range).
func resolveStoryMins(dur float64, requested int) int {
	if requested > 0 {
		if requested < 2 {
			return 2
		}
		if requested > 60 {
			return 60
		}
		return requested
	}
	switch {
	case dur <= 1800:
		return 5
	case dur <= 3600:
		return 8
	case dur <= 5400:
		return 12
	case dur <= 7200:
		return 18
	case dur <= 9000:
		return 25
	case dur <= 12600:
		return 35
	default:
		return 45
	}
}

// ---------- black-bar (letterbox) detection ----------

type cropFrac struct{ W, H, X, Y float64 }

var cropRe = regexp.MustCompile(`crop=(\d+):(\d+):(\d+):(\d+)`)
var dimRe = regexp.MustCompile(`Video:[^\n]*?(\d{2,5})x(\d{2,5})`)

func parseCropDetect(stderr string) (*cropFrac, bool) {
	dm := dimRe.FindStringSubmatch(stderr)
	if dm == nil {
		return nil, false
	}
	iw, _ := strconv.Atoi(dm[1])
	ih, _ := strconv.Atoi(dm[2])
	if iw <= 0 || ih <= 0 {
		return nil, false
	}
	matches := cropRe.FindAllStringSubmatch(stderr, -1)
	if len(matches) == 0 {
		return nil, false
	}
	// use the most frequent crop (content bounds are stable across frames)
	counts := map[string]int{}
	best := ""
	for _, m := range matches {
		k := m[1] + ":" + m[2] + ":" + m[3] + ":" + m[4]
		counts[k]++
		if counts[k] > counts[best] {
			best = k
		}
	}
	parts := strings.Split(best, ":")
	w, _ := strconv.Atoi(parts[0])
	h, _ := strconv.Atoi(parts[1])
	x, _ := strconv.Atoi(parts[2])
	y, _ := strconv.Atoi(parts[3])
	if w <= 0 || h <= 0 {
		return nil, false
	}
	return &cropFrac{W: float64(w) / float64(iw), H: float64(h) / float64(ih), X: float64(x) / float64(iw), Y: float64(y) / float64(ih)}, true
}

// detectContentCrop samples a few points of the video and finds the real
// picture area inside any baked-in black bars, as fractions of the frame.
func detectContentCrop(ctx context.Context, ms *mediaSource, dur float64) *cropFrac {
	points := []float64{0.5}
	if dur >= 60 {
		points = []float64{0.1, 0.3, 0.5, 0.7, 0.9}
	} else if dur >= 20 {
		points = []float64{0.25, 0.5, 0.75}
	}
	var samples []cropFrac
	for _, p := range points {
		t := dur * p
		inArgs, vIdx, _, _ := ms.inputArgs(t, 2.5)
		args := append([]string{"-y"}, inArgs...)
		args = append(args, "-map", fmt.Sprintf("%d:v", vIdx), "-vf", "cropdetect=limit=24:round=2:reset=0", "-f", "null", "-")
		cmd := exec.CommandContext(ctx, ffmpegPath, args...)
		hideWindow(cmd)
		out, _ := cmd.CombinedOutput()
		if cf, ok := parseCropDetect(string(out)); ok {
			samples = append(samples, *cf)
		}
	}
	if len(samples) == 0 {
		return nil
	}
	median := func(get func(cropFrac) float64) float64 {
		vals := make([]float64, len(samples))
		for i, s := range samples {
			vals[i] = get(s)
		}
		sort.Float64s(vals)
		return vals[len(vals)/2]
	}
	cf := &cropFrac{
		W: median(func(c cropFrac) float64 { return c.W }),
		H: median(func(c cropFrac) float64 { return c.H }),
		X: median(func(c cropFrac) float64 { return c.X }),
		Y: median(func(c cropFrac) float64 { return c.Y }),
	}
	if cf.W >= 0.97 && cf.H >= 0.97 {
		return nil // no meaningful bars
	}
	if cf.W < 0.3 || cf.H < 0.3 {
		return nil // implausible — trust the full frame instead
	}
	if cf.X+cf.W > 1 {
		cf.W = 1 - cf.X
	}
	if cf.Y+cf.H > 1 {
		cf.H = 1 - cf.Y
	}
	return cf
}

func (c *cropFrac) filter() string {
	return fmt.Sprintf("crop=w='floor(iw*%.4f/2)*2':h='floor(ih*%.4f/2)*2':x='floor(iw*%.4f/2)*2':y='floor(ih*%.4f/2)*2'", c.W, c.H, c.X, c.Y)
}

// ---------- blocked ranges (ads / intro / credits) ----------

type timeRange struct{ Start, End float64 }

func overlapFrac(ranges []timeRange, start, end float64) float64 {
	if end <= start {
		return 0
	}
	covered := 0.0
	for _, r := range ranges {
		s := math.Max(start, r.Start)
		e := math.Min(end, r.End)
		if e > s {
			covered += e - s
		}
	}
	return covered / (end - start)
}

var ytIDRe = regexp.MustCompile(`(?:youtube\.com/(?:watch\?v=|shorts/|live/|embed/)|youtu\.be/)([A-Za-z0-9_-]{6,20})`)

func youtubeVideoID(url string) string {
	if m := ytIDRe.FindStringSubmatch(url); m != nil {
		return m[1]
	}
	return ""
}

// fetchSponsorRanges asks the community SponsorBlock database for ad /
// intro / outro / self-promo ranges of a YouTube video. Best effort:
// any failure returns nil and heuristics take over.
func fetchSponsorRanges(ctx context.Context, url string) []timeRange {
	id := youtubeVideoID(url)
	if id == "" {
		return nil
	}
	cats := `["sponsor","selfpromo","interaction","intro","outro","preview","music_offtopic"]`
	api := "https://sponsor.ajay.app/api/skipSegments?videoID=" + id + "&categories=" + cats
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, "GET", api, nil)
	if err != nil {
		return nil
	}
	resp, err := nativeHTTPClient().Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil
	}
	var items []struct {
		Segment  [2]float64 `json:"segment"`
		Category string     `json:"category"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&items); err != nil {
		return nil
	}
	var ranges []timeRange
	for _, it := range items {
		if it.Segment[1] > it.Segment[0] {
			ranges = append(ranges, timeRange{it.Segment[0], it.Segment[1]})
		}
	}
	return ranges
}

// edgeSpeechRanges blocks a speech-free intro (title/credits before the
// first real dialogue) and a speech-free outro (end credits).
func edgeSpeechRanges(db, speech []float64, dur float64) []timeRange {
	strong := func(i int) bool {
		return i >= 0 && i < len(db) && i < len(speech) && db[i] > -45 && speech[i] >= db[i]-6
	}
	first := -1
	for i := 0; i+2 < len(db); i++ {
		if strong(i) && strong(i+1) && strong(i+2) {
			first = i
			break
		}
	}
	last := -1
	for i := len(db) - 3; i >= 0; i-- {
		if strong(i) && strong(i+1) && strong(i+2) {
			last = i + 2
			break
		}
	}
	var ranges []timeRange
	if first >= 8 {
		ranges = append(ranges, timeRange{0, float64(first) - 1})
	}
	if last >= 0 && dur-float64(last) >= 8 {
		ranges = append(ranges, timeRange{float64(last) + 1, dur})
	}
	return ranges
}
