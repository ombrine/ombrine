package gles

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
	"unsafe"

	"browser/platform/gpu/proto"
)

// The executor: decodes command messages and runs them as GL ES 3.0 calls
// on per-context driver objects. It is OS-independent (the GL table is an
// interface) so that tests can fuzz it with a fake GL.

const (
	zeroCap        = 4 << 20 // bytes of the shared zero buffer used for zero-filled storage
	maxBufferBytes = 1 << 30 // defensive bound on one buffer's size
	maxTexBytes    = 1 << 31 // defensive bound on one texture image (all levels for storage)
	maxTexLevels   = 15
	maxUnitsCap    = 256 // texture units tracked per context
	maxAttribsCap  = 64  // vertex attributes tracked per VAO
	maxBindingsCap = 128 // indexed buffer bindings
	maxSamplerSlot = 64  // _s0.._s63
	maxBlockSlot   = 64  // _B0.._B63
	maxTFVaryings  = 64
	maxTFText      = 16 << 10
	maxInfoLog     = 4096
	maxActiveUnif  = 4096
	denseNames     = 1 << 16 // browser names below this live in a slice, others in a map
	nCaps          = 11
)

// errReset is returned by Serve after a GPU reset was reported (the
// process normally exits first).
var errReset = errors.New("gles: GPU reset")

type status struct {
	st    proto.Status
	op    proto.Op
	glErr uint32
}

func (s *status) set(st proto.Status, op proto.Op, glErr uint32) {
	if s.st == proto.StatusOK {
		*s = status{st, op, glErr}
	}
}

// limits are the driver limits the executor needs (from the probe context).
type limits struct {
	maxTex, max3D, maxLayers, maxCube, maxRB int
	maxSamples, maxAttribs, maxUnits         int
	maxUBOBindings, maxTFSeparate            int
	maxDrawBuffers                           int
}

func (l *limits) clamp() {
	cl := func(v *int, def, hi int) {
		if *v <= 0 {
			*v = def
		}
		if *v > hi {
			*v = hi
		}
	}
	cl(&l.maxTex, 2048, proto.MaxDim)
	cl(&l.max3D, 256, proto.MaxDim)
	cl(&l.maxLayers, 256, proto.MaxDim)
	cl(&l.maxCube, 2048, proto.MaxDim)
	cl(&l.maxRB, 2048, proto.MaxDim)
	cl(&l.maxSamples, 4, 64)
	cl(&l.maxAttribs, 16, maxAttribsCap)
	cl(&l.maxUnits, 32, maxUnitsCap)
	cl(&l.maxUBOBindings, 24, maxBindingsCap)
	cl(&l.maxTFSeparate, 4, maxBindingsCap)
	cl(&l.maxDrawBuffers, 4, 16)
}

// scratch holds every buffer whose address is passed to GL: it is heap
// allocated once, so pointers stay valid during the calls and nothing is
// allocated per command.
type scratch struct {
	u32   [64]uint32
	ptrs  [maxTFVaryings + 2]uintptr
	lens  [maxTFVaryings + 2]int32
	text  [256]byte // C strings: uniform/block names
	tf    [maxTFText + maxTFVaryings]byte
	log   [maxInfoLog]byte
	zero4 [4]uint32
	one4  [4]uint32 // float 1.0 bits
}

// executor runs commands. One per Serve.
type executor struct {
	g        glAPI
	shm      []byte
	shmBase  uintptr
	up, down uint32
	lim      limits
	testMode bool
	probe    func() []uint32
	send     func([]byte) error
	exit     func(code int)
	logw     io.Writer

	ctxs    map[uint32]*glctx
	cur     *glctx
	current uintptr  // EGL context current on the thread
	gst     status   // failures outside any context
	gres    []uint32 // results outside any context

	zero    []byte
	zeroPtr uintptr
	s       *scratch
	dec     proto.Decoder
	replyB  []byte
	t0      time.Time
	sendErr error
	args    []uint32 // the command being executed (its words alias the decoder)
}

func newExecutor(g glAPI, shm []byte, up, down uint32, lim limits) *executor {
	lim.clamp()
	e := &executor{
		g: g, shm: shm, up: up, down: down, lim: lim,
		ctxs:   make(map[uint32]*glctx),
		gres:   make([]uint32, 0, proto.MaxResults),
		zero:   make([]byte, zeroCap),
		s:      new(scratch),
		replyB: make([]byte, 0, proto.MaxReply),
		logw:   os.Stderr,
		exit:   os.Exit,
	}
	if len(shm) > 0 {
		e.shmBase = uintptr(unsafe.Pointer(&shm[0]))
	}
	e.zeroPtr = uintptr(unsafe.Pointer(&e.zero[0]))
	for i := range e.s.one4 {
		e.s.one4[i] = proto.F(1)
	}
	return e
}

