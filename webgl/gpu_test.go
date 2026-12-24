package webgl

import (
	"encoding/binary"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"browser/platform/gpu/proto"
	"browser/webgl/glsl"
	"browser/webgl/sir"
)

// ---------------------------------------------------------------------------
// A recording fake proto.Conn: it keeps every command sent, serves
// downloads from a fake framebuffer and answers queries and fences.

type fakeCmd struct {
	op   proto.Op
	args []uint32
	data []byte // the uploaded bytes of the command's Ref, if any
}

type fakeConn struct {
	enc      proto.Encoder
	shm      []byte
	upSize   int
	upOff    int
	dlOff    int
	cmds     []fakeCmd
	syncs    int
	closed   bool
	lost     bool
	failSync bool         // the next Sync fails (helper hang)
	status   proto.Status // status of the next reply
	onLost   func()
	pixel    [4]byte // OpPresent / RGBA8 OpReadPixels contents
	bufByte  byte    // OpGetBufferSubData contents
	qAvail   uint32  // OpQueryResult availability
	qValue   uint32  // OpQueryResult value
	fence    uint32  // OpFenceStatus
	results  []uint32
	mu       sync.Mutex
}

func newFakeConn() *fakeConn {
	f := &fakeConn{upSize: 32 << 20, qAvail: 1, qValue: 1, fence: 1}
	f.shm = make([]byte, f.upSize+(80<<20))
	return f
}

func (f *fakeConn) Enc() *proto.Encoder { return &f.enc }

func (f *fakeConn) Upload(n int) (proto.Ref, []byte, error) {
	if f.lost {
		return proto.Ref{}, nil, errors.New("lost")
	}
	if n > f.upSize {
		return proto.Ref{}, nil, errors.New("upload larger than the ring")
	}
	if f.upOff+n > f.upSize {
		f.Flush()
		f.upOff = 0
	}
	r := proto.Ref{Off: uint32(f.upOff), Len: uint32(n)}
	f.upOff += n
	return r, f.shm[r.Off : r.Off+r.Len], nil
}

func (f *fakeConn) Download(n int) (proto.Ref, error) {
	if f.lost {
		return proto.Ref{}, errors.New("lost")
	}
	if f.upSize+f.dlOff+n > len(f.shm) {
		return proto.Ref{}, errors.New("download too large")
	}
	r := proto.Ref{Off: uint32(f.upSize + f.dlOff), Len: uint32(n)}
	f.dlOff += n
	return r, nil
}

// refArg returns the index of the Ref offset argument of upload ops.
func refArg(op proto.Op) int {
	switch op {
	case proto.OpBufferData:
		return 3
	case proto.OpBufferSubData:
		return 2
	case proto.OpTexImage2D:
		return 7
	case proto.OpTexImage3D:
		return 8
	case proto.OpTexSubImage2D:
		return 8
	case proto.OpTexSubImage3D:
		return 10
	case proto.OpUniformRef:
		return 2
	}
	return -1
}

func (f *fakeConn) Flush() error {
	if f.lost {
		return errors.New("lost")
	}
	var d proto.Decoder
	b := f.enc.AppendBytes(nil)
	f.enc.Reset()
	for len(b) > 0 {
		n := min(len(b), proto.MaxMessage)
		// split on a command boundary
		if n < len(b) {
			n = 0
			for i := 0; i < len(b); {
				h := binary.LittleEndian.Uint32(b[i:])
				sz := 4 * (1 + int(h&0xFFFF))
				if i+sz > proto.MaxMessage {
					break
				}
				i += sz
				n = i
			}
		}
		if err := d.Reset(b[:n]); err != nil {
			panic(err)
		}
		for {
			op, args, ok, err := d.Next()
			if err != nil {
				panic(err)
			}
			if !ok {
				break
			}
			f.exec(op, append([]uint32(nil), args...))
		}
		b = b[n:]
	}
	return nil
}

func (f *fakeConn) exec(op proto.Op, args []uint32) {
	cmd := fakeCmd{op: op, args: args}
	if i := refArg(op); i >= 0 && i+1 < len(args) {
		off, n := args[i], args[i+1]
		cmd.data = append([]byte(nil), f.shm[off:off+n]...)
	}
	switch op {
	case proto.OpPresent:
		dst := f.shm[args[0] : args[0]+args[1]]
		for i := 0; i+4 <= len(dst); i += 4 {
			copy(dst[i:], f.pixel[:])
		}
	case proto.OpReadPixels:
		dst := f.shm[args[6] : args[6]+args[7]]
		if args[4] == RGBA && args[5] == UNSIGNED_BYTE {
			for i := 0; i+4 <= len(dst); i += 4 {
				copy(dst[i:], f.pixel[:])
			}
		}
	case proto.OpGetBufferSubData:
		dst := f.shm[args[2] : args[2]+args[3]]
		for i := range dst {
			dst[i] = f.bufByte
		}
	case proto.OpQueryResult:
		f.results = append(f.results, f.qAvail, f.qValue)
	case proto.OpFenceStatus:
		f.results = append(f.results, f.fence)
	}
	f.cmds = append(f.cmds, cmd)
}

