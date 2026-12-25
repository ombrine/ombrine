package text

import (
	"image"
	"math"
	"sync"

	"browser/gfx"
	"browser/internal/geom"
)

// Glyph coverage masks are cached for unrotated, uniformly scaled text,
// keyed by (face, glyph, device size bucket, horizontal subpixel offset,
// synthetic flags). Other transforms render glyph outlines as paths.

const (
	subpixelSteps     = 4
	maxMaskGlyphPx    = 256 // larger device sizes use path rendering
	maxMaskCacheLen   = 8192
	maxMaskCacheBytes = 32 << 20
)

type maskKey struct {
	face  uint64
	gid   GlyphID
	size  int32 // device px * 16
	sub   uint8
	bold  bool
	obliq bool
	tune  uint16 // small-text contrast setting the mask was built with
}

type maskCache struct {
	mu    sync.Mutex
	m     map[maskKey]*image.Alpha
	bytes int64
}

var glyphMasks = &maskCache{m: map[maskKey]*image.Alpha{}}

// glyphMask returns the coverage of glyph g of face f at device size with
// the pen at (sub/subpixelSteps, 0). The mask's Rect is relative to the pen.
func glyphMask(f Face, g GlyphID, devSize float64, sub int) *image.Alpha {
	bold, obl := syntheticFlags(f)
	key := maskKey{face: f.ID(), gid: g, size: int32(math.Round(devSize * 16)), sub: uint8(sub), bold: bold, obliq: obl}
	lut := smallTextLUT(devSize)
	if lut != nil {
		key.tune = uint16(lut[128]) | 1<<8
	}
	glyphMasks.mu.Lock()
	m, ok := glyphMasks.m[key]
	glyphMasks.mu.Unlock()
	if ok {
		return m
	}
	size := float64(key.size) / 16
	p := f.GlyphPath(g)
	var mask *image.Alpha
	if p.Empty() {
		mask = image.NewAlpha(image.Rectangle{})
	} else {
		mtx := glyphTransform(f, size, float64(sub)/subpixelSteps, 0)
		tp := p.Transformed(mtx)
		if bold {
			tp = embolden(tp, emboldenWidth(size), gfx.DefaultTolerance)
		}
		b := tp.ControlBounds()
		r := image.Rect(int(math.Floor(b.Min.X))-1, int(math.Floor(b.Min.Y))-1, int(math.Ceil(b.Max.X))+1, int(math.Ceil(b.Max.Y))+1)
		if r.Dx() > 4*maxMaskGlyphPx || r.Dy() > 4*maxMaskGlyphPx {
			r = r.Intersect(image.Rect(-2*maxMaskGlyphPx, -2*maxMaskGlyphPx, 2*maxMaskGlyphPx, 2*maxMaskGlyphPx))
		}
		mask = gfx.RasterizeMask(tp, geom.Identity, gfx.NonZero, r)
		if lut != nil {
			for i, a := range mask.Pix {
				mask.Pix[i] = lut[a]
			}
		}
	}
	maskCost := int64(len(mask.Pix)) + 64
	glyphMasks.mu.Lock()
	if len(glyphMasks.m) >= maxMaskCacheLen || glyphMasks.bytes+maskCost > maxMaskCacheBytes {
		clear(glyphMasks.m)
		glyphMasks.bytes = 0
	}
	if maskCost <= maxMaskCacheBytes {
		if old, ok := glyphMasks.m[key]; ok && old != nil {
			glyphMasks.bytes -= int64(len(old.Pix)) + 64
		}
		glyphMasks.m[key] = mask
		glyphMasks.bytes += maskCost
	}
	glyphMasks.mu.Unlock()
	return mask
}

// SmallTextContrast is the coverage boost applied to glyph masks of
// small text (0 disables it). Skia on Linux, which Chrome uses, renders
// text with gamma 1.2 and contrast 0.2 against linear coverage, so thin
// stems at 12-14px look darker and crisper than plain linear coverage.
// The boost is full up to smallTextFull px and fades out at smallTextMax px.
// Change it only between frames: masks are cached per setting.
var SmallTextContrast = 0.25

const (
	smallTextFull = 14.0
	smallTextMax  = 24.0
)

var smallLUTs struct {
	mu   sync.Mutex
	key  float64
	luts [11]*[256]uint8 // by fade step
}

// smallTextLUT returns the coverage curve for devSize, or nil for none.
func smallTextLUT(devSize float64) *[256]uint8 {
	c := SmallTextContrast
	if !(c > 0) || devSize >= smallTextMax {
		return nil
	}
	c = math.Min(c, 1)
	step := 10
	if devSize > smallTextFull {
		step = int(math.Round(10 * (smallTextMax - devSize) / (smallTextMax - smallTextFull)))
	}
	if step <= 0 {
		return nil
	}
	smallLUTs.mu.Lock()
	defer smallLUTs.mu.Unlock()
	if smallLUTs.key != c {
		smallLUTs.key = c
		smallLUTs.luts = [11]*[256]uint8{}
	}
	if l := smallLUTs.luts[step]; l != nil {
		return l
	}
	k := c * float64(step) / 10
	l := new([256]uint8)
	for i := range l {
		a := float64(i) / 255
		// gamma lift of partial coverage plus a contrast S-curve that
		// keeps 0 and 1 fixed.
		g := math.Pow(a, 1/(1+k))
		s := g + k*g*(1-g)*(g-0.5)*2
		l[i] = uint8(math.Round(255 * math.Max(0, math.Min(1, s))))
	}
	smallLUTs.luts[step] = l
	return l
}

