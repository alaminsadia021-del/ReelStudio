package main

// গল্প ভিডিও (story video) mode: text / JSON / SRT থেকে সিন বানিয়ে
// কার্টুন চরিত্র + গ্রামবাংলা ব্যাকগ্রাউন্ড + AI ক্যাপশন + ভয়েস সহ
// পূর্ণ ভিডিও রেন্ডার করে। Rendering reuses the existing ffmpeg
// pipeline (dimsFor, detectEncoder, runFFmpegProgress, renderTextPNG).
//
// Voice: built-in Bengali TTS (espeak-ng, voice "bn") with three
// distinct voices — নারী কণ্ঠ, পুরুষ কণ্ঠ, গল্পের কণ্ঠ — or the user's
// own uploaded voice ("ভয়েস আপলোড করুন"). With an uploaded voice the
// scene durations follow the voice: scenes are aligned to the voice's
// speech segments (silence detection) or to SRT timestamps when the
// scenes came from an SRT file, so the video's pacing follows the
// voice instead of fixed 4-5s scenes.
//
// Characters/backgrounds/props are drawn as opaque vector figures
// (solid fills, no alpha layering): at most one character per scene
// and props are placed in non-overlapping rects, so the ghosting /
// overlap seen in the reference screenshots cannot happen here.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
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

	xdraw "golang.org/x/image/draw"
)

// ---------- data ----------

type StoryScene struct {
	Text  string   `json:"text"`
	Sub   string   `json:"sub,omitempty"`
	Dur   float64  `json:"dur,omitempty"`
	Anim  string   `json:"anim,omitempty"`
	Char  string   `json:"char,omitempty"`
	Bg    string   `json:"bg,omitempty"`
	Props []string `json:"props,omitempty"`
	// Voice overrides the video's default voice for THIS line only
	// (tts-female / tts-male / tts-story / …). Empty = use the video
	// default. This is what keeps one character speaking in the same
	// voice through the whole video: the voice is cast per line.
	Voice string  `json:"voice,omitempty"`
	Start float64 `json:"start,omitempty"` // SRT timing (seconds) — used to slice an uploaded voice
	End   float64 `json:"end,omitempty"`
}

// voiceText is what is spoken and captioned for a scene.
func (s StoryScene) voiceText() string {
	if strings.TrimSpace(s.Sub) != "" {
		return strings.TrimSpace(s.Sub)
	}
	return strings.TrimSpace(s.Text)
}

type StoryProject struct {
	ID        string       `json:"id"`
	Title     string       `json:"title"`
	Aspect    string       `json:"aspect"`
	Quality   int          `json:"quality"`
	VoiceMode string       `json:"voiceMode"`
	Scenes    []StoryScene `json:"scenes"`
	UpdatedAt string       `json:"updatedAt"`
}

// ---------- voices ----------

type StoryVoice struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Desc  string `json:"desc"`
	Kind  string `json:"kind"` // tts | upload
	Pitch int    `json:"pitch,omitempty"`
	Speed int    `json:"speed,omitempty"`
}

// Built-in Bengali TTS voices (espeak-ng voice "bn" with different
// pitch/speed — each renders genuinely different audio). Same voice
// ID = same pitch/speed every time, so a character cast to a voice
// always speaks in that same voice through the whole video.
// NOTE (honest): these are clear but robotic — a real human voice
// (uploaded) always sounds best. The UI says so.
var storyVoices = []StoryVoice{
	{ID: "tts-female", Name: "নারী কণ্ঠ", Desc: "মিষ্টি নারী কণ্ঠে গল্প শোনাবে", Kind: "tts", Pitch: 75, Speed: 155},
	{ID: "tts-male", Name: "পুরুষ কণ্ঠ", Desc: "ভারী পুরুষ কণ্ঠে গল্প শোনাবে", Kind: "tts", Pitch: 25, Speed: 145},
	{ID: "tts-story", Name: "গল্পের কণ্ঠ", Desc: "ধীরে ধীরে গল্প বলার কণ্ঠ — দাদির গল্পের মতো", Kind: "tts", Pitch: 50, Speed: 120},
	{ID: "tts-sweet", Name: "মিষ্টি নারী কণ্ঠ", Desc: "হালকা মিষ্টি মেয়েলি কণ্ঠ — বিজ্ঞাপন/প্রোমোর জন্য", Kind: "tts", Pitch: 88, Speed: 168},
	{ID: "tts-deep", Name: "গম্ভীর পুরুষ কণ্ঠ", Desc: "গভীর গম্ভীর পুরুষ কণ্ঠ — ডকুমেন্টারি/ঘোষণার মতো", Kind: "tts", Pitch: 8, Speed: 130},
	{ID: "tts-anchor", Name: "ঘোষক কণ্ঠ", Desc: "পরিষ্কার ঘোষকের কণ্ঠ — প্রেজেন্টার/এক্সপ্লেইনার", Kind: "tts", Pitch: 40, Speed: 152},
	{ID: "tts-child", Name: "শিশু কণ্ঠ", Desc: "উঁচু স্বরে ছোটদের কণ্ঠ — শিশু চরিত্রের জন্য", Kind: "tts", Pitch: 95, Speed: 175},
	{ID: "tts-old", Name: "বৃদ্ধ/দাদু কণ্ঠ", Desc: "ধীর ভারী বয়স্ক কণ্ঠ — দাদু/বৃদ্ধ চরিত্রের জন্য", Kind: "tts", Pitch: 12, Speed: 100},
	{ID: "upload", Name: "ভয়েস আপলোড করুন", Desc: "নিজের ভয়েস/অডিও দিন — ভিডিওর সিন সেই ভয়েসের গতিতে চলবে", Kind: "upload"},
}

// isStoryVoiceID reports whether id is a known built-in TTS voice
// (used to validate a per-line voice cast).
func isStoryVoiceID(id string) bool {
	for _, v := range storyVoices {
		if v.ID == id && v.Kind == "tts" {
			return true
		}
	}
	return false
}

func storyVoiceByID(id string) StoryVoice {
	for _, v := range storyVoices {
		if v.ID == id {
			return v
		}
	}
	return storyVoices[0]
}

func isTTSMode(s string) bool { return strings.HasPrefix(s, "tts-") }

// ---------- TTS engine (espeak-ng, Bengali voice "bn") ----------

var ttsEngineOnce struct {
	path string
	done bool
}

func findTTSEngine() string {
	if ttsEngineOnce.done {
		return ttsEngineOnce.path
	}
	ttsEngineOnce.done = true
	if p := os.Getenv("RS_ESPEAK"); p != "" {
		ttsEngineOnce.path = p
		return p
	}
	cands := []string{
		filepath.Join(exeDir, "espeak-ng.exe"),
		filepath.Join(exeDir, "espeak_ng.exe"), // Windows release binary name
		filepath.Join(exeDir, "espeak-ng"),
		filepath.Join(exeDir, "tools", "espeak-ng.exe"),
		filepath.Join(exeDir, "tools", "espeak_ng.exe"),
		filepath.Join(exeDir, "tools", "espeak-ng"),
	}
	// Android: the app extracts the bundled espeak-ng binary to its
	// files dir (HOME is set to the files dir by the Java shell).
	if home := os.Getenv("HOME"); home != "" {
		cands = append(cands, filepath.Join(home, "espeak-ng"))
	}
	for _, c := range cands {
		if _, err := os.Stat(c); err == nil {
			ttsEngineOnce.path = c
			return c
		}
	}
	if p, err := exec.LookPath("espeak-ng"); err == nil {
		ttsEngineOnce.path = p
		return p
	}
	if p, err := exec.LookPath("espeak"); err == nil {
		ttsEngineOnce.path = p
		return p
	}
	return ""
}

// espeakDataPath finds the espeak-ng-data directory (voices, dictionaries).
// Android: the Java shell extracts the bundled data to the app files dir
// (HOME) and sets RS_ESPEAK_DATA. Windows: the data sits beside the exe.
// Returns "" when no usable data dir exists — then espeak-ng falls back to
// its own compiled-in search, so an invalid path is never forced on it.
func espeakDataPath() string {
	cands := []string{}
	if p := os.Getenv("RS_ESPEAK_DATA"); p != "" {
		cands = append(cands, p)
	}
	if home := os.Getenv("HOME"); home != "" {
		cands = append(cands, filepath.Join(home, "espeak-ng-data"))
	}
	cands = append(cands, filepath.Join(exeDir, "espeak-ng-data"))
	for _, c := range cands {
		if fi, err := os.Stat(c); err == nil && fi.IsDir() {
			// A usable data dir must have the compiled phoneme data AND
			// the voices/ + lang/ subdirectories. (The Windows payload
			// copies the MSI extraction flat, so a dir with phondata
			// but no voices/ subdir must NOT be selected — espeak-ng
			// would then find no voices at all.)
			if _, err := os.Stat(filepath.Join(c, "phondata")); err == nil {
				if _, err := os.Stat(filepath.Join(c, "voices")); err == nil {
					if _, err := os.Stat(filepath.Join(c, "lang")); err == nil {
						return c
					}
				}
			}
		}
	}
	return ""
}

// synthVoice renders text with a TTS voice into a WAV file.
// Returns the spoken duration in seconds.
func synthVoice(ctx context.Context, voice StoryVoice, text, outWav string) (float64, error) {
	eng := findTTSEngine()
	if eng == "" {
		return 0, fmt.Errorf("ভয়েস ইঞ্জিন (espeak-ng) পাওয়া যায়নি — অ্যাপের ফোল্ডারে espeak-ng.exe রাখুন অথবা ভয়েস আপলোড ব্যবহার করুন")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return 0, fmt.Errorf("বলার মতো লেখা নেই")
	}
	// espeak-ng -f needs a real file (stdin "-" is not supported
	// on all builds), so write the text to a temp file.
	tf, err := os.CreateTemp("", "rs-tts-*.txt")
	if err != nil {
		return 0, fmt.Errorf("ভয়েস বানানো যায়নি")
	}
	tfPath := tf.Name()
	_, _ = tf.WriteString(text)
	tf.Close()
	defer os.Remove(tfPath)
	args := []string{"-v", "bn", "-p", strconv.Itoa(voice.Pitch), "-s", strconv.Itoa(voice.Speed), "-w", outWav, "-f", tfPath}
	cmd := exec.CommandContext(ctx, eng, args...)
	if dp := espeakDataPath(); dp != "" {
		cmd.Env = append(os.Environ(), "ESPEAK_DATA_PATH="+dp)
	}
	hideWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// Include the exec error itself, not only stderr: on Android the
		// engine can fail to start at all (permission denied) and then
		// stderr is empty, which used to show a bare "ভয়েস বানানো যায়নি:".
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		log.Printf("synthVoice: engine %s failed: %v (stderr: %q)", eng, err, stderr.String())
		return 0, fmt.Errorf("ভয়েস বানানো যায়নি: %s", msg)
	}
	d, err := wavDuration(outWav)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("ভয়েস ফাইল পড়া যায়নি")
	}
	return d, nil
}

// wavDuration parses a PCM WAV header (RIFF chunks) for its duration.
func wavDuration(path string) (float64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	if len(b) < 44 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return 0, fmt.Errorf("WAV নয়")
	}
	// scan chunks for fmt + data
	pos := 12
	var byteRate uint32
	var dataSize uint32
	for pos+8 <= len(b) {
		id := string(b[pos : pos+4])
		sz := binary.LittleEndian.Uint32(b[pos+4 : pos+8])
		if id == "fmt " && pos+24 <= len(b) {
			byteRate = binary.LittleEndian.Uint32(b[pos+16 : pos+20])
		}
		if id == "data" {
			dataSize = sz
			break
		}
		pos += 8 + int(sz)
		if sz%2 == 1 {
			pos++
		}
	}
	if byteRate == 0 || dataSize == 0 {
		return 0, fmt.Errorf("WAV তথ্য পাওয়া যায়নি")
	}
	return float64(dataSize) / float64(byteRate), nil
}

// probeAudioDuration returns seconds of an audio file via ffprobe
// (falling back to parsing ffmpeg -i output). Bounded: previously
// both probes ran with no timeout and could block a job forever.
func probeAudioDuration(path string) (float64, error) {
	pctx, pcancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer pcancel()
	if p, err := exec.LookPath("ffprobe"); err == nil {
		out, err := exec.CommandContext(pctx, p, "-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0", path).Output()
		if err == nil {
			if d, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64); err == nil && d > 0 {
				return d, nil
			}
		}
	}
	if ffmpegPath != "" {
		out, _ := exec.CommandContext(pctx, ffmpegPath, "-i", path).CombinedOutput()
		if m := regexp.MustCompile(`Duration: (\d+):(\d+):([\d.]+)`).FindSubmatch(out); m != nil {
			h, _ := strconv.ParseFloat(string(m[1]), 64)
			mi, _ := strconv.ParseFloat(string(m[2]), 64)
			s, _ := strconv.ParseFloat(string(m[3]), 64)
			if d := h*3600 + mi*60 + s; d > 0 {
				return d, nil
			}
		}
	}
	// last resort: WAV header
	if d, err := wavDuration(path); err == nil {
		return d, nil
	}
	return 0, fmt.Errorf("অডিওর দৈর্ঘ্য মাপা যায়নি")
}

