package main

import (
	"math"
	"testing"
)

func TestResolveStoryMins(t *testing.T) {
	cases := []struct {
		dur  float64
		req  int
		want int
	}{
		{1800, 0, 5}, {3600, 0, 8}, {5400, 0, 12}, {7200, 0, 18},
		{10800, 0, 35}, // 3-hour movie -> 35 min (30-45 range)
		{14400, 0, 45}, {20000, 0, 45},
		{10800, 12, 12}, {10800, 45, 45}, {10800, 90, 60}, {10800, 1, 2},
	}
	for _, c := range cases {
		if got := resolveStoryMins(c.dur, c.req); got != c.want {
			t.Errorf("resolveStoryMins(%v,%d)=%d want %d", c.dur, c.req, got, c.want)
		}
	}
}

func TestFormatPicking(t *testing.T) {
	info := &streamInfo{Formats: []ytFormat{
		{URL: "https://x/v1080", Height: 1080, VCodec: "vp9", ACodec: "none", Protocol: "https", TBR: 2500},
		{URL: "https://x/v1080avc", Height: 1080, VCodec: "avc1.640028", ACodec: "none", Protocol: "https", TBR: 2000},
		{URL: "https://x/v720", Height: 720, VCodec: "avc1", ACodec: "none", Protocol: "https"},
		{URL: "https://x/v360", Height: 360, VCodec: "avc1", ACodec: "none", Protocol: "https"},
		{URL: "https://x/aopus", VCodec: "none", ACodec: "opus", Protocol: "https", ABR: 160},
		{URL: "https://x/am4a", VCodec: "none", ACodec: "mp4a.40.2", Protocol: "https", ABR: 128, Ext: "m4a"},
		{URL: "https://x/c360", Height: 360, VCodec: "avc1", ACodec: "mp4a", Protocol: "https"},
		{URL: "https://x/sb", Height: 90, VCodec: "none", ACodec: "none", Protocol: "mhtml"},
	}}
	av, aa := info.analysisFormats()
	if av != "https://x/v360" || aa != "https://x/am4a" {
		t.Errorf("analysisFormats = %q,%q want smallest pair v360+am4a", av, aa)
	}
	rv, ra := info.renderFormats(1080)
	if rv != "https://x/v1080avc" || ra != "https://x/am4a" {
		t.Errorf("renderFormats(1080) = %q,%q want avc1080+m4a", rv, ra)
	}
	rv, _ = info.renderFormats(720)
	if rv != "https://x/v720" {
		t.Errorf("renderFormats(720) video = %q want v720", rv)
	}
}

func TestWindowScorePrefersSpeech(t *testing.T) {
	// 120s: 0-60 loud music (broadband high, speech band low),
	// 60-120 dialogue (moderate broadband, speech band high)
	db := make([]float64, 122)
	speech := make([]float64, 122)
	for i := 0; i < 60; i++ {
		db[i] = -10
		speech[i] = -45
	}
	for i := 60; i < 122; i++ {
		db[i] = -22
		speech[i] = -20
	}
	norm := energyNorm(db)
	sn := energyNorm(speech)
	music := windowScore(db, speech, nil, 5, 40, norm, sn, nil)
	dialogue := windowScore(db, speech, nil, 65, 40, norm, sn, nil)
	if dialogue <= music {
		t.Errorf("dialogue window %.2f should beat music window %.2f", dialogue, music)
	}
	segs := pickReelSegments(db, speech, nil, 120, 30, 1, nil)
	if len(segs) != 1 || segs[0].Start < 55 {
		t.Errorf("picker should choose the dialogue half, got %+v", segs)
	}
}