// DrawText fills the glyphs of run with paint, the run's baseline origin
// at origin (user space), honoring the canvas transform, clip, alpha,
// operator and shadow. Unrotated text uses cached subpixel-positioned
// coverage masks; other transforms fill the outlines.
func DrawText(c *gfx.Canvas, run ShapedRun, origin geom.Point, paint gfx.Paint) {
	if len(run) == 0 {
		return
	}
	if drawColorRun(c, run, origin, paint) { // color glyphs (colorglyph.go)
		return
	}
	if c.VectorSink() != nil { // vector mode (vector.go)
		vectorText(c, run, "", origin, paint, nil)
		return
	}
	m := c.Transform()
	if m.B == 0 && m.C == 0 && m.A > 0 && math.Abs(m.A-m.D) < 1e-9*m.A {
		maxSize := 0.0
		for _, g := range run {
			maxSize = math.Max(maxSize, g.Size)
		}
		if maxSize*m.A <= maxMaskGlyphPx {
			drawMasked(c, run, origin, paint, m)
			return
		}
	}
	c.Fill(run.Path(origin), gfx.NonZero, paint)
}

type placed struct {
	mask   *image.Alpha
	dx, dy int
}

func drawMasked(c *gfx.Canvas, run ShapedRun, origin geom.Point, paint gfx.Paint, m geom.Matrix) {
	drawMaskedFn(c, run, origin, paint, m, glyphMask, 0)
}

// drawMaskedFn composites the per-glyph masks returned by maskFn (pad:
// how far they may reach beyond the glyph box, for culling).
func drawMaskedFn(c *gfx.Canvas, run ShapedRun, origin geom.Point, paint gfx.Paint, m geom.Matrix,
	maskFn func(f Face, g GlyphID, devSize float64, sub int) *image.Alpha, pad int) {
	s := m.A
	// Region worth rendering: clip bounds, extended for shadows.
	cb := c.ClipBounds()
	if sh := c.Shadow(); sh.Color != nil {
		pad := sh.Blur*2 + 2
		ext := geom.Rect{Min: geom.Point{X: cb.Min.X - sh.OffsetX - pad, Y: cb.Min.Y - sh.OffsetY - pad},
			Max: geom.Point{X: cb.Max.X - sh.OffsetX + pad, Y: cb.Max.Y - sh.OffsetY + pad}}
		cb = cb.Union(ext)
	}
	clipR := image.Rect(int(math.Floor(cb.Min.X)), int(math.Floor(cb.Min.Y)), int(math.Ceil(cb.Max.X)), int(math.Ceil(cb.Max.Y)))
	var ps []placed
	var bounds image.Rectangle
	for _, g := range run {
		if g.Face == nil {
			continue
		}
		x := m.E + s*(origin.X+g.X+g.XOffset)
		y := m.F + s*(origin.Y+g.Y+g.YOffset)
		if !finite(x) || !finite(y) || math.Abs(x) > 1<<24 || math.Abs(y) > 1<<24 {
			continue
		}
		ix := math.Floor(x)
		sub := int(math.Round((x - ix) * subpixelSteps))
		if sub == subpixelSteps {
			ix++
			sub = 0
		}
		iy := int(math.Round(y))
		devSize := g.Size * s
		// cheap cull before rasterizing: glyph box ≈ ±devSize around pen
		est := image.Rect(int(ix)-int(devSize)-2, iy-int(devSize*1.5)-2, int(ix)+int(devSize*2)+2, iy+int(devSize)+2)
		if !est.Inset(-pad).Overlaps(clipR) {
			continue
		}
		mask := maskFn(g.Face, g.ID, devSize, sub)
		if mask.Rect.Empty() {
			continue
		}
		p := placed{mask, int(ix), iy}
		ps = append(ps, p)
		bounds = bounds.Union(mask.Rect.Add(image.Pt(p.dx, p.dy)))
	}
	bounds = bounds.Intersect(clipR)
	if bounds.Empty() {
		if c.CompositeOp().Unbounded() {
			c.Fill(&gfx.Path{}, gfx.NonZero, paint)
		}
		return
	}
	if len(ps) == 1 {
		p := ps[0]
		c.FillMask(p.mask, p.dx, p.dy, paint)
		return
	}
	run8 := c.TempAlpha(bounds)
	defer c.ReleaseTemp(run8)
	for _, p := range ps {
		r := p.mask.Rect.Add(image.Pt(p.dx, p.dy)).Intersect(bounds)
		for y := r.Min.Y; y < r.Max.Y; y++ {
			so := p.mask.PixOffset(r.Min.X-p.dx, y-p.dy)
			do := run8.PixOffset(r.Min.X, y)
			src := p.mask.Pix[so : so+r.Dx()]
			dst := run8.Pix[do : do+r.Dx()]
			for i, v := range src {
				if v == 0 {
					continue
				}
				t := uint32(dst[i]) + uint32(v)
				if t > 255 {
					t = 255
				}
				dst[i] = uint8(t)
			}
		}
	}
	c.FillMask(run8, 0, 0, paint)
}

// StrokeText strokes the glyph outlines of run (canvas strokeText, SVG
// text stroke).
func StrokeText(c *gfx.Canvas, run ShapedRun, origin geom.Point, style gfx.StrokeStyle, paint gfx.Paint) {
	if len(run) == 0 {
		return
	}
	if c.VectorSink() != nil { // vector mode (vector.go)
		vectorText(c, run, "", origin, paint, &style)
		return
	}
	if strokeMasked(c, run, origin, style, paint) { // strokemask.go
		return
	}
	c.Stroke(run.Path(origin), style, paint)
}

// ClearGlyphCache drops all cached glyph masks.
func ClearGlyphCache() {
	glyphMasks.mu.Lock()
	clear(glyphMasks.m)
	glyphMasks.mu.Unlock()
	clearStrokeMasks()
	clearBitmapCache()
}
