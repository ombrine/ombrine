package webgl

// GPU mirror (M3 phase 2, "command stream"): in GPU mode a Context keeps
// doing all WebGL validation, error recording, shadow state, limits and
// budgets exactly as in software mode, and only execution is redirected:
// validated operations are encoded as GLES commands (platform/gpu/proto)
// for the sandboxed GPU helper. The mirror diffs the shadow state (c.st)
// against what it last sent at draw time, so state setters need no hooks;
// data operations (uploads, readbacks, clears, draws, presentation) call
// one-line hooks `if c.gpu != nil { c.gpu.xxx(...) }` placed after
// validation, inside the existing panic containment.
//
// Phase 1 keeps the CPU-side storage (buffers, texture levels,
// renderbuffers, the drawing buffer) as in software mode: validation
// (index ranges, formats, completeness) reads it. GPU allocations are
// charged to the same context and page budgets on top of it.
//
// A failure of the helper (crash, hang past the deadline, reset, error
// status) never panics: the mirror stops encoding, and the context is
// lost with LossGPU at the next task boundary (restorable, in software).

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/platform/gpu/proto"
)

// GPUConn is a WebGL context's channel to the GPU helper
// (platform/gpu/client implements it).
type GPUConn = proto.Conn

// gpuChunk bounds one shared-memory upload or download; larger transfers
// are split.
const gpuChunk = 8 << 20

// gpuDLChunk bounds one general download; readDefault prefers a single
// OpPresent up to gpuPresentMax (1/4 of the 64 MiB download area) so a
// 1080p/1440p canvas needs one round trip instead of multiple strips.
const (
	gpuDLChunk    = 4 << 20
	gpuPresentMax = 16 << 20
)

// gpuMaxUnits is the number of GL texture units the mirror uses: one per
// sampler slot of the emitted program (16 vertex + 16 fragment).
const gpuMaxUnits = maxVertTextureUnits + maxFragTextureUnits

// gpuObj is the mirror's record of one GL object of the helper context.
// It never references the page object (so a collected page object can
// release its GL name through a cleanup).
type gpuObj struct {
	m       *gpuMirror
	kind    proto.Kind
	name    uint32
	bytes   int64 // GPU bytes charged to the budgets
	dirty   bool  // buffers: the GPU copy is newer than the CPU copy
	cleanup runtime.Cleanup
	hasGC   bool

	tex  *gpuTexState
	fb   *gpuFBState
	vao  *gpuVAOState
	smp  *gpuSamplerState
	tf   *gpuTFState
	prog *gpuProgState
}

// gpuGC collects GL names of page objects collected by the Go GC
// (runtime cleanups run on another goroutine).
type gpuGC struct {
	mu     sync.Mutex
	names  []gpuGCItem
	closed bool
}

type gpuGCItem struct {
	q    *gpuGC
	kind proto.Kind
	name uint32
}

func gpuGCPush(it gpuGCItem) {
	q := it.q
	q.mu.Lock()
	if !q.closed && len(q.names) < 1<<20 {
		q.names = append(q.names, it)
	}
	q.mu.Unlock()
}

// gpuMirror is the GPU execution state of a Context.
type gpuMirror struct {
	c       *Context
	conn    proto.Conn
	next    [proto.NumKinds + 1]uint32 // last name used per kind
	failed  bool
	detail  string
	timeout time.Duration
	encoded bool        // commands since the last flush (a task boundary flushes)
	cleared bool        // the last present cleared the drawing buffer
	pre     *gpuPreRead // copyTexImage source read before the destination was defined
	trace   []string    // BROWSER_GPU_TRACE: commands since the last good reply
	tfLive  bool        // transform feedback active and not paused: GL refuses UseProgram and BindTransformFeedback, even of the bound names

	asyncLost atomic.Bool
	wake      atomic.Pointer[func()]
	gc        *gpuGC

	valid  bool // the global sent state below may be trusted (else re-sent)
	fvalid bool // the fixed-function state and framebuffer bindings in s may be trusted
	s      gpuSent

	defVAO    gpuObj // the context's default VAO (name 0)
	defTF     gpuObj // the default transform feedback (name 0)
	scratchFB *gpuObj

	pendingQ []*Query // occlusion queries waiting for a GPU result
	pendingS []*Sync  // fences waiting for the GPU

	args []uint32 // scratch for variable-length commands
}

// openGPU starts GPU mode for c over conn; nil (conn closed) when GPU
// mode cannot be used. OpCreateContext was sent by the client.
// GPUSupported reports whether this build can run contexts on the GPU
// helper (the GLSL translator is linked in); false: Options.GPU is
// closed and ignored.
func GPUSupported() bool { return gpuEmit != nil }

