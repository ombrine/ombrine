//go:build linux

package oracle

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png" // the harness may use stdlib codecs: it is not the browser
	"math"
	"os"
	"strconv"
)

type rgbaImage = image.RGBA

// toRGBA converts any image to an opaque-composited *image.RGBA with
// origin (0,0).
func toRGBA(src image.Image) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Over)
	return dst
}

func decodePNG(b []byte) (*image.RGBA, error) {
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return toRGBA(img), nil
}

// crop returns the clip rectangle [x,y,w,h] (CSS px == device px at DPR 1)
// of img, or the whole image when clip is nil.
func crop(img *image.RGBA, clip []float64) *image.RGBA {
	r := img.Bounds()
	if len(clip) == 4 {
		r = image.Rect(int(clip[0]), int(clip[1]), int(clip[0]+clip[2]), int(clip[1]+clip[3])).Intersect(img.Bounds())
	}
	out := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Draw(out, out.Bounds(), img, r.Min, draw.Src)
	return out
}

// PixelDiff summarizes a screenshot comparison.
type PixelDiff struct {
	Mean    float64 `json:"mean"`     // mean absolute channel difference (0..255)
	BadFrac float64 `json:"bad_frac"` // fraction of pixels with a channel delta > BadDelta
	SizeA   [2]int  `json:"size_expected"`
	SizeB   [2]int  `json:"size_actual"`
	OK      bool    `json:"ok"`
}

func (d PixelDiff) String() string {
	return fmt.Sprintf("mean %.3f/255, %.3f%% bad pixels", d.Mean, d.BadFrac*100)
}

// comparePixels applies the thresholds to two same-size images.
func comparePixels(a, b *image.RGBA, th PixelThreshold) PixelDiff {
	d := PixelDiff{SizeA: [2]int{a.Bounds().Dx(), a.Bounds().Dy()}, SizeB: [2]int{b.Bounds().Dx(), b.Bounds().Dy()}}
	if d.SizeA != d.SizeB || d.SizeA[0] == 0 || d.SizeA[1] == 0 {
		d.Mean, d.BadFrac = 255, 1
		return d
	}
	w, h := d.SizeA[0], d.SizeA[1]
	var sum float64
	bad := 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := a.PixOffset(x, y)
			j := b.PixOffset(x, y)
			worst := 0
			for c := 0; c < 3; c++ {
				dv := int(a.Pix[i+c]) - int(b.Pix[j+c])
				if dv < 0 {
					dv = -dv
				}
				sum += float64(dv)
				if dv > worst {
					worst = dv
				}
			}
			if worst > th.BadDelta {
				bad++
			}
		}
	}
	n := float64(w * h)
	d.Mean = sum / (n * 3)
	d.BadFrac = float64(bad) / n
	d.OK = d.Mean <= th.MeanDiff && d.BadFrac < th.BadFrac
	return d
}

// diffImage visualizes differences (red = large, grey = original).
func diffImage(a, b *image.RGBA) *image.RGBA {
	r := a.Bounds().Intersect(b.Bounds())
	out := image.NewRGBA(r)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			ca, cb := a.RGBAAt(x, y), b.RGBAAt(x, y)
			dv := math.Max(math.Abs(float64(ca.R)-float64(cb.R)), math.Max(math.Abs(float64(ca.G)-float64(cb.G)), math.Abs(float64(ca.B)-float64(cb.B))))
			if dv > 8 {
				out.SetRGBA(x, y, color.RGBA{255, uint8(255 - math.Min(255, dv)), 0, 255})
			} else {
				g := uint8((int(ca.R) + int(ca.G) + int(ca.B)) / 3 / 4 * 1)
				out.SetRGBA(x, y, color.RGBA{200 + g/5, 200 + g/5, 200 + g/5, 255})
			}
		}
	}
	return out
}

func writePNG(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, img)
}

func parseHex(s string) (color.RGBA, bool) {
	if len(s) != 7 || s[0] != '#' {
		return color.RGBA{}, false
	}
	v, err := strconv.ParseUint(s[1:], 16, 32)
	if err != nil {
		return color.RGBA{}, false
	}
	return color.RGBA{uint8(v >> 16), uint8(v >> 8), uint8(v), 255}, true
}

// paintBBox returns [x, y, w, h] of the pixels exactly equal to the marker
// colour, or nil if none.
func paintBBox(img *image.RGBA, hex string) any {
	c, ok := parseHex(hex)
	if !ok {
		return nil
	}
	b := img.Bounds()
	minX, minY, maxX, maxY := b.Max.X, b.Max.Y, -1, -1
	for y := b.Min.Y; y < b.Max.Y; y++ {
		row := img.Pix[img.PixOffset(b.Min.X, y):]
		for x := 0; x < b.Dx(); x++ {
			p := row[x*4 : x*4+3]
			if p[0] == c.R && p[1] == c.G && p[2] == c.B {
				if x+b.Min.X < minX {
					minX = x + b.Min.X
				}
				if x+b.Min.X > maxX {
					maxX = x + b.Min.X
				}
				if y < minY {
					minY = y
				}
				if y > maxY {
					maxY = y
				}
			}
		}
	}
	if maxX < 0 {
		return nil
	}
	return []any{float64(minX), float64(minY), float64(maxX - minX + 1), float64(maxY - minY + 1)}
}
