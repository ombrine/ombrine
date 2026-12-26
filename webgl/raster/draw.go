package raster

import (
	"math"
	"runtime"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"

	"browser/webgl/tex"
)

// Rasterizer runs draws, clears and blits. It keeps scratch memory between
// calls; one per context. Not safe for concurrent use (a context draws one
// call at a time); internally each draw forks GOMAXPROCS-bounded workers
// and joins them before returning.
type Rasterizer struct {
	workers []*worker
	chunks  []*chunk
	tileCnt []int32
	tileOff []int32
	sorted  []binRef
	tiles   []int32 // non-empty tiles of the current pass
	// chunks used by the current pass
	passChunks int
	maxWorkers int
}

// Release drops the scratch memory kept between draws (bins, setups,
// worker batches); the Rasterizer stays usable and reallocates on demand.
// Call it on context loss or when idle.
func (r *Rasterizer) Release() {
	*r = Rasterizer{maxWorkers: r.maxWorkers}
}

// ScratchBytes estimates the scratch memory currently retained (for memory
// accounting); it is bounded by the per-pass caps (about 50 MB at 64
// workers, a few MB for typical draws).
func (r *Rasterizer) ScratchBytes() int64 {
	var n int64
	for _, c := range r.chunks {
		n += int64(cap(c.setups))*setupBytes + int64(cap(c.vars))*4 + int64(cap(c.entries))*8 + int64(len(c.cv))*maxClipVerts*32
	}
	n += int64(cap(r.tileCnt)+cap(r.tileOff)+cap(r.tiles))*4 + int64(cap(r.sorted))*8
	n += int64(len(r.workers)) * workerBytes
	return n
}

// workerBytes approximates a worker's size (its FragBatch dominates).
const workerBytes = (MaxVaryings + 4*4 + 4*4 + 16) * MaxLanes * 4

// New returns a Rasterizer using up to GOMAXPROCS workers.
func New() *Rasterizer { return &Rasterizer{} }

// NewWithWorkers returns a Rasterizer using at most n workers (n < 1 means
// GOMAXPROCS).
func NewWithWorkers(n int) *Rasterizer { return &Rasterizer{maxWorkers: n} }

// Workers returns the maximum number of worker goroutines (and shading
// objects) a draw uses.
func (r *Rasterizer) Workers() int {
	n := runtime.GOMAXPROCS(0)
	if n < 1 {
		n = 1
	}
	if r.maxWorkers > 0 && n > r.maxWorkers {
		n = r.maxWorkers
	}
	if n > 64 {
		n = 64
	}
	return n
}

const (
	kindTri uint8 = iota
	kindLine
	kindPoint
)

// setup is a primitive ready for rasterisation.
type setup struct {
	kind   uint8
	front  bool
	affine bool  // equal 1/w at the vertices: no perspective division
	x0     int32 // inclusive pixel bounding box, clipped to the raster rect
	y0     int32
	x1     int32
	y1     int32
	// triangles: edge functions E_i = A_i*px + B_i*py + C_i over 1/16
	// pixel fixed-point coordinates; covered when E_i >= bias_i.
	A, B, C [3]int64
	bias    [3]int64
	ia      float32 // 1/area (lambda_i = E_i * ia)
	iw      [3]float32
	z       [3]float32
	varOff  int32
	// lines: window endpoints
	lx0, ly0, lx1, ly1 float32
	linv               float32 // 1/(dx^2+dy^2)
	// points
	px, py, psize float32
}

type binRef struct {
	chunk int32
	idx   int32
}

type binEntry struct {
	tile int32
	idx  int32
}

type chunk struct {
	p0, p1  int // primitive range [p0, p1)
	end     int // where processing stopped (p1 unless a scratch cap was hit)
	maxEnt  int // bin entry cap of this pass
	setups  []setup
	vars    []float32
	entries []binEntry
	// clip scratch
	cv   [2][maxClipVerts]clipVert
	vtmp [3][MaxVaryings]float32 // clipped-vertex varyings (emitTri)
}