func TestPickStoryChapters(t *testing.T) {
	dur := 10800.0 // 3 hours
	db := make([]float64, int(dur)+2)
	speech := make([]float64, int(dur)+2)
	for i := range db {
		db[i] = -45
		speech[i] = -55
	}
	// dialogue zone in each 30-min chapter: minutes 10-14 of the chapter
	var chapters []chapterRange
	for c := 0; c < 6; c++ {
		cs := float64(c) * 1800
		chapters = append(chapters, chapterRange{Start: cs, End: cs + 1800})
		for i := int(cs) + 600; i < int(cs)+840; i++ {
			db[i] = -20
			speech[i] = -18
		}
	}
	segs := pickStorySegments(db, speech, nil, dur, 35, chapters, nil)
	if len(segs) != 6 {
		t.Fatalf("want 6 chapter segments, got %d", len(segs))
	}
	total := 0.0
	for i, s := range segs {
		total += s.End - s.Start
		zoneStart := float64(i)*1800 + 600
		if s.Start < zoneStart-60 || s.Start > zoneStart+240 {
			t.Errorf("segment %d start %.0f not in dialogue zone %.0f", i, s.Start, zoneStart)
		}
	}
	if total < 1800 || total > 2400 {
		t.Errorf("total story length %.0f not ~35min", total)
	}
}

func TestPickerQualityFloor(t *testing.T) {
	// 180s: dialogue 35-55/95-115/150-170, loud low-freq music 65-85, silence elsewhere
	db := make([]float64, 182)
	speech := make([]float64, 182)
	for i := range db {
		db[i] = -70
		speech[i] = -70
	}
	for _, z := range [][2]int{{35, 55}, {95, 115}, {150, 170}} {
		for i := z[0]; i < z[1]; i++ {
			db[i] = -18
			speech[i] = -16
		}
	}
	for i := 65; i < 85; i++ {
		db[i] = -6
		speech[i] = -50
	}
	segs := pickReelSegments(db, speech, nil, 180, 20, 12, nil)
	if len(segs) != 3 {
		t.Fatalf("want exactly the 3 dialogue reels, got %d: %+v", len(segs), segs)
	}
	for _, s := range segs {
		if s.Start >= 60 && s.Start < 90 {
			t.Errorf("music zone picked: %+v", s)
		}
	}
}

func TestParseCropDetect(t *testing.T) {
	stderr := "Stream #0:0: Video: h264, yuv420p, 640x360 [SAR 1:1 DAR 16:9], 25 fps\n" +
		"[Parsed_cropdetect_0] x1:0 x2:639 y1:45 y2:314 w:640 h:270 x:0 y:45 crop=640:270:0:45\n" +
		"[Parsed_cropdetect_0] x1:0 x2:639 y1:45 y2:314 w:640 h:270 x:0 y:45 crop=640:270:0:45\n"
	cf, ok := parseCropDetect(stderr)
	if !ok {
		t.Fatal("parse failed")
	}
	if cf.H < 0.74 || cf.H > 0.76 || cf.Y < 0.12 || cf.Y > 0.13 {
		t.Errorf("unexpected frac: %+v", cf)
	}
}

func TestBlockedWindowScoresZero(t *testing.T) {
	db := make([]float64, 122)
	speech := make([]float64, 122)
	for i := range db {
		db[i] = -20
		speech[i] = -18
	}
	blocked := []timeRange{{0, 30}}
	norm := energyNorm(db)
	sn := energyNormP(speech, 0.75)
	if s := windowScore(db, speech, nil, 5, 20, norm, sn, blocked); s > 0.01 {
		t.Errorf("blocked window scored %v", s)
	}
	if s := windowScore(db, speech, nil, 60, 20, norm, sn, blocked); s < 1 {
		t.Errorf("free window scored %v", s)
	}
}

func TestRefineSegmentEndsAtSilence(t *testing.T) {
	db := make([]float64, 122)
	for i := range db {
		db[i] = -20
	}
	for i := 52; i < 60; i++ {
		db[i] = -60 // silence dip after dialogue ending ~52
	}
	seg := refineSegment(segment{Start: 35, End: 50}, db, nil, 120)
	if seg.End < 51 || seg.End > 54 {
		t.Errorf("end should extend to silence dip ~52.4, got %v", seg.End)
	}
}