type speechSeg struct {
	Start, End float64
}

// detectSpeechSegments finds spoken ranges in an audio file with
// ffmpeg silencedetect (pauses split sentences).
func detectSpeechSegments(ctx context.Context, audioPath string) []speechSeg {
	if ffmpegPath == "" {
		return nil
	}
	cmd := exec.CommandContext(ctx, ffmpegPath, "-i", audioPath, "-af", "silencedetect=noise=-35dB:d=0.3", "-f", "null", "-")
	hideWindow(cmd)
	out, _ := cmd.CombinedOutput()
	reStart := regexp.MustCompile(`silence_start: ([\d.]+)`)
	reEnd := regexp.MustCompile(`silence_end: ([\d.]+)`)
	total, _ := probeAudioDuration(audioPath)
	type ev struct {
		t   float64
		end bool
	}
	var evs []ev
	for _, line := range strings.Split(string(out), "\n") {
		if m := reStart.FindStringSubmatch(line); m != nil {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil {
				evs = append(evs, ev{v, false})
			}
		}
		if m := reEnd.FindStringSubmatch(line); m != nil {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil {
				evs = append(evs, ev{v, true})
			}
		}
	}
	if total <= 0 {
		return nil
	}
	// speech = gaps between silences
	var segs []speechSeg
	cur := 0.0
	i := 0
	for i < len(evs) {
		if evs[i].end {
			// silence ended at t → speech resumes
			cur = evs[i].t
			i++
			continue
		}
		// silence starts at t → speech ends
		if evs[i].t > cur+0.2 {
			segs = append(segs, speechSeg{cur, evs[i].t})
		}
		i++
		// skip to matching silence_end
		for i < len(evs) && !evs[i].end {
			i++
		}
		if i < len(evs) {
			cur = evs[i].t
			i++
		}
	}
	if total > cur+0.2 {
		segs = append(segs, speechSeg{cur, total})
	}
	// merge segments separated by tiny gaps (<0.5s)
	var merged []speechSeg
	for _, s := range segs {
		if len(merged) > 0 && s.Start-merged[len(merged)-1].End < 0.5 {
			merged[len(merged)-1].End = s.End
			continue
		}
		merged = append(merged, s)
	}
	// drop slivers
	var out2 []speechSeg
	for _, s := range merged {
		if s.End-s.Start >= 0.4 {
			out2 = append(out2, s)
		}
	}
	return out2
}