func openGPU(c *Context, conn proto.Conn) (m *gpuMirror) {
	if conn == nil {
		return nil
	}
	gpuCount.offered.Add(1)
	if gpuEmit == nil || conn.Lost() {
		conn.Close()
		return nil
	}
	m = &gpuMirror{c: c, conn: conn, gc: &gpuGC{}}
	t := 2 * c.opts.DrawDeadline
	m.timeout = min(max(t, 250*time.Millisecond), proto.DefaultFlushDeadline)
	m.resetSent()
	m.defVAO = gpuObj{m: m, kind: proto.KindVertexArray, vao: newGPUVAOState()}
	m.defTF = gpuObj{m: m, kind: proto.KindTransformFeedback, tf: &gpuTFState{}}
	conn.SetOnLost(func() {
		m.asyncLost.Store(true)
		if f := m.wake.Load(); f != nil {
			(*f)()
		}
	})
	return m
}

// UsesGPU reports whether the context renders on the GPU helper (false
// for software contexts and once lost).
func (c *Context) UsesGPU() bool { return c.gpu != nil && !c.lost && !c.gpu.failed }

// GPUStats reports the page's live contexts and how many of them render
// on the GPU.
func (p *Page) GPUStats() (live, gpu int) {
	p.mu.Lock()
	cs := append([]*Context(nil), p.contexts...)
	p.mu.Unlock()
	for _, c := range cs {
		live++
		if c.gpu != nil && !c.gpu.failed {
			gpu++
		}
	}
	return live, gpu
}

// FlushGPU flushes pending commands of every live GPU context on p
// without blocking, so the helper starts rendering before layout and paint.
func (p *Page) FlushGPU() {
	var buf [MaxContextsPerPage]*Context
	p.mu.Lock()
	n := copy(buf[:], p.contexts)
	p.mu.Unlock()
	for _, c := range buf[:n] {
		if c.gpu != nil && !c.lost && c.gpu.encoded && !c.gpu.failed {
			c.gpu.flush()
		}
	}
}

// begin prepares an entry point; false: the mirror is dead (the caller
// does nothing, the loss is pending).
func (m *gpuMirror) begin() bool {
	if m.wake.Load() == nil && m.c.OnTaskWork != nil {
		f := m.c.OnTaskWork
		m.wake.Store(&f)
	}
	if m.asyncLost.Load() && !m.failed {
		d, _ := m.conn.LossCause()
		m.fail("GPU process lost: " + d)
	}
	if m.failed {
		return false
	}
	m.drainGC()
	return !m.failed
}

// fail stops the mirror and schedules the context loss (LossGPU) at the
// next task boundary.
func (m *gpuMirror) fail(detail string) {
	if m.failed {
		return
	}
	m.failed = true
	m.detail = detail
	m.c.wantTask()
}

func (m *gpuMirror) failErr(what string, err error) {
	if d, _ := m.conn.LossCause(); d != "" {
		m.fail(what + ": " + d)
		return
	}
	m.fail(fmt.Sprintf("%s: %v", what, err))
}

// close ends GPU mode (the context is lost or released).
func (m *gpuMirror) close() {
	m.gc.mu.Lock()
	m.gc.closed = true
	m.gc.names = nil
	m.gc.mu.Unlock()
	m.wake.Store(nil)
	m.conn.Close()
	m.failed = true
}

// onLoss is called by loseContext: GPU mode ends for this context (a
// restore after a GPU loss or WEBGL_lose_context runs in software).
func (m *gpuMirror) onLoss() {
	if m.c.lossReason == LossGPU {
		gpuCount.note(m.detail)
	}
	m.close()
	m.c.gpu = nil
}

// GPUCounters are process-wide GPU mode statistics (conformance runs,
// diagnostics; never exposed to pages).
type GPUCounters struct {
	Offered int64            // contexts created with Options.GPU
	OnGPU   int64            // of them, running on the GPU after creation
	Lost    int64            // GPU contexts lost with LossGPU
	Emit    int64            // of the losses, shader translation failures
	Details map[string]int64 // loss details (at most 64 distinct)
}

type gpuCounters struct {
	offered, onGPU atomic.Int64
	mu             sync.Mutex
	lost, emit     int64
	details        map[string]int64
}

var gpuCount gpuCounters

func (g *gpuCounters) note(detail string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lost++
	if strings.HasPrefix(detail, "shader translation failed") {
		g.emit++
	}
	if g.details == nil {
		g.details = map[string]int64{}
	}
	if len(detail) > 200 {
		detail = detail[:200]
	}
	if _, ok := g.details[detail]; ok || len(g.details) < 64 {
		g.details[detail]++
	}
}