// ---------------------------------------------------------------------------
// Name tables

type nameEntry struct {
	obj uintptr
	ok  bool
}

// nameTable maps browser names of one Kind to driver objects.
type nameTable struct {
	dense  []nameEntry
	sparse map[uint32]uintptr
	n      int
}

func (t *nameTable) get(name uint32) (uintptr, bool) {
	if name < denseNames {
		if int(name) < len(t.dense) && t.dense[name].ok {
			return t.dense[name].obj, true
		}
		return 0, false
	}
	v, ok := t.sparse[name]
	return v, ok
}

func (t *nameTable) has(name uint32) bool { _, ok := t.get(name); return ok }

// put adds a new name (false if it exists).
func (t *nameTable) put(name uint32, obj uintptr) bool {
	if t.has(name) {
		return false
	}
	if name < denseNames {
		if int(name) >= len(t.dense) {
			n := 2 * len(t.dense)
			if n < 64 {
				n = 64
			}
			for n <= int(name) {
				n *= 2
			}
			if n > denseNames {
				n = denseNames
			}
			d := make([]nameEntry, n)
			copy(d, t.dense)
			t.dense = d
		}
		t.dense[name] = nameEntry{obj, true}
	} else {
		if t.sparse == nil {
			t.sparse = make(map[uint32]uintptr)
		}
		t.sparse[name] = obj
	}
	t.n++
	return true
}

// update replaces the object of an existing name.
func (t *nameTable) update(name uint32, obj uintptr) {
	if name < denseNames {
		if int(name) < len(t.dense) && t.dense[name].ok {
			t.dense[name].obj = obj
		}
		return
	}
	if _, ok := t.sparse[name]; ok {
		t.sparse[name] = obj
	}
}

func (t *nameTable) remove(name uint32) (uintptr, bool) {
	v, ok := t.get(name)
	if !ok {
		return 0, false
	}
	if name < denseNames {
		t.dense[name] = nameEntry{}
	} else {
		delete(t.sparse, name)
	}
	t.n--
	return v, true
}

// ---------------------------------------------------------------------------
// Contexts

type program struct {
	gl       uint32 // linked driver program (0: none yet)
	linked   bool
	deleted  bool // OpDelete while current: glDeleteProgram deferred
	uLoc     int32
	uSize    int32
	uLocs    []int32 // non-consecutive _u element locations (rare)
	samplers int
	blocks   int
}

type vaoState struct {
	gl      uint32
	enabled uint64
	hasBuf  uint64
	buf     [maxAttribsCap]uint32 // driver buffer of each attribute
	elem    uint32                // driver element buffer
}

// texture targets tracked by the binding cache
const (
	tt2D = iota
	ttCube
	tt3D
	tt2DArray
	nTexTargets
)

func texTargetIndex(t uint32) int {
	switch t {
	case glTexture2D:
		return tt2D
	case glTextureCubeMap:
		return ttCube
	case glTexture3D:
		return tt3D
	case glTexture2DArray:
		return tt2DArray
	}
	return -1
}

// generic buffer bindings tracked by the cache (ELEMENT_ARRAY_BUFFER is
// VAO state; TRANSFORM_FEEDBACK_BUFFER is left uncached).
const (
	btArray = iota
	btCopyRead
	btCopyWrite
	btPack
	btUnpack
	btUniform
	nBufTargets
)

func bufTargetIndex(t uint32) int {
	switch t {
	case glArrayBuffer:
		return btArray
	case glCopyReadBuffer:
		return btCopyRead
	case glCopyWriteBuffer:
		return btCopyWrite
	case glPixelPackBuffer:
		return btPack
	case glPixelUnpackBuffer:
		return btUnpack
	case glUniformBuffer:
		return btUniform
	}
	return -1
}

func capIndex(c uint32) int {
	switch c {
	case glBlend:
		return 0
	case glCullFace:
		return 1
	case glDepthTest:
		return 2
	case glDither:
		return 3
	case glPolygonOffsetFill:
		return 4
	case glSampleAlphaToCoverage:
		return 5
	case glSampleCoverage:
		return 6
	case glScissorTest:
		return 7
	case glStencilTest:
		return 8
	case glRasterizerDiscard:
		return 9
	case glPrimitiveRestartFixed:
		return 10
	}
	return -1
}

