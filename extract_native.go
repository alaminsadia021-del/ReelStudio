package main

// Native stream extraction for platforms without yt-dlp (Android):
// YouTube (kkdai client + Innertube multi-client fallback), Facebook,
// Instagram, TikTok, direct media links, and a generic page scrape.
// The desktop build keeps using yt-dlp whenever it is available; this
// path only runs when it is not.
//
// The HTTP client here is built for hostile mobile networks: it carries
// a bundled CA bundle (some Android builds give Go no system roots) and
// falls back to DNS-over-HTTPS when the carrier blocks normal DNS.

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	youtube "github.com/kkdai/youtube/v2"
)

//go:embed cacert.pem
var bundledCAs []byte

const nativeUA = "Mozilla/5.0 (Linux; Android 13; Pixel 7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Mobile Safari/537.36"
const desktopUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36"

// ---------- HTTP client with CA pool + DoH DNS fallback ----------

var (
	nativeClientOnce sync.Once
	nativeClient     *http.Client
	dohCacheMu       sync.Mutex
	dohCache         = map[string]dohEntry{}
)

type dohEntry struct {
	ips []string
	at  time.Time
}

func nativeHTTPClient() *http.Client {
	nativeClientOnce.Do(func() {
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		pool.AppendCertsFromPEM(bundledCAs)
		tr := &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			TLSClientConfig:     &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			DialContext:         nativeDialContext,
			MaxIdleConns:        10,
			IdleConnTimeout:     60 * time.Second,
			TLSHandshakeTimeout: 15 * time.Second,
			ForceAttemptHTTP2:   true,
		}
	// Total timeout: previously the client had NO overall timeout, so
	// a server that accepts the connection and then never sends data
	// (a tarpit / stalled Facebook page) blocked the extractor — and
	// the job — forever. 60s bounds any single request.
	nativeClient = &http.Client{Transport: tr, Timeout: 60 * time.Second}
	})
	return nativeClient
}

func nativeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 12 * time.Second}
	conn, err := d.DialContext(ctx, network, addr)
	if err == nil {
		return conn, nil
	}
	host, port, serr := net.SplitHostPort(addr)
	if serr != nil || net.ParseIP(host) != nil {
		return nil, err
	}
	ips, derr := dohLookup(ctx, host)
	if derr != nil || len(ips) == 0 {
		return nil, err
	}
	var lastErr error
	for _, ip := range ips {
		conn, err = d.DialContext(ctx, network, net.JoinHostPort(ip, port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// dohLookup resolves a hostname via DNS-over-HTTPS (Cloudflare, then
// Google), bypassing carrier DNS blocking. Results are cached 5 min.
func dohLookup(ctx context.Context, host string) ([]string, error) {
	dohCacheMu.Lock()
	if e, ok := dohCache[host]; ok && time.Since(e.at) < 5*time.Minute {
		dohCacheMu.Unlock()
		return e.ips, nil
	}
	dohCacheMu.Unlock()

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(bundledCAs)
	client := &http.Client{
		Timeout: 8 * time.Second,
		Transport: &http.Transport{
			Proxy:           http.ProxyFromEnvironment,
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			DialContext:     (&net.Dialer{Timeout: 8 * time.Second}).DialContext,
		},
	}
	endpoints := []string{
		"https://1.1.1.1/dns-query?name=%s&type=%s",
		"https://8.8.8.8/resolve?name=%s&type=%s",
	}
	var ips []string
	for _, typ := range []string{"A", "AAAA"} {
		for _, ep := range endpoints {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet,
				fmt.Sprintf(ep, url.QueryEscape(host), typ), nil)
			if err != nil {
				continue
			}
			req.Header.Set("Accept", "application/dns-json")
			resp, err := client.Do(req)
			if err != nil {
				continue
			}
			var body struct {
				Answer []struct {
					Type int    `json:"type"`
					Data string `json:"data"`
				} `json:"Answer"`
			}
			derr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body)
			resp.Body.Close()
			if derr != nil {
				continue
			}
			got := false
			for _, a := range body.Answer {
				if (typ == "A" && a.Type == 1) || (typ == "AAAA" && a.Type == 28) {
					if net.ParseIP(a.Data) != nil {
						ips = append(ips, a.Data)
						got = true
					}
				}
			}
			if got {
				break
			}
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("DNS lookup failed for %s", host)
	}
	dohCacheMu.Lock()
	dohCache[host] = dohEntry{ips: ips, at: time.Now()}
	dohCacheMu.Unlock()
	return ips, nil
}

func nativeGET(ctx context.Context, rawURL string, headers map[string]string, limit int64) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", nativeUA)
	req.Header.Set("Accept-Language", "bn,en;q=0.8")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := nativeHTTPClient().Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, "", err
	}
	final := rawURL
	if resp.Request != nil && resp.Request.URL != nil {
		final = resp.Request.URL.String()
	}
	return b, final, nil
}

// ---------- URL classification ----------

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func isYouTubeURL(raw string) bool {
	h := hostOf(raw)
	return h == "youtu.be" || h == "youtube.com" || strings.HasSuffix(h, ".youtube.com") ||
		h == "youtube-nocookie.com" || strings.HasSuffix(h, ".youtube-nocookie.com")
}

func isFacebookURL(raw string) bool {
	h := hostOf(raw)
	return h == "fb.watch" || h == "facebook.com" || strings.HasSuffix(h, ".facebook.com") ||
		h == "fb.com" || strings.HasSuffix(h, ".fb.com")
}

