package gfx

import (
	"image"
	"math"
	"sync"
	"sync/atomic"

	"browser/internal/geom"
)

// Deferred, parallel rasterization.
//
// BeginParallel puts a canvas in deferred mode: drawing operations are
// recorded instead of rasterized, and Flush rasterizes the recording in
// horizontal stripes of the target on several goroutines. Every stripe
// replays the whole recording on its own Canvas whose target is the
// stripe's rows of the same image (drawing operations that cannot touch a
// stripe are skipped), so stripes never write the same pixels, and the
// result does not depend on scheduling.
//
// While recording, the canvas keeps its drawing state exactly as in
// direct mode: transforms, alpha, operators, shadows and smoothing are
// applied, clips are computed (once, for the whole target; stripes reuse
// the immutable clip regions), and layers are tracked without pixels. So
// every getter (Transform, ClipBounds, SaveDepth, LayerDepth, ...) answers
// as in direct mode. Target and Image need pixels: they first rasterize
// the recording sequentially (the canvas then holds real layers) and the
// canvas continues in direct mode, as do Reset, SetInterrupt and
// SetMipCache. A Flush with layers still open does the same.
//
// Arguments are copied when recorded (paths, dash arrays, gradient stops),
// except images and masks, which must not be modified until Flush.
// Painters create them per call or cache immutable ones, which is fine.

// recOp is a recorded operation. Drawing operations carry the device rows
// they may touch (y0 <= y < y1); state operations run on every stripe.
type recOp struct {
	fn     func(c *Canvas)
	shadow *sharedShadow // non-nil when recorded with an active shadow
	y0, y1 int
	draw   bool
	cost   int // estimated pixels
}

type recorder struct {
	workers int
	ops     []recOp
	// canvas state at BeginParallel
	st0    state
	stack0 []state
	extra0 int
	mips   MipCache
	// rows touched by drawing operations
	minY, maxY int
	// images of the layers open at the end, by the index of their push
	shared map[int]*image.RGBA
	// estimated bytes the recording retains (see maxRecordedBytes), and
	// the buffers (masks, images, clips) already counted
	bytes int
	seen  map[any]struct{}
	// a replay panicked (Canvas.ReplayFailed)
	failed atomic.Bool
	// temps are TempAlpha masks the operations read (ReleaseTemp),
	// returned to the pool once they ran
	temps [][]uint8
	// shadows are sharedShadow caches whose pooled alpha buffers are
	// returned to the pool after run finishes; shadowBytes bounds their
	// total live alpha bytes to maxSharedShadowBytes.
	shadows     []*sharedShadow
	shadowBytes atomic.Int64
}

// minParallelCost is the estimated pixel work below which Flush
// rasterizes on one goroutine.
var minParallelCost = 64 << 10

// minStripeRows is the smallest stripe height.
const minStripeRows = 16

// maxRecordedOps and maxRecordedBytes bound a recording: an operation
// that would exceed either makes the canvas rasterize what it has first
// (the operation then starts the next recording, or runs directly while
// layers are open). Bytes are estimated: copied paths and dash arrays,
// resolved paints, and the masks, converted images and clip coverage the
// recording keeps alive (each buffer counted once).
const (
	maxRecordedOps   = 1 << 20
	maxRecordedBytes = 32 << 20
)

// recOpsPool keeps operation slices of finished recordings (every frame
// and tile band paint records one; growing them from nil was ~1% of all
// bytes allocated in the perfbench scenarios).
var recOpsPool sync.Pool

// maxPooledOps bounds the capacity of a pooled operation slice.
const maxPooledOps = 1 << 16

// recOpBytes is the estimated fixed size of a recorded operation (the
// recOp and its closure); recShadowBytes is the extra metadata of a
// recorded shadowed op (sharedShadow struct).
const (
	recOpBytes     = 128
	recShadowBytes = 64
)

// BeginParallel starts deferred mode with up to workers goroutines (see
// above). It does nothing when workers < 2, the canvas has layers pushed,
// an interrupt hook installed, or is already recording.
func (c *Canvas) BeginParallel(workers int) {
	c.replayFailed = false
	c.beginParallel(workers)
}

// ReplayFailed reports whether rasterizing a recording panicked since the
// canvas was created or BeginParallel was last called. The panic is
// contained, but the target may then be partially painted: callers that
// cache the pixels should treat them as invalid (and repaint, e.g. in
// direct mode).
func (c *Canvas) ReplayFailed() bool { return c.replayFailed }