// sliceAudio cuts [start, start+dur) from src into a WAV file.
func sliceAudio(ctx context.Context, src string, start, dur float64, dst string) error {
	if start < 0 {
		start = 0
	}
	args := []string{"-y", "-ss", strconv.FormatFloat(start, 'f', 3, 64), "-t", strconv.FormatFloat(dur, 'f', 3, 64), "-i", src, "-c:a", "pcm_s16le", "-ar", "48000", "-ac", "1", dst}
	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	hideWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("অডিও কাটা যায়নি: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

func wordCount(s string) int { return len(strings.Fields(s)) }

// alignedScene is a scene whose duration + narration audio follow a voice.
type alignedScene struct {
	Scene StoryScene
	Audio string // per-scene WAV (TTS or slice of uploaded voice)
	Dur   float64
}

// alignScenesToVoice times scenes to an uploaded voice file.
// SRT timestamps win when every scene carries them; otherwise speech
// segments from silence detection; otherwise proportional by word count.
func alignScenesToVoice(ctx context.Context, scenes []StoryScene, voicePath, tmpDir string) ([]alignedScene, error) {
	_ = os.MkdirAll(tmpDir, 0o755)
	total, err := probeAudioDuration(voicePath)
	if err != nil {
		return nil, err
	}
	if total <= 0 {
		return nil, fmt.Errorf("ভয়েস ফাইলটি খালি")
	}
	allTimed := len(scenes) > 0
	for _, s := range scenes {
		if s.End <= s.Start {
			allTimed = false
		}
	}
	mk := func(i int, sc StoryScene, start, dur float64) (alignedScene, error) {
		if dur < 1.5 {
			dur = 1.5
		}
		dst := filepath.Join(tmpDir, fmt.Sprintf("voice-%02d.wav", i))
		if err := sliceAudio(ctx, voicePath, start, dur, dst); err != nil {
			return alignedScene{}, err
		}
		sc.Dur = dur
		return alignedScene{Scene: sc, Audio: dst, Dur: dur}, nil
	}
	// 1) SRT timestamps
	if allTimed {
		var out []alignedScene
		for i, sc := range scenes {
			d := sc.End - sc.Start
			a, err := mk(i, sc, sc.Start, d+0.3)
			if err != nil {
				return nil, err
			}
			out = append(out, a)
		}
		return out, nil
	}
	// 2) speech segments
	segs := detectSpeechSegments(ctx, voicePath)
	if len(segs) >= len(scenes) && len(scenes) > 0 {
		var out []alignedScene
		for i, sc := range scenes {
			sg := segs[i]
			d := sg.End - sg.Start
			a, err := mk(i, sc, sg.Start, d+0.35)
			if err != nil {
				return nil, err
			}
			out = append(out, a)
		}
		return out, nil
	}
	// 3) proportional split by word count across the whole voice
	totalWords := 0
	for _, sc := range scenes {
		totalWords += wordCount(sc.voiceText())
	}
	if totalWords == 0 {
		totalWords = len(scenes)
	}
	var out []alignedScene
	pos := 0.0
	if len(segs) > 0 {
		pos = segs[0].Start
	}
	span := total - pos
	if span < 1 {
		span = total
		pos = 0
	}
	for i, sc := range scenes {
		w := wordCount(sc.voiceText())
		if w == 0 {
			w = 1
		}
		d := span * float64(w) / float64(totalWords)
		if i == len(scenes)-1 {
			d = total - pos
		}
		a, err := mk(i, sc, pos, d)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
		pos += d
	}
	return out, nil
}

// alignScenesToTTS synthesizes each scene with a TTS voice and stretches
// the scene so the spoken line fits (scene never cuts the voice off).
// alignScenesToTTS synthesizes each scene's spoken line. The voice is
// cast PER LINE: a scene's own Voice wins, otherwise the video's
// default voice is used — so the same character always speaks in the
// same voice through the whole video (no voice drift between scenes).
func alignScenesToTTS(ctx context.Context, voice StoryVoice, scenes []StoryScene, tmpDir string) ([]alignedScene, error) {
	_ = os.MkdirAll(tmpDir, 0o755)
	var out []alignedScene
	for i, sc := range scenes {
		v := voice
		if sc.Voice != "" {
			if sv := storyVoiceByID(sc.Voice); sv.Kind == "tts" {
				v = sv
			}
		}
		wav := filepath.Join(tmpDir, fmt.Sprintf("tts-%02d.wav", i))
		vd, err := synthVoice(ctx, v, sc.voiceText(), wav)
		if err != nil {
			return nil, err
		}
		d := sc.Dur
		if d < vd+0.5 {
			d = vd + 0.5
		}
		sc.Dur = d
		out = append(out, alignedScene{Scene: sc, Audio: wav, Dur: d})
	}
	return out, nil
}

// ---------- text → scenes / JSON / SRT ----------

var validAnims = map[string]bool{"zoom": true, "up": true, "down": true, "left": true, "right": true, "fade": true, "none": true}

func normalizeScene(s StoryScene) StoryScene {
	s.Text = strings.TrimSpace(s.Text)
	if s.Sub == "" {
		s.Sub = s.Text
	} else {
		s.Sub = strings.TrimSpace(s.Sub)
	}
	if !validAnims[s.Anim] {
		s.Anim = "zoom"
	}
	if s.Dur < 2 {
		s.Dur = 4.5
	}
	if s.Dur > 12 {
		s.Dur = 12
	}
	if s.Char == "" {
		s.Char = ""
	}
	if s.Bg == "" {
		s.Bg = ""
	}
	return s
}

func validateScenes(scenes []StoryScene) ([]StoryScene, error) {
	if len(scenes) == 0 {
		return nil, fmt.Errorf("কোনো সিন পাওয়া যায়নি — লেখা, JSON বা SRT দিন")
	}
	if len(scenes) > 60 {
		return nil, fmt.Errorf("একসাথে সর্বোচ্চ ৬০টি সিন বানানো যায় (পেয়েছি %dটি)", len(scenes))
	}
	var out []StoryScene
	for i, s := range scenes {
		s = normalizeScene(s)
		if s.Text == "" {
			return nil, fmt.Errorf("সিন %d-এ কোনো লেখা নেই", i+1)
		}
		if s.Char != "" && charByID(s.Char) == nil {
			return nil, fmt.Errorf("সিন %d-এ চরিত্রটি চেনা যায়নি: %s", i+1, s.Char)
		}
		if s.Bg != "" && bgByID(s.Bg) == nil {
			return nil, fmt.Errorf("সিন %d-এ ব্যাকগ্রাউন্ডটি চেনা যায়নি: %s", i+1, s.Bg)
		}
		for _, p := range s.Props {
			if propByID(p) == nil {
				return nil, fmt.Errorf("সিন %d-এ প্রপটি চেনা যায়নি: %s", i+1, p)
			}
		}
		if s.Voice != "" && !isStoryVoiceID(s.Voice) {
			return nil, fmt.Errorf("সিন %d-এ কণ্ঠটি চেনা যায়নি: %s", i+1, s.Voice)
		}
		out = append(out, s)
	}
	return out, nil
}

// splitStoryText splits a Bengali story into scenes (~4-5s each).
// Sentences are split on । ? ! and newlines, then grouped so each
// scene holds ~10-18 words.
func splitStoryText(text string) []StoryScene {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	var sentences []string
	cur := ""
	flush := func() {
		if t := strings.TrimSpace(cur); t != "" {
			sentences = append(sentences, t)
		}
		cur = ""
	}
	for _, r := range text {
		cur += string(r)
		if r == '।' || r == '?' || r == '!' || r == '\n' {
			flush()
		}
	}
	flush()
	var scenes []StoryScene
	var buf []string
	bufWords := 0
	push := func() {
		if len(buf) == 0 {
			return
		}
		t := strings.Join(buf, " ")
		t = strings.TrimSpace(strings.ReplaceAll(t, "  ", " "))
		w := wordCount(t)
		d := 3.0 + float64(w)*0.12
		if d < 4 {
			d = 4
		}
		if d > 5.5 {
			d = 5.5
		}
		scenes = append(scenes, StoryScene{Text: t, Sub: t, Dur: math.Round(d*2) / 2, Anim: "zoom"})
		buf = nil
		bufWords = 0
	}
	for _, s := range sentences {
		w := wordCount(s)
		if bufWords > 0 && bufWords+w > 18 {
			push()
		}
		buf = append(buf, s)
		bufWords += w
		if bufWords >= 14 {
			push()
		}
	}
	push()
	return scenes
}

// parseStoryJSON parses {"title":"...","scenes":[{"text","sub","dur","anim","char","bg","props"}]}.
func parseStoryJSON(data []byte) (string, []StoryScene, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return "", nil, fmt.Errorf("JSON খালি — আগে JSON লেখা Paste করুন")
	}
	var raw struct {
		Title  string       `json:"title"`
		Scenes []StoryScene `json:"scenes"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		msg := err.Error()
		msg = strings.ReplaceAll(msg, "json: ", "")
		return "", nil, fmt.Errorf("JSON-এ ভুল আছে: %s — নমুনা: {\"title\":\"গল্প\",\"scenes\":[{\"text\":\"এক ছিল রাজা\",\"dur\":4,\"anim\":\"up\"}]}", msg)
	}
	if len(raw.Scenes) == 0 {
		return "", nil, fmt.Errorf("JSON-এ কোনো scenes নেই — \"scenes\":[...] অংশটি দিন")
	}
	scenes, err := validateScenes(raw.Scenes)
	if err != nil {
		return "", nil, err
	}
	return raw.Title, scenes, nil
}

// parseSRT parses SRT subtitle text into scenes (one scene per cue),
// reusing the existing parseSubtitles from features.go.
func parseSRT(text string) ([]StoryScene, error) {
	cues := parseSubtitles(text)
	var scenes []StoryScene
	for _, c := range cues {
		d := c.End - c.Start
		if d < 1.5 {
			d = 1.5
		}
		if d > 12 {
			d = 12
		}
		scenes = append(scenes, StoryScene{Text: c.Text, Sub: c.Text, Dur: d, Anim: "zoom", Start: c.Start, End: c.End})
	}
	if len(scenes) == 0 {
		return nil, fmt.Errorf("SRT থেকে কোনো সিন পাওয়া যায়নি — সময়সহ (00:00:01,000 --> 00:00:05,000) সঠিক SRT দিন")
	}
	return validateScenes(scenes)
}

// voiceOnlyText returns just the spoken lines (one per line) for copy.
func voiceOnlyText(scenes []StoryScene) string {
	var lines []string
	for _, s := range scenes {
		lines = append(lines, s.voiceText())
	}
	return strings.Join(lines, "\n")
}

// ---------- drawing helpers (solid fills only — no alpha layering) ----------

func fillRect(img *image.RGBA, x, y, w, h int, c color.RGBA) {
	if w <= 0 || h <= 0 {
		return
	}
	r := image.Rect(x, y, x+w, y+h).Intersect(img.Bounds())
	if r.Empty() {
		return
	}
	draw.Draw(img, r, &image.Uniform{c}, image.Point{}, draw.Src)
}

func fillEllipse(img *image.RGBA, cx, cy, rx, ry int, c color.RGBA) {
	if rx <= 0 || ry <= 0 {
		return
	}
	b := img.Bounds()
	for yy := cy - ry; yy <= cy+ry; yy++ {
		if yy < b.Min.Y || yy >= b.Max.Y {
			continue
		}
		dy := float64(yy-cy) / float64(ry)
		dx := math.Sqrt(1 - dy*dy)
		x0 := cx - int(dx*float64(rx))
		x1 := cx + int(dx*float64(rx))
		for xx := x0; xx <= x1; xx++ {
			if xx < b.Min.X || xx >= b.Max.X {
				continue
			}
			img.SetRGBA(xx, yy, c)
		}
	}
}

func fillPoly(img *image.RGBA, pts [][2]int, c color.RGBA) {
	if len(pts) < 3 {
		return
	}
	minY, maxY := pts[0][1], pts[0][1]
	for _, p := range pts {
		if p[1] < minY {
			minY = p[1]
		}
		if p[1] > maxY {
			maxY = p[1]
		}
	}
	for y := minY; y <= maxY; y++ {
		var xs []int
		for i := range pts {
			a, b2 := pts[i], pts[(i+1)%len(pts)]
			if (a[1] <= y && b2[1] > y) || (b2[1] <= y && a[1] > y) {
				x := a[0] + (y-a[1])*(b2[0]-a[0])/(b2[1]-a[1])
				xs = append(xs, x)
			}
		}
		sort.Ints(xs)
		for i := 0; i+1 < len(xs); i += 2 {
			fillRect(img, xs[i], y, xs[i+1]-xs[i]+1, 1, c)
		}
	}
}

func thickLine(img *image.RGBA, x0, y0, x1, y1, th int, c color.RGBA) {
	dx := float64(x1 - x0)
	dy := float64(y1 - y0)
	steps := int(math.Max(math.Abs(dx), math.Abs(dy)))
	if steps == 0 {
		steps = 1
	}
	r := th / 2
	for i := 0; i <= steps; i++ {
		x := x0 + int(dx*float64(i)/float64(steps))
		y := y0 + int(dy*float64(i)/float64(steps))
		fillEllipse(img, x, y, r, r, c)
	}
}

func scaleRGBA(src *image.RGBA, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	// Nearest-neighbour: flat cartoon art stays crisp AND every pixel
	// stays fully opaque or fully transparent (bilinear blending would
	// create semi-transparent edge pixels → ghosting).
	xdraw.NearestNeighbor.Scale(dst, dst.Bounds(), src, src.Bounds(), xdraw.Src, nil)
	return dst
}

// ---------- characters ----------

type StoryCharacter struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"` // male, female, child, uniform, elder, royal, other
}

var storyCharacters = []StoryCharacter{
	{ID: "purush", Name: "পুরুষ", Kind: "male"},
	{ID: "nari", Name: "নারী", Kind: "female"},
	{ID: "shishu", Name: "শিশু", Kind: "child"},
	{ID: "shikkhok", Name: "শিক্ষক", Kind: "male"},
	{ID: "chhatro", Name: "ছাত্র", Kind: "child"},
	{ID: "office", Name: "অফিস কর্মী", Kind: "male"},
	{ID: "cartoon", Name: "কার্টুন", Kind: "other"},
	{ID: "stick", Name: "স্টিক ফিগার", Kind: "other"},
	{ID: "doctor", Name: "ডাক্তার", Kind: "male"},
	{ID: "nurse", Name: "নার্স", Kind: "female"},
	{ID: "chef", Name: "শেফ", Kind: "male"},
	{ID: "krishok", Name: "কৃষক", Kind: "male"},
	{ID: "dadi", Name: "দাদি", Kind: "elder"},
	{ID: "dada", Name: "দাদা", Kind: "elder"},
	{ID: "raja", Name: "রাজা", Kind: "royal"},
	{ID: "rani", Name: "রানি", Kind: "royal"},
	{ID: "ma", Name: "মা", Kind: "female"},
	{ID: "baba", Name: "বাবা", Kind: "male"},
	{ID: "bondhu", Name: "বন্ধু", Kind: "male"},
	{ID: "dokandar", Name: "দোকানদার", Kind: "male"},
	{ID: "majhi", Name: "মাঝি", Kind: "male"},
	{ID: "police", Name: "পুলিশ", Kind: "uniform"},
	{ID: "chor", Name: "চোর", Kind: "other"},
	{ID: "student2", Name: "ছাত্রী", Kind: "child"},
}

func charByID(id string) *StoryCharacter {
	for i := range storyCharacters {
		if storyCharacters[i].ID == id {
			return &storyCharacters[i]
		}
	}
	return nil
}

var (
	skinLight = color.RGBA{0xF2, 0xC9, 0x9A, 0xFF}
	skinMid   = color.RGBA{0xD9, 0xA0, 0x6B, 0xFF}
	skinDark  = color.RGBA{0xB0, 0x7D, 0x4F, 0xFF}
	hairBlack = color.RGBA{0x1F, 0x1B, 0x16, 0xFF}
	hairGrey  = color.RGBA{0xC9, 0xC9, 0xC9, 0xFF}
	eyeDark   = color.RGBA{0x1A, 0x1A, 0x1A, 0xFF}
	mouthCol  = color.RGBA{0x8A, 0x3B, 0x2E, 0xFF}
	whiteCol  = color.RGBA{0xFF, 0xFF, 0xFF, 0xFF}
	goldCol   = color.RGBA{0xF5, 0xB8, 0x1E, 0xFF}
	redCol    = color.RGBA{0xC0, 0x39, 0x2B, 0xFF}
	blueCol   = color.RGBA{0x2E, 0x5F, 0xA8, 0xFF}
	greenCol  = color.RGBA{0x2E, 0x7D, 0x32, 0xFF}
)

// drawCharacter renders one character (360x540 canvas) with fully
// opaque shapes. Every figure is drawn on its own canvas — figures
// are never layered over each other, so no ghosting can occur.
func drawCharacter(id string, w, h int) *image.RGBA {
	c := image.NewRGBA(image.Rect(0, 0, 360, 540))
	skin := skinLight
	top := color.RGBA{0x3B, 0x82, 0xF6, 0xFF}
	bottom := color.RGBA{0x2D, 0x2D, 0x3A, 0xFF}
	dress := false
	scale := 1.0
	switch id {
	case "nari", "ma":
		top, bottom = color.RGBA{0xD8, 0x1B, 0x60, 0xFF}, color.RGBA{0xD8, 0x1B, 0x60, 0xFF}
		dress = true
	case "shishu", "chhatro":
		scale = 0.72
		top, bottom = color.RGBA{0xF5, 0x9E, 0x0B, 0xFF}, color.RGBA{0x3B, 0x82, 0xF6, 0xFF}
	case "student2":
		scale = 0.72
		top, bottom = color.RGBA{0xEC, 0x48, 0x99, 0xFF}, color.RGBA{0xEC, 0x48, 0x99, 0xFF}
		dress = true
	case "shikkhok":
		top, bottom = color.RGBA{0xF5, 0xF5, 0xF5, 0xFF}, color.RGBA{0x4A, 0x4A, 0x5A, 0xFF}
	case "office":
		top, bottom = color.RGBA{0x1F, 0x2A, 0x44, 0xFF}, color.RGBA{0x1F, 0x2A, 0x44, 0xFF}
	case "cartoon":
		top, bottom = color.RGBA{0xFF, 0x6B, 0x35, 0xFF}, color.RGBA{0x00, 0xB4, 0xD8, 0xFF}
	case "doctor":
		top, bottom = whiteCol, color.RGBA{0x4A, 0x4A, 0x5A, 0xFF}
	case "nurse":
		top, bottom = whiteCol, whiteCol
		dress = true
	case "chef":
		top, bottom = whiteCol, color.RGBA{0x33, 0x33, 0x33, 0xFF}
	case "krishok":
		skin = skinMid
		top, bottom = color.RGBA{0xF5, 0xF5, 0xDC, 0xFF}, color.RGBA{0xE8, 0xD8, 0xA8, 0xFF}
	case "dadi":
		skin = skinMid
		top, bottom = whiteCol, whiteCol
		dress = true
	case "dada":
		skin = skinMid
		top, bottom = whiteCol, whiteCol
	case "raja":
		top, bottom = redCol, color.RGBA{0x7B, 0x1F, 0xA2, 0xFF}
	case "rani":
		top, bottom = color.RGBA{0xE9, 0x1E, 0x63, 0xFF}, color.RGBA{0xE9, 0x1E, 0x63, 0xFF}
		dress = true
	case "baba":
		top, bottom = color.RGBA{0xE8, 0xD8, 0xB0, 0xFF}, color.RGBA{0xE8, 0xD8, 0xB0, 0xFF}
	case "bondhu":
		top, bottom = color.RGBA{0x10, 0xB9, 0x81, 0xFF}, color.RGBA{0x1F, 0x2A, 0x44, 0xFF}
	case "dokandar":
		top, bottom = color.RGBA{0x8D, 0x6E, 0x63, 0xFF}, color.RGBA{0x5D, 0x40, 0x37, 0xFF}
	case "majhi":
		skin = skinDark
		top, bottom = color.RGBA{0xFF, 0x8F, 0x00, 0xFF}, color.RGBA{0xE8, 0xD8, 0xA8, 0xFF}
	case "police":
		top, bottom = color.RGBA{0x1A, 0x3A, 0x6B, 0xFF}, color.RGBA{0x1A, 0x3A, 0x6B, 0xFF}
	case "chor":
		top, bottom = color.RGBA{0x22, 0x22, 0x22, 0xFF}, color.RGBA{0x22, 0x22, 0x22, 0xFF}
	}
	// stick figure is drawn with thin lines only
	if id == "stick" {
		cx := 180
		fillEllipse(c, cx, 110, 42, 46, skin)
		fillEllipse(c, cx-24, 104, 6, 6, eyeDark)
		fillEllipse(c, cx+24, 104, 6, 6, eyeDark)
		thickLine(c, cx, 160, cx, 330, 10, eyeDark)
		thickLine(c, cx, 200, cx-70, 300, 10, eyeDark)
		thickLine(c, cx, 200, cx+70, 300, 10, eyeDark)
		thickLine(c, cx, 330, cx-55, 500, 10, eyeDark)
		thickLine(c, cx, 330, cx+55, 500, 10, eyeDark)
		return scaleRGBA(c, w, h)
	}
	// (no ground shadow: every shape stays fully opaque, so no
	// semi-transparent layering can ghost over the background)
	// legs / dress bottom
	legY0 := 380
	if dress {
		fillPoly(c, [][2]int{{132, 250}, {228, 250}, {252, 500}, {108, 500}}, bottom)
	} else {
		fillRect(c, 148, legY0, 26, 120, bottom)
		fillRect(c, 186, legY0, 26, 120, bottom)
	}
	// shoes
	fillEllipse(c, 152, 508, 26, 12, eyeDark)
	fillEllipse(c, 208, 508, 26, 12, eyeDark)
	// torso
	if dress {
		fillPoly(c, [][2]int{{132, 250}, {228, 250}, {240, 400}, {120, 400}}, top)
	} else {
		fillRect(c, 126, 240, 108, 150, top)
	}
	// arms
	thickLine(c, 132, 260, 104, 372, 22, top)
	thickLine(c, 228, 260, 256, 372, 22, top)
	fillEllipse(c, 102, 378, 14, 14, skin)
	fillEllipse(c, 258, 378, 14, 14, skin)
	// head
	fillEllipse(c, 180, 158, 58, 64, skin)
	fillEllipse(c, 122, 160, 12, 18, skin)
	fillEllipse(c, 238, 160, 12, 18, skin)
	// eyes + smile
	fillEllipse(c, 158, 152, 6, 8, eyeDark)
	fillEllipse(c, 202, 152, 6, 8, eyeDark)
	fillEllipse(c, 180, 190, 16, 8, mouthCol)
	fillRect(c, 164, 182, 32, 8, skin) // upper half of smile circle hidden → crescent smile
	// hair / headwear
	switch id {
	case "nari", "ma", "student2":
		fillEllipse(c, 180, 108, 60, 34, hairBlack)
		fillRect(c, 118, 100, 16, 130, hairBlack)
		fillRect(c, 226, 100, 16, 130, hairBlack)
		if id == "ma" || id == "nari" {
			fillEllipse(c, 180, 92, 14, 14, redCol) // hair bun pin / bindi accent
			fillEllipse(c, 180, 128, 5, 6, redCol)
		}
	case "dadi":
		fillEllipse(c, 180, 106, 58, 30, hairGrey)
		fillEllipse(c, 180, 78, 20, 18, hairGrey)
	case "dada", "baba":
		fillEllipse(c, 180, 106, 56, 26, hairGrey)
		fillPoly(c, [][2]int{{150, 190}, {210, 190}, {196, 240}, {164, 240}}, hairGrey) // beard
		fillEllipse(c, 180, 192, 14, 6, mouthCol)
	case "shishu":
		fillEllipse(c, 180, 104, 58, 30, hairBlack)
		fillEllipse(c, 180, 84, 22, 16, color.RGBA{0xF5, 0x9E, 0x0B, 0xFF})
	case "chhatro":
		fillEllipse(c, 180, 104, 58, 30, hairBlack)
		fillRect(c, 126, 78, 108, 22, blueCol)
		fillEllipse(c, 180, 78, 56, 14, blueCol)
	case "krishok", "majhi":
		fillEllipse(c, 180, 104, 58, 28, color.RGBA{0xE8, 0x5D, 0x04, 0xFF})
		fillRect(c, 130, 96, 100, 16, color.RGBA{0xE8, 0x5D, 0x04, 0xFF})
	case "chef":
		fillRect(c, 138, 62, 84, 52, whiteCol)
		fillEllipse(c, 180, 62, 44, 20, whiteCol)
	case "nurse":
		fillEllipse(c, 180, 104, 58, 28, hairBlack)
		fillPoly(c, [][2]int{{150, 76}, {210, 76}, {196, 104}, {164, 104}}, whiteCol)
		fillRect(c, 174, 82, 12, 6, redCol)
		fillRect(c, 177, 79, 6, 12, redCol)
	case "raja", "rani":
		fillEllipse(c, 180, 106, 56, 26, hairBlack)
		if id == "rani" {
			fillRect(c, 118, 100, 16, 130, hairBlack)
			fillRect(c, 226, 100, 16, 130, hairBlack)
		}
		fillPoly(c, [][2]int{{140, 96}, {140, 62}, {160, 82}, {180, 52}, {200, 82}, {220, 62}, {220, 96}}, goldCol)
		fillEllipse(c, 180, 52, 7, 7, redCol)
	case "police":
		fillEllipse(c, 180, 104, 58, 28, hairBlack)
		fillRect(c, 126, 80, 108, 20, color.RGBA{0x1A, 0x3A, 0x6B, 0xFF})
		fillEllipse(c, 180, 80, 54, 12, color.RGBA{0x1A, 0x3A, 0x6B, 0xFF})
		fillEllipse(c, 180, 76, 8, 8, goldCol)
	case "chor":
		fillEllipse(c, 180, 104, 58, 28, hairBlack)
		fillRect(c, 128, 142, 104, 22, eyeDark) // mask
		fillEllipse(c, 158, 153, 6, 7, whiteCol)
		fillEllipse(c, 202, 153, 6, 7, whiteCol)
	case "cartoon":
		fillEllipse(c, 180, 104, 62, 32, color.RGBA{0xFF, 0x6B, 0x35, 0xFF})
		fillEllipse(c, 180, 152, 10, 12, eyeDark)
		fillEllipse(c, 202, 152, 10, 12, eyeDark)
		fillEllipse(c, 136, 152, 8, 8, eyeDark)
		fillEllipse(c, 224, 152, 8, 8, eyeDark)
	default:
		fillEllipse(c, 180, 104, 58, 30, hairBlack)
	}
	// extras
	switch id {
	case "shikkhok", "chhatro":
		fillRect(c, 236, 340, 46, 60, color.RGBA{0x8D, 0x6E, 0x63, 0xFF})
		fillRect(c, 240, 344, 38, 52, color.RGBA{0xFF, 0xF8, 0xE1, 0xFF})
		fillRect(c, 250, 356, 18, 3, eyeDark)
		fillRect(c, 250, 366, 18, 3, eyeDark)
		if id == "shikkhok" {
			fillEllipse(c, 158, 152, 12, 12, eyeDark)
			fillEllipse(c, 202, 152, 12, 12, eyeDark)
			fillEllipse(c, 158, 152, 8, 8, skin)
			fillEllipse(c, 202, 152, 8, 8, skin)
			thickLine(c, 170, 152, 190, 152, 4, eyeDark)
		}
	case "office":
		fillPoly(c, [][2]int{{174, 244}, {186, 244}, {192, 300}, {180, 330}, {168, 300}}, redCol)
	case "doctor":
		thickLine(c, 150, 250, 150, 330, 10, eyeDark)
		thickLine(c, 210, 250, 210, 330, 10, eyeDark)
		fillEllipse(c, 180, 340, 14, 14, eyeDark)
		fillEllipse(c, 180, 340, 8, 8, whiteCol)
	case "dadi", "dada":
		thickLine(c, 262, 300, 272, 510, 8, color.RGBA{0x8D, 0x6E, 0x63, 0xFF})
	case "raja":
		thickLine(c, 258, 300, 268, 510, 8, goldCol)
		fillEllipse(c, 268, 296, 14, 14, goldCol)
	case "majhi":
		thickLine(c, 256, 280, 286, 500, 10, color.RGBA{0x8D, 0x6E, 0x63, 0xFF})
		fillPoly(c, [][2]int{{278, 470}, {296, 470}, {300, 510}, {274, 510}}, color.RGBA{0x8D, 0x6E, 0x63, 0xFF})
	case "krishok":
		thickLine(c, 256, 300, 276, 420, 8, color.RGBA{0x8D, 0x6E, 0x63, 0xFF})
		fillEllipse(c, 276, 424, 18, 10, color.RGBA{0xB0, 0xB0, 0xB0, 0xFF})
	case "dokandar":
		fillRect(c, 232, 336, 52, 40, color.RGBA{0xFF, 0xD5, 0x4F, 0xFF})
		fillRect(c, 236, 340, 44, 32, color.RGBA{0xFF, 0xF8, 0xE1, 0xFF})
	case "police":
		fillEllipse(c, 180, 300, 12, 12, goldCol)
	case "chor":
		fillEllipse(c, 258, 380, 26, 30, color.RGBA{0x5D, 0x40, 0x37, 0xFF})
		thickLine(c, 244, 356, 268, 356, 6, color.RGBA{0x5D, 0x40, 0x37, 0xFF})
	case "baba":
		fillEllipse(c, 158, 152, 11, 11, eyeDark)
		fillEllipse(c, 202, 152, 11, 11, eyeDark)
		fillEllipse(c, 158, 152, 7, 7, skin)
		fillEllipse(c, 202, 152, 7, 7, skin)
		thickLine(c, 169, 152, 191, 152, 4, eyeDark)
	}
	if scale < 1 {
		// children render smaller, feet on the same ground line
		out := image.NewRGBA(image.Rect(0, 0, 360, 540))
		sw, sh := int(360*scale), int(540*scale)
		x0 := (360 - sw) / 2
		xdraw.NearestNeighbor.Scale(out, image.Rect(x0, 540-sh, x0+sw, 540), c, c.Bounds(), xdraw.Src, nil)
		return scaleRGBA(out, w, h)
	}
	return scaleRGBA(c, w, h)
}

// ---------- backgrounds ----------

type StoryBackground struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

var storyBackgrounds = []StoryBackground{
	{ID: "uthan", Name: "গ্রামের উঠান"},
	{ID: "dokhan", Name: "চায়ের দোকান"},
	{ID: "kure", Name: "কুঁড়েঘরের ভেতর"},
	{ID: "bon", Name: "বন-পুকুর"},
	{ID: "dhan", Name: "ধানক্ষেত"},
	{ID: "nodi", Name: "নদীর ঘাট"},
	{ID: "rajbari", Name: "রাজবাড়ি"},
	{ID: "raat", Name: "জোছনা রাত"},
}

func bgByID(id string) *StoryBackground {
	for i := range storyBackgrounds {
		if storyBackgrounds[i].ID == id {
			return &storyBackgrounds[i]
		}
	}
	return nil
}

func skyBands(img *image.RGBA, top, mid, bot color.RGBA) {
	W, H := img.Bounds().Dx(), img.Bounds().Dy()
	third := H / 3
	fillRect(img, 0, 0, W, third, top)
	fillRect(img, 0, third, W, third, mid)
	fillRect(img, 0, 2*third, W, H-2*third, bot)
}

func drawCloud(img *image.RGBA, x, y, s int) {
	c := color.RGBA{0xFF, 0xFF, 0xFF, 0xFF}
	fillEllipse(img, x, y, s, s/2, c)
	fillEllipse(img, x+s/2, y-6, s/2, s/2, c)
	fillEllipse(img, x-s/2, y+4, s/2, s/3, c)
}

func drawTree(img *image.RGBA, x, y, s int) {
	fillRect(img, x-s/10, y, s/5, s, color.RGBA{0x6D, 0x4C, 0x41, 0xFF})
	fillEllipse(img, x, y-s/4, s/2, s/2, color.RGBA{0x2E, 0x7D, 0x32, 0xFF})
	fillEllipse(img, x-s/3, y, s/3, s/3, color.RGBA{0x43, 0xA0, 0x47, 0xFF})
	fillEllipse(img, x+s/3, y, s/3, s/3, color.RGBA{0x1B, 0x5E, 0x20, 0xFF})
}

func drawHut(img *image.RGBA, x, y, w, h int) {
	fillRect(img, x, y, w, h*3/4, color.RGBA{0xD7, 0xB8, 0x98, 0xFF})
	fillPoly(img, [][2]int{{x - w/8, y}, {x + w/2, y - h/2}, {x + w + w/8, y}}, color.RGBA{0x8D, 0x6E, 0x63, 0xFF})
	fillRect(img, x+w/3, y+h/3, w/3, h*5/12, color.RGBA{0x5D, 0x40, 0x37, 0xFF})
	fillRect(img, x+w/8, y+h/6, w/5, h/5, color.RGBA{0x4F, 0xC3, 0xF7, 0xFF})
	fillRect(img, x+w*2/3, y+h/6, w/5, h/5, color.RGBA{0x4F, 0xC3, 0xF7, 0xFF})
}

func drawBackground(id string, W, H int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, W, H))
	groundY := H * 68 / 100
	sky := func() {
		skyBands(img, color.RGBA{0x87, 0xCE, 0xEB, 0xFF}, color.RGBA{0xBB, 0xDE, 0xFB, 0xFF}, color.RGBA{0xE1, 0xF5, 0xFE, 0xFF})
		fillEllipse(img, W*82/100, H*10/100, W/14, W/14, color.RGBA{0xFF, 0xEB, 0x3B, 0xFF})
		drawCloud(img, W*18/100, H*9/100, W/16)
		drawCloud(img, W*55/100, H*16/100, W/20)
	}
	ground := func(c color.RGBA) { fillRect(img, 0, groundY, W, H-groundY, c) }
	switch id {
	case "dokhan":
		sky()
		ground(color.RGBA{0xBC, 0xAA, 0x94, 0xFF})
		drawHut(img, W/10, H*38/100, W*28/100, H*26/100)
		// tea stall: counter + cups
		fillRect(img, W*52/100, H*52/100, W*38/100, H*16/100, color.RGBA{0x6D, 0x4C, 0x41, 0xFF})
		fillRect(img, W*50/100, H*50/100, W*42/100, H*3/100, color.RGBA{0xFF, 0x8F, 0x00, 0xFF})
		for i := 0; i < 4; i++ {
			fillRect(img, W*(56+i*8)/100, H*45/100, W*3/100, H*5/100, color.RGBA{0xFF, 0xFF, 0xFF, 0xFF})
		}
		drawTree(img, W*93/100, H*55/100, H/8)
	case "kure":
		skyBands(img, color.RGBA{0x8D, 0x6E, 0x63, 0xFF}, color.RGBA{0xA1, 0x88, 0x7F, 0xFF}, color.RGBA{0xBC, 0xAA, 0x94, 0xFF})
		fillRect(img, 0, H*80/100, W, H*20/100, color.RGBA{0x6D, 0x4C, 0x41, 0xFF})
		// interior wall, window with daylight, hanging lamp
		fillRect(img, W*12/100, H*14/100, W*22/100, H*26/100, color.RGBA{0x4F, 0xC3, 0xF7, 0xFF})
		fillRect(img, W*11/100, H*13/100, W*24/100, H*28/100, color.RGBA{0x5D, 0x40, 0x37, 0xFF})
		fillRect(img, W*12/100, H*14/100, W*22/100, H*26/100, color.RGBA{0x4F, 0xC3, 0xF7, 0xFF})
		fillRect(img, W*22/100, H*14/100, W*2/100, H*26/100, color.RGBA{0x5D, 0x40, 0x37, 0xFF})
		fillRect(img, W*12/100, H*26/100, W*22/100, H*2/100, color.RGBA{0x5D, 0x40, 0x37, 0xFF})
		fillEllipse(img, W*70/100, H*12/100, W/30, W/30, color.RGBA{0xFF, 0xEB, 0x3B, 0xFF})
		thickLine(img, W*70/100, H*4/100, W*70/100, H*9/100, 4, color.RGBA{0x4E, 0x34, 0x2E, 0xFF})
	case "bon":
		sky()
		ground(color.RGBA{0x43, 0x6B, 0x2F, 0xFF})
		drawTree(img, W*12/100, H*45/100, H/5)
		drawTree(img, W*30/100, H*50/100, H/6)
		drawTree(img, W*88/100, H*48/100, H/5)
		// pond
		fillEllipse(img, W*58/100, H*82/100, W*30/100, H*10/100, color.RGBA{0x4F, 0xC3, 0xF7, 0xFF})
		fillEllipse(img, W*58/100, H*82/100, W*24/100, H*7/100, color.RGBA{0x29, 0xB6, 0xF6, 0xFF})
		fillEllipse(img, W*50/100, H*80/100, W*6/100, H*2/100, whiteCol)
		fillEllipse(img, W*66/100, H*84/100, W*5/100, H*2/100, whiteCol)
	case "dhan":
		sky()
		ground(color.RGBA{0x7C, 0xB3, 0x42, 0xFF})
		// paddy rows
		for i := 0; i < 7; i++ {
			y := groundY + (H-groundY)*(i+1)/8
			thickLine(img, 0, y, W, y, 3, color.RGBA{0x55, 0x8B, 0x2F, 0xFF})
			for x := 0; x < W; x += W / 12 {
				thickLine(img, x, y, x-8, y-14, 3, color.RGBA{0x9C, 0xCC, 0x65, 0xFF})
				thickLine(img, x, y, x+8, y-14, 3, color.RGBA{0x9C, 0xCC, 0x65, 0xFF})
			}
		}
		drawTree(img, W*8/100, H*55/100, H/9)
	case "nodi":
		sky()
		fillRect(img, 0, H*55/100, W, H*45/100, color.RGBA{0x29, 0xB6, 0xF6, 0xFF})
		fillRect(img, 0, H*55/100, W, H*3/100, color.RGBA{0xB3, 0xE5, 0xFC, 0xFF})
		// ghat steps
		for i := 0; i < 4; i++ {
			fillRect(img, 0, H*(62+i*6)/100, W*46/100, H*6/100, color.RGBA{0xBC, 0xAA, 0x94, 0xFF})
			fillRect(img, 0, H*(62+i*6)/100, W*46/100, H/100, color.RGBA{0x8D, 0x6E, 0x63, 0xFF})
		}
		// boat
		fillPoly(img, [][2]int{{W * 62 / 100, H * 62 / 100}, {W * 92 / 100, H * 62 / 100}, {W * 86 / 100, H * 70 / 100}, {W * 68 / 100, H * 70 / 100}}, color.RGBA{0x6D, 0x4C, 0x41, 0xFF})
		thickLine(img, W*77/100, H*62/100, W*77/100, H*44/100, 5, color.RGBA{0x4E, 0x34, 0x2E, 0xFF})
		fillPoly(img, [][2]int{{W * 77 / 100, H * 44 / 100}, {W * 77 / 100, H * 60 / 100}, {W * 90 / 100, H * 60 / 100}}, color.RGBA{0xFF, 0xF8, 0xE1, 0xFF})
		drawTree(img, W*12/100, H*50/100, H/9)
	case "rajbari":
		sky()
		ground(color.RGBA{0xA5, 0xD6, 0xA7, 0xFF})
		// palace
		fillRect(img, W*22/100, H*30/100, W*56/100, H*40/100, color.RGBA{0xF5, 0xE6, 0xC8, 0xFF})
		fillRect(img, W*20/100, H*28/100, W*60/100, H*3/100, goldCol)
		fillEllipse(img, W*50/100, H*26/100, W*10/100, H*6/100, color.RGBA{0xE5, 0x39, 0x35, 0xFF})
		fillEllipse(img, W*30/100, H*28/100, W*6/100, H*4/100, color.RGBA{0xE5, 0x39, 0x35, 0xFF})
		fillEllipse(img, W*70/100, H*28/100, W*6/100, H*4/100, color.RGBA{0xE5, 0x39, 0x35, 0xFF})
		thickLine(img, W*50/100, H*20/100, W*50/100, H*14/100, 4, goldCol)
		fillPoly(img, [][2]int{{W * 46 / 100, H * 14 / 100}, {W * 56 / 100, H * 14 / 100}, {W * 50 / 100, H * 11 / 100}}, redCol)
		for i := 0; i < 3; i++ {
			fillRect(img, W*(30+i*16)/100, H*38/100, W*7/100, H*14/100, color.RGBA{0x4E, 0x34, 0x2E, 0xFF})
			fillEllipse(img, W*(33+i*16)/100, H*38/100, W*35/1000, H*3/100, color.RGBA{0x4E, 0x34, 0x2E, 0xFF})
		}
		fillRect(img, W*46/100, H*52/100, W*8/100, H*18/100, color.RGBA{0x6D, 0x4C, 0x41, 0xFF})
	case "raat":
		skyBands(img, color.RGBA{0x0D, 0x1B, 0x3E, 0xFF}, color.RGBA{0x1A, 0x2E, 0x5A, 0xFF}, color.RGBA{0x24, 0x3A, 0x6B, 0xFF})
		fillEllipse(img, W*78/100, H*12/100, W/12, W/12, color.RGBA{0xFF, 0xF9, 0xC4, 0xFF})
		fillEllipse(img, W*75/100, H*10/100, W/14, W/14, color.RGBA{0x1A, 0x2E, 0x5A, 0xFF})
		for i := 0; i < 24; i++ {
			x := (i*97 + 13) % 100
			y := (i*53 + 7) % 45
			fillEllipse(img, W*x/100, H*y/100, 3, 3, whiteCol)
		}
		ground(color.RGBA{0x1B, 0x3A, 0x24, 0xFF})
		drawTree(img, W*10/100, H*55/100, H/7)
		drawTree(img, W*90/100, H*58/100, H/8)
		drawHut(img, W*32/100, H*46/100, W*30/100, H*20/100)
		fillRect(img, W*44/100, H*52/100, W*6/100, H*8/100, color.RGBA{0xFF, 0xD5, 0x4F, 0xFF})
	default: // uthan — village courtyard
		sky()
		ground(color.RGBA{0xC8, 0xA8, 0x78, 0xFF})
		fillEllipse(img, W*50/100, H*84/100, W*34/100, H*7/100, color.RGBA{0xB8, 0x98, 0x68, 0xFF})
		drawHut(img, W*8/100, H*40/100, W*30/100, H*26/100)
		drawHut(img, W*62/100, H*42/100, W*26/100, H*24/100)
		// no tree here: the centered character fills the gap between
		// the huts, and any tree there reads as part of the figure
		// fence
		for x := W * 5 / 100; x < W*95/100; x += W / 18 {
			fillRect(img, x, H*64/100, 5, H*6/100, color.RGBA{0x8D, 0x6E, 0x63, 0xFF})
		}
		thickLine(img, 0, H*66/100, W, H*66/100, 4, color.RGBA{0x8D, 0x6E, 0x63, 0xFF})
	}
	return img
}