// Scratch bounds: a setup pass stops a chunk early (the rest of the draw
// runs in later passes) once it holds this many bin entries (per pass, split
// over the chunks), setups or varying floats, so the retained scratch stays
// below ~50 MB whatever the draw (see ScratchBytes).
const (
	maxPassEntries  = 1 << 20
	minChunkEntries = 1 << 14
	maxChunkSetups  = 2048
	maxChunkVars    = 1 << 17
	maxChunks       = 64
	guardBand       = 2048 // pixels beyond the raster rect before geometric clipping
	setupBytes      = 192  // approximate size of a setup (accounting only)
)

type colorTarget struct {
	on      bool
	img     *tex.Image
	f       *tex.Format
	data    []byte
	layer   int // byte offset of the layer
	stride  int
	bpp     int
	kind    uint8 // tgtRGBA8, tgtUnorm, tgtFloat, tgtInt
	srgb    bool
	blend   bool
	bs      BlendState
	mask    [4]bool
	allMask bool
	noMask  bool
	over    uint8 // blend fast path (overNone when blending is off or general)
	out     int   // FragBatch output index
}

const (
	tgtRGBA8 uint8 = iota
	tgtUnorm
	tgtFloat
	tgtInt
)

type stencilFn struct {
	fn                 uint32
	ref, vmask, wmask  uint8
	fail, zfail, zpass uint32
	keep               bool // no stencil writes (all ops KEEP or write mask 0)
}

type dsTarget struct {
	dimg       *tex.Image
	df         *tex.Format
	dlayer     int
	simg       *tex.Image
	sf         *tex.Format
	slayer     int
	soff       int
	depthTest  bool
	depthWrite bool
	depthFunc  uint32
	dkind      uint8 // dk16, dk24 (integer compare) or dkFloat
	d24s8      bool  // depth and stencil tests on one D24S8 texel
	stencil    bool
	st         [2]stencilFn // front, back
	any        bool
}

// Depth buffer kinds for testDS: 16/24-bit unorm compare as integers
// (exactly the quantised values StoreDepth writes), others as floats.
const (
	dkFloat uint8 = iota
	dk16
	dk24
	dk32f
)

// drawCtx is the per-draw compiled state.
type drawCtx struct {
	r        *Rasterizer
	d        *Draw
	st       *State
	fbW, fbH int
	rect     [4]int32 // triangles/lines: fb ∩ viewport ∩ scissor (x0, y0, x1, y1 exclusive)
	prect    [4]int32 // points: fb ∩ scissor
	sx, ox   float32
	sy, oy   float32
	sz, oz   float32
	planes   [6][4]float32
	gx0, gx1 float32 // guard rect in window coordinates
	gy0, gy1 float32
	nvar     int
	smooth   []int32
	flat     []int32
	flatMask []bool
	targets  [MaxDrawBuffers]colorTarget
	nt       int
	ds       dsTarget
	earlyZ   bool
	simple   bool // single RGBA8 target (opaque or "over" blend), no late tests
	noColor  bool // no colour writes and early tests: skip shading
	csCap    int  // primitives per setup chunk after a capped pass (0: none)
	offR     float32
	floatZ   bool
	tilesX   int
	tilesY   int
	nverts   int
	blendC   [4]float32 // blend colour clamped to [0,1] (fixed-point targets)
	cover    bool       // sample coverage active
	a2c      bool
	coverV   float32
	abort    atomic.Bool
	aborted  atomic.Bool
	panicMu  sync.Mutex
	panicErr *PanicError
}

func clampRect(r *[4]int32, x0, y0, x1, y1 int64) {
	if x0 > int64(r[0]) {
		r[0] = int32(x0)
	}
	if y0 > int64(r[1]) {
		r[1] = int32(y0)
	}
	if x1 < int64(r[2]) {
		r[2] = int32(max(x1, -1))
	}
	if y1 < int64(r[3]) {
		r[3] = int32(max(y1, -1))
	}
}

func primCount(mode uint32, n int) int {
	switch mode {
	case POINTS:
		return n
	case LINES:
		return n / 2
	case LINE_STRIP:
		if n >= 2 {
			return n - 1
		}
	case LINE_LOOP:
		if n >= 2 {
			return n
		}
	case TRIANGLES:
		return n / 3
	case TRIANGLE_STRIP, TRIANGLE_FAN:
		if n >= 3 {
			return n - 2
		}
	}
	return 0
}

