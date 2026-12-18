package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Long Bengali subtitle must never be cut mid-sentence: the font shrinks
// until it fits in 4 lines and wrapText keeps all words (up to 5 lines).
func TestCaptionFontSizeFitsLongSubtitle(t *testing.T) {
	storyTestSetup(t)
	text := "একদিন নাতি জিজ্ঞেস করল — দাদি, আয়নার সামনে দাঁড়িয়ে তুমি কী ভাবছো বলো তো আমাকে"
	// Narrow width forces the shrink path: at fs 45 this needs 5+ lines.
	fs := captionFontSize(text, 45, 320, 4)
	lines := wrapText(text, fs, 320)
	if len(lines) > 4 {
		t.Fatalf("want <=4 lines, got %d (fs=%d): %v", len(lines), fs, lines)
	}
	joined := strings.Join(lines, " ")
	for _, w := range strings.Fields(text) {
		if !strings.Contains(joined, w) {
			t.Errorf("word %q lost from wrapped subtitle: %v", w, lines)
		}
	}
	if fs >= 45 {
		t.Errorf("font did not shrink for a long line (fs=%d)", fs)
	}
}

func TestWrapTextKeepsFiveLines(t *testing.T) {
	storyTestSetup(t)
	text := strings.Repeat("দাদি গল্প বললেন ", 12)
	lines := wrapText(text, 40, 300)
	if len(lines) < 4 {
		t.Fatalf("want >=4 lines for very long text, got %d", len(lines))
	}
	if len(lines) > 5 {
		t.Fatalf("want <=5 lines, got %d", len(lines))
	}
}

// A TTS engine that cannot start must report the real cause, not a bare
// "ভয়েস বানানো যায়নি:" (the exact message Al saw on his phone).
func TestSynthVoiceErrorIncludesCause(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "espeak-ng")
	if err := os.WriteFile(bad, []byte("not an executable"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("RS_ESPEAK")
	os.Setenv("RS_ESPEAK", bad)
	defer os.Setenv("RS_ESPEAK", old)
	ttsEngineOnce.done = false
	ttsEngineOnce.path = ""
	defer func() { ttsEngineOnce.done = false; ttsEngineOnce.path = "" }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := synthVoice(ctx, storyVoiceByID("nari"), "একদিন নাতি জিজ্ঞেস করল", filepath.Join(dir, "out.wav"))
	if err == nil {
		t.Fatal("want an error for a non-executable engine")
	}
	if strings.HasSuffix(err.Error(), "ভয়েস বানানো যায়নি:") || strings.HasSuffix(strings.TrimSpace(err.Error()), "ভয়েস বানানো যায়নি:") {
		t.Fatalf("error must include the cause, got bare message: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "permission denied") && !strings.Contains(err.Error(), "exec format") && !strings.Contains(err.Error(), "no such file") {
		t.Errorf("error should name the exec failure, got: %q", err.Error())
	}
}

// A failed native download must name the real cause (403 / 404 / network /
// format), not the old bare "ডাউনলোড ব্যর্থ" with nothing after it.
func TestFriendlyFFmpegDownloadError(t *testing.T) {
	cases := []struct {
		stderr string
		want   string
	}{
		{"[https @ 0x123] Server returned 403 Forbidden (access denied)", "403"},
		{"[https @ 0x123] Server returned 404 Not Found", "404"},
		{"Connection reset by peer", "ইন্টারনেট"},
		{"Invalid data found when processing input", "ফরম্যাট"},
		{"", "ডাউনলোড ব্যর্থ"},
	}
	for _, c := range cases {
		got := friendlyFFmpegDownloadError(c.stderr, nil)
		if !strings.Contains(got, c.want) {
			t.Errorf("stderr %q: got %q, want it to contain %q", c.stderr, got, c.want)
		}
		if got == "ডাউনলোড ব্যর্থ — লিংকটি আবার চেষ্টা করুন" && c.stderr != "" {
			t.Errorf("stderr %q: got the old bare message", c.stderr)
		}
	}
}
