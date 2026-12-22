package gfx

import (
	"image"
	"image/color"
	"math"

	"browser/internal/geom"
)

// Shadow describes canvas-style shadows. Offsets and blur are in device
// pixels (not affected by the transform, per the canvas spec); the blur is
// a Gaussian with σ = Blur/2 approximated by three box blurs.
type Shadow struct {
	OffsetX, OffsetY float64
	Blur             float64
	Color            color.Color
}

func (s Shadow) active() bool {
	if s.Color == nil {
		return false
	}
	_, _, _, a := s.Color.RGBA()
	if a == 0 {
		return false
	}
	return s.Blur > 0 || s.OffsetX != 0 || s.OffsetY != 0
}

// clipRegion is an immutable clip: pixels outside r are clipped; mask (if
// non-nil) holds per-pixel coverage over r with stride r.Dx().
type clipRegion struct {
	r    image.Rectangle
	mask []uint8
}

func (cr *clipRegion) row(y, x0, n int) []uint8 {
	if cr == nil || cr.mask == nil {
		return nil
	}
	off := (y-cr.r.Min.Y)*cr.r.Dx() + (x0 - cr.r.Min.X)
	return cr.mask[off : off+n]
}

type state struct {
	ctm    geom.Matrix
	clip   *clipRegion // nil = no clip (whole target)
	alpha  float64
	op     CompositeOp
	shadow Shadow
	// image smoothing (canvas imageSmoothingEnabled / imageSmoothingQuality)
	noSmoothing bool
	smoothQ     Filter
}

type layer struct {
	img        *image.RGBA
	parent     *image.RGBA
	opacity    float64
	op         CompositeOp
	mask       *image.Alpha
	stackDepth int // len(stack) after the implicit save at push
	noop       bool
}

// Canvas draws onto a premultiplied *image.RGBA. A Canvas is not safe for
// concurrent use.
type Canvas struct {
	base       *image.RGBA
	dst        *image.RGBA
	st         state
	stack      []state
	extraSaves int // saves beyond maxSaveDepth (ignored, but counted)
	layers     []*layer
	ras        rasterizer
	mbuf       []uint8
	sbuf       []uint8
	zbuf       []uint8
}

const (
	maxSaveDepth  = 4096
	maxLayerDepth = 64
)

// NewCanvas returns a canvas drawing into img (which must use premultiplied
// alpha, as image.RGBA does).
func NewCanvas(img *image.RGBA) *Canvas {
	c := &Canvas{base: img, dst: img}
	c.st = defaultState()
	return c
}

func defaultState() state {
	return state{ctm: geom.Identity, alpha: 1, op: SourceOver}
}

// Image returns the canvas' base image.
func (c *Canvas) Image() *image.RGBA { return c.base }

// Target returns the image currently drawn into (a layer while one is pushed).
func (c *Canvas) Target() *image.RGBA { return c.dst }

// Reset restores the initial state, pops all layers (discarding them) and
// clears the base image to transparent (canvas reset()).
func (c *Canvas) Reset() {
	c.layers = nil
	c.dst = c.base
	c.stack = nil
	c.extraSaves = 0
	c.st = defaultState()
	clear(c.base.Pix)
}

// Save pushes the drawing state (transform, clip, alpha, operator, shadow).
func (c *Canvas) Save() {
	if len(c.stack) >= maxSaveDepth {
		c.extraSaves++
		return
	}
	c.stack = append(c.stack, c.st)
}

// Restore pops the drawing state. It never pops past the state saved by the
// innermost PushLayer.
func (c *Canvas) Restore() {
	if c.extraSaves > 0 {
		c.extraSaves--
		return
	}
	min := 0
	if n := len(c.layers); n > 0 {
		min = c.layers[n-1].stackDepth
	}
	if len(c.stack) <= min {
		return
	}
	c.st = c.stack[len(c.stack)-1]
	c.stack = c.stack[:len(c.stack)-1]
}

// SaveDepth returns the number of saved states.
func (c *Canvas) SaveDepth() int { return len(c.stack) + c.extraSaves }

func (c *Canvas) SetTransform(m geom.Matrix) { c.st.ctm = m }
func (c *Canvas) Transform() geom.Matrix     { return c.st.ctm }

// ConcatTransform post-multiplies the transform: m is applied first (canvas
// transform()).
func (c *Canvas) ConcatTransform(m geom.Matrix) { c.st.ctm = c.st.ctm.Mul(m) }
func (c *Canvas) Translate(x, y float64)        { c.ConcatTransform(geom.Translate(x, y)) }
func (c *Canvas) Scale(x, y float64)            { c.ConcatTransform(geom.Scale(x, y)) }
func (c *Canvas) Rotate(rad float64)            { c.ConcatTransform(geom.Rotate(rad)) }

// SetGlobalAlpha sets the global alpha; values outside [0,1] or NaN are
// ignored (canvas semantics).
func (c *Canvas) SetGlobalAlpha(a float64) {
	if a >= 0 && a <= 1 {
		c.st.alpha = a
	}
}
func (c *Canvas) GlobalAlpha() float64 { return c.st.alpha }

