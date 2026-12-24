//go:build linux && !android && !nogpu

package gles

import (
	"fmt"
	"runtime"
	"unsafe"

	"github.com/ebitengine/purego"

	"browser/platform/gpu/proto"
)

// realGL calls libEGL.so.1 / libGLESv2.so.2 through purego.SyscallN on
// resolved symbol addresses. SyscallN passes argument i in both the i-th
// integer register and the i-th XMM register, so it calls all-integer and
// all-float functions correctly but not functions mixing the two; those
// two (glSampleCoverage, glClearBufferfi) go through RegisterFunc, and the
// float parameter setters use their pointer variants (glTexParameterfv).
type realGL struct {
	libEGL, libGLES uintptr

	dpy, cfg, surf uintptr
	ctxAttrs       [16]int32
	lastEGLErr     uint32
	buf            [8]uint32 // out-parameters (heap: the realGL is never on the stack)
	buf64          [2]int64
	args           [16]uintptr

	// EGL
	eglGetProcAddress, eglQueryString, eglInitialize, eglTerminate, eglBindAPI, eglChooseConfig,
	eglCreateContext, eglDestroyContext, eglMakeCurrent, eglGetError, eglCreatePbufferSurface,
	eglReleaseThread, eglQueryDevicesEXT, eglQueryDeviceStringEXT, eglGetPlatformDisplayEXT uintptr

	// GL ES 3.0
	fGetError, fGetGraphicsResetStatus, fGetString, fGetStringi, fGetIntegerv, fGetInteger64v, fGetFloatv,
	fGenBuffers, fDeleteBuffers, fGenTextures, fDeleteTextures, fGenSamplers, fDeleteSamplers,
	fGenRenderbuffers, fDeleteRenderbuffers, fGenFramebuffers, fDeleteFramebuffers,
	fGenVertexArrays, fDeleteVertexArrays, fGenQueries, fDeleteQueries,
	fGenTransformFeedbacks, fDeleteTransformFeedbacks,
	fBindBuffer, fBufferData, fBufferSubData, fCopyBufferSubData, fMapBufferRange, fUnmapBuffer,
	fBindBufferBase, fBindBufferRange,
	fActiveTexture, fBindTexture, fTexImage2D, fTexImage3D, fTexSubImage2D, fTexSubImage3D,
	fTexStorage2D, fTexStorage3D, fCopyTexImage2D, fCopyTexSubImage2D, fCopyTexSubImage3D,
	fGenerateMipmap, fTexParameteri, fTexParameterfv, fBindSampler, fSamplerParameteri, fSamplerParameterfv,
	fBindRenderbuffer, fRenderbufferStorageMultisample, fBindFramebuffer, fFramebufferTexture2D,
	fFramebufferTextureLayer, fFramebufferRenderbuffer, fCheckFramebufferStatus, fDrawBuffers,
	fReadBuffer, fBlitFramebuffer, fInvalidateFramebuffer,
	fEnable, fDisable, fBlendColor, fBlendEquationSeparate, fBlendFuncSeparate, fColorMask, fDepthMask,
	fDepthFunc, fDepthRangef, fCullFace, fFrontFace, fLineWidth, fPolygonOffset, fScissor, fViewport,
	fStencilFuncSeparate, fStencilOpSeparate, fStencilMaskSeparate, fHint, fPixelStorei,
	fClearColor, fClearDepthf, fClearStencil, fClear, fClearBufferfv, fClearBufferiv, fClearBufferuiv,
	fCreateProgram, fDeleteProgram, fCreateShader, fDeleteShader, fShaderSource, fCompileShader,
	fGetShaderiv, fGetShaderInfoLog, fAttachShader, fDetachShader, fLinkProgram, fGetProgramiv,
	fGetProgramInfoLog, fTransformFeedbackVaryings, fUseProgram, fGetUniformLocation,
	fGetUniformBlockIndex, fUniformBlockBinding, fGetActiveUniform, fUniform1i, fUniform4uiv,
	fBindVertexArray, fVertexAttribPointer, fVertexAttribIPointer, fEnableVertexAttribArray,
	fDisableVertexAttribArray, fVertexAttribDivisor, fVertexAttrib4fv, fVertexAttribI4iv, fVertexAttribI4uiv,
	fDrawArrays, fDrawArraysInstanced, fDrawElements, fDrawElementsInstanced,
	fBindTransformFeedback, fBeginTransformFeedback, fEndTransformFeedback, fPauseTransformFeedback,
	fResumeTransformFeedback, fBeginQuery, fEndQuery, fGetQueryObjectuiv,
	fFenceSync, fClientWaitSync, fDeleteSync, fReadPixels, fFinish, fFlush uintptr

	sampleCoverage func(value float32, invert uint8)
	clearBufferfi  func(buffer uint32, drawbuffer int32, depth float32, stencil int32)
}

