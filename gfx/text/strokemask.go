package text

import (
	"image"
	"math"
	"sync"

	"browser/gfx"
	"browser/internal/geom"
)

// Stroked glyph coverage masks (CSS -webkit-text-stroke, canvas
// strokeText, SVG text stroke) are cached like fill masks, keyed also by
// the device stroke width and join, so stroked paragraphs cost about as
// much as filled ones instead of stroking every outline on each paint.

// maxStrokeMaskPx bounds the device stroke width the mask cache handles;
// wider strokes are rendered as paths.
const maxStrokeMaskPx = maxMaskGlyphPx / 8

type strokeKey struct {
	maskKey
	width int32 // device px * 16
	join  gfx.LineJoin
	limit int32 // miter limit * 16
}

// maxStrokeMaskBytes bounds the total coverage bytes of the cache.
const maxStrokeMaskBytes = 32 << 20

var strokeMasks = struct {
	mu    sync.Mutex
	m     map[strokeKey]*image.Alpha
	bytes int
}{m: map[strokeKey]*image.Alpha{}}

func clearStrokeMasks() {
	strokeMasks.mu.Lock()
	clear(strokeMasks.m)
	strokeMasks.bytes = 0
	strokeMasks.mu.Unlock()
}

// strokeMasked strokes run through cached masks when the canvas transform
// is an unrotated uniform scale and the style is plain (no dashes, not
// non-scaling); it reports false when the caller must stroke the path.
func strokeMasked(c *gfx.Canvas, run ShapedRun, origin geom.Point, style gfx.StrokeStyle, paint gfx.Paint) bool {
	m := c.Transform()
	if !(m.B == 0 && m.C == 0 && m.A > 0 && math.Abs(m.A-m.D) < 1e-9*m.A) || len(style.Dash) > 0 || style.NonScaling {
		return false
	}
	devW := style.Width * m.A
	if !(devW > 0) || devW > maxStrokeMaskPx {
		return devW <= 0 // nothing to paint
	}
	maxSize := 0.0
	for _, g := range run {
		maxSize = math.Max(maxSize, g.Size)
	}
	if maxSize*m.A > maxMaskGlyphPx {
		return false
	}
	limit := style.MiterLimit
	if !(limit > 0) || math.IsInf(limit, 0) {
		limit = 10
	}
	if limit > 10 {
		return false // huge miter pads: path rendering
	}
	w16 := int32(math.Round(devW * 16))
	l16 := int32(math.Round(limit * 16))
	pad := int(math.Ceil(devW*limit/2)) + 2
	if style.Join != gfx.MiterJoin && style.Join != gfx.MiterClipJoin {
		pad = int(math.Ceil(devW/2)) + 2
	}
	drawMaskedFn(c, run, origin, paint, m, func(f Face, g GlyphID, devSize float64, sub int) *image.Alpha {
		return strokeGlyphMask(f, g, devSize, sub, w16, style.Join, l16, pad)
	}, pad)
	return true
}

// strokeGlyphMask returns the coverage of the outline of glyph g stroked
// at width w16/16 device px, pen at (sub/subpixelSteps, 0); Rect relative
// to the pen.
func strokeGlyphMask(f Face, g GlyphID, devSize float64, sub int, w16 int32, join gfx.LineJoin, l16 int32, pad int) *image.Alpha {
	bold, obl := syntheticFlags(f)
	key := strokeKey{maskKey: maskKey{face: f.ID(), gid: g, size: int32(math.Round(devSize * 16)), sub: uint8(sub), bold: bold, obliq: obl},
		width: w16, join: join, limit: l16}
	lut := smallTextLUT(devSize)
	if lut != nil {
		key.tune = uint16(lut[128]) | 1<<8
	}
	strokeMasks.mu.Lock()
	m, ok := strokeMasks.m[key]
	strokeMasks.mu.Unlock()
	if ok {
		return m
	}
	size := float64(key.size) / 16
	p := f.GlyphPath(g)
	var mask *image.Alpha
	if p.Empty() {
		mask = image.NewAlpha(image.Rectangle{})
	} else {
		tp := p.Transformed(glyphTransform(f, size, float64(sub)/subpixelSteps, 0))
		if bold {
			tp = embolden(tp, emboldenWidth(size), gfx.DefaultTolerance)
		}
		sp := gfx.StrokeToPath(tp, gfx.StrokeStyle{Width: float64(w16) / 16, Join: join, MiterLimit: float64(l16) / 16}, gfx.DefaultTolerance)
		b := tp.ControlBounds()
		r := image.Rect(int(math.Floor(b.Min.X))-pad, int(math.Floor(b.Min.Y))-pad, int(math.Ceil(b.Max.X))+pad, int(math.Ceil(b.Max.Y))+pad)
		if r.Dx() > 4*maxMaskGlyphPx || r.Dy() > 4*maxMaskGlyphPx {
			r = r.Intersect(image.Rect(-2*maxMaskGlyphPx, -2*maxMaskGlyphPx, 2*maxMaskGlyphPx, 2*maxMaskGlyphPx))
		}
		mask = gfx.RasterizeMask(sp, geom.Identity, gfx.NonZero, r)
		if lut != nil {
			for i, a := range mask.Pix {
				mask.Pix[i] = lut[a]
			}
		}
	}
	strokeMasks.mu.Lock()
	if len(strokeMasks.m) >= maxMaskCacheLen || strokeMasks.bytes+len(mask.Pix) > maxStrokeMaskBytes {
		clear(strokeMasks.m)
		strokeMasks.bytes = 0
	}
	if _, dup := strokeMasks.m[key]; !dup {
		strokeMasks.bytes += len(mask.Pix)
	}
	strokeMasks.m[key] = mask
	strokeMasks.mu.Unlock()
	return mask
}
