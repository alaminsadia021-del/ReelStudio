package main

// ---------- motion graphics video (মোশন গ্রাফিক্স ভিডিও) ----------
//
// Separate mode from the 2D-animation (cartoon) story video: no
// characters, no village backgrounds — animated text, glass panels,
// accent shapes and a slow cinematic camera move, in the style of a
// SaaS/product commercial or explainer. The script + per-line voice
// casting pipeline is shared with story video (same scenes, same
// TTS alignment, same timeouts); only the frame composer differs.

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// MotionTemplate is one motion-graphics look: gradient background,
// accent colour and a Bengali name shown in the template picker.
type MotionTemplate struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Desc   string `json:"desc"`
	BGTop  string `json:"bgTop"`
	BGBot  string `json:"bgBottom"`
	Accent string `json:"accent"`
}

var motionTemplates = []MotionTemplate{
	{ID: "product", Name: "প্রোডাক্ট প্রোমো", Desc: "নতুন প্রোডাক্ট/অফার ঘোষণার জন্য — গাঢ় নীল, সায়ান অ্যাকসেন্ট", BGTop: "#0b1e3f", BGBot: "#123a6b", Accent: "#22d3ee"},
	{ID: "explainer", Name: "ব্যাখ্যামূলক ভিডিও", Desc: "কোনো বিষয় সহজে বোঝানোর জন্য — গাঢ় সবুজ, অ্যাম্বার অ্যাকসেন্ট", BGTop: "#06231f", BGBot: "#0d4f3c", Accent: "#fbbf24"},
	{ID: "business", Name: "বিজনেস বিজ্ঞাপন", Desc: "ব্যবসা/সার্ভিসের বিজ্ঞাপন — চারকোল, সোনালি অ্যাকসেন্ট", BGTop: "#1a1a22", BGBot: "#2c2c3e", Accent: "#f59e0b"},
	{ID: "app", Name: "অ্যাপ প্রোমো", Desc: "অ্যাপ/সফটওয়্যার পরিচিতির জন্য — বেগুনি, গোলাপি অ্যাকসেন্ট", BGTop: "#2b1055", BGBot: "#7597de", Accent: "#f472b6"},
}

func motionTemplateByID(id string) MotionTemplate {
	for _, t := range motionTemplates {
		if t.ID == id {
			return t
		}
	}
	return motionTemplates[0]
}

func hexColor(h string) color.RGBA {
	h = strings.TrimPrefix(strings.TrimSpace(h), "#")
	if len(h) != 6 {
		return color.RGBA{0, 0, 0, 255}
	}
	v, err := strconv.ParseUint(h, 16, 32)
	if err != nil {
		return color.RGBA{0, 0, 0, 255}
	}
	return color.RGBA{uint8(v >> 16), uint8(v >> 8), uint8(v), 255}
}

func lerpColor(a, b color.RGBA, t float64) color.RGBA {
	return color.RGBA{
		uint8(float64(a.R) + (float64(b.R)-float64(a.R))*t),
		uint8(float64(a.G) + (float64(b.G)-float64(a.G))*t),
		uint8(float64(a.B) + (float64(b.B)-float64(a.B))*t),
		255,
	}
}

// fillCircle paints a soft-edged filled circle (accent blob) onto img.
func fillCircle(img *image.RGBA, cx, cy, r int, col color.RGBA) {
	x0, x1 := cx-r, cx+r
	y0, y1 := cy-r, cy+r
	if x0 < 0 {
		x0 = 0
	}
	if y0 < 0 {
		y0 = 0
	}
	if x1 > img.Bounds().Dx() {
		x1 = img.Bounds().Dx()
	}
	if y1 > img.Bounds().Dy() {
		y1 = img.Bounds().Dy()
	}
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			dx, dy := float64(x-cx), float64(y-cy)
			d := math.Sqrt(dx*dx + dy*dy)
			if d >= float64(r) {
				continue
			}
			// soft edge over the outer 18% of the radius
			a := 1.0
			if d > float64(r)*0.82 {
				a = (float64(r) - d) / (float64(r) * 0.18)
			}
			alpha := uint8(float64(col.A) * a)
			if alpha == 0 {
				continue
			}
			// draw over: composite accent colour at this alpha
			dst := img.RGBAAt(x, y)
			inv := 255 - uint32(alpha)
			img.SetRGBA(x, y, color.RGBA{
				uint8((uint32(col.R)*uint32(alpha) + uint32(dst.R)*inv) / 255),
				uint8((uint32(col.G)*uint32(alpha) + uint32(dst.G)*inv) / 255),
				uint8((uint32(col.B)*uint32(alpha) + uint32(dst.B)*inv) / 255),
				255,
			})
		}
	}
}