func (c *Canvas) beginParallel(workers int) {
	if workers < 2 || c.rec != nil || len(c.layers) > 0 || c.intr != nil || c.dst != c.base || c.vec != nil {
		return
	}
	r := &recorder{workers: workers, st0: c.st, stack0: append([]state(nil), c.stack...), extra0: c.extraSaves,
		minY: math.MaxInt, maxY: math.MinInt}
	if p, ok := recOpsPool.Get().(*[]recOp); ok {
		r.ops = (*p)[:0]
	}
	if c.mips != nil {
		r.mips = &syncMips{mc: c.mips}
	}
	c.rec = r
}

// Recording reports whether the canvas is in deferred mode.
func (c *Canvas) Recording() bool { return c.rec != nil }

// Flush rasterizes the recorded operations and ends deferred mode. It
// does nothing in direct mode.
func (c *Canvas) Flush() {
	c.resume = 0
	c.endRecording(false)
}

// materialize ends deferred mode for good (Reset, SetInterrupt,
// SetMipCache): the target then holds every recorded operation.
func (c *Canvas) materialize() {
	c.resume = 0
	c.endRecording(false)
}

// needPixels makes the target hold every recorded operation (Target,
// Image). Recording resumes once the layers open now are popped.
func (c *Canvas) needPixels() { c.endRecording(true) }

// endRecording rasterizes the recording and switches to direct mode.
// Layers still open (placeholders while recording) get full-size images
// that the stripes draw into (each its own rows), and the canvas adopts
// them. With resume, deferred mode starts again when no layer is open
// (now or at a later PopLayer).
func (c *Canvas) endRecording(resume bool) {
	r := c.rec
	if r == nil {
		return
	}
	c.rec = nil
	for _, l := range c.layers {
		if l.phantom {
			if r.shared == nil {
				r.shared = map[int]*image.RGBA{}
			}
			r.shared[l.opIdx] = newPooledRGBA(l.box)
		}
	}
	r.run(c.base)
	if r.failed.Load() {
		c.replayFailed = true
	}
	for i, b := range r.temps {
		putPix(b)
		r.temps[i] = nil
	}
	c.lastShadowSharedBytes = r.shadowBytes.Load()
	sharedOps := 0
	for i, s := range r.shadows {
		if s.alpha != nil {
			sharedOps++
			putPix(s.alpha.Pix)
			s.alpha = nil
		}
		r.shadows[i] = nil
	}
	c.lastShadowSharedOps = sharedOps
	if ops := r.ops; cap(ops) <= maxPooledOps {
		clear(ops) // (drop the closures)
		ops = ops[:0]
		r.ops = nil
		recOpsPool.Put(&ops)
	}
	parent := c.base
	for _, l := range c.layers {
		if l.phantom {
			l.img, l.phantom, l.parent = r.shared[l.opIdx], false, parent
			parent = l.img
		}
	}
	c.dst = parent
	if resume {
		c.resume = r.workers
		c.beginParallel(r.workers)
	}
}

// canvas returns a canvas on img in the recording's initial state.
func (r *recorder) canvas(img *image.RGBA) *Canvas {
	sc := &Canvas{base: img, dst: img, st: r.st0, stack: append([]state(nil), r.stack0...), extraSaves: r.extra0, mips: r.mips, shadowBudget: &r.shadowBytes}
	return sc
}

// replay runs the operations on sc, skipping drawing operations outside
// rows [y0, y1). When parallel is true, recorded shadow operations that
// cross a stripe boundary share their blurred alpha across stripes.
func (r *recorder) replay(sc *Canvas, y0, y1 int, parallel bool) {
	for i := range r.ops {
		op := &r.ops[i]
		if op.draw && (op.y1 <= y0 || op.y0 >= y1) {
			continue
		}
		if parallel && op.shadow != nil && (op.y0 < y0 || op.y1 > y1) {
			sc.opShadow = op.shadow
		}
		if img := r.shared[i]; img != nil {
			sc.sharedLayer = img
			op.fn(sc)
			sc.sharedLayer = nil
			sc.opShadow = nil
			continue
		}
		op.fn(sc)
		sc.opShadow = nil
	}
}

