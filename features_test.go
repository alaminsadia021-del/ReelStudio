package main

import (
	"strings"
	"testing"
)

func TestParseSubtitlesSRT(t *testing.T) {
	srt := "1\n00:00:01,000 --> 00:00:04,000\nআমি তোমাকে ভালোবাসি\n\n2\n00:00:05,500 --> 00:00:08,000\nসত্যি বলছো?\n"
	cues := parseSubtitles(srt)
	if len(cues) != 2 {
		t.Fatalf("want 2 cues, got %d", len(cues))
	}
	if cues[0].Start != 1 || cues[0].End != 4 {
		t.Fatalf("bad timing: %+v", cues[0])
	}
	if !strings.Contains(cues[0].Text, "ভালোবাসি") {
		t.Fatalf("bad text: %q", cues[0].Text)
	}
}

func TestParseSubtitlesVTT(t *testing.T) {
	vtt := "WEBVTT\n\n00:00:01.000 --> 00:00:03.000\n<c>হ্যালো</c> সবাই\n\n00:00:03.000 --> 00:00:05.000\nহ্যালো সবাই\n"
	cues := parseSubtitles(vtt)
	if len(cues) != 1 {
		t.Fatalf("rolling duplicate should merge, got %d cues", len(cues))
	}
	if cues[0].End != 5 {
		t.Fatalf("merged end should be 5, got %v", cues[0].End)
	}
}

func TestGenerateCaptions(t *testing.T) {
	caps := generateCaptions("গল্পটা প্রেমের | New Natok 2026", "প্রেম ভালোবাসা প্রেম গল্প", "YouTube", "রিলস 1", 42)
	if len(caps) != 3 {
		t.Fatalf("want 3 captions, got %d", len(caps))
	}
	if !strings.Contains(caps[0], "#shorts") || !strings.Contains(caps[0], "#banglanatok") {
		t.Fatalf("missing hashtags: %q", caps[0])
	}
	if !strings.Contains(caps[0], "গল্পটা প্রেমের") {
		t.Fatalf("title missing: %q", caps[0])
	}
}

func TestKeepIntervals(t *testing.T) {
	sil := []interval{{10, 15}, {30, 32}}
	keeps := keepIntervals(sil, 40)
	if len(keeps) != 3 {
		t.Fatalf("want 3 keeps, got %v", keeps)
	}
	total := 0.0
	for _, k := range keeps {
		total += k.End - k.Start
	}
	if total > 34 || total < 32 {
		t.Fatalf("kept total should be ~33.5, got %v", total)
	}
}
