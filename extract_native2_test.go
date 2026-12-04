package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFacebookParse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><head><meta property="og:title" content="FB নাটক"></head><body>
<script>{"playable_url":"https:\/\/video.xx.fbcdn.net\/v\/sd.mp4?oh=abc\u0026oe=123","playable_url_quality_hd":"https:\/\/video.xx.fbcdn.net\/v\/hd.mp4?oh=def"}</script>
</body></html>`))
	}))
	defer srv.Close()
	// point the extractor at the test server by temporarily treating it as facebook
	info, err := facebookStreamInfo(context.Background(), srv.URL+"/watch/?v=1")
	if err != nil {
		t.Fatalf("fb extract: %v", err)
	}
	if len(info.Formats) != 2 || info.Formats[0].Height != 720 {
		t.Fatalf("want HD first, got %+v", info.Formats)
	}
	if !strings.Contains(info.Formats[1].URL, "oh=abc&oe=123") {
		t.Errorf("url unescape wrong: %s", info.Formats[1].URL)
	}
}

func TestInstagramParse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><script>{"video_url":"https:\/\/scontent.cdninstagram.com\/v\/reel.mp4?stp=dst\u0026efg=xyz"}</script></body></html>`))
	}))
	defer srv.Close()
	info, err := instagramStreamInfo(context.Background(), srv.URL+"/reel/ABC123/")
	if err != nil {
		t.Fatalf("ig extract: %v", err)
	}
	if len(info.Formats) != 1 || !strings.Contains(info.Formats[0].URL, "stp=dst&efg=xyz") {
		t.Fatalf("bad formats: %+v", info.Formats)
	}
}

func TestTikTokParse(t *testing.T) {
	payload := map[string]any{
		"__DEFAULT_SCOPE__": map[string]any{
			"webapp.video-detail": map[string]any{
				"itemInfo": map[string]any{
					"itemStruct": map[string]any{
						"desc": "টিকটক নাটক",
						"video": map[string]any{
							"playAddr":     "https://v16-webapp.tiktok.com/video/play.mp4",
							"downloadAddr": "https://v16-webapp.tiktok.com/video/dl.mp4",
							"duration":     95,
							"bitrateInfo": []any{
								map[string]any{"PlayAddr": map[string]any{"UrlList": []string{"https://v16-webapp.tiktok.com/video/hd.mp4"}}},
							},
						},
					},
				},
			},
		},
	}
	b, _ := json.Marshal(payload)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><head><script id="__UNIVERSAL_DATA_FOR_REHYDRATION__" type="application/json">` + string(b) + `</script></head></html>`))
	}))
	defer srv.Close()
	info, err := tiktokStreamInfo(context.Background(), srv.URL+"/@user/video/123")
	if err != nil {
		t.Fatalf("tiktok extract: %v", err)
	}
	if info.Duration != 95 || len(info.Formats) < 2 {
		t.Fatalf("bad info: dur=%v formats=%+v", info.Duration, info.Formats)
	}
	if info.Formats[0].URL != "https://v16-webapp.tiktok.com/video/hd.mp4" {
		t.Errorf("want bitrateInfo first, got %s", info.Formats[0].URL)
	}
}

func TestInnertubeParse(t *testing.T) {
	fixture := `{
	  "playabilityStatus": {"status": "OK"},
	  "streamingData": {
	    "formats": [{"itag": 18, "url": "https://rr.googlevideo.com/combined18", "mimeType": "video/mp4; codecs=\"avc1.42001E, mp4a.40.2\"", "bitrate": 500000, "width": 640, "height": 360}],
	    "adaptiveFormats": [
	      {"itag": 136, "url": "https://rr.googlevideo.com/v720", "mimeType": "video/mp4; codecs=\"avc1.4D401F\"", "bitrate": 2000000, "width": 1280, "height": 720},
	      {"itag": 140, "url": "https://rr.googlevideo.com/a140", "mimeType": "audio/mp4; codecs=\"mp4a.40.2\"", "bitrate": 128000},
	      {"itag": 999, "mimeType": "video/mp4; codecs=\"avc1\"", "bitrate": 9000000, "height": 2160, "signatureCipher": "s=abc"}
	    ]
	  },
	  "videoDetails": {"title": "টেস্ট ভিডিও", "lengthSeconds": "754", "isLive": false, "shortDescription": "0:00 শুরু\n5:00 মাঝ\n10:00 শেষ"},
	  "captions": {"playerCaptionsTracklistRenderer": {"captionTracks": [
	    {"baseUrl": "https://www.youtube.com/api/timedtext?v=x&lang=en", "languageCode": "en", "kind": "asr"},
	    {"baseUrl": "https://www.youtube.com/api/timedtext?v=x&lang=bn", "languageCode": "bn"}
	  ]}}
	}`
	var pr innertubePlayer
	if err := json.Unmarshal([]byte(fixture), &pr); err != nil {
		t.Fatal(err)
	}
	info, err := pr.toStreamInfo()
	if err != nil {
		t.Fatal(err)
	}
	if info.Title != "টেস্ট ভিডিও" || info.Duration != 754 {
		t.Errorf("bad meta: %+v", info)
	}
	if len(info.Formats) != 3 {
		t.Fatalf("want 3 formats (cipher-only skipped), got %d", len(info.Formats))
	}
	if len(info.Chapters) != 3 {
		t.Errorf("want 3 chapters, got %v", info.Chapters)
	}
	v, a := info.renderFormats(720)
	if v != "https://rr.googlevideo.com/v720" || a != "https://rr.googlevideo.com/a140" {
		t.Errorf("renderFormats = (%s,%s)", v, a)
	}
	tr := pickCaptionTrack(pr.Captions.Renderer.Tracks, "bn")
	if tr == nil || tr.LanguageCode != "bn" {
		t.Errorf("caption pick wrong: %+v", tr)
	}
}

func TestURLClassifiers(t *testing.T) {
	cases := []struct {
		url  string
		want string
	}{
		{"https://www.facebook.com/watch/?v=123", "fb"},
		{"https://fb.watch/abc123/", "fb"},
		{"https://m.facebook.com/reel/123", "fb"},
		{"https://www.instagram.com/reel/Cxyz/", "ig"},
		{"https://www.tiktok.com/@user/video/123", "tt"},
		{"https://vm.tiktok.com/ZMabc/", "tt"},
		{"https://youtu.be/abc123", "yt"},
		{"https://example.com/video.mp4", "direct"},
	}
	for _, c := range cases {
		got := "generic"
		switch {
		case isYouTubeURL(c.url):
			got = "yt"
		case isFacebookURL(c.url):
			got = "fb"
		case isInstagramURL(c.url):
			got = "ig"
		case isTikTokURL(c.url):
			got = "tt"
		case isDirectMediaURL(c.url):
			got = "direct"
		}
		if got != c.want {
			t.Errorf("%s classified %s, want %s", c.url, got, c.want)
		}
	}
}
