package gles

import "browser/platform/gpu/proto"

// glAPI is the GL ES 3.0 surface the executor drives. The real
// implementation (bind_linux.go) calls the driver through purego.SyscallN;
// tests swap in a fake so the decoder and dispatch can be fuzzed without a
// GPU. Pointer arguments are uintptr and always point into the shared
// memory region or into buffers owned by the executor (never the Go stack).
type glAPI interface {
	// Contexts (EGL). newContext creates a robust GLES 3.0 context on the
	// helper's display; makeCurrent(0) releases the current context.
	newContext() (uintptr, error)
	makeCurrent(ctx uintptr) bool
	destroyContext(ctx uintptr)
	eglError() uint32

	GetError() uint32
	GetGraphicsResetStatus() uint32

	gen(kind proto.Kind) uintptr // a fresh driver object (0 on failure)
	del(kind proto.Kind, obj uintptr)

	BindBuffer(target, buf uint32)
	BufferData(target uint32, size, data uintptr, usage uint32)
	BufferSubData(target uint32, off, size, data uintptr)
	CopyBufferSubData(rt, wt uint32, ro, wo, size uintptr)
	MapBufferRange(target uint32, off, length uintptr, access uint32) uintptr
	UnmapBuffer(target uint32) bool
	BindBufferBase(target, index, buf uint32)
	BindBufferRange(target, index, buf uint32, off, size uintptr)

	ActiveTexture(texUnit uint32)
	BindTexture(target, tex uint32)
	TexImage2D(target uint32, level, ifmt, w, h int32, format, typ uint32, data uintptr)
	TexImage3D(target uint32, level, ifmt, w, h, d int32, format, typ uint32, data uintptr)
	TexSubImage2D(target uint32, level, x, y, w, h int32, format, typ uint32, data uintptr)
	TexSubImage3D(target uint32, level, x, y, z, w, h, d int32, format, typ uint32, data uintptr)
	TexStorage2D(target uint32, levels int32, ifmt uint32, w, h int32)
	TexStorage3D(target uint32, levels int32, ifmt uint32, w, h, d int32)
	CopyTexImage2D(target uint32, level int32, ifmt uint32, x, y, w, h int32)
	CopyTexSubImage2D(target uint32, level, xo, yo, x, y, w, h int32)
	CopyTexSubImage3D(target uint32, level, xo, yo, zo, x, y, w, h int32)
	GenerateMipmap(target uint32)
	TexParameteri(target, pname uint32, v int32)
	TexParameterf(target, pname uint32, bits uint32)
	BindSampler(unit, s uint32)
	SamplerParameteri(s, pname uint32, v int32)
	SamplerParameterf(s, pname uint32, bits uint32)

	BindRenderbuffer(rb uint32)
	RenderbufferStorageMultisample(samples int32, ifmt uint32, w, h int32)
	BindFramebuffer(target, fb uint32)
	FramebufferTexture2D(target, att, textarget, tex uint32, level int32)
	FramebufferTextureLayer(target, att, tex uint32, level, layer int32)
	FramebufferRenderbuffer(target, att, rb uint32)
	CheckFramebufferStatus(target uint32) uint32
	DrawBuffers(n int32, bufs uintptr)
	ReadBuffer(src uint32)
	BlitFramebuffer(sx0, sy0, sx1, sy1, dx0, dy0, dx1, dy1 int32, mask, filter uint32)
	InvalidateFramebuffer(target uint32, n int32, atts uintptr)

	Enable(c uint32)
	Disable(c uint32)
	BlendColor(r, g, b, a uint32) // float bits
	BlendEquationSeparate(rgb, alpha uint32)
	BlendFuncSeparate(srgb, drgb, sa, da uint32)
	ColorMask(r, g, b, a bool)
	DepthMask(f bool)
	DepthFunc(f uint32)
	DepthRangef(n, f uint32) // float bits
	CullFace(m uint32)
	FrontFace(m uint32)
	LineWidth(w uint32)                 // float bits
	PolygonOffset(factor, units uint32) // float bits
	SampleCoverage(value uint32, invert bool)
	Scissor(x, y, w, h int32)
	Viewport(x, y, w, h int32)
	StencilFuncSeparate(face, fn uint32, ref int32, mask uint32)
	StencilOpSeparate(face, fail, zfail, zpass uint32)
	StencilMaskSeparate(face, mask uint32)
	Hint(target, mode uint32)
	PixelStorei(pname uint32, v int32)

	ClearColor(r, g, b, a uint32) // float bits
	ClearDepthf(d uint32)         // float bits
	ClearStencil(s int32)
	Clear(mask uint32)
	ClearBufferfv(buffer uint32, drawbuffer int32, v uintptr)
	ClearBufferiv(buffer uint32, drawbuffer int32, v uintptr)
	ClearBufferuiv(buffer uint32, drawbuffer int32, v uintptr)
	ClearBufferfi(buffer uint32, drawbuffer int32, depth uint32, stencil int32)

	CreateProgram() uint32
	DeleteProgram(p uint32)
	CreateShader(typ uint32) uint32
	DeleteShader(sh uint32)
	ShaderSource(sh uint32, count int32, strs, lens uintptr)
	CompileShader(sh uint32)
	GetShaderiv(sh, pname uint32) int32
	GetShaderInfoLog(sh uint32, max int32, buf uintptr) int32
	AttachShader(p, sh uint32)
	DetachShader(p, sh uint32)
	LinkProgram(p uint32)
	GetProgramiv(p, pname uint32) int32
	GetProgramInfoLog(p uint32, max int32, buf uintptr) int32
	TransformFeedbackVaryings(p uint32, count int32, names uintptr, mode uint32)
	UseProgram(p uint32)
	GetUniformLocation(p uint32, name uintptr) int32
	GetUniformBlockIndex(p uint32, name uintptr) uint32
	UniformBlockBinding(p, index, binding uint32)
	GetActiveUniform(p, index uint32, bufSize int32, buf uintptr) (size int32, typ uint32, n int32)
	Uniform1i(loc, v int32)
	Uniform4uiv(loc, count int32, v uintptr)

	BindVertexArray(vao uint32)
	VertexAttribPointer(index uint32, size int32, typ uint32, norm bool, stride int32, off uintptr)
	VertexAttribIPointer(index uint32, size int32, typ uint32, stride int32, off uintptr)
	EnableVertexAttribArray(index uint32)
	DisableVertexAttribArray(index uint32)
	VertexAttribDivisor(index, divisor uint32)
	VertexAttrib4fv(index uint32, v uintptr)
	VertexAttribI4iv(index uint32, v uintptr)
	VertexAttribI4uiv(index uint32, v uintptr)

	DrawArrays(mode uint32, first, count int32)
	DrawArraysInstanced(mode uint32, first, count, instances int32)
	DrawElements(mode uint32, count int32, typ uint32, off uintptr)
	DrawElementsInstanced(mode uint32, count int32, typ uint32, off uintptr, instances int32)

	BindTransformFeedback(target, tf uint32)
	BeginTransformFeedback(mode uint32)
	EndTransformFeedback()
	PauseTransformFeedback()
	ResumeTransformFeedback()
	BeginQuery(target, q uint32)
	EndQuery(target uint32)
	GetQueryObjectuiv(q, pname uint32) uint32
	FenceSync() uintptr
	ClientWaitSync(s uintptr, flags uint32, timeout uint64) uint32
	DeleteSync(s uintptr)

	ReadPixels(x, y, w, h int32, format, typ uint32, dst uintptr)
	Finish()
	Flush()
}