func TestStorySkipsIntroChapter(t *testing.T) {
	dur := 240.0
	db := make([]float64, 242)
	speech := make([]float64, 242)
	for i := range db {
		db[i] = -60
		speech[i] = -70
	}
	// intro 0-30: loud music, no speech band
	for i := 0; i < 30; i++ {
		db[i] = -10
		speech[i] = -55
	}
	for _, z := range [][2]int{{50, 80}, {120, 150}, {190, 220}} {
		for i := z[0]; i < z[1]; i++ {
			db[i] = -20
			speech[i] = -18
		}
	}
	blocked := edgeSpeechRanges(db, speech, dur)
	segs := pickStorySegments(db, speech, nil, dur, 2, nil, blocked)
	for _, s := range segs {
		if s.Start < 30 {
			t.Errorf("story segment starts in intro: %+v", s)
		}
	}
	if len(segs) == 0 {
		t.Fatal("no segments")
	}
}

func TestCaptionsVaryBySeed(t *testing.T) {
	a := generateCaptions("নাটক টেস্ট", "প্রেম ভালোবাসা গল্প", "YouTube", "রিলস 1", 111)
	b := generateCaptions("নাটক টেস্ট", "প্রেম ভালোবাসা গল্প", "YouTube", "রিলস 1", 999999)
	if len(a) != 3 || len(b) != 3 {
		t.Fatalf("want 3 variants each, got %d/%d", len(a), len(b))
	}
	same := true
	for i := range a {
		if a[i] != b[i] {
			same = false
		}
	}
	if same {
		t.Error("captions identical across seeds")
	}
}

func TestEdgeSpeechRanges(t *testing.T) {
	db := make([]float64, 182)
	speech := make([]float64, 182)
	for i := range db {
		db[i] = -15
		speech[i] = -60
	}
	for i := 25; i < 160; i++ {
		speech[i] = -16
	}
	ranges := edgeSpeechRanges(db, speech, 180)
	if len(ranges) != 2 || ranges[0].Start != 0 || ranges[1].End != 180 {
		t.Errorf("unexpected ranges: %+v", ranges)
	}
}

func TestMergeChunkAnalysis(t *testing.T) {
	mk := func(start float64, eVal float64) chunkAnalysis {
		e := make([]float64, 122)
		s := make([]float64, 122)
		for i := range e {
			e[i] = eVal
			s[i] = eVal - 2
		}
		return chunkAnalysis{start: start, energy: e, speech: s}
	}
	c1 := mk(0, -20)
	c2 := mk(120, -30)
	// scene scores: strong cuts at 30 and 150, overlap dup at 119.8/120.1
	c1.scenes = []sceneScore{{10, 0.05}, {30, 0.9}, {119.8, 0.8}}
	c2.scenes = []sceneScore{{120.1, 0.85}, {150, 0.95}}
	// background noise scores so threshold behaves
	for i := 0; i < 40; i++ {
		c1.scenes = append(c1.scenes, sceneScore{float64(i * 3), 0.02})
		c2.scenes = append(c2.scenes, sceneScore{120 + float64(i*3), 0.02})
	}
	scenes, energy, speech := mergeChunkAnalysis([]chunkAnalysis{c1, c2}, 240, true)
	if energy[10] != -20 || energy[200] != -30 {
		t.Errorf("energy merge wrong: %v %v", energy[10], energy[200])
	}
	if speech[130] != -32 {
		t.Errorf("speech merge wrong: %v", speech[130])
	}
	found := map[int]bool{}
	for _, s := range scenes {
		found[int(s)] = true
	}
	if !found[30] || !found[150] {
		t.Errorf("expected cuts at 30 and 150, got %v", scenes)
	}
	// overlap dup should collapse to one cut near 120
	n120 := 0
	for _, s := range scenes {
		if s > 118 && s < 122 {
			n120++
		}
	}
	if n120 > 1 {
		t.Errorf("overlap dup not deduped: %v", scenes)
	}
}

