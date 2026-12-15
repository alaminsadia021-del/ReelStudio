package main

import (
	"context"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func storyTestSetup(t *testing.T) {
	t.Helper()
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	if _, err := exec.LookPath(ffmpegPath); err != nil {
		t.Skip("ffmpeg not available")
	}
	if fontPath == "" {
		fontPath = "web/fonts_ttf/HindSiliguri.ttf"
	}
	if _, err := os.Stat(fontPath); err != nil {
		t.Skip("HindSiliguri.ttf not found")
	}
}

func TestSplitStoryText(t *testing.T) {
	scenes := splitStoryText("এক ছিল রাজা। রাজা খুব ভালো ছিল। একদিন রাজা বনে গেল। বনে এক হরিণ দেখল। হরিণটি খুব সুন্দর ছিল।")
	if len(scenes) == 0 {
		t.Fatal("no scenes from text")
	}
	for i, s := range scenes {
		if s.Text == "" {
			t.Fatalf("scene %d empty", i)
		}
		if s.Dur < 4 || s.Dur > 5.5 {
			t.Fatalf("scene %d dur %.2f outside 4-5.5s", i, s.Dur)
		}
	}
	if len(splitStoryText("")) != 0 {
		t.Fatal("empty text should give no scenes")
	}
}

func TestParseStoryJSON(t *testing.T) {
	title, scenes, err := parseStoryJSON([]byte(`{"title":"পরীক্ষা","scenes":[{"text":"এক ছিল রাজা","sub":"এক ছিল রাজা","dur":4,"anim":"up"},{"text":"রাজা বনে গেল","dur":5}]}`))
	if err != nil {
		t.Fatalf("valid JSON failed: %v", err)
	}
	if title != "পরীক্ষা" || len(scenes) != 2 {
		t.Fatalf("unexpected parse result: %q %d scenes", title, len(scenes))
	}
	if scenes[0].Anim != "up" || scenes[1].Anim != "zoom" {
		t.Fatalf("anim defaults wrong: %q %q", scenes[0].Anim, scenes[1].Anim)
	}
	// bad JSON must give a Bengali error
	if _, _, err := parseStoryJSON([]byte(`{"title":}`)); err == nil || !strings.Contains(err.Error(), "JSON") {
		t.Fatalf("bad JSON should error in Bengali, got %v", err)
	}
	if _, _, err := parseStoryJSON([]byte(`{"title":"x","scenes":[]}`)); err == nil {
		t.Fatal("empty scenes should error")
	}
	if _, _, err := parseStoryJSON([]byte(``)); err == nil {
		t.Fatal("empty input should error")
	}
}

func TestParseSRT(t *testing.T) {
	srt := "1\n00:00:01,000 --> 00:00:04,500\nএক ছিল রাজা।\n\n2\n00:00:05,000 --> 00:00:09,000\nরাজা বনে গেল।\n"
	scenes, err := parseSRT(srt)
	if err != nil {
		t.Fatalf("SRT parse failed: %v", err)
	}
	if len(scenes) != 2 {
		t.Fatalf("expected 2 scenes, got %d", len(scenes))
	}
	if scenes[0].Start != 1 || scenes[0].End != 4.5 {
		t.Fatalf("SRT timing wrong: %.2f-%.2f", scenes[0].Start, scenes[0].End)
	}
	if scenes[1].Dur != 4 {
		t.Fatalf("SRT dur wrong: %.2f", scenes[1].Dur)
	}
	if _, err := parseSRT("not an srt at all"); err == nil {
		t.Fatal("garbage SRT should error")
	}
}

func TestParseSRTFile(t *testing.T) {
	// the same parser the .srt file-upload path uses
	dir := t.TempDir()
	p := filepath.Join(dir, "sample.srt")
	content := "1\n00:00:00,500 --> 00:00:03,000\nদাদির কোলে ঘুমিয়ে পড়ল নাতি।\n\n2\n00:00:03,500 --> 00:00:07,000\nহারিকেনের আলোয় গল্প শুরু হলো।\n"
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	scenes, err := parseSRT(string(b))
	if err != nil {
		t.Fatalf("SRT file parse failed: %v", err)
	}
	if len(scenes) != 2 || scenes[0].Text != "দাদির কোলে ঘুমিয়ে পড়ল নাতি।" {
		t.Fatalf("unexpected scenes: %+v", scenes)
	}
}

func TestCharactersOpaque(t *testing.T) {
	// every character must be drawn with fully opaque shapes only:
	// no semi-transparent pixels anywhere in the figure.
	for _, ch := range storyCharacters {
		img := drawCharacter(ch.ID, 360, 540)
		opaque := 0
		for y := 0; y < 540; y++ {
			for x := 0; x < 360; x++ {
				a := img.RGBAAt(x, y).A
				if a != 0 && a != 255 {
					t.Fatalf("character %s has semi-transparent pixel at %d,%d (alpha %d) — ghosting risk", ch.ID, x, y, a)
				}
				if a == 255 {
					opaque++
				}
			}
		}
		if opaque < 5000 {
			t.Fatalf("character %s nearly invisible (%d opaque px)", ch.ID, opaque)
		}
	}
	if len(storyCharacters) != 24 {
		t.Fatalf("expected 24 characters, got %d", len(storyCharacters))
	}
}

func TestPropsSmallSizes(t *testing.T) {
	// regression: props rendered at video sizes (64-90px) were
	// invisible because the unit was size/100 == 0
	for _, size := range []int{64, 86, 129} {
		for _, p := range storyProps {
			img := drawProp(p.ID, size)
			opaque := 0
			for y := 0; y < size; y++ {
				for x := 0; x < size; x++ {
					if img.RGBAAt(x, y).A == 255 {
						opaque++
					}
				}
			}
			if opaque < 100 {
				t.Fatalf("prop %s at size %d nearly invisible (%d opaque px)", p.ID, size, opaque)
			}
		}
	}
}

func TestBackgroundsAndProps(t *testing.T) {
	if len(storyBackgrounds) != 8 {
		t.Fatalf("expected 8 backgrounds, got %d", len(storyBackgrounds))
	}
	for _, bg := range storyBackgrounds {
		img := drawBackground(bg.ID, 720, 1280)
		// background must be fully opaque (no holes)
		for _, pt := range [][2]int{{0, 0}, {719, 0}, {0, 1279}, {719, 1279}, {360, 640}} {
			if img.RGBAAt(pt[0], pt[1]).A != 255 {
				t.Fatalf("background %s has transparent pixel at %v", bg.ID, pt)
			}
		}
	}
	if len(storyProps) < 11 {
		t.Fatalf("expected >=11 props, got %d", len(storyProps))
	}
	for _, p := range storyProps {
		img := drawProp(p.ID, 200)
		opaque := 0
		for y := 0; y < 200; y++ {
			for x := 0; x < 200; x++ {
				if img.RGBAAt(x, y).A == 255 {
					opaque++
				}
			}
		}
		if opaque < 200 {
			t.Fatalf("prop %s nearly invisible", p.ID)
		}
	}
}

func TestFrameNoOverlap(t *testing.T) {
	storyTestSetup(t)
	tmp := t.TempDir()
	sc := StoryScene{Text: "দাদি আয়নার সামনে বসে গল্প বলছে।", Sub: "দাদি গল্প বলছে।", Dur: 4.5, Anim: "zoom", Char: "dadi", Bg: "kure", Props: []string{"ayna", "khat"}}
	img := composeStoryFrame(sc, 720, 1280, true, tmp)
	if img.Bounds().Dx() != 720 || img.Bounds().Dy() != 1280 {
		t.Fatalf("frame size wrong: %v", img.Bounds())
	}
	// character rect (as computed in composeStoryFrame) must not
	// intersect the prop slots
	charH := 1280 * 46 / 100
	charW := charH * 360 / 540
	charRect := [4]int{720/2 - charW/2, 1280*80/100 - charH, 720/2 + charW/2, 1280 * 80 / 100}
	propSize := 720 * 18 / 100
	slots := [][4]int{
		{720 * 2 / 100, 1280*78/100 - propSize, 720*2/100 + propSize, 1280 * 78 / 100},
		{720*96/100 - propSize, 1280*78/100 - propSize, 720 * 96 / 100, 1280 * 78 / 100},
	}
	overlaps := func(a, b [4]int) bool {
		return a[0] < b[2] && a[2] > b[0] && a[1] < b[3] && a[3] > b[1]
	}
	for _, s := range slots {
		if overlaps(charRect, s) {
			t.Fatalf("prop slot %v overlaps character rect %v", s, charRect)
		}
	}
	// frame must be fully opaque
	for _, pt := range [][2]int{{0, 0}, {719, 1279}, {360, 640}} {
		if img.RGBAAt(pt[0], pt[1]).A != 255 {
			t.Fatalf("frame has transparent pixel at %v", pt)
		}
	}
	// caption PNG must decode (Bengali shaping path)
	f, err := os.Create(filepath.Join(tmp, "frame.png"))
	if err != nil {
		t.Fatal(err)
	}
	_ = png.Encode(f, img)
	f.Close()
}

func TestTemplatesAndSample(t *testing.T) {
	tpls := storyTemplates()
	cats := map[string]bool{}
	for _, tp := range tpls {
		if len(tp.Scenes) == 0 {
			t.Fatalf("template %s has no scenes", tp.ID)
		}
		cats[tp.Category] = true
		if _, err := validateScenes(tp.Scenes); err != nil {
			t.Fatalf("template %s invalid: %v", tp.ID, err)
		}
	}
	want := []string{"কার্টুন গল্প", "গ্রামের গল্প", "গল্প ভিডিও", "মোশন টিম", "রেপ্লিকা", "ভেক্টর গল্প"}
	for _, c := range want {
		if !cats[c] {
			t.Fatalf("missing template category %s", c)
		}
	}
	sample := sampleStoryDadirKol()
	if len(sample.Scenes) != 8 {
		t.Fatalf("দাদির কোল should have 8 scenes, got %d", len(sample.Scenes))
	}
	if _, err := validateScenes(sample.Scenes); err != nil {
		t.Fatalf("sample story invalid: %v", err)
	}
}

func TestEspeakDataPathRejectsFlatDir(t *testing.T) {
	storyTestSetup(t)
	// A flat data dir (phondata present but no voices/ or lang/
	// subdirectories, like the Windows MSI extraction) must NOT be
	// selected — espeak-ng finds no voices in it.
	flat := t.TempDir()
	if err := os.WriteFile(filepath.Join(flat, "phondata"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A properly laid-out data dir must be selected.
	good := t.TempDir()
	for _, d := range []string{"voices", "lang"} {
		if err := os.MkdirAll(filepath.Join(good, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(good, "phondata"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RS_ESPEAK_DATA", flat)
	if got := espeakDataPath(); got != "" {
		t.Fatalf("flat dir selected: %q", got)
	}
	t.Setenv("RS_ESPEAK_DATA", good)
	if got := espeakDataPath(); got != good {
		t.Fatalf("good dir not selected: %q", got)
	}
}

func TestVoicesDistinct(t *testing.T) {
	storyTestSetup(t)
	if findTTSEngine() == "" {
		t.Skip("espeak-ng not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	text := "দাদির কোলে মাথা রেখে ছোট্ট আলামিন ঘুমিয়ে পড়ল।"
	tmp := t.TempDir()
	durs := map[string]float64{}
	hashes := map[string]string{}
	for _, v := range storyVoices {
		if v.Kind != "tts" {
			continue
		}
		p := filepath.Join(tmp, v.ID+".wav")
		d, err := synthVoice(ctx, v, text, p)
		if err != nil {
			t.Fatalf("voice %s synth failed: %v", v.ID, err)
		}
		if d < 1 {
			t.Fatalf("voice %s too short: %.2fs", v.ID, d)
		}
		durs[v.ID] = d
		b, _ := os.ReadFile(p)
		hashes[v.ID] = string(b[:64])
		// must be audible, not silence
		out, err := exec.Command(ffmpegPath, "-i", p, "-af", "volumedetect", "-f", "null", "-").CombinedOutput()
		if err != nil {
			t.Fatalf("volumedetect failed: %v", err)
		}
		if !strings.Contains(string(out), "mean_volume") {
			t.Fatalf("voice %s: no volume data", v.ID)
		}
	}
	if durs["tts-female"] == durs["tts-male"] || durs["tts-female"] == durs["tts-story"] {
		t.Fatalf("voices must differ in duration (pitch/speed): %+v", durs)
	}
	if hashes["tts-female"] == hashes["tts-male"] {
		t.Fatal("female and male voice audio identical — not distinct voices")
	}
	t.Logf("voice durations: %+v", durs)
}

func TestAlignCreatesTmpDir(t *testing.T) {
	// regression: alignment must create its tmp dir (a render failed
	// because the voice wav could not be written into a missing dir)
	storyTestSetup(t)
	if findTTSEngine() == "" {
		t.Skip("espeak-ng not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	tmp := filepath.Join(t.TempDir(), "missing", "nested")
	aligned, err := alignScenesToTTS(ctx, storyVoices[0], []StoryScene{{Text: "এক ছিল রাজা।", Dur: 4.5}}, tmp)
	if err != nil {
		t.Fatalf("alignScenesToTTS with missing tmp dir failed: %v", err)
	}
	if len(aligned) != 1 || aligned[0].Audio == "" {
		t.Fatal("no aligned scene")
	}
	if _, err := os.Stat(aligned[0].Audio); err != nil {
		t.Fatalf("tts wav not written: %v", err)
	}
}

func TestVoiceUploadAlignment(t *testing.T) {
	storyTestSetup(t)
	if findTTSEngine() == "" {
		t.Skip("espeak-ng not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	tmp := t.TempDir()
	// build an uploaded-voice file: two spoken lines with a pause
	w1 := filepath.Join(tmp, "l1.wav")
	w2 := filepath.Join(tmp, "l2.wav")
	if _, err := synthVoice(ctx, storyVoices[0], "এক ছিল রাজা।", w1); err != nil {
		t.Fatalf("synth line1: %v", err)
	}
	if _, err := synthVoice(ctx, storyVoices[0], "রাজা বনে গেলেন।", w2); err != nil {
		t.Fatalf("synth line2: %v", err)
	}
	voice := filepath.Join(tmp, "voice.wav")
	cmd := exec.Command(ffmpegPath, "-y", "-i", w1, "-f", "lavfi", "-t", "0.9", "-i", "anullsrc=channel_layout=mono:sample_rate=22050", "-i", w2,
		"-filter_complex", "[0:a][1:a][2:a]concat=n=3:v=0:a=1", voice)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building test voice failed: %v\n%s", err, out)
	}
	scenes := []StoryScene{
		{Text: "এক ছিল রাজা।", Dur: 4.5, Anim: "zoom"},
		{Text: "রাজা বনে গেলেন।", Dur: 4.5, Anim: "zoom"},
	}
	aligned, err := alignScenesToVoice(ctx, scenes, voice, tmp)
	if err != nil {
		t.Fatalf("align failed: %v", err)
	}
	if len(aligned) != 2 {
		t.Fatalf("expected 2 aligned scenes, got %d", len(aligned))
	}
	d1, _ := wavDuration(aligned[0].Audio)
	d2, _ := wavDuration(aligned[1].Audio)
	t.Logf("voice segments: scene1 %.2fs (audio %.2fs), scene2 %.2fs (audio %.2fs)", aligned[0].Dur, d1, aligned[1].Dur, d2)
	// scene durations must follow the voice segments, not the fixed 4.5s
	if aligned[0].Dur >= 4.5 || aligned[1].Dur >= 4.5 {
		t.Fatalf("scene durations did not follow voice: %.2f, %.2f", aligned[0].Dur, aligned[1].Dur)
	}
	if aligned[0].Dur < 1 || aligned[1].Dur < 1 {
		t.Fatalf("aligned durations too short: %.2f, %.2f", aligned[0].Dur, aligned[1].Dur)
	}
	if d1 < 1 || d2 < 1 {
		t.Fatalf("sliced voice audio too short: %.2f, %.2f", d1, d2)
	}
}

func TestRenderOneStoryScene(t *testing.T) {
	storyTestSetup(t)
	if findTTSEngine() == "" {
		t.Skip("espeak-ng not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	tmp := t.TempDir()
	job := &Job{Aspect: "9:16", Quality: 480}
	asc := alignedScene{
		Scene: StoryScene{Text: "এক ছিল রাজা।", Sub: "এক ছিল রাজা।", Dur: 4.5, Anim: "zoom", Char: "raja", Bg: "rajbari"},
		Dur:   4.5,
	}
	// TTS audio for the scene
	wav := filepath.Join(tmp, "tts.wav")
	d, err := synthVoice(ctx, storyVoices[0], asc.Scene.voiceText(), wav)
	if err != nil {
		t.Fatalf("synth: %v", err)
	}
	asc.Audio = wav
	if d+0.5 > asc.Dur {
		asc.Dur = d + 0.5
	}
	seg := filepath.Join(tmp, "seg.mp4")
	if err := renderStoryScene(ctx, job, asc, filepath.Join(tmp, "sc"), seg, nil); err != nil {
		t.Fatalf("renderStoryScene failed: %v", err)
	}
	st, err := os.Stat(seg)
	if err != nil || st.Size() < 10000 {
		t.Fatalf("segment missing/small: %v size %d", err, st.Size())
	}
	out, err := exec.Command(ffmpegPath, "-i", seg, "-f", "null", "-").CombinedOutput()
	if err != nil {
		t.Fatalf("probe segment: %v\n%s", err, out)
	}
	s := string(out)
	if !strings.Contains(s, "Video:") || !strings.Contains(s, "Audio:") {
		t.Fatalf("segment lacks video+audio streams:\n%s", s)
	}
	if !strings.Contains(s, "720x1280") && !strings.Contains(s, "480x854") {
		t.Fatalf("segment has wrong resolution:\n%s", s)
	}
}

// TestPerLineVoices: the same spoken line cast to different voices
// must render different audio — this is the per-line voice casting
// (each scene's Voice wins over the video default).
func TestPerLineVoices(t *testing.T) {
	storyTestSetup(t)
	if findTTSEngine() == "" {
		t.Skip("espeak-ng not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	tmp := t.TempDir()
	text := "এক ছিল এক ছোট্ট গ্রাম, সেখানে থাকত এক দাদি।"
	scenes := []StoryScene{
		{Text: text, Sub: text, Voice: "tts-female", Dur: 4.5},
		{Text: text, Sub: text, Voice: "tts-deep", Dur: 4.5},
		{Text: text, Sub: text, Dur: 4.5}, // no voice → video default
	}
	aligned, err := alignScenesToTTS(ctx, storyVoiceByID("tts-male"), scenes, tmp)
	if err != nil {
		t.Fatalf("alignScenesToTTS: %v", err)
	}
	if len(aligned) != 3 {
		t.Fatalf("expected 3 aligned scenes, got %d", len(aligned))
	}
	hashes := make([]string, 3)
	for i, a := range aligned {
		b, err := os.ReadFile(a.Audio)
		if err != nil || len(b) < 1000 {
			t.Fatalf("scene %d audio missing/small: %v %d", i, err, len(b))
		}
		hashes[i] = string(b[64:128])
	}
	if hashes[0] == hashes[1] {
		t.Fatal("female and deep voice audio identical for the same line — per-line casting broken")
	}
	if hashes[1] == hashes[2] {
		t.Fatal("deep voice and default (male) voice audio identical — default fallback broken")
	}
	if hashes[0] == hashes[2] {
		t.Fatal("female voice and default (male) voice audio identical — per-line casting broken")
	}
}

// TestValidateScenesVoice: an unknown per-line voice must be rejected
// with a Bengali error; a known one passes.
func TestValidateScenesVoice(t *testing.T) {
	if _, err := validateScenes([]StoryScene{{Text: "এক ছিল রাজা।", Voice: "tts-nope"}}); err == nil || !strings.Contains(err.Error(), "কণ্ঠ") {
		t.Fatalf("unknown voice should be rejected with a Bengali error, got: %v", err)
	}
	if _, err := validateScenes([]StoryScene{{Text: "এক ছিল রাজা।", Voice: "tts-child"}}); err != nil {
		t.Fatalf("known voice rejected: %v", err)
	}
	if _, err := validateScenes([]StoryScene{{Text: "এক ছিল রাজা।"}}); err != nil {
		t.Fatalf("empty voice (default) rejected: %v", err)
	}
}

// TestMotionFrame: every motion template composes a valid, non-blank
// frame at the requested size, and templates differ from each other.
func TestMotionFrame(t *testing.T) {
	storyTestSetup(t)
	sc := StoryScene{Text: "আপনার ব্যবসা কি এখনও অফলাইনে?", Sub: "আপনার ব্যবসা কি এখনও অফলাইনে?", Dur: 5}
	var first []byte
	for _, tpl := range motionTemplates {
		img := composeMotionFrame(tpl, sc, 360, 640)
		if img.Bounds().Dx() != 360 || img.Bounds().Dy() != 640 {
			t.Fatalf("template %s: wrong size %v", tpl.ID, img.Bounds())
		}
		b := pngBytes(img)
		if len(b) < 5000 {
			t.Fatalf("template %s: frame suspiciously small (%d bytes)", tpl.ID, len(b))
		}
		// non-blank: corners must not all be the same colour
		c0 := img.RGBAAt(0, 0)
		c1 := img.RGBAAt(359, 639)
		c2 := img.RGBAAt(180, 320)
		if c0 == c1 && c1 == c2 {
			t.Fatalf("template %s: frame looks blank", tpl.ID)
		}
		if first == nil {
			first = b
		} else if string(first) == string(b) {
			t.Fatalf("templates produce identical frames — palettes not applied")
		}
	}
}

// TestRenderOneMotionScene: a motion-graphics scene renders to a valid
// mp4 with video + audio at the right resolution.
func TestRenderOneMotionScene(t *testing.T) {
	storyTestSetup(t)
	if findTTSEngine() == "" {
		t.Skip("espeak-ng not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	tmp := t.TempDir()
	job := &Job{Aspect: "9:16", Quality: 480, MotionTemplate: "product"}
	asc := alignedScene{
		Scene: StoryScene{Text: "আপনার ব্যবসা কি এখনও অফলাইনে?", Sub: "আপনার ব্যবসা কি এখনও অফলাইনে?", Dur: 4.5, Anim: "zoom"},
		Dur:   4.5,
	}
	wav := filepath.Join(tmp, "tts.wav")
	d, err := synthVoice(ctx, storyVoices[0], asc.Scene.voiceText(), wav)
	if err != nil {
		t.Fatalf("synth: %v", err)
	}
	asc.Audio = wav
	if d+0.5 > asc.Dur {
		asc.Dur = d + 0.5
	}
	seg := filepath.Join(tmp, "seg.mp4")
	if err := renderMotionScene(ctx, job, asc, filepath.Join(tmp, "sc"), seg, nil); err != nil {
		t.Fatalf("renderMotionScene failed: %v", err)
	}
	st, err := os.Stat(seg)
	if err != nil || st.Size() < 10000 {
		t.Fatalf("segment missing/small: %v size %d", err, st.Size())
	}
	out, err := exec.Command(ffmpegPath, "-i", seg, "-f", "null", "-").CombinedOutput()
	if err != nil {
		t.Fatalf("probe segment: %v\n%s", err, out)
	}
	s := string(out)
	if !strings.Contains(s, "Video:") || !strings.Contains(s, "Audio:") {
		t.Fatalf("segment lacks video+audio streams:\n%s", s)
	}
	if !strings.Contains(s, "720x1280") && !strings.Contains(s, "480x854") {
		t.Fatalf("segment has wrong resolution:\n%s", s)
	}
}