func (f *fakeConn) Sync(timeout time.Duration) (*proto.Reply, error) {
	if f.lost {
		return nil, errors.New("lost")
	}
	if f.failSync {
		f.lost = true
		return nil, errors.New("helper hung")
	}
	f.Flush()
	f.syncs++
	r := &proto.Reply{Status: f.status, Results: f.results}
	f.results = nil
	f.dlOff = 0
	return r, nil
}

func (f *fakeConn) Downloaded(r proto.Ref) []byte { return f.shm[r.Off : r.Off+r.Len] }
func (f *fakeConn) Lost() bool                    { return f.lost }
func (f *fakeConn) LossCause() (string, bool) {
	if f.lost {
		return "helper crashed", false
	}
	return "", false
}
func (f *fakeConn) SetOnLost(fn func()) { f.mu.Lock(); f.onLost = fn; f.mu.Unlock() }
func (f *fakeConn) Close()              { f.closed = true; f.lost = true }

// ops returns the recorded commands (after flushing) and resets the log.
func (f *fakeConn) take() []fakeCmd {
	f.Flush()
	c := f.cmds
	f.cmds = nil
	return c
}

func count(cmds []fakeCmd, op proto.Op) int {
	n := 0
	for _, c := range cmds {
		if c.op == op {
			n++
		}
	}
	return n
}

func find(cmds []fakeCmd, op proto.Op) *fakeCmd {
	for i := range cmds {
		if cmds[i].op == op {
			return &cmds[i]
		}
	}
	return nil
}

// fakeEmit stands in for webgl/glslgen: the GLSL text is a placeholder,
// the interface (uniform vec4s, sampler slots, blocks, varyings) is real.
func fakeEmit(l *glsl.Linked) (*gpuShader, error) {
	sh := &gpuShader{VS: "#version 300 es\nvoid main(){}\n", FS: "#version 300 es\nvoid main(){}\n",
		UniformVec4: (l.UniformWords + 3) / 4, Blocks: len(l.Blocks)}
	seen := map[int]bool{}
	for _, p := range []*sir.Program{l.VS, l.FS} {
		for _, s := range p.Samplers {
			if !seen[s.Word] {
				seen[s.Word] = true
				sh.Samplers = append(sh.Samplers, gpuSamplerSlot{Word: s.Word, Type: s.Type})
			}
		}
	}
	for _, v := range l.TF {
		sh.TFVaryings = append(sh.TFVaryings, v.Name)
	}
	return sh, nil
}

func withEmitter(t *testing.T) {
	t.Helper()
	old := gpuEmit
	gpuEmit = fakeEmit
	t.Cleanup(func() { gpuEmit = old })
}

func newGPUCtx(t *testing.T, v Version, a ContextAttributes, f *fakeConn) *Context {
	t.Helper()
	c, err := New(Options{Version: v, Attributes: a, Width: 8, Height: 8, Workers: 1, GPU: f})
	if err != nil {
		t.Fatal(err)
	}
	if !c.UsesGPU() {
		t.Fatal("context is not in GPU mode")
	}
	return c
}

const gpuVS = `attribute vec2 p; uniform vec4 u; varying vec4 v; void main() { v = u; gl_Position = vec4(p, 0.0, 1.0); }`
const gpuFS = `precision mediump float; varying vec4 v; uniform sampler2D s; void main() { gl_FragColor = v + texture2D(s, vec2(0.5)); }`

// setupDraw creates a program, a vertex buffer and attribute 0.
func setupDraw(t *testing.T, c *Context) *Program {
	t.Helper()
	p := mustProgram(t, c, gpuVS, gpuFS)
	c.UseProgram(p)
	b := c.CreateBuffer()
	c.BindBuffer(ARRAY_BUFFER, b)
	c.BufferData(ARRAY_BUFFER, f32View(-1, -1, 3, -1, -1, 3), STATIC_DRAW, 0, 0)
	loc := uint32(c.GetAttribLocation(p, "p"))
	c.EnableVertexAttribArray(loc)
	c.VertexAttribPointer(loc, 2, FLOAT, false, 0, 0)
	return p
}

// ---------------------------------------------------------------------------

