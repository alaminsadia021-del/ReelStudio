package main

import "testing"

func TestResolveStoryMins(t *testing.T) {
	cases := []struct {
		dur float64
		req int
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
	if av != "https://x/c360" || aa != "" {
		t.Errorf("analysisFormats = %q,%q want c360 combined", av, aa)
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