// ReadGPUCounters returns the GPU mode statistics so far.
func ReadGPUCounters() GPUCounters {
	gpuCount.mu.Lock()
	defer gpuCount.mu.Unlock()
	r := GPUCounters{Offered: gpuCount.offered.Load(), OnGPU: gpuCount.onGPU.Load(), Lost: gpuCount.lost, Emit: gpuCount.emit,
		Details: map[string]int64{}}
	for k, v := range gpuCount.details {
		r.Details[k] = v
	}
	return r
}

// taskBoundary flushes pending commands, resolves queries and fences, and
// loses the context after a GPU failure.
func (m *gpuMirror) taskBoundary() {
	c := m.c
	if m.asyncLost.Load() && !m.failed {
		d, _ := m.conn.LossCause()
		m.fail("GPU process lost: " + d)
	}
	if m.failed {
		if !c.lost {
			c.lossDetail = "GPU process failure (" + m.detail + ")"
			c.loseContext(LossGPU)
		}
		return
	}
	m.drainGC()
	if len(m.pendingQ) > 0 || len(m.pendingS) > 0 {
		m.pollResults()
		if m.failed {
			c.lossDetail = "GPU process failure (" + m.detail + ")"
			c.loseContext(LossGPU)
			return
		}
	}
	m.flush()
}

// ---------------------------------------------------------------------------
// Encoding, flushing, synchronisation

func (m *gpuMirror) op(op proto.Op, args ...uint32) {
	if m.failed {
		return
	}
	e := m.conn.Enc()
	e.Op(op, args...)
	if gpuTrace {
		m.traceOp(op, args)
		if gpuTraceSync && op != proto.OpReadPixels && op != proto.OpPresent && op != proto.OpGetBufferSubData &&
			op != proto.OpQueryResult && op != proto.OpFenceStatus {
			m.sync() // locates the failing command (slow)
		}
	}
	if !m.encoded {
		m.encoded = true
		m.c.wantTask()
	}
	if e.Len() >= proto.FlushThreshold {
		if err := m.conn.Flush(); err != nil {
			m.failErr("flush", err)
		}
	}
}

func (m *gpuMirror) flush() {
	if m.failed || !m.encoded {
		return
	}
	m.encoded = false
	if err := m.conn.Flush(); err != nil {
		m.failErr("flush", err)
	}
}

// sync waits for the helper to process every command sent so far.
func (m *gpuMirror) sync() (*proto.Reply, bool) {
	if m.failed {
		return nil, false
	}
	r, err := m.conn.Sync(m.timeout)
	m.encoded = false
	if err != nil || r == nil {
		m.failErr("GPU process did not answer", err)
		return nil, false
	}
	if r.Status != proto.StatusOK {
		m.fail(fmt.Sprintf("%v in %v (GL error 0x%X)", r.Status, r.FailedOp, r.GLError))
		m.dumpTrace()
		return nil, false
	}
	m.trace = m.trace[:0]
	if r.Reset != proto.ResetNone {
		why := "GPU reset"
		if r.Reset == proto.ResetGuilty {
			why = "GPU reset caused by this context"
		}
		m.fail(why)
		return nil, false
	}
	return r, true
}

// gpuTrace (BROWSER_GPU_TRACE=1, a developer switch) prints the commands
// since the last good reply to stderr when the helper reports an error.
// BROWSER_GPU_TRACE=2 also syncs after every command, so that the
// failing command is the last one printed.
var (
	gpuTrace     = os.Getenv("BROWSER_GPU_TRACE") == "1" || gpuTraceSync
	gpuTraceSync = os.Getenv("BROWSER_GPU_TRACE") == "2"
)

const gpuTraceMax = 2000

func (m *gpuMirror) traceOp(op proto.Op, args []uint32) {
	if len(m.trace) >= gpuTraceMax {
		m.trace = append(m.trace[:0], m.trace[gpuTraceMax/2:]...)
	}
	m.trace = append(m.trace, fmt.Sprintf("%v %x", op, args))
}

func (m *gpuMirror) dumpTrace() {
	if !gpuTrace {
		return
	}
	fmt.Fprintf(os.Stderr, "webgl GPU trace (%s), last %d commands:\n%s\n", m.detail, len(m.trace), strings.Join(m.trace, "\n"))
	m.trace = m.trace[:0]
}

// put copies data into the upload ring.
func (m *gpuMirror) put(data []byte) (proto.Ref, bool) {
	return m.putFn(len(data), func(b []byte) { copy(b, data) })
}