func (r *Rasterizer) prepare(d *Draw) *drawCtx {
	if d == nil || d.Verts == nil || d.State == nil || d.FB == nil {
		return nil
	}
	st := d.State
	dc := &drawCtx{r: r, d: d, st: st}
	dc.fbW, dc.fbH = d.FB.Size()
	if dc.fbW <= 0 || dc.fbH <= 0 {
		return nil
	}
	v := d.Verts
	dc.nverts = len(v.Pos) / 4
	if v.NVar < 0 || v.NVar > MaxVaryings {
		return nil
	}
	dc.nvar = v.NVar
	if dc.nverts > 0 && len(v.Var) < dc.nverts*v.NVar {
		dc.nverts = len(v.Var) / max(v.NVar, 1)
		if v.NVar == 0 {
			dc.nverts = len(v.Pos) / 4
		}
	}
	dc.flatMask = make([]bool, dc.nvar)
	for i := 0; i < dc.nvar; i++ {
		if i < len(v.Flat) && v.Flat[i] {
			dc.flat = append(dc.flat, int32(i))
			dc.flatMask[i] = true
		} else {
			dc.smooth = append(dc.smooth, int32(i))
		}
	}
	vp := st.Viewport
	vw, vh := vp[2], vp[3]
	if vw <= 0 || vh <= 0 {
		return nil
	}
	vw, vh = min(vw, 1<<15), min(vh, 1<<15)
	vx, vy := max(min(vp[0], 1<<28), -(1<<28)), max(min(vp[1], 1<<28), -(1<<28))
	dc.prect = [4]int32{0, 0, int32(dc.fbW), int32(dc.fbH)}
	if st.ScissorTest {
		sc := st.Scissor
		clampRect(&dc.prect, int64(sc[0]), int64(sc[1]), int64(sc[0])+int64(max(sc[2], 0)), int64(sc[1])+int64(max(sc[3], 0)))
	}
	dc.rect = dc.prect
	clampRect(&dc.rect, int64(vx), int64(vy), int64(vx)+int64(vw), int64(vy)+int64(vh))
	if dc.prect[0] >= dc.prect[2] || dc.prect[1] >= dc.prect[3] {
		return nil
	}
	dc.sx, dc.ox = float32(vw)/2, float32(float64(vx)+float64(vw)/2)
	dc.sy, dc.oy = float32(vh)/2, float32(float64(vy)+float64(vh)/2)
	n, f := clamp01(st.DepthNear), clamp01(st.DepthFar)
	dc.sz, dc.oz = (f-n)/2, (f+n)/2
	// Guard band planes (NDC bounds of the raster rect plus the band).
	gx0 := float64(dc.rect[0]) - guardBand
	gx1 := float64(dc.rect[2]) + guardBand
	gy0 := float64(dc.rect[1]) - guardBand
	gy1 := float64(dc.rect[3]) + guardBand
	dc.gx0, dc.gx1, dc.gy0, dc.gy1 = float32(gx0-8), float32(gx1+8), float32(gy0-8), float32(gy1+8)
	nx0 := float32((gx0-float64(vx))*2/float64(vw) - 1)
	nx1 := float32((gx1-float64(vx))*2/float64(vw) - 1)
	ny0 := float32((gy0-float64(vy))*2/float64(vh) - 1)
	ny1 := float32((gy1-float64(vy))*2/float64(vh) - 1)
	dc.planes = [6][4]float32{
		{0, 0, 1, 1},    // near: z + w >= 0
		{0, 0, -1, 1},   // far: w - z >= 0
		{1, 0, 0, -nx0}, // x >= nx0*w
		{-1, 0, 0, nx1}, // x <= nx1*w
		{0, 1, 0, -ny0}, //
		{0, -1, 0, ny1}, //
	}
	dc.tilesX = (dc.fbW + TileSize - 1) / TileSize
	dc.tilesY = (dc.fbH + TileSize - 1) / TileSize
	// Targets.
	fb := d.FB
	for i := 0; i < MaxDrawBuffers; i++ {
		a := fb.DrawBuffers[i]
		if a < 0 || a >= MaxDrawBuffers {
			continue
		}
		att := fb.Color[a]
		if att.Img == nil || !att.Img.Fmt.IsColor() || att.Layer < 0 || att.Layer >= att.Img.D {
			continue
		}
		t := &dc.targets[i]
		t.img, t.f = att.Img, att.Img.Fmt
		t.bpp = t.f.Bytes
		t.data = att.Img.Data
		t.stride = att.Img.W * t.bpp
		t.layer = att.Img.Offset(0, 0, att.Layer)
		t.srgb = t.f.SRGB
		switch {
		case t.f.Internal == tex.RGBA8:
			t.kind = tgtRGBA8
		case t.f.IsInteger():
			t.kind = tgtInt
		case t.f.Kind == tex.KindFloat:
			t.kind = tgtFloat
		default:
			t.kind = tgtUnorm
		}
		t.bs = st.Blend[i]
		t.blend = t.bs.Enable && t.kind != tgtInt
		t.over = overNone
		if t.blend {
			t.over = overMode(&t.bs)
		}
		t.mask = st.ColorMask[i]
		t.allMask = t.mask[0] && t.mask[1] && t.mask[2] && t.mask[3]
		t.noMask = !t.mask[0] && !t.mask[1] && !t.mask[2] && !t.mask[3]
		t.out = i
		if d.Broadcast {
			t.out = 0
		}
		t.on = !t.noMask
		if t.on {
			dc.nt = i + 1
		}
	}
	// Depth/stencil.
	ds := &dc.ds
	if a := fb.Depth; a.Img != nil && a.Img.Fmt.HasDepth() && a.Layer >= 0 && a.Layer < a.Img.D && st.DepthTest {
		ds.dimg, ds.df, ds.dlayer = a.Img, a.Img.Fmt, a.Img.Offset(0, 0, a.Layer)
		ds.depthTest = true
		ds.depthWrite = st.DepthMask
		ds.depthFunc = st.DepthFunc
		ds.dkind = dkFloat
		switch a.Img.Fmt.Internal {
		case tex.DEPTH_COMPONENT16:
			ds.dkind = dk16
		case tex.DEPTH_COMPONENT24, tex.DEPTH24_STENCIL8:
			ds.dkind = dk24
		case tex.DEPTH_COMPONENT32F, tex.DEPTH32F_STENCIL8:
			ds.dkind = dk32f
		}
	}
	dc.offR = 1.0 / (1 << 24)
	if a := fb.Depth; a.Img != nil && a.Img.Fmt.HasDepth() {
		switch a.Img.Fmt.DepthBits {
		case 16:
			dc.offR = 1.0 / (1 << 16)
		case 32:
			dc.floatZ = true
		}
	}
	if a := fb.Stencil; a.Img != nil && a.Img.Fmt.HasStencil() && a.Layer >= 0 && a.Layer < a.Img.D && st.StencilTest {
		ds.simg, ds.sf, ds.slayer = a.Img, a.Img.Fmt, a.Img.Offset(0, 0, a.Layer)
		ds.soff = a.Img.Fmt.StencilOffset()
		ds.stencil = true
		for k, sf := range [2]StencilFace{st.StencilFront, st.StencilBack} {
			ref := sf.Ref
			if ref < 0 {
				ref = 0
			} else if ref > 255 {
				ref = 255
			}
			ds.st[k] = stencilFn{fn: sf.Func, ref: uint8(ref), vmask: uint8(sf.ValueMask), wmask: uint8(sf.WriteMask),
				fail: sf.Fail, zfail: sf.ZFail, zpass: sf.ZPass}
			ds.st[k].keep = uint8(sf.WriteMask) == 0 || (sf.Fail == KEEP && sf.ZFail == KEEP && sf.ZPass == KEEP)
		}
	}
	ds.any = ds.depthTest || ds.stencil
	ds.d24s8 = ds.stencil && ds.depthTest && ds.dkind == dk24 && ds.simg == ds.dimg && ds.slayer == ds.dlayer && ds.soff == 0
	for k := 0; k < 4; k++ {
		dc.blendC[k] = clamp01(st.BlendColor[k])
	}
	dc.cover = st.Multisample && st.SampleCoverage
	dc.a2c = st.Multisample && st.SampleAlphaToCoverage
	dc.coverV = clamp01(st.SampleCoverageValue)
	if st.SampleCoverageInvert {
		dc.coverV = 1 - dc.coverV
	}
	dc.earlyZ = ds.any && !d.Discards && !d.WritesDepth && !dc.a2c
	if t := &dc.targets[0]; dc.nt == 1 && t.on && t.kind == tgtRGBA8 && (!t.blend || t.over != overNone) && t.allMask &&
		(dc.earlyZ || !ds.any) && !dc.a2c && (!dc.cover || dc.earlyZ) {
		dc.simple = true
	}
	dc.noColor = dc.nt == 0 && dc.earlyZ
	if dc.nt == 0 && !ds.any {
		return nil // nothing can change
	}
	return dc
}