func isInstagramURL(raw string) bool {
	h := hostOf(raw)
	return h == "instagram.com" || strings.HasSuffix(h, ".instagram.com")
}

func isTikTokURL(raw string) bool {
	h := hostOf(raw)
	return h == "tiktok.com" || strings.HasSuffix(h, ".tiktok.com")
}

var directMediaExts = []string{".mp4", ".m4v", ".mov", ".webm", ".mkv", ".m3u8", ".mpd", ".mp3", ".m4a", ".aac", ".ogg", ".opus"}

func isDirectMediaURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	p := strings.ToLower(u.Path)
	for _, e := range directMediaExts {
		if strings.HasSuffix(p, e) {
			return true
		}
	}
	return false
}

func fetchStreamInfoNative(ctx context.Context, rawURL string) (*streamInfo, error) {
	switch {
	case isYouTubeURL(rawURL):
		return youtubeStreamInfo(ctx, rawURL)
	case isFacebookURL(rawURL):
		if info, err := facebookStreamInfo(ctx, rawURL); err == nil {
			return info, nil
		} else {
			log.Printf("native extract facebook: %v", err)
		}
	case isInstagramURL(rawURL):
		if info, err := instagramStreamInfo(ctx, rawURL); err == nil {
			return info, nil
		} else {
			log.Printf("native extract instagram: %v", err)
		}
	case isTikTokURL(rawURL):
		if info, err := tiktokStreamInfo(ctx, rawURL); err == nil {
			return info, nil
		} else {
			log.Printf("native extract tiktok: %v", err)
		}
	case isDirectMediaURL(rawURL):
		return directStreamInfo(rawURL), nil
	}
	return genericScrapeInfo(ctx, rawURL)
}

func directStreamInfo(rawURL string) *streamInfo {
	proto := "https"
	if strings.Contains(strings.ToLower(rawURL), ".m3u8") {
		proto = "m3u8_native"
	}
	return &streamInfo{
		Formats:  []ytFormat{{URL: rawURL, Protocol: proto}},
		HasAudio: true,
		Headers:  map[string]string{"User-Agent": nativeUA},
	}
}

// ---------- shared helpers ----------

func parseCodecs(mime string) (vcodec, acodec string) {
	codecs := ""
	if i := strings.Index(mime, "codecs="); i >= 0 {
		codecs = strings.Trim(mime[i+len("codecs="):], "\" ")
	}
	for _, c := range strings.Split(codecs, ",") {
		c = strings.TrimSpace(c)
		switch {
		case strings.HasPrefix(c, "avc1"), strings.HasPrefix(c, "avc3"):
			vcodec = "avc1"
		case strings.HasPrefix(c, "vp9"), strings.HasPrefix(c, "vp09"):
			vcodec = "vp9"
		case strings.HasPrefix(c, "av01"):
			vcodec = "av01"
		case strings.HasPrefix(c, "mp4a"):
			acodec = "mp4a"
		case strings.HasPrefix(c, "opus"):
			acodec = "opus"
		case strings.HasPrefix(c, "ec-3"), strings.HasPrefix(c, "ac-3"):
			acodec = "ac3"
		}
	}
	if strings.HasPrefix(mime, "audio/") && acodec == "" {
		acodec = "audio"
	}
	return vcodec, acodec
}

// jsonUnescape turns a JSON-escaped URL fragment back into a plain URL.
func jsonUnescape(s string) string {
	var out string
	if err := json.Unmarshal([]byte(`"`+s+`"`), &out); err == nil {
		s = out
	}
	s = strings.ReplaceAll(s, `\/`, "/")
	s = strings.ReplaceAll(s, `\u0026`, "&")
	s = strings.ReplaceAll(s, "&amp;", "&")
	return s
}

var chapterLineRe = regexp.MustCompile(`(?m)^\s*(?:(\d+):)?(\d{1,2}):(\d{2})\s*[-–—:.]?\s+(.+)$`)

// parseDescriptionChapters extracts YouTube description chapters
// ("0:00 Intro" lines) when at least three are present.
func parseDescriptionChapters(desc string, dur float64) []chapterRange {
	var starts []float64
	var titles []string
	for _, m := range chapterLineRe.FindAllStringSubmatch(desc, -1) {
		h, _ := strconv.Atoi(m[1])
		mi, _ := strconv.Atoi(m[2])
		s, _ := strconv.Atoi(m[3])
		t := float64(h*3600 + mi*60 + s)
		if dur > 0 && t >= dur {
			continue
		}
		if len(starts) > 0 && t <= starts[len(starts)-1] {
			continue
		}
		starts = append(starts, t)
		titles = append(titles, strings.TrimSpace(m[4]))
	}
	if len(starts) < 3 || starts[0] != 0 {
		return nil
	}
	var out []chapterRange
	for i, st := range starts {
		end := dur
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		out = append(out, chapterRange{Start: st, End: end, Title: titles[i]})
	}
	return out
}

// ---------- YouTube ----------

