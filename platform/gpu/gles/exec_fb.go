package gles

import (
	"unsafe"

	"browser/platform/gpu/proto"
)

// The default framebuffer, clears the helper performs on its own, readback
// and presentation.

const (
	glRGBA8           = 0x8058
	glRGB8            = 0x8051
	glDepth24Stencil8 = 0x88F0
	glDepthComp24     = 0x81A6
	glStencilIndex8   = 0x8D48
	defaultSamples    = 4
)

// setupContext initialises a new current context: default framebuffer
// (cleared), default VAO, pixel store, primitive restart for WebGL 2 and
// the initial viewport and scissor box.
func (e *executor) setupContext(c *glctx) proto.Status {
	g := e.g
	c.colorFmt = glRGBA8
	if c.flags&proto.FlagAlpha == 0 {
		c.colorFmt = glRGB8 // reads back with alpha 1, blends with destination alpha 1
	}
	switch {
	case c.flags&proto.FlagDepth != 0 && c.flags&proto.FlagStencil != 0:
		c.dsFmt, c.dsAttach = glDepth24Stencil8, glDepthStencilAttach
	case c.flags&proto.FlagDepth != 0:
		c.dsFmt, c.dsAttach = glDepthComp24, glDepthAttachment
	case c.flags&proto.FlagStencil != 0:
		c.dsFmt, c.dsAttach = glStencilIndex8, glStencilAttachment
	}
	if c.flags&proto.FlagAntialias != 0 {
		c.samples = int32(min(defaultSamples, e.lim.maxSamples))
	}
	c.fbo = uint32(g.gen(proto.KindFramebuffer))
	c.color = uint32(g.gen(proto.KindRenderbuffer))
	c.scratchFBO = uint32(g.gen(proto.KindFramebuffer))
	if c.fbo == 0 || c.color == 0 || c.scratchFBO == 0 {
		return proto.StatusOutOfMemory
	}
	if c.dsFmt != 0 {
		if c.depth = uint32(g.gen(proto.KindRenderbuffer)); c.depth == 0 {
			return proto.StatusOutOfMemory
		}
	}
	if c.samples > 0 {
		c.rfbo = uint32(g.gen(proto.KindFramebuffer))
		c.rcolor = uint32(g.gen(proto.KindRenderbuffer))
		if c.rfbo == 0 || c.rcolor == 0 {
			return proto.StatusOutOfMemory
		}
	}
	g.BindFramebuffer(glFramebuffer, c.fbo)
	if st := e.allocDefault(c); st != proto.StatusOK {
		return st
	}
	g.FramebufferRenderbuffer(glFramebuffer, glColorAttachment0, c.color)
	if c.depth != 0 {
		g.FramebufferRenderbuffer(glFramebuffer, c.dsAttach, c.depth)
	}
	if s := g.CheckFramebufferStatus(glFramebuffer); s != glFramebufferComplete {
		e.logf("default framebuffer incomplete: %#x", s)
		return proto.StatusUnsupported
	}
	if c.samples > 0 {
		g.BindFramebuffer(glFramebuffer, c.rfbo)
		g.FramebufferRenderbuffer(glFramebuffer, glColorAttachment0, c.rcolor)
		if s := g.CheckFramebufferStatus(glFramebuffer); s != glFramebufferComplete {
			e.logf("resolve framebuffer incomplete: %#x", s)
			return proto.StatusUnsupported
		}
		g.BindFramebuffer(glFramebuffer, c.fbo)
	}
	g.BindRenderbuffer(0)
	c.defDraw, c.defRead = glColorAttachment0, glColorAttachment0
	vao := uint32(g.gen(proto.KindVertexArray))
	if vao == 0 {
		return proto.StatusOutOfMemory
	}
	c.defVAO = &vaoState{gl: vao}
	c.c.vao = c.defVAO
	g.BindVertexArray(vao)
	g.PixelStorei(glUnpackAlignment, 1)
	g.PixelStorei(glPackAlignment, 1)
	c.c.enabled = 1 << capIndex(glDither)
	if c.version == 2 {
		g.Enable(glPrimitiveRestartFixed)
		c.c.enabled |= 1 << capIndex(glPrimitiveRestartFixed)
	}
	c.c.stencilWM = [2]uint32{^uint32(0), ^uint32(0)}
	w, h := int32(c.w), int32(c.h)
	g.Viewport(0, 0, w, h)
	g.Scissor(0, 0, w, h)
	box := [4]uint32{0, 0, uint32(w), uint32(h)}
	c.c.last[proto.OpViewport], c.c.lastOK[proto.OpViewport] = box, true
	c.c.last[proto.OpScissor], c.c.lastOK[proto.OpScissor] = box, true
	e.clearDefault(c)
	return proto.StatusOK
}