// run rasterizes the recording into img in parallel stripes.
func (r *recorder) run(img *image.RGBA) {
	lo, hi := max(r.minY, img.Rect.Min.Y), min(r.maxY, img.Rect.Max.Y)
	if lo >= hi {
		// no drawing: nothing to rasterize
		return
	}
	cuts := r.stripes(lo, hi)
	if len(cuts) <= 2 {
		sc := r.canvas(img)
		r.safeReplay(func() { r.replay(sc, math.MinInt, math.MaxInt, false) })
		return
	}
	n := len(cuts) - 1
	var next atomic.Int32
	var wg sync.WaitGroup
	for w := 0; w < min(r.workers, n); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				y0, y1 := cuts[i], cuts[i+1]
				// the first and last stripes also own the rows outside
				// [lo, hi) (no drawing operation touches them)
				if i == 0 {
					y0 = img.Rect.Min.Y
				}
				if i == n-1 {
					y1 = img.Rect.Max.Y
				}
				sub := img.SubImage(image.Rect(img.Rect.Min.X, y0, img.Rect.Max.X, y1)).(*image.RGBA)
				sc := r.canvas(sub)
				scr := sc.borrowScratch()
				r.safeReplay(func() { r.replay(sc, y0, y1, true) })
				sc.returnScratch(scr)
			}
		}()
	}
	wg.Wait()
}

// safeReplay runs fn, containing panics (a painting bug must not take
// down the process; in direct mode the painter's own recover catches
// them). The stripe then stays partially painted, which the canvas
// reports (ReplayFailed).
func (r *recorder) safeReplay(fn func()) {
	defer func() {
		if recover() != nil {
			r.failed.Store(true)
		}
	}()
	fn()
}

// stripes splits rows [lo, hi) into stripes of about equal estimated cost
// and returns the cut rows (first lo, last hi).
func (r *recorder) stripes(lo, hi int) []int {
	const bucket = 8
	nb := (hi - lo + bucket - 1) / bucket
	cost := make([]float64, nb)
	total := 0.0
	for i := range r.ops {
		op := &r.ops[i]
		if !op.draw {
			continue
		}
		a, b := max(op.y0, lo), min(op.y1, hi)
		if a >= b {
			continue
		}
		// fixed cost per operation (replay setup) plus its pixels,
		// spread over its rows
		c := float64(op.cost) + 256
		ba, bb := (a-lo)/bucket, (b-1-lo)/bucket
		per := c / float64(bb-ba+1)
		for k := ba; k <= bb; k++ {
			cost[k] += per
		}
		total += c
	}
	k := min(2*r.workers, (hi-lo)/minStripeRows)
	if total < float64(minParallelCost) || k < 2 {
		return []int{lo, hi}
	}
	cuts := []int{lo}
	acc, want := 0.0, total/float64(k)
	for i := 0; i < nb && len(cuts) < k; i++ {
		acc += cost[i]
		y := lo + (i+1)*bucket
		if acc >= want*float64(len(cuts)) && y-cuts[len(cuts)-1] >= minStripeRows && hi-y >= minStripeRows {
			cuts = append(cuts, y)
		}
	}
	return append(cuts, hi)
}

// ---- recording ----

// recPushLayer records PushLayerWith (before the canvas pushes its
// placeholder layer) and returns the index of the operation. When the
// recording had to be rasterized first and the canvas is now in direct
// mode (c.rec == nil), nothing is recorded.
func (c *Canvas) recPushLayer(o LayerOptions) int {
	var extra int
	if o.Mask != nil {
		extra = c.rec.bufBytes(o.Mask, len(o.Mask.Pix))
	}
	if !c.recReserve(extra) {
		return 0
	}
	i := len(c.rec.ops)
	c.rec.ops = append(c.rec.ops, recOp{fn: func(c *Canvas) { c.PushLayerWith(o) }})
	return i
}

// recState records a state operation (run on every stripe). It must be
// called before the operation changes the canvas state: when the
// recording is full, it is rasterized first (with the state as it is),
// and the operation goes to the next recording or, when the canvas is
// now in direct mode, is not recorded at all.
func (c *Canvas) recState(fn func(c *Canvas)) {
	if c.recReserve(0) {
		c.rec.ops = append(c.rec.ops, recOp{fn: fn})
	}
}