func youtubeFailReason(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	switch {
	case strings.Contains(s, "Sign in to confirm"), strings.Contains(s, "LOGIN_REQUIRED"), strings.Contains(s, "not a bot"):
		return "YouTube এই নেটওয়ার্ক থেকে যাচাই চাইছে — অন্য নেটওয়ার্ক/Wi-Fi দিয়ে চেষ্টা করুন"
	case strings.Contains(s, "private"), strings.Contains(s, "Private"):
		return "ভিডিওটি প্রাইভেট"
	case strings.Contains(s, "age"), strings.Contains(s, "Age"):
		return "ভিডিওটি বয়স-সীমাবদ্ধ"
	case strings.Contains(s, "unavailable"), strings.Contains(s, "removed"), strings.Contains(s, "not found"):
		return "ভিডিওটি পাওয়া যাচ্ছে না (সরানো/বন্ধ হতে পারে)"
	case strings.Contains(s, "certificate"), strings.Contains(s, "tls"), strings.Contains(s, "TLS"):
		return "নেটওয়ার্কের নিরাপত্তা যাচাই ব্যর্থ — ইন্টারনেট সংযোগ দেখুন"
	case strings.Contains(s, "no such host"), strings.Contains(s, "DNS"):
		return "ইন্টারনেট সংযোগ পাওয়া যাচ্ছে না"
	}
	return ""
}

func youtubeStreamInfo(ctx context.Context, rawURL string) (*streamInfo, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		info, err := youtubeViaKkdai(ctx, rawURL)
		if err == nil {
			return info, nil
		}
		lastErr = err
		log.Printf("native extract youtube kkdai attempt %d: %v", attempt+1, err)
	}
	id := youtubeVideoID(rawURL)
	if id != "" {
		info, err := youtubeViaInnertube(ctx, id)
		if err == nil {
			return info, nil
		}
		log.Printf("native extract youtube innertube: %v", err)
		if lastErr == nil {
			lastErr = err
		}
	}
	reason := youtubeFailReason(lastErr)
	if reason != "" {
		return nil, fmt.Errorf("YouTube ভিডিওর তথ্য পাওয়া যায়নি — %s", reason)
	}
	return nil, fmt.Errorf("YouTube ভিডিওর তথ্য পাওয়া যায়নি — লিংকটি ঠিক আছে কিনা দেখুন, অথবা ভিডিও ফাইল আপলোড করুন")
}