func TestAnalysisFormatsAltPrefersPair(t *testing.T) {
	info := &streamInfo{Formats: []ytFormat{
		{URL: "https://x/combined18", Height: 360, VCodec: "avc1", ACodec: "mp4a", Protocol: "https"},
		{URL: "https://x/v134", Height: 360, VCodec: "avc1", ACodec: "none", Protocol: "https"},
		{URL: "https://x/a140", ACodec: "mp4a", VCodec: "none", ABR: 128, Protocol: "https"},
	}}
	v, a := info.analysisFormats()
	if v != "https://x/v134" || a != "https://x/a140" {
		t.Errorf("primary should pick pair (fewest bytes), got %q %q", v, a)
	}
	v, a = info.analysisFormatsAlt(false)
	if v != "https://x/combined18" || a != "" {
		t.Errorf("alt should pick combined, got %q %q", v, a)
	}
}

func TestAnalysisFormatsCombinedOnly(t *testing.T) {
	info := &streamInfo{Formats: []ytFormat{
		{URL: "https://x/manifest.mpd", Protocol: "http"}, // generic: codecs unknown
	}}
	v, a := info.analysisFormats()
	if v != "https://x/manifest.mpd" || a != "" {
		t.Errorf("combined-only should still yield a source, got %q %q", v, a)
	}
}

func TestEstimateETA(t *testing.T) {
	if got := estimateETA(2, 0.5, 0); got != 0 {
		t.Errorf("too-early ETA should be 0, got %d", got)
	}
	if got := estimateETA(30, 0.01, 0); got != 0 {
		t.Errorf("tiny-frac ETA should be 0, got %d", got)
	}
	if got := estimateETA(30, 0.5, 60); got != 90 {
		t.Errorf("ETA = %d, want 90", got)
	}
	if got := estimateETA(10, 0.04, 0); got > 7200 {
		t.Errorf("ETA must clamp, got %d", got)
	}
}

func TestPlanChunks(t *testing.T) {
	c := planChunks(720.02, 60)
	if len(c) != 12 {
		t.Fatalf("want 12 chunks, got %d (%v)", len(c), c)
	}
	last := c[len(c)-1]
	if last[0]+last[1] < 720 || last[1] < 5 {
		t.Errorf("tail chunk wrong: %v", last)
	}
	if got := planChunks(180, 60); len(got) != 3 {
		t.Errorf("180/60 want 3, got %v", got)
	}
	if got := planChunks(30, 60); len(got) != 1 || got[0][1] != 30 {
		t.Errorf("short video want 1 chunk of 30, got %v", got)
	}
}

// TestBuildSceneUnits: units must tile the timeline contiguously and
// every boundary must be a scene cut or a quiet-run end.
func TestBuildSceneUnits(t *testing.T) {
	dur := 600.0
	db := make([]float64, int(dur)+2)
	speech := make([]float64, int(dur)+2)
	for i := range db {
		db[i] = -20
		speech[i] = -18
	}
	cuts := []float64{60, 120, 180, 240, 300, 360, 420, 480, 540}
	// 3s silence right before each cut (end-of-scene pause)
	for _, c := range cuts {
		for i := int(c) - 3; i < int(c); i++ {
			db[i] = -60
			speech[i] = -70
		}
	}
	units := buildSceneUnits(db, speech, cuts, dur, nil)
	if len(units) < 5 {
		t.Fatalf("want >=5 units, got %d: %+v", len(units), units)
	}
	if units[0].Start != 0 || units[len(units)-1].End != dur {
		t.Fatalf("units must tile [0, dur], got first %+v last %+v", units[0], units[len(units)-1])
	}
	for i, u := range units {
		if u.End-u.Start < 8 {
			t.Errorf("unit %d too short: %+v", i, u)
		}
		if i > 0 && units[i].Start != units[i-1].End {
			t.Errorf("gap/overlap between units %d and %d", i-1, i)
		}
		// every interior boundary is a cut or a quiet-run end
		if i > 0 {
			b := u.Start
			isCut := false
			for _, c := range cuts {
				if math.Abs(c-b) < 0.6 {
					isCut = true
				}
			}
			if !isCut && !(b > 0 && int(b) < len(db) && db[int(b)] < -48) {
				t.Errorf("unit boundary %.1f is neither a cut nor silence", b)
			}
		}
	}
}