// ---------- props ----------

type StoryProp struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

var storyProps = []StoryProp{
	{ID: "khat", Name: "খাট"},
	{ID: "ayna", Name: "আয়না"},
	{ID: "alna", Name: "আলনা"},
	{ID: "jal", Name: "জাল"},
	{ID: "kolos", Name: "কলস"},
	{ID: "hariken", Name: "হারিকেন"},
	{ID: "chula", Name: "চুলা"},
	{ID: "dheki", Name: "ঢেঁকি"},
	{ID: "langol", Name: "লাঙল"},
	{ID: "nouka", Name: "নৌকা"},
	{ID: "gari", Name: "গরুর গাড়ি"},
}

func propByID(id string) *StoryProp {
	for i := range storyProps {
		if storyProps[i].ID == id {
			return &storyProps[i]
		}
	}
	return nil
}

// drawProp renders one prop on a transparent canvas (solid shapes).
// Drawn at a fixed 200px canvas then scaled, so small sizes stay visible.
func drawProp(id string, size int) *image.RGBA {
	c := image.NewRGBA(image.Rect(0, 0, 200, 200))
	u := 2 // unit: 200px canvas / 100
	brown := color.RGBA{0x6D, 0x4C, 0x41, 0xFF}
	wood := color.RGBA{0x8D, 0x6E, 0x63, 0xFF}
	switch id {
	case "khat":
		fillRect(c, 8*u, 55*u, 84*u, 10*u, wood)
		fillRect(c, 8*u, 65*u, 6*u, 25*u, brown)
		fillRect(c, 86*u, 65*u, 6*u, 25*u, brown)
		fillRect(c, 10*u, 45*u, 22*u, 12*u, whiteCol)
		fillRect(c, 34*u, 48*u, 56*u, 9*u, color.RGBA{0xE9, 0x1E, 0x63, 0xFF})
	case "ayna":
		fillEllipse(c, 50*u, 50*u, 30*u, 38*u, goldCol)
		fillEllipse(c, 50*u, 50*u, 24*u, 32*u, color.RGBA{0xB3, 0xE5, 0xFC, 0xFF})
		fillPoly(c, [][2]int{{40 * u, 30 * u}, {52 * u, 28 * u}, {44 * u, 62 * u}, {34 * u, 60 * u}}, whiteCol)
		fillRect(c, 46*u, 88*u, 8*u, 10*u, brown)
	case "alna":
		fillRect(c, 20*u, 30*u, 4*u, 60*u, wood)
		fillRect(c, 76*u, 30*u, 4*u, 60*u, wood)
		fillRect(c, 16*u, 28*u, 68*u, 5*u, wood)
		fillRect(c, 24*u, 33*u, 14*u, 34*u, redCol)
		fillRect(c, 42*u, 33*u, 14*u, 30*u, blueCol)
		fillRect(c, 60*u, 33*u, 14*u, 36*u, greenCol)
	case "jal":
		for i := -3; i <= 3; i++ {
			thickLine(c, 50*u+i*10*u, 12*u, 20*u+i*10*u, 88*u, 3, color.RGBA{0x4E, 0x34, 0x2E, 0xFF})
			thickLine(c, 50*u+i*10*u, 12*u, 80*u+i*10*u, 88*u, 3, color.RGBA{0x4E, 0x34, 0x2E, 0xFF})
		}
		fillEllipse(c, 50*u, 12*u, 8*u, 6*u, brown)
	case "kolos":
		fillEllipse(c, 50*u, 62*u, 26*u, 30*u, color.RGBA{0xBF, 0x5B, 0x21, 0xFF})
		fillRect(c, 42*u, 24*u, 16*u, 16*u, color.RGBA{0xBF, 0x5B, 0x21, 0xFF})
		fillEllipse(c, 50*u, 24*u, 12*u, 5*u, color.RGBA{0x8D, 0x3B, 0x0E, 0xFF})
		fillEllipse(c, 40*u, 52*u, 7*u, 10*u, color.RGBA{0xE8, 0x8A, 0x4A, 0xFF})
	case "hariken":
		fillRect(c, 38*u, 30*u, 24*u, 44*u, color.RGBA{0xFF, 0xD5, 0x4F, 0xFF})
		fillRect(c, 34*u, 74*u, 32*u, 8*u, brown)
		fillRect(c, 34*u, 24*u, 32*u, 6*u, brown)
		fillPoly(c, [][2]int{{50 * u, 36 * u}, {40 * u, 66 * u}, {60 * u, 66 * u}}, color.RGBA{0xFF, 0x6F, 0x00, 0xFF})
		thickLine(c, 38*u, 24*u, 38*u, 12*u, 3, brown)
		thickLine(c, 62*u, 24*u, 62*u, 12*u, 3, brown)
		thickLine(c, 38*u, 12*u, 62*u, 12*u, 3, brown)
	case "chula":
		fillPoly(c, [][2]int{{20 * u, 88 * u}, {80 * u, 88 * u}, {68 * u, 44 * u}, {32 * u, 44 * u}}, color.RGBA{0xA5, 0x6B, 0x4A, 0xFF})
		fillEllipse(c, 50*u, 44*u, 22*u, 8*u, color.RGBA{0x6D, 0x4C, 0x41, 0xFF})
		fillPoly(c, [][2]int{{50 * u, 20 * u}, {40 * u, 44 * u}, {60 * u, 44 * u}}, color.RGBA{0xFF, 0x6F, 0x00, 0xFF})
		fillRect(c, 40*u, 88*u, 20*u, 6*u, brown)
	case "dheki":
		thickLine(c, 12*u, 60*u, 88*u, 42*u, 8, wood)
		fillPoly(c, [][2]int{{60 * u, 48 * u}, {68 * u, 48 * u}, {66 * u, 88 * u}, {62 * u, 88 * u}}, brown)
		fillEllipse(c, 50*u, 66*u, 10*u, 8*u, color.RGBA{0x5D, 0x40, 0x37, 0xFF})
	case "langol":
		thickLine(c, 20*u, 30*u, 80*u, 60*u, 7, wood)
		thickLine(c, 50*u, 45*u, 50*u, 88*u, 7, wood)
		fillPoly(c, [][2]int{{44 * u, 88 * u}, {56 * u, 88 * u}, {62 * u, 70 * u}, {38 * u, 70 * u}}, color.RGBA{0x9E, 0x9E, 0x9E, 0xFF})
	case "nouka":
		fillPoly(c, [][2]int{{10 * u, 58 * u}, {90 * u, 58 * u}, {80 * u, 78 * u}, {20 * u, 78 * u}}, brown)
		thickLine(c, 50*u, 58*u, 50*u, 18*u, 4, brown)
		fillPoly(c, [][2]int{{50 * u, 18 * u}, {50 * u, 56 * u}, {78 * u, 56 * u}}, color.RGBA{0xFF, 0xF8, 0xE1, 0xFF})
	case "gari":
		fillEllipse(c, 26*u, 66*u, 20*u, 20*u, brown)
		fillEllipse(c, 26*u, 66*u, 7*u, 7*u, goldCol)
		fillEllipse(c, 74*u, 66*u, 20*u, 20*u, brown)
		fillEllipse(c, 74*u, 66*u, 7*u, 7*u, goldCol)
		fillRect(c, 20*u, 44*u, 60*u, 12*u, wood)
		fillRect(c, 60*u, 30*u, 30*u, 14*u, color.RGBA{0xD7, 0xCC, 0xC8, 0xFF})
	}
	if size != 200 {
		return scaleRGBA(c, size, size)
	}
	return c
}