func (c *Canvas) SetCompositeOp(op CompositeOp) {
	if op >= 0 && op < numOps {
		c.st.op = op
	}
}
func (c *Canvas) CompositeOp() CompositeOp { return c.st.op }

// Shadow limits applied by SetShadow.
const (
	MaxShadowBlur   = 1000.0
	MaxShadowOffset = 1 << 20
)

func (c *Canvas) SetShadow(s Shadow) {
	if !finite(s.OffsetX) || !finite(s.OffsetY) {
		return
	}
	if !(s.Blur >= 0) || !finite(s.Blur) {
		s.Blur = 0
	}
	// Clamp so that offscreen buffer sizes and integer conversions stay sane
	// (a blur radius beyond this is visually indistinguishable from "gone").
	s.Blur = math.Min(s.Blur, MaxShadowBlur)
	s.OffsetX = math.Max(-MaxShadowOffset, math.Min(MaxShadowOffset, s.OffsetX))
	s.OffsetY = math.Max(-MaxShadowOffset, math.Min(MaxShadowOffset, s.OffsetY))
	c.st.shadow = s
}
func (c *Canvas) Shadow() Shadow { return c.st.shadow }

// SetImageSmoothing sets the saved image smoothing state used by
// DrawImageSmoothed: enabled selects quality (FilterBilinear or
// FilterBicubic); disabled means nearest neighbor.
func (c *Canvas) SetImageSmoothing(enabled bool, quality Filter) {
	c.st.noSmoothing = !enabled
	if quality == FilterNearest {
		quality = FilterBilinear
	}
	c.st.smoothQ = quality
}

// ImageSmoothing returns the current smoothing state.
func (c *Canvas) ImageSmoothing() (enabled bool, quality Filter) {
	return !c.st.noSmoothing, c.st.smoothQ
}

// DrawImageSmoothed is DrawImage using the canvas' smoothing state.
func (c *Canvas) DrawImageSmoothed(src image.Image, srcRect, dstRect geom.Rect) {
	f := c.st.smoothQ
	if c.st.noSmoothing {
		f = FilterNearest
	}
	c.DrawImageFilter(src, srcRect, dstRect, f)
}

// clipBox returns the device rectangle drawing may touch.
func (c *Canvas) clipBox() image.Rectangle {
	b := c.dst.Rect
	if c.st.clip != nil {
		b = b.Intersect(c.st.clip.r)
	}
	return b
}

// ClipBounds returns the device-space bounds of the current clip.
func (c *Canvas) ClipBounds() geom.Rect {
	b := c.clipBox()
	return geom.Rect{Min: geom.Point{X: float64(b.Min.X), Y: float64(b.Min.Y)}, Max: geom.Point{X: float64(b.Max.X), Y: float64(b.Max.Y)}}
}

// ClipRect intersects the clip with a user-space rectangle. Pixel-aligned
// rectangles under axis-aligned transforms take a fast mask-free path.
func (c *Canvas) ClipRect(r geom.Rect) {
	m := c.st.ctm
	if m.B == 0 && m.C == 0 {
		d := m.TransformRect(r)
		if isInt(d.Min.X) && isInt(d.Min.Y) && isInt(d.Max.X) && isInt(d.Max.Y) {
			ir := image.Rect(int(math.Round(clampCoord(d.Min.X))), int(math.Round(clampCoord(d.Min.Y))),
				int(math.Round(clampCoord(d.Max.X))), int(math.Round(clampCoord(d.Max.Y))))
			c.intersectClipRect(ir)
			return
		}
	}
	p := &Path{}
	p.Rect(r.Min.X, r.Min.Y, r.W(), r.H())
	c.ClipPath(p, NonZero)
}

func isInt(v float64) bool { return math.Abs(v-math.Round(v)) < 1e-6 }

func (c *Canvas) intersectClipRect(ir image.Rectangle) {
	old := c.st.clip
	nb := c.clipBox().Intersect(ir)
	if old == nil || old.mask == nil {
		c.st.clip = &clipRegion{r: nb}
		return
	}
	nm := make([]uint8, nb.Dx()*nb.Dy())
	for y := nb.Min.Y; y < nb.Max.Y; y++ {
		copy(nm[(y-nb.Min.Y)*nb.Dx():], old.row(y, nb.Min.X, nb.Dx()))
	}
	c.st.clip = &clipRegion{r: nb, mask: nm}
}