// cache mirrors the GL state the executor has set, so redundant calls are
// skipped and temporary overrides can be restored. Bindings are cached by
// browser name.
type cache struct {
	enabled    uint32
	progName   uint32
	progStale  bool // progName was deleted while current
	prog       *program
	vaoName    uint32
	vao        *vaoState
	drawFB     uint32
	readFB     uint32
	rb         uint32
	activeUnit uint32
	tex        [][nTexTargets]uint32
	samplers   []uint32
	buf        [nBufTargets]uint32 // browser names
	bufGL      [nBufTargets]uint32 // driver names (for the pixel buffer save/restore)
	stencilWM  [2]uint32           // stencil write masks front, back
	last       [proto.NumOps][4]uint32
	lastOK     [proto.NumOps]bool
}

type glctx struct {
	id      uint32
	egl     uintptr
	version uint32
	flags   proto.ContextFlag
	w, h    int32
	samples int32

	names   [proto.NumKinds + 1]nameTable
	progs   map[uint32]*program
	vaos    map[uint32]*vaoState
	st      status
	results []uint32

	fbo, color, depth uint32 // default framebuffer (multisampled when samples > 0)
	rfbo, rcolor      uint32 // resolve target when multisampled
	colorFmt, dsFmt   uint32
	dsAttach          uint32
	scratchFBO        uint32 // for renderbuffer zero-fill
	defVAO            *vaoState
	defDraw, defRead  uint32
	c                 cache
}

// ---------------------------------------------------------------------------
// Message handling

// handle runs one message. It returns a non-nil error only when the
// transport failed or the GPU was reset (Serve then stops).
func (e *executor) handle(msg []byte) error {
	e.t0 = time.Now()
	if err := e.dec.Reset(msg); err != nil {
		e.fail(proto.OpNop, proto.StatusBadCommand)
		e.salvageReply(msg)
		return e.sendErr
	}
	for {
		op, args, ok, err := e.dec.Next()
		if err != nil {
			e.fail(op, proto.StatusBadCommand)
			e.salvageReply(msg)
			return e.sendErr
		}
		if !ok {
			return e.sendErr
		}
		e.do(op, args)
		if e.sendErr != nil {
			return e.sendErr
		}
	}
}

// salvageReply answers a trailing OpReply of a malformed message, so the
// browser sees StatusBadCommand instead of waiting for its deadline.
func (e *executor) salvageReply(msg []byte) {
	n := len(msg) / 4
	if n < 2 {
		return
	}
	if binary.LittleEndian.Uint32(msg[4*(n-2):]) == uint32(proto.OpReply)<<16|1 {
		e.reply(binary.LittleEndian.Uint32(msg[4*(n-1):]))
	}
}

func (e *executor) fail(op proto.Op, st proto.Status) {
	if e.cur != nil {
		e.cur.st.set(st, op, 0)
	} else {
		e.gst.set(st, op, 0)
	}
}

func (e *executor) logf(format string, a ...any) {
	if e.logw != nil {
		fmt.Fprintf(e.logw, "gpu-helper: "+format+"\n", a...)
	}
}

// upRef validates a Ref into the upload area and returns its address.
func (e *executor) upRef(off, n uint32) (uintptr, bool) {
	r := proto.Ref{Off: off, Len: n}
	if !r.Valid(0, e.up) || uint64(e.up) > uint64(len(e.shm)) {
		return 0, false
	}
	return e.shmBase + uintptr(off), true
}

// downRef validates a Ref into the download area.
func (e *executor) downRef(off, n uint32) (uintptr, bool) {
	r := proto.Ref{Off: off, Len: n}
	if !r.Valid(e.up, e.down) || uint64(e.up)+uint64(e.down) > uint64(len(e.shm)) {
		return 0, false
	}
	return e.shmBase + uintptr(off), true
}

func (e *executor) addResult(w ...uint32) {
	res := &e.gres
	if e.cur != nil {
		res = &e.cur.results
	}
	if len(*res)+len(w) > proto.MaxResults {
		e.fail(proto.OpNop, proto.StatusBadValue)
		return
	}
	*res = append(*res, w...)
}

// reply answers OpReply: GL errors and the reset status of the current
// context, the first failure since the last reply, and the results.
func (e *executor) reply(token uint32) {
	var r proto.Reply
	r.Token = token
	st, res := &e.gst, &e.gres
	if c := e.cur; c != nil {
		r.Reset = e.g.GetGraphicsResetStatus()
		e.drainErrors(proto.OpReply)
		if c.st.st != proto.StatusOK {
			st = &c.st
		}
		res = &c.results
		if len(e.gres) > 0 && len(c.results) == 0 {
			res = &e.gres
		}
	}
	r.Status, r.FailedOp, r.GLError = st.st, st.op, st.glErr
	if r.Reset != proto.ResetNone && r.Status == proto.StatusOK {
		r.Status = proto.StatusContextLost
		r.FailedOp = proto.OpReply
	}
	r.Results = *res
	r.HelperNS = uint64(time.Since(e.t0))
	e.replyB = proto.AppendReply(e.replyB[:0], &r)
	if err := e.send(e.replyB); err != nil {
		e.sendErr = err
	}
	*st = status{}
	*res = (*res)[:0]
	if r.Reset != proto.ResetNone {
		e.logf("GPU reset status %#x: exiting", r.Reset)
		e.exit(7)
		if e.sendErr == nil {
			e.sendErr = errReset
		}
	}
}