// recReserve makes room in the recording for one operation retaining
// about extra bytes beyond recOpBytes, rasterizing the recording first
// when it is full. It reports whether the canvas is still recording
// (false: the operation must run directly).
func (c *Canvas) recReserve(extra int) bool {
	r := c.rec
	n := recOpBytes + max(extra, 0)
	if len(r.ops) > 0 && (len(r.ops) >= maxRecordedOps || r.bytes+n > maxRecordedBytes) {
		c.needPixels()
		if r = c.rec; r == nil {
			return false
		}
	}
	r.bytes += n
	return true
}

// bufBytes returns size for a buffer b the recording keeps alive the
// first time it is seen, and 0 afterwards (a cached glyph mask or image
// drawn many times is retained once).
func (r *recorder) bufBytes(b any, size int) int {
	if size < 4<<10 {
		return size // not worth a map entry
	}
	if _, ok := r.seen[b]; ok {
		return 0
	}
	if r.seen == nil {
		r.seen = map[any]struct{}{}
	}
	r.seen[b] = struct{}{}
	return size
}

// pathBytes estimates the bytes of a copy of p.
func pathBytes(p *Path) int {
	if p == nil {
		return 0
	}
	return len(p.verbs) + 16*len(p.pts) + 64
}

// clipBytes estimates the coverage memory clip region cr keeps alive.
func (r *recorder) clipBytes(cr *clipRegion) int {
	if cr == nil {
		return 0
	}
	n := len(cr.mask)
	for _, s := range cr.segs {
		n += len(s.cov)
	}
	n = r.bufBytes(cr, n)
	if cr.lazy != nil {
		// edges and chunk index, plus chunks rasterized on demand (at
		// most a byte per pixel); cropped clips share the mask
		n += r.bufBytes(cr.lazy, cr.lazy.fullBytes())
	}
	return n
}

// paintBytes estimates the bytes of recPaint(p).
func paintBytes(p Paint) int {
	switch v := p.(type) {
	case *LinearGradient:
		if v != nil {
			return 2048 + 64*len(v.Stops)
		}
	case *RadialGradient:
		if v != nil {
			return 2048 + 64*len(v.Stops)
		}
	case *ConicGradient:
		if v != nil {
			return 2048 + 64*len(v.Stops)
		}
	case *Pattern:
		return 2048
	}
	return 0
}

// recDraw records a drawing operation that touches at most device box
// (any pixel of the clip box when all is set) and retains about extra
// bytes. When the recording is full it is rasterized first; if the canvas
// is then in direct mode, fn runs directly.
func (c *Canvas) recDraw(fn func(c *Canvas), box image.Rectangle, all bool, extra int) {
	cb := c.clipBox()
	shadowActive := c.st.shadow.active()
	if all || c.st.op.Unbounded() {
		box = cb
	} else if shadowActive {
		if !box.Empty() {
			s := c.st.shadow
			ox, oy := int(math.Round(s.OffsetX)), int(math.Round(s.OffsetY))
			reach := shadowReach(s.Blur / 2)
			sbox := box.Add(image.Pt(ox, oy)).Inset(-reach)
			box = box.Union(sbox).Intersect(cb)
		} else {
			box = image.Rectangle{}
		}
	} else {
		box = box.Intersect(cb)
	}
	if box.Empty() {
		return // cannot touch any pixel
	}
	var sh *sharedShadow
	shadowExtra := 0
	if shadowActive {
		sh = &sharedShadow{fullBox: cb}
		shadowExtra = recShadowBytes
	}
	if !c.recReserve(extra + shadowExtra) {
		fn(c)
		return
	}
	r := c.rec
	if sh != nil {
		r.shadows = append(r.shadows, sh)
	}
	r.ops = append(r.ops, recOp{fn: fn, shadow: sh, y0: box.Min.Y, y1: box.Max.Y, draw: true, cost: box.Dx() * box.Dy()})
	r.minY, r.maxY = min(r.minY, box.Min.Y), max(r.maxY, box.Max.Y)
}

// recTouch makes the replay cover device rows box (an operation recorded
// as a state operation that may change pixels there, e.g. compositing an
// empty layer with an unbounded operator).
func (c *Canvas) recTouch(box image.Rectangle) {
	if r := c.rec; r != nil && !box.Empty() {
		r.minY, r.maxY = min(r.minY, box.Min.Y), max(r.maxY, box.Max.Y)
	}
}