// drawTextLines draws wrapped shaped text centred on cx, starting at y,
// in the given colour. Returns the y just below the last line.
func drawTextLines(img *image.RGBA, text string, px, maxW, cx, y int, col color.RGBA) int {
	lines := wrapText(text, px, maxW)
	if len(lines) == 0 {
		return y
	}
	leading := px / 4
	src := image.NewUniform(col)
	for _, ln := range lines {
		out, ok := shapeText(ln, px)
		if !ok {
			continue
		}
		m, w, h := rasterizeLine(out, px)
		if m == nil {
			continue
		}
		x := cx - w/2
		draw.DrawMask(img, image.Rect(x, y, x+w, y+h), src, image.Point{}, m, image.Point{}, draw.Over)
		y += h + leading
	}
	return y
}

// composeMotionFrame builds one 16:9/9:16 motion-graphics frame:
// gradient background, accent blobs, a glass panel, the spoken line
// as a big headline and the scene text as a smaller subline.
func composeMotionFrame(tpl MotionTemplate, sc StoryScene, W, H int) *image.RGBA {
	top := hexColor(tpl.BGTop)
	bot := hexColor(tpl.BGBot)
	accent := hexColor(tpl.Accent)
	img := image.NewRGBA(image.Rect(0, 0, W, H))
	for y := 0; y < H; y++ {
		c := lerpColor(top, bot, float64(y)/float64(H))
		for x := 0; x < W; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	// accent blobs (soft, translucent) — top-right and bottom-left
	blob := accent
	blob.A = 70
	fillCircle(img, W*88/100, H*10/100, W*22/100, blob)
	fillCircle(img, W*6/100, H*92/100, W*26/100, blob)
	// glass panel: translucent white, centred, middle band
	px, py := W*7/100, H*30/100
	pw, ph := W*86/100, H*40/100
	panel := color.RGBA{255, 255, 255, 26}
	draw.Draw(img, image.Rect(px+6, py, px+pw-6, py+ph), image.NewUniform(panel), image.Point{}, draw.Over)
	draw.Draw(img, image.Rect(px, py+6, px+pw, py+ph-6), image.NewUniform(panel), image.Point{}, draw.Over)
	// accent bar above the headline
	barH := H * 1 / 100
	if barH < 6 {
		barH = 6
	}
	barW := W * 18 / 100
	draw.Draw(img, image.Rect(W/2-barW/2, py+H*4/100, W/2+barW/2, py+H*4/100+barH), image.NewUniform(accent), image.Point{}, draw.Over)
	// template tag (small, top-left)
	tagPx := W / 34
	if tagPx < 18 {
		tagPx = 18
	}
	drawTextLines(img, tpl.Name, tagPx, W-40, W/2, H*5/100, color.RGBA{255, 255, 255, 200})
	// headline: the spoken line (voice script if given, else scene text)
	headline := sc.voiceText()
	fs := W / 13
	if fs < 30 {
		fs = 30
	}
	if fs > 72 {
		fs = 72
	}
	y := py + H*8/100
	y = drawTextLines(img, headline, fs, pw-H*4/100, W/2, y, color.RGBA{255, 255, 255, 255})
	// subline: the scene text when it differs from the spoken line
	if sc.Sub != "" && strings.TrimSpace(sc.Text) != "" && strings.TrimSpace(sc.Text) != strings.TrimSpace(sc.Sub) {
		subPx := fs * 55 / 100
		if subPx < 20 {
			subPx = 20
		}
		drawTextLines(img, sc.Text, subPx, pw-H*4/100, W/2, y+H*2/100, accent)
	}
	return img
}

// renderMotionScene renders one motion-graphics scene to an mp4 segment
// with its narration audio (same audio plumbing as renderStoryScene).
func renderMotionScene(ctx context.Context, job *Job, asc alignedScene, tmpDir, segPath string, onProgress func(float64)) error {
	_ = os.MkdirAll(tmpDir, 0o755)
	W, H := dimsFor(job.Aspect, job.Quality)
	dur := asc.Dur
	tpl := motionTemplateByID(job.MotionTemplate)
	framePath := filepath.Join(tmpDir, "frame.png")
	frame := composeMotionFrame(tpl, asc.Scene, W, H)
	if f, err := os.Create(framePath); err == nil {
		_ = png.Encode(f, frame)
		f.Close()
	} else {
		return fmt.Errorf("ফ্রেম বানানো যায়নি")
	}
	durS := strconv.FormatFloat(dur, 'f', 2, 64)
	args := []string{"-y", "-loop", "1", "-t", durS, "-i", framePath}
	audioIdx := 1
	if asc.Audio != "" {
		if _, err := os.Stat(asc.Audio); err == nil {
			args = append(args, "-i", asc.Audio)
		}
	}
	if asc.Audio == "" {
		args = append(args, "-f", "lavfi", "-t", durS, "-i", "anullsrc=channel_layout=stereo:sample_rate=48000")
	}
	anim := asc.Scene.Anim
	if anim == "" {
		anim = "zoom" // cinematic slow zoom-in by default
	}
	// NOTE: audio input index is 1 (no caption image is used — the
	// headline is already burned into the frame).
	vf := fmt.Sprintf("[0:v]%s[v0];[%d:a]aresample=48000,apad=whole_dur=%s,atrim=0:%s[aout]", zoompanFilter(anim, W, H, dur), audioIdx, durS, durS)
	args = append(args, "-filter_complex", vf, "-map", "[v0]", "-map", "[aout]")
	crf := 22
	if job.Quality <= 480 {
		crf = 25
	} else if job.Quality >= 1080 {
		crf = 20
	}
	args = append(args, detectEncoder().args(crf, "superfast", "0")...)
	args = append(args, "-c:a", "aac", "-b:a", "160k", "-ar", "48000", "-t", durS, segPath)
	renderSem <- struct{}{}
	_, err := runFFmpegProgress(ctx, dur, args, onProgress)
	<-renderSem
	if err != nil {
		return fmt.Errorf("সিন রেন্ডার ব্যর্থ: %v", err)
	}
	return nil
}

// renderMotionVideo renders all aligned scenes as motion graphics and
// joins them (mirrors renderStoryVideo).
func renderMotionVideo(ctx context.Context, job *Job, aligned []alignedScene, tmpDir, outDir string, onProgress func(float64)) (Output, error) {
	_ = os.MkdirAll(tmpDir, 0o755)
	workers := 4
	if job.Eco {
		workers = 1
	}
	if runtime.NumCPU() <= 4 && workers > 2 {
		workers = 2
	}
	sem := make(chan struct{}, workers)
	errs := make([]error, len(aligned))
	done := 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i, asc := range aligned {
		wg.Add(1)
		go func(i int, asc alignedScene) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			segPath := filepath.Join(tmpDir, fmt.Sprintf("seg-%03d.mp4", i))
			errs[i] = renderMotionScene(ctx, job, asc, filepath.Join(tmpDir, fmt.Sprintf("sc-%02d", i)), segPath, nil)
			mu.Lock()
			done++
			if onProgress != nil {
				onProgress(float64(done) / float64(len(aligned)) * 90)
			}
			mu.Unlock()
		}(i, asc)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			return Output{}, fmt.Errorf("সিন %d রেন্ডার ব্যর্থ: %w", i+1, e)
		}
	}
	return joinStorySegments(ctx, aligned, tmpDir, outDir, "motion-video", fmt.Sprintf("মোশন গ্রাফিক্স ভিডিও (%dটি সিন)", len(aligned)), onProgress)
}