// allocDefault (re)allocates the default framebuffer's storage at c.w x
// c.h (at least 1x1). The renderbuffer binding is left at the resolve or
// color buffer: callers restore it.
func (e *executor) allocDefault(c *glctx) proto.Status {
	g := e.g
	w, h := max(c.w, 1), max(c.h, 1)
	g.BindRenderbuffer(c.color)
	g.RenderbufferStorageMultisample(c.samples, c.colorFmt, w, h)
	if c.depth != 0 {
		g.BindRenderbuffer(c.depth)
		g.RenderbufferStorageMultisample(c.samples, c.dsFmt, w, h)
	}
	if c.rcolor != 0 {
		g.BindRenderbuffer(c.rcolor)
		g.RenderbufferStorageMultisample(0, c.colorFmt, w, h)
	}
	return proto.StatusOK
}

func (e *executor) opResize(w, h uint32) proto.Status {
	c := e.cur
	if w > uint32(e.lim.maxRB) || h > uint32(e.lim.maxRB) {
		return proto.StatusBadValue
	}
	c.w, c.h = int32(w), int32(h)
	st := e.allocDefault(c)
	e.g.BindRenderbuffer(e.rbGL())
	e.clearDefault(c)
	return st
}

// clearOverride is the state saved around a helper-initiated clear.
type clearOverride struct {
	drawFB           uint32
	scissor, discard bool
	mask             [4]bool
	depthMask        bool
	stencilWM        [2]uint32
	drawBufs         bool
}

// beginClear binds fb as the draw framebuffer and lifts every piece of
// state that would mask a clear; endClear restores the cached state.
func (e *executor) beginClear(fb uint32, isDefault bool) clearOverride {
	c := e.cur
	g := e.g
	o := clearOverride{
		drawFB:    e.fbGL(c.c.drawFB),
		scissor:   c.c.enabled&(1<<capIndex(glScissorTest)) != 0,
		discard:   c.c.enabled&(1<<capIndex(glRasterizerDiscard)) != 0,
		mask:      c.c.colorMask(),
		depthMask: c.c.depthMask(),
		stencilWM: c.c.stencilWM,
	}
	if o.drawFB != fb {
		g.BindFramebuffer(glDrawFramebuffer, fb)
	}
	if o.scissor {
		g.Disable(glScissorTest)
	}
	if o.discard {
		g.Disable(glRasterizerDiscard)
	}
	if o.mask != [4]bool{true, true, true, true} {
		g.ColorMask(true, true, true, true)
	}
	if !o.depthMask {
		g.DepthMask(true)
	}
	if o.stencilWM != [2]uint32{^uint32(0), ^uint32(0)} {
		g.StencilMaskSeparate(glFrontAndBack, ^uint32(0))
	}
	if isDefault && c.defDraw != glColorAttachment0 {
		o.drawBufs = true
		v := &e.s.u32
		v[0] = glColorAttachment0
		g.DrawBuffers(1, uintptr(unsafe.Pointer(&v[0])))
	}
	return o
}

func (e *executor) endClear(fb uint32, o clearOverride) {
	c := e.cur
	g := e.g
	if o.drawBufs {
		v := &e.s.u32
		v[0] = c.defDraw
		g.DrawBuffers(1, uintptr(unsafe.Pointer(&v[0])))
	}
	if o.stencilWM != [2]uint32{^uint32(0), ^uint32(0)} {
		g.StencilMaskSeparate(glFront, o.stencilWM[0])
		g.StencilMaskSeparate(glBack, o.stencilWM[1])
	}
	if !o.depthMask {
		g.DepthMask(false)
	}
	if m := o.mask; m != [4]bool{true, true, true, true} {
		g.ColorMask(m[0], m[1], m[2], m[3])
	}
	if o.discard {
		g.Enable(glRasterizerDiscard)
	}
	if o.scissor {
		g.Enable(glScissorTest)
	}
	if o.drawFB != fb {
		g.BindFramebuffer(glDrawFramebuffer, o.drawFB)
	}
}