func clamp01(v float32) float32 {
	if !(v > 0) {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// Draw rasterises one draw call. It returns ErrAborted when d.Abort was set
// (output so far is kept) and *PanicError for a recovered panic.
func (r *Rasterizer) Draw(d *Draw) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = &PanicError{Value: p, Stack: debug.Stack()}
		}
	}()
	dc := r.prepare(d)
	if dc == nil {
		return nil
	}
	n := dc.nverts
	if d.Indices != nil {
		n = len(d.Indices)
	}
	np := primCount(d.Mode, n)
	for start := 0; start < np; {
		end := r.setupPass(dc, start, np)
		if dc.panicErr != nil {
			return dc.panicErr
		}
		if d.Abort != nil && d.Abort.Load() {
			return ErrAborted
		}
		r.bin(dc)
		r.rasterPass(dc)
		if dc.panicErr != nil {
			return dc.panicErr
		}
		if dc.aborted.Load() {
			return ErrAborted
		}
		if end <= start {
			break
		}
		start = end
	}
	return nil
}

func (dc *drawCtx) recordPanic(p any) {
	dc.panicMu.Lock()
	if dc.panicErr == nil {
		dc.panicErr = &PanicError{Value: p, Stack: debug.Stack()}
	}
	dc.panicMu.Unlock()
	dc.abort.Store(true)
}