// putFn reserves n bytes of the upload ring and fills them with fill.
func (m *gpuMirror) putFn(n int, fill func([]byte)) (proto.Ref, bool) {
	if m.failed {
		return proto.Ref{}, false
	}
	if n == 0 {
		return proto.Ref{}, true
	}
	ref, buf, err := m.conn.Upload(n)
	if err != nil {
		m.failErr("upload", err)
		return proto.Ref{}, false
	}
	if len(buf) < n || ref.Len != uint32(n) {
		m.fail("upload: short buffer")
		return proto.Ref{}, false
	}
	fill(buf[:n])
	return ref, true
}

// download reads n bytes written by cmd (which receives the destination
// Ref) after a Sync, into dst.
// reserve reserves n bytes of the download area. When it is full, one
// Sync releases this context's previous download and the reservation is
// retried.
// tryReserve reserves n bytes of the download area, retrying once after
// a Sync to release this context's previous download. Unlike reserve, it
// does not fail the mirror on ErrNoSpace so callers can fall back to
// smaller strips.
func (m *gpuMirror) tryReserve(n int) (proto.Ref, bool) {
	ref, err := m.conn.Download(n)
	if err != nil && !m.conn.Lost() {
		if _, ok := m.sync(); !ok {
			return proto.Ref{}, false
		}
		ref, err = m.conn.Download(n)
	}
	if err != nil {
		if m.conn.Lost() {
			m.failErr("download", err)
		}
		return proto.Ref{}, false
	}
	if ref.Len != uint32(n) {
		m.fail("download: bad reservation")
		return proto.Ref{}, false
	}
	return ref, true
}

func (m *gpuMirror) reserve(n int) (proto.Ref, bool) {
	ref, err := m.conn.Download(n)
	if err != nil && !m.conn.Lost() {
		if _, ok := m.sync(); !ok {
			return proto.Ref{}, false
		}
		ref, err = m.conn.Download(n)
	}
	if err != nil {
		m.failErr("download", err)
		return proto.Ref{}, false
	}
	if ref.Len != uint32(n) {
		m.fail("download: bad reservation")
		return proto.Ref{}, false
	}
	return ref, true
}

func (m *gpuMirror) download(dst []byte, cmd func(ref proto.Ref)) bool {
	if m.failed {
		return false
	}
	n := len(dst)
	if n == 0 {
		return true
	}
	ref, ok := m.reserve(n)
	if !ok {
		return false
	}
	cmd(ref)
	if _, ok := m.sync(); !ok {
		return false
	}
	b := m.conn.Downloaded(ref)
	if len(b) != n {
		m.fail("download: short read")
		return false
	}
	copy(dst, b)
	return true
}

// ---------------------------------------------------------------------------
// Objects

// newObj names a new GL object.
func (m *gpuMirror) newObj(kind proto.Kind) *gpuObj {
	m.next[kind]++
	n := m.next[kind]
	if n == 0 || n >= proto.MaxObjectsPerKind {
		m.fail("too many GPU objects")
		m.next[kind]--
		return &gpuObj{m: m, kind: kind}
	}
	m.op(proto.OpGen, uint32(kind), n)
	return &gpuObj{m: m, kind: kind, name: n}
}

// gpuGet returns the GL object of a page object, naming it on first use.
// p is the page object (the GC cleanup is attached to it).
func gpuGet[T any](m *gpuMirror, p *T, o *object, kind proto.Kind) *gpuObj {
	if g := o.gpu; g != nil && g.m == m {
		return g
	}
	g := m.newObj(kind)
	o.gpu = g
	if g.name != 0 {
		g.cleanup = runtime.AddCleanup(p, gpuGCPush, gpuGCItem{q: m.gc, kind: kind, name: g.name})
		g.hasGC = true
	}
	return g
}

// drop deletes a GL object (explicit deletion or storage release).
func (m *gpuMirror) drop(o *object) {
	g := o.gpu
	if g == nil || g.m != m {
		return
	}
	o.gpu = nil
	if g.hasGC {
		g.cleanup.Stop()
		g.hasGC = false
	}
	m.c.uncharge(g.bytes)
	g.bytes = 0
	m.deleteName(g.kind, g.name)
}

func (m *gpuMirror) deleteName(kind proto.Kind, name uint32) {
	if name == 0 {
		return
	}
	m.forget(kind, name)
	m.op(proto.OpDelete, uint32(kind), name)
}