// natokTimeline builds a synthetic 30-minute natok: irregular scenes
// (90-150s) with dialogue and a 5s pause at each scene end, plus one
// mid-scene pause. Returns db/speech arrays and the scene cuts.
func natokTimeline(t *testing.T) (db, speech []float64, cuts []float64, dur float64) {
	t.Helper()
	dur = 1800
	db = make([]float64, int(dur)+2)
	speech = make([]float64, int(dur)+2)
	for i := range db {
		db[i] = -60
		speech[i] = -70
	}
	cuts = []float64{95, 210, 300, 430, 560, 700, 850, 1000, 1150, 1300, 1450, 1620}
	bounds := append([]float64{0}, cuts...)
	bounds = append(bounds, dur)
	for i := 0; i+1 < len(bounds); i++ {
		s, e := bounds[i], bounds[i+1]
		for j := int(s) + 2; j < int(e)-5 && j < len(db); j++ {
			db[j] = -20
			speech[j] = -18
		}
	}
	// mid-scene pause inside the 700-850 scene: dialogue stops 770-773
	for j := 770; j < 773; j++ {
		db[j] = -60
		speech[j] = -70
	}
	return db, speech, cuts, dur
}

// TestPickStoryWholeScenes: the story summary must be built from WHOLE
// scenes — every segment starts and ends on a natural boundary (scene
// cut or silence), never mid-dialogue, and scenes play through before
// the next one begins.
func TestPickStoryWholeScenes(t *testing.T) {
	db, speech, cuts, dur := natokTimeline(t)
	segs := pickStorySegments(db, speech, cuts, dur, 5, nil, nil)
	if len(segs) < 3 {
		t.Fatalf("want >=3 segments, got %d: %+v", len(segs), segs)
	}
	total := 0.0
	for i, s := range segs {
		total += s.End - s.Start
		if s.End-s.Start < 8 {
			t.Errorf("segment %d too short: %+v", i, s)
		}
		if i > 0 {
			if s.Start < segs[i-1].End {
				t.Errorf("segments overlap: %+v then %+v", segs[i-1], s)
			}
			if s.Start <= segs[i-1].Start {
				t.Errorf("segments out of order: %+v", segs)
			}
		}
		// start must be 0, a scene cut, or inside silence (quiet-run end)
		if s.Start != 0 {
			isCut := false
			for _, c := range cuts {
				if math.Abs(c-s.Start) < 0.6 {
					isCut = true
				}
			}
			if !isCut && !(int(s.Start) < len(db) && db[int(s.Start)] < -48) {
				t.Errorf("segment %d starts mid-dialogue at %.1f (db %.0f)", i, s.Start, db[int(s.Start)])
			}
		}
		// end must be dur, a scene cut, or inside silence — never
		// mid-sentence: the second before the end must be quiet or
		// the end must be a cut
		if s.End != dur {
			isCut := false
			for _, c := range cuts {
				if math.Abs(c-s.End) < 0.6 {
					isCut = true
				}
			}
			if !isCut {
				e := int(s.End)
				if e >= len(db) || (db[e] >= -48 && e > 0 && db[e-1] >= -48) {
					t.Errorf("segment %d ends mid-dialogue at %.1f", i, s.End)
				}
			}
		}
	}
	if total < 150 || total > 390 {
		t.Errorf("total story length %.0fs not ~5min (150-390s)", total)
	}
	// coverage: the summary must span the story, not just the opening
	if segs[0].Start > 360 {
		t.Errorf("summary starts too late: %.0f", segs[0].Start)
	}
	if segs[len(segs)-1].End < 900 {
		t.Errorf("summary ends too early: %.0f — the story's second half is missing", segs[len(segs)-1].End)
	}
	t.Logf("whole-scene summary: %d segments, %.0fs total: %+v", len(segs), total, segs)
}