func youtubeViaKkdai(ctx context.Context, rawURL string) (*streamInfo, error) {
	client := youtube.Client{HTTPClient: nativeHTTPClient()}
	video, err := client.GetVideoContext(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	info := &streamInfo{
		Title:    video.Title,
		Duration: video.Duration.Seconds(),
		Headers:  map[string]string{"User-Agent": nativeUA},
		Chapters: parseDescriptionChapters(video.Description, video.Duration.Seconds()),
	}
	if video.HLSManifestURL != "" {
		info.IsLive = true
		info.Formats = append(info.Formats, ytFormat{URL: video.HLSManifestURL, Protocol: "m3u8_native"})
		info.HasAudio = true
		return info, nil
	}
	for _, f := range video.Formats {
		if !strings.HasPrefix(f.MimeType, "video/") && !strings.HasPrefix(f.MimeType, "audio/") {
			continue
		}
		if f.Height > 1080 {
			continue
		}
		vc, ac := parseCodecs(f.MimeType)
		u := f.URL
		if u == "" {
			ff := f
			u, err = client.GetStreamURLContext(ctx, video, &ff)
			if err != nil || u == "" {
				continue
			}
		}
		yf := ytFormat{
			FormatID: strconv.Itoa(f.ItagNo),
			URL:      u,
			Height:   f.Height,
			VCodec:   vc,
			ACodec:   ac,
			TBR:      float64(f.Bitrate) / 1000,
			Protocol: "https",
		}
		if ac != "" && vc == "" {
			yf.ABR = yf.TBR
		}
		if yf.usable() {
			info.Formats = append(info.Formats, yf)
			if yf.hasAudio() || yf.combined() {
				info.HasAudio = true
			}
		}
	}
	if len(info.Formats) == 0 {
		return nil, fmt.Errorf("no usable formats")
	}
	return info, nil
}

// ---------- YouTube Innertube fallback ----------

type innertubeClient struct {
	name, version, ua string
	body              map[string]any
}

func innertubeClients() []innertubeClient {
	return []innertubeClient{
		{
			name: "ANDROID_VR", version: "1.60.19",
			ua: "com.google.android.apps.youtube.vr.oculus/1.60.19 (Linux; U; Android 12L; eureka-user Build/SQ3A.220605.009.A1) gzip",
			body: map[string]any{
				"clientName": "ANDROID_VR", "clientVersion": "1.60.19",
				"deviceMake": "Oculus", "deviceModel": "Quest 3",
				"osName": "Android", "osVersion": "12L", "hl": "en", "gl": "US",
			},
		},
		{
			name: "IOS", version: "19.45.4",
			ua: "com.google.ios.youtube/19.45.4 (iPhone16,2; U; CPU iOS 18_1_0 like Mac OS X)",
			body: map[string]any{
				"clientName": "IOS", "clientVersion": "19.45.4",
				"deviceMake": "Apple", "deviceModel": "iPhone16,2",
				"osName": "iPhone", "osVersion": "18.1.0", "hl": "en", "gl": "US",
			},
		},
		{
			name: "ANDROID", version: "19.44.38",
			ua: "com.google.android.youtube/19.44.38 (Linux; U; Android 11) gzip",
			body: map[string]any{
				"clientName": "ANDROID", "clientVersion": "19.44.38",
				"androidSdkVersion": 30, "osName": "Android", "osVersion": "11",
				"hl": "en", "gl": "US",
			},
		},
	}
}

type innertubeFormat struct {
	Itag         int    `json:"itag"`
	URL          string `json:"url"`
	MimeType     string `json:"mimeType"`
	Bitrate      int    `json:"bitrate"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	AudioQuality string `json:"audioQuality"`
}

type innertubeCaptionTrack struct {
	BaseURL      string `json:"baseUrl"`
	LanguageCode string `json:"languageCode"`
	Kind         string `json:"kind"`
}

type innertubePlayer struct {
	PlayabilityStatus struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	} `json:"playabilityStatus"`
	StreamingData struct {
		HLSManifestURL string            `json:"hlsManifestUrl"`
		Formats        []innertubeFormat `json:"formats"`
		Adaptive       []innertubeFormat `json:"adaptiveFormats"`
	} `json:"streamingData"`
	VideoDetails struct {
		Title            string `json:"title"`
		LengthSeconds    string `json:"lengthSeconds"`
		IsLive           bool   `json:"isLive"`
		ShortDescription string `json:"shortDescription"`
	} `json:"videoDetails"`
	Captions struct {
		Renderer struct {
			Tracks []innertubeCaptionTrack `json:"captionTracks"`
		} `json:"playerCaptionsTracklistRenderer"`
	} `json:"captions"`
}

func innertubePlayerCall(ctx context.Context, id string, c innertubeClient) (*innertubePlayer, error) {
	payload := map[string]any{
		"context": map[string]any{
			"client": c.body,
		},
		"videoId":        id,
		"racyCheckOk":    true,
		"contentCheckOk": true,
		"playbackContext": map[string]any{
			"contentPlaybackContext": map[string]any{"html5Preference": "HTML5_PREF_WANTS"},
		},
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://www.youtube.com/youtubei/v1/player?prettyPrint=false", bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("X-YouTube-Client-Name", c.name)
	req.Header.Set("X-YouTube-Client-Version", c.version)
	resp, err := nativeHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var pr innertubePlayer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&pr); err != nil {
		return nil, err
	}
	if pr.PlayabilityStatus.Status != "OK" {
		reason := pr.PlayabilityStatus.Reason
		if reason == "" {
			reason = pr.PlayabilityStatus.Status
		}
		return nil, fmt.Errorf("%s: %s", c.name, reason)
	}
	return &pr, nil
}

func (pr *innertubePlayer) toStreamInfo() (*streamInfo, error) {
	dur, _ := strconv.ParseFloat(pr.VideoDetails.LengthSeconds, 64)
	info := &streamInfo{
		Title:    pr.VideoDetails.Title,
		Duration: dur,
		IsLive:   pr.VideoDetails.IsLive,
		Headers:  map[string]string{"User-Agent": nativeUA},
		Chapters: parseDescriptionChapters(pr.VideoDetails.ShortDescription, dur),
	}
	if pr.StreamingData.HLSManifestURL != "" && (pr.VideoDetails.IsLive || dur == 0) {
		info.IsLive = true
		info.Formats = append(info.Formats, ytFormat{URL: pr.StreamingData.HLSManifestURL, Protocol: "m3u8_native"})
		info.HasAudio = true
		return info, nil
	}
	all := append(append([]innertubeFormat{}, pr.StreamingData.Formats...), pr.StreamingData.Adaptive...)
	for _, f := range all {
		if f.URL == "" || f.Height > 1080 {
			continue // cipher-only formats need deciphering; kkdai covers those
		}
		if !strings.HasPrefix(f.MimeType, "video/") && !strings.HasPrefix(f.MimeType, "audio/") {
			continue
		}
		vc, ac := parseCodecs(f.MimeType)
		yf := ytFormat{
			FormatID: strconv.Itoa(f.Itag),
			URL:      f.URL,
			Height:   f.Height,
			VCodec:   vc,
			ACodec:   ac,
			TBR:      float64(f.Bitrate) / 1000,
			Protocol: "https",
		}
		if ac != "" && vc == "" {
			yf.ABR = yf.TBR
		}
		if yf.usable() {
			info.Formats = append(info.Formats, yf)
			if yf.hasAudio() || yf.combined() {
				info.HasAudio = true
			}
		}
	}
	if len(info.Formats) == 0 {
		return nil, fmt.Errorf("no plain-url formats")
	}
	return info, nil
}

func youtubeViaInnertube(ctx context.Context, id string) (*streamInfo, error) {
	var lastErr error
	for _, c := range innertubeClients() {
		pr, err := innertubePlayerCall(ctx, id, c)
		if err != nil {
			log.Printf("native extract youtube innertube %s: %v", c.name, err)
			lastErr = err
			continue
		}
		info, err := pr.toStreamInfo()
		if err == nil {
			return info, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("innertube failed")
	}
	return nil, lastErr
}

// ---------- YouTube captions ----------

func fetchYouTubeCaptions(ctx context.Context, rawURL, preferLang string) []Cue {
	if cues := captionsViaKkdai(ctx, rawURL, preferLang); len(cues) > 0 {
		return cues
	}
	id := youtubeVideoID(rawURL)
	if id == "" {
		return nil
	}
	for _, c := range innertubeClients() {
		pr, err := innertubePlayerCall(ctx, id, c)
		if err != nil {
			continue
		}
		tracks := pr.Captions.Renderer.Tracks
		if len(tracks) == 0 {
			continue
		}
		track := pickCaptionTrack(tracks, preferLang)
		if track == nil {
			continue
		}
		if cues := fetchCaptionVTT(ctx, track.BaseURL); len(cues) > 0 {
			return cues
		}
	}
	return nil
}

func pickCaptionTrack(tracks []innertubeCaptionTrack, preferLang string) *innertubeCaptionTrack {
	langs := []string{"bn", "en"}
	if preferLang == "en" {
		langs = []string{"en", "bn"}
	}
	for _, lang := range langs {
		var auto *innertubeCaptionTrack
		for i := range tracks {
			t := &tracks[i]
			if t.LanguageCode != lang && !strings.HasPrefix(t.LanguageCode, lang+"-") {
				continue
			}
			if t.Kind == "asr" {
				if auto == nil {
					auto = t
				}
				continue
			}
			return t
		}
		if auto != nil {
			return auto
		}
	}
	if len(tracks) > 0 {
		return &tracks[0]
	}
	return nil
}

func fetchCaptionVTT(ctx context.Context, baseURL string) []Cue {
	u := baseURL
	if strings.Contains(u, "?") {
		u += "&fmt=vtt"
	} else {
		u += "?fmt=vtt"
	}
	b, _, err := nativeGET(ctx, u, nil, 8<<20)
	if err != nil {
		return nil
	}
	return parseSubtitles(string(b))
}

func captionsViaKkdai(ctx context.Context, rawURL, preferLang string) []Cue {
	client := youtube.Client{HTTPClient: nativeHTTPClient()}
	video, err := client.GetVideoContext(ctx, rawURL)
	if err != nil || len(video.CaptionTracks) == 0 {
		return nil
	}
	var tracks []innertubeCaptionTrack
	for _, t := range video.CaptionTracks {
		tracks = append(tracks, innertubeCaptionTrack{BaseURL: t.BaseURL, LanguageCode: t.LanguageCode, Kind: t.Kind})
	}
	track := pickCaptionTrack(tracks, preferLang)
	if track == nil {
		return nil
	}
	return fetchCaptionVTT(ctx, track.BaseURL)
}

// ---------- Facebook ----------

var (
	fbHDRe = regexp.MustCompile(`"(?:playable_url_quality_hd|browser_native_hd_url|hd_src)":"([^"]+)"`)
	fbSDRe = regexp.MustCompile(`"(?:playable_url|browser_native_sd_url|sd_src)":"([^"]+)"`)
)

