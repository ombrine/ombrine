package canvas

import (
	"encoding/binary"
	"image"
	"image/color"
	"math"
	"math/rand"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/internal/geom"
)

var fuzzNums = []float64{0, 1, -1, 0.5, 2, 3, 10, 25, 50, 100, -50, 1e3, 1e6, -1e6, 1e15, 1e300, -1e300,
	math.Inf(1), math.Inf(-1), math.NaN(), math.MaxFloat64, -math.MaxFloat64, math.SmallestNonzeroFloat64,
	1e-9, math.Pi, 2 * math.Pi, -math.Pi / 2, 1 << 31, -(1 << 31), 33.3}

var fuzzStrings = []string{"", "#0f0", "red", "rgba(0,0,255,0.5)", "bogus", "currentcolor", "transparent",
	"10px sans-serif", "bold 40px serif", "italic 1e9px monospace", "999999px x", "0px serif", "50% serif",
	"blur(3px)", "blur(1000px)", "drop-shadow(5px 5px 10px red)", "grayscale(1) invert(1)", "none", "url(#a)",
	"copy", "xor", "multiply", "destination-in", "lighter", "source-over", "hue",
	"round", "square", "bevel", "miter", "butt", "center", "right", "end", "top", "middle", "bottom", "hanging",
	"rtl", "ltr", "inherit", "1em", "-5px", "100px", "Hello, world", "שלום abc", "\t\n x \u200b", "repeat", "no-repeat",
	"repeat-x", "M0 0 L10 10 Z", "M 1e308 1e308 L -1e308 -1e308", "high", "low", "none", "condensed", "small-caps"}

type fuzzReader struct {
	b []byte
	i int
}

func (r *fuzzReader) byte() byte {
	if r.i >= len(r.b) {
		return 0
	}
	v := r.b[r.i]
	r.i++
	return v
}

func (r *fuzzReader) done() bool { return r.i >= len(r.b) }

func (r *fuzzReader) num() float64 {
	k := r.byte()
	if int(k) < len(fuzzNums) {
		return fuzzNums[k]
	}
	if k < 200 {
		return float64(int(k)-150) * 1.7
	}
	var buf [8]byte
	for i := range buf {
		buf[i] = r.byte()
	}
	return math.Float64frombits(binary.LittleEndian.Uint64(buf[:]))
}

func (r *fuzzReader) str() string { return fuzzStrings[int(r.byte())%len(fuzzStrings)] }
func (r *fuzzReader) small() int  { return int(r.byte()) - 64 }

