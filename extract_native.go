package main

// Native stream extraction for platforms without yt-dlp (Android):
// YouTube via a Go Innertube client, direct media links, and a generic
// page scrape (og:video / m3u8 / mp4). The desktop build keeps using
// yt-dlp whenever it is available; this path only runs when it is not.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	youtube "github.com/kkdai/youtube/v2"
)

const nativeUA = "Mozilla/5.0 (Linux; Android 13; Pixel 7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Mobile Safari/537.36"

func isYouTubeURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "youtu.be" || h == "youtube.com" || strings.HasSuffix(h, ".youtube.com") || h == "youtube-nocookie.com" || strings.HasSuffix(h, ".youtube-nocookie.com")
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
	case isDirectMediaURL(rawURL):
		return directStreamInfo(rawURL), nil
	default:
		return genericScrapeInfo(ctx, rawURL)
	}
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

// ---------- YouTube ----------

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
		}
	}
	if strings.HasPrefix(mime, "audio/") && acodec == "" {
		acodec = "audio"
	}
	return vcodec, acodec
}

func youtubeStreamInfo(ctx context.Context, rawURL string) (*streamInfo, error) {
	client := youtube.Client{}
	video, err := client.GetVideoContext(ctx, rawURL)
	if err != nil {
		return nil, fmt.Errorf("YouTube ভিডিওর তথ্য পাওয়া যায়নি — লিংকটি ঠিক আছে কিনা দেখুন")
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
			continue // we never render above 1080p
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
		return nil, fmt.Errorf("YouTube থেকে কোনো স্ট্রিম পাওয়া যায়নি")
	}
	return info, nil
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

// fetchYouTubeCaptions returns subtitle cues from YouTube caption tracks.
func fetchYouTubeCaptions(ctx context.Context, rawURL, preferLang string) []Cue {
	client := youtube.Client{}
	video, err := client.GetVideoContext(ctx, rawURL)
	if err != nil || len(video.CaptionTracks) == 0 {
		return nil
	}
	langs := []string{"bn", "en"}
	if preferLang == "en" {
		langs = []string{"en", "bn"}
	}
	var track *youtube.CaptionTrack
	for _, lang := range langs {
		var auto *youtube.CaptionTrack
		for i := range video.CaptionTracks {
			t := &video.CaptionTracks[i]
			if t.LanguageCode != lang && !strings.HasPrefix(t.LanguageCode, lang+"-") {
				continue
			}
			if t.Kind == "asr" {
				if auto == nil {
					auto = t
				}
				continue
			}
			track = t
			break
		}
		if track == nil {
			track = auto
		}
		if track != nil {
			break
		}
	}
	if track == nil {
		track = &video.CaptionTracks[0]
	}
	u := track.BaseURL
	if strings.Contains(u, "?") {
		u += "&fmt=vtt"
	} else {
		u += "?fmt=vtt"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", nativeUA)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil
	}
	return parseSubtitles(string(b))
}

// ---------- generic page scrape ----------

var (
	ogVideoRe  = regexp.MustCompile(`(?i)<meta[^>]+(?:property|name)=["'](?:og:video(?::secure_url)?|twitter:player:stream)["'][^>]+content=["']([^"']+)["']`)
	ogTitleRe  = regexp.MustCompile(`(?i)<meta[^>]+property=["']og:title["'][^>]+content=["']([^"']+)["']`)
	titleRe    = regexp.MustCompile(`(?is)<title[^>]*>([^<]+)</title>`)
	m3u8Re     = regexp.MustCompile(`https?://[^\s"'<>\\]+\.m3u8[^\s"'<>\\]*`)
	mediaURLRe = regexp.MustCompile(`https?://[^\s"'<>\\]+\.(?:mp4|webm|mov|m4v)[^\s"'<>\\]*`)
)

func cleanScrapedURL(u string) string {
	u = strings.ReplaceAll(u, `\/`, "/")
	u = strings.ReplaceAll(u, "&amp;", "&")
	return strings.TrimRight(u, ".,)")
}

func genericScrapeInfo(ctx context.Context, rawURL string) (*streamInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("লিংকটি পড়া যায়নি")
	}
	req.Header.Set("User-Agent", nativeUA)
	req.Header.Set("Accept-Language", "bn,en;q=0.8")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("পেজটি খোলা যায়নি — ইন্টারনেট সংযোগ দেখুন")
	}
	defer resp.Body.Close()
	ct := resp.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "video/") || strings.HasPrefix(ct, "audio/") || strings.Contains(ct, "mpegurl") || strings.Contains(ct, "dash+xml") {
		return directStreamInfo(rawURL), nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 3<<20))
	if err != nil {
		return nil, fmt.Errorf("পেজটি পড়া যায়নি")
	}
	html := strings.ReplaceAll(string(b), `\/`, "/")
	title := ""
	if m := ogTitleRe.FindStringSubmatch(html); m != nil {
		title = strings.TrimSpace(m[1])
	} else if m := titleRe.FindStringSubmatch(html); m != nil {
		title = strings.TrimSpace(m[1])
	}
	var media []string
	if m := ogVideoRe.FindStringSubmatch(html); m != nil {
		media = append(media, cleanScrapedURL(m[1]))
	}
	for _, m := range m3u8Re.FindAllString(html, 5) {
		media = append(media, cleanScrapedURL(m))
	}
	for _, m := range mediaURLRe.FindAllString(html, 5) {
		media = append(media, cleanScrapedURL(m))
	}
	if len(media) == 0 {
		return nil, fmt.Errorf("এই লিংক থেকে ভিডিও পাওয়া যায়নি — YouTube বা সরাসরি ভিডিও লিংক দিন")
	}
	// prefer adaptive (m3u8) sources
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
		// stream-copy first; if the container/codecs refuse, convert audio;
		// as a last resort re-encode
		variants := [][]string{
			{"-c", "copy"},
			{"-c:v", "copy", "-c:a", "aac", "-b:a", "160k"},
			{"-c:v", "libx264", "-preset", "superfast", "-crf", "20", "-c:a", "aac", "-b:a", "160k"},
		}
		var errText string
		ok := false
		for _, v := range variants {
			full := append(append([]string{}, args...), v...)
			full = append(full, "-movflags", "+faststart", src)
			errText, lastErr = runFFmpegProgress(ctx, dur, full, func(frac float64) {
				setJobProgress(job.ID, "downloading", "ভিডিও ডাউনলোড হচ্ছে…", 5+frac*5)
			})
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
		_ = errText
		if attempt < 3 {
			setJobProgress(job.ID, "downloading", "ইন্টারনেট নেই/ধীর — আবার চেষ্টা হচ্ছে…", 5)
			select {
			case <-ctx.Done():
				return fmt.Errorf("বাতিল করা হয়েছে")
			case <-time.After(10 * time.Second):
			}
		}
	}
	return fmt.Errorf("ডাউনলোড ব্যর্থ — লিংকটি আবার চেষ্টা করুন")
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