func TestGPUCreation(t *testing.T) {
	withEmitter(t)
	a := DefaultAttributes()
	a.FailIfMajorPerformanceCaveat = true
	// software: the caveat fails
	if _, err := New(Options{Attributes: a}); err != ErrPerformanceCaveat {
		t.Fatalf("software caveat: %v", err)
	}
	// GPU: it succeeds
	f := newFakeConn()
	c := newGPUCtx(t, WebGL2, a, f)
	if find(f.take(), proto.OpResize) == nil {
		t.Error("no OpResize at creation")
	}
	c.Release()
	if !f.closed {
		t.Error("Release did not close the connection")
	}
	// a helper failing at once: software, silently (and the caveat fails)
	f = newFakeConn()
	f.failSync = true
	if _, err := New(Options{Attributes: a, GPU: f}); err != ErrPerformanceCaveat || !f.closed {
		t.Fatalf("failing helper with caveat: %v closed=%v", err, f.closed)
	}
	f = newFakeConn()
	f.failSync = true
	c, err := New(Options{Attributes: DefaultAttributes(), GPU: f, Width: 4, Height: 4})
	if err != nil || c.UsesGPU() || !f.closed {
		t.Fatalf("failing helper: err %v gpu %v closed %v", err, c.UsesGPU(), f.closed)
	}
	// no emitter: software
	gpuEmit = nil
	f = newFakeConn()
	c, err = New(Options{GPU: f})
	if err != nil || c.UsesGPU() || !f.closed {
		t.Fatalf("no emitter: err %v gpu %v closed %v", err, c.UsesGPU(), f.closed)
	}
	// a disabled page closes the connection
	gpuEmit = fakeEmit
	pg := NewPage(0)
	pg.Disabled = true
	f = newFakeConn()
	if _, err := New(Options{GPU: f, Page: pg}); err != ErrDisabled || !f.closed {
		t.Fatalf("disabled page: %v closed=%v", err, f.closed)
	}
}

func TestGPURedundantStateNotResent(t *testing.T) {
	withEmitter(t)
	f := newFakeConn()
	c := newGPUCtx(t, WebGL1, DefaultAttributes(), f)
	setupDraw(t, c)
	c.Enable(BLEND)
	c.BlendFunc(SRC_ALPHA, ONE_MINUS_SRC_ALPHA)
	c.DrawArrays(TRIANGLES, 0, 3)
	expectErr(t, c, NO_ERROR, "draw")
	first := f.take()
	if count(first, proto.OpDrawArrays) != 1 || find(first, proto.OpProgram) == nil {
		t.Fatalf("first draw: %d draws", count(first, proto.OpDrawArrays))
	}
	// the same state again: only the draw
	c.Enable(BLEND)
	c.DrawArrays(TRIANGLES, 0, 3)
	second := f.take()
	if len(second) != 1 || second[0].op != proto.OpDrawArrays {
		ops := []string{}
		for _, x := range second {
			ops = append(ops, x.op.String())
		}
		t.Fatalf("second draw sent %v", ops)
	}
	// one state change: one command plus the draw
	c.Disable(BLEND)
	c.DrawArrays(TRIANGLES, 0, 3)
	third := f.take()
	if len(third) != 2 || third[0].op != proto.OpDisable || third[0].args[0] != BLEND {
		t.Fatalf("third draw: %v", third)
	}
	if c.Charged() == 0 {
		t.Error("nothing charged")
	}
}

func TestGPUUniformUploadOnlyWhenDirty(t *testing.T) {
	withEmitter(t)
	f := newFakeConn()
	c := newGPUCtx(t, WebGL1, DefaultAttributes(), f)
	p := setupDraw(t, c)
	u := c.GetUniformLocation(p, "u")
	c.Uniformf(u, 4, []float32{1, 2, 3, 4}, true)
	c.DrawArrays(TRIANGLES, 0, 3)
	cmds := f.take()
	uw := find(cmds, proto.OpUniformWords)
	if uw == nil {
		t.Fatal("no uniform upload on the first draw")
	}
	c.DrawArrays(TRIANGLES, 0, 3)
	if n := count(f.take(), proto.OpUniformWords); n != 0 {
		t.Fatalf("unchanged uniforms re-sent (%d)", n)
	}
	c.Uniformf(u, 4, []float32{5, 2, 3, 4}, true)
	c.DrawArrays(TRIANGLES, 0, 3)
	uw = find(f.take(), proto.OpUniformWords)
	if uw == nil {
		t.Fatal("changed uniform not sent")
	}
	if uw.args[1] != 1 || len(uw.args) != 6 {
		t.Fatalf("uniform upload %v: want one vec4", uw.args)
	}
	found := false
	for _, w := range uw.args[2:] {
		if math.Float32frombits(w) == 5 {
			found = true
		}
	}
	if !found {
		t.Fatalf("uniform upload %v lacks the new value", uw.args)
	}
}