// ---------- keyword auto-matching ----------

func matchBackground(text string) string {
	t := text
	for kw, bg := range map[string]string{
		"চায়ের দোকান": "dokhan", "দোকান": "dokhan", "চা": "dokhan",
		"কুঁড়েঘর": "kure", "ঘরের ভেতর": "kure", "ঘরে": "kure",
		"পুকুর": "bon", "বন": "bon", "জঙ্গল": "bon",
		"ধানক্ষেত": "dhan", "ধান": "dhan", "ক্ষেত": "dhan",
		"নদী": "nodi", "ঘাট": "nodi", "নৌকা": "nodi",
		"রাজবাড়ি": "rajbari", "রাজা": "rajbari", "প্রাসাদ": "rajbari", "দরবার": "rajbari",
		"জোছনা": "raat", "চাঁদ": "raat", "রাত": "raat",
		"উঠান": "uthan", "বাড়ি": "uthan", "গ্রাম": "uthan",
	} {
		if strings.Contains(t, kw) {
			return bg
		}
	}
	return "uthan"
}

func matchCharacter(text string) string {
	for kw, ch := range map[string]string{
		"দাদি": "dadi", "দাদা": "dada", "মা": "ma", "বাবা": "baba",
		"রাজা": "raja", "রানি": "rani", "ডাক্তার": "doctor", "নার্স": "nurse",
		"শিক্ষক": "shikkhok", "ছাত্রী": "student2", "ছাত্র": "chhatro",
		"শিশু": "shishu", "পুলিশ": "police", "চোর": "chor", "মাঝি": "majhi",
		"কৃষক": "krishok", "শেফ": "chef", "দোকানদার": "dokandar",
		"বন্ধু": "bondhu", "মেয়ে": "nari", "নারী": "nari", "ছেলে": "shishu",
		"কার্টুন": "cartoon", "অফিস": "office",
	} {
		if strings.Contains(text, kw) {
			return ch
		}
	}
	return ""
}

