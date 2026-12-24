package webgl

// GPU mirror: the state sent to the helper and the draw-time diff of the
// shadow state (fixed-function state, framebuffers, program, uniforms,
// textures and samplers, uniform blocks, vertex arrays, transform
// feedback).

import (
	"math"
	"slices"

	"browser/platform/gpu/proto"
	"browser/webgl/tex"
)

// gpuCaps are the capabilities the mirror sends, in gpuSent.caps order.
var gpuCaps = [...]uint32{BLEND, CULL_FACE, DEPTH_TEST, DITHER, POLYGON_OFFSET_FILL, SAMPLE_ALPHA_TO_COVERAGE,
	SAMPLE_COVERAGE, SCISSOR_TEST, STENCIL_TEST, RASTERIZER_DISCARD}

const (
	gcBlend = iota
	gcCull
	gcDepth
	gcDither
	gcPolyOffset
	gcA2C
	gcSampleCov
	gcScissor
	gcStencil
	gcDiscard
)

// Generic buffer binding points tracked in gpuSent.bufs.
const (
	gbArray = iota
	gbCopyRead
	gbCopyWrite
	gbPack
	gbUnpack
	gbUniform
	gbTF
	gbNum
)

var gpuBufTargets = [gbNum]uint32{ARRAY_BUFFER, COPY_READ_BUFFER, COPY_WRITE_BUFFER, PIXEL_PACK_BUFFER,
	PIXEL_UNPACK_BUFFER, UNIFORM_BUFFER, TRANSFORM_FEEDBACK_BUFFER}

// GL enums the WebGL API does not expose.
const (
	glGreen         = 0x1904
	glBlue          = 0x1905
	glSwizzleR      = 0x8E42
	glSwizzleG      = 0x8E43
	glSwizzleB      = 0x8E44
	glSwizzleA      = 0x8E45
	glTexture2DTidx = 0
)

var gpuIdentitySwizzle = [4]uint32{RED, glGreen, glBlue, ALPHA}

type gpuRange struct {
	name      uint32
	off, size int64
}

type gpuStencil struct {
	fn                 uint32
	ref                int32
	mask, wmask        uint32
	fail, zfail, zpass uint32
}

// gpuSent is the global GL state as last sent to the helper.
type gpuSent struct {
	caps             [len(gpuCaps)]bool
	blendColor       [4]float32
	blendEq          [2]uint32
	blendFn          [4]uint32
	colorMask        [4]bool
	depthMask        bool
	depthFunc        uint32
	depthRange       [2]float32
	cullMode         uint32
	frontFace        uint32
	polyOff          [2]float32
	sampleCov        float32
	sampleInv        bool
	scissor          [4]int32
	viewport         [4]int32
	stencil          [2]gpuStencil
	clearColor       [4]float32
	clearDepth       float32
	clearStencil     int32
	drawFB, readFB   uint32
	defDraw, defRead uint32
	program          uint32
	vao              uint32
	tf               uint32
	rb               uint32
	active           int
	units            [gpuMaxUnits][4]uint32 // texture per unit and target index
	samplers         [gpuMaxUnits]uint32
	bufs             [gbNum]uint32
	ubo              [maxUBOBindings]gpuRange
	attribs          [maxVertexAttribs]attribValue

	curVAO *gpuObj
	curTF  *gpuObj
}

// resetSent sets the sent state to the GL initial state; valid false
// forces the first synchronisation to send everything anyway.
func (m *gpuMirror) resetSent() {
	s := &m.s
	*s = gpuSent{}
	s.caps[gcDither] = true
	s.blendEq = [2]uint32{FUNC_ADD, FUNC_ADD}
	s.blendFn = [4]uint32{ONE, ZERO, ONE, ZERO}
	s.colorMask = [4]bool{true, true, true, true}
	s.depthMask = true
	s.depthFunc = LESS
	s.depthRange = [2]float32{0, 1}
	s.cullMode, s.frontFace = BACK, CCW
	s.sampleCov = 1
	for i := range s.stencil {
		s.stencil[i] = gpuStencil{fn: ALWAYS, mask: 0xFFFFFFFF, wmask: 0xFFFFFFFF, fail: KEEP, zfail: KEEP, zpass: KEEP}
	}
	s.clearDepth = 1
	s.defDraw, s.defRead = BACK, BACK
	for i := range s.attribs {
		s.attribs[i] = attribValue{v: [4]uint32{0, 0, 0, math.Float32bits(1)}}
	}
	m.valid, m.fvalid = false, false
}

func tidx(target uint32) int {
	switch target {
	case TEXTURE_CUBE_MAP:
		return 1
	case TEXTURE_3D:
		return 2
	case TEXTURE_2D_ARRAY:
		return 3
	}
	return glTexture2DTidx
}

// ---------------------------------------------------------------------------
// Per-object sent state

type gpuTexState struct {
	target    uint32
	params    tex.Sampler
	base, max int
	swz       [4]uint32
}

type gpuAtt struct {
	kind    uint8 // 0 none, 1 texture, 2 renderbuffer
	name    uint32
	level   int32
	face    int
	layer   int32
	layered bool
}

// gpuFBState: attachments in GL slots (colors, then depth, stencil).
type gpuFBState struct {
	att  [maxColorAttachments + 2]gpuAtt
	draw [maxDrawBuffers]uint32
	read uint32
}

type gpuAttrib struct {
	enabled      bool
	size         int32
	typ          uint32
	norm, intg   bool
	stride       int32
	offset       int64
	divisor      uint32
	buf          uint32
	unknown      bool // must be re-sent
	pointerKnown bool
}