// TestPickReelsWholeScenes: reels (long-to-short) must also open and
// close on natural boundaries — a reel that starts mid-sentence is the
// same defect as a story summary cutting mid-scene. The fixture is
// line-level dialogue (5s lines, 2s pauses) like a real natok, so a
// boundary is always within reach.
func TestPickReelsWholeScenes(t *testing.T) {
	dur := 600.0
	db := make([]float64, int(dur)+2)
	speech := make([]float64, int(dur)+2)
	for i := range db {
		db[i] = -60
		speech[i] = -70
	}
	for s := 0.0; s < dur; s += 7 {
		for j := int(s); j < int(s)+5 && j < len(db); j++ {
			db[j] = -20
			speech[j] = -18
		}
	}
	cuts := []float64{150, 300, 450}
	segs := pickReelSegments(db, speech, cuts, dur, 30, 4, nil)
	if len(segs) != 4 {
		t.Fatalf("want 4 reels, got %d: %+v", len(segs), segs)
	}
	atCut := func(x float64) bool {
		for _, c := range cuts {
			if math.Abs(c-x) < 2.5 {
				return true
			}
		}
		return false
	}
	for i, s := range segs {
		if s.End-s.Start < 20 || s.End-s.Start > 45 {
			t.Errorf("reel %d length %.1fs not ~30s: %+v", i, s.End-s.Start, s)
		}
		if i > 0 && s.Start < segs[i-1].End-1 {
			t.Errorf("reels overlap: %+v then %+v", segs[i-1], s)
		}
		// start must be 0, a scene cut, or a line start (the second
		// before it is quiet) — never mid-line
		if s.Start != 0 && !atCut(s.Start) {
			si := int(s.Start)
			if si <= 0 || si >= len(db) || db[si-1] >= -48 {
				t.Errorf("reel %d starts mid-line at %.1f", i, s.Start)
			}
		}
		// end must be dur, a scene cut, or inside a pause
		if s.End != dur && !atCut(s.End) {
			e := int(s.End)
			if e >= len(db) || (db[e] >= -48 && e > 0 && db[e-1] >= -48) {
				t.Errorf("reel %d ends mid-line at %.1f", i, s.End)
			}
		}
	}
	t.Logf("whole-scene reels: %+v", segs)
}

// TestRefineSegmentNeverCrossesSceneCut: a silence dip after a scene
// cut must not pull the segment end past the cut.
func TestRefineSegmentNeverCrossesSceneCut(t *testing.T) {
	db := make([]float64, 122)
	for i := range db {
		db[i] = -20
	}
	for i := 55; i < 60; i++ {
		db[i] = -60 // silence dip AFTER the scene cut at 52
	}
	seg := refineSegment(segment{Start: 35, End: 50}, db, []float64{52}, 120)
	if seg.End > 52.5 {
		t.Errorf("end crossed the scene cut at 52 (silence at 55): got %.1f", seg.End)
	}
	if seg.End < 50 {
		t.Errorf("end moved backwards: got %.1f", seg.End)
	}
}

// TestNextNaturalBoundary: first cut wins; silence end is the fallback.
func TestNextNaturalBoundary(t *testing.T) {
	db := make([]float64, 122)
	for i := range db {
		db[i] = -20
	}
	for i := 40; i < 44; i++ {
		db[i] = -60
	}
	if got := nextNaturalBoundary(db, []float64{30, 90}, 20, 120); got != 30 {
		t.Errorf("want first cut 30, got %.1f", got)
	}
	if got := nextNaturalBoundary(db, nil, 20, 120); math.Abs(got-40.4) > 0.6 {
		t.Errorf("want silence end ~40.4, got %.1f", got)
	}
	if got := nextNaturalBoundary(db, nil, 110, 120); got != -1 {
		t.Errorf("want -1 past the end, got %.1f", got)
	}
}