func matchProps(text string) []string {
	var out []string
	for kw, p := range map[string]string{
		"আয়না": "ayna", "খাট": "khat", "আলনা": "alna", "জাল": "jal",
		"কলস": "kolos", "হারিকেন": "hariken", "চুলা": "chula",
		"ঢেঁকি": "dheki", "লাঙল": "langol", "নৌকা": "nouka",
		"গরুর গাড়ি": "gari", "গাড়ি": "gari",
	} {
		if strings.Contains(text, kw) {
			out = append(out, p)
		}
	}
	if len(out) > 2 {
		out = out[:2]
	}
	return out
}

// autoFillScene fills empty char/bg/props from the scene text.
func autoFillScene(s StoryScene, fallbackChar string) StoryScene {
	if s.Bg == "" {
		s.Bg = matchBackground(s.Text)
	}
	if s.Char == "" {
		if c := matchCharacter(s.Text); c != "" {
			s.Char = c
		} else {
			s.Char = fallbackChar
		}
	}
	if len(s.Props) == 0 {
		s.Props = matchProps(s.Text)
	}
	return s
}

// ---------- templates ----------

type StoryTemplate struct {
	ID       string       `json:"id"`
	Category string       `json:"category"`
	Title    string       `json:"title"`
	Desc     string       `json:"desc"`
	Scenes   []StoryScene `json:"scenes"`
}

func storyTemplates() []StoryTemplate {
	mk := func(text, char, bg string, props []string) StoryScene {
		return StoryScene{Text: text, Sub: text, Dur: 4.5, Anim: "zoom", Char: char, Bg: bg, Props: props}
	}
	return []StoryTemplate{
		{ID: "tpl-cartoon-cat", Category: "কার্টুন গল্প", Title: "বিড়াল আর ইঁদুর", Desc: "চালাক ইঁদুর আর বিড়ালের মজার গল্প",
			Scenes: []StoryScene{
				mk("এক ছিল এক চালাক ইঁদুর, সে থাকত গ্রামের এক পুরনো বাড়িতে।", "cartoon", "uthan", nil),
				mk("বাড়িতে একটা বড় বিড়াল থাকত, সে সারাদিন ইঁদুরটাকে ধরতে চাইত।", "cartoon", "kure", nil),
				mk("ইঁদুরটা একদিন বিড়ালের জন্য পনিরের ফাঁদ পাতল।", "shishu", "uthan", []string{"khat"}),
				mk("বিড়াল ফাঁদে পড়ে গেল, আর ইঁদুর হেসে বলল — বুদ্ধি থাকলে শক্তির দরকার হয় না।", "cartoon", "dhan", nil),
			}},
		{ID: "tpl-village-farmer", Category: "গ্রামের গল্প", Title: "ধানক্ষেতের কৃষক", Desc: "ভোরের ধানক্ষেতে কৃষকের একদিন",
			Scenes: []StoryScene{
				mk("ভোর হতেই কৃষক রহিম লাঙল কাঁধে ধানক্ষেতের দিকে রওনা দিল।", "krishok", "dhan", []string{"langol"}),
				mk("সোনালি ধানের শীষে হাওয়া দুলছে, পাখিরা গান গাইছে।", "krishok", "dhan", nil),
				mk("দুপুরে স্ত্রী কলসে করে ঠান্ডা পানি নিয়ে এলো।", "nari", "dhan", []string{"kolos"}),
				mk("সন্ধ্যায় ফসল ঘরে তুলে রহিম বলল — মাটিই আমাদের আসল সম্পদ।", "krishok", "uthan", nil),
			}},
		{ID: "tpl-video-majhi", Category: "গল্প ভিডিও", Title: "নদীর ঘাটের মাঝি", Desc: "ভোরের নদীতে মাঝির নৌকা",
			Scenes: []StoryScene{
				mk("ভোরের কুয়াশায় নদীর ঘাটে মাঝি করিম নৌকা বাইতে শুরু করল।", "majhi", "nodi", []string{"nouka"}),
				mk("নদীর জলে সূর্যের আলো ঝিলমিল করছে, মাছেরা লাফাচ্ছে।", "majhi", "nodi", nil),
				mk("ঘাটে দাঁড়িয়ে এক বৃদ্ধ বলল — নদী আমাদের জীবন, নদীই আমাদের গল্প।", "dada", "nodi", []string{"jal"}),
			}},
		{ID: "tpl-motion-shop", Category: "মোশন টিম", Title: "চায়ের দোকানের সকাল", Desc: "গ্রামের চায়ের দোকানে সকালের আড্ডা",
			Scenes: []StoryScene{
				mk("সকাল হতেই চায়ের দোকানে ভিড় জমে গেল।", "dokandar", "dokhan", nil),
				mk("দোকানদার গরম চা বানিয়ে সবাইকে দিল।", "dokandar", "dokhan", []string{"chula"}),
				mk("চায়ের কাপে আড্ডা জমে উঠল — গল্প, হাসি আর গ্রামের খবর।", "bondhu", "dokhan", nil),
			}},
		{ID: "tpl-replica-raja", Category: "রেপ্লিকা", Title: "রাজার দরবার", Desc: "ন্যায়পরায়ণ রাজার গল্প",
			Scenes: []StoryScene{
				mk("এক ছিল এক ন্যায়পরায়ণ রাজা, তার দরবারে সবাই ন্যায় পেত।", "raja", "rajbari", nil),
				mk("একদিন এক কৃষক এসে বলল — মহারাজ, আমার জমি কে ছিনিয়ে নিয়েছে।", "krishok", "rajbari", []string{"langol"}),
				mk("রাজা তদন্ত করে কৃষকের জমি ফিরিয়ে দিলেন।", "raja", "rajbari", nil),
				mk("সবাই বলল — ন্যায় থাকলে রাজ্য শান্তিতে থাকে।", "rani", "rajbari", nil),
			}},
		{ID: "tpl-vector-moon", Category: "ভেক্টর গল্প", Title: "চাঁদনী রাতের গল্প", Desc: "জোছনা রাতে বনের পুকুরপাড়ে",
			Scenes: []StoryScene{
				mk("জোছনা রাতে বনের পুকুরের জলে চাঁদের আলো পড়েছে।", "shishu", "raat", nil),
				mk("পুকুরপাড়ে বসে দাদি গল্প বলছে — এক ছিল রাজকন্যা।", "dadi", "bon", []string{"hariken"}),
				mk("তারার আলোয় সবাই মন্ত্রমুগ্ধ হয়ে শুনছে।", "dadi", "raat", nil),
			}},
	}
}

// sampleStoryDadirKol is the built-in full sample story.
func sampleStoryDadirKol() StoryTemplate {
	mk := func(text, bg string, props []string) StoryScene {
		return StoryScene{Text: text, Sub: text, Dur: 4.5, Anim: "zoom", Char: "dadi", Bg: bg, Props: props}
	}
	return StoryTemplate{
		ID: "sample-dadir-kol", Category: "নমুনা রূপকথা", Title: "দাদির কোল", Desc: "দাদির কোলে শোনা গ্রামের রূপকথা — পুরো নমুনা গল্প",
		Scenes: []StoryScene{
			mk("অনেক দিন আগের কথা, এক ছোট্ট গ্রামে থাকতেন এক দাদি, তাঁর কোলে ঘুমাতো ছোট্ট নাতি।", "uthan", []string{"khat"}),
			mk("প্রতি সন্ধ্যায় দাদি হারিকেন জ্বালিয়ে গল্প বলতেন — রাজা, রানি আর জাদুর বনের গল্প।", "kure", []string{"hariken"}),
			mk("একদিন নাতি জিজ্ঞেস করল — দাদি, আয়নার ভেতরে কে থাকে?", "kure", []string{"ayna"}),
			mk("দাদি হেসে বললেন — আয়নার ভেতরে থাকে তোমার নিজেরই ছায়া, যে তোমাকে সবসময় দেখে।", "kure", []string{"ayna"}),
			mk("পরদিন সকালে নাতি ধানক্ষেতে গিয়ে দেখল সোনালি ধান হাওয়ায় দুলছে।", "dhan", []string{"langol"}),
			mk("নদীর ঘাটে মাঝি বলল — নদী পার হতে হলে সাহস লাগে, ভয় নয়।", "nodi", []string{"nouka"}),
			mk("সন্ধ্যায় চাঁদের আলোয় দাদি বললেন — গল্প শুনে যে শেখে, সে-ই আসল বুদ্ধিমান।", "raat", []string{"hariken"}),
			mk("আর সেই থেকে নাতি প্রতিদিন নতুন গল্প শুনত, আর দাদির কোলে ঘুমিয়ে পড়ত।", "uthan", []string{"khat"}),
		},
	}
}

// ---------- frame composition ----------

// composeStoryFrame draws one scene: background + props + one character
// (+ optional caption). The character rect and prop rects are disjoint
// by construction, so figures can never overlap or ghost.
func composeStoryFrame(sc StoryScene, W, H int, withCaption bool, tmpDir string) *image.RGBA {
	img := drawBackground(sc.Bg, W, H)
	// character rect: height 46% of H, centered horizontally. Props sit
	// at the two bottom corners; with the character centered and the
	// prop size capped, the rects are disjoint by construction.
	charH := H * 46 / 100
	charW := charH * 360 / 540
	charX := W/2 - charW/2
	charY := H*80/100 - charH
	charRect := image.Rect(charX, charY, charX+charW, charY+charH)
	if sc.Char != "" {
		ch := drawCharacter(sc.Char, charW, charH)
		draw.Draw(img, charRect, ch, image.Point{}, draw.Over)
	}
	// props: bottom-left and bottom-right corners, skipped on overlap
	propSize := W * 18 / 100
	if propSize > H*22/100 {
		propSize = H * 22 / 100
	}
	slots := []image.Rectangle{
		image.Rect(W*2/100, H*78/100-propSize, W*2/100+propSize, H*78/100),
		image.Rect(W*96/100-propSize, H*78/100-propSize, W*96/100, H*78/100),
	}
	for i, p := range sc.Props {
		if i >= len(slots) {
			break
		}
		r := slots[i]
		if r.Overlaps(charRect) {
			continue
		}
		pp := drawProp(p, propSize)
		draw.Draw(img, r, pp, image.Point{}, draw.Over)
	}
	if withCaption {
		fs := W / 16
		if fs < 26 {
			fs = 26
		}
		if fs > 60 {
			fs = 60
		}
		// Shrink the caption font until the whole line fits in 4 lines —
		// never cut words off mid-sentence.
		fs = captionFontSize(sc.voiceText(), fs, W-70, 4)
		pngPath := filepath.Join(tmpDir, "cap-preview.png")
		if cw, ch, ok := renderTextPNG(sc.voiceText(), fs, W-70, pngPath); ok {
			if f, err := os.Open(pngPath); err == nil {
				if capImg, err := png.Decode(f); err == nil {
					x := (W - cw) / 2
					y := H - ch - 24
					draw.Draw(img, image.Rect(x, y, x+cw, y+ch), capImg, image.Point{}, draw.Over)
				}
				f.Close()
			}
		}
	}
	return img
}