// drainErrors reads the GL error flags (bounded) and records the first.
func (e *executor) drainErrors(op proto.Op) {
	c := e.cur
	for i := 0; i < 8; i++ {
		err := e.g.GetError()
		if err == glNoError {
			return
		}
		switch err {
		case glOutOfMemory:
			c.st.set(proto.StatusOutOfMemory, op, err)
		case glContextLost:
			c.st.set(proto.StatusContextLost, op, err)
		default:
			c.st.set(proto.StatusGLError, op, err)
		}
	}
}

// needsContext lists the ops that run without a current GL context.
func needsContext(op proto.Op) bool {
	switch op {
	case proto.OpNop, proto.OpPing, proto.OpContext, proto.OpCreateContext, proto.OpDestroyContext,
		proto.OpReply, proto.OpTestHang, proto.OpTestProbe:
		return false
	}
	return true
}

// do executes one decoded command; args has the count Specs allows.
func (e *executor) do(op proto.Op, a []uint32) {
	if needsContext(op) && e.cur == nil {
		e.fail(op, proto.StatusNoContext)
		return
	}
	e.args = a
	if st := e.exec(op, a); st != proto.StatusOK {
		e.fail(op, st)
	}
	if e.testMode && e.cur != nil && needsContext(op) {
		e.drainErrors(op)
	}
}

func i32(w uint32) int32 { return int32(w) }