// runOps interprets data as a sequence of API calls; it reports any single
// call that takes longer than limit.
func runOps(t testing.TB, data []byte, limit time.Duration) {
	c := NewContext2D(64, 48, fonts(), DefaultOptions())
	other := NewContext2D(16, 12, fonts(), Options{Alpha: false})
	other.SetFillStyleString("#08f")
	other.FillRect(2, 2, 10, 6)
	path := NewPath2D()
	var grad *CanvasGradient
	var pat *CanvasPattern
	var id *ImageData
	r := &fuzzReader{b: data}
	ops := 0
	for !r.done() && ops < 400 {
		ops++
		op := r.byte() % 72
		start := time.Now()
		switch op {
		case 0:
			c.Save()
		case 1:
			c.Restore()
		case 2:
			c.Translate(r.num(), r.num())
		case 3:
			c.Scale(r.num(), r.num())
		case 4:
			c.Rotate(r.num())
		case 5:
			c.Transform(r.num(), r.num(), r.num(), r.num(), r.num(), r.num())
		case 6:
			c.SetTransform(r.num(), r.num(), r.num(), r.num(), r.num(), r.num())
		case 7:
			c.ResetTransform()
		case 8:
			c.SetGlobalAlpha(r.num())
		case 9:
			c.SetGlobalCompositeOperation(r.str())
		case 10:
			c.SetFillStyleString(r.str())
		case 11:
			c.SetStrokeStyleString(r.str())
		case 12:
			g, err := c.CreateLinearGradient(r.num(), r.num(), r.num(), r.num())
			if err == nil {
				grad = g
				grad.AddColorStop(r.num(), r.str())
				grad.AddColorStop(r.num(), r.str())
				c.SetFillStyleGradient(grad)
			}
		case 13:
			g, err := c.CreateRadialGradient(r.num(), r.num(), r.num(), r.num(), r.num(), r.num())
			if err == nil {
				grad = g
				grad.AddColorStop(0, "#f00")
				grad.AddColorStop(1, r.str())
				c.SetStrokeStyleGradient(grad)
			}
		case 14:
			g, err := c.CreateConicGradient(r.num(), r.num(), r.num())
			if err == nil {
				grad = g
				grad.AddColorStop(r.num(), "#00f")
				c.SetFillStyleGradient(grad)
			}
		case 15:
			p, err := c.CreatePattern(other.Bitmap(), r.str())
			if err == nil {
				pat = p
				pat.SetTransform(geom.Matrix{A: r.num(), B: r.num(), C: r.num(), D: r.num(), E: r.num(), F: r.num()})
				c.SetFillStylePattern(pat)
			}
		case 16:
			c.SetLineWidth(r.num())
		case 17:
			c.SetLineCap(r.str())
		case 18:
			c.SetLineJoin(r.str())
		case 19:
			c.SetMiterLimit(r.num())
		case 20:
			n := int(r.byte() % 9)
			d := make([]float64, n)
			for i := range d {
				d[i] = r.num()
			}
			c.SetLineDash(d)
		case 21:
			c.SetLineDashOffset(r.num())
		case 22:
			c.SetShadowOffsetX(r.num())
			c.SetShadowOffsetY(r.num())
		case 23:
			c.SetShadowBlur(r.num())
		case 24:
			c.SetShadowColor(r.str())
		case 25:
			c.SetFont(r.str())
		case 26:
			c.SetTextAlign(r.str())
		case 27:
			c.SetTextBaseline(r.str())
		case 28:
			c.SetDirection(r.str())
		case 29:
			c.SetLetterSpacing(r.str())
			c.SetWordSpacing(r.str())
		case 30:
			c.SetFilter(r.str())
		case 31:
			c.SetImageSmoothingEnabled(r.byte()&1 == 0)
			c.SetImageSmoothingQuality(r.str())
		case 32:
			c.BeginPath()
		case 33:
			c.ClosePath()
		case 34:
			c.MoveTo(r.num(), r.num())
		case 35:
			c.LineTo(r.num(), r.num())
		case 36:
			c.QuadraticCurveTo(r.num(), r.num(), r.num(), r.num())
		case 37:
			c.BezierCurveTo(r.num(), r.num(), r.num(), r.num(), r.num(), r.num())
		case 38:
			c.ArcTo(r.num(), r.num(), r.num(), r.num(), r.num())
		case 39:
			c.Arc(r.num(), r.num(), r.num(), r.num(), r.num(), r.byte()&1 == 0)
		case 40:
			c.Ellipse(r.num(), r.num(), r.num(), r.num(), r.num(), r.num(), r.num(), r.byte()&1 == 0)
		case 41:
			c.Rect(r.num(), r.num(), r.num(), r.num())
		case 42:
			n := int(r.byte() % 6)
			radii := make([]Radius, n)
			for i := range radii {
				radii[i] = Radius{r.num(), r.num()}
			}
			c.RoundRect(r.num(), r.num(), r.num(), r.num(), radii...)
		case 43:
			c.Fill(FillRule(r.byte() & 1))
		case 44:
			c.Stroke()
		case 45:
			c.Clip(FillRule(r.byte() & 1))
		case 46:
			c.IsPointInPath(r.num(), r.num(), NonZero)
			c.IsPointInStroke(r.num(), r.num())
		case 47:
			c.FillRect(r.num(), r.num(), r.num(), r.num())
		case 48:
			c.StrokeRect(r.num(), r.num(), r.num(), r.num())
		case 49:
			c.ClearRect(r.num(), r.num(), r.num(), r.num())
		case 50:
			c.FillText(r.str(), r.num(), r.num())
		case 51:
			c.StrokeText(r.str(), r.num(), r.num(), r.num())
		case 52:
			c.MeasureText(r.str())
		case 53:
			c.DrawImage(other.Bitmap(), r.num(), r.num(), r.num(), r.num(), r.num(), r.num(), r.num(), r.num())
		case 54:
			c.DrawImageScaled(c.Bitmap(), r.num(), r.num(), r.num(), r.num())
		case 55:
			d, err := c.GetImageData(r.small(), r.small(), r.small(), r.small())
			if err == nil {
				id = d
			}
		case 56:
			if id != nil {
				c.PutImageDataDirty(id, r.small(), r.small(), r.small(), r.small(), r.small(), r.small())
			}
		case 57:
			d, err := c.CreateImageData(r.small(), r.small())
			if err == nil {
				id = d
			}
		case 58:
			path.MoveTo(r.num(), r.num())
			path.LineTo(r.num(), r.num())
		case 59:
			path.Arc(r.num(), r.num(), r.num(), r.num(), r.num(), false)
			path.ArcTo(r.num(), r.num(), r.num(), r.num(), r.num())
		case 60:
			path.AddPath(ParsePath2D(r.str()), geom.Matrix{A: r.num(), D: r.num(), E: r.num()})
		case 61:
			c.FillPath(path, NonZero)
		case 62:
			c.StrokePath(path)
		case 63:
			c.ClipPath(path, EvenOdd)
		case 64:
			c.IsPointInPath2D(path, r.num(), r.num(), EvenOdd)
			c.IsPointInStroke2D(path, r.num(), r.num())
		case 65:
			c.Reset()
		case 66:
			c.Resize(int(r.byte()), int(r.byte()))
		case 67:
			c.SetFontStretch(r.str())
			c.SetFontVariantCaps(r.str())
			c.SetFontKerning(r.str())
			c.SetTextRendering(r.str())
		case 68:
			c.DrawFocusIfNeeded(true, nil)
		case 69:
			c.Ellipse(r.num(), r.num(), r.num(), r.num(), r.num(), r.num(), r.num(), true)
			c.Fill(NonZero)
		case 70:
			c.SetFillStyle(pat)
			c.SetStrokeStyle(grad)
		case 71:
			_ = c.ToPNG()
		}
		if d := time.Since(start); d > limit {
			t.Fatalf("op %d took %v (data %x)", op, d, data)
		}
	}
	_ = c.FillStyle()
	_ = c.GetTransform()
}