// ClipPath intersects the clip with p (in user space) filled with rule,
// using an anti-aliased coverage mask.
func (c *Canvas) ClipPath(p *Path, rule FillRule) {
	box := c.clipBox()
	pb, ok := pathDeviceBounds(p, c.st.ctm)
	if ok {
		box = box.Intersect(pb)
	} else {
		box = image.Rectangle{}
	}
	if box.Empty() {
		c.st.clip = &clipRegion{r: image.Rectangle{}}
		return
	}
	w := box.Dx()
	mask := make([]uint8, w*box.Dy())
	old := c.st.clip
	c.ras.rasterizePath(p, c.st.ctm, rule, box, func(y, x int, cov []uint8) {
		row := mask[(y-box.Min.Y)*w+(x-box.Min.X):]
		copy(row, cov)
		if old != nil && old.mask != nil {
			om := old.row(y, x, len(cov))
			for i := range cov {
				row[i] = mul255(uint32(row[i]), uint32(om[i]))
			}
		}
	})
	// shrink to the nonzero bounding box
	nb := image.Rectangle{}
	for y := 0; y < box.Dy(); y++ {
		row := mask[y*w : y*w+w]
		for x, v := range row {
			if v != 0 {
				nb = nb.Union(image.Rect(x, y, x+1, y+1))
				break
			}
		}
		for x := w - 1; x >= 0; x-- {
			if row[x] != 0 {
				nb = nb.Union(image.Rect(x, y, x+1, y+1))
				break
			}
		}
	}
	if nb.Empty() {
		c.st.clip = &clipRegion{r: image.Rectangle{}}
		return
	}
	full := true
	for y := nb.Min.Y; y < nb.Max.Y && full; y++ {
		for _, v := range mask[y*w+nb.Min.X : y*w+nb.Max.X] {
			if v != 255 {
				full = false
				break
			}
		}
	}
	nr := nb.Add(box.Min)
	if full {
		c.st.clip = &clipRegion{r: nr}
		return
	}
	nm := make([]uint8, nb.Dx()*nb.Dy())
	for y := nb.Min.Y; y < nb.Max.Y; y++ {
		copy(nm[(y-nb.Min.Y)*nb.Dx():], mask[y*w+nb.Min.X:y*w+nb.Max.X])
	}
	c.st.clip = &clipRegion{r: nr, mask: nm}
}

// ---- coverage producers ----

// coverage emits the spans of a shape within box.
type coverage struct {
	bounds image.Rectangle // device bounds (conservative)
	emit   func(box image.Rectangle, fn spanFunc)
}

func (c *Canvas) pathCoverage(p *Path, m geom.Matrix, rule FillRule) (coverage, bool) {
	pb, ok := pathDeviceBounds(p, m)
	if !ok {
		return coverage{}, false
	}
	return coverage{bounds: pb, emit: func(box image.Rectangle, fn spanFunc) {
		c.ras.rasterizePath(p, m, rule, box, fn)
	}}, true
}

// rectCoverage returns analytic coverage of a device-space axis-aligned rect.
func (c *Canvas) rectCoverage(d geom.Rect) (coverage, bool) {
	if !finitePt(d.Min) || !finitePt(d.Max) || d.Empty() {
		return coverage{}, false
	}
	x0, y0 := clampCoord(d.Min.X), clampCoord(d.Min.Y)
	x1, y1 := clampCoord(d.Max.X), clampCoord(d.Max.Y)
	b := image.Rect(int(math.Floor(x0)), int(math.Floor(y0)), int(math.Ceil(x1)), int(math.Ceil(y1)))
	return coverage{bounds: b, emit: func(box image.Rectangle, fn spanFunc) {
		box = box.Intersect(b)
		if box.Empty() {
			return
		}
		w := box.Dx()
		if cap(c.zbuf) < w*2 {
			c.zbuf = make([]uint8, w*2)
		}
		xrow := c.zbuf[:w]
		row := c.zbuf[w : 2*w]
		for i := 0; i < w; i++ {
			px := float64(box.Min.X + i)
			xrow[i] = uint8(255*overlap(px, px+1, x0, x1) + 0.5)
		}
		for y := box.Min.Y; y < box.Max.Y; y++ {
			py := float64(y)
			yc := overlap(py, py+1, y0, y1)
			if yc <= 0 {
				continue
			}
			if yc >= 1 {
				fn(y, box.Min.X, xrow)
				continue
			}
			yc8 := uint32(255*yc + 0.5)
			for i := range row {
				row[i] = mul255(uint32(xrow[i]), yc8)
			}
			fn(y, box.Min.X, row)
		}
	}}, true
}

func overlap(a0, a1, b0, b1 float64) float64 {
	lo := math.Max(a0, b0)
	hi := math.Min(a1, b1)
	if hi <= lo {
		return 0
	}
	return hi - lo
}

func maskCoverage(mask *image.Alpha, dx, dy int) coverage {
	b := mask.Rect.Add(image.Pt(dx, dy))
	return coverage{bounds: b, emit: func(box image.Rectangle, fn spanFunc) {
		box = box.Intersect(b)
		if box.Empty() {
			return
		}
		for y := box.Min.Y; y < box.Max.Y; y++ {
			off := mask.PixOffset(box.Min.X-dx, y-dy)
			fn(y, box.Min.X, mask.Pix[off:off+box.Dx()])
		}
	}}
}

