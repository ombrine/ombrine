package gles

import (
	"fmt"
	"unsafe"

	"browser/platform/gpu/proto"
)

// fakeGL implements glAPI without a GPU. It hands out object names, checks
// that every data pointer the executor passes lies inside memory the
// executor owns (shared memory, the zero buffer, its scratch, decoded
// words), and records calls when asked.
type fakeGL struct {
	e                 *executor
	next              uint32
	ctxs              int
	record            bool
	calls             []string
	mapped            []byte
	errQueue          []uint32
	reset             uint32
	compileOK, linkOK bool
	failCtx           bool
}

func newFake() *fakeGL { return &fakeGL{compileOK: true, linkOK: true, mapped: make([]byte, 1<<20)} }

func (f *fakeGL) rec(format string, a ...any) {
	if f.record {
		f.calls = append(f.calls, fmt.Sprintf(format, a...))
	}
}

// inRange reports whether [p, p+n) lies in memory the executor owns.
func (f *fakeGL) inRange(p uintptr, n uint64) bool {
	if n == 0 {
		return true
	}
	in := func(b []byte) bool {
		if len(b) == 0 {
			return false
		}
		base := uintptr(unsafe.Pointer(&b[0]))
		return p >= base && uint64(p-base)+n <= uint64(len(b))
	}
	e := f.e
	if in(e.shm) || in(e.zero) {
		return true
	}
	s := uintptr(unsafe.Pointer(e.s))
	if p >= s && uint64(p-s)+n <= uint64(unsafe.Sizeof(*e.s)) {
		return true
	}
	if w := e.args; len(w) > 0 {
		base := uintptr(unsafe.Pointer(&w[0]))
		if p >= base && uint64(p-base)+n <= uint64(4*len(w)) {
			return true
		}
	}
	return false
}

func (f *fakeGL) check(what string, p uintptr, n uint64) {
	if !f.inRange(p, n) {
		panic(fmt.Sprintf("fakeGL: %s: pointer %#x+%d outside executor memory", what, p, n))
	}
}

func (f *fakeGL) newContext() (uintptr, error) {
	if f.failCtx {
		return 0, fmt.Errorf("fake: no context")
	}
	f.ctxs++
	return uintptr(0x1000 + f.ctxs), nil
}
func (f *fakeGL) makeCurrent(ctx uintptr) bool { f.rec("makeCurrent %#x", ctx); return true }
func (f *fakeGL) destroyContext(ctx uintptr)   { f.rec("destroyContext %#x", ctx) }
func (f *fakeGL) eglError() uint32             { return 0 }

func (f *fakeGL) GetError() uint32 {
	if len(f.errQueue) == 0 {
		return 0
	}
	e := f.errQueue[0]
	f.errQueue = f.errQueue[1:]
	return e
}
func (f *fakeGL) GetGraphicsResetStatus() uint32 { return f.reset }
func (f *fakeGL) gen(k proto.Kind) uintptr {
	f.next++
	f.rec("gen %d -> %d", k, f.next)
	return uintptr(f.next)
}
func (f *fakeGL) del(k proto.Kind, obj uintptr) { f.rec("del %d %d", k, obj) }