func (dc *drawCtx) stopped() bool {
	if dc.abort.Load() {
		return true
	}
	if a := dc.d.Abort; a != nil && a.Load() {
		dc.aborted.Store(true)
		dc.abort.Store(true)
		return true
	}
	return false
}

// fork runs fn(i) for i in [0, n) on up to workers goroutines (worker id
// passed), recovering panics into dc.
func (r *Rasterizer) fork(dc *drawCtx, n int, fn func(worker, i int)) {
	nw := min(r.Workers(), n)
	if nw <= 1 {
		func() {
			defer func() {
				if p := recover(); p != nil {
					dc.recordPanic(p)
				}
			}()
			for i := 0; i < n && !dc.abort.Load(); i++ {
				fn(0, i)
			}
		}()
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	run := func(w int) {
		defer func() {
			if p := recover(); p != nil {
				dc.recordPanic(p)
			}
		}()
		for !dc.abort.Load() {
			i := int(next.Add(1) - 1)
			if i >= n {
				return
			}
			fn(w, i)
		}
	}
	wg.Add(nw - 1)
	for w := 1; w < nw; w++ {
		go func(w int) {
			defer wg.Done()
			run(w)
		}(w)
	}
	run(0) // the caller is worker 0
	wg.Wait()
}

// setupPass assembles, clips and sets up primitives [start, np) in
// parallel chunks, returning the end of the processed range (the pass may
// stop early when the bin memory cap is reached).
func (r *Rasterizer) setupPass(dc *drawCtx, start, np int) int {
	per := 3*dc.nvar + 16
	cs := max(64, min(2048, 65536/per))
	if dc.d.Mode == POINTS {
		cs *= 2
	}
	// Split mid-sized draws over the workers too (setup is ~20% of a map
	// renderer's raster time), down to 128 primitives per chunk.
	if w := r.Workers(); w > 1 {
		cs = min(cs, max(128, (np-start+2*w-1)/(2*w)))
	}
	if dc.csCap > 0 {
		cs = min(cs, dc.csCap)
	}
	nch := (np - start + cs - 1) / cs
	maxCh := min(r.Workers()*8, maxChunks)
	if nch > maxCh {
		nch = maxCh
	}
	maxEnt := max(minChunkEntries, maxPassEntries/max(nch, 1))
	for len(r.chunks) < nch {
		r.chunks = append(r.chunks, &chunk{})
	}
	for i := 0; i < nch; i++ {
		c := r.chunks[i]
		c.p0 = start + i*cs
		c.p1 = min(c.p0+cs, np)
		c.end = c.p1
		c.maxEnt = maxEnt
		c.setups = c.setups[:0]
		c.vars = c.vars[:0]
		c.entries = c.entries[:0]
	}
	activeChunks := r.chunks[:nch]
	r.fork(dc, nch, func(_, i int) { dc.setupChunk(activeChunks[i]) })
	// The pass ends at the first chunk that stopped early.
	end := start
	used := 0
	for i := 0; i < nch; i++ {
		c := activeChunks[i]
		used = i + 1
		end = c.end
		if c.end < c.p1 {
			// A scratch cap stopped the chunk: later chunks are redone in
			// the next pass, so shrink the chunks to what fits.
			dc.csCap = max(8, (c.end-c.p0)*7/8)
			break
		}
	}
	for i := used; i < nch; i++ {
		activeChunks[i].entries = activeChunks[i].entries[:0]
	}
	r.passChunks = used
	return end
}

// bin sorts the chunk entries by tile (counting sort, stable in primitive
// order).
func (r *Rasterizer) bin(dc *drawCtx) {
	nt := dc.tilesX * dc.tilesY
	if cap(r.tileCnt) < nt+1 {
		r.tileCnt = make([]int32, nt+1)
		r.tileOff = make([]int32, nt+1)
	}
	cnt := r.tileCnt[:nt+1]
	clear(cnt)
	total := 0
	for i := 0; i < r.passChunks; i++ {
		for _, e := range r.chunks[i].entries {
			cnt[e.tile]++
		}
		total += len(r.chunks[i].entries)
	}
	off := r.tileOff[:nt+1]
	s := int32(0)
	r.tiles = r.tiles[:0]
	for t := 0; t < nt; t++ {
		off[t] = s
		if cnt[t] > 0 {
			r.tiles = append(r.tiles, int32(t))
		}
		s += cnt[t]
	}
	off[nt] = s
	if len(r.tiles) > r.Workers() {
		// Busiest tiles first (entry count as the cost estimate) so the
		// fork's dynamic scheduling ends with small tiles: better balance
		// for the many small draws of map renderers.
		slices.SortFunc(r.tiles, func(a, b int32) int { return int(cnt[b]) - int(cnt[a]) })
	}
	if cap(r.sorted) < total {
		r.sorted = make([]binRef, total)
	}
	r.sorted = r.sorted[:total]
	pos := cnt // reuse as cursor
	copy(pos, off)
	for i := 0; i < r.passChunks; i++ {
		for _, e := range r.chunks[i].entries {
			r.sorted[pos[e.tile]] = binRef{chunk: int32(i), idx: e.idx}
			pos[e.tile]++
		}
	}
}

func (r *Rasterizer) worker(i int) *worker {
	for len(r.workers) <= i {
		r.workers = append(r.workers, &worker{})
	}
	return r.workers[i]
}

// rasterPass rasterises the binned tiles of the current pass.
func (r *Rasterizer) rasterPass(dc *drawCtx) {
	nw := min(r.Workers(), len(r.tiles))
	for i := 0; i < nw; i++ {
		r.worker(i).begin(dc, i)
	}
	if nw == 0 {
		return
	}
	r.fork(dc, len(r.tiles), func(w, i int) {
		r.workers[w].runTile(int(r.tiles[i]))
	})
}

// toFixed converts a window coordinate to 1/16 pixel fixed point.
func toFixed(v float32, lo, hi float32) int64 {
	if !(v >= lo) {
		v = lo
	}
	if v > hi {
		v = hi
	}
	return int64(math.Floor(float64(v)*16 + 0.5))
}