// ---- painting ----

func (c *Canvas) alpha8() uint32 {
	return uint32(c.st.alpha*255 + 0.5)
}

func (c *Canvas) bufs(n int) (m, s []uint8) {
	if cap(c.mbuf) < n {
		c.mbuf = make([]uint8, n)
	}
	if cap(c.sbuf) < 4*n {
		c.sbuf = make([]uint8, 4*n)
	}
	return c.mbuf[:n], c.sbuf[:4*n]
}

// paint composites a coverage shape filled with paint, honoring the clip,
// global alpha, operator and shadow.
func (c *Canvas) paint(cv coverage, p Paint) {
	col, sh, solid := resolvePaint(p, c.st.ctm)
	if !solid && sh == nil {
		// Nothing to paint: equivalent to transparent black.
		col, solid = premul{}, true
	}
	if c.st.shadow.active() {
		c.paintWithShadow(cv, col, sh)
		return
	}
	c.paintDirect(cv, col, sh, c.alpha8(), c.st.op)
}

func scalePremul(c premul, a uint32) premul {
	if a == 255 {
		return c
	}
	return premul{mul255(uint32(c[0]), a), mul255(uint32(c[1]), a), mul255(uint32(c[2]), a), mul255(uint32(c[3]), a)}
}

func (c *Canvas) paintDirect(cv coverage, col premul, sh shader, alpha uint32, op CompositeOp) {
	clip := c.st.clip
	cbox := c.clipBox()
	if cbox.Empty() {
		return
	}
	if sh == nil {
		col = scalePremul(col, alpha)
		alpha = 255
	}
	if op.Unbounded() {
		c.paintUnbounded(cv, col, sh, alpha, op, cbox)
		return
	}
	if sh == nil && col[3] == 0 && op != Clear && op != DestinationOut {
		// transparent source with a bounded op: no-op for all bounded ops
		// except those that depend only on source alpha (none change dst
		// when sa=0)
		return
	}
	box := cv.bounds.Intersect(cbox)
	if box.Empty() {
		return
	}
	dst := c.dst
	cv.emit(box, func(y, x int, cov []uint8) {
		n := len(cov)
		m := cov
		mb, sb := c.bufs(n)
		cr := clip.row(y, x, n)
		if cr != nil || alpha != 255 {
			for i := 0; i < n; i++ {
				v := uint32(cov[i])
				if cr != nil {
					v = uint32(mul255(v, uint32(cr[i])))
				}
				if alpha != 255 {
					v = uint32(mul255(v, alpha))
				}
				mb[i] = uint8(v)
			}
			m = mb
		}
		var src []uint8
		if sh != nil {
			sh.shade(x, y, n, sb)
			src = sb
		}
		off := dst.PixOffset(x, y)
		blendBounded(op, dst.Pix[off:off+4*n], col, src, m, n)
	})
}

func (c *Canvas) paintUnbounded(cv coverage, col premul, sh shader, alpha uint32, op CompositeOp, cbox image.Rectangle) {
	w, h := cbox.Dx(), cbox.Dy()
	covMask := make([]uint8, w*h)
	box := cv.bounds.Intersect(cbox)
	if !box.Empty() {
		cv.emit(box, func(y, x int, cov []uint8) {
			row := covMask[(y-cbox.Min.Y)*w+(x-cbox.Min.X):]
			if alpha == 255 {
				copy(row, cov)
			} else {
				for i, v := range cov {
					row[i] = mul255(uint32(v), alpha)
				}
			}
		})
	}
	dst := c.dst
	_, sb := c.bufs(w)
	for y := cbox.Min.Y; y < cbox.Max.Y; y++ {
		var src []uint8
		if sh != nil {
			sh.shade(cbox.Min.X, y, w, sb)
			src = sb
		}
		off := dst.PixOffset(cbox.Min.X, y)
		blendUnbounded(op, dst.Pix[off:off+4*w], col, src, covMask[(y-cbox.Min.Y)*w:(y-cbox.Min.Y+1)*w], c.st.clip.row(y, cbox.Min.X, w), w)
	}
}