// forget updates the sent bindings for a deleted name (GL unbinds a
// deleted object from the context's binding points).
func (m *gpuMirror) forget(kind proto.Kind, name uint32) {
	s := &m.s
	switch kind {
	case proto.KindBuffer:
		for i := range s.bufs {
			if s.bufs[i] == name {
				s.bufs[i] = 0
			}
		}
		for i := range s.ubo {
			if s.ubo[i].name == name {
				s.ubo[i] = gpuRange{}
			}
		}
		// the current VAO's attribute bindings to it are reset
		if v := m.curVAO(); v != nil {
			for i := range v.attribs {
				if v.attribs[i].buf == name {
					v.attribs[i] = gpuAttrib{size: 4, typ: FLOAT}
					v.attribs[i].unknown = true
				}
			}
			if v.elem == name {
				v.elem = 0
			}
		}
		if t := m.curTF(); t != nil {
			for i := range t.bufs {
				if t.bufs[i].name == name {
					t.bufs[i] = gpuRange{}
				}
			}
		}
	case proto.KindTexture:
		for u := range s.units {
			for k := range s.units[u] {
				if s.units[u][k] == name {
					s.units[u][k] = 0
				}
			}
		}
	case proto.KindSampler:
		for u := range s.samplers {
			if s.samplers[u] == name {
				s.samplers[u] = 0
			}
		}
	case proto.KindRenderbuffer:
		if s.rb == name {
			s.rb = 0
		}
	case proto.KindFramebuffer:
		if s.drawFB == name {
			s.drawFB = 0
		}
		if s.readFB == name {
			s.readFB = 0
		}
	case proto.KindVertexArray:
		if s.vao == name {
			s.vao = 0
		}
	case proto.KindTransformFeedback:
		if s.tf == name {
			s.tf = 0
		}
	case proto.KindProgram:
		// a deleted current program stays current in GL until replaced
	}
}

// drainGC deletes the GL names of collected page objects.
func (m *gpuMirror) drainGC() {
	q := m.gc
	q.mu.Lock()
	items := q.names
	q.names = nil
	q.mu.Unlock()
	for _, it := range items {
		m.deleteName(it.kind, it.name)
	}
}

// chargeObj sets the GPU bytes charged for g (false: over budget, nothing
// changed).
func (m *gpuMirror) chargeObj(g *gpuObj, n int64) bool {
	if !m.c.charge(n - g.bytes) {
		return false
	}
	g.bytes = n
	return true
}

// release is the hook of releaseStorage (buffer, texture, renderbuffer
// storage freed once deleted and unreferenced).
func (m *gpuMirror) release(o Object) {
	if !m.begin() {
		return
	}
	m.drop(o.base())
}

// deleteObj is the hook of the delete calls of objects without storage
// (framebuffers, VAOs, samplers, queries, syncs, transform feedbacks).
func (m *gpuMirror) deleteObj(o *object) {
	if !m.begin() {
		return
	}
	m.drop(o)
}

// ---------------------------------------------------------------------------
// Context hooks

// gpuDBBytes is the GPU drawing buffer size charged with the CPU one.
func (c *Context) gpuDBBytes(w, h int) int64 {
	if c.gpu == nil {
		return 0
	}
	n := int64(w) * int64(h) * 4
	if c.attrs.Depth || c.attrs.Stencil {
		n *= 2
	}
	return n
}

// resize reallocates the helper's default framebuffer (cleared).
func (m *gpuMirror) resize(w, h int) {
	if !m.begin() {
		return
	}
	m.op(proto.OpResize, uint32(w), uint32(h))
	m.valid, m.fvalid = false, false
}

// useDefaultFB replaces the CPU clear owed after a presentation: the
// helper already cleared the GPU drawing buffer when presenting.
func (m *gpuMirror) useDefaultFB() {
	m.c.db.cleared = true
}

// canRestoreLoss reports whether a loss may be restored: WEBGL_lose_context
// losses, and GPU losses (restored in software, so not for contexts that
// asked failIfMajorPerformanceCaveat).
func (c *Context) canRestoreLoss() bool {
	switch c.lossReason {
	case LossExtension:
		return !c.attrs.FailIfMajorPerformanceCaveat
	case LossGPU:
		return !c.attrs.FailIfMajorPerformanceCaveat
	}
	return false
}

// started checks that the helper set up the context (at creation).
func (m *gpuMirror) started() bool {
	if !m.begin() {
		return false
	}
	_, ok := m.sync()
	if ok {
		gpuCount.onGPU.Add(1)
	}
	return ok
}

// flushGL implements flush(); finishGL finish().
func (m *gpuMirror) flushGL() {
	if m.begin() {
		m.flush()
	}
}

func (m *gpuMirror) finishGL() {
	if m.begin() {
		m.sync()
	}
}