func pngBytes(img *image.RGBA) []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

// ---------- rendering ----------

func zoompanFilter(anim string, W, H int, dur float64) string {
	tf := int(dur * 30)
	if tf < 1 {
		tf = 1
	}
	switch anim {
	case "zoom":
		return fmt.Sprintf("zoompan=z='min(1+0.12*on/%d,1.12)':x='iw/2-(iw/zoom/2)':y='ih/2-(ih/zoom/2)':d=1:s=%dx%d:fps=30,format=yuv420p", tf, W, H)
	case "up":
		return fmt.Sprintf("zoompan=z=1.08:x='iw/2-(iw/zoom/2)':y='(ih-ih/zoom)*(1-on/%d)':d=1:s=%dx%d:fps=30,format=yuv420p", tf, W, H)
	case "down":
		return fmt.Sprintf("zoompan=z=1.08:x='iw/2-(iw/zoom/2)':y='(ih-ih/zoom)*(on/%d)':d=1:s=%dx%d:fps=30,format=yuv420p", tf, W, H)
	case "left":
		return fmt.Sprintf("zoompan=z=1.08:x='(iw-iw/zoom)*(1-on/%d)':y='ih/2-(ih/zoom/2)':d=1:s=%dx%d:fps=30,format=yuv420p", tf, W, H)
	case "right":
		return fmt.Sprintf("zoompan=z=1.08:x='(iw-iw/zoom)*(on/%d)':y='ih/2-(ih/zoom/2)':d=1:s=%dx%d:fps=30,format=yuv420p", tf, W, H)
	case "fade":
		return fmt.Sprintf("scale=%d:%d,fps=30,fade=t=in:st=0:d=0.4,fade=t=out:st=%.2f:d=0.4,format=yuv420p", W, H, math.Max(0.4, dur-0.4))
	default:
		return fmt.Sprintf("scale=%d:%d,fps=30,format=yuv420p", W, H)
	}
}

// renderStoryScene renders one scene to an mp4 segment with its
// narration audio (TTS wav or a slice of the uploaded voice).
func renderStoryScene(ctx context.Context, job *Job, asc alignedScene, tmpDir, segPath string, onProgress func(float64)) error {
	_ = os.MkdirAll(tmpDir, 0o755)
	W, H := dimsFor(job.Aspect, job.Quality)
	dur := asc.Dur
	framePath := filepath.Join(tmpDir, "frame.png")
	frame := composeStoryFrame(asc.Scene, W, H, false, tmpDir)
	if f, err := os.Create(framePath); err == nil {
		_ = png.Encode(f, frame)
		f.Close()
	} else {
		return fmt.Errorf("ফ্রেম বানানো যায়নি")
	}
	fs := W / 16
	if fs < 26 {
		fs = 26
	}
	if fs > 60 {
		fs = 60
	}
	fs = captionFontSize(asc.Scene.voiceText(), fs, W-70, 4)
	capPath := filepath.Join(tmpDir, "cap.png")
	capOK := false
	if cw, ch, ok := renderTextPNG(asc.Scene.voiceText(), fs, W-70, capPath); ok && cw > 0 && ch > 0 {
		capOK = true
	}
	durS := strconv.FormatFloat(dur, 'f', 2, 64)
	args := []string{"-y", "-loop", "1", "-t", durS, "-i", framePath}
	if capOK {
		args = append(args, "-loop", "1", "-t", durS, "-i", capPath)
	}
	audioIdx := 1
	if capOK {
		audioIdx = 2
	}
	if asc.Audio != "" {
		if _, err := os.Stat(asc.Audio); err == nil {
			args = append(args, "-i", asc.Audio)
		}
	}
	if asc.Audio == "" {
		args = append(args, "-f", "lavfi", "-t", durS, "-i", "anullsrc=channel_layout=stereo:sample_rate=48000")
	}
	vf := fmt.Sprintf("[0:v]%s[v0]", zoompanFilter(asc.Scene.Anim, W, H, dur))
	cur := "v0"
	if capOK {
		vf += fmt.Sprintf(";[v0][1:v]overlay=(W-w)/2:H-h-40[v1]")
		cur = "v1"
	}
	vf += fmt.Sprintf(";[%d:a]aresample=48000,apad=whole_dur=%s,atrim=0:%s[aout]", audioIdx, durS, durS)
	args = append(args, "-filter_complex", vf, "-map", "["+cur+"]", "-map", "[aout]")
	crf := 22
	if job.Quality <= 480 {
		crf = 25
	} else if job.Quality >= 1080 {
		crf = 20
	}
	args = append(args, detectEncoder().args(crf, "superfast", "0")...)
	args = append(args, "-c:a", "aac", "-b:a", "160k", "-ar", "48000", "-t", durS, segPath)
	renderSem <- struct{}{}
	_, err := runFFmpegProgress(ctx, dur, args, onProgress)
	<-renderSem
	if err != nil {
		return fmt.Errorf("সিন রেন্ডার ব্যর্থ: %v", err)
	}
	return nil
}

// renderStoryVideo renders all aligned scenes and joins them.
func renderStoryVideo(ctx context.Context, job *Job, aligned []alignedScene, tmpDir, outDir string, onProgress func(float64)) (Output, error) {
	_ = os.MkdirAll(tmpDir, 0o755)
	workers := 4
	if job.Eco {
		workers = 1
	}
	// Phones are weak: cap parallel renders on ≤4 CPUs so the app
	// stays responsive (same reason as the analysis cap).
	if runtime.NumCPU() <= 4 && workers > 2 {
		workers = 2
	}
	sem := make(chan struct{}, workers)
	errs := make([]error, len(aligned))
	done := 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i, asc := range aligned {
		wg.Add(1)
		go func(i int, asc alignedScene) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			segPath := filepath.Join(tmpDir, fmt.Sprintf("seg-%03d.mp4", i))
			errs[i] = renderStoryScene(ctx, job, asc, filepath.Join(tmpDir, fmt.Sprintf("sc-%02d", i)), segPath, nil)
			mu.Lock()
			done++
			if onProgress != nil {
				onProgress(float64(done) / float64(len(aligned)) * 90)
			}
			mu.Unlock()
		}(i, asc)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			return Output{}, fmt.Errorf("সিন %d রেন্ডার ব্যর্থ: %w", i+1, e)
		}
	}
	return joinStorySegments(ctx, aligned, tmpDir, outDir, "story-video", fmt.Sprintf("গল্প ভিডিও (%dটি সিন)", len(aligned)), onProgress)
}

// joinStorySegments concatenates rendered scene segments into the
// final video (shared by the 2D-animation and motion-graphics modes).
func joinStorySegments(ctx context.Context, aligned []alignedScene, tmpDir, outDir, base, label string, onProgress func(float64)) (Output, error) {
	var listLines []string
	totalDur := 0.0
	for i, asc := range aligned {
		segPath := filepath.Join(tmpDir, fmt.Sprintf("seg-%03d.mp4", i))
		abs, _ := filepath.Abs(segPath)
		listLines = append(listLines, fmt.Sprintf("file '%s'", strings.ReplaceAll(abs, "'", "'\\''")))
		totalDur += asc.Dur
	}
	listFile := filepath.Join(tmpDir, "concat.txt")
	_ = os.WriteFile(listFile, []byte(strings.Join(listLines, "\n")), 0o644)
	outPath := filepath.Join(outDir, base+".mp4")
	thumbPath := filepath.Join(outDir, base+".jpg")
	joined := false
	if _, err := runFFmpegProgress(ctx, totalDur, []string{"-y", "-f", "concat", "-safe", "0", "-i", listFile, "-c", "copy", "-movflags", "+faststart", outPath}, func(p float64) {
		if onProgress != nil {
			onProgress(90 + p*0.1)
		}
	}); err == nil {
		joined = true
	}
	if !joined {
		joinArgs := []string{"-y", "-f", "concat", "-safe", "0", "-i", listFile}
		joinArgs = append(joinArgs, detectEncoder().args(20, "superfast", "0")...)
		joinArgs = append(joinArgs, "-c:a", "aac", "-movflags", "+faststart", outPath)
		if _, err := runFFmpegProgress(ctx, totalDur, joinArgs, nil); err != nil {
			return Output{}, fmt.Errorf("ভিডিও জোড়া লাগানো যায়নি: %v", err)
		}
	}
	makeThumbAt(outPath, thumbPath, totalDur*0.3)
	return Output{
		File: outPath, Thumb: thumbPath, Start: 0, End: totalDur, Score: 1,
		Label: label,
	}, nil
}

// processStoryVideoJob runs a storyvideo job in the worker (called from
// processJob before any download/analysis — story videos need no source).
func processStoryVideoJob(ctx context.Context, job Job, jobDir string, fail func(string), cancelled func() bool) {
	tmpDir := filepath.Join(jobDir, "storytmp")
	_ = os.MkdirAll(tmpDir, 0o755)
	scenes, err := validateScenes(job.StoryScenes)
	if err != nil {
		fail(err.Error())
		return
	}
	// Motion graphics needs no cartoon characters/backgrounds — skip
	// the 2D auto-fill for it (its frames are text + shapes).
	isMotion := job.StoryStyle == "motion"
	if !isMotion {
		// auto-fill missing char/bg/props from text (alternate default chars)
		fallback := "purush"
		for i := range scenes {
			if i%2 == 1 {
				fallback = "nari"
			} else {
				fallback = "purush"
			}
			scenes[i] = autoFillScene(scenes[i], fallback)
		}
	}
	if job.Title == "" {
		if isMotion {
			job.Title = "মোশন গ্রাফিক্স ভিডিও"
		} else {
			job.Title = "গল্প ভিডিও"
		}
	}
	// output dir (same rules as normal jobs)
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
		outDir = filepath.Join(outputRoot, strconv.Itoa(job.ID))
		_ = os.MkdirAll(outDir, 0o755)
	}
	storeMu.Lock()
	if jj := findJob(job.ID); jj != nil {
		jj.OutputDir = outDir
		saveStoreLocked()
	}
	storeMu.Unlock()

	setJobProgress(job.ID, "rendering", "ভয়েস তৈরি হচ্ছে…", 5)
	voiceMode := job.StoryVoice
	if voiceMode == "" {
		voiceMode = "tts-female"
	}
	var aligned []alignedScene
	if voiceMode == "upload" {
		voicePath := filepath.Join(jobDir, "voice"+job.StoryVoiceExt)
		if _, err := os.Stat(voicePath); err != nil {
			fail("আপলোড করা ভয়েস ফাইলটি পাওয়া যায়নি — আবার আপলোড করুন")
			return
		}
		aligned, err = alignScenesToVoice(ctx, scenes, voicePath, tmpDir)
		if err != nil {
			fail("ভয়েস মেলানো যায়নি: " + err.Error())
			return
		}
	} else {
		voice := storyVoiceByID(voiceMode)
		aligned, err = alignScenesToTTS(ctx, voice, scenes, tmpDir)
		if err != nil {
			fail(err.Error())
			return
		}
	}
	if cancelled() {
		return
	}
	totalDur := 0.0
	for _, a := range aligned {
		totalDur += a.Dur
	}
	kindLabel := "গল্প ভিডিও"
	if isMotion {
		kindLabel = "মোশন গ্রাফিক্স ভিডিও"
	}
	setJobProgress(job.ID, "rendering", fmt.Sprintf("%s বানানো হচ্ছে (%dটি সিন)…", kindLabel, len(aligned)), 15)
	var out Output
	var rerr error
	if isMotion {
		out, rerr = renderMotionVideo(ctx, &job, aligned, tmpDir, outDir, func(p float64) {
			setJobProgress(job.ID, "rendering", "মোশন গ্রাফিক্স রেন্ডার হচ্ছে…", 15+p*0.83)
		})
	} else {
		out, rerr = renderStoryVideo(ctx, &job, aligned, tmpDir, outDir, func(p float64) {
			setJobProgress(job.ID, "rendering", "গল্প ভিডিও রেন্ডার হচ্ছে…", 15+p*0.83)
		})
	}
	err = rerr
	if err != nil {
		if cancelled() {
			return
		}
		fail("রেন্ডার ব্যর্থ: " + err.Error())
		return
	}
	if cancelled() {
		return
	}
	storeMu.Lock()
	j := findJob(job.ID)
	if j != nil && j.Status != "cancelled" {
		j.Outputs = []Output{out}
		j.Status = "done"
		j.Stage = "সম্পন্ন"
		j.Progress = 100
		j.Duration = totalDur
		j.FinishedAt = time.Now().Format("2006-01-02 15:04")
		notifyLocked(j.UserID, "done", fmt.Sprintf("%s তৈরি! %s (%dটি সিন)", kindLabel, job.Title, len(aligned)))
		saveStoreLocked()
	}
	storeMu.Unlock()
}

