package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Audio-first analysis: pair stream (separate video+audio URLs) must
// analyze audio only, find dialogue zones, and refineWithScenes must
// recover scene cuts around boundaries.
func TestAnalyzeAudioOnlyStream(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	dir := t.TempDir()
	// 120s: scene changes at 30/60/90; dialogue tones 35-55 and 95-115
	gen := exec.Command("ffmpeg", "-y", "-v", "error",
		"-f", "lavfi", "-i", "color=c=red:s=320x180:r=10:d=30",
		"-f", "lavfi", "-i", "color=c=green:s=320x180:r=10:d=30",
		"-f", "lavfi", "-i", "color=c=blue:s=320x180:r=10:d=30",
		"-f", "lavfi", "-i", "color=c=yellow:s=320x180:r=10:d=30",
		"-f", "lavfi", "-i", "sine=frequency=650:sample_rate=48000:d=20",
		"-f", "lavfi", "-i", "sine=frequency=720:sample_rate=48000:d=20",
		"-filter_complex", "[0][1][2][3]concat=n=4:v=1:a=0[v];[4:a]tremolo=f=4:d=0.8,volume=0.5,adelay=35000|35000[d1];[5:a]tremolo=f=5:d=0.8,volume=0.5,adelay=95000|95000[d2];[d1][d2]amix=inputs=2:duration=longest:normalize=0,atrim=0:120[a]",
		"-map", "[v]", "-map", "[a]", "-c:v", "libx264", "-preset", "veryfast", "-c:a", "aac", filepath.Join(dir, "v.mp4"))
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("gen media: %v %s", err, out)
	}
	// separate audio-only file
	gen2 := exec.Command("ffmpeg", "-y", "-v", "error", "-i", filepath.Join(dir, "v.mp4"), "-vn", "-c:a", "aac", filepath.Join(dir, "a.m4a"))
	if out, err := gen2.CombinedOutput(); err != nil {
		t.Fatalf("gen audio: %v %s", err, out)
	}
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer srv.Close()
	ms := &mediaSource{videoURL: srv.URL + "/v.mp4", audioURL: srv.URL + "/a.m4a", hasAudio: true, dur: 120}
	jobDir := filepath.Join(dir, "job")
	_ = os.MkdirAll(jobDir, 0o755)
	scenes, energy, speech, err := analyzeMedia(context.Background(), ms, 120, jobDir, 8, nil)
	if err != nil {
		t.Fatalf("analyzeMedia: %v", err)
	}
	if len(scenes) != 0 {
		t.Errorf("audio-only analysis should return no scenes, got %v", scenes)
	}
	if energy[45] < -40 || speech[45] < -40 {
		t.Errorf("dialogue zone energy too low at 45s: e=%v s=%v", energy[45], speech[45])
	}
	if energy[10] > -50 {
		t.Errorf("silence zone energy too high at 10s: %v", energy[10])
	}
	segs := pickReelSegments(energy, speech, nil, 120, 20, 4, nil)
	if len(segs) == 0 {
		t.Fatal("no segments picked")
	}
	refined, cuts := refineWithScenes(context.Background(), ms, segs, energy, 120, jobDir)
	if len(cuts) == 0 {
		t.Error("refineWithScenes found no cuts")
	}
	if len(refined) == 0 {
		t.Error("refineWithScenes dropped all segments")
	}
	for _, sg := range refined {
		if sg.Start < 25 && sg.End > 65 {
			t.Errorf("segment spans silence: %+v", sg)
		}
	}
}