func TestGPUSamplerUnitRemap(t *testing.T) {
	withEmitter(t)
	f := newFakeConn()
	c := newGPUCtx(t, WebGL1, DefaultAttributes(), f)
	p := setupDraw(t, c)
	tx := c.CreateTexture()
	c.ActiveTexture(TEXTURE0 + 5)
	c.BindTexture(TEXTURE_2D, tx)
	c.TexImage2D(TEXTURE_2D, 0, RGBA, 1, 1, 0, RGBA, UNSIGNED_BYTE, &View{Bytes: []byte{1, 2, 3, 4}, Type: ViewUint8}, 0)
	c.TexParameteri(TEXTURE_2D, TEXTURE_MIN_FILTER, LINEAR)
	c.Uniformi(c.GetUniformLocation(p, "s"), 1, []int32{5}, false)
	up := f.take()
	if s := find(up, proto.OpTexSubImage2D); s == nil || string(s.data) != "\x01\x02\x03\x04" {
		t.Fatalf("texture data not uploaded: %+v", s)
	}
	name := tx.object.gpu.name
	c.DrawArrays(TRIANGLES, 0, 3)
	cmds := f.take()
	// page unit 5 -> GL unit 0 (sampler slot 0)
	bound := false
	unit := -1
	for _, x := range cmds {
		if x.op == proto.OpActiveTexture {
			unit = int(x.args[0])
		}
		if x.op == proto.OpBindTexture && x.args[1] == name && unit == 0 {
			bound = true
		}
	}
	if !bound {
		t.Fatalf("texture not bound on GL unit 0: %v", cmds)
	}
	minF := false
	for _, x := range cmds {
		if x.op == proto.OpTexParameteri && x.args[1] == TEXTURE_MIN_FILTER && x.args[2] == LINEAR {
			minF = true
		}
	}
	if !minF {
		t.Error("texture parameter not sent")
	}
	// an incomplete texture (NPOT with REPEAT in WebGL 1) binds name 0
	c.TexImage2D(TEXTURE_2D, 0, RGBA, 3, 1, 0, RGBA, UNSIGNED_BYTE, nil, 0)
	f.take()
	c.DrawArrays(TRIANGLES, 0, 3)
	zero := false
	for _, x := range f.take() {
		if x.op == proto.OpBindTexture && x.args[1] == 0 {
			zero = true
		}
	}
	if !zero {
		t.Error("incomplete texture still bound")
	}
}

func TestGPULuminanceSwizzle(t *testing.T) {
	withEmitter(t)
	f := newFakeConn()
	c := newGPUCtx(t, WebGL1, DefaultAttributes(), f)
	p := setupDraw(t, c)
	tx := c.CreateTexture()
	c.BindTexture(TEXTURE_2D, tx)
	c.TexImage2D(TEXTURE_2D, 0, LUMINANCE, 1, 1, 0, LUMINANCE, UNSIGNED_BYTE, &View{Bytes: []byte{7}, Type: ViewUint8}, 0)
	c.TexParameteri(TEXTURE_2D, TEXTURE_MIN_FILTER, NEAREST)
	c.Uniformi(c.GetUniformLocation(p, "s"), 1, []int32{0}, false)
	cmds := f.take()
	ti := find(cmds, proto.OpTexImage2D)
	if ti == nil || ti.args[2] != R8 || ti.args[5] != RED {
		t.Fatalf("luminance not stored as R8: %+v", ti)
	}
	c.DrawArrays(TRIANGLES, 0, 3)
	sw := 0
	for _, x := range f.take() {
		if x.op == proto.OpTexParameteri && x.args[1] >= glSwizzleR && x.args[1] <= glSwizzleA {
			sw++
		}
	}
	if sw != 3 { // R, G, B (alpha already ALPHA -> ONE differs too)
		if sw != 4 {
			t.Fatalf("swizzle commands %d", sw)
		}
	}
}