func (f *fakeGL) BindBuffer(t, b uint32) { f.rec("BindBuffer %#x %d", t, b) }
func (f *fakeGL) BufferData(t uint32, size, data uintptr, usage uint32) {
	if data != 0 {
		f.check("BufferData", data, uint64(size))
	}
	f.rec("BufferData %d", size)
}
func (f *fakeGL) BufferSubData(t uint32, off, size, data uintptr) {
	f.check("BufferSubData", data, uint64(size))
	f.rec("BufferSubData %d %d", off, size)
}
func (f *fakeGL) CopyBufferSubData(rt, wt uint32, ro, wo, size uintptr) {}
func (f *fakeGL) MapBufferRange(t uint32, off, n uintptr, access uint32) uintptr {
	if uint64(n) > uint64(len(f.mapped)) {
		return 0
	}
	return uintptr(unsafe.Pointer(&f.mapped[0]))
}
func (f *fakeGL) UnmapBuffer(t uint32) bool                         { return true }
func (f *fakeGL) BindBufferBase(t, i, b uint32)                     {}
func (f *fakeGL) BindBufferRange(t, i, b uint32, off, size uintptr) {}
func (f *fakeGL) ActiveTexture(u uint32)                            { f.rec("ActiveTexture %d", u-glTexture0) }
func (f *fakeGL) BindTexture(t, tex uint32)                         { f.rec("BindTexture %#x %d", t, tex) }
func (f *fakeGL) texData(what string, w, h, d int32, format, typ uint32, data uintptr) {
	if data == 0 {
		return
	}
	n := uint64(w) * uint64(h) * uint64(d) * bytesPerPixel(format, typ)
	f.check(what, data, n)
}
func (f *fakeGL) TexImage2D(t uint32, level, ifmt, w, h int32, format, typ uint32, data uintptr) {
	f.texData("TexImage2D", w, h, 1, format, typ, data)
	f.rec("TexImage2D %dx%d data=%v", w, h, data != 0)
}
func (f *fakeGL) TexImage3D(t uint32, level, ifmt, w, h, d int32, format, typ uint32, data uintptr) {
	f.texData("TexImage3D", w, h, d, format, typ, data)
}
func (f *fakeGL) TexSubImage2D(t uint32, level, x, y, w, h int32, format, typ uint32, data uintptr) {
	f.texData("TexSubImage2D", w, h, 1, format, typ, data)
	f.rec("TexSubImage2D %d,%d %dx%d", x, y, w, h)
}
func (f *fakeGL) TexSubImage3D(t uint32, level, x, y, z, w, h, d int32, format, typ uint32, data uintptr) {
	f.texData("TexSubImage3D", w, h, d, format, typ, data)
	f.rec("TexSubImage3D %d,%d,%d %dx%dx%d", x, y, z, w, h, d)
}
func (f *fakeGL) TexStorage2D(t uint32, levels int32, ifmt uint32, w, h int32)    {}
func (f *fakeGL) TexStorage3D(t uint32, levels int32, ifmt uint32, w, h, d int32) {}
func (f *fakeGL) CopyTexImage2D(t uint32, level int32, ifmt uint32, x, y, w, h int32) {
	f.rec("CopyTexImage2D")
}
func (f *fakeGL) CopyTexSubImage2D(t uint32, level, xo, yo, x, y, w, h int32)     {}
func (f *fakeGL) CopyTexSubImage3D(t uint32, level, xo, yo, zo, x, y, w, h int32) {}
func (f *fakeGL) GenerateMipmap(t uint32)                                         {}
func (f *fakeGL) TexParameteri(t, p uint32, v int32)                              {}
func (f *fakeGL) TexParameterf(t, p uint32, bits uint32)                          {}
func (f *fakeGL) BindSampler(u, s uint32)                                         {}
func (f *fakeGL) SamplerParameteri(s, p uint32, v int32)                          {}
func (f *fakeGL) SamplerParameterf(s, p uint32, bits uint32)                      {}
func (f *fakeGL) BindRenderbuffer(rb uint32)                                      { f.rec("BindRenderbuffer %d", rb) }
func (f *fakeGL) RenderbufferStorageMultisample(samples int32, ifmt uint32, w, h int32) {
	f.rec("RenderbufferStorage %d %#x %dx%d", samples, ifmt, w, h)
}
func (f *fakeGL) BindFramebuffer(t, fb uint32)                                   { f.rec("BindFramebuffer %#x %d", t, fb) }
func (f *fakeGL) FramebufferTexture2D(t, att, tt, tex uint32, level int32)       {}
func (f *fakeGL) FramebufferTextureLayer(t, att, tex uint32, level, layer int32) {}
func (f *fakeGL) FramebufferRenderbuffer(t, att, rb uint32)                      {}
func (f *fakeGL) CheckFramebufferStatus(t uint32) uint32                         { return glFramebufferComplete }
func (f *fakeGL) DrawBuffers(n int32, bufs uintptr) {
	f.check("DrawBuffers", bufs, 4*uint64(n))
	f.rec("DrawBuffers %#x", *(*uint32)(ptr(bufs)))
}
func (f *fakeGL) ReadBuffer(src uint32) { f.rec("ReadBuffer %#x", src) }
func (f *fakeGL) BlitFramebuffer(sx0, sy0, sx1, sy1, dx0, dy0, dx1, dy1 int32, mask, filter uint32) {
	f.rec("Blit")
}
func (f *fakeGL) InvalidateFramebuffer(t uint32, n int32, atts uintptr) {
	f.check("InvalidateFramebuffer", atts, 4*uint64(n))
}
func (f *fakeGL) Enable(c uint32)                                      { f.rec("Enable %#x", c) }
func (f *fakeGL) Disable(c uint32)                                     { f.rec("Disable %#x", c) }
func (f *fakeGL) BlendColor(r, g, b, a uint32)                         {}
func (f *fakeGL) BlendEquationSeparate(rgb, a uint32)                  {}
func (f *fakeGL) BlendFuncSeparate(sr, dr, sa, da uint32)              {}
func (f *fakeGL) ColorMask(r, g, b, a bool)                            { f.rec("ColorMask %v %v %v %v", r, g, b, a) }
func (f *fakeGL) DepthMask(m bool)                                     { f.rec("DepthMask %v", m) }
func (f *fakeGL) DepthFunc(fn uint32)                                  {}
func (f *fakeGL) DepthRangef(n, fa uint32)                             {}
func (f *fakeGL) CullFace(m uint32)                                    {}
func (f *fakeGL) FrontFace(m uint32)                                   {}
func (f *fakeGL) LineWidth(w uint32)                                   {}
func (f *fakeGL) PolygonOffset(fa, u uint32)                           {}
func (f *fakeGL) SampleCoverage(v uint32, inv bool)                    {}
func (f *fakeGL) Scissor(x, y, w, h int32)                             {}
func (f *fakeGL) Viewport(x, y, w, h int32)                            { f.rec("Viewport %d %d %d %d", x, y, w, h) }
func (f *fakeGL) StencilFuncSeparate(fa, fn uint32, r int32, m uint32) {}
func (f *fakeGL) StencilOpSeparate(fa, a, b, c uint32)                 {}
func (f *fakeGL) StencilMaskSeparate(fa, m uint32)                     { f.rec("StencilMask %#x %#x", fa, m) }
func (f *fakeGL) Hint(t, m uint32)                                     {}
func (f *fakeGL) PixelStorei(p uint32, v int32)                        {}
func (f *fakeGL) ClearColor(r, g, b, a uint32)                         { f.rec("ClearColor") }
func (f *fakeGL) ClearDepthf(d uint32)                                 {}
func (f *fakeGL) ClearStencil(s int32)                                 {}
func (f *fakeGL) Clear(mask uint32)                                    { f.rec("Clear %#x", mask) }
func (f *fakeGL) ClearBufferfv(b uint32, db int32, v uintptr) {
	f.check("ClearBufferfv", v, 16)
	f.rec("ClearBufferfv %#x", b)
}
func (f *fakeGL) ClearBufferiv(b uint32, db int32, v uintptr) {
	f.check("ClearBufferiv", v, 16)
	f.rec("ClearBufferiv %#x", b)
}
func (f *fakeGL) ClearBufferuiv(b uint32, db int32, v uintptr) {
	f.check("ClearBufferuiv", v, 16)
	f.rec("ClearBufferuiv %#x", b)
}
func (f *fakeGL) ClearBufferfi(b uint32, db int32, d uint32, s int32) { f.rec("ClearBufferfi %#x", b) }
func (f *fakeGL) CreateProgram() uint32                               { f.next++; return f.next }
func (f *fakeGL) DeleteProgram(p uint32)                              { f.rec("DeleteProgram %d", p) }
func (f *fakeGL) CreateShader(t uint32) uint32                        { f.next++; return f.next }
func (f *fakeGL) DeleteShader(sh uint32)                              {}
func (f *fakeGL) ShaderSource(sh uint32, n int32, strs, lens uintptr) {
	f.check("ShaderSource strs", strs, 8)
	f.check("ShaderSource lens", lens, 4)
	f.check("ShaderSource text", *(*uintptr)(ptr(strs)), uint64(*(*int32)(ptr(lens))))
}
func (f *fakeGL) CompileShader(sh uint32) {}
func (f *fakeGL) GetShaderiv(sh, p uint32) int32 {
	if f.compileOK {
		return 1
	}
	return 0
}
func (f *fakeGL) GetShaderInfoLog(sh uint32, max int32, buf uintptr) int32 {
	f.check("GetShaderInfoLog", buf, uint64(max))
	return 0
}
func (f *fakeGL) AttachShader(p, sh uint32) {}
func (f *fakeGL) DetachShader(p, sh uint32) {}
func (f *fakeGL) LinkProgram(p uint32)      {}
func (f *fakeGL) GetProgramiv(p, pn uint32) int32 {
	switch pn {
	case glLinkStatus:
		if f.linkOK {
			return 1
		}
		return 0
	case glActiveUniforms:
		return 1
	}
	return 0
}
func (f *fakeGL) GetProgramInfoLog(p uint32, max int32, buf uintptr) int32 {
	f.check("GetProgramInfoLog", buf, uint64(max))
	return 0
}
func (f *fakeGL) TransformFeedbackVaryings(p uint32, n int32, names uintptr, mode uint32) {
	f.check("TransformFeedbackVaryings", names, 8*uint64(n))
	for i := int32(0); i < n; i++ {
		f.check("TF name", *(*uintptr)(ptr(names + uintptr(8*i))), 1)
	}
}
func (f *fakeGL) UseProgram(p uint32) { f.rec("UseProgram %d", p) }
func (f *fakeGL) GetUniformLocation(p uint32, name uintptr) int32 {
	f.check("GetUniformLocation", name, 1)
	b := unsafe.Slice((*byte)(ptr(name)), 32)
	n := 0
	for n < len(b) && b[n] != 0 {
		n++
	}
	s := string(b[:n])
	if s == "_u" {
		return 0
	}
	var i int32
	if _, err := fmt.Sscanf(s, "_u[%d]", &i); err == nil {
		return i
	}
	return 100
}
func (f *fakeGL) GetUniformBlockIndex(p uint32, name uintptr) uint32 { return 0 }
func (f *fakeGL) UniformBlockBinding(p, i, b uint32)                 {}
func (f *fakeGL) GetActiveUniform(p, i uint32, bufSize int32, buf uintptr) (int32, uint32, int32) {
	f.check("GetActiveUniform", buf, uint64(bufSize))
	b := unsafe.Slice((*byte)(ptr(buf)), bufSize)
	n := copy(b, "_u[0]")
	return 8, 0x8DC8, int32(n)
}
func (f *fakeGL) Uniform1i(l, v int32) {}
func (f *fakeGL) Uniform4uiv(l, n int32, v uintptr) {
	f.check("Uniform4uiv", v, 16*uint64(n))
	f.rec("Uniform4uiv %d %d", l, n)
}
func (f *fakeGL) BindVertexArray(v uint32) { f.rec("BindVertexArray %d", v) }
func (f *fakeGL) VertexAttribPointer(i uint32, size int32, t uint32, norm bool, stride int32, off uintptr) {
}
func (f *fakeGL) VertexAttribIPointer(i uint32, size int32, t uint32, stride int32, off uintptr) {}
func (f *fakeGL) EnableVertexAttribArray(i uint32)                                               {}
func (f *fakeGL) DisableVertexAttribArray(i uint32)                                              {}
func (f *fakeGL) VertexAttribDivisor(i, d uint32)                                                {}
func (f *fakeGL) VertexAttrib4fv(i uint32, v uintptr)                                            { f.check("VA4fv", v, 16) }
func (f *fakeGL) VertexAttribI4iv(i uint32, v uintptr)                                           { f.check("VAI4iv", v, 16) }
func (f *fakeGL) VertexAttribI4uiv(i uint32, v uintptr)                                          { f.check("VAI4uiv", v, 16) }
func (f *fakeGL) DrawArrays(m uint32, first, count int32)                                        { f.rec("DrawArrays %d", count) }
func (f *fakeGL) DrawArraysInstanced(m uint32, first, count, inst int32)                         {}
func (f *fakeGL) DrawElements(m uint32, count int32, t uint32, off uintptr) {
	f.rec("DrawElements %d", count)
}
func (f *fakeGL) DrawElementsInstanced(m uint32, count int32, t uint32, off uintptr, inst int32) {
}
func (f *fakeGL) BindTransformFeedback(t, tf uint32)                   {}
func (f *fakeGL) BeginTransformFeedback(m uint32)                      {}
func (f *fakeGL) EndTransformFeedback()                                {}
func (f *fakeGL) PauseTransformFeedback()                              {}
func (f *fakeGL) ResumeTransformFeedback()                             {}
func (f *fakeGL) BeginQuery(t, q uint32)                               {}
func (f *fakeGL) EndQuery(t uint32)                                    {}
func (f *fakeGL) GetQueryObjectuiv(q, p uint32) uint32                 { return 1 }
func (f *fakeGL) FenceSync() uintptr                                   { f.next++; return uintptr(f.next) }
func (f *fakeGL) ClientWaitSync(s uintptr, fl uint32, t uint64) uint32 { return glAlreadySignaled }
func (f *fakeGL) DeleteSync(s uintptr)                                 {}
func (f *fakeGL) ReadPixels(x, y, w, h int32, format, typ uint32, dst uintptr) {
	n := uint64(w) * uint64(h) * bytesPerPixel(format, typ)
	f.check("ReadPixels", dst, n)
	b := unsafe.Slice((*byte)(ptr(dst)), n)
	for i := range b {
		b[i] = 0xAB
	}
	f.rec("ReadPixels %dx%d", w, h)
}
func (f *fakeGL) Finish() {}
func (f *fakeGL) Flush()  {}