// exec dispatches one command.
func (e *executor) exec(op proto.Op, a []uint32) proto.Status {
	g := e.g
	c := e.cur
	switch op {
	case proto.OpNop, proto.OpPing:
		return proto.StatusOK
	case proto.OpContext:
		return e.opContext(a[0])
	case proto.OpCreateContext:
		return e.opCreateContext(a[0], a[1], proto.ContextFlag(a[2]), a[3], a[4])
	case proto.OpDestroyContext:
		return e.opDestroyContext(a[0])
	case proto.OpResize:
		return e.opResize(a[0], a[1])
	case proto.OpReply:
		e.reply(a[0])
		return proto.StatusOK

	case proto.OpGen:
		return e.opGen(proto.Kind(a[0]), a[1])
	case proto.OpDelete:
		return e.opDelete(proto.Kind(a[0]), a[1])

	case proto.OpBindBuffer:
		return e.bindBuffer(a[0], a[1])
	case proto.OpBufferData:
		return e.opBufferData(a[0], a[1], a[2], a[3], a[4])
	case proto.OpBufferSubData:
		p, ok := e.upRef(a[2], a[3])
		if !ok {
			return proto.StatusBadRef
		}
		if a[3] > 0 {
			g.BufferSubData(a[0], uintptr(a[1]), uintptr(a[3]), p)
		}
	case proto.OpCopyBufferSubData:
		g.CopyBufferSubData(a[0], a[1], uintptr(a[2]), uintptr(a[3]), uintptr(a[4]))
	case proto.OpGetBufferSubData:
		return e.opGetBufferSubData(a[0], a[1], a[2], a[3])
	case proto.OpBindBufferBase, proto.OpBindBufferRange:
		return e.bindBufferIndexed(op, a)

	case proto.OpActiveTexture:
		if a[0] >= uint32(e.lim.maxUnits) {
			return proto.StatusBadValue
		}
		if c.c.activeUnit != a[0] {
			g.ActiveTexture(glTexture0 + a[0])
			c.c.activeUnit = a[0]
		}
	case proto.OpBindTexture:
		return e.bindTexture(a[0], a[1])
	case proto.OpTexImage2D:
		return e.opTexImage(a[0], a[1], a[2], a[3], a[4], 1, a[5], a[6], a[7], a[8], false)
	case proto.OpTexImage3D:
		return e.opTexImage(a[0], a[1], a[2], a[3], a[4], a[5], a[6], a[7], a[8], a[9], true)
	case proto.OpTexSubImage2D:
		return e.opTexSubImage(a[0], a[1], a[2], a[3], 0, a[4], a[5], 1, a[6], a[7], a[8], a[9], false)
	case proto.OpTexSubImage3D:
		return e.opTexSubImage(a[0], a[1], a[2], a[3], a[4], a[5], a[6], a[7], a[8], a[9], a[10], a[11], true)
	case proto.OpTexStorage2D:
		return e.opTexStorage(a[0], a[1], a[2], a[3], a[4], 1, false)
	case proto.OpTexStorage3D:
		return e.opTexStorage(a[0], a[1], a[2], a[3], a[4], a[5], true)
	case proto.OpCopyTexImage2D:
		if a[1] >= maxTexLevels || a[5] > proto.MaxDim || a[6] > proto.MaxDim {
			return proto.StatusBadValue
		}
		e.withResolvedRead(func() {
			g.CopyTexImage2D(a[0], i32(a[1]), a[2], i32(a[3]), i32(a[4]), i32(a[5]), i32(a[6]))
		})
	case proto.OpCopyTexSubImage2D:
		if a[6] > proto.MaxDim || a[7] > proto.MaxDim {
			return proto.StatusBadValue
		}
		e.withResolvedRead(func() {
			g.CopyTexSubImage2D(a[0], i32(a[1]), i32(a[2]), i32(a[3]), i32(a[4]), i32(a[5]), i32(a[6]), i32(a[7]))
		})
	case proto.OpCopyTexSubImage3D:
		if a[7] > proto.MaxDim || a[8] > proto.MaxDim {
			return proto.StatusBadValue
		}
		e.withResolvedRead(func() {
			g.CopyTexSubImage3D(a[0], i32(a[1]), i32(a[2]), i32(a[3]), i32(a[4]), i32(a[5]), i32(a[6]), i32(a[7]), i32(a[8]))
		})
	case proto.OpGenerateMipmap:
		g.GenerateMipmap(a[0])
	case proto.OpTexParameteri:
		g.TexParameteri(a[0], a[1], i32(a[2]))
	case proto.OpTexParameterf:
		g.TexParameterf(a[0], a[1], a[2])
	case proto.OpBindSampler:
		return e.bindSampler(a[0], a[1])
	case proto.OpSamplerParameteri, proto.OpSamplerParameterf:
		s, ok := c.names[proto.KindSampler].get(a[0])
		if !ok || a[0] == 0 {
			return proto.StatusBadObject
		}
		if op == proto.OpSamplerParameteri {
			g.SamplerParameteri(uint32(s), a[1], i32(a[2]))
		} else {
			g.SamplerParameterf(uint32(s), a[1], a[2])
		}

	case proto.OpBindRenderbuffer:
		return e.bindRenderbuffer(a[0])
	case proto.OpRenderbufferStorage:
		return e.opRenderbufferStorage(a[0], a[1], a[2], a[3])
	case proto.OpBindFramebuffer:
		return e.bindFramebuffer(a[0], a[1])
	case proto.OpFramebufferTexture2D, proto.OpFramebufferTextureLayer:
		if e.targetIsDefault(a[0]) {
			return proto.StatusBadValue
		}
		var t uintptr
		if op == proto.OpFramebufferTexture2D {
			t, _ = c.names[proto.KindTexture].get(a[3])
			if a[3] != 0 && t == 0 {
				return proto.StatusBadObject
			}
			g.FramebufferTexture2D(a[0], a[1], a[2], uint32(t), i32(a[4]))
		} else {
			t, _ = c.names[proto.KindTexture].get(a[2])
			if a[2] != 0 && t == 0 {
				return proto.StatusBadObject
			}
			g.FramebufferTextureLayer(a[0], a[1], uint32(t), i32(a[3]), i32(a[4]))
		}
	case proto.OpFramebufferRenderbuffer:
		if e.targetIsDefault(a[0]) {
			return proto.StatusBadValue
		}
		rb, _ := c.names[proto.KindRenderbuffer].get(a[2])
		if a[2] != 0 && rb == 0 {
			return proto.StatusBadObject
		}
		g.FramebufferRenderbuffer(a[0], a[1], uint32(rb))
	case proto.OpDrawBuffers:
		return e.opDrawBuffers(a)
	case proto.OpReadBuffer:
		src := a[0]
		if c.c.readFB == 0 {
			if src == glBack {
				src = glColorAttachment0
			} else if src != glNone {
				return proto.StatusBadValue
			}
			c.defRead = src
		}
		g.ReadBuffer(src)
	case proto.OpBlitFramebuffer:
		g.BlitFramebuffer(i32(a[0]), i32(a[1]), i32(a[2]), i32(a[3]), i32(a[4]), i32(a[5]), i32(a[6]), i32(a[7]), a[8], a[9])
	case proto.OpInvalidateFramebuffer:
		return e.opInvalidate(a)

	case proto.OpEnable, proto.OpDisable:
		on := op == proto.OpEnable
		if i := capIndex(a[0]); i >= 0 {
			bit := uint32(1) << i
			if (c.c.enabled&bit != 0) == on {
				return proto.StatusOK
			}
			c.c.enabled ^= bit
		}
		if on {
			g.Enable(a[0])
		} else {
			g.Disable(a[0])
		}
	case proto.OpBlendColor, proto.OpBlendEquationSeparate, proto.OpBlendFuncSeparate, proto.OpColorMask,
		proto.OpDepthMask, proto.OpDepthFunc, proto.OpDepthRange, proto.OpCullFace, proto.OpFrontFace,
		proto.OpLineWidth, proto.OpPolygonOffset, proto.OpSampleCoverage, proto.OpScissor, proto.OpViewport,
		proto.OpStencilFuncSeparate, proto.OpStencilOpSeparate, proto.OpStencilMaskSeparate, proto.OpHint,
		proto.OpClearColor, proto.OpClearDepth, proto.OpClearStencil:
		return e.fixedState(op, a)
	case proto.OpClear:
		g.Clear(a[0])
	case proto.OpClearBufferfv, proto.OpClearBufferiv, proto.OpClearBufferuiv:
		v := &e.s.u32
		copy(v[:4], a[2:6])
		p := uintptr(unsafe.Pointer(&v[0]))
		switch op {
		case proto.OpClearBufferfv:
			g.ClearBufferfv(a[0], i32(a[1]), p)
		case proto.OpClearBufferiv:
			g.ClearBufferiv(a[0], i32(a[1]), p)
		default:
			g.ClearBufferuiv(a[0], i32(a[1]), p)
		}
	case proto.OpClearBufferfi:
		g.ClearBufferfi(a[0], i32(a[1]), a[2], i32(a[3]))

	case proto.OpProgram:
		return e.opProgram(a)
	case proto.OpUseProgram:
		return e.useProgram(a[0])
	case proto.OpUniformWords:
		n := a[1]
		if uint64(len(a)) != 2+4*uint64(n) {
			return proto.StatusBadCommand
		}
		if n == 0 {
			return proto.StatusOK
		}
		return e.uniforms(a[0], n, uintptr(unsafe.Pointer(&a[2])))
	case proto.OpUniformRef:
		if a[1] > proto.MaxUniformVec4 || a[3] < 16*a[1] {
			return proto.StatusBadValue
		}
		p, ok := e.upRef(a[2], a[3])
		if !ok {
			return proto.StatusBadRef
		}
		if a[1] == 0 {
			return proto.StatusOK
		}
		return e.uniforms(a[0], a[1], p)

	case proto.OpBindVertexArray:
		return e.bindVertexArray(a[0])
	case proto.OpVertexAttribPointer, proto.OpVertexAttribIPointer:
		if a[0] >= uint32(e.lim.maxAttribs) || c.c.bufGL[btArray] == 0 {
			return proto.StatusBadValue
		}
		isInt := op == proto.OpVertexAttribIPointer
		stride := a[3]
		if !isInt {
			stride = a[4]
		}
		if !validAttribFormat(isInt, a[1], a[2]) || i32(stride) < 0 {
			return proto.StatusBadValue
		}
		v := c.c.vao
		v.buf[a[0]] = c.c.bufGL[btArray]
		v.setHasBuf(a[0])
		if !isInt {
			g.VertexAttribPointer(a[0], i32(a[1]), a[2], a[3] != 0, i32(a[4]), uintptr(a[5]))
		} else {
			g.VertexAttribIPointer(a[0], i32(a[1]), a[2], i32(a[3]), uintptr(a[4]))
		}
	case proto.OpEnableVertexAttribArray, proto.OpDisableVertexAttribArray:
		if a[0] >= uint32(e.lim.maxAttribs) {
			return proto.StatusBadValue
		}
		bit := uint64(1) << a[0]
		v := c.c.vao
		if op == proto.OpEnableVertexAttribArray {
			v.enabled |= bit
			g.EnableVertexAttribArray(a[0])
		} else {
			v.enabled &^= bit
			g.DisableVertexAttribArray(a[0])
		}
	case proto.OpVertexAttribDivisor:
		if a[0] >= uint32(e.lim.maxAttribs) {
			return proto.StatusBadValue
		}
		g.VertexAttribDivisor(a[0], a[1])
	case proto.OpVertexAttrib4:
		if a[0] >= uint32(e.lim.maxAttribs) || a[1] > 2 {
			return proto.StatusBadValue
		}
		v := &e.s.u32
		copy(v[:4], a[2:6])
		p := uintptr(unsafe.Pointer(&v[0]))
		switch a[1] {
		case 0:
			g.VertexAttrib4fv(a[0], p)
		case 1:
			g.VertexAttribI4iv(a[0], p)
		default:
			g.VertexAttribI4uiv(a[0], p)
		}

	case proto.OpDrawArrays:
		if a[0] > glTriangleFan || i32(a[1]) < 0 || i32(a[2]) < 0 || i32(a[3]) < 0 {
			return proto.StatusBadValue
		}
		if v := c.c.vao; v.enabled&^v.hasBuf != 0 {
			return proto.StatusBadValue // an enabled attribute without a buffer would read client memory
		}
		switch a[3] {
		case 0:
		case 1:
			g.DrawArrays(a[0], i32(a[1]), i32(a[2]))
		default:
			g.DrawArraysInstanced(a[0], i32(a[1]), i32(a[2]), i32(a[3]))
		}
	case proto.OpDrawElements:
		if a[0] > glTriangleFan || i32(a[1]) < 0 || i32(a[4]) < 0 {
			return proto.StatusBadValue
		}
		if a[2] != glUnsignedByte && a[2] != glUnsignedShort && a[2] != glUnsignedInt {
			return proto.StatusBadValue
		}
		v := c.c.vao
		if v.enabled&^v.hasBuf != 0 || v.elem == 0 {
			return proto.StatusBadValue
		}
		switch a[4] {
		case 0:
		case 1:
			g.DrawElements(a[0], i32(a[1]), a[2], uintptr(a[3]))
		default:
			g.DrawElementsInstanced(a[0], i32(a[1]), a[2], uintptr(a[3]), i32(a[4]))
		}

	case proto.OpBindTransformFeedback:
		tf, ok := c.names[proto.KindTransformFeedback].get(a[0])
		if a[0] != 0 && !ok {
			return proto.StatusBadObject
		}
		g.BindTransformFeedback(glTransformFeedback, uint32(tf))
	case proto.OpBeginTransformFeedback:
		g.BeginTransformFeedback(a[0])
	case proto.OpEndTransformFeedback:
		g.EndTransformFeedback()
	case proto.OpPauseTransformFeedback:
		g.PauseTransformFeedback()
	case proto.OpResumeTransformFeedback:
		g.ResumeTransformFeedback()
	case proto.OpBeginQuery:
		if !queryTarget(a[0]) {
			return proto.StatusBadValue
		}
		q, ok := c.names[proto.KindQuery].get(a[1])
		if !ok || a[1] == 0 {
			return proto.StatusBadObject
		}
		g.BeginQuery(a[0], uint32(q))
	case proto.OpEndQuery:
		if !queryTarget(a[0]) {
			return proto.StatusBadValue
		}
		g.EndQuery(a[0])
	case proto.OpQueryResult:
		q, ok := c.names[proto.KindQuery].get(a[0])
		if !ok || a[0] == 0 {
			e.addResult(0, 0)
			return proto.StatusBadObject
		}
		avail := g.GetQueryObjectuiv(uint32(q), glQueryResultAvailable)
		var v uint32
		if avail != 0 {
			v = g.GetQueryObjectuiv(uint32(q), glQueryResult)
			avail = 1
		}
		e.addResult(avail, v)
	case proto.OpFenceSync:
		t := &c.names[proto.KindSync]
		old, ok := t.get(a[0])
		if !ok || a[0] == 0 {
			return proto.StatusBadObject
		}
		if old != 0 {
			g.DeleteSync(old)
		}
		t.update(a[0], g.FenceSync())
	case proto.OpFenceStatus:
		s, ok := c.names[proto.KindSync].get(a[0])
		if !ok || a[0] == 0 || s == 0 {
			e.addResult(0)
			return proto.StatusBadObject
		}
		var v uint32
		switch g.ClientWaitSync(s, glSyncFlushCommandsBit, 0) {
		case glAlreadySignaled, glConditionSatisfied:
			v = 1
		}
		e.addResult(v)

	case proto.OpReadPixels:
		return e.opReadPixels(a)
	case proto.OpPresent:
		return e.opPresent(a[0], a[1], proto.PresentFlag(a[2]))
	case proto.OpFinish:
		g.Finish()
	case proto.OpFlush:
		g.Flush()

	case proto.OpTestHang:
		if !e.testMode {
			return proto.StatusUnsupported
		}
		e.testHang(a[0])
	case proto.OpTestProbe:
		if !e.testMode || e.probe == nil {
			return proto.StatusUnsupported
		}
		w := e.probe()
		if len(w) > proto.MaxResults {
			w = w[:proto.MaxResults]
		}
		e.addResult(w...)
	default:
		return proto.StatusBadCommand
	}
	return proto.StatusOK
}