// paintWithShadow renders the shape into an offscreen image A, draws the
// blurred, colored, offset shadow B, then A, each with the current operator.
func (c *Canvas) paintWithShadow(cv coverage, col premul, sh shader) {
	s := c.st.shadow
	cbox := c.clipBox()
	if cbox.Empty() {
		return
	}
	sigma := s.Blur / 2
	pad := int(math.Ceil(sigma*3)) + 1
	// Region of A that can influence the visible clip either directly or
	// through the shadow.
	ox, oy := int(math.Round(s.OffsetX)), int(math.Round(s.OffsetY))
	shadowSrc := cbox.Add(image.Pt(-ox, -oy)).Inset(-pad)
	area := cv.bounds.Intersect(cbox.Union(shadowSrc))
	if area.Empty() {
		if c.st.op.Unbounded() {
			c.paintDirect(coverage{}, premul{}, nil, 255, c.st.op)
		}
		return
	}
	// Render A (no global alpha) over r.
	renderA := func(r image.Rectangle) *image.RGBA {
		a := image.NewRGBA(r)
		_, sb := c.bufs(r.Dx())
		cv.emit(r, func(y, x int, cov []uint8) {
			n := len(cov)
			off := a.PixOffset(x, y)
			var src []uint8
			if sh != nil {
				sh.shade(x, y, n, sb)
				src = sb
			}
			blendBounded(SourceOver, a.Pix[off:off+4*n], col, src, cov, n)
		})
		return a
	}
	direct := cv.bounds.Intersect(cbox)
	shadowArea := cv.bounds.Intersect(shadowSrc)
	if rectPixels(area) > 2*(rectPixels(direct)+rectPixels(shadowArea))+4096 {
		// A huge shadow offset puts the shadow source far from the clip:
		// the bounding box of both would be enormous (lab fuzz finding: a
		// ~1e6 px offset allocated gigabytes). Render the two regions
		// separately; A outside them cannot affect the visible result.
		if !shadowArea.Empty() {
			c.compositeShadow(renderA(shadowArea), pad, sigma, ox, oy)
		} else if c.st.op.Unbounded() {
			c.paintDirect(coverage{}, premul{}, nil, 255, c.st.op)
		}
		if !direct.Empty() {
			c.compositeImage(renderA(direct), c.alpha8(), c.st.op, nil, c.st.clip)
		}
		return
	}
	a := renderA(area)
	c.compositeShadow(a, pad, sigma, ox, oy)
	c.compositeImage(a, c.alpha8(), c.st.op, nil, c.st.clip)
}

func rectPixels(r image.Rectangle) float64 {
	if r.Empty() {
		return 0
	}
	return float64(r.Dx()) * float64(r.Dy())
}

// compositeShadow draws shadow B: the alpha of a, blurred, colored and
// offset by (ox, oy) (fractional offsets are rounded to whole pixels).
func (c *Canvas) compositeShadow(a *image.RGBA, pad int, sigma float64, ox, oy int) {
	s := c.st.shadow
	area := a.Rect
	sb2 := area.Inset(-pad)
	alpha := image.NewAlpha(sb2)
	for y := area.Min.Y; y < area.Max.Y; y++ {
		ao := a.PixOffset(area.Min.X, y)
		mo := alpha.PixOffset(area.Min.X, y)
		for x := 0; x < area.Dx(); x++ {
			alpha.Pix[mo+x] = a.Pix[ao+4*x+3]
		}
	}
	if sigma > 0 {
		BlurAlpha(alpha, sigma)
	}
	sc := toPremul(s.Color)
	b := image.NewRGBA(sb2.Add(image.Pt(ox, oy)))
	for i, v := range alpha.Pix {
		if v == 0 {
			continue
		}
		b.Pix[4*i] = mul255(uint32(sc[0]), uint32(v))
		b.Pix[4*i+1] = mul255(uint32(sc[1]), uint32(v))
		b.Pix[4*i+2] = mul255(uint32(sc[2]), uint32(v))
		b.Pix[4*i+3] = mul255(uint32(sc[3]), uint32(v))
	}
	c.compositeImage(b, c.alpha8(), c.st.op, nil, c.st.clip)
}

// compositeImage composites a premultiplied image (positioned by its Rect in
// device space) onto the target with opacity alpha, operator op, optional
// device-space mask and clip.
func (c *Canvas) compositeImage(src *image.RGBA, alpha uint32, op CompositeOp, mask *image.Alpha, clip *clipRegion) {
	cbox := c.dst.Rect
	if clip != nil {
		cbox = cbox.Intersect(clip.r)
	}
	area := cbox
	if !op.Unbounded() {
		area = area.Intersect(src.Rect)
		if mask != nil {
			area = area.Intersect(mask.Rect)
		}
	}
	if area.Empty() {
		return
	}
	w := area.Dx()
	mb, sb := c.bufs(w)
	dst := c.dst
	for y := area.Min.Y; y < area.Max.Y; y++ {
		// source row (transparent outside src.Rect)
		var srow []uint8
		if y >= src.Rect.Min.Y && y < src.Rect.Max.Y && area.Min.X >= src.Rect.Min.X && area.Max.X <= src.Rect.Max.X {
			off := src.PixOffset(area.Min.X, y)
			srow = src.Pix[off : off+4*w]
		} else {
			clear(sb)
			if y >= src.Rect.Min.Y && y < src.Rect.Max.Y {
				x0 := max(area.Min.X, src.Rect.Min.X)
				x1 := min(area.Max.X, src.Rect.Max.X)
				if x1 > x0 {
					off := src.PixOffset(x0, y)
					copy(sb[4*(x0-area.Min.X):], src.Pix[off:off+4*(x1-x0)])
				}
			}
			srow = sb
		}
		// coverage = alpha × mask
		var m []uint8
		if mask != nil || alpha != 255 {
			for i := range mb {
				mb[i] = uint8(alpha)
			}
			if mask != nil {
				for i := 0; i < w; i++ {
					x := area.Min.X + i
					if (image.Point{X: x, Y: y}).In(mask.Rect) {
						mb[i] = mul255(uint32(mb[i]), uint32(mask.Pix[mask.PixOffset(x, y)]))
					} else {
						mb[i] = 0
					}
				}
			}
			m = mb
		}
		off := dst.PixOffset(area.Min.X, y)
		crow := clip.row(y, area.Min.X, w)
		if op.Unbounded() {
			blendUnbounded(op, dst.Pix[off:off+4*w], premul{}, srow, m, crow, w)
		} else {
			if crow != nil {
				if m == nil {
					m = crow
				} else {
					for i := range m {
						m[i] = mul255(uint32(m[i]), uint32(crow[i]))
					}
				}
			}
			blendBounded(op, dst.Pix[off:off+4*w], premul{}, srow, m, w)
		}
	}
}