// clearDefault clears the default framebuffer: color 0, depth 1, stencil 0.
func (e *executor) clearDefault(c *glctx) {
	o := e.beginClear(c.fbo, true)
	e.clearBuffers(true, c.dsFmt)
	e.endClear(c.fbo, o)
}

// clearBuffers clears color attachment 0 (when color) and the depth and/or
// stencil attachment of the bound draw framebuffer for ds (a sized format).
func (e *executor) clearBuffers(color bool, ds uint32) {
	g := e.g
	s := e.s
	if color {
		g.ClearBufferfv(glColor, 0, uintptr(unsafe.Pointer(&s.zero4[0])))
	}
	switch ds {
	case glDepth24Stencil8, 0x8CAD: // DEPTH32F_STENCIL8
		g.ClearBufferfi(glDepthStencilFmt, 0, proto.F(1), 0)
	case glDepthComp24, 0x81A5, 0x8CAC: // 24, 16, 32F
		g.ClearBufferfv(glDepth, 0, uintptr(unsafe.Pointer(&s.one4[0])))
	case glStencilIndex8:
		g.ClearBufferiv(glStencil, 0, uintptr(unsafe.Pointer(&s.zero4[0])))
	}
}

// rbClass sorts renderbuffer formats for their zero-fill clear.
func rbClass(ifmt uint32) (color, integer, unsigned bool, ds uint32) {
	switch ifmt {
	case glDepth24Stencil8, 0x8CAD, glDepthComp24, 0x81A5, 0x8CAC, glStencilIndex8:
		return false, false, false, ifmt
	case 0x84F9: // DEPTH_STENCIL (WebGL 1)
		return false, false, false, glDepth24Stencil8
	}
	sf, ok := sizedFormat(ifmt)
	if !ok {
		return true, false, false, 0
	}
	switch sf.format {
	case fmtRedInt, fmtRGInt, fmtRGBInt, fmtRGBAInt:
		return true, true, sf.typ == tUByte || sf.typ == tUShort || sf.typ == tUInt || sf.typ == tUInt2101010, 0
	}
	return true, false, false, 0
}

func (e *executor) opRenderbufferStorage(ifmt, w, h, samples uint32) proto.Status {
	c := e.cur
	if w > proto.MaxDim || h > proto.MaxDim || samples > uint32(e.lim.maxSamples) {
		return proto.StatusBadValue
	}
	if c.c.rb == 0 {
		return proto.StatusBadObject
	}
	g := e.g
	g.RenderbufferStorageMultisample(int32(samples), ifmt, int32(w), int32(h))
	if w == 0 || h == 0 {
		return proto.StatusOK
	}
	// WebGL: new renderbuffers read as cleared (color/stencil 0, depth 1).
	rb := e.rbGL()
	color, integer, unsigned, ds := rbClass(ifmt)
	att := uint32(glColorAttachment0)
	switch ds {
	case glDepth24Stencil8, 0x8CAD:
		att = glDepthStencilAttach
	case glStencilIndex8:
		att = glStencilAttachment
	case 0:
	default:
		att = glDepthAttachment
	}
	o := e.beginClear(c.scratchFBO, false)
	g.FramebufferRenderbuffer(glDrawFramebuffer, att, rb)
	if g.CheckFramebufferStatus(glDrawFramebuffer) == glFramebufferComplete {
		p := uintptr(unsafe.Pointer(&e.s.zero4[0]))
		switch {
		case color && integer && unsigned:
			g.ClearBufferuiv(glColor, 0, p)
		case color && integer:
			g.ClearBufferiv(glColor, 0, p)
		case color:
			g.ClearBufferfv(glColor, 0, p)
		default:
			e.clearBuffers(false, ds)
		}
	}
	g.FramebufferRenderbuffer(glDrawFramebuffer, att, 0)
	e.endClear(c.scratchFBO, o)
	return proto.StatusOK
}