func TestGPUChunkedUploadAndBudget(t *testing.T) {
	withEmitter(t)
	f := newFakeConn()
	c := newGPUCtx(t, WebGL2, DefaultAttributes(), f)
	before := c.Charged()
	b := c.CreateBuffer()
	c.BindBuffer(ARRAY_BUFFER, b)
	size := 20 << 20
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i)
	}
	c.BufferData(ARRAY_BUFFER, &View{Bytes: data, Type: ViewUint8}, STATIC_DRAW, 0, 0)
	expectErr(t, c, NO_ERROR, "bufferData")
	cmds := f.take()
	bd := find(cmds, proto.OpBufferData)
	if bd == nil || bd.args[1] != uint32(size) || len(bd.data) != gpuChunk {
		t.Fatalf("bufferData: %+v", bd)
	}
	got := append([]byte(nil), bd.data...)
	for _, x := range cmds {
		if x.op == proto.OpBufferSubData {
			if int(x.args[1]) != len(got) {
				t.Fatalf("chunk at %d, want %d", x.args[1], len(got))
			}
			got = append(got, x.data...)
		}
	}
	if len(got) != size {
		t.Fatalf("uploaded %d bytes, want %d", len(got), size)
	}
	for i := range got {
		if got[i] != byte(i) {
			t.Fatalf("byte %d differs", i)
		}
	}
	if d := c.Charged() - before; d != 2*int64(size) {
		t.Fatalf("charged %d, want CPU + GPU %d", d, 2*size)
	}
	c.DeleteBuffer(b)
	if c.Charged() != before {
		t.Fatalf("delete left %d charged", c.Charged()-before)
	}
	if find(f.take(), proto.OpDelete) == nil {
		t.Error("no OpDelete")
	}
	// the GPU copy counts against the budget: a buffer that fits in
	// software fails in GPU mode
	pg := NewPage(0)
	f2 := newFakeConn()
	c2, err := New(Options{Version: WebGL2, Width: 1, Height: 1, Page: pg, ContextBudget: 64 << 20, GPU: f2})
	if err != nil || !c2.UsesGPU() {
		t.Fatal(err)
	}
	b2 := c2.CreateBuffer()
	c2.BindBuffer(ARRAY_BUFFER, b2)
	c2.BufferDataSize(ARRAY_BUFFER, 40<<20, STATIC_DRAW)
	expectErr(t, c2, OUT_OF_MEMORY, "over budget")
	if b2.Size() != 0 {
		t.Errorf("buffer kept %d bytes after OUT_OF_MEMORY", b2.Size())
	}
}

func TestGPUTexChunkedUpload(t *testing.T) {
	withEmitter(t)
	f := newFakeConn()
	c := newGPUCtx(t, WebGL2, DefaultAttributes(), f)
	tx := c.CreateTexture()
	c.BindTexture(TEXTURE_2D, tx)
	w, h := 2048, 2048 // 16 MiB RGBA8
	data := make([]byte, w*h*4)
	for i := range data {
		data[i] = byte(i * 7)
	}
	c.TexImage2D(TEXTURE_2D, 0, RGBA8, int32(w), int32(h), 0, RGBA, UNSIGNED_BYTE, &View{Bytes: data, Type: ViewUint8}, 0)
	expectErr(t, c, NO_ERROR, "texImage2D")
	var got []byte
	n := 0
	for _, x := range f.take() {
		if x.op == proto.OpTexSubImage2D {
			n++
			got = append(got, x.data...)
		}
	}
	if n < 2 || len(got) != len(data) {
		t.Fatalf("%d strips, %d bytes", n, len(got))
	}
	for i := range got {
		if got[i] != data[i] {
			t.Fatalf("byte %d differs", i)
		}
	}
}

func TestGPULossOnSyncErrorRestoresInSoftware(t *testing.T) {
	withEmitter(t)
	f := newFakeConn()
	pg := NewPage(0)
	c, err := New(Options{Version: WebGL1, Attributes: DefaultAttributes(), Width: 4, Height: 4, Page: pg, GPU: f})
	if err != nil || !c.UsesGPU() {
		t.Fatal(err)
	}
	var lost []LossReason
	c.OnLost = func(r LossReason) { lost = append(lost, r) }
	tasks := 0
	c.OnTaskWork = func() { tasks++ }
	c.ClearColor(1, 0, 0, 1)
	c.Clear(COLOR_BUFFER_BIT)
	f.failSync = true
	px := readPixel(t, c, 0, 0) // the sync fails: the pixel is untouched
	if px != [4]byte{} || c.IsContextLost() {
		t.Fatalf("pixel %v lost %v", px, c.IsContextLost())
	}
	if tasks == 0 {
		t.Fatal("no task boundary requested")
	}
	c.TaskBoundary()
	if !c.IsContextLost() || c.LossReason() != LossGPU || len(lost) != 1 || lost[0] != LossGPU {
		t.Fatalf("lost %v reason %v callbacks %v", c.IsContextLost(), c.LossReason(), lost)
	}
	if !f.closed || c.UsesGPU() {
		t.Fatal("connection not closed")
	}
	if !c.CanRestore() || !c.RestoreContext() {
		t.Fatal("GPU loss not restorable")
	}
	// restored in software
	c.ClearColor(0, 1, 0, 1)
	c.Clear(COLOR_BUFFER_BIT)
	if px := readPixel(t, c, 0, 0); px != [4]byte{0, 255, 0, 255} {
		t.Fatalf("software after restore: %v", px)
	}
	// GPU losses count toward the abuse policy (3 in 2 min block)
	for i := 0; i < 2; i++ {
		f := newFakeConn()
		c, err := New(Options{Page: pg, GPU: f, Width: 1, Height: 1})
		if err != nil {
			t.Fatal(err)
		}
		f.failSync = true
		c.Finish()
		c.TaskBoundary()
		if c.LossReason() != LossGPU {
			t.Fatalf("loss %v", c.LossReason())
		}
	}
	if !pg.Blocked() {
		t.Fatal("three GPU losses did not block creation")
	}
	// failIfMajorPerformanceCaveat contexts are not restored in software
	pg2 := NewPage(0)
	a := DefaultAttributes()
	a.FailIfMajorPerformanceCaveat = true
	f = newFakeConn()
	c, err = New(Options{Attributes: a, Page: pg2, GPU: f, Width: 1, Height: 1})
	if err != nil {
		t.Fatal(err)
	}
	f.status = proto.StatusGLError
	c.Finish()
	c.TaskBoundary()
	if c.LossReason() != LossGPU || c.CanRestore() {
		t.Fatalf("caveat context: reason %v restorable %v", c.LossReason(), c.CanRestore())
	}
}