func facebookStreamInfo(ctx context.Context, rawURL string) (*streamInfo, error) {
	targets := []string{
		"https://www.facebook.com/plugins/video.php?href=" + url.QueryEscape(rawURL),
		rawURL,
	}
	if u, err := url.Parse(rawURL); err == nil {
		h := strings.ToLower(u.Hostname())
		if strings.HasSuffix(h, "facebook.com") {
			m := *u
			m.Host = "m.facebook.com"
			targets = append(targets, m.String())
		}
	}
	uas := []string{desktopUA, nativeUA}
	var lastErr error
	for _, target := range targets {
		for _, ua := range uas {
			b, _, err := nativeGET(ctx, target, map[string]string{"User-Agent": ua}, 4<<20)
			if err != nil {
				lastErr = err
				continue
			}
			html := string(b)
			info := &streamInfo{
				HasAudio: true,
				Headers:  map[string]string{"User-Agent": ua, "Referer": "https://www.facebook.com/"},
			}
			if m := ogTitleRe.FindStringSubmatch(html); m != nil {
				info.Title = strings.TrimSpace(jsonUnescape(m[1]))
			}
			if m := fbHDRe.FindStringSubmatch(html); m != nil {
				info.Formats = append(info.Formats, ytFormat{URL: jsonUnescape(m[1]), Height: 720, Protocol: "https"})
			}
			if m := fbSDRe.FindStringSubmatch(html); m != nil {
				info.Formats = append(info.Formats, ytFormat{URL: jsonUnescape(m[1]), Height: 360, Protocol: "https"})
			}
			if len(info.Formats) == 0 {
				if m := ogVideoRe.FindStringSubmatch(html); m != nil {
					info.Formats = append(info.Formats, ytFormat{URL: jsonUnescape(m[1]), Protocol: "https"})
				}
			}
			if len(info.Formats) > 0 {
				return info, nil
			}
			lastErr = fmt.Errorf("no playable_url in page")
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("facebook extract failed")
	}
	return nil, lastErr
}

// ---------- Instagram ----------

var (
	igVideoURLRe = regexp.MustCompile(`"video_url":"([^"]+)"`)
	igVersionsRe = regexp.MustCompile(`"video_versions":\[{"url":"([^"]+)"`)
	igCodeRe     = regexp.MustCompile(`instagram\.com/(?:p|reel|reels|tv)/([A-Za-z0-9_-]+)`)
)

func instagramStreamInfo(ctx context.Context, rawURL string) (*streamInfo, error) {
	targets := []string{rawURL}
	if m := igCodeRe.FindStringSubmatch(rawURL); m != nil {
		targets = append([]string{"https://www.instagram.com/p/" + m[1] + "/embed/"}, targets...)
	}
	var lastErr error
	for _, target := range targets {
		b, _, err := nativeGET(ctx, target, map[string]string{"User-Agent": desktopUA}, 4<<20)
		if err != nil {
			lastErr = err
			continue
		}
		html := string(b)
		info := &streamInfo{
			HasAudio: true,
			Headers:  map[string]string{"User-Agent": nativeUA, "Referer": "https://www.instagram.com/"},
		}
		if m := ogTitleRe.FindStringSubmatch(html); m != nil {
			info.Title = strings.TrimSpace(jsonUnescape(m[1]))
		}
		for _, re := range []*regexp.Regexp{igVideoURLRe, igVersionsRe} {
			if m := re.FindStringSubmatch(html); m != nil {
				info.Formats = append(info.Formats, ytFormat{URL: jsonUnescape(m[1]), Height: 720, Protocol: "https"})
				break
			}
		}
		if len(info.Formats) == 0 {
			if m := ogVideoRe.FindStringSubmatch(html); m != nil {
				info.Formats = append(info.Formats, ytFormat{URL: jsonUnescape(m[1]), Protocol: "https"})
			}
		}
		if len(info.Formats) > 0 {
			return info, nil
		}
		lastErr = fmt.Errorf("no video_url in page")
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("instagram extract failed")
	}
	return nil, lastErr
}

// ---------- TikTok ----------

var (
	ttRehydrationRe = regexp.MustCompile(`(?s)<script id="__UNIVERSAL_DATA_FOR_REHYDRATION__"[^>]*>(.*?)</script>`)
	ttPlayAddrRe    = regexp.MustCompile(`"(?:playAddr|downloadAddr)":"([^"]+)"`)
)

func tiktokStreamInfo(ctx context.Context, rawURL string) (*streamInfo, error) {
	b, _, err := nativeGET(ctx, rawURL, map[string]string{"Referer": "https://www.tiktok.com/"}, 4<<20)
	if err != nil {
		return nil, err
	}
	html := string(b)
	info := &streamInfo{
		HasAudio: true,
		Headers:  map[string]string{"User-Agent": nativeUA, "Referer": "https://www.tiktok.com/"},
	}
	if m := ogTitleRe.FindStringSubmatch(html); m != nil {
		info.Title = strings.TrimSpace(jsonUnescape(m[1]))
	}
	if m := ttRehydrationRe.FindStringSubmatch(html); m != nil {
		var root struct {
			DefaultScope map[string]struct {
				ItemInfo struct {
					ItemStruct struct {
						Desc  string `json:"desc"`
						Video struct {
							PlayAddr     string `json:"playAddr"`
							DownloadAddr string `json:"downloadAddr"`
							Duration     int    `json:"duration"`
							BitrateInfo  []struct {
								PlayAddr struct {
									URLList []string `json:"UrlList"`
								} `json:"PlayAddr"`
							} `json:"bitrateInfo"`
						} `json:"video"`
					} `json:"itemStruct"`
				} `json:"itemInfo"`
			} `json:"__DEFAULT_SCOPE__"`
		}
		if err := json.Unmarshal([]byte(m[1]), &root); err == nil {
			for _, scope := range root.DefaultScope {
				v := scope.ItemInfo.ItemStruct.Video
				if scope.ItemInfo.ItemStruct.Desc != "" && info.Title == "" {
					info.Title = scope.ItemInfo.ItemStruct.Desc
				}
				if v.Duration > 0 {
					info.Duration = float64(v.Duration)
				}
				for _, bi := range v.BitrateInfo {
					if len(bi.PlayAddr.URLList) > 0 {
						info.Formats = append(info.Formats, ytFormat{URL: bi.PlayAddr.URLList[0], Height: 720, Protocol: "https"})
					}
				}
				if v.PlayAddr != "" {
					info.Formats = append(info.Formats, ytFormat{URL: v.PlayAddr, Height: 540, Protocol: "https"})
				}
				if v.DownloadAddr != "" {
					info.Formats = append(info.Formats, ytFormat{URL: v.DownloadAddr, Height: 540, Protocol: "https"})
				}
			}
		}
	}
	if len(info.Formats) == 0 {
		for _, m := range ttPlayAddrRe.FindAllStringSubmatch(html, 3) {
			info.Formats = append(info.Formats, ytFormat{URL: jsonUnescape(m[1]), Height: 540, Protocol: "https"})
		}
	}
	if len(info.Formats) == 0 {
		return nil, fmt.Errorf("no playAddr in page")
	}
	return info, nil
}

// ---------- generic page scrape ----------

var (
	ogVideoRe  = regexp.MustCompile(`(?i)<meta[^>]+(?:property|name)=["'](?:og:video(?::secure_url)?|twitter:player:stream)["'][^>]+content=["']([^"']+)["']`)
	ogTitleRe  = regexp.MustCompile(`(?i)<meta[^>]+property=["']og:title["'][^>]+content=["']([^"']+)["']`)
	titleRe    = regexp.MustCompile(`(?is)<title[^>]*>([^<]+)</title>`)
	m3u8Re     = regexp.MustCompile(`https?://[^\s"'<>\\]+\.m3u8[^\s"'<>\\]*`)
	mpdRe      = regexp.MustCompile(`https?://[^\s"'<>\\]+\.mpd[^\s"'<>\\]*`)
	mediaURLRe = regexp.MustCompile(`https?://[^\s"'<>\\]+\.(?:mp4|webm|mov|m4v)[^\s"'<>\\]*`)
	jsonLDRe   = regexp.MustCompile(`"contentUrl"\s*:\s*"(https?://[^"]+)"`)
	jsonFileRe = regexp.MustCompile(`"(?:file|source|src|url)"\s*:\s*"(https?://[^"]+\.(?:mp4|webm|mov|m4v|m3u8|mpd)[^"]*)"`)
	videoTagRe = regexp.MustCompile(`(?i)<(?:video|source)[^>]+src=["']([^"']+)["']`)
)

func cleanScrapedURL(u string) string {
	u = jsonUnescape(u)
	return strings.TrimRight(u, ".,)")
}

func genericScrapeInfo(ctx context.Context, rawURL string) (*streamInfo, error) {
	b, finalURL, err := nativeGET(ctx, rawURL, nil, 3<<20)
	if err != nil {
		log.Printf("native extract generic %s: %v", hostOf(rawURL), err)
		return nil, fmt.Errorf("পেজটি খোলা যায়নি — ইন্টারনেট সংযোগ দেখুন")
	}
	// nativeGET followed redirects; a direct-media final URL wins
	if isDirectMediaURL(finalURL) {
		return directStreamInfo(finalURL), nil
	}
	html := strings.ReplaceAll(string(b), `\/`, "/")
	title := ""
	if m := ogTitleRe.FindStringSubmatch(html); m != nil {
		title = strings.TrimSpace(jsonUnescape(m[1]))
	} else if m := titleRe.FindStringSubmatch(html); m != nil {
		title = strings.TrimSpace(m[1])
	}
	var media []string
	if m := ogVideoRe.FindStringSubmatch(html); m != nil {
		media = append(media, cleanScrapedURL(m[1]))
	}
	for _, m := range jsonLDRe.FindAllStringSubmatch(html, 3) {
		media = append(media, cleanScrapedURL(m[1]))
	}
	for _, m := range m3u8Re.FindAllString(html, 5) {
		media = append(media, cleanScrapedURL(m))
	}
	for _, m := range mpdRe.FindAllString(html, 3) {
		media = append(media, cleanScrapedURL(m))
	}
	for _, m := range jsonFileRe.FindAllStringSubmatch(html, 5) {
		media = append(media, cleanScrapedURL(m[1]))
	}
	for _, m := range videoTagRe.FindAllStringSubmatch(html, 5) {
		u := cleanScrapedURL(m[1])
		if strings.HasPrefix(u, "http") {
			media = append(media, u)
		}
	}
	for _, m := range mediaURLRe.FindAllString(html, 5) {
		media = append(media, cleanScrapedURL(m))
	}
	if len(media) == 0 {
		return nil, fmt.Errorf("এই লিংক থেকে ভিডিও পাওয়া যায়নি — ভিডিও ফাইল আপলোড করে চেষ্টা করুন")
	}
	sort.SliceStable(media, func(i, j int) bool {
		return strings.Contains(media[i], ".m3u8") && !strings.Contains(media[j], ".m3u8")
	})
	info := &streamInfo{
		Title:    title,
		HasAudio: true,
		Headers:  map[string]string{"User-Agent": nativeUA, "Referer": rawURL},
	}
	seen := map[string]bool{}
	for _, u := range media {
		if seen[u] {
			continue
		}
		seen[u] = true
		proto := "https"
		if strings.Contains(u, ".m3u8") {
			proto = "m3u8_native"
		}
		info.Formats = append(info.Formats, ytFormat{URL: u, Protocol: proto})
	}
	return info, nil
}

// ---------- native download (fallback when streaming render is impossible) ----------

func downloadNative(ctx context.Context, job *Job, src string) error {
	setJobProgress(job.ID, "downloading", "ভিডিওর তথ্য নেওয়া হচ্ছে…", 2)
	info, err := fetchStreamInfoNative(ctx, job.Source)
	if err != nil {
		return err
	}
	if job.Title == "" && info.Title != "" {
		job.Title = info.Title
		storeMu.Lock()
		if j := findJob(job.ID); j != nil {
			j.Title = info.Title
			saveStoreLocked()
		}
		storeMu.Unlock()
	}
	if job.LiveMinutes > 0 {
		return recordLiveFromInfo(ctx, job, src, info)
	}
	maxH := job.Quality
	if maxH < 720 {
		maxH = 720
	}
	ms := info.renderSource(maxH)
	if ms == nil {
		return fmt.Errorf("ডাউনলোডের মতো স্ট্রিম পাওয়া যায়নি")
	}
	dur := info.Duration
	if dur <= 0 {
		dur, _ = probeStreamDuration(info)
	}
	var lastErr error
	var lastErrText string
	for attempt := 1; attempt <= 3; attempt++ {
		setJobProgress(job.ID, "downloading", "ভিডিও ডাউনলোড হচ্ছে…", 5)
		args := []string{"-y"}
		args = append(args, ms.headerArgs()...)
		args = append(args, ms.reconnectArgs()...)
		args = append(args, "-i", ms.videoURL)
		if ms.audioURL != "" {
			args = append(args, ms.headerArgs()...)
			args = append(args, ms.reconnectArgs()...)
			args = append(args, "-i", ms.audioURL, "-map", "0:v:0", "-map", "1:a:0")
		}
		variants := [][]string{
			{"-c", "copy"},
			{"-c:v", "copy", "-c:a", "aac", "-b:a", "160k"},
			{"-c:v", "libx264", "-preset", "superfast", "-crf", "20", "-c:a", "aac", "-b:a", "160k"},
		}
		ok := false
		for _, v := range variants {
			full := append(append([]string{}, args...), v...)
			full = append(full, "-movflags", "+faststart", src)
			var errText string
			errText, lastErr = runFFmpegProgress(ctx, dur, full, func(frac float64) {
				setJobProgress(job.ID, "downloading", "ভিডিও ডাউনলোড হচ্ছে…", 5+frac*5)
			})
			if errText != "" {
				lastErrText = errText
			}
			if lastErr == nil {
				if _, serr := os.Stat(src); serr == nil {
					ok = true
					break
				}
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("বাতিল করা হয়েছে")
			default:
			}
		}
		if ok {
			return nil
		}
		if attempt < 3 {
			// Stream URLs expire and YouTube may 403 one URL while a
			// fresh extraction works — never retry the same dead URL.
			// Refresh the URLs, and on the last retry drop to 720p.
			setJobProgress(job.ID, "downloading", "লিংক আবার নেওয়া হচ্ছে…", 5)
			if info2, ferr := fetchStreamInfoNative(ctx, job.Source); ferr == nil {
				q := maxH
				if attempt == 2 && q > 720 {
					q = 720
				}
				if ms2 := info2.renderSource(q); ms2 != nil {
					ms = ms2
				}
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("বাতিল করা হয়েছে")
			case <-time.After(5 * time.Second):
			}
		}
	}
	return fmt.Errorf("%s", friendlyFFmpegDownloadError(lastErrText, lastErr))
}

// friendlyFFmpegDownloadError turns raw ffmpeg stderr into a short Bengali
// reason instead of the old bare "ডাউনলোড ব্যর্থ" with no cause.
func friendlyFFmpegDownloadError(stderr string, err error) string {
	m := stderr
	if m == "" && err != nil {
		m = err.Error()
	}
	switch {
	case strings.Contains(m, "403") || strings.Contains(m, "Forbidden"):
		return "ইউটিউব ডাউনলোড আটকে দিয়েছে (403) — কিছুক্ষণ পরে আবার চেষ্টা করুন, বা অন্য কোয়ালিটি (720p) দিয়ে দেখুন।"
	case strings.Contains(m, "404") || strings.Contains(m, "Not Found"):
		return "লিংকটা পাওয়া যায়নি (404)। লিংক ঠিক আছে কিনা দেখুন।"
	case strings.Contains(m, "Connection refused") || strings.Contains(m, "Connection reset") || strings.Contains(m, "timed out") || strings.Contains(m, "Network is unreachable"):
		return "ইন্টারনেট সংযোগে সমস্যা — নেট ঠিক হলে আবার চেষ্টা করুন।"
	case strings.Contains(m, "Invalid data found") || strings.Contains(m, "Invalid argument"):
		return "ভিডিওর ফরম্যাট পড়া যায়নি — অন্য লিংক বা 720p দিয়ে চেষ্টা করুন।"
	case strings.Contains(m, "No such file") || strings.Contains(m, "Permission denied"):
		return "ফোনে ফাইল লেখা যায়নি — স্টোরেজ অনুমতি দেখুন।"
	}
	// Last meaningful stderr line, trimmed, so the user sees the real cause.
	lines := strings.Split(strings.TrimSpace(m), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" || strings.HasPrefix(l, "frame=") || strings.HasPrefix(l, "size=") {
			continue
		}
		if len(l) > 200 {
			l = l[:200]
		}
		return "ডাউনলোড ব্যর্থ: " + l
	}
	return "ডাউনলোড ব্যর্থ — লিংকটি আবার চেষ্টা করুন"
}

