package main

// Hardware video encoding: rendering is the slowest phase, and a GPU
// encoder (NVENC / QuickSync / AMF) is 5–20x faster than x264 on CPU.
// The first encoder that passes a tiny test encode is used; x264 is the
// fallback. Detection runs once (kicked off at startup).

import (
	"context"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

type videoEncoder struct {
	name  string // nvenc | qsv | amf | x264
	label string
}

var (
	encOnce     sync.Once
	encDetected videoEncoder
)

func detectEncoder() videoEncoder {
	encOnce.Do(func() { encDetected = probeEncoder() })
	return encDetected
}

func encoderLabel() string {
	return detectEncoder().label
}

func probeEncoder() videoEncoder {
	x264 := videoEncoder{"x264", "CPU (x264)"}
	if ffmpegPath == "" {
		return x264
	}
	candidates := []struct {
		enc  videoEncoder
		args []string
	}{
		{videoEncoder{"mediacodec", "GPU — ফোনের হার্ডওয়্যার এনকোডার"}, []string{"-c:v", "h264_mediacodec", "-b:v", "6M"}},
		{videoEncoder{"nvenc", "GPU — NVIDIA NVENC"}, []string{"-c:v", "h264_nvenc", "-preset", "p4", "-cq", "22", "-b:v", "0"}},
		{videoEncoder{"qsv", "GPU — Intel QuickSync"}, []string{"-c:v", "h264_qsv", "-preset", "veryfast", "-global_quality", "22"}},
		{videoEncoder{"amf", "GPU — AMD AMF"}, []string{"-c:v", "h264_amf", "-quality", "speed", "-rc", "cqp", "-qp_i", "22", "-qp_p", "22"}},
	}
	for _, c := range candidates {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		args := append([]string{"-y", "-f", "lavfi", "-i", "color=c=black:s=320x240:d=0.5:r=10"}, c.args...)
		args = append(args, "-f", "null", "-")
		cmd := exec.CommandContext(ctx, ffmpegPath, args...)
		hideWindow(cmd)
		err := cmd.Run()
		cancel()
		if err == nil {
			return c.enc
		}
	}
	return x264
}

// args returns encoder arguments for the given quality (crf-like value;
// lower = better). preset/threads apply to x264 only.
func (e videoEncoder) args(crf int, preset, threads string) []string {
	c := strconv.Itoa(crf)
	switch e.name {
	case "mediacodec":
		br := "6M"
		switch {
		case crf <= 20:
			br = "10M"
		case crf <= 22:
			br = "7M"
		case crf >= 25:
			br = "4M"
		}
		return []string{"-c:v", "h264_mediacodec", "-b:v", br}
	case "nvenc":
		return []string{"-c:v", "h264_nvenc", "-preset", "p4", "-cq", c, "-b:v", "0", "-profile:v", "high"}
	case "qsv":
		return []string{"-c:v", "h264_qsv", "-preset", "veryfast", "-global_quality", c, "-profile:v", "high"}
	case "amf":
		return []string{"-c:v", "h264_amf", "-quality", "speed", "-rc", "cqp", "-qp_i", c, "-qp_p", c}
	default:
		return []string{"-c:v", "libx264", "-preset", preset, "-crf", c, "-threads", threads}
	}
}
