package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseCodecs(t *testing.T) {
	cases := []struct {
		mime         string
		wantV, wantA string
	}{
		{`video/mp4; codecs="avc1.640028, mp4a.40.2"`, "avc1", "mp4a"},
		{`video/webm; codecs="vp9"`, "vp9", ""},
		{`video/mp4; codecs="av01.0.08M.08"`, "av01", ""},
		{`audio/mp4; codecs="mp4a.40.2"`, "", "mp4a"},
		{`audio/webm; codecs="opus"`, "", "opus"},
	}
	for _, c := range cases {
		v, a := parseCodecs(c.mime)
		if v != c.wantV || a != c.wantA {
			t.Errorf("parseCodecs(%q) = (%q,%q), want (%q,%q)", c.mime, v, a, c.wantV, c.wantA)
		}
	}
}

func TestIsYouTubeURL(t *testing.T) {
	yes := []string{
		"https://www.youtube.com/watch?v=abc123",
		"https://youtu.be/abc123",
		"https://m.youtube.com/watch?v=abc123",
		"https://www.youtube.com/live/abc123",
	}
	no := []string{
		"https://www.facebook.com/watch/?v=1",
		"https://example.com/youtube.com.mp4",
		"https://notyoutube.com/watch",
	}
	for _, u := range yes {
		if !isYouTubeURL(u) {
			t.Errorf("isYouTubeURL(%q) = false, want true", u)
		}
	}
	for _, u := range no {
		if isYouTubeURL(u) {
			t.Errorf("isYouTubeURL(%q) = true, want false", u)
		}
	}
}

func TestParseDescriptionChapters(t *testing.T) {
	desc := "আমার নাটক\n\n0:00 শুরু\n12:30 মাঝখান\n1:05:00 শেষ অংশ\nধন্যবাদ"
	ch := parseDescriptionChapters(desc, 5400)
	if len(ch) != 3 {
		t.Fatalf("want 3 chapters, got %d (%v)", len(ch), ch)
	}
	if ch[1].Start != 750 || ch[2].Start != 3900 || ch[2].End != 5400 {
		t.Errorf("chapter times wrong: %+v", ch)
	}
	if got := parseDescriptionChapters("no chapters here", 100); got != nil {
		t.Errorf("want nil, got %v", got)
	}
}

func TestGenericScrape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><meta property="og:title" content="টেস্ট নাটক">
<meta property="og:video" content="https://cdn.example.com/v/movie.mp4?x=1&amp;y=2">
</head><body><script>var u="https:\/\/cdn.example.com\/hls\/main.m3u8";</script></body></html>`))
	}))
	defer srv.Close()
	info, err := genericScrapeInfo(context.Background(), srv.URL+"/watch")
	if err != nil {
		t.Fatalf("scrape failed: %v", err)
	}
	if info.Title != "টেস্ট নাটক" {
		t.Errorf("title = %q", info.Title)
	}
	if len(info.Formats) == 0 || info.Formats[0].URL != "https://cdn.example.com/hls/main.m3u8" {
		t.Errorf("want m3u8 first, got %+v", info.Formats)
	}
}

func TestDirectStreamInfo(t *testing.T) {
	info := directStreamInfo("https://cdn.example.com/movie.mp4")
	if len(info.Formats) != 1 || !info.Formats[0].combined() || !info.HasAudio {
		t.Errorf("direct info wrong: %+v", info)
	}
	if !isDirectMediaURL("https://x.com/a/b.MP4?token=1") {
		t.Error("mp4 with query should be direct")
	}
	if isDirectMediaURL("https://x.com/watch?v=1") {
		t.Error("watch page should not be direct")
	}
}