func recordLiveFromInfo(ctx context.Context, job *Job, src string, info *streamInfo) error {
	setJobProgress(job.ID, "downloading", fmt.Sprintf("লাইভ ভিডিও রেকর্ড হচ্ছে (%d মিনিট)…", job.LiveMinutes), 5)
	streamURL := ""
	for _, f := range info.Formats {
		if strings.Contains(f.URL, ".m3u8") {
			streamURL = f.URL
			break
		}
	}
	if streamURL == "" && len(info.Formats) > 0 {
		streamURL = info.Formats[0].URL
	}
	if streamURL == "" {
		return fmt.Errorf("লাইভ স্ট্রিম পাওয়া যায়নি — লাইভ চলছে কিনা দেখুন")
	}
	secs := job.LiveMinutes * 60
	ms := &mediaSource{videoURL: streamURL, headers: info.Headers}
	args := []string{"-y"}
	args = append(args, ms.headerArgs()...)
	args = append(args, ms.reconnectArgs()...)
	args = append(args, "-i", streamURL, "-t", strconv.Itoa(secs), "-c", "copy", src)
	_, err := runFFmpegProgress(ctx, float64(secs), args, nil)
	if err != nil {
		args2 := []string{"-y"}
		args2 = append(args2, ms.headerArgs()...)
		args2 = append(args2, ms.reconnectArgs()...)
		args2 = append(args2, "-i", streamURL, "-t", strconv.Itoa(secs), "-c:v", "libx264", "-preset", "veryfast", "-c:a", "aac", src)
		_, err2 := runFFmpegProgress(ctx, float64(secs), args2, nil)
		if err2 != nil {
			return fmt.Errorf("লাইভ রেকর্ড করা যায়নি")
		}
	}
	return nil
}