// Fill fills p (user space) with paint using rule.
func (c *Canvas) Fill(p *Path, rule FillRule, paint Paint) {
	cv, ok := c.pathCoverage(p, c.st.ctm, rule)
	if !ok {
		if c.st.op.Unbounded() {
			c.paintDirect(coverage{}, premul{}, nil, 255, c.st.op)
		}
		return
	}
	c.paint(cv, paint)
}

// Stroke strokes p with style s and paint. The outline is computed in user
// space and then transformed, so non-uniform transforms distort the pen
// correctly; with s.NonScaling it is computed in device space.
func (c *Canvas) Stroke(p *Path, s StrokeStyle, paint Paint) {
	if !(s.Width > 0) {
		return
	}
	if s.NonScaling {
		dp := p.Transformed(c.st.ctm)
		out := StrokeToPath(dp, s, DefaultTolerance)
		cv, ok := c.pathCoverage(out, geom.Identity, NonZero)
		if ok {
			c.paint(cv, paint)
		}
		return
	}
	sc := maxScale(c.st.ctm)
	if !(sc > 0) {
		return
	}
	tol := DefaultTolerance / sc
	// Floor the user-space tolerance relative to the geometry so extreme
	// transforms (e.g. scale(1e12, 1)) cannot explode the segment count.
	if b := p.ControlBounds(); !b.Empty() || b.W() > 0 || b.H() > 0 {
		if floor := (math.Max(b.W(), b.H()) + s.Width) * 1e-6; tol < floor {
			tol = floor
		}
	}
	out := StrokeToPath(p, s, tol)
	cv, ok := c.pathCoverage(out, c.st.ctm, NonZero)
	if !ok {
		return
	}
	c.paint(cv, paint)
}

// FillRect fills a user-space rectangle; axis-aligned transforms use exact
// analytic coverage without path rasterization.
func (c *Canvas) FillRect(r geom.Rect, paint Paint) {
	if r.W() < 0 || r.H() < 0 {
		r = geom.Rect{Min: geom.Point{X: math.Min(r.Min.X, r.Max.X), Y: math.Min(r.Min.Y, r.Max.Y)},
			Max: geom.Point{X: math.Max(r.Min.X, r.Max.X), Y: math.Max(r.Min.Y, r.Max.Y)}}
	}
	m := c.st.ctm
	if m.B == 0 && m.C == 0 {
		cv, ok := c.rectCoverage(m.TransformRect(r))
		if ok {
			c.paint(cv, paint)
		} else if c.st.op.Unbounded() {
			c.paintDirect(coverage{}, premul{}, nil, 255, c.st.op)
		}
		return
	}
	p := &Path{}
	p.Rect(r.Min.X, r.Min.Y, r.W(), r.H())
	c.Fill(p, NonZero, paint)
}

// StrokeRect strokes a user-space rectangle.
func (c *Canvas) StrokeRect(r geom.Rect, s StrokeStyle, paint Paint) {
	p := &Path{}
	p.Rect(r.Min.X, r.Min.Y, r.W(), r.H())
	c.Stroke(p, s, paint)
}

// ClearRect clears a user-space rectangle to transparent black within the
// clip, ignoring alpha, operator and shadow (canvas clearRect).
func (c *Canvas) ClearRect(r geom.Rect) {
	saved := c.st
	c.st.alpha, c.st.op, c.st.shadow = 1, Clear, Shadow{}
	c.FillRect(r, color.NRGBA{0, 0, 0, 255})
	c.st = saved
}

// FillMask paints paint through an alpha mask positioned in device space
// at its own Rect offset by (dx, dy), honoring clip/alpha/op/shadow.
func (c *Canvas) FillMask(mask *image.Alpha, dx, dy int, paint Paint) {
	if mask == nil {
		return
	}
	c.paint(maskCoverage(mask, dx, dy), paint)
}