// ---------- projects (resume last project) ----------

func storyProjectDir() string {
	d := filepath.Join(dataDir, "storyprojects")
	_ = os.MkdirAll(d, 0o755)
	return d
}

func saveStoryProject(p StoryProject) error {
	if p.ID == "" {
		p.ID = fmt.Sprintf("sp-%d", time.Now().UnixNano())
	}
	p.UpdatedAt = time.Now().Format("2006-01-02 15:04")
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(storyProjectDir(), p.ID+".json"), b, 0o644)
}

func listStoryProjects() []StoryProject {
	ents, _ := os.ReadDir(storyProjectDir())
	var out []StoryProject
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(storyProjectDir(), e.Name()))
		if err != nil {
			continue
		}
		var p StoryProject
		if json.Unmarshal(b, &p) == nil {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	return out
}

// ---------- handlers ----------

func handleStoryMeta(w http.ResponseWriter, r *http.Request) {
	eng := findTTSEngine()
	hint := ""
	if eng == "" {
		hint = "ভয়েস ইঞ্জিন (espeak-ng) পাওয়া যায়নি — বিল্ট-ইন কণ্ঠের জন্য অ্যাপের ফোল্ডারে espeak-ng.exe রাখুন, অথবা নিজের ভয়েস আপলোড করুন"
	}
	templates := storyTemplates()
	templates = append(templates, sampleStoryDadirKol())
	writeJSON(w, 200, map[string]any{
		"characters":      storyCharacters,
		"backgrounds":     storyBackgrounds,
		"props":           storyProps,
		"voices":          storyVoices,
		"templates":       templates,
		"motionTemplates": motionTemplates,
		"voiceEngine":     map[string]any{"available": eng != "", "hint": hint},
	})
}

// handleStoryAsset serves character / background / prop preview PNGs.
func handleStoryAsset(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	id := r.URL.Query().Get("id")
	wPx, _ := strconv.Atoi(r.URL.Query().Get("w"))
	if wPx <= 0 || wPx > 720 {
		wPx = 360
	}
	var img *image.RGBA
	switch kind {
	case "char":
		if charByID(id) == nil {
			writeErr(w, 404, "চরিত্র পাওয়া যায়নি")
			return
		}
		hPx := wPx * 540 / 360
		img = drawCharacter(id, wPx, hPx)
	case "bg":
		if bgByID(id) == nil {
			writeErr(w, 404, "ব্যাকগ্রাউন্ড পাওয়া যায়নি")
			return
		}
		img = drawBackground(id, wPx, wPx*9/16)
	case "prop":
		if propByID(id) == nil {
			writeErr(w, 404, "প্রপ পাওয়া যায়নি")
			return
		}
		img = drawProp(id, wPx)
	default:
		writeErr(w, 400, "ভুল ধরন")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "max-age=86400")
	_ = png.Encode(w, img)
}

// handleStoryParse parses text / JSON / SRT into scenes.
func handleStoryParse(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	var req struct {
		Kind string `json:"kind"` // text | json | srt
		Data string `json:"data"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	var scenes []StoryScene
	var title string
	var err error
	switch req.Kind {
	case "json":
		title, scenes, err = parseStoryJSON([]byte(req.Data))
	case "srt":
		scenes, err = parseSRT(req.Data)
	default:
		scenes = splitStoryText(req.Data)
		if len(scenes) == 0 {
			err = fmt.Errorf("লেখা খালি — গল্পটি লিখুন")
		} else {
			var v []StoryScene
			v, err = validateScenes(scenes)
			scenes = v
		}
	}
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "title": title, "scenes": scenes})
}

// handleStoryPreview renders per-scene preview frames (small PNGs).
func handleStoryPreview(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	var req struct {
		Scenes         []StoryScene `json:"scenes"`
		Aspect         string       `json:"aspect"`
		Style          string       `json:"style"`          // 2d | motion
		MotionTemplate string       `json:"motionTemplate"` // motion only
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	scenes, err := validateScenes(req.Scenes)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// Preview at full 720p: the old 480p-halved (240x427) preview looked
	// torn/blurry when shown full-screen on a phone.
	W, H := dimsFor(req.Aspect, 720)
	tmpDir, _ := os.MkdirTemp("", "rs-story-preview-*")
	defer os.RemoveAll(tmpDir)
	type frame struct {
		Idx int     `json:"idx"`
		Dur float64 `json:"dur"`
		Img string  `json:"img"`
	}
	var frames []frame
	for i, sc := range scenes {
		var img *image.RGBA
		if req.Style == "motion" {
			img = composeMotionFrame(motionTemplateByID(req.MotionTemplate), sc, W, H)
		} else {
			sc = autoFillScene(sc, map[bool]string{true: "nari", false: "purush"}[i%2 == 1])
			img = composeStoryFrame(sc, W, H, true, tmpDir)
		}
		b64 := base64.StdEncoding.EncodeToString(pngBytes(img))
		frames = append(frames, frame{Idx: i, Dur: sc.Dur, Img: "data:image/png;base64," + b64})
	}
	writeJSON(w, 200, map[string]any{"ok": true, "frames": frames})
}

// handleStoryVoicePreview synthesizes a short sample with a TTS voice.
func handleStoryVoicePreview(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	var req struct {
		Voice string `json:"voice"`
		Text  string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	voice := storyVoiceByID(req.Voice)
	if voice.Kind != "tts" {
		writeErr(w, 400, "এই কণ্ঠের প্রিভিউ নেই — ভয়েস আপলোড করুন")
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		text = "এক ছিল এক ছোট্ট গ্রাম, সেখানে থাকত এক দাদি আর তার নাতি।"
	}
	if len([]rune(text)) > 200 {
		text = string([]rune(text)[:200])
	}
	tmp, err := os.CreateTemp("", "rs-voice-*.wav")
	if err != nil {
		writeErr(w, 500, "ভয়েস বানানো যায়নি")
		return
	}
	tmpPath := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpPath)
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	d, err := synthVoice(ctx, voice, text, tmpPath)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	b, _ := os.ReadFile(tmpPath)
	writeJSON(w, 200, map[string]any{
		"ok": true, "voice": voice.ID, "duration": d,
		"audio": "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(b),
	})
}

var voiceExts = map[string]bool{".mp3": true, ".wav": true, ".m4a": true, ".ogg": true, ".flac": true, ".aac": true}

// handleStoryRender creates a storyvideo job (multipart: scenes JSON +
// optional voiceFile upload).
func handleStoryRender(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	storeMu.Lock()
	jobID := store.NextJobID
	store.NextJobID++
	storeMu.Unlock()
	jobDir := filepath.Join(jobsDir, strconv.Itoa(jobID))
	_ = os.MkdirAll(jobDir, 0o755)
	cleanup := func() { _ = os.RemoveAll(jobDir) }

	if err := r.ParseMultipartForm(64 << 20); err != nil {
		cleanup()
		writeErr(w, 400, "ফর্ম পড়া যায়নি")
		return
	}
	fields := map[string]string{}
	for k, vs := range r.MultipartForm.Value {
		if len(vs) > 0 {
			fields[k] = strings.TrimSpace(vs[0])
		}
	}
	// optional voice upload
	voiceExt := ""
	if fh, ok := r.MultipartForm.File["voiceFile"]; ok && len(fh) > 0 && fh[0].Filename != "" {
		ext := strings.ToLower(filepath.Ext(fh[0].Filename))
		if !voiceExts[ext] {
			cleanup()
			writeErr(w, 400, "ভয়েস ফাইল MP3 / WAV / M4A / OGG হতে হবে")
			return
		}
		f, err := fh[0].Open()
		if err != nil {
			cleanup()
			writeErr(w, 400, "ভয়েস ফাইল খোলা যায়নি")
			return
		}
		dst, err := os.Create(filepath.Join(jobDir, "voice"+ext))
		if err != nil {
			f.Close()
			cleanup()
			writeErr(w, 500, "ভয়েস ফাইল সেভ করা যায়নি")
			return
		}
		n, err := io.Copy(dst, io.LimitReader(f, 200<<20))
		dst.Close()
		f.Close()
		if err != nil || n == 0 {
			cleanup()
			writeErr(w, 400, "ভয়েস ফাইল সেভ করা যায়নি")
			return
		}
		voiceExt = ext
	}
	voiceMode := fields["voiceMode"]
	if voiceMode == "" {
		voiceMode = "tts-female"
	}
	if voiceMode == "upload" && voiceExt == "" {
		cleanup()
		writeErr(w, 400, "ভয়েস আপলোড বেছে নিয়েছেন — একটি অডিও ফাইল দিন (MP3/WAV/M4A/OGG)")
		return
	}
	if voiceMode != "upload" && !isTTSMode(voiceMode) {
		voiceMode = "tts-female"
	}
	if voiceMode != "upload" && findTTSEngine() == "" {
		cleanup()
		writeErr(w, 400, "ভয়েস ইঞ্জিন (espeak-ng) পাওয়া যায়নি — নিজের ভয়েস আপলোড করুন অথবা অ্যাপের ফোল্ডারে espeak-ng.exe রাখুন")
		return
	}
	var scenes []StoryScene
	if err := json.Unmarshal([]byte(fields["scenes"]), &scenes); err != nil {
		cleanup()
		writeErr(w, 400, "সিনের তথ্য পড়া যায়নি")
		return
	}
	scenes, err := validateScenes(scenes)
	if err != nil {
		cleanup()
		writeErr(w, 400, err.Error())
		return
	}
	// daily quota (same rule as normal jobs)
	lim := limitsFor(u)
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
	aspect := fields["aspect"]
	if aspect != "16:9" && aspect != "1:1" && aspect != "4:5" {
		aspect = "9:16"
	}
	quality, _ := strconv.Atoi(fields["quality"])
	if quality != 480 && quality != 1080 {
		quality = 720
	}
	if quality > lim.MaxQuality {
		quality = lim.MaxQuality
	}
	title := fields["title"]
	// style: "2d" (cartoon animation, default) or "motion" (motion
	// graphics). Two separate options — never merged.
	style := fields["style"]
	if style != "motion" {
		style = "2d"
	}
	motionTpl := fields["motionTemplate"]
	if motionTemplateByID(motionTpl).ID != motionTpl {
		motionTpl = "product"
	}
	if style == "motion" {
		title = "মোশন গ্রাফিক্স ভিডিও"
		if fields["title"] != "" {
			title = fields["title"]
		}
	} else if title == "" {
		title = "গল্প ভিডিও"
	}
	job := Job{
		ID: jobID, UserID: u.ID, SourceType: "story", Source: "", Title: title,
		Mode: "storyvideo", Aspect: aspect, Quality: quality,
		StoryScenes: scenes, StoryVoice: voiceMode, StoryVoiceExt: voiceExt,
		StoryStyle: style, MotionTemplate: motionTpl,
		Subtitles: true, Status: "queued", Stage: "সারিতে আছে…",
		CreatedAt: time.Now().Format("2006-01-02 15:04"),
	}
	storeMu.Lock()
	store.Jobs = append(store.Jobs, job)
	notifyLocked(u.ID, "job", "গল্প ভিডিও সারিতে যোগ হয়েছে।")
	saveStoreLocked()
	storeMu.Unlock()
	// auto-save as a project (resume later)
	_ = saveStoryProject(StoryProject{Title: title, Aspect: aspect, Quality: quality, VoiceMode: voiceMode, Scenes: scenes})
	writeJSON(w, 200, map[string]any{"job": job})
}

// handleStoryProjectSave saves the current editor state as a project.
func handleStoryProjectSave(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	var p StoryProject
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	scenes, err := validateScenes(p.Scenes)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	p.Scenes = scenes
	if err := saveStoryProject(p); err != nil {
		writeErr(w, 500, "প্রজেক্ট সেভ করা যায়নি")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": p.ID})
}

func handleStoryProjects(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	writeJSON(w, 200, map[string]any{"projects": listStoryProjects()})
}

func handleStoryLastProject(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil {
		writeErr(w, 401, "লগইন করুন")
		return
	}
	projs := listStoryProjects()
	if len(projs) == 0 {
		writeErr(w, 404, "কোনো চলমান প্রজেক্ট নেই — নতুন ভিডিও বানান")
		return
	}
	writeJSON(w, 200, map[string]any{"project": projs[0]})
}

func registerStoryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/story/meta", handleStoryMeta)
	mux.HandleFunc("GET /api/story/asset", handleStoryAsset)
	mux.HandleFunc("POST /api/story/parse", handleStoryParse)
	mux.HandleFunc("POST /api/story/preview", handleStoryPreview)
	mux.HandleFunc("POST /api/story/voice-preview", handleStoryVoicePreview)
	mux.HandleFunc("POST /api/story/render", handleStoryRender)
	mux.HandleFunc("POST /api/story/project", handleStoryProjectSave)
	mux.HandleFunc("GET /api/story/projects", handleStoryProjects)
	mux.HandleFunc("GET /api/story/project/last", handleStoryLastProject)
}
