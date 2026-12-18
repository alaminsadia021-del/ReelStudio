package main

import (
	"context"
	"os"
	"testing"
	"time"
)

// Live probe, only runs with RS_LIVE_PROBE=1.
func TestLiveProbe(t *testing.T) {
	if os.Getenv("RS_LIVE_PROBE") != "1" {
		t.Skip("set RS_LIVE_PROBE=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	urls := []string{
		"https://youtu.be/dQw4w9WgXcQ",
		"https://www.tiktok.com/@tiktok/video/7106594312292453675",
		"https://www.facebook.com/watch/?v=10153231379946729",
	}
	for _, u := range urls {
		info, err := fetchStreamInfoNative(ctx, u)
		if err != nil {
			t.Logf("PROBE %s -> ERR %v", u, err)
			continue
		}
		t.Logf("PROBE %s -> title=%q dur=%.0f formats=%d first=%s", u, info.Title, info.Duration, len(info.Formats), firstN(info.Formats[0].URL, 90))
	}

	// Innertube directly
	info, err := youtubeViaInnertube(ctx, "dQw4w9WgXcQ")
	if err != nil {
		t.Logf("PROBE innertube -> ERR %v", err)
	} else {
		t.Logf("PROBE innertube -> title=%q formats=%d", info.Title, len(info.Formats))
	}

	// DoH resolver directly
	ips, err := dohLookup(ctx, "www.youtube.com")
	t.Logf("PROBE doh -> ips=%v err=%v", ips, err)
}

func firstN(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