// DrawImage draws the srcRect portion of src (in src pixel coordinates)
// into dstRect (user space). smooth selects bilinear filtering (canvas
// imageSmoothingEnabled); otherwise nearest neighbor.
func (c *Canvas) DrawImage(src image.Image, srcRect, dstRect geom.Rect, smooth bool) {
	f := FilterNearest
	if smooth {
		f = FilterBilinear
	}
	c.DrawImageFilter(src, srcRect, dstRect, f)
}

// DrawImageFilter is DrawImage with an explicit filter. Large downscales
// with smoothing first build a box-filtered reduction (mipmap) so the
// result does not alias.
func (c *Canvas) DrawImageFilter(src image.Image, srcRect, dstRect geom.Rect, f Filter) {
	if src == nil || srcRect.Empty() || dstRect.W() == 0 || dstRect.H() == 0 {
		return
	}
	img := ToRGBA(src)
	ib := img.Bounds()
	// srcRect → integer sampling rect, clipped to the image
	sr := image.Rect(int(math.Floor(srcRect.Min.X)), int(math.Floor(srcRect.Min.Y)),
		int(math.Ceil(srcRect.Max.X)), int(math.Ceil(srcRect.Max.Y))).Intersect(ib)
	if sr.Empty() {
		return
	}
	// mapping src → user: scale srcRect onto dstRect
	sx := dstRect.W() / srcRect.W()
	sy := dstRect.H() / srcRect.H()
	toUser := geom.Matrix{A: sx, D: sy, E: dstRect.Min.X - srcRect.Min.X*sx, F: dstRect.Min.Y - srcRect.Min.Y*sy}
	full := c.st.ctm.Mul(toUser)

	// Fast path: integer translation, no scaling, source-over-able ops.
	if full.A == 1 && full.D == 1 && full.B == 0 && full.C == 0 && isInt(full.E) && isInt(full.F) &&
		!c.st.shadow.active() && isInt(srcRect.Min.X) && isInt(srcRect.Min.Y) && isInt(srcRect.Max.X) && isInt(srcRect.Max.Y) {
		dx, dy := int(math.Round(full.E)), int(math.Round(full.F))
		sub := img.SubImage(sr).(*image.RGBA)
		moved := &image.RGBA{Pix: sub.Pix, Stride: sub.Stride, Rect: sub.Rect.Add(image.Pt(dx, dy))}
		c.compositeImage(moved, c.alpha8(), c.st.op, nil, c.st.clip)
		return
	}

	// Downscale with mipmaps when shrinking by more than 2x.
	if f != FilterNearest {
		scale := math.Sqrt(math.Abs(full.Det()))
		if scale < 0.5 && scale > 0 {
			level := 0
			s := scale
			for s < 0.5 && level < 12 && sr.Dx() > 1 && sr.Dy() > 1 {
				s *= 2
				level++
			}
			if level > 0 {
				small, k := downsample(img, sr, level)
				img = small
				sr = small.Rect
				// adjust mapping: small pixel (u,v) ↔ original (sr.Min + u*k)
				kx := float64(k.X)
				ky := float64(k.Y)
				origMin := geom.Point{X: float64(k.Min.X), Y: float64(k.Min.Y)}
				adj := geom.Matrix{A: kx, D: ky, E: origMin.X, F: origMin.Y}
				full = full.Mul(adj)
				toUser = toUser.Mul(adj)
			}
		}
	}
	pat := &Pattern{Image: img, Repeat: NoRepeat, Transform: toUser, Filter: f, Rect: sr, clampEdges: true}
	// The destination quad, clipped to the part of srcRect inside the image.
	vis := geom.Rect{Min: geom.Point{X: math.Max(srcRect.Min.X, float64(ib.Min.X)), Y: math.Max(srcRect.Min.Y, float64(ib.Min.Y))},
		Max: geom.Point{X: math.Min(srcRect.Max.X, float64(ib.Max.X)), Y: math.Min(srcRect.Max.Y, float64(ib.Max.Y))}}
	if vis.Empty() {
		return
	}
	origToUser := geom.Matrix{A: sx, D: sy, E: dstRect.Min.X - srcRect.Min.X*sx, F: dstRect.Min.Y - srcRect.Min.Y*sy}
	ur := origToUser.TransformRect(vis)
	c.FillRect(ur, pat)
}

// mipInfo describes how a downsampled image maps to the original.
type mipInfo struct {
	X, Y int         // scale factors
	Min  image.Point // original-space origin of the reduced image's (0,0)
}