func TestGPUAsyncLoss(t *testing.T) {
	withEmitter(t)
	f := newFakeConn()
	c := newGPUCtx(t, WebGL1, DefaultAttributes(), f)
	woke := make(chan struct{}, 4)
	c.OnTaskWork = func() { woke <- struct{}{} }
	c.Clear(COLOR_BUFFER_BIT) // captures the wake-up function
	<-woke                    // the flush task
	f.mu.Lock()
	fn := f.onLost
	f.mu.Unlock()
	f.lost = true
	go fn()
	select {
	case <-woke:
	case <-time.After(5 * time.Second):
		t.Fatal("asynchronous loss did not request a task")
	}
	c.TaskBoundary()
	if c.LossReason() != LossGPU {
		t.Fatalf("reason %v", c.LossReason())
	}
}

func TestGPUPresent(t *testing.T) {
	withEmitter(t)
	f := newFakeConn()
	a := DefaultAttributes()
	c := newGPUCtx(t, WebGL1, a, f)
	f.pixel = [4]byte{200, 100, 50, 128} // premultiplied would cap at 128
	c.Clear(COLOR_BUFFER_BIT)
	img := c.Present()
	if img == nil || img.Pix[0] != 128 || img.Pix[1] != 100 || img.Pix[3] != 128 {
		t.Fatalf("presented %v", img.Pix[:4])
	}
	cmds := f.take()
	pr := find(cmds, proto.OpPresent)
	if pr == nil || pr.args[2] != 0 {
		t.Fatalf("present command %+v", pr)
	}
	// without preserveDrawingBuffer the buffer reads as cleared
	if s := c.Snapshot(); s.Pix[0] != 0 || s.Pix[3] != 0 {
		t.Fatalf("snapshot after present: %v", s.Pix[:4])
	}
	// not dirty: no new presentation
	c.Present()
	if find(f.take(), proto.OpPresent) != nil {
		t.Error("presented again without drawing")
	}
	// drawn: the snapshot reads the GPU buffer, preserving it
	c.Clear(COLOR_BUFFER_BIT)
	s := c.Snapshot()
	if pr := find(f.take(), proto.OpPresent); pr == nil || pr.args[2] != uint32(proto.PresentPreserve) || s.Pix[0] != 128 {
		t.Fatalf("snapshot read %+v %v", pr, s.Pix[:4])
	}
	// transfer clears even with preserveDrawingBuffer
	a.PreserveDrawingBuffer = true
	f2 := newFakeConn()
	c2 := newGPUCtx(t, WebGL1, a, f2)
	c2.Clear(COLOR_BUFFER_BIT)
	c2.Transfer()
	cmds = f2.take()
	if pr := find(cmds, proto.OpPresent); pr == nil || pr.args[2] != uint32(proto.PresentPreserve) {
		t.Fatalf("transfer present %+v", pr)
	}
	clears := 0
	for _, x := range cmds {
		if x.op == proto.OpClear && x.args[0] == COLOR_BUFFER_BIT|DEPTH_BUFFER_BIT|STENCIL_BUFFER_BIT {
			clears++
		}
	}
	if clears != 1 {
		t.Fatalf("transfer clears %d", clears)
	}
}

