package gfx

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"runtime"
	"testing"

	"browser/internal/geom"
)

// BenchmarkPageRects paints a 1280×800 "page": background, 400 boxes with
// borders, rounded corners and some alpha.
func BenchmarkPageRects(b *testing.B) {
	c, _ := newCanvas(1280, 800)
	for i := 0; i < b.N; i++ {
		c.FillRect(geom.RectXYWH(0, 0, 1280, 800), color.NRGBA{255, 255, 255, 255})
		for k := 0; k < 400; k++ {
			x := float64(k%20) * 64
			y := float64(k/20) * 40
			c.FillRect(geom.RectXYWH(x+2, y+2, 60, 36), color.NRGBA{uint8(k), 200, 100, 255})
			c.StrokeRect(geom.RectXYWH(x+2.5, y+2.5, 59, 35), StrokeStyle{Width: 1}, color.NRGBA{0, 0, 0, 255})
			if k%4 == 0 {
				p := &Path{}
				p.RoundRect(x+10, y+8, 40, 24, UniformRadii(6))
				c.Fill(p, NonZero, color.NRGBA{30, 30, 200, 128})
			}
		}
	}
}

func BenchmarkFillCircle(b *testing.B) {
	c, _ := newCanvas(512, 512)
	p := &Path{}
	p.Circle(256, 256, 200)
	for i := 0; i < b.N; i++ {
		c.Fill(p, NonZero, color.NRGBA{200, 0, 0, 200})
	}
}

func BenchmarkStrokeCurve(b *testing.B) {
	c, _ := newCanvas(512, 512)
	p := &Path{}
	p.MoveTo(10, 10)
	for k := 0; k < 20; k++ {
		p.CubicTo(float64(k*25), 400, float64(k*25+12), 10, float64(k*25+25), 250+100*math.Sin(float64(k)))
	}
	for i := 0; i < b.N; i++ {
		c.Stroke(p, StrokeStyle{Width: 6, Join: RoundJoin, Cap: RoundCap}, color.NRGBA{0, 0, 200, 255})
	}
}

func BenchmarkLinearGradientFullscreen(b *testing.B) {
	c, _ := newCanvas(1280, 800)
	g := NewLinearGradient(0, 0, 1280, 800)
	g.AddColorStop(0, color.NRGBA{255, 0, 0, 255})
	g.AddColorStop(1, color.NRGBA{0, 0, 255, 255})
	for i := 0; i < b.N; i++ {
		c.FillRect(geom.RectXYWH(0, 0, 1280, 800), g)
	}
}

// benchPhoto is an opaque 640×400 image with smooth content.
func benchPhoto() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 640, 400))
	for y := 0; y < 400; y++ {
		for x := 0; x < 640; x++ {
			o := img.PixOffset(x, y)
			img.Pix[o], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = uint8(x), uint8(y), uint8(x+y), 255
		}
	}
	return img
}

// BenchmarkDrawImageUpscale draws a 640×400 image at 2x (CSS images on a
// HiDPI display), bilinear.
func BenchmarkDrawImageUpscale(b *testing.B) {
	c, _ := newCanvas(1280, 800)
	src := benchPhoto()
	for i := 0; i < b.N; i++ {
		c.DrawImage(src, geom.RectXYWH(0, 0, 640, 400), geom.RectXYWH(0.5, 0, 1280, 800), true)
	}
}

// BenchmarkDrawImageScale1Frac draws an image at scale 1 at a fractional
// offset (bilinear).
func BenchmarkDrawImageScale1Frac(b *testing.B) {
	c, _ := newCanvas(1280, 800)
	src := benchPhoto()
	for i := 0; i < b.N; i++ {
		c.DrawImage(src, geom.RectXYWH(0, 0, 640, 400), geom.RectXYWH(100.25, 50.5, 640, 400), true)
	}
}

// BenchmarkBoxShadows paints 60 cards with a blurred shadow (canvas
// shadow path) on a 1280×800 page.
func BenchmarkBoxShadows(b *testing.B) {
	c, _ := newCanvas(1280, 800)
	for i := 0; i < b.N; i++ {
		c.Save()
		c.SetShadow(Shadow{OffsetY: 4, Blur: 16, Color: color.NRGBA{0, 0, 0, 80}})
		for k := 0; k < 60; k++ {
			p := &Path{}
			p.RoundRect(float64(k%10)*125+10, float64(k/10)*130+10, 105, 110, UniformRadii(8))
			c.Fill(p, NonZero, color.NRGBA{255, 255, 255, 255})
		}
		c.Restore()
	}
}

// BenchmarkRoundClipCards clips 60 cards to rounded rectangles and fills
// each with an image and text-like bars (overflow: hidden with
// border-radius).
func BenchmarkRoundClipCards(b *testing.B) {
	c, _ := newCanvas(1280, 800)
	src := benchPhoto()
	for i := 0; i < b.N; i++ {
		for k := 0; k < 60; k++ {
			x, y := float64(k%10)*125+10, float64(k/10)*130+10
			c.Save()
			p := &Path{}
			p.RoundRect(x, y, 105, 110, UniformRadii(12))
			c.ClipPath(p, NonZero)
			c.DrawImage(src, geom.RectXYWH(0, 0, 640, 400), geom.RectXYWH(x, y, 105, 66), true)
			for l := 0; l < 4; l++ {
				c.FillRect(geom.RectXYWH(x+6, y+72+float64(l)*9, 90, 5), color.NRGBA{40, 40, 40, 255})
			}
			c.Restore()
		}
	}
}

// BenchmarkPageParallel paints BenchmarkRoundClipCards' page in deferred
// mode (record, then striped rasterization on all cores).
func BenchmarkPageParallel(b *testing.B) {
	for _, w := range []int{1, runtime.GOMAXPROCS(0)} {
		b.Run(fmt.Sprintf("workers=%d", w), func(b *testing.B) { benchPage(b, w) })
	}
}

// benchPage paints 60 cards (shadow, rounded clip, image, text bars),
// deferred over workers goroutines (1: direct painting).
func benchPage(b *testing.B, workers int) {
	_, img := newCanvas(1280, 800)
	src := benchPhoto()
	for i := 0; i < b.N; i++ {
		c := NewCanvas(img)
		c.BeginParallel(workers)
		c.FillRect(geom.RectXYWH(0, 0, 1280, 800), color.NRGBA{250, 250, 250, 255})
		for k := 0; k < 60; k++ {
			x, y := float64(k%10)*125+10, float64(k/10)*130+10
			c.Save()
			c.SetShadow(Shadow{OffsetY: 4, Blur: 16, Color: color.NRGBA{0, 0, 0, 80}})
			p := &Path{}
			p.RoundRect(x, y, 105, 110, UniformRadii(12))
			c.Fill(p, NonZero, color.NRGBA{255, 255, 255, 255})
			c.SetShadow(Shadow{})
			c.ClipPath(p, NonZero)
			c.DrawImage(src, geom.RectXYWH(0, 0, 640, 400), geom.RectXYWH(x, y, 105, 66), true)
			for l := 0; l < 4; l++ {
				c.FillRect(geom.RectXYWH(x+6, y+72+float64(l)*9, 90, 5), color.NRGBA{40, 40, 40, 255})
			}
			c.Restore()
		}
		c.Flush()
	}
}