// devBox returns the integer device bounds of user-space rect u under the
// current transform, grown by pad pixels; ok is false when they are not
// finite (callers then record for the whole clip).
func (c *Canvas) devBox(u geom.Rect, pad float64) (image.Rectangle, bool) {
	d := c.st.ctm.TransformRect(u)
	if !finitePt(d.Min) || !finitePt(d.Max) {
		return image.Rectangle{}, false
	}
	return image.Rect(int(math.Floor(clampCoord(d.Min.X-pad))), int(math.Floor(clampCoord(d.Min.Y-pad))),
		int(math.Ceil(clampCoord(d.Max.X+pad))), int(math.Ceil(clampCoord(d.Max.Y+pad)))), true
}

// recPaint returns a copy of p that later changes by the caller cannot
// affect, with gradients and patterns resolved for the current transform
// (shared read-only by the stripes).
func (c *Canvas) recPaint(p Paint) Paint {
	switch p.(type) {
	case *LinearGradient, *RadialGradient, *ConicGradient, *Pattern:
		col, sh, solid := resolvePaint(p, c.st.ctm)
		return &resolvedPaint{orig: copyPaint(p), ctm: c.st.ctm, col: col, sh: sh, solid: solid}
	}
	return p
}

// resolvedPaint is a paint resolved for transform ctm (see resolvePaint).
type resolvedPaint struct {
	orig  Paint
	ctm   geom.Matrix
	col   premul
	sh    shader
	solid bool
}

func copyPaint(p Paint) Paint {
	switch v := p.(type) {
	case *LinearGradient:
		if v == nil {
			return p
		}
	case *RadialGradient:
		if v == nil {
			return p
		}
	case *ConicGradient:
		if v == nil {
			return p
		}
	case *Pattern:
		if v == nil {
			return p
		}
	}
	switch v := p.(type) {
	case *LinearGradient:
		g := *v
		g.Stops = append([]GradientStop(nil), v.Stops...)
		return &g
	case *RadialGradient:
		g := *v
		g.Stops = append([]GradientStop(nil), v.Stops...)
		return &g
	case *ConicGradient:
		g := *v
		g.Stops = append([]GradientStop(nil), v.Stops...)
		return &g
	case *Pattern:
		q := *v
		return &q
	}
	return p
}

// syncMips serializes a MipCache shared by the stripes (the owner's
// implementation need not be safe for concurrent use; its goroutine waits
// in Flush meanwhile).
type syncMips struct {
	mu     sync.Mutex
	mc     MipCache
	flight map[MipKey]chan struct{} // reductions being computed by a stripe (mipcache.go)
	// refused holds the MipKeys and ScaledKeys whose results the cache
	// did not keep during this Flush: the other stripes do not compute
	// them whole again (mipcache.go, scalecache.go)
	refused map[any]bool
}

func (s *syncMips) LoadMip(k MipKey) (*Mip, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mc.LoadMip(k)
}

func (s *syncMips) StoreMip(k MipKey, m *Mip) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mc.StoreMip(k, m)
}

// recStroke records a stroke, bounded by the path's device bounds grown
// by the largest extent of the pen (miter joins, square caps).
func (c *Canvas) recStroke(p *Path, s StrokeStyle, paint Paint) {
	q, pt := p.Clone(), c.recPaint(paint)
	s.Dash = append([]float64(nil), s.Dash...)
	box, ok := pathDeviceBounds(p, c.st.ctm)
	sc := 1.0
	if !s.NonScaling {
		sc = maxScale(c.st.ctm)
	}
	ext := s.Width / 2 * math.Max(math.Max(s.MiterLimit, 1.5), 1) * sc
	if ok && ext < 1<<24 {
		box = box.Inset(-int(math.Ceil(ext)) - 2)
	} else {
		ok = false
	}
	c.recDraw(func(c *Canvas) { c.Stroke(q, s, pt) }, box, !ok, pathBytes(q)+8*len(s.Dash)+paintBytes(paint))
}

func canonRect(r geom.Rect) geom.Rect {
	return geom.Rect{Min: geom.Point{X: math.Min(r.Min.X, r.Max.X), Y: math.Min(r.Min.Y, r.Max.Y)},
		Max: geom.Point{X: math.Max(r.Min.X, r.Max.X), Y: math.Max(r.Min.Y, r.Max.Y)}}
}