type gpuVAOState struct {
	attribs [maxVertexAttribs]gpuAttrib
	elem    uint32
}

func newGPUVAOState() *gpuVAOState {
	v := &gpuVAOState{}
	for i := range v.attribs {
		v.attribs[i] = gpuAttrib{size: 4, typ: FLOAT}
	}
	return v
}

type gpuSamplerState struct {
	params tex.Sampler
}

type gpuTFState struct {
	bufs [maxTFBuffers]gpuRange
}

type gpuProgState struct {
	sh    *gpuShader
	words []uint32 // _u as last sent
	sent  bool
}

func (m *gpuMirror) curVAO() *gpuVAOState {
	if g := m.s.curVAO; g != nil {
		return g.vao
	}
	return m.defVAO.vao
}

func (m *gpuMirror) curTF() *gpuTFState {
	if g := m.s.curTF; g != nil {
		return g.tf
	}
	return m.defTF.tf
}

// ---------------------------------------------------------------------------
// Object lookup (naming on first use)

func (m *gpuMirror) bufObj(b *Buffer) *gpuObj { return gpuGet(m, b, &b.object, proto.KindBuffer) }

func (m *gpuMirror) texObj(t *Texture) *gpuObj {
	g := gpuGet(m, t, &t.object, proto.KindTexture)
	if g.tex == nil {
		g.tex = &gpuTexState{target: t.target, params: tex.DefaultSampler(), max: 1000, swz: gpuIdentitySwizzle}
		// the first bind fixes the GL target (attachments need it)
		m.bindTex(m.s.active, t.target, g.name)
	}
	return g
}

func (m *gpuMirror) rbObj(r *Renderbuffer) *gpuObj {
	g := gpuGet(m, r, &r.object, proto.KindRenderbuffer)
	if !g.dirty { // renderbuffers: dirty marks "bound once" (the GL object exists)
		g.dirty = true
		m.bindRB(g.name)
	}
	return g
}

func (m *gpuMirror) fbObj(fb *Framebuffer) *gpuObj {
	g := gpuGet(m, fb, &fb.object, proto.KindFramebuffer)
	if g.fb == nil {
		g.fb = &gpuFBState{read: COLOR_ATTACHMENT0}
		g.fb.draw = [maxDrawBuffers]uint32{COLOR_ATTACHMENT0, NONE, NONE, NONE}
	}
	return g
}

func (m *gpuMirror) samplerObj(s *Sampler) *gpuObj {
	g := gpuGet(m, s, &s.object, proto.KindSampler)
	if g.smp == nil {
		g.smp = &gpuSamplerState{params: tex.DefaultSampler()}
	}
	return g
}

func (m *gpuMirror) vaoObj(v *VertexArray) *gpuObj {
	if v == nil || v == m.c.st.defaultVAO {
		return &m.defVAO
	}
	g := gpuGet(m, v, &v.object, proto.KindVertexArray)
	if g.vao == nil {
		g.vao = newGPUVAOState()
	}
	return g
}

func (m *gpuMirror) tfObj(t *TransformFeedback) *gpuObj {
	if t == nil || t == m.c.st.defaultTF {
		return &m.defTF
	}
	g := gpuGet(m, t, &t.object, proto.KindTransformFeedback)
	if g.tf == nil {
		g.tf = &gpuTFState{}
	}
	return g
}

func (m *gpuMirror) queryObj(q *Query) *gpuObj { return gpuGet(m, q, &q.object, proto.KindQuery) }

// ---------------------------------------------------------------------------
// Bindings

func (m *gpuMirror) setActive(u int) {
	if m.valid && m.s.active == u {
		return
	}
	m.s.active = u
	m.op(proto.OpActiveTexture, uint32(u))
}

func (m *gpuMirror) bindTex(u int, target, name uint32) {
	m.setActive(u)
	k := tidx(target)
	if m.valid && m.s.units[u][k] == name {
		return
	}
	m.s.units[u][k] = name
	m.op(proto.OpBindTexture, target, name)
}

func (m *gpuMirror) bindSampler(u int, name uint32) {
	if m.valid && m.s.samplers[u] == name {
		return
	}
	m.s.samplers[u] = name
	m.op(proto.OpBindSampler, uint32(u), name)
}

func (m *gpuMirror) bindBuf(slot int, name uint32) {
	if m.valid && m.s.bufs[slot] == name {
		return
	}
	m.s.bufs[slot] = name
	m.op(proto.OpBindBuffer, gpuBufTargets[slot], name)
}

func (m *gpuMirror) bindRB(name uint32) {
	if m.valid && m.s.rb == name {
		return
	}
	m.s.rb = name
	m.op(proto.OpBindRenderbuffer, name)
}

func (m *gpuMirror) bindFB(target, name uint32) {
	p := &m.s.drawFB
	if target == READ_FRAMEBUFFER {
		p = &m.s.readFB
	}
	if m.fvalid && *p == name {
		return
	}
	*p = name
	m.op(proto.OpBindFramebuffer, target, name)
}

func (m *gpuMirror) useProgram(name uint32) {
	if m.s.program == name && (m.valid || m.tfLive) {
		return
	}
	m.s.program = name
	m.op(proto.OpUseProgram, name)
}

func (m *gpuMirror) bindVAO(g *gpuObj) {
	if m.valid && m.s.vao == g.name && m.s.curVAO != nil {
		return
	}
	m.s.vao = g.name
	m.s.curVAO = g
	m.op(proto.OpBindVertexArray, g.name)
}