func TestGPUReadPixelsClippedAndPacked(t *testing.T) {
	withEmitter(t)
	f := newFakeConn()
	c := newGPUCtx(t, WebGL2, DefaultAttributes(), f)
	f.pixel = [4]byte{9, 8, 7, 6}
	c.PixelStorei(PACK_ALIGNMENT, 8)
	// 3x2 at (-1, 7) on an 8x8 buffer: only (0..1, 7) is inside
	out := make([]byte, 64)
	for i := range out {
		out[i] = 0xEE
	}
	c.ReadPixels(-1, 7, 3, 2, RGBA, UNSIGNED_BYTE, &View{Bytes: out, Type: ViewUint8}, 0)
	expectErr(t, c, NO_ERROR, "readPixels")
	// row stride 12, aligned to 8: 16
	want := []byte{0xEE, 0xEE, 0xEE, 0xEE, 9, 8, 7, 6, 9, 8, 7, 6}
	for i, b := range want {
		if out[i] != b {
			t.Fatalf("row 0: %v", out[:16])
		}
	}
	for i := 16; i < 28; i++ {
		if out[i] != 0xEE {
			t.Fatalf("row 1 (outside) written: %v", out[16:28])
		}
	}
	rp := find(f.take(), proto.OpReadPixels)
	if rp == nil || rp.args[0] != 0 || rp.args[1] != 7 || rp.args[2] != 2 || rp.args[3] != 1 {
		t.Fatalf("read command %+v", rp)
	}
}

func TestGPUOcclusionQueryAndFence(t *testing.T) {
	withEmitter(t)
	f := newFakeConn()
	c := newGPUCtx(t, WebGL2, DefaultAttributes(), f)
	tasks := 0
	c.OnTaskWork = func() { tasks++ }
	q := c.CreateQuery()
	c.BeginQuery(ANY_SAMPLES_PASSED, q)
	c.EndQuery(ANY_SAMPLES_PASSED)
	s := c.FenceSync(SYNC_GPU_COMMANDS_COMPLETE, 0)
	f.qAvail, f.fence = 0, 0
	c.TaskBoundary()
	if c.GetQueryParameter(q, QUERY_RESULT_AVAILABLE) != false || c.GetSyncParameter(s, SYNC_STATUS) != uint32(UNSIGNALED) {
		t.Fatal("unfinished GPU results visible")
	}
	f.qAvail, f.qValue, f.fence = 1, 37, 1
	c.TaskBoundary()
	if c.GetQueryParameter(q, QUERY_RESULT_AVAILABLE) != true || c.GetQueryParameter(q, QUERY_RESULT) != uint32(1) {
		t.Fatalf("query result %v", c.GetQueryParameter(q, QUERY_RESULT))
	}
	if c.GetSyncParameter(s, SYNC_STATUS) != uint32(SIGNALED) {
		t.Fatal("fence not signaled")
	}
	if c.IsContextLost() {
		t.Fatal(c.LossDetail())
	}
}

func TestGPUTransformFeedbackMarksBuffer(t *testing.T) {
	withEmitter(t)
	f := newFakeConn()
	c := newGPUCtx(t, WebGL2, DefaultAttributes(), f)
	vs := "#version 300 es\nin vec2 p; out vec4 o; void main() { o = vec4(p, 1.0, 1.0); gl_Position = vec4(p, 0.0, 1.0); }"
	fs := "#version 300 es\nprecision mediump float; out vec4 c; void main() { c = vec4(1.0); }"
	v := c.CreateShader(VERTEX_SHADER)
	c.ShaderSource(v, vs)
	c.CompileShader(v)
	fr := c.CreateShader(FRAGMENT_SHADER)
	c.ShaderSource(fr, fs)
	c.CompileShader(fr)
	p := c.CreateProgram()
	c.AttachShader(p, v)
	c.AttachShader(p, fr)
	c.TransformFeedbackVaryings(p, []string{"o"}, INTERLEAVED_ATTRIBS)
	c.LinkProgram(p)
	if ok, _ := c.GetProgramParameter(p, LINK_STATUS).(bool); !ok {
		log, _ := c.GetProgramInfoLog(p)
		t.Fatal(log)
	}
	c.UseProgram(p)
	vb := c.CreateBuffer()
	c.BindBuffer(ARRAY_BUFFER, vb)
	c.BufferData(ARRAY_BUFFER, f32View(0, 0, 1, 0, 0, 1), STATIC_DRAW, 0, 0)
	c.EnableVertexAttribArray(0)
	c.VertexAttribPointer(0, 2, FLOAT, false, 0, 0)
	ob := c.CreateBuffer()
	c.BindBufferBase(TRANSFORM_FEEDBACK_BUFFER, 0, ob)
	c.BufferDataSize(TRANSFORM_FEEDBACK_BUFFER, 48, STATIC_READ)
	c.BindBuffer(TRANSFORM_FEEDBACK_BUFFER, nil)
	c.BeginTransformFeedback(TRIANGLES)
	c.DrawArrays(TRIANGLES, 0, 3)
	c.EndTransformFeedback()
	expectErr(t, c, NO_ERROR, "transform feedback")
	cmds := f.take()
	if find(cmds, proto.OpBeginTransformFeedback) == nil || find(cmds, proto.OpEndTransformFeedback) == nil {
		t.Fatal("no begin/end")
	}
	boundBeforeBegin := false
	for _, x := range cmds {
		if x.op == proto.OpBindBufferBase && x.args[0] == TRANSFORM_FEEDBACK_BUFFER && x.args[2] == ob.object.gpu.name {
			boundBeforeBegin = true
		}
		if x.op == proto.OpBeginTransformFeedback {
			break
		}
	}
	if !boundBeforeBegin {
		t.Fatal("capture buffer not bound before BeginTransformFeedback")
	}
	if !ob.object.gpu.dirty {
		t.Fatal("captured buffer not marked GPU-newer")
	}
	f.bufByte = 0xAB
	c.BindBuffer(COPY_READ_BUFFER, c.st.tfGeneric)
	c.BindBufferBase(TRANSFORM_FEEDBACK_BUFFER, 0, nil)
	c.BindBuffer(COPY_READ_BUFFER, ob)
	out := make([]byte, 48)
	c.GetBufferSubData(COPY_READ_BUFFER, 0, &View{Bytes: out, Type: ViewUint8}, 0, 0)
	expectErr(t, c, NO_ERROR, "getBufferSubData")
	if out[0] != 0xAB || out[47] != 0xAB {
		t.Fatalf("readback %v", out[:4])
	}
}

