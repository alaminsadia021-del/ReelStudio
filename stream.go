package main

// Streaming pipeline: for URL jobs the app no longer downloads the whole
// video first. It fetches stream info with yt-dlp (-j), analyzes a
// low-resolution stream directly (scene cuts + dialogue/speech energy in
// one ffmpeg pass), then renders each chosen segment by seeking into the
// high-quality stream — only the needed seconds are transferred, at full
// quality. Any streaming failure falls back to the classic download path.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ---------- media source ----------

type mediaSource struct {
	file     string // local file (download/upload path)
	videoURL string // stream mode
	audioURL string // stream mode; "" = combined stream
	headers  map[string]string
	hasAudio bool
	dur      float64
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
	return []string{"-reconnect", "1", "-reconnect_streamed", "1", "-reconnect_delay_max", "5"}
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
	args = append(args, seek...)
	args = append(args, "-i", m.videoURL)
	if m.audioURL == "" {
		return args, 0, 0, 1
	}
	args = append(args, m.headerArgs()...)
	args = append(args, m.reconnectArgs()...)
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
		return nil, fmt.Errorf("yt-dlp নেই")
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
// available, else the smallest video + a light audio track.
func (info *streamInfo) analysisFormats() (string, string) {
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
	if len(combined) > 0 {
		sort.Slice(combined, func(i, j int) bool { return combined[i].Height < combined[j].Height })
		best := combined[0]
		for _, f := range combined {
			if f.Height > 0 && f.Height <= 360 {
				best = f
			}
		}
		return best.URL, ""
	}
	if len(videos) == 0 {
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
	v := videos[0]
	for _, f := range videos {
		if f.Height > 0 && f.Height <= 360 {
			v = f
		}
	}
	a := ""
	if len(audios) > 0 {
		sort.Slice(audios, func(i, j int) bool { return audios[i].ABR < audios[j].ABR })
		a = audios[0].URL
		for _, f := range audios {
			if f.ABR > 0 && f.ABR <= 96 {
				a = f.URL
			}
		}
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
	cmd := exec.Command(ffmpegPath, args...)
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
	v, a := info.analysisFormats()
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

func parseSceneMetadata(content string, dur float64) []float64 {
	type scored struct {
		t     float64
		score float64
	}
	var all []scored
	var curT float64
	frameRe := regexp.MustCompile(`pts_time:([0-9.]+)`)
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "frame:") {
			if m := frameRe.FindStringSubmatch(line); m != nil {
				curT, _ = strconv.ParseFloat(m[1], 64)
			}
		} else if strings.HasPrefix(line, "lavfi.scene_score=") {
			if v, err := strconv.ParseFloat(strings.TrimPrefix(line, "lavfi.scene_score="), 64); err == nil {
				all = append(all, scored{curT, v})
			}
		}
	}
	if len(all) == 0 {
		return nil
	}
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

func parseEnergyMetadata(content string, dur float64) []float64 {
	nSecs := int(dur) + 2
	if nSecs < 2 {
		nSecs = 2
	}
	sumLin := make([]float64, nSecs)
	count := make([]int, nSecs)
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
			if sec >= 0 && sec < nSecs {
				sumLin[sec] += math.Pow(10, db/10)
				count[sec]++
			}
		}
	}
	vals := make([]float64, nSecs)
	last := -70.0
	for i := 0; i < nSecs; i++ {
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

// analyzeMedia runs ONE ffmpeg pass producing scene cuts, per-second
// broadband energy and per-second speech-band (300–3400 Hz) energy.
func analyzeMedia(ctx context.Context, ms *mediaSource, dur float64, jobDir string, onProgress func(float64)) ([]float64, []float64, []float64, error) {
	fps := 2
	if dur > 3600 {
		fps = 1
	}
	sceneFile := filepath.Join(jobDir, "an-scenes.txt")
	energyFile := filepath.Join(jobDir, "an-energy.txt")
	speechFile := filepath.Join(jobDir, "an-speech.txt")
	defer os.Remove(sceneFile)
	defer os.Remove(energyFile)
	defer os.Remove(speechFile)

	inArgs, vIdx, aIdx := ms.fullInputArgs()
	var fc strings.Builder
	fmt.Fprintf(&fc, "[%d:v]fps=%d,scale=320:-2,select='gte(scene,0)',metadata=print:key=lavfi.scene_score:file=%s[vout]", vIdx, fps, escFilterPath(sceneFile))
	args := append([]string{"-y"}, inArgs...)
	if ms.hasAudio {
		fmt.Fprintf(&fc, ";[%d:a]asplit=2[ae][as]", aIdx)
		fmt.Fprintf(&fc, ";[ae]aresample=8000,asetnsamples=n=8000,astats=metadata=1:reset=1,ametadata=print:key=lavfi.astats.Overall.RMS_level:file=%s[aout]", escFilterPath(energyFile))
		fmt.Fprintf(&fc, ";[as]aresample=8000,highpass=f=300,lowpass=f=3400,asetnsamples=n=8000,astats=metadata=1:reset=1,ametadata=print:key=lavfi.astats.Overall.RMS_level:file=%s[sout]", escFilterPath(speechFile))
	}
	args = append(args, "-filter_complex", fc.String(), "-map", "[vout]", "-f", "null", "-")
	if ms.hasAudio {
		args = append(args, "-map", "[aout]", "-f", "null", "-", "-map", "[sout]", "-f", "null", "-")
	}
	errText, err := runFFmpegProgress(ctx, dur, args, onProgress)
	if err != nil {
		tail := errText
		if len(tail) > 300 {
			tail = tail[len(tail)-300:]
		}
		return nil, nil, nil, fmt.Errorf("বিশ্লেষণ ব্যর্থ: %s", strings.TrimSpace(tail))
	}
	read := func(p string) string {
		b, _ := os.ReadFile(p)
		return string(b)
	}
	scenes := parseSceneMetadata(read(sceneFile), dur)
	var energy, speech []float64
	if ms.hasAudio {
		energy = parseEnergyMetadata(read(energyFile), dur)
		speech = parseEnergyMetadata(read(speechFile), dur)
	} else {
		energy = make([]float64, int(dur)+2)
		speech = make([]float64, int(dur)+2)
		for i := range energy {
			energy[i] = -40
			speech[i] = -70
		}
	}
	return scenes, energy, speech, nil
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