func loadGL() (*realGL, error) {
	g := new(realGL)
	var err error
	if g.libEGL, err = purego.Dlopen("libEGL.so.1", purego.RTLD_NOW|purego.RTLD_LOCAL); err != nil {
		return nil, fmt.Errorf("dlopen libEGL.so.1: %w", err)
	}
	if g.libGLES, err = purego.Dlopen("libGLESv2.so.2", purego.RTLD_NOW|purego.RTLD_LOCAL); err != nil {
		return nil, fmt.Errorf("dlopen libGLESv2.so.2: %w", err)
	}
	for _, s := range []struct {
		p    *uintptr
		name string
	}{
		{&g.eglGetProcAddress, "eglGetProcAddress"}, {&g.eglQueryString, "eglQueryString"},
		{&g.eglInitialize, "eglInitialize"}, {&g.eglTerminate, "eglTerminate"}, {&g.eglBindAPI, "eglBindAPI"},
		{&g.eglChooseConfig, "eglChooseConfig"}, {&g.eglCreateContext, "eglCreateContext"},
		{&g.eglDestroyContext, "eglDestroyContext"}, {&g.eglMakeCurrent, "eglMakeCurrent"},
		{&g.eglGetError, "eglGetError"}, {&g.eglCreatePbufferSurface, "eglCreatePbufferSurface"},
		{&g.eglReleaseThread, "eglReleaseThread"},
	} {
		if *s.p, err = purego.Dlsym(g.libEGL, s.name); err != nil || *s.p == 0 {
			return nil, fmt.Errorf("libEGL: missing %s", s.name)
		}
	}
	for _, s := range []struct {
		p    *uintptr
		name string
	}{
		{&g.eglQueryDevicesEXT, "eglQueryDevicesEXT"}, {&g.eglQueryDeviceStringEXT, "eglQueryDeviceStringEXT"},
		{&g.eglGetPlatformDisplayEXT, "eglGetPlatformDisplayEXT"},
	} {
		if *s.p = g.procAddress(s.name); *s.p == 0 {
			return nil, fmt.Errorf("EGL: missing %s (EGL_EXT_platform_device)", s.name)
		}
	}
	syms := []struct {
		p    *uintptr
		name string
	}{
		{&g.fGetError, "glGetError"}, {&g.fGetString, "glGetString"}, {&g.fGetStringi, "glGetStringi"},
		{&g.fGetIntegerv, "glGetIntegerv"}, {&g.fGetInteger64v, "glGetInteger64v"}, {&g.fGetFloatv, "glGetFloatv"},
		{&g.fGenBuffers, "glGenBuffers"}, {&g.fDeleteBuffers, "glDeleteBuffers"},
		{&g.fGenTextures, "glGenTextures"}, {&g.fDeleteTextures, "glDeleteTextures"},
		{&g.fGenSamplers, "glGenSamplers"}, {&g.fDeleteSamplers, "glDeleteSamplers"},
		{&g.fGenRenderbuffers, "glGenRenderbuffers"}, {&g.fDeleteRenderbuffers, "glDeleteRenderbuffers"},
		{&g.fGenFramebuffers, "glGenFramebuffers"}, {&g.fDeleteFramebuffers, "glDeleteFramebuffers"},
		{&g.fGenVertexArrays, "glGenVertexArrays"}, {&g.fDeleteVertexArrays, "glDeleteVertexArrays"},
		{&g.fGenQueries, "glGenQueries"}, {&g.fDeleteQueries, "glDeleteQueries"},
		{&g.fGenTransformFeedbacks, "glGenTransformFeedbacks"}, {&g.fDeleteTransformFeedbacks, "glDeleteTransformFeedbacks"},
		{&g.fBindBuffer, "glBindBuffer"}, {&g.fBufferData, "glBufferData"}, {&g.fBufferSubData, "glBufferSubData"},
		{&g.fCopyBufferSubData, "glCopyBufferSubData"}, {&g.fMapBufferRange, "glMapBufferRange"},
		{&g.fUnmapBuffer, "glUnmapBuffer"}, {&g.fBindBufferBase, "glBindBufferBase"},
		{&g.fBindBufferRange, "glBindBufferRange"},
		{&g.fActiveTexture, "glActiveTexture"}, {&g.fBindTexture, "glBindTexture"},
		{&g.fTexImage2D, "glTexImage2D"}, {&g.fTexImage3D, "glTexImage3D"},
		{&g.fTexSubImage2D, "glTexSubImage2D"}, {&g.fTexSubImage3D, "glTexSubImage3D"},
		{&g.fTexStorage2D, "glTexStorage2D"}, {&g.fTexStorage3D, "glTexStorage3D"},
		{&g.fCopyTexImage2D, "glCopyTexImage2D"}, {&g.fCopyTexSubImage2D, "glCopyTexSubImage2D"},
		{&g.fCopyTexSubImage3D, "glCopyTexSubImage3D"}, {&g.fGenerateMipmap, "glGenerateMipmap"},
		{&g.fTexParameteri, "glTexParameteri"}, {&g.fTexParameterfv, "glTexParameterfv"},
		{&g.fBindSampler, "glBindSampler"}, {&g.fSamplerParameteri, "glSamplerParameteri"},
		{&g.fSamplerParameterfv, "glSamplerParameterfv"},
		{&g.fBindRenderbuffer, "glBindRenderbuffer"}, {&g.fRenderbufferStorageMultisample, "glRenderbufferStorageMultisample"},
		{&g.fBindFramebuffer, "glBindFramebuffer"}, {&g.fFramebufferTexture2D, "glFramebufferTexture2D"},
		{&g.fFramebufferTextureLayer, "glFramebufferTextureLayer"}, {&g.fFramebufferRenderbuffer, "glFramebufferRenderbuffer"},
		{&g.fCheckFramebufferStatus, "glCheckFramebufferStatus"}, {&g.fDrawBuffers, "glDrawBuffers"},
		{&g.fReadBuffer, "glReadBuffer"}, {&g.fBlitFramebuffer, "glBlitFramebuffer"},
		{&g.fInvalidateFramebuffer, "glInvalidateFramebuffer"},
		{&g.fEnable, "glEnable"}, {&g.fDisable, "glDisable"}, {&g.fBlendColor, "glBlendColor"},
		{&g.fBlendEquationSeparate, "glBlendEquationSeparate"}, {&g.fBlendFuncSeparate, "glBlendFuncSeparate"},
		{&g.fColorMask, "glColorMask"}, {&g.fDepthMask, "glDepthMask"}, {&g.fDepthFunc, "glDepthFunc"},
		{&g.fDepthRangef, "glDepthRangef"}, {&g.fCullFace, "glCullFace"}, {&g.fFrontFace, "glFrontFace"},
		{&g.fLineWidth, "glLineWidth"}, {&g.fPolygonOffset, "glPolygonOffset"}, {&g.fScissor, "glScissor"},
		{&g.fViewport, "glViewport"}, {&g.fStencilFuncSeparate, "glStencilFuncSeparate"},
		{&g.fStencilOpSeparate, "glStencilOpSeparate"}, {&g.fStencilMaskSeparate, "glStencilMaskSeparate"},
		{&g.fHint, "glHint"}, {&g.fPixelStorei, "glPixelStorei"},
		{&g.fClearColor, "glClearColor"}, {&g.fClearDepthf, "glClearDepthf"}, {&g.fClearStencil, "glClearStencil"},
		{&g.fClear, "glClear"}, {&g.fClearBufferfv, "glClearBufferfv"}, {&g.fClearBufferiv, "glClearBufferiv"},
		{&g.fClearBufferuiv, "glClearBufferuiv"},
		{&g.fCreateProgram, "glCreateProgram"}, {&g.fDeleteProgram, "glDeleteProgram"},
		{&g.fCreateShader, "glCreateShader"}, {&g.fDeleteShader, "glDeleteShader"},
		{&g.fShaderSource, "glShaderSource"}, {&g.fCompileShader, "glCompileShader"},
		{&g.fGetShaderiv, "glGetShaderiv"}, {&g.fGetShaderInfoLog, "glGetShaderInfoLog"},
		{&g.fAttachShader, "glAttachShader"}, {&g.fDetachShader, "glDetachShader"},
		{&g.fLinkProgram, "glLinkProgram"}, {&g.fGetProgramiv, "glGetProgramiv"},
		{&g.fGetProgramInfoLog, "glGetProgramInfoLog"}, {&g.fTransformFeedbackVaryings, "glTransformFeedbackVaryings"},
		{&g.fUseProgram, "glUseProgram"}, {&g.fGetUniformLocation, "glGetUniformLocation"},
		{&g.fGetUniformBlockIndex, "glGetUniformBlockIndex"}, {&g.fUniformBlockBinding, "glUniformBlockBinding"},
		{&g.fGetActiveUniform, "glGetActiveUniform"}, {&g.fUniform1i, "glUniform1i"}, {&g.fUniform4uiv, "glUniform4uiv"},
		{&g.fBindVertexArray, "glBindVertexArray"}, {&g.fVertexAttribPointer, "glVertexAttribPointer"},
		{&g.fVertexAttribIPointer, "glVertexAttribIPointer"}, {&g.fEnableVertexAttribArray, "glEnableVertexAttribArray"},
		{&g.fDisableVertexAttribArray, "glDisableVertexAttribArray"}, {&g.fVertexAttribDivisor, "glVertexAttribDivisor"},
		{&g.fVertexAttrib4fv, "glVertexAttrib4fv"}, {&g.fVertexAttribI4iv, "glVertexAttribI4iv"},
		{&g.fVertexAttribI4uiv, "glVertexAttribI4uiv"},
		{&g.fDrawArrays, "glDrawArrays"}, {&g.fDrawArraysInstanced, "glDrawArraysInstanced"},
		{&g.fDrawElements, "glDrawElements"}, {&g.fDrawElementsInstanced, "glDrawElementsInstanced"},
		{&g.fBindTransformFeedback, "glBindTransformFeedback"}, {&g.fBeginTransformFeedback, "glBeginTransformFeedback"},
		{&g.fEndTransformFeedback, "glEndTransformFeedback"}, {&g.fPauseTransformFeedback, "glPauseTransformFeedback"},
		{&g.fResumeTransformFeedback, "glResumeTransformFeedback"}, {&g.fBeginQuery, "glBeginQuery"},
		{&g.fEndQuery, "glEndQuery"}, {&g.fGetQueryObjectuiv, "glGetQueryObjectuiv"},
		{&g.fFenceSync, "glFenceSync"}, {&g.fClientWaitSync, "glClientWaitSync"}, {&g.fDeleteSync, "glDeleteSync"},
		{&g.fReadPixels, "glReadPixels"}, {&g.fFinish, "glFinish"}, {&g.fFlush, "glFlush"},
	}
	for _, s := range syms {
		if *s.p = g.glProc(s.name); *s.p == 0 {
			return nil, fmt.Errorf("libGLESv2: missing %s", s.name)
		}
	}
	for _, n := range []string{"glGetGraphicsResetStatus", "glGetGraphicsResetStatusKHR", "glGetGraphicsResetStatusEXT"} {
		if g.fGetGraphicsResetStatus = g.glProc(n); g.fGetGraphicsResetStatus != 0 {
			break
		}
	}
	for _, f := range []struct {
		dst  any
		name string
	}{
		{&g.sampleCoverage, "glSampleCoverage"},
		{&g.clearBufferfi, "glClearBufferfi"},
	} {
		p := g.glProc(f.name)
		if p == 0 {
			return nil, fmt.Errorf("libGLESv2: missing %s", f.name)
		}
		purego.RegisterFunc(f.dst, p)
	}
	return g, nil
}