func FuzzContextOps(f *testing.F) {
	f.Add([]byte{10, 1, 47, 0, 0, 7, 7})
	f.Add([]byte{23, 9, 24, 2, 34, 0, 0, 35, 8, 8, 44, 43, 0})
	f.Add([]byte{30, 14, 50, 44, 3, 5, 25, 9, 52, 45})
	f.Add([]byte{5, 17, 17, 17, 17, 17, 17, 39, 3, 3, 9, 0, 6, 0, 43, 0})
	f.Add([]byte{15, 49, 61, 2, 2, 53, 0, 0, 7, 7, 1, 1, 9, 9})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4096 {
			return
		}
		fuzzcheck.Run(t, func() { runOps(t, data, 3*time.Second) }, data)
	})
}

// TestRandomOps drives random call sequences (including non-finite and huge
// numbers) and checks for panics and excessive time.
func TestRandomOps(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	n := 300
	if testing.Short() {
		n = 50
	}
	start := time.Now()
	for i := 0; i < n; i++ {
		data := make([]byte, 20+rng.Intn(300))
		rng.Read(data)
		runOps(t, data, 2*time.Second)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("random ops took %v", d)
	}
}

// Images of any type work as sources.
func TestImageSources(t *testing.T) {
	c := newCtx(20, 20)
	srcs := []image.Image{
		image.NewRGBA(image.Rect(0, 0, 4, 4)),
		image.NewNRGBA(image.Rect(0, 0, 4, 4)),
		image.NewGray(image.Rect(0, 0, 4, 4)),
		image.NewYCbCr(image.Rect(0, 0, 4, 4), image.YCbCrSubsampleRatio420),
		image.NewPaletted(image.Rect(0, 0, 4, 4), color.Palette{color.Black, color.White}),
		image.NewUniform(color.White), // huge bounds: rejected without allocating
	}
	for _, s := range srcs {
		c.DrawImageScaled(s, 0, 0, 20, 20)
		c.CreatePattern(s, "repeat")
	}
}
