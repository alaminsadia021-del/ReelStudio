package main

import (
	"os/exec"
	"testing"
)

// The detected encoder (GPU if usable, else x264) must actually encode.
func TestDetectedEncoderWorks(t *testing.T) {
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	if _, err := exec.LookPath(ffmpegPath); err != nil {
		t.Skip("ffmpeg not available")
	}
	enc := detectEncoder()
	args := append([]string{"-y", "-f", "lavfi", "-i", "color=c=black:s=320x240:d=0.5:r=10"}, enc.args(22, "superfast", "0")...)
	args = append(args, "-f", "null", "-")
	cmd := exec.Command(ffmpegPath, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("encoder %s failed: %v\n%s", enc.name, err, out)
	}
	t.Logf("detected encoder: %s (%s)", enc.name, enc.label)
}