// TestGPURealTranslator links programs through webgl/glslgen.
func TestGPURealTranslator(t *testing.T) {
	if !GPUSupported() {
		t.Skip("no translator")
	}
	f := newFakeConn()
	c := newGPUCtx(t, WebGL1, DefaultAttributes(), f)
	setupDraw(t, c)
	c.DrawArrays(TRIANGLES, 0, 3)
	expectErr(t, c, NO_ERROR, "draw")
	cmds := f.take()
	pr := find(cmds, proto.OpProgram)
	if pr == nil || count(cmds, proto.OpDrawArrays) != 1 || pr.args[8] != 1 {
		t.Fatalf("program %+v", pr)
	}
	c.TaskBoundary()
	if c.IsContextLost() {
		t.Fatal(c.LossDetail())
	}
}

func TestGPUSoftwareUnchanged(t *testing.T) {
	// no GPU option: the mirror never exists
	c := newTestCtx(t, WebGL2, 4, 4)
	if c.gpu != nil || c.UsesGPU() {
		t.Fatal("software context in GPU mode")
	}
	c.ClearColor(0, 0, 1, 1)
	c.Clear(COLOR_BUFFER_BIT)
	if px := readPixel(t, c, 1, 1); px != [4]byte{0, 0, 255, 255} {
		t.Fatalf("software clear %v", px)
	}
}

func TestGPUClearNotRedundant(t *testing.T) {
	withEmitter(t)
	f := newFakeConn()
	c := newGPUCtx(t, WebGL1, DefaultAttributes(), f)
	c.ClearColor(1, 0, 0, 1)
	c.Clear(COLOR_BUFFER_BIT)
	f.take()
	c.Clear(COLOR_BUFFER_BIT)
	if cmds := f.take(); len(cmds) != 1 || cmds[0].op != proto.OpClear {
		t.Fatalf("second clear sent %d commands", len(cmds))
	}
}

func TestClipBlitAxis(t *testing.T) {
	for s0 := int32(-6); s0 <= 12; s0 += 3 {
		for s1 := int32(-6); s1 <= 12; s1 += 2 {
			for d0 := int32(-3); d0 <= 9; d0 += 4 {
				for d1 := int32(-3); d1 <= 20; d1 += 5 {
					if s0 == s1 || d0 == d1 {
						continue
					}
					const n = 8
					sc := (float64(s1) - float64(s0)) / (float64(d1) - float64(d0))
					var first, last int32
					found := false
					for x := min(d0, d1); x < max(d0, d1); x++ {
						c := float64(s0) + (float64(x)+0.5-float64(d0))*sc
						if c >= 0 && c < n {
							if !found {
								first, found = x, true
							}
							last = x
						}
					}
					_, _, nd0, nd1, ok := clipBlitAxis(s0, s1, d0, d1, n)
					if ok != found {
						t.Fatalf("%d %d %d %d: ok %v, want %v", s0, s1, d0, d1, ok, found)
					}
					if ok && (min(nd0, nd1) != first || max(nd0, nd1) != last+1 || (nd0 < nd1) != (d0 < d1)) {
						if s0 >= 0 && s1 >= 0 && s0 <= n && s1 <= n {
							continue // in bounds: unchanged
						}
						t.Errorf("%d %d %d %d: dest [%d %d), want [%d %d)", s0, s1, d0, d1, nd0, nd1, first, last+1)
					}
				}
			}
		}
	}
}