func (m *gpuMirror) bindTF(g *gpuObj) {
	if m.s.tf == g.name && m.s.curTF != nil && (m.valid || m.tfLive) {
		return
	}
	m.s.tf = g.name
	m.s.curTF = g
	m.op(proto.OpBindTransformFeedback, g.name)
}

// ---------------------------------------------------------------------------
// Fixed-function state

func b01(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

func (m *gpuMirror) setCap(i int, on bool) {
	if m.fvalid && m.s.caps[i] == on {
		return
	}
	m.s.caps[i] = on
	if on {
		m.op(proto.OpEnable, gpuCaps[i])
	} else {
		m.op(proto.OpDisable, gpuCaps[i])
	}
}

func (m *gpuMirror) setColorMask(cm [4]bool) {
	if m.fvalid && m.s.colorMask == cm {
		return
	}
	m.s.colorMask = cm
	m.op(proto.OpColorMask, b01(cm[0]), b01(cm[1]), b01(cm[2]), b01(cm[3]))
}

func (m *gpuMirror) setDepthMask(on bool) {
	if m.fvalid && m.s.depthMask == on {
		return
	}
	m.s.depthMask = on
	m.op(proto.OpDepthMask, b01(on))
}

func (m *gpuMirror) setStencilWriteMask(face int, mask uint32) {
	if m.fvalid && m.s.stencil[face].wmask == mask {
		return
	}
	m.s.stencil[face].wmask = mask
	m.op(proto.OpStencilMaskSeparate, [2]uint32{FRONT, BACK}[face], mask)
}

func (m *gpuMirror) setScissor(r [4]int32) {
	if m.fvalid && m.s.scissor == r {
		return
	}
	m.s.scissor = r
	m.op(proto.OpScissor, uint32(r[0]), uint32(r[1]), uint32(r[2]), uint32(r[3]))
}

func (m *gpuMirror) setClearColor(v [4]float32) {
	if m.fvalid && m.s.clearColor == v {
		return
	}
	m.s.clearColor = v
	m.op(proto.OpClearColor, proto.F(v[0]), proto.F(v[1]), proto.F(v[2]), proto.F(v[3]))
}

func (m *gpuMirror) setClearDepth(d float32) {
	if m.fvalid && m.s.clearDepth == d {
		return
	}
	m.s.clearDepth = d
	m.op(proto.OpClearDepth, proto.F(d))
}

func (m *gpuMirror) setClearStencil(v int32) {
	if m.fvalid && m.s.clearStencil == v {
		return
	}
	m.s.clearStencil = v
	m.op(proto.OpClearStencil, uint32(v))
}

// syncFixed sends the fixed-function state that draws, clears and blits
// depend on.
func (m *gpuMirror) syncFixed() {
	st := &m.c.st
	s := &m.s
	m.setCap(gcBlend, st.blend)
	m.setCap(gcCull, st.cullFace)
	m.setCap(gcDepth, st.depthTest)
	m.setCap(gcDither, st.dither)
	m.setCap(gcPolyOffset, st.polyOffsetFill)
	m.setCap(gcA2C, st.sampleA2C)
	m.setCap(gcSampleCov, st.sampleCoverage)
	m.setCap(gcScissor, st.scissorTest)
	m.setCap(gcStencil, st.stencilTest)
	m.setCap(gcDiscard, st.rasterDiscard)
	v := m.fvalid
	if !v || s.blendColor != st.blendColor {
		s.blendColor = st.blendColor
		c := st.blendColor
		m.op(proto.OpBlendColor, proto.F(c[0]), proto.F(c[1]), proto.F(c[2]), proto.F(c[3]))
	}
	if eq := [2]uint32{st.blendEqRGB, st.blendEqA}; !v || s.blendEq != eq {
		s.blendEq = eq
		m.op(proto.OpBlendEquationSeparate, eq[0], eq[1])
	}
	if fn := [4]uint32{st.blendSrcRGB, st.blendDstRGB, st.blendSrcA, st.blendDstA}; !v || s.blendFn != fn {
		s.blendFn = fn
		m.op(proto.OpBlendFuncSeparate, fn[0], fn[1], fn[2], fn[3])
	}
	m.setColorMask(st.colorMask)
	m.setDepthMask(st.depthMask)
	if !v || s.depthFunc != st.depthFunc {
		s.depthFunc = st.depthFunc
		m.op(proto.OpDepthFunc, st.depthFunc)
	}
	if !v || s.depthRange != st.depthRange {
		s.depthRange = st.depthRange
		m.op(proto.OpDepthRange, proto.F(st.depthRange[0]), proto.F(st.depthRange[1]))
	}
	if !v || s.cullMode != st.cullFaceMode {
		s.cullMode = st.cullFaceMode
		m.op(proto.OpCullFace, st.cullFaceMode)
	}
	if !v || s.frontFace != st.frontFace {
		s.frontFace = st.frontFace
		m.op(proto.OpFrontFace, st.frontFace)
	}
	if po := [2]float32{st.polyFactor, st.polyUnits}; !v || s.polyOff != po {
		s.polyOff = po
		m.op(proto.OpPolygonOffset, proto.F(po[0]), proto.F(po[1]))
	}
	if !v || s.sampleCov != st.sampleCovValue || s.sampleInv != st.sampleCovInvert {
		s.sampleCov, s.sampleInv = st.sampleCovValue, st.sampleCovInvert
		m.op(proto.OpSampleCoverage, proto.F(st.sampleCovValue), b01(st.sampleCovInvert))
	}
	m.setScissor(st.scissor)
	if !v || s.viewport != st.viewport {
		s.viewport = st.viewport
		r := st.viewport
		m.op(proto.OpViewport, uint32(r[0]), uint32(r[1]), uint32(r[2]), uint32(r[3]))
	}
	for i := range st.stencil {
		f := &st.stencil[i]
		ss := &s.stencil[i]
		face := [2]uint32{FRONT, BACK}[i]
		if !v || ss.fn != f.fn || ss.ref != f.ref || ss.mask != f.valueMask {
			ss.fn, ss.ref, ss.mask = f.fn, f.ref, f.valueMask
			m.op(proto.OpStencilFuncSeparate, face, f.fn, uint32(f.ref), f.valueMask)
		}
		if !v || ss.fail != f.fail || ss.zfail != f.zfail || ss.zpass != f.zpass {
			ss.fail, ss.zfail, ss.zpass = f.fail, f.zfail, f.zpass
			m.op(proto.OpStencilOpSeparate, face, f.fail, f.zfail, f.zpass)
		}
		m.setStencilWriteMask(i, f.writeMask)
	}
	m.fvalid = true
}

func (m *gpuMirror) syncClearValues() {
	st := &m.c.st
	m.setClearColor(st.clearColor)
	m.setClearDepth(st.clearDepth)
	m.setClearStencil(st.clearStencil)
}

// ---------------------------------------------------------------------------
// Framebuffers

// glAttEnums are the GL attachment points of gpuFBState.att.
var glAttEnums = [maxColorAttachments + 2]uint32{COLOR_ATTACHMENT0, COLOR_ATTACHMENT0 + 1, COLOR_ATTACHMENT0 + 2,
	COLOR_ATTACHMENT0 + 3, DEPTH_ATTACHMENT, STENCIL_ATTACHMENT}

func (m *gpuMirror) wantAtt(a *attachment) gpuAtt {
	switch {
	case a.tex != nil && a.tex.target != 0:
		g := m.texObj(a.tex)
		m.syncLevels(g, a.tex)
		return gpuAtt{kind: 1, name: g.name, level: a.level, face: a.face, layer: a.layer, layered: a.layered}
	case a.rb != nil:
		return gpuAtt{kind: 2, name: m.rbObj(a.rb).name}
	}
	return gpuAtt{}
}

// syncAttachments sends the attachments of fb (bound to target).
func (m *gpuMirror) syncAttachments(target uint32, fb *Framebuffer, st *gpuFBState) {
	for i := range st.att {
		var want gpuAtt
		switch {
		case i < maxColorAttachments:
			want = m.wantAtt(&fb.att[i])
		case !fb.att[attDS].empty():
			want = m.wantAtt(&fb.att[attDS])
		case i == maxColorAttachments:
			want = m.wantAtt(&fb.att[attDepth])
		default:
			want = m.wantAtt(&fb.att[attStencil])
		}
		have := &st.att[i]
		if *have == want {
			continue
		}
		ae := glAttEnums[i]
		if have.kind != 0 && want.kind != 0 && (have.kind != want.kind || have.level != want.level) {
			// detach first: NVIDIA's GLES reports the framebuffer
			// incomplete after a texture level is replaced in place
			// by a renderbuffer or another level
			if have.kind == 2 {
				m.op(proto.OpFramebufferRenderbuffer, target, ae, 0)
			} else {
				m.op(proto.OpFramebufferTexture2D, target, ae, TEXTURE_2D, 0, 0)
			}
		}
		switch want.kind {
		case 0:
			if have.kind == 2 {
				m.op(proto.OpFramebufferRenderbuffer, target, ae, 0)
			} else {
				m.op(proto.OpFramebufferTexture2D, target, ae, TEXTURE_2D, 0, 0)
			}
		case 1:
			if want.layered {
				m.op(proto.OpFramebufferTextureLayer, target, ae, want.name, uint32(want.level), uint32(want.layer))
			} else {
				tt := uint32(TEXTURE_2D)
				if want.face > 0 || m.isCube(fb.att, i) {
					tt = TEXTURE_CUBE_MAP_POSITIVE_X + uint32(want.face)
				}
				m.op(proto.OpFramebufferTexture2D, target, ae, tt, want.name, uint32(want.level))
			}
		case 2:
			m.op(proto.OpFramebufferRenderbuffer, target, ae, want.name)
		}
		*have = want
	}
}

// isCube reports whether GL slot i of fb holds a cube map face.
func (m *gpuMirror) isCube(att [numAttach]attachment, i int) bool {
	var a *attachment
	switch {
	case i < maxColorAttachments:
		a = &att[i]
	case !att[attDS].empty():
		a = &att[attDS]
	case i == maxColorAttachments:
		a = &att[attDepth]
	default:
		a = &att[attStencil]
	}
	return a.tex != nil && a.tex.target == TEXTURE_CUBE_MAP
}

// syncDrawFB binds and updates the draw framebuffer.
func (m *gpuMirror) syncDrawFB() {
	c := m.c
	fb := c.st.drawFB
	if fb == nil {
		m.bindFB(DRAW_FRAMEBUFFER, 0)
		if !m.fvalid || m.s.defDraw != c.st.defDrawBuf {
			m.s.defDraw = c.st.defDrawBuf
			m.op(proto.OpDrawBuffers, 1, c.st.defDrawBuf)
		}
		return
	}
	g := m.fbObj(fb)
	m.bindFB(DRAW_FRAMEBUFFER, g.name)
	m.syncAttachments(DRAW_FRAMEBUFFER, fb, g.fb)
	if g.fb.draw != fb.drawBuffers {
		g.fb.draw = fb.drawBuffers
		d := fb.drawBuffers
		m.op(proto.OpDrawBuffers, maxDrawBuffers, d[0], d[1], d[2], d[3])
	}
}

// syncReadFB binds and updates the read framebuffer.
func (m *gpuMirror) syncReadFB() {
	c := m.c
	fb := c.st.readFB
	if fb == nil {
		m.bindFB(READ_FRAMEBUFFER, 0)
		if !m.fvalid || m.s.defRead != c.st.defReadBuf {
			m.s.defRead = c.st.defReadBuf
			m.op(proto.OpReadBuffer, c.st.defReadBuf)
		}
		return
	}
	g := m.fbObj(fb)
	m.bindFB(READ_FRAMEBUFFER, g.name)
	m.syncAttachments(READ_FRAMEBUFFER, fb, g.fb)
	if g.fb.read != fb.readBuffer {
		g.fb.read = fb.readBuffer
		m.op(proto.OpReadBuffer, fb.readBuffer)
	}
}

// ---------------------------------------------------------------------------
// Programs, uniforms, samplers, blocks

// syncUniforms uploads the changed vec4s of the program's _u array.
func (m *gpuMirror) syncUniforms(g *gpuObj, lp *linkedProgram) {
	ps := g.prog
	n := len(ps.words)
	if n == 0 {
		return
	}
	st := &m.c.st
	near, far := st.depthRange[0], st.depthRange[1]
	for k, v := range [3]float32{near, far, far - near} {
		if w := lp.depthRange[k]; w >= 0 && w < len(lp.words) {
			lp.words[w] = math.Float32bits(v)
		}
	}
	src := lp.words
	first, last := -1, -1
	for v := 0; v < n/4; v++ {
		changed := !ps.sent
		for k := 0; k < 4 && !changed; k++ {
			i := 4*v + k
			var w uint32
			if i < len(src) {
				w = src[i]
			}
			changed = w != ps.words[i]
		}
		if changed {
			if first < 0 {
				first = v
			}
			last = v
		}
	}
	if first < 0 {
		return
	}
	for i := 4 * first; i < 4*(last+1); i++ {
		var w uint32
		if i < len(src) {
			w = src[i]
		}
		ps.words[i] = w
	}
	ps.sent = true
	cnt := last - first + 1
	words := ps.words[4*first : 4*(last+1)]
	if 4*cnt <= 1024 {
		args := append(m.args[:0], uint32(first), uint32(cnt))
		args = append(args, words...)
		m.args = args
		m.op(proto.OpUniformWords, args...)
		return
	}
	ref, ok := m.putFn(4*len(words), func(b []byte) {
		for i, w := range words {
			b[4*i], b[4*i+1], b[4*i+2], b[4*i+3] = byte(w), byte(w>>8), byte(w>>16), byte(w>>24)
		}
	})
	if ok {
		m.op(proto.OpUniformRef, uint32(first), uint32(cnt), ref.Off, ref.Len)
	}
}

// unitTexture returns the texture of target bound to page unit u.
func (c *Context) unitTexture(u int, target uint32) *Texture {
	if u < 0 || u >= maxTextureUnits {
		return nil
	}
	x := &c.st.units[u]
	switch target {
	case TEXTURE_CUBE_MAP:
		return x.cube
	case TEXTURE_3D:
		return x.tex3D
	case TEXTURE_2D_ARRAY:
		return x.tex2DArray
	}
	return x.tex2D
}

// syncTextures binds, on GL unit I, the page texture sampler slot I reads
// (by the page unit in its uniform word) and the right sampler object or
// texture parameters. Incomplete textures bind name 0 (GL then samples
// (0, 0, 0, 1), as WebGL requires).
func (m *gpuMirror) syncTextures(g *gpuObj, lp *linkedProgram) {
	c := m.c
	cp := c.caps()
	for i, sl := range g.prog.sh.Samplers {
		if i >= gpuMaxUnits {
			break
		}
		target := samplerTarget(sl.Type)
		unit := -1
		if sl.Word >= 0 && sl.Word < len(lp.words) && lp.words[sl.Word] < maxTextureUnits {
			unit = int(lp.words[sl.Word])
		}
		t := c.unitTexture(unit, target)
		var tg *gpuObj
		if t != nil && t.tx != nil && t.tx.Complete(cp, c.samplerState(t, unit)) {
			tg = m.texObj(t)
		}
		var smp uint32
		if tg != nil {
			if so := c.st.samplers[unit]; so != nil {
				sg := m.samplerObj(so)
				m.samplerParams(sg, &so.params)
				smp = sg.name
			}
			m.bindTex(i, target, tg.name)
			m.texParams(tg, t)
		} else {
			m.bindTex(i, target, 0)
		}
		m.bindSampler(i, smp)
	}
}

// texParams sends t's parameters (t is bound on the active unit).
func (m *gpuMirror) texParams(g *gpuObj, t *Texture) {
	st := g.tex
	tgt := st.target
	m.paramDiff(false, tgt, &st.params, &t.tx.Params)
	if st.base != t.tx.BaseLevel {
		st.base = t.tx.BaseLevel
		m.op(proto.OpTexParameteri, tgt, TEXTURE_BASE_LEVEL, uint32(min(st.base, 1<<20)))
	}
	if st.max != t.tx.MaxLevel {
		st.max = t.tx.MaxLevel
		m.op(proto.OpTexParameteri, tgt, TEXTURE_MAX_LEVEL, uint32(min(st.max, 1<<20)))
	}
	swz := gpuIdentitySwizzle
	if img := t.tx.BaseImage(); img != nil {
		swz = gpuFormatOf(img.Fmt).swz
	}
	if st.swz != swz {
		for k, p := range [4]uint32{glSwizzleR, glSwizzleG, glSwizzleB, glSwizzleA} {
			if st.swz[k] != swz[k] {
				m.op(proto.OpTexParameteri, tgt, p, swz[k])
			}
		}
		st.swz = swz
	}
}

// syncLevels sends t's base and max levels before it is used as an
// attachment (framebuffer completeness depends on them).
func (m *gpuMirror) syncLevels(g *gpuObj, t *Texture) {
	st := g.tex
	if st.base == t.tx.BaseLevel && st.max == t.tx.MaxLevel {
		return
	}
	m.editTex(t)
	if st.base != t.tx.BaseLevel {
		st.base = t.tx.BaseLevel
		m.op(proto.OpTexParameteri, st.target, TEXTURE_BASE_LEVEL, uint32(min(st.base, 1<<20)))
	}
	if st.max != t.tx.MaxLevel {
		st.max = t.tx.MaxLevel
		m.op(proto.OpTexParameteri, st.target, TEXTURE_MAX_LEVEL, uint32(min(st.max, 1<<20)))
	}
}

func (m *gpuMirror) samplerParams(g *gpuObj, want *tex.Sampler) {
	m.paramDiff(true, g.name, &g.smp.params, want)
}

// paramDiff sends the sampling parameters that differ (anisotropy is
// never sent: sampling stays isotropic, as in software mode).
func (m *gpuMirror) paramDiff(sampler bool, x uint32, have, want *tex.Sampler) {
	w := *want
	w.MaxAnisotropy = have.MaxAnisotropy
	if *have == w {
		return
	}
	opI, opF := proto.OpTexParameteri, proto.OpTexParameterf
	if sampler {
		opI, opF = proto.OpSamplerParameteri, proto.OpSamplerParameterf
	}
	for _, p := range [...]struct{ pname, h, w uint32 }{
		{TEXTURE_MIN_FILTER, have.MinFilter, w.MinFilter},
		{TEXTURE_MAG_FILTER, have.MagFilter, w.MagFilter},
		{TEXTURE_WRAP_S, have.WrapS, w.WrapS},
		{TEXTURE_WRAP_T, have.WrapT, w.WrapT},
		{TEXTURE_WRAP_R, have.WrapR, w.WrapR},
		{TEXTURE_COMPARE_MODE, have.CompareMode, w.CompareMode},
		{TEXTURE_COMPARE_FUNC, have.CompareFunc, w.CompareFunc},
	} {
		if p.h != p.w {
			m.op(opI, x, p.pname, p.w)
		}
	}
	if have.MinLod != w.MinLod {
		m.op(opF, x, TEXTURE_MIN_LOD, proto.F(w.MinLod))
	}
	if have.MaxLod != w.MaxLod {
		m.op(opF, x, TEXTURE_MAX_LOD, proto.F(w.MaxLod))
	}
	*have = w
}

// syncBlocks binds block I of the program to the page's binding range on
// GL binding point I.
func (m *gpuMirror) syncBlocks(g *gpuObj, lp *linkedProgram) {
	st := &m.c.st
	for i := 0; i < g.prog.sh.Blocks && i < len(lp.blockBind) && i < maxUBOBindings; i++ {
		var want gpuRange
		if bp := lp.blockBind[i]; bp < maxUBOBindings {
			if ib := &st.ubo[bp]; ib.buf != nil {
				avail := int64(len(ib.buf.data)) - ib.offset
				size := ib.size
				if size == 0 || size > avail {
					size = avail
				}
				if ib.offset >= 0 && ib.offset <= math.MaxUint32 && size > 0 && size <= math.MaxUint32 {
					want = gpuRange{name: m.bufObj(ib.buf).name, off: ib.offset, size: size}
				}
			}
		}
		if m.valid && m.s.ubo[i] == want {
			continue
		}
		m.s.ubo[i] = want
		m.s.bufs[gbUniform] = want.name
		if want.name == 0 {
			m.op(proto.OpBindBufferBase, UNIFORM_BUFFER, uint32(i), 0)
		} else {
			m.op(proto.OpBindBufferRange, UNIFORM_BUFFER, uint32(i), want.name, uint32(want.off), uint32(want.size))
		}
	}
}

// ---------------------------------------------------------------------------
// Vertex input

func (m *gpuMirror) syncVAO() {
	c := m.c
	va := c.st.vao
	g := m.vaoObj(va)
	m.bindVAO(g)
	vs := g.vao
	force := !m.valid && g == &m.defVAO
	for i := range va.attribs {
		a := &va.attribs[i]
		h := &vs.attribs[i]
		if a.enabled && a.buf != nil {
			bn := m.bufObj(a.buf).name
			if force || h.unknown || !h.pointerKnown || h.size != a.size || h.typ != a.typ || h.norm != a.normalized ||
				h.intg != a.integer || h.stride != a.stride || h.offset != a.offset || h.buf != bn {
				m.bindBuf(gbArray, bn)
				if a.integer {
					m.op(proto.OpVertexAttribIPointer, uint32(i), uint32(a.size), a.typ, uint32(a.stride), uint32(a.offset))
				} else {
					m.op(proto.OpVertexAttribPointer, uint32(i), uint32(a.size), a.typ, b01(a.normalized), uint32(a.stride), uint32(a.offset))
				}
				h.size, h.typ, h.norm, h.intg, h.stride, h.offset, h.buf = a.size, a.typ, a.normalized, a.integer, a.stride, a.offset, bn
				h.pointerKnown = true
			}
			if force || h.unknown || h.divisor != a.divisor {
				h.divisor = a.divisor
				m.op(proto.OpVertexAttribDivisor, uint32(i), a.divisor)
			}
			if force || h.unknown || !h.enabled {
				h.enabled = true
				m.op(proto.OpEnableVertexAttribArray, uint32(i))
			}
			h.unknown = false
		} else if force || h.unknown || h.enabled {
			h.enabled = false
			h.unknown = false
			m.op(proto.OpDisableVertexAttribArray, uint32(i))
		}
	}
	var en uint32
	if va.elem != nil {
		en = m.bufObj(va.elem).name
	}
	if force || vs.elem != en {
		vs.elem = en
		m.op(proto.OpBindBuffer, ELEMENT_ARRAY_BUFFER, en)
	}
}

// syncConstAttribs sends the current values of disabled attributes.
func (m *gpuMirror) syncConstAttribs() {
	st := &m.c.st
	for i := range st.attribs {
		if st.vao.attribs[i].enabled {
			continue
		}
		a := st.attribs[i]
		if m.valid && m.s.attribs[i] == a {
			continue
		}
		m.s.attribs[i] = a
		m.op(proto.OpVertexAttrib4, uint32(i), uint32(a.kind), a.v[0], a.v[1], a.v[2], a.v[3])
	}
}

// syncTF binds the page's transform feedback object and, while it is not
// active, its buffer bindings.
func (m *gpuMirror) syncTF() {
	t := m.c.st.tf
	g := m.tfObj(t)
	m.bindTF(g)
	if !t.active { // buffers cannot change while active
		m.syncTFBuffers(t, g)
	}
}

func (m *gpuMirror) syncTFBuffers(t *TransformFeedback, g *gpuObj) {
	for i := range t.buffers {
		b := &t.buffers[i]
		var want gpuRange
		if b.buf != nil {
			avail := int64(len(b.buf.data)) - b.offset
			size := b.size
			if size > avail && avail > 0 {
				size = avail
			}
			if b.offset >= 0 && b.offset <= math.MaxUint32 && size >= 0 && size <= math.MaxUint32 {
				want = gpuRange{name: m.bufObj(b.buf).name, off: b.offset, size: size}
			}
		}
		if g.tf.bufs[i] == want {
			continue
		}
		g.tf.bufs[i] = want
		m.s.bufs[gbTF] = want.name
		if want.size == 0 {
			m.op(proto.OpBindBufferBase, TRANSFORM_FEEDBACK_BUFFER, uint32(i), want.name)
		} else {
			m.op(proto.OpBindBufferRange, TRANSFORM_FEEDBACK_BUFFER, uint32(i), want.name, uint32(want.off), uint32(want.size))
		}
	}
}

// ---------------------------------------------------------------------------
// Draws and clears

// draw executes a validated draw call on the GPU (the hook of runDraw).
func (m *gpuMirror) draw(d *drawCall) {
	c := m.c
	if !m.begin() {
		return
	}
	if c.st.drawFB == nil {
		c.useDefaultFB()
	}
	p := c.st.program
	g := m.progFor(d.lp, p.tfMode)
	if g == nil || m.failed {
		return
	}
	m.syncFixed()
	m.syncDrawFB()
	m.syncReadFB()
	m.syncClearValues()
	m.useProgram(g.name)
	m.syncUniforms(g, d.lp)
	m.syncTextures(g, d.lp)
	m.syncBlocks(g, d.lp)
	m.syncVAO()
	m.syncConstAttribs()
	m.syncTF()
	m.valid = true
	inst := uint32(max(d.instances, 0))
	if d.indexed {
		m.op(proto.OpDrawElements, d.mode, uint32(d.count), d.idxType, uint32(d.idxOffset), inst)
	} else {
		m.op(proto.OpDrawArrays, d.mode, uint32(d.first), uint32(d.count), inst)
	}
	if c.st.drawFB == nil && !c.st.rasterDiscard {
		c.markDrawn()
	}
	if tf := c.st.tf; tf.active && !tf.paused {
		m.tfWritten(d)
	}
}

// tfWritten does the transform feedback bookkeeping of a captured draw
// (validation guarantees the buffers have room): bytes written, the
// primitive count and query, and the GPU-newer buffer copies.
func (m *gpuMirror) tfWritten(d *drawCall) {
	c := m.c
	tf := c.st.tf
	if tf.prog == nil || tf.prog.linked == nil {
		return
	}
	vpp := verticesPerPrim(tf.mode)
	prims := d.count / vpp * d.instances
	for i, stride := range c.tfStrides(tf.prog.linked, tf.prog.tfMode) {
		if i >= len(tf.buffers) {
			break
		}
		tf.written[i] += prims * vpp * stride
		if b := tf.buffers[i].buf; b != nil {
			if g := b.object.gpu; g != nil {
				g.dirty = true
			}
			b.maxIdx.reset()
		}
	}
	tf.primitives += uint32(prims)
	if q := c.st.queryTF; q != nil {
		q.result += uint32(prims)
	}
}

// clear executes a validated clear (mask non-zero).
func (m *gpuMirror) clear(mask uint32) {
	if !m.begin() {
		return
	}
	c := m.c
	c.beginDrawFB()
	m.syncFixed()
	m.syncDrawFB()
	m.syncClearValues()
	m.op(proto.OpClear, mask)
	c.endDrawFB()
}

// clearBuffer executes a validated clearBuffer* call.
func (m *gpuMirror) clearBuffer(op proto.Op, buffer uint32, drawbuffer int32, v [4]uint32) {
	if !m.begin() {
		return
	}
	c := m.c
	c.beginDrawFB()
	m.syncFixed()
	m.syncDrawFB()
	if op == proto.OpClearBufferfi {
		m.op(op, buffer, uint32(drawbuffer), v[0], v[1])
	} else {
		m.op(op, buffer, uint32(drawbuffer), v[0], v[1], v[2], v[3])
	}
	c.endDrawFB()
}

// ---------------------------------------------------------------------------
// Transform feedback, queries, fences

func (m *gpuMirror) beginTF(mode uint32) {
	if !m.begin() {
		return
	}
	c := m.c
	p := c.st.program
	g := m.progFor(p.linked, p.tfMode)
	if g == nil {
		return
	}
	m.useProgram(g.name)
	t := c.st.tf
	tg := m.tfObj(t)
	m.bindTF(tg)
	m.syncTFBuffers(t, tg) // t is already marked active
	m.op(proto.OpBeginTransformFeedback, mode)
	m.tfLive = true
}

func (m *gpuMirror) tfOp(op proto.Op) {
	if !m.begin() {
		return
	}
	m.bindTF(m.tfObj(m.c.st.tf))
	if op == proto.OpResumeTransformFeedback {
		if p := m.c.st.program; p != nil && p.linked != nil {
			if g := m.progFor(p.linked, p.tfMode); g != nil {
				m.useProgram(g.name)
			}
		}
	}
	m.op(op)
	m.tfLive = op == proto.OpResumeTransformFeedback
}

// beginQuery starts an occlusion query on the GPU (transform feedback
// primitive queries are counted by the mirror).
func (m *gpuMirror) beginQuery(target uint32, q *Query) {
	if !isAnySamples(target) || !m.begin() {
		return
	}
	m.op(proto.OpBeginQuery, target, m.queryObj(q).name)
}

func (m *gpuMirror) endQuery(q *Query) {
	if !isAnySamples(q.target) || !m.begin() {
		return
	}
	m.op(proto.OpEndQuery, q.target)
	if !m.waiting(q) {
		m.pendingQ = append(m.pendingQ, q)
	}
}

func (m *gpuMirror) fenceSync(s *Sync) {
	if !m.begin() {
		return
	}
	g := gpuGet(m, s, &s.object, proto.KindSync)
	m.op(proto.OpFenceSync, g.name)
	if !m.fenceWaiting(s) {
		m.pendingS = append(m.pendingS, s)
	}
}

// gpuPending reports whether q waits for a GPU result.
func (m *gpuMirror) waiting(q *Query) bool {
	for _, x := range m.pendingQ {
		if x == q {
			return true
		}
	}
	return false
}

func (m *gpuMirror) fenceWaiting(s *Sync) bool {
	for _, x := range m.pendingS {
		if x == s {
			return true
		}
	}
	return false
}

// pollResults asks the helper for the results of pending queries and
// fences (never blocking on the GPU) and keeps unresolved ones pending
// for the next task boundary. Queries and fences are batched so each
// Sync requests at most proto.MaxResults result words.
func (m *gpuMirror) pollResults() {
	c := m.c
	var liveQ []*Query
	for _, q := range m.pendingQ {
		if g := q.object.gpu; g != nil && g.m == m && !q.deleted {
			liveQ = append(liveQ, q)
		}
	}
	var liveS []*Sync
	for _, s := range m.pendingS {
		if g := s.object.gpu; g != nil && g.m == m && !s.deleted {
			liveS = append(liveS, s)
		}
	}
	var res []uint32
	qi, si := 0, 0
	for qi < len(liveQ) || si < len(liveS) {
		words := 0
		for qi < len(liveQ) && words+2 <= proto.MaxResults {
			m.op(proto.OpQueryResult, liveQ[qi].object.gpu.name)
			qi++
			words += 2
		}
		for si < len(liveS) && words+1 <= proto.MaxResults {
			m.op(proto.OpFenceStatus, liveS[si].object.gpu.name)
			si++
			words++
		}
		r, ok := m.sync()
		if !ok {
			return
		}
		if len(r.Results) != words {
			m.fail("bad result count from the GPU process")
			return
		}
		res = append(res, r.Results...)
	}
	var readyQ []*Query
	var readyS []*Sync
	keepQ := m.pendingQ[:0]
	for _, q := range liveQ {
		avail, val := res[0], res[1]
		res = res[2:]
		if avail != 0 {
			q.result = 0
			if val != 0 {
				q.result = 1
			}
			readyQ = append(readyQ, q)
			continue
		}
		keepQ = append(keepQ, q)
	}
	clear(m.pendingQ[len(keepQ):])
	m.pendingQ = keepQ
	keepS := m.pendingS[:0]
	for _, s := range liveS {
		sig := res[0]
		res = res[1:]
		if sig != 0 {
			readyS = append(readyS, s)
			continue
		}
		keepS = append(keepS, s)
	}
	clear(m.pendingS[len(keepS):])
	m.pendingS = keepS
	// the context's ready lists: without the unresolved ones, with the
	// ones resolved now (TaskBoundary then makes them visible)
	q := c.pendingQ[:0]
	for _, x := range c.pendingQ {
		if !m.waiting(x) {
			q = append(q, x)
		}
	}
	c.pendingQ = q
	for _, x := range readyQ {
		if !slices.Contains(c.pendingQ, x) {
			c.pendingQ = append(c.pendingQ, x)
		}
	}
	ss := c.pendingS[:0]
	for _, x := range c.pendingS {
		if !m.fenceWaiting(x) {
			ss = append(ss, x)
		}
	}
	c.pendingS = ss
	for _, x := range readyS {
		if !slices.Contains(c.pendingS, x) {
			c.pendingS = append(c.pendingS, x)
		}
	}
	if len(m.pendingQ) > 0 || len(m.pendingS) > 0 {
		c.wantTask()
	}
}