// glProc resolves a GL entry point: exported by libGLESv2, else through
// eglGetProcAddress (extensions).
func (g *realGL) glProc(name string) uintptr {
	if p, err := purego.Dlsym(g.libGLES, name); err == nil && p != 0 {
		return p
	}
	return g.procAddress(name)
}

func (g *realGL) procAddress(name string) uintptr {
	b := append([]byte(name), 0)
	r, _, _ := purego.SyscallN(g.eglGetProcAddress, uintptr(unsafe.Pointer(&b[0])))
	runtime.KeepAlive(b)
	return r
}

// cstring copies a NUL-terminated C string (at most max bytes).
func cstring(p uintptr, max int) string {
	if p == 0 {
		return ""
	}
	b := unsafe.Slice((*byte)(ptr(p)), max)
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

func b2u(b bool) uintptr {
	if b {
		return 1
	}
	return 0
}

func iu(v int32) uintptr { return uintptr(uint32(v)) }

// call invokes f with the arguments copied into a heap-resident array:
// SyscallN is go:uintptrescapes, so a variadic slice built at each call
// site would be heap-allocated on every GL call. Pointer arguments always
// point into the shared mapping or into heap buffers owned by the caller.
func (g *realGL) call(f uintptr, a ...uintptr) uintptr {
	n := copy(g.args[:], a)
	r, _, _ := purego.SyscallN(f, g.args[:n]...)
	return r
}

// ---------------------------------------------------------------------------
// EGL

func (g *realGL) newContext() (uintptr, error) {
	ctx := g.call(g.eglCreateContext, g.dpy, g.cfg, 0, uintptr(unsafe.Pointer(&g.ctxAttrs[0])))
	if ctx == 0 {
		return 0, fmt.Errorf("eglCreateContext failed (%#x)", g.eglGetErrorNow())
	}
	return ctx, nil
}

func (g *realGL) makeCurrent(ctx uintptr) bool {
	surf := g.surf
	if ctx == 0 {
		surf = 0
	}
	if g.call(g.eglMakeCurrent, g.dpy, surf, surf, ctx)&0xFFFFFFFF == 0 {
		g.lastEGLErr = g.eglGetErrorNow()
		return false
	}
	return true
}

func (g *realGL) destroyContext(ctx uintptr) { g.call(g.eglDestroyContext, g.dpy, ctx) }
func (g *realGL) eglError() uint32           { return g.lastEGLErr }
func (g *realGL) eglGetErrorNow() uint32     { return uint32(g.call(g.eglGetError)) }

// ---------------------------------------------------------------------------
// GL

func (g *realGL) GetError() uint32 { return uint32(g.call(g.fGetError)) }
func (g *realGL) GetGraphicsResetStatus() uint32 {
	if g.fGetGraphicsResetStatus == 0 {
		return 0
	}
	return uint32(g.call(g.fGetGraphicsResetStatus))
}

func (g *realGL) gen(k proto.Kind) uintptr {
	g.buf[0] = 0
	p := uintptr(unsafe.Pointer(&g.buf[0]))
	switch k {
	case proto.KindBuffer:
		g.call(g.fGenBuffers, 1, p)
	case proto.KindTexture:
		g.call(g.fGenTextures, 1, p)
	case proto.KindSampler:
		g.call(g.fGenSamplers, 1, p)
	case proto.KindRenderbuffer:
		g.call(g.fGenRenderbuffers, 1, p)
	case proto.KindFramebuffer:
		g.call(g.fGenFramebuffers, 1, p)
	case proto.KindVertexArray:
		g.call(g.fGenVertexArrays, 1, p)
	case proto.KindQuery:
		g.call(g.fGenQueries, 1, p)
	case proto.KindTransformFeedback:
		g.call(g.fGenTransformFeedbacks, 1, p)
	case proto.KindProgram:
		return uintptr(g.CreateProgram())
	default:
		return 0
	}
	return uintptr(g.buf[0])
}

func (g *realGL) del(k proto.Kind, obj uintptr) {
	g.buf[0] = uint32(obj)
	p := uintptr(unsafe.Pointer(&g.buf[0]))
	switch k {
	case proto.KindBuffer:
		g.call(g.fDeleteBuffers, 1, p)
	case proto.KindTexture:
		g.call(g.fDeleteTextures, 1, p)
	case proto.KindSampler:
		g.call(g.fDeleteSamplers, 1, p)
	case proto.KindRenderbuffer:
		g.call(g.fDeleteRenderbuffers, 1, p)
	case proto.KindFramebuffer:
		g.call(g.fDeleteFramebuffers, 1, p)
	case proto.KindVertexArray:
		g.call(g.fDeleteVertexArrays, 1, p)
	case proto.KindQuery:
		g.call(g.fDeleteQueries, 1, p)
	case proto.KindTransformFeedback:
		g.call(g.fDeleteTransformFeedbacks, 1, p)
	case proto.KindProgram:
		g.DeleteProgram(uint32(obj))
	case proto.KindSync:
		g.DeleteSync(obj)
	}
}

func (g *realGL) BindBuffer(t, b uint32) { g.call(g.fBindBuffer, uintptr(t), uintptr(b)) }
func (g *realGL) BufferData(t uint32, size, data uintptr, usage uint32) {
	g.call(g.fBufferData, uintptr(t), size, data, uintptr(usage))
}
func (g *realGL) BufferSubData(t uint32, off, size, data uintptr) {
	g.call(g.fBufferSubData, uintptr(t), off, size, data)
}
func (g *realGL) CopyBufferSubData(rt, wt uint32, ro, wo, size uintptr) {
	g.call(g.fCopyBufferSubData, uintptr(rt), uintptr(wt), ro, wo, size)
}
func (g *realGL) MapBufferRange(t uint32, off, n uintptr, access uint32) uintptr {
	return g.call(g.fMapBufferRange, uintptr(t), off, n, uintptr(access))
}
func (g *realGL) UnmapBuffer(t uint32) bool { return uint8(g.call(g.fUnmapBuffer, uintptr(t))) != 0 }
func (g *realGL) BindBufferBase(t, i, b uint32) {
	g.call(g.fBindBufferBase, uintptr(t), uintptr(i), uintptr(b))
}
func (g *realGL) BindBufferRange(t, i, b uint32, off, size uintptr) {
	g.call(g.fBindBufferRange, uintptr(t), uintptr(i), uintptr(b), off, size)
}

func (g *realGL) ActiveTexture(u uint32)    { g.call(g.fActiveTexture, uintptr(u)) }
func (g *realGL) BindTexture(t, tex uint32) { g.call(g.fBindTexture, uintptr(t), uintptr(tex)) }
func (g *realGL) TexImage2D(t uint32, level, ifmt, w, h int32, f, typ uint32, data uintptr) {
	g.call(g.fTexImage2D, uintptr(t), iu(level), iu(ifmt), iu(w), iu(h), 0, uintptr(f), uintptr(typ), data)
}
func (g *realGL) TexImage3D(t uint32, level, ifmt, w, h, d int32, f, typ uint32, data uintptr) {
	g.call(g.fTexImage3D, uintptr(t), iu(level), iu(ifmt), iu(w), iu(h), iu(d), 0, uintptr(f), uintptr(typ), data)
}
func (g *realGL) TexSubImage2D(t uint32, level, x, y, w, h int32, f, typ uint32, data uintptr) {
	g.call(g.fTexSubImage2D, uintptr(t), iu(level), iu(x), iu(y), iu(w), iu(h), uintptr(f), uintptr(typ), data)
}
func (g *realGL) TexSubImage3D(t uint32, level, x, y, z, w, h, d int32, f, typ uint32, data uintptr) {
	g.call(g.fTexSubImage3D, uintptr(t), iu(level), iu(x), iu(y), iu(z), iu(w), iu(h), iu(d), uintptr(f), uintptr(typ), data)
}
func (g *realGL) TexStorage2D(t uint32, levels int32, ifmt uint32, w, h int32) {
	g.call(g.fTexStorage2D, uintptr(t), iu(levels), uintptr(ifmt), iu(w), iu(h))
}
func (g *realGL) TexStorage3D(t uint32, levels int32, ifmt uint32, w, h, d int32) {
	g.call(g.fTexStorage3D, uintptr(t), iu(levels), uintptr(ifmt), iu(w), iu(h), iu(d))
}
func (g *realGL) CopyTexImage2D(t uint32, level int32, ifmt uint32, x, y, w, h int32) {
	g.call(g.fCopyTexImage2D, uintptr(t), iu(level), uintptr(ifmt), iu(x), iu(y), iu(w), iu(h), 0)
}
func (g *realGL) CopyTexSubImage2D(t uint32, level, xo, yo, x, y, w, h int32) {
	g.call(g.fCopyTexSubImage2D, uintptr(t), iu(level), iu(xo), iu(yo), iu(x), iu(y), iu(w), iu(h))
}
func (g *realGL) CopyTexSubImage3D(t uint32, level, xo, yo, zo, x, y, w, h int32) {
	g.call(g.fCopyTexSubImage3D, uintptr(t), iu(level), iu(xo), iu(yo), iu(zo), iu(x), iu(y), iu(w), iu(h))
}
func (g *realGL) GenerateMipmap(t uint32) { g.call(g.fGenerateMipmap, uintptr(t)) }
func (g *realGL) TexParameteri(t, p uint32, v int32) {
	g.call(g.fTexParameteri, uintptr(t), uintptr(p), iu(v))
}
func (g *realGL) TexParameterf(t, p uint32, bits uint32) {
	g.buf[0] = bits
	g.call(g.fTexParameterfv, uintptr(t), uintptr(p), uintptr(unsafe.Pointer(&g.buf[0])))
}
func (g *realGL) BindSampler(u, s uint32) { g.call(g.fBindSampler, uintptr(u), uintptr(s)) }
func (g *realGL) SamplerParameteri(s, p uint32, v int32) {
	g.call(g.fSamplerParameteri, uintptr(s), uintptr(p), iu(v))
}
func (g *realGL) SamplerParameterf(s, p uint32, bits uint32) {
	g.buf[0] = bits
	g.call(g.fSamplerParameterfv, uintptr(s), uintptr(p), uintptr(unsafe.Pointer(&g.buf[0])))
}

func (g *realGL) BindRenderbuffer(rb uint32) {
	g.call(g.fBindRenderbuffer, glRenderbuffer, uintptr(rb))
}
func (g *realGL) RenderbufferStorageMultisample(samples int32, ifmt uint32, w, h int32) {
	g.call(g.fRenderbufferStorageMultisample, glRenderbuffer, iu(samples), uintptr(ifmt), iu(w), iu(h))
}
func (g *realGL) BindFramebuffer(t, fb uint32) { g.call(g.fBindFramebuffer, uintptr(t), uintptr(fb)) }
func (g *realGL) FramebufferTexture2D(t, att, tt, tex uint32, level int32) {
	g.call(g.fFramebufferTexture2D, uintptr(t), uintptr(att), uintptr(tt), uintptr(tex), iu(level))
}
func (g *realGL) FramebufferTextureLayer(t, att, tex uint32, level, layer int32) {
	g.call(g.fFramebufferTextureLayer, uintptr(t), uintptr(att), uintptr(tex), iu(level), iu(layer))
}
func (g *realGL) FramebufferRenderbuffer(t, att, rb uint32) {
	g.call(g.fFramebufferRenderbuffer, uintptr(t), uintptr(att), glRenderbuffer, uintptr(rb))
}
func (g *realGL) CheckFramebufferStatus(t uint32) uint32 {
	return uint32(g.call(g.fCheckFramebufferStatus, uintptr(t)))
}
func (g *realGL) DrawBuffers(n int32, bufs uintptr) { g.call(g.fDrawBuffers, iu(n), bufs) }
func (g *realGL) ReadBuffer(src uint32)             { g.call(g.fReadBuffer, uintptr(src)) }
func (g *realGL) BlitFramebuffer(sx0, sy0, sx1, sy1, dx0, dy0, dx1, dy1 int32, mask, filter uint32) {
	g.call(g.fBlitFramebuffer, iu(sx0), iu(sy0), iu(sx1), iu(sy1), iu(dx0), iu(dy0), iu(dx1), iu(dy1), uintptr(mask), uintptr(filter))
}
func (g *realGL) InvalidateFramebuffer(t uint32, n int32, atts uintptr) {
	g.call(g.fInvalidateFramebuffer, uintptr(t), iu(n), atts)
}

func (g *realGL) Enable(c uint32)  { g.call(g.fEnable, uintptr(c)) }
func (g *realGL) Disable(c uint32) { g.call(g.fDisable, uintptr(c)) }

// All-float functions: SyscallN loads argument i into XMMi as well.
func (g *realGL) BlendColor(r, gr, b, a uint32) {
	g.call(g.fBlendColor, uintptr(r), uintptr(gr), uintptr(b), uintptr(a))
}
func (g *realGL) BlendEquationSeparate(rgb, a uint32) {
	g.call(g.fBlendEquationSeparate, uintptr(rgb), uintptr(a))
}
func (g *realGL) BlendFuncSeparate(sr, dr, sa, da uint32) {
	g.call(g.fBlendFuncSeparate, uintptr(sr), uintptr(dr), uintptr(sa), uintptr(da))
}
func (g *realGL) ColorMask(r, gr, b, a bool) {
	g.call(g.fColorMask, b2u(r), b2u(gr), b2u(b), b2u(a))
}
func (g *realGL) DepthMask(f bool)          { g.call(g.fDepthMask, b2u(f)) }
func (g *realGL) DepthFunc(f uint32)        { g.call(g.fDepthFunc, uintptr(f)) }
func (g *realGL) DepthRangef(n, f uint32)   { g.call(g.fDepthRangef, uintptr(n), uintptr(f)) }
func (g *realGL) CullFace(m uint32)         { g.call(g.fCullFace, uintptr(m)) }
func (g *realGL) FrontFace(m uint32)        { g.call(g.fFrontFace, uintptr(m)) }
func (g *realGL) LineWidth(w uint32)        { g.call(g.fLineWidth, uintptr(w)) }
func (g *realGL) PolygonOffset(f, u uint32) { g.call(g.fPolygonOffset, uintptr(f), uintptr(u)) }
func (g *realGL) SampleCoverage(v uint32, inv bool) {
	var i uint8
	if inv {
		i = 1
	}
	g.sampleCoverage(proto.AsF(v), i)
}
func (g *realGL) Scissor(x, y, w, h int32)  { g.call(g.fScissor, iu(x), iu(y), iu(w), iu(h)) }
func (g *realGL) Viewport(x, y, w, h int32) { g.call(g.fViewport, iu(x), iu(y), iu(w), iu(h)) }
func (g *realGL) StencilFuncSeparate(face, fn uint32, ref int32, mask uint32) {
	g.call(g.fStencilFuncSeparate, uintptr(face), uintptr(fn), iu(ref), uintptr(mask))
}
func (g *realGL) StencilOpSeparate(face, fail, zfail, zpass uint32) {
	g.call(g.fStencilOpSeparate, uintptr(face), uintptr(fail), uintptr(zfail), uintptr(zpass))
}
func (g *realGL) StencilMaskSeparate(face, mask uint32) {
	g.call(g.fStencilMaskSeparate, uintptr(face), uintptr(mask))
}
func (g *realGL) Hint(t, m uint32)              { g.call(g.fHint, uintptr(t), uintptr(m)) }
func (g *realGL) PixelStorei(p uint32, v int32) { g.call(g.fPixelStorei, uintptr(p), iu(v)) }
func (g *realGL) ClearColor(r, gr, b, a uint32) {
	g.call(g.fClearColor, uintptr(r), uintptr(gr), uintptr(b), uintptr(a))
}
func (g *realGL) ClearDepthf(d uint32) { g.call(g.fClearDepthf, uintptr(d)) }
func (g *realGL) ClearStencil(s int32) { g.call(g.fClearStencil, iu(s)) }
func (g *realGL) Clear(mask uint32)    { g.call(g.fClear, uintptr(mask)) }
func (g *realGL) ClearBufferfv(b uint32, db int32, v uintptr) {
	g.call(g.fClearBufferfv, uintptr(b), iu(db), v)
}
func (g *realGL) ClearBufferiv(b uint32, db int32, v uintptr) {
	g.call(g.fClearBufferiv, uintptr(b), iu(db), v)
}
func (g *realGL) ClearBufferuiv(b uint32, db int32, v uintptr) {
	g.call(g.fClearBufferuiv, uintptr(b), iu(db), v)
}
func (g *realGL) ClearBufferfi(b uint32, db int32, depth uint32, stencil int32) {
	g.clearBufferfi(b, db, proto.AsF(depth), stencil)
}

func (g *realGL) CreateProgram() uint32        { return uint32(g.call(g.fCreateProgram)) }
func (g *realGL) DeleteProgram(p uint32)       { g.call(g.fDeleteProgram, uintptr(p)) }
func (g *realGL) CreateShader(t uint32) uint32 { return uint32(g.call(g.fCreateShader, uintptr(t))) }
func (g *realGL) DeleteShader(sh uint32)       { g.call(g.fDeleteShader, uintptr(sh)) }
func (g *realGL) ShaderSource(sh uint32, n int32, strs, lens uintptr) {
	g.call(g.fShaderSource, uintptr(sh), iu(n), strs, lens)
}
func (g *realGL) CompileShader(sh uint32) { g.call(g.fCompileShader, uintptr(sh)) }
func (g *realGL) GetShaderiv(sh, p uint32) int32 {
	g.buf[0] = 0
	g.call(g.fGetShaderiv, uintptr(sh), uintptr(p), uintptr(unsafe.Pointer(&g.buf[0])))
	return int32(g.buf[0])
}
func (g *realGL) GetShaderInfoLog(sh uint32, max int32, buf uintptr) int32 {
	g.buf[0] = 0
	g.call(g.fGetShaderInfoLog, uintptr(sh), iu(max), uintptr(unsafe.Pointer(&g.buf[0])), buf)
	return int32(g.buf[0])
}
func (g *realGL) AttachShader(p, sh uint32) { g.call(g.fAttachShader, uintptr(p), uintptr(sh)) }
func (g *realGL) DetachShader(p, sh uint32) { g.call(g.fDetachShader, uintptr(p), uintptr(sh)) }
func (g *realGL) LinkProgram(p uint32)      { g.call(g.fLinkProgram, uintptr(p)) }
func (g *realGL) GetProgramiv(p, pn uint32) int32 {
	g.buf[0] = 0
	g.call(g.fGetProgramiv, uintptr(p), uintptr(pn), uintptr(unsafe.Pointer(&g.buf[0])))
	return int32(g.buf[0])
}
func (g *realGL) GetProgramInfoLog(p uint32, max int32, buf uintptr) int32 {
	g.buf[0] = 0
	g.call(g.fGetProgramInfoLog, uintptr(p), iu(max), uintptr(unsafe.Pointer(&g.buf[0])), buf)
	return int32(g.buf[0])
}
func (g *realGL) TransformFeedbackVaryings(p uint32, n int32, names uintptr, mode uint32) {
	g.call(g.fTransformFeedbackVaryings, uintptr(p), iu(n), names, uintptr(mode))
}
func (g *realGL) UseProgram(p uint32) { g.call(g.fUseProgram, uintptr(p)) }
func (g *realGL) GetUniformLocation(p uint32, name uintptr) int32 {
	return int32(g.call(g.fGetUniformLocation, uintptr(p), name))
}
func (g *realGL) GetUniformBlockIndex(p uint32, name uintptr) uint32 {
	return uint32(g.call(g.fGetUniformBlockIndex, uintptr(p), name))
}
func (g *realGL) UniformBlockBinding(p, i, b uint32) {
	g.call(g.fUniformBlockBinding, uintptr(p), uintptr(i), uintptr(b))
}
func (g *realGL) GetActiveUniform(p, i uint32, bufSize int32, buf uintptr) (int32, uint32, int32) {
	g.buf[1], g.buf[2], g.buf[3] = 0, 0, 0
	g.call(g.fGetActiveUniform, uintptr(p), uintptr(i), iu(bufSize), uintptr(unsafe.Pointer(&g.buf[1])),
		uintptr(unsafe.Pointer(&g.buf[2])), uintptr(unsafe.Pointer(&g.buf[3])), buf)
	return int32(g.buf[2]), g.buf[3], int32(g.buf[1])
}
func (g *realGL) Uniform1i(l, v int32) { g.call(g.fUniform1i, iu(l), iu(v)) }
func (g *realGL) Uniform4uiv(l, n int32, v uintptr) {
	g.call(g.fUniform4uiv, iu(l), iu(n), v)
}

func (g *realGL) BindVertexArray(v uint32) { g.call(g.fBindVertexArray, uintptr(v)) }
func (g *realGL) VertexAttribPointer(i uint32, size int32, t uint32, norm bool, stride int32, off uintptr) {
	g.call(g.fVertexAttribPointer, uintptr(i), iu(size), uintptr(t), b2u(norm), iu(stride), off)
}
func (g *realGL) VertexAttribIPointer(i uint32, size int32, t uint32, stride int32, off uintptr) {
	g.call(g.fVertexAttribIPointer, uintptr(i), iu(size), uintptr(t), iu(stride), off)
}
func (g *realGL) EnableVertexAttribArray(i uint32)  { g.call(g.fEnableVertexAttribArray, uintptr(i)) }
func (g *realGL) DisableVertexAttribArray(i uint32) { g.call(g.fDisableVertexAttribArray, uintptr(i)) }
func (g *realGL) VertexAttribDivisor(i, d uint32) {
	g.call(g.fVertexAttribDivisor, uintptr(i), uintptr(d))
}
func (g *realGL) VertexAttrib4fv(i uint32, v uintptr)   { g.call(g.fVertexAttrib4fv, uintptr(i), v) }
func (g *realGL) VertexAttribI4iv(i uint32, v uintptr)  { g.call(g.fVertexAttribI4iv, uintptr(i), v) }
func (g *realGL) VertexAttribI4uiv(i uint32, v uintptr) { g.call(g.fVertexAttribI4uiv, uintptr(i), v) }

func (g *realGL) DrawArrays(m uint32, first, count int32) {
	g.call(g.fDrawArrays, uintptr(m), iu(first), iu(count))
}
func (g *realGL) DrawArraysInstanced(m uint32, first, count, inst int32) {
	g.call(g.fDrawArraysInstanced, uintptr(m), iu(first), iu(count), iu(inst))
}
func (g *realGL) DrawElements(m uint32, count int32, t uint32, off uintptr) {
	g.call(g.fDrawElements, uintptr(m), iu(count), uintptr(t), off)
}
func (g *realGL) DrawElementsInstanced(m uint32, count int32, t uint32, off uintptr, inst int32) {
	g.call(g.fDrawElementsInstanced, uintptr(m), iu(count), uintptr(t), off, iu(inst))
}

func (g *realGL) BindTransformFeedback(t, tf uint32) {
	g.call(g.fBindTransformFeedback, uintptr(t), uintptr(tf))
}
func (g *realGL) BeginTransformFeedback(m uint32) { g.call(g.fBeginTransformFeedback, uintptr(m)) }
func (g *realGL) EndTransformFeedback()           { g.call(g.fEndTransformFeedback) }
func (g *realGL) PauseTransformFeedback()         { g.call(g.fPauseTransformFeedback) }
func (g *realGL) ResumeTransformFeedback()        { g.call(g.fResumeTransformFeedback) }
func (g *realGL) BeginQuery(t, q uint32)          { g.call(g.fBeginQuery, uintptr(t), uintptr(q)) }
func (g *realGL) EndQuery(t uint32)               { g.call(g.fEndQuery, uintptr(t)) }
func (g *realGL) GetQueryObjectuiv(q, p uint32) uint32 {
	g.buf[0] = 0
	g.call(g.fGetQueryObjectuiv, uintptr(q), uintptr(p), uintptr(unsafe.Pointer(&g.buf[0])))
	return g.buf[0]
}
func (g *realGL) FenceSync() uintptr { return g.call(g.fFenceSync, glSyncGPUCommands, 0) }
func (g *realGL) ClientWaitSync(s uintptr, flags uint32, timeout uint64) uint32 {
	return uint32(g.call(g.fClientWaitSync, s, uintptr(flags), uintptr(timeout)))
}
func (g *realGL) DeleteSync(s uintptr) { g.call(g.fDeleteSync, s) }

func (g *realGL) ReadPixels(x, y, w, h int32, f, t uint32, dst uintptr) {
	g.call(g.fReadPixels, iu(x), iu(y), iu(w), iu(h), uintptr(f), uintptr(t), dst)
}
func (g *realGL) Finish() { g.call(g.fFinish) }
func (g *realGL) Flush()  { g.call(g.fFlush) }

// Init-time queries (not part of glAPI).

func (g *realGL) getString(name uint32) string {
	return cstring(g.call(g.fGetString, uintptr(name)), 4096)
}

func (g *realGL) getInt64(pname uint32) int64 {
	g.buf64[0] = 0
	g.call(g.fGetInteger64v, uintptr(pname), uintptr(unsafe.Pointer(&g.buf64[0])))
	return g.buf64[0]
}

func (g *realGL) getInt2(pname uint32) (int32, int32) {
	g.buf[0], g.buf[1] = 0, 0
	g.call(g.fGetIntegerv, uintptr(pname), uintptr(unsafe.Pointer(&g.buf[0])))
	return int32(g.buf[0]), int32(g.buf[1])
}

func (g *realGL) getFloat2(pname uint32) (float32, float32) {
	g.buf[0], g.buf[1] = 0, 0
	g.call(g.fGetFloatv, uintptr(pname), uintptr(unsafe.Pointer(&g.buf[0])))
	return proto.AsF(g.buf[0]), proto.AsF(g.buf[1])
}