func queryTarget(t uint32) bool {
	// Never EXT_disjoint_timer_query targets (TIME_ELAPSED, TIMESTAMP).
	return t == glAnySamplesPassed || t == glAnySamplesPassedCons || t == glTFPrimitivesWritten
}

// validAttribFormat validates size and type for VertexAttribPointer /
// VertexAttribIPointer so GLES never rejects the call after hasBuf is set.
func validAttribFormat(isInt bool, size, typ uint32) bool {
	if size < 1 || size > 4 {
		return false
	}
	if isInt {
		switch typ {
		case 0x1400, 0x1401, 0x1402, 0x1403, 0x1404, 0x1405: // BYTE..UNSIGNED_INT
			return true
		}
		return false
	}
	switch typ {
	case 0x1400, 0x1401, 0x1402, 0x1403, 0x1404, 0x1405, 0x1406, 0x140B: // BYTE..FLOAT, HALF_FLOAT
		return true
	case 0x8D9F, 0x8368: // INT_2_10_10_10_REV, UNSIGNED_INT_2_10_10_10_REV
		return size == 4
	}
	return false
}

// fixedState issues a fixed-function state call unless its arguments equal
// the previous call of the same op (each of these ops is the only writer of
// the state it sets, apart from the executor's own save/restore, which
// puts the cached values back).
func (e *executor) fixedState(op proto.Op, a []uint32) proto.Status {
	c := &e.cur.c
	var k [4]uint32
	copy(k[:], a)
	if c.lastOK[op] && c.last[op] == k {
		return proto.StatusOK
	}
	g := e.g
	switch op {
	case proto.OpBlendColor:
		g.BlendColor(a[0], a[1], a[2], a[3])
	case proto.OpBlendEquationSeparate:
		g.BlendEquationSeparate(a[0], a[1])
	case proto.OpBlendFuncSeparate:
		g.BlendFuncSeparate(a[0], a[1], a[2], a[3])
	case proto.OpColorMask:
		g.ColorMask(a[0] != 0, a[1] != 0, a[2] != 0, a[3] != 0)
	case proto.OpDepthMask:
		g.DepthMask(a[0] != 0)
	case proto.OpDepthFunc:
		g.DepthFunc(a[0])
	case proto.OpDepthRange:
		g.DepthRangef(a[0], a[1])
	case proto.OpCullFace:
		g.CullFace(a[0])
	case proto.OpFrontFace:
		g.FrontFace(a[0])
	case proto.OpLineWidth:
		g.LineWidth(a[0])
	case proto.OpPolygonOffset:
		g.PolygonOffset(a[0], a[1])
	case proto.OpSampleCoverage:
		g.SampleCoverage(a[0], a[1] != 0)
	case proto.OpScissor:
		if i32(a[2]) < 0 || i32(a[3]) < 0 {
			return proto.StatusBadValue
		}
		g.Scissor(i32(a[0]), i32(a[1]), i32(a[2]), i32(a[3]))
	case proto.OpViewport:
		if i32(a[2]) < 0 || i32(a[3]) < 0 {
			return proto.StatusBadValue
		}
		g.Viewport(i32(a[0]), i32(a[1]), i32(a[2]), i32(a[3]))
	case proto.OpStencilFuncSeparate:
		g.StencilFuncSeparate(a[0], a[1], i32(a[2]), a[3])
	case proto.OpStencilOpSeparate:
		g.StencilOpSeparate(a[0], a[1], a[2], a[3])
	case proto.OpStencilMaskSeparate:
		switch a[0] {
		case glFront:
			c.stencilWM[0] = a[1]
		case glBack:
			c.stencilWM[1] = a[1]
		case glFrontAndBack:
			c.stencilWM = [2]uint32{a[1], a[1]}
		default:
			return proto.StatusBadValue
		}
		g.StencilMaskSeparate(a[0], a[1])
	case proto.OpHint:
		g.Hint(a[0], a[1])
	case proto.OpClearColor:
		g.ClearColor(a[0], a[1], a[2], a[3])
	case proto.OpClearDepth:
		g.ClearDepthf(a[0])
	case proto.OpClearStencil:
		g.ClearStencil(i32(a[0]))
	}
	c.last[op] = k
	c.lastOK[op] = true
	return proto.StatusOK
}

// colorMask returns the cached color mask (GL default all true).
func (c *cache) colorMask() [4]bool {
	if !c.lastOK[proto.OpColorMask] {
		return [4]bool{true, true, true, true}
	}
	m := c.last[proto.OpColorMask]
	return [4]bool{m[0] != 0, m[1] != 0, m[2] != 0, m[3] != 0}
}

func (c *cache) depthMask() bool {
	return !c.lastOK[proto.OpDepthMask] || c.last[proto.OpDepthMask][0] != 0
}

func (v *vaoState) setHasBuf(i uint32) {
	if v.buf[i] != 0 {
		v.hasBuf |= 1 << i
	} else {
		v.hasBuf &^= 1 << i
	}
}
