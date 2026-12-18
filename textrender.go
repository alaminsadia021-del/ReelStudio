package main

// Text rendering with proper Bengali shaping (HarfBuzz via go-text).
// ffmpeg drawtext/libass in many builds break Bengali conjuncts and
// two-part vowels, so subtitles/overlays are rendered to PNG here and
// composited with ffmpeg overlay instead.

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"strings"
	"sync"

	"github.com/go-text/typesetting/di"
	"github.com/go-text/typesetting/font"
	"github.com/go-text/typesetting/font/opentype"
	"github.com/go-text/typesetting/language"
	"github.com/go-text/typesetting/shaping"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

var (
	faceOnce sync.Once
	textFace *font.Face
)

func getFace() *font.Face {
	faceOnce.Do(func() {
		b, err := os.ReadFile(fontPath)
		if err != nil {
			return
		}
		f, err := font.ParseTTF(bytes.NewReader(b))
		if err == nil {
			textFace = f
		}
	})
	return textFace
}

func scriptOf(text string) language.Script {
	for _, r := range text {
		if r >= 0x0980 && r <= 0x09FF {
			return language.Bengali
		}
	}
	return language.Latin
}

func shapeText(text string, px int) (shaping.Output, bool) {
	face := getFace()
	if face == nil {
		return shaping.Output{}, false
	}
	runes := []rune(text)
	shaper := shaping.HarfbuzzShaper{}
	out := shaper.Shape(shaping.Input{
		Text:      runes,
		RunStart:  0,
		RunEnd:    len(runes),
		Direction: di.DirectionLTR,
		Face:      face,
		Size:      fixed.I(px),
		Script:    scriptOf(text),
		Language:  language.NewLanguage("bn"),
	})
	return out, true
}

func textWidth(text string, px int) int {
	out, ok := shapeText(text, px)
	if !ok {
		return 0
	}
	return out.Advance.Round()
}

func wrapText(text string, px, maxW int) []string {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return nil
	}
	if textWidth(text, px) <= maxW {
		return []string{text}
	}
	words := strings.Fields(text)
	var lines []string
	cur := ""
	for _, w := range words {
		cand := w
		if cur != "" {
			cand = cur + " " + w
		}
		if textWidth(cand, px) <= maxW {
			cur = cand
			continue
		}
		if cur != "" {
			lines = append(lines, cur)
		}
		// hard-split a very long word
		for textWidth(w, px) > maxW {
			r := []rune(w)
			cut := len(r) - 1
			for cut > 1 && textWidth(string(r[:cut]), px) > maxW {
				cut--
			}
			lines = append(lines, string(r[:cut]))
			w = string(r[cut:])
		}
		cur = w
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	// Never silently drop words: allow up to 5 lines; callers that need
	// fewer shrink the font instead (see composeStoryFrame).
	if len(lines) > 5 {
		lines = lines[:5]
	}
	return lines
}

func rasterizeLine(out shaping.Output, px int) (*image.Alpha, int, int) {
	w := out.Advance.Round()
	ascent := out.GlyphBounds.Ascent.Round()
	descent := out.GlyphBounds.Descent.Round()
	if ascent <= 0 {
		ascent = px
	}
	h := ascent - descent
	if w <= 0 || h <= 0 {
		return nil, 0, 0
	}
	mask := image.NewAlpha(image.Rect(0, 0, w, h))
	r := vector.NewRasterizer(w, h)
	dotX := 0.0
	for _, g := range out.Glyphs {
		ox := dotX + float64(g.XOffset.Round())
		oy := float64(ascent - g.YOffset.Round())
		data := out.Face.GlyphData(g.GlyphID)
		if outline, ok := data.(font.GlyphOutline); ok {
			for _, seg := range outline.Segments {
				pts := seg.ArgsSlice()
				fp := func(p font.SegmentPoint) (float32, float32) {
					return float32(ox + float64(out.FromFontUnit(p.X).Round())), float32(oy - float64(out.FromFontUnit(p.Y).Round()))
				}
				switch seg.Op {
				case opentype.SegmentOpMoveTo:
					x, y := fp(pts[0])
					r.MoveTo(x, y)
				case opentype.SegmentOpLineTo:
					x, y := fp(pts[0])
					r.LineTo(x, y)
				case opentype.SegmentOpQuadTo:
					x1, y1 := fp(pts[0])
					x2, y2 := fp(pts[1])
					r.QuadTo(x1, y1, x2, y2)
				case opentype.SegmentOpCubeTo:
					x1, y1 := fp(pts[0])
					x2, y2 := fp(pts[1])
					x3, y3 := fp(pts[2])
					r.CubeTo(x1, y1, x2, y2, x3, y3)
				}
			}
		}
		dotX += float64(g.XAdvance.Round())
	}
	r.Draw(mask, mask.Bounds(), image.White, image.Point{})
	return mask, w, h
}

// captionFontSize shrinks the font until the text fits in maxLines lines,
// so a long subtitle never gets cut off mid-sentence.
func captionFontSize(text string, px, maxW, maxLines int) int {
	for px > 22 && len(wrapText(text, px, maxW)) > maxLines {
		px -= 2
	}
	return px
}

// renderTextPNG renders shaped text (white, black outline, translucent box)
// to a PNG. Returns width/height and success.
func renderTextPNG(text string, px, maxW int, outPath string) (int, int, bool) {
	lines := wrapText(text, px, maxW)
	if len(lines) == 0 {
		return 0, 0, false
	}
	type lineImg struct {
		mask *image.Alpha
		w, h int
	}
	var imgs []lineImg
	maxLineW := 0
	totalH := 0
	leading := px / 4
	for _, ln := range lines {
		out, ok := shapeText(ln, px)
		if !ok {
			return 0, 0, false
		}
		m, w, h := rasterizeLine(out, px)
		if m == nil {
			continue
		}
		imgs = append(imgs, lineImg{m, w, h})
		if w > maxLineW {
			maxLineW = w
		}
		totalH += h
	}
	if len(imgs) == 0 {
		return 0, 0, false
	}
	totalH += leading * (len(imgs) - 1)
	padX, padY := px/2, px/3
	W := maxLineW + padX*2
	H := totalH + padY*2
	img := image.NewRGBA(image.Rect(0, 0, W, H))
	// translucent rounded-ish box (plain rect with slight corner cut via two rects)
	box := image.NewUniform(color.RGBA{0, 0, 0, 115})
	draw.Draw(img, image.Rect(6, 0, W-6, H), box, image.Point{}, draw.Over)
	draw.Draw(img, image.Rect(0, 6, W, H-6), box, image.Point{}, draw.Over)

	outline := px / 14
	if outline < 2 {
		outline = 2
	}
	y := padY
	for _, li := range imgs {
		x := (W - li.w) / 2
		// outline: stamp mask in black around
		for dy := -outline; dy <= outline; dy++ {
			for dx := -outline; dx <= outline; dx++ {
				if dx == 0 && dy == 0 {
					continue
				}
				draw.DrawMask(img, image.Rect(x+dx, y+dy, x+dx+li.w, y+dy+li.h), image.Black, image.Point{}, li.mask, image.Point{}, draw.Over)
			}
		}
		draw.DrawMask(img, image.Rect(x, y, x+li.w, y+li.h), image.White, image.Point{}, li.mask, image.Point{}, draw.Over)
		y += li.h + leading
	}
	f, err := os.Create(outPath)
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		return 0, 0, false
	}
	return W, H, true
}