// downsample box-filters sr of img by 2^level (per axis, limited so the
// result is at least 1 pixel).
func downsample(img *image.RGBA, sr image.Rectangle, level int) (*image.RGBA, mipInfo) {
	cur := image.NewRGBA(image.Rect(0, 0, sr.Dx(), sr.Dy()))
	for y := 0; y < sr.Dy(); y++ {
		so := img.PixOffset(sr.Min.X, sr.Min.Y+y)
		copy(cur.Pix[y*cur.Stride:], img.Pix[so:so+4*sr.Dx()])
	}
	kx, ky := 1, 1
	for l := 0; l < level; l++ {
		w, h := cur.Rect.Dx(), cur.Rect.Dy()
		nw, nh := (w+1)/2, (h+1)/2
		fx, fy := 2, 2
		if w == 1 {
			nw, fx = 1, 1
		}
		if h == 1 {
			nh, fy = 1, 1
		}
		if fx == 1 && fy == 1 {
			break
		}
		nxt := image.NewRGBA(image.Rect(0, 0, nw, nh))
		for y := 0; y < nh; y++ {
			for x := 0; x < nw; x++ {
				var acc [4]uint32
				cnt := uint32(0)
				for j := 0; j < fy; j++ {
					yy := y*fy + j
					if yy >= h {
						yy = h - 1
					}
					for i := 0; i < fx; i++ {
						xx := x*fx + i
						if xx >= w {
							xx = w - 1
						}
						o := yy*cur.Stride + 4*xx
						acc[0] += uint32(cur.Pix[o])
						acc[1] += uint32(cur.Pix[o+1])
						acc[2] += uint32(cur.Pix[o+2])
						acc[3] += uint32(cur.Pix[o+3])
						cnt++
					}
				}
				o := y*nxt.Stride + 4*x
				for k := 0; k < 4; k++ {
					nxt.Pix[o+k] = uint8((acc[k] + cnt/2) / cnt)
				}
			}
		}
		cur = nxt
		kx *= fx
		ky *= fy
	}
	return cur, mipInfo{X: kx, Y: ky, Min: sr.Min}
}

// ---- layers and masks ----

// LayerOptions configures PushLayerWith.
type LayerOptions struct {
	Opacity float64      // group opacity in [0,1]
	Op      CompositeOp  // operator used to composite the layer (CSS mix-blend-mode)
	Mask    *image.Alpha // optional device-space mask applied at PopLayer
}

// PushLayer starts an offscreen group composited with opacity at PopLayer
// (CSS opacity, SVG group opacity). It implies Save; PopLayer restores.
func (c *Canvas) PushLayer(opacity float64) {
	c.PushLayerWith(LayerOptions{Opacity: opacity, Op: SourceOver})
}

// PushMask starts a group that is multiplied by mask (device space) at
// PopMask. Use LuminanceToAlpha / AlphaOf to build masks from images.
func (c *Canvas) PushMask(mask *image.Alpha) {
	c.PushLayerWith(LayerOptions{Opacity: 1, Op: SourceOver, Mask: mask})
}

// PushMaskImage starts a mask group from a rendered image (device space):
// luminance=true uses SVG luminance masking, otherwise its alpha channel.
func (c *Canvas) PushMaskImage(img *image.RGBA, luminance bool) {
	if luminance {
		c.PushMask(LuminanceToAlpha(img))
	} else {
		c.PushMask(AlphaOf(img))
	}
}

// PopMask ends a PushMask group.
func (c *Canvas) PopMask() { c.PopLayer() }

// PushLayerWith starts an offscreen group with explicit options.
func (c *Canvas) PushLayerWith(o LayerOptions) {
	if !(o.Opacity >= 0) {
		o.Opacity = 0
	}
	if o.Opacity > 1 {
		o.Opacity = 1
	}
	// Save directly (not via Save) so the layer's restore point is exact
	// even beyond maxSaveDepth.
	c.stack = append(c.stack, c.st)
	l := &layer{parent: c.dst, opacity: o.Opacity, op: o.Op, mask: o.Mask, stackDepth: len(c.stack)}
	box := c.clipBox()
	if o.Mask != nil {
		box = box.Intersect(o.Mask.Rect)
	}
	if len(c.layers) >= maxLayerDepth {
		l.noop = true
		c.layers = append(c.layers, l)
		return
	}
	l.img = image.NewRGBA(box)
	c.layers = append(c.layers, l)
	c.dst = l.img
	// Inside the layer the clip is applied when compositing it back.
	c.st.clip = &clipRegion{r: box}
	c.st.alpha = 1
	c.st.op = SourceOver
	c.st.shadow = Shadow{}
}

// PopLayer composites the innermost layer onto its parent and restores the
// state saved at PushLayer. Unbalanced calls are ignored.
func (c *Canvas) PopLayer() {
	n := len(c.layers)
	if n == 0 {
		return
	}
	l := c.layers[n-1]
	c.layers = c.layers[:n-1]
	c.stack = c.stack[:l.stackDepth]
	c.st = c.stack[len(c.stack)-1]
	c.stack = c.stack[:len(c.stack)-1]
	if l.noop {
		return
	}
	c.dst = l.parent
	c.compositeImage(l.img, uint32(l.opacity*255+0.5), l.op, l.mask, c.st.clip)
}

// LayerDepth returns the number of pushed layers.
func (c *Canvas) LayerDepth() int { return len(c.layers) }
