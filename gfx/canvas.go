package gfx

import (
	"image"
	"image/color"
	"math"
	"sync/atomic"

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

type state struct {
	ctm    geom.Matrix
	clip   *clipRegion // nil = no clip (whole target)
	alpha  float64
	op     CompositeOp
	shadow Shadow
	// image smoothing (canvas imageSmoothingEnabled / imageSmoothingQuality)
	noSmoothing bool
	smoothQ     Filter
	// vector mode (vector.go): the clips that apply, innermost first
	vclip *VectorClip
}

type layer struct {
	img        *image.RGBA
	parent     *image.RGBA
	opacity    float64
	op         CompositeOp
	mask       *image.Alpha
	stackDepth int // len(stack) after the implicit save at push
	noop       bool
	phantom    bool // pushed while recording (deferred.go): no pixels yet
	box        image.Rectangle
	opIdx      int  // phantom: index of the push in the recording
	shared     bool // img is part of a recording canvas' layer (deferred.go)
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
	rbuf       []uint8      // ring.go
	rlines     []geom.Point // ring.go
	rpath      Path         // ring.go

	// clipping (clip.go)
	clips       clipCache
	sharedClips *ClipCache // optional cross-canvas clip cache (SetClipCache)
	rectPath    Path
	clipBuf     []uint8

	// interruption of long operations (SetInterrupt)
	intr     func() bool
	work     int
	stopping bool

	mips MipCache // reductions of downscaled images (SetMipCache)

	rec    *recorder // deferred mode (deferred.go)
	resume int       // workers of a deferred session suspended until the layers are popped
	// replaying a recording panicked (ReplayFailed)
	replayFailed bool
	// sharedLayer, while replaying a layer push, is the image the layer
	// must use (deferred.go)
	sharedLayer *image.RGBA
	// opShadow, while replaying a shadowed op in parallel stripes, caches
	// the blurred shadow alpha across stripes (deferred.go, shadowblur.go)
	opShadow     *sharedShadow
	shadowBudget *atomic.Int64 // per-recording sharedShadow alpha byte counter
	// lastShadowSharedBytes/Ops record the last Flush's shared shadow usage (tests)
	lastShadowSharedBytes int64
	lastShadowSharedOps   int
	// vec receives the drawing operations in vector mode (vector.go)
	vec VectorSink
}

// interruptWork is the number of work units (pixels or edge rows, roughly
// tens of nanoseconds each) between two polls of the interrupt hook.
const interruptWork = 1 << 16

// SetInterrupt installs a hook that long operations (path rasterization,
// compositing, shadows, image drawing) poll every interruptWork units of
// work. When it reports true the operation is abandoned: the bitmap may be
// partially painted, but the state stack, clip and layers stay consistent.
// While the hook keeps reporting true, every later poll stops at once; the
// canvas works normally again as soon as it reports false. nil removes it.
func (c *Canvas) SetInterrupt(f func() bool) {
	c.materialize()
	c.intr, c.work, c.stopping = f, 0, false
	if f == nil {
		c.ras.stop = nil
	} else {
		c.ras.stop = c.shouldStop
	}
}

// Interrupted polls the interrupt hook now (false without one).
func (c *Canvas) Interrupted() bool {
	if c.intr == nil {
		return false
	}
	c.work = 0
	c.stopping = c.intr()
	return c.stopping
}

// shouldStop counts units of work and reports whether the current
// operation must be abandoned.
func (c *Canvas) shouldStop(units int) bool {
	if c.intr == nil {
		return false
	}
	if c.stopping {
		return c.Interrupted()
	}
	c.work += units
	if c.work < interruptWork {
		return false
	}
	return c.Interrupted()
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
func (c *Canvas) Image() *image.RGBA { c.needPixels(); return c.base }

// Target returns the image currently drawn into (a layer while one is
// pushed; a layer's image must not be used after its PopLayer).
func (c *Canvas) Target() *image.RGBA { c.needPixels(); return c.dst }

// Reset restores the initial state, pops all layers (discarding them) and
// clears the base image to transparent (canvas reset()).
func (c *Canvas) Reset() {
	c.materialize()
	c.layers = nil
	c.dst = c.base
	c.stack = nil
	c.extraSaves = 0
	c.st = defaultState()
	c.clips = clipCache{}
	clear(c.base.Pix)
}

// Save pushes the drawing state (transform, clip, alpha, operator, shadow).
func (c *Canvas) Save() {
	if c.rec != nil {
		c.recState(func(c *Canvas) { c.Save() })
	}
	if len(c.stack) >= maxSaveDepth {
		c.extraSaves++
		return
	}
	c.stack = append(c.stack, c.st)
}

// Restore pops the drawing state. It never pops past the state saved by the
// innermost PushLayer.
func (c *Canvas) Restore() {
	if c.rec != nil {
		c.recState(func(c *Canvas) { c.Restore() })
	}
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

func (c *Canvas) SetTransform(m geom.Matrix) {
	if c.rec != nil {
		c.recState(func(c *Canvas) { c.st.ctm = m })
	}
	c.st.ctm = m
}
func (c *Canvas) Transform() geom.Matrix { return c.st.ctm }

// ConcatTransform post-multiplies the transform: m is applied first (canvas
// transform()).
func (c *Canvas) ConcatTransform(m geom.Matrix) { c.SetTransform(c.st.ctm.Mul(m)) }
func (c *Canvas) Translate(x, y float64)        { c.ConcatTransform(geom.Translate(x, y)) }
func (c *Canvas) Scale(x, y float64)            { c.ConcatTransform(geom.Scale(x, y)) }
func (c *Canvas) Rotate(rad float64)            { c.ConcatTransform(geom.Rotate(rad)) }

// SetGlobalAlpha sets the global alpha; values outside [0,1] or NaN are
// ignored (canvas semantics).
func (c *Canvas) SetGlobalAlpha(a float64) {
	if a >= 0 && a <= 1 {
		if c.rec != nil {
			c.recState(func(c *Canvas) { c.st.alpha = a })
		}
		c.st.alpha = a
	}
}
func (c *Canvas) GlobalAlpha() float64 { return c.st.alpha }

func (c *Canvas) SetCompositeOp(op CompositeOp) {
	if op >= 0 && op < numOps {
		if c.rec != nil {
			c.recState(func(c *Canvas) { c.st.op = op })
		}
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
	if c.rec != nil {
		c.recState(func(c *Canvas) { c.st.shadow = s })
	}
	c.st.shadow = s
}
func (c *Canvas) Shadow() Shadow { return c.st.shadow }

// SetImageSmoothing sets the saved image smoothing state used by
// DrawImageSmoothed: enabled selects quality (FilterBilinear or
// FilterBicubic); disabled means nearest neighbor.
func (c *Canvas) SetImageSmoothing(enabled bool, quality Filter) {
	if c.rec != nil {
		c.recState(func(c *Canvas) { c.SetImageSmoothing(enabled, quality) })
	}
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
			if c.shouldStop(w) {
				return
			}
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

func (c *Canvas) maskCoverage(mask *image.Alpha, dx, dy int) coverage {
	b := mask.Rect.Add(image.Pt(dx, dy))
	return coverage{bounds: b, emit: func(box image.Rectangle, fn spanFunc) {
		box = box.Intersect(b)
		if box.Empty() {
			return
		}
		for y := box.Min.Y; y < box.Max.Y; y++ {
			if c.shouldStop(box.Dx()) {
				return
			}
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
		if c.shouldStop(w) {
			return
		}
		var src []uint8
		if sh != nil {
			sh.shade(cbox.Min.X, y, w, sb)
			src = sb
		}
		off := dst.PixOffset(cbox.Min.X, y)
		blendUnbounded(op, dst.Pix[off:off+4*w], col, src, covMask[(y-cbox.Min.Y)*w:(y-cbox.Min.Y+1)*w], c.st.clip.row(y, cbox.Min.X, w), w)
	}
}

// SetClipCache installs a clip cache shared across canvases (nil reverts
// to the canvas' private clip cache).
func (c *Canvas) SetClipCache(cc *ClipCache) { c.materialize(); c.sharedClips = cc }

// ClipCache returns the installed shared clip cache (nil if none).
func (c *Canvas) ClipCache() *ClipCache { return c.sharedClips }

// paintWithShadow renders the shape into an offscreen image A, draws the
// blurred, colored, offset shadow B, then A, each with the current operator.
func (c *Canvas) paintWithShadow(cv coverage, col premul, sh shader) {
	if ss := c.opShadow; ss != nil && c.paintWithSharedShadow(ss, cv, col, sh) {
		return
	}
	s := c.st.shadow
	cbox := c.clipBox()
	if cbox.Empty() {
		return
	}
	sigma := s.Blur / 2
	// Region of A that can influence the visible clip either directly or
	// through the shadow.
	ox, oy := int(math.Round(s.OffsetX)), int(math.Round(s.OffsetY))
	shadowSrc := cbox.Add(image.Pt(-ox, -oy)).Inset(-shadowReach(sigma))
	area := cv.bounds.Intersect(cbox.Union(shadowSrc))
	if area.Empty() {
		if c.st.op.Unbounded() {
			// both composites (shadow, then shape) of nothing: an
			// unbounded operator applies to the clip twice, as when
			// they are not empty
			c.paintDirect(coverage{}, premul{}, nil, 255, c.st.op)
			c.paintDirect(coverage{}, premul{}, nil, 255, c.st.op)
		}
		return
	}
	// Render A (no global alpha) over r.
	renderA := func(r image.Rectangle) *image.RGBA {
		a := newPooledRGBA(r)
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
			a := renderA(shadowArea)
			c.compositeShadow(a, sigma, ox, oy)
			putPix(a.Pix)
		} else if c.st.op.Unbounded() {
			c.paintDirect(coverage{}, premul{}, nil, 255, c.st.op)
		}
		if !direct.Empty() {
			a := renderA(direct)
			c.compositeImage(a, c.alpha8(), c.st.op, nil, c.st.clip)
			putPix(a.Pix)
		} else if c.st.op.Unbounded() {
			c.paintDirect(coverage{}, premul{}, nil, 255, c.st.op)
		}
		return
	}
	a := renderA(area)
	defer putPix(a.Pix)
	if c.stopping {
		return
	}
	c.compositeShadow(a, sigma, ox, oy)
	c.compositeImage(a, c.alpha8(), c.st.op, nil, c.st.clip)
}

// paintWithSharedShadow executes a shadowed draw during parallel stripe
// replay by computing the blurred shadow alpha once across stripes in ss.
// It returns false when the shadow is too large to share and the caller
// should fall back to per-stripe rendering.
func (c *Canvas) paintWithSharedShadow(ss *sharedShadow, cv coverage, col premul, sh shader) bool {
	s := c.st.shadow
	cbox := c.clipBox()
	if cbox.Empty() {
		return true
	}
	sigma := s.Blur / 2
	ox, oy := int(math.Round(s.OffsetX)), int(math.Round(s.OffsetY))
	off := image.Pt(ox, oy)
	reach := shadowReach(sigma)
	ss.once.Do(func() {
		fullShadowSrc := ss.fullBox.Sub(off).Inset(-reach)
		shadowArea := cv.bounds.Intersect(fullShadowSrc)
		if shadowArea.Empty() {
			ss.ok = true
			return
		}
		oFull := ss.fullBox.Sub(off).Intersect(shadowArea.Inset(-reach))
		if oFull.Empty() {
			ss.ok = true
			return
		}
		if rectPixels(shadowArea) > shadowBandPixels || rectPixels(oFull) > shadowBandPixels {
			return
		}
		need := int64(oFull.Dx()) * int64(oFull.Dy())
		if !reserveShadowBudget(c.shadowBudget, need) {
			return
		}
		kept := false
		defer func() {
			if !kept {
				releaseShadowBudget(c.shadowBudget, need)
			}
		}()
		a := newPooledRGBA(shadowArea)
		defer putPix(a.Pix)
		_, sb := c.bufs(shadowArea.Dx())
		cv.emit(shadowArea, func(y, x int, cov []uint8) {
			n := len(cov)
			offA := a.PixOffset(x, y)
			var src []uint8
			if sh != nil {
				sh.shade(x, y, n, sb)
				src = sb
			}
			blendBounded(SourceOver, a.Pix[offA:offA+4*n], col, src, cov, n)
		})
		if c.stopping {
			return
		}
		al, ok := c.computeShadowAlpha(a, oFull, sigma)
		if !ok {
			return
		}
		ss.alpha = al
		ss.ok = true
		kept = true
	})
	if !ss.ok {
		return false
	}
	c.compositeShadowAlpha(ss.alpha, ox, oy)
	direct := cv.bounds.Intersect(cbox)
	if !direct.Empty() {
		a := newPooledRGBA(direct)
		_, sb := c.bufs(direct.Dx())
		cv.emit(direct, func(y, x int, cov []uint8) {
			n := len(cov)
			offA := a.PixOffset(x, y)
			var src []uint8
			if sh != nil {
				sh.shade(x, y, n, sb)
				src = sb
			}
			blendBounded(SourceOver, a.Pix[offA:offA+4*n], col, src, cov, n)
		})
		if !c.stopping {
			c.compositeImage(a, c.alpha8(), c.st.op, nil, c.st.clip)
		}
		putPix(a.Pix)
	} else if c.st.op.Unbounded() {
		c.paintDirect(coverage{}, premul{}, nil, 255, c.st.op)
	}
	return true
}

func rectPixels(r image.Rectangle) float64 {
	if r.Empty() {
		return 0
	}
	return float64(r.Dx()) * float64(r.Dy())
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
		if c.shouldStop(w) {
			return
		}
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
	if c.vec != nil {
		st := c.VectorState()
		c.vec.Fill(p, rule, paint, &st)
		return
	}
	if c.rec != nil {
		pb, ok := pathDeviceBounds(p, c.st.ctm)
		q, pt := p.Clone(), c.recPaint(paint)
		c.recDraw(func(c *Canvas) { c.Fill(q, rule, pt) }, pb, !ok, pathBytes(q)+paintBytes(paint))
		return
	}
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
	if c.vec != nil {
		st := c.VectorState()
		c.vec.Stroke(p, s, paint, &st)
		return
	}
	if c.rec != nil {
		c.recStroke(p, s, paint)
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
	if c.vec != nil {
		c.vecFillRect(canonRect(r), paint)
		return
	}
	if c.rec != nil {
		b, ok := c.devBox(canonRect(r), 1)
		pt := c.recPaint(paint)
		c.recDraw(func(c *Canvas) { c.FillRect(r, pt) }, b, !ok, paintBytes(paint))
		return
	}
	if r.W() < 0 || r.H() < 0 {
		r = geom.Rect{Min: geom.Point{X: math.Min(r.Min.X, r.Max.X), Y: math.Min(r.Min.Y, r.Max.Y)},
			Max: geom.Point{X: math.Max(r.Min.X, r.Max.X), Y: math.Max(r.Min.Y, r.Max.Y)}}
	}
	m := c.st.ctm
	if m.B == 0 && m.C == 0 {
		d := m.TransformRect(r)
		if c.fillRectSolidFast(d, paint) {
			return
		}
		cv, ok := c.rectCoverage(d)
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
	if c.rec != nil {
		p := &Path{}
		p.Rect(r.Min.X, r.Min.Y, r.W(), r.H())
		c.Stroke(p, s, paint)
		return
	}
	p := &Path{}
	p.Rect(r.Min.X, r.Min.Y, r.W(), r.H())
	c.Stroke(p, s, paint)
}

// ClearRect clears a user-space rectangle to transparent black within the
// clip, ignoring alpha, operator and shadow (canvas clearRect).
func (c *Canvas) ClearRect(r geom.Rect) {
	if c.rec != nil {
		b, ok := c.devBox(canonRect(r), 1)
		c.recDraw(func(c *Canvas) { c.ClearRect(r) }, b, !ok, 0)
		return
	}
	if c.vec == nil && c.clearRectFast(r) {
		return
	}
	saved := c.st
	c.st.alpha, c.st.op, c.st.shadow = 1, Clear, Shadow{}
	c.FillRect(r, color.NRGBA{0, 0, 0, 255})
	c.st = saved
}

// fillRectSolidFast fills an axis-aligned device rectangle directly when
// the clip is a plain rectangle, every clipped pixel has full coverage
// (no antialiased fractional edges inside the clip), and paint is a solid
// SourceOver color without a shadow.
func (c *Canvas) fillRectSolidFast(d geom.Rect, p Paint) bool {
	if c.st.shadow.active() || c.st.op != SourceOver || c.st.clip.masked() {
		return false
	}
	col, sh, solid := resolvePaint(p, c.st.ctm)
	if sh != nil {
		return false
	}
	if !solid {
		col = premul{}
	}
	col = scalePremul(col, c.alpha8())
	if col[3] == 0 {
		return true
	}
	if !finitePt(d.Min) || !finitePt(d.Max) || d.Empty() {
		return true
	}
	cbox := c.clipBox()
	if cbox.Empty() {
		return true
	}
	x0, y0 := clampCoord(d.Min.X), clampCoord(d.Min.Y)
	x1, y1 := clampCoord(d.Max.X), clampCoord(d.Max.Y)
	b := image.Rect(int(math.Floor(x0)), int(math.Floor(y0)), int(math.Ceil(x1)), int(math.Ceil(y1)))
	box := b.Intersect(cbox)
	if box.Empty() {
		return true
	}
	if x0 > float64(box.Min.X) || x1 < float64(box.Max.X) || y0 > float64(box.Min.Y) || y1 < float64(box.Max.Y) {
		return false
	}
	dst := c.dst
	w := box.Dx()
	for y := box.Min.Y; y < box.Max.Y; y++ {
		if c.shouldStop(w) {
			return true
		}
		off := dst.PixOffset(box.Min.X, y)
		if col[3] == 255 {
			fillSolid(dst.Pix[off:off+4*w], col)
		} else {
			srcOverSolidRun(dst.Pix[off:off+4*w], col, w)
		}
	}
	return true
}

// clearRectFast zeroes the rows of r directly when an axis-aligned
// transform maps it onto whole device pixels (within 1/512 of a pixel,
// where the analytic coverage rounds to 0 or 255 anyway) and the clip is a
// plain rectangle. It reports false when the generic path must run.
func (c *Canvas) clearRectFast(r geom.Rect) bool {
	m := c.st.ctm
	if m.B != 0 || m.C != 0 || c.st.clip.masked() {
		return false
	}
	d := canonRect(m.TransformRect(canonRect(r)))
	if !finitePt(d.Min) || !finitePt(d.Max) {
		return false
	}
	var e [4]int
	for i, v := range [4]float64{d.Min.X, d.Min.Y, d.Max.X, d.Max.Y} {
		v = clampCoord(v)
		rv := math.Round(v)
		if math.Abs(v-rv) > 1.0/512 {
			return false
		}
		e[i] = int(rv)
	}
	box := image.Rect(e[0], e[1], e[2], e[3]).Intersect(c.clipBox())
	if box.Empty() {
		return true
	}
	dst := c.dst
	w := 4 * box.Dx()
	for y := box.Min.Y; y < box.Max.Y; y++ {
		off := dst.PixOffset(box.Min.X, y)
		clear(dst.Pix[off : off+w])
	}
	return true
}

// FillMask paints paint through an alpha mask positioned in device space
// at its own Rect offset by (dx, dy), honoring clip/alpha/op/shadow.
func (c *Canvas) FillMask(mask *image.Alpha, dx, dy int, paint Paint) {
	if mask == nil {
		return
	}
	if c.vec != nil {
		st := c.VectorState()
		c.vec.Mask(mask, dx, dy, paint, &st)
		return
	}
	if c.rec != nil {
		pt := c.recPaint(paint)
		c.recDraw(func(c *Canvas) { c.FillMask(mask, dx, dy, pt) }, mask.Rect.Add(image.Pt(dx, dy)), false,
			c.rec.bufBytes(mask, len(mask.Pix))+paintBytes(paint))
		return
	}
	c.paint(c.maskCoverage(mask, dx, dy), paint)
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
	if c.vec != nil {
		st := c.VectorState()
		c.vec.Image(src, srcRect, dstRect, f, &st)
		return
	}
	img := ToRGBA(src)
	orig := img
	if c.rec != nil {
		b, ok := c.devBox(canonRect(dstRect), 2)
		c.recDraw(func(c *Canvas) { c.DrawImageFilter(img, srcRect, dstRect, f) }, b, !ok, c.rec.bufBytes(img, len(img.Pix)))
		return
	}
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
	sr0 := sr
	windowed := false
	if f != FilterNearest {
		scale := math.Sqrt(math.Abs(full.Det()))
		if scale < 0.5 && scale > 0 {
			level := 0
			s := scale
			for s < 0.5 && level < 12 && sr.Dx() > 1 && sr.Dy() > 1 {
				s *= 2
				level++
			}
			if small, k, cached := c.cachedMip(img, sr, level); cached {
				// the whole reduction of sr, shared with earlier draws
				img = small
				sr = small.Rect
				adj := geom.Matrix{A: float64(k.X), D: float64(k.Y), E: float64(k.Min.X), F: float64(k.Min.Y)}
				full = full.Mul(adj)
				toUser = toUser.Mul(adj)
				level = 0
			}
			if level > 0 {
				win, logical, ok := c.mipWindow(full, sr, level)
				if ok && win.Empty() {
					return // nothing visible
				}
				region := sr
				if ok {
					region = win
				}
				small, k := downsample(img, region, level, c.shouldStop)
				if ok && (k.X != 1<<level || k.Y != 1<<level) && !c.stopping {
					// cannot happen (mipWindow checks the sizes)
					ok, region = false, sr
					small, k = downsample(img, sr, level, c.shouldStop)
				}
				if c.stopping {
					return
				}
				img = small
				sr = small.Rect
				if ok {
					// small is the window of the reduced image at
					// region: place it there, sample with the whole
					// reduced image's geometry (identical pixels)
					b := 1 << level
					small.Rect = small.Rect.Add(image.Pt((region.Min.X-sr0.Min.X)/b, (region.Min.Y-sr0.Min.Y)/b))
					k.Min = sr0.Min
					sr = logical
					windowed = true
				}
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
	pat := &Pattern{Image: img, Repeat: NoRepeat, Transform: toUser, Filter: f, Rect: sr, clampEdges: true, windowed: windowed}
	// The destination quad, clipped to the part of srcRect inside the image.
	vis := geom.Rect{Min: geom.Point{X: math.Max(srcRect.Min.X, float64(ib.Min.X)), Y: math.Max(srcRect.Min.Y, float64(ib.Min.Y))},
		Max: geom.Point{X: math.Min(srcRect.Max.X, float64(ib.Max.X)), Y: math.Min(srcRect.Max.Y, float64(ib.Max.Y))}}
	if vis.Empty() {
		return
	}
	origToUser := geom.Matrix{A: sx, D: sy, E: dstRect.Min.X - srcRect.Min.X*sx, F: dstRect.Min.Y - srcRect.Min.Y*sy}
	ur := origToUser.TransformRect(vis)
	if c.drawScaledCached(orig, srcRect, dstRect, f, pat, ur) {
		return // scalecache.go
	}
	c.FillRect(ur, pat)
}

// mipWindow returns the part of sr (aligned to 2^level blocks) that must
// be reduced to draw the visible part of an image mapped to the device by
// full, with a margin of 4 reduced pixels (bilinear and bicubic taps, and
// the last row/column a cut changes), and the bounds of the whole reduced
// image. ok is false when the whole of sr is needed or windowing does not
// apply; an empty window with ok means nothing is visible.
func (c *Canvas) mipWindow(full geom.Matrix, sr image.Rectangle, level int) (win, logical image.Rectangle, ok bool) {
	if !mipWindowing || c.st.shadow.active() || c.st.op.Unbounded() {
		return
	}
	// reduced sizes of the whole of sr; windowing needs both axes reduced
	// by 2^level
	w, h := sr.Dx(), sr.Dy()
	for l := 0; l < level; l++ {
		if w < 2 || h < 2 {
			return
		}
		w, h = (w+1)/2, (h+1)/2
	}
	inv, invOK := full.Invert()
	cb := c.clipBox()
	if !invOK || cb.Empty() {
		return
	}
	q := inv.TransformRect(geom.Rect{Min: geom.Pt(float64(cb.Min.X), float64(cb.Min.Y)), Max: geom.Pt(float64(cb.Max.X), float64(cb.Max.Y))})
	if !finitePt(q.Min) || !finitePt(q.Max) {
		return
	}
	b := 1 << level
	m := float64(4 * b)
	clampX := func(v float64) int { return int(math.Max(float64(sr.Min.X), math.Min(float64(sr.Max.X), v))) }
	clampY := func(v float64) int { return int(math.Max(float64(sr.Min.Y), math.Min(float64(sr.Max.Y), v))) }
	x0, x1 := clampX(math.Floor(q.Min.X-m)), clampX(math.Ceil(q.Max.X+m))
	y0, y1 := clampY(math.Floor(q.Min.Y-m)), clampY(math.Ceil(q.Max.Y+m))
	// align to the block grid of sr (the far side may end at sr's edge)
	x0 = sr.Min.X + (x0-sr.Min.X)/b*b
	y0 = sr.Min.Y + (y0-sr.Min.Y)/b*b
	x1 = min(sr.Max.X, sr.Min.X+(x1-sr.Min.X+b-1)/b*b)
	y1 = min(sr.Max.Y, sr.Min.Y+(y1-sr.Min.Y+b-1)/b*b)
	win = image.Rect(x0, y0, x1, y1)
	if win.Empty() {
		return image.Rectangle{}, image.Rectangle{}, true
	}
	// a window narrower than the margins could stop reducing early
	if (win.Dx() < 8*b && win.Dx() != sr.Dx()) || (win.Dy() < 8*b && win.Dy() != sr.Dy()) {
		return
	}
	if int64(win.Dx())*int64(win.Dy())*4 > int64(sr.Dx())*int64(sr.Dy())*3 {
		return // most of the image is needed anyway
	}
	return win, image.Rect(0, 0, w, h), true
}

// mipWindowing enables mipWindow (tests compare with it off).
var mipWindowing = true

// mipInfo describes how a downsampled image maps to the original.
type mipInfo struct {
	X, Y int         // scale factors
	Min  image.Point // original-space origin of the reduced image's (0,0)
}

// downsample box-filters sr of img by 2^level (per axis, limited so the
// result is at least 1 pixel): each level averages 2×2 blocks (rounding
// to nearest; odd edges repeat their last row/column, 1-pixel axes are
// not reduced).
// stop (nil: never) is polled with the work done; when it reports true the
// result is incomplete and must not be used.
func downsample(img *image.RGBA, sr image.Rectangle, level int, stop func(int) bool) (*image.RGBA, mipInfo) {
	// level 0 is read in place
	pix, stride := img.Pix[img.PixOffset(sr.Min.X, sr.Min.Y):], img.Stride
	w, h := sr.Dx(), sr.Dy()
	var cur *image.RGBA
	kx, ky := 1, 1
	for l := 0; l < level; l++ {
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
			if stop != nil && stop(nw*fx*fy) {
				return nxt, mipInfo{X: kx, Y: ky, Min: sr.Min}
			}
			r0 := pix[y*fy*stride:]
			r1 := r0
			if fy == 2 && 2*y+1 < h {
				r1 = pix[(2*y+1)*stride:]
			}
			out := nxt.Pix[y*nxt.Stride : y*nxt.Stride+4*nw]
			if fx == 1 {
				// one column: average the two rows
				for k := 0; k < 4; k++ {
					out[k] = uint8((uint32(r0[k]) + uint32(r1[k]) + 1) >> 1)
				}
				continue
			}
			for x := 0; x < nw; x++ {
				o0, o1 := 8*x, 8*x+4
				if 2*x+1 >= w {
					o1 = o0
				}
				a, b := r0[o0:o0+4:o0+4], r0[o1:o1+4:o1+4]
				if fy == 1 {
					out[4*x] = uint8((uint32(a[0]) + uint32(b[0]) + 1) >> 1)
					out[4*x+1] = uint8((uint32(a[1]) + uint32(b[1]) + 1) >> 1)
					out[4*x+2] = uint8((uint32(a[2]) + uint32(b[2]) + 1) >> 1)
					out[4*x+3] = uint8((uint32(a[3]) + uint32(b[3]) + 1) >> 1)
					continue
				}
				c, d := r1[o0:o0+4:o0+4], r1[o1:o1+4:o1+4]
				out[4*x] = uint8((uint32(a[0]) + uint32(b[0]) + uint32(c[0]) + uint32(d[0]) + 2) >> 2)
				out[4*x+1] = uint8((uint32(a[1]) + uint32(b[1]) + uint32(c[1]) + uint32(d[1]) + 2) >> 2)
				out[4*x+2] = uint8((uint32(a[2]) + uint32(b[2]) + uint32(c[2]) + uint32(d[2]) + 2) >> 2)
				out[4*x+3] = uint8((uint32(a[3]) + uint32(b[3]) + uint32(c[3]) + uint32(d[3]) + 2) >> 2)
			}
		}
		cur = nxt
		pix, stride, w, h = nxt.Pix, nxt.Stride, nw, nh
		kx *= fx
		ky *= fy
	}
	if cur == nil {
		// nothing to reduce: a copy of sr
		cur = image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			copy(cur.Pix[y*cur.Stride:], pix[y*stride:y*stride+4*w])
		}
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
	if c.vec != nil {
		// vector mode: the sink composites the group; no pixels here
		st := c.VectorState()
		c.vec.PushLayer(o, &st)
		c.stack = append(c.stack, c.st)
		c.layers = append(c.layers, &layer{parent: c.dst, noop: true, stackDepth: len(c.stack)})
		c.st.alpha, c.st.op, c.st.shadow = 1, SourceOver, Shadow{}
		return
	}
	opIdx := 0
	if c.rec != nil {
		opIdx = c.recPushLayer(o)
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
	switch {
	case c.rec != nil:
		// recording: the state changes only (the replay has the pixels)
		l.phantom, l.box, l.opIdx = true, box, opIdx
		c.layers = append(c.layers, l)
	case c.sharedLayer != nil:
		// replaying a layer still open at the end of the recording: this
		// stripe's rows of the image the recording canvas adopts
		l.img, l.shared = c.sharedLayer.SubImage(box).(*image.RGBA), true
		c.layers = append(c.layers, l)
		c.dst = l.img
	default:
		l.img = newPooledRGBA(box)
		c.layers = append(c.layers, l)
		c.dst = l.img
	}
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
	if c.vec != nil {
		c.vec.PopLayer()
	}
	if c.rec != nil {
		c.recState(func(c *Canvas) { c.PopLayer() })
	}
	l := c.layers[n-1]
	c.layers = c.layers[:n-1]
	c.stack = c.stack[:l.stackDepth]
	c.st = c.stack[len(c.stack)-1]
	c.stack = c.stack[:len(c.stack)-1]
	if l.phantom && l.op.Unbounded() {
		// compositing changes pixels even if nothing was drawn
		c.recTouch(c.clipBox())
	}
	if l.noop || l.phantom {
		return
	}
	c.dst = l.parent
	c.compositeImage(l.img, uint32(l.opacity*255+0.5), l.op, l.mask, c.st.clip)
	if !l.shared {
		putPix(l.img.Pix) // Target's layer image is not valid after PopLayer
	}
	l.img = nil
	if c.resume > 0 && len(c.layers) == 0 {
		c.beginParallel(c.resume)
	}
}

// LayerDepth returns the number of pushed layers.
func (c *Canvas) LayerDepth() int { return len(c.layers) }