// withResolvedRead runs fn with the read framebuffer resolved when it is
// the multisampled default framebuffer (WebGL reads from the default
// framebuffer as if it were single-sampled).
func (e *executor) withResolvedRead(fn func()) {
	c := e.cur
	if c.samples == 0 || c.c.readFB != 0 || c.defRead != glColorAttachment0 {
		fn()
		return
	}
	e.resolve(c)
	e.g.BindFramebuffer(glReadFramebuffer, c.rfbo)
	fn()
	e.g.BindFramebuffer(glReadFramebuffer, c.fbo)
}

// resolve blits the multisampled default color buffer into the resolve
// buffer, leaving every binding as it was.
func (e *executor) resolve(c *glctx) {
	g := e.g
	scissor := c.c.enabled&(1<<capIndex(glScissorTest)) != 0
	if scissor {
		g.Disable(glScissorTest)
	}
	readGL := e.fbGL(c.c.readFB)
	if readGL != c.fbo {
		g.BindFramebuffer(glReadFramebuffer, c.fbo)
	}
	if c.defRead != glColorAttachment0 {
		g.ReadBuffer(glColorAttachment0)
	}
	g.BindFramebuffer(glDrawFramebuffer, c.rfbo)
	w, h := max(c.w, 1), max(c.h, 1)
	g.BlitFramebuffer(0, 0, w, h, 0, 0, w, h, glColorBufferBit, glNearest)
	g.BindFramebuffer(glDrawFramebuffer, e.fbGL(c.c.drawFB))
	if c.defRead != glColorAttachment0 {
		g.ReadBuffer(c.defRead)
	}
	if readGL != c.fbo {
		g.BindFramebuffer(glReadFramebuffer, readGL)
	}
	if scissor {
		g.Enable(glScissorTest)
	}
}

// unbindPack is unbindUnpack for PIXEL_PACK_BUFFER.
func (e *executor) unbindPack() uint32 {
	b := e.cur.c.bufGL[btPack]
	if b != 0 {
		e.g.BindBuffer(glPixelPackBuffer, 0)
	}
	return b
}

func (e *executor) rebindPack(b uint32) {
	if b != 0 {
		e.g.BindBuffer(glPixelPackBuffer, b)
	}
}

func (e *executor) opReadPixels(a []uint32) proto.Status {
	x, y, w, h, format, typ := i32(a[0]), i32(a[1]), a[2], a[3], a[4], a[5]
	bpp := bytesPerPixel(format, typ)
	need, ok := texBytes(w, h, 1, bpp)
	if !ok {
		return proto.StatusBadValue
	}
	dst, ok := e.downRef(a[6], a[7])
	if !ok || uint64(a[7]) < need {
		return proto.StatusBadRef
	}
	if need == 0 {
		return proto.StatusOK
	}
	pb := e.unbindPack()
	e.withResolvedRead(func() {
		e.g.ReadPixels(x, y, int32(w), int32(h), format, typ, dst)
	})
	e.rebindPack(pb)
	return proto.StatusOK
}

// opPresent reads the default framebuffer's color (RGBA8, bottom-up) into
// the download area and clears it unless PresentPreserve.
func (e *executor) opPresent(off, n uint32, flags proto.PresentFlag) proto.Status {
	c := e.cur
	g := e.g
	need := uint64(c.w) * uint64(c.h) * 4
	dst, ok := e.downRef(off, n)
	if !ok || uint64(n) < need {
		return proto.StatusBadRef
	}
	if need > 0 {
		src := c.fbo
		if c.samples > 0 {
			e.resolve(c)
			src = c.rfbo
		}
		readGL := e.fbGL(c.c.readFB)
		if readGL != src {
			g.BindFramebuffer(glReadFramebuffer, src)
		}
		restoreRB := src == c.fbo && c.defRead != glColorAttachment0
		if restoreRB {
			g.ReadBuffer(glColorAttachment0)
		}
		pb := e.unbindPack()
		g.ReadPixels(0, 0, c.w, c.h, fmtRGBA, tUByte, dst)
		e.rebindPack(pb)
		if restoreRB {
			g.ReadBuffer(c.defRead)
		}
		if readGL != src {
			g.BindFramebuffer(glReadFramebuffer, readGL)
		}
	}
	if flags&proto.PresentPreserve == 0 {
		e.clearDefault(c)
	}
	return proto.StatusOK
}
