package webgl

import (
	"slices"
	"testing"

	"browser/platform/gpu/proto"
)

func TestKHRParallelShaderCompile(t *testing.T) {
	for _, ver := range []Version{WebGL1, WebGL2} {
		c := newTestCtx(t, ver, 4, 4)
		exts := c.GetSupportedExtensions()
		if !slices.Contains(exts, "KHR_parallel_shader_compile") {
			t.Fatalf("v%d: KHR_parallel_shader_compile missing from GetSupportedExtensions", ver)
		}
		vs := c.CreateShader(VERTEX_SHADER)
		fs := c.CreateShader(FRAGMENT_SHADER)
		c.ShaderSource(vs, `attribute vec4 a; void main() { gl_Position = a; }`)
		c.ShaderSource(fs, `precision mediump float; void main() { gl_FragColor = vec4(1.0); }`)
		p := c.CreateProgram()
		c.AttachShader(p, vs)
		c.AttachShader(p, fs)

		// Before enabling the extension: INVALID_ENUM.
		if got := c.GetShaderParameter(vs, COMPLETION_STATUS_KHR); got != nil {
			t.Fatalf("v%d: before ext shader param = %v want nil", ver, got)
		}
		expectErr(t, c, INVALID_ENUM, "shader COMPLETION_STATUS_KHR before ext")
		if got := c.GetProgramParameter(p, COMPLETION_STATUS_KHR); got != nil {
			t.Fatalf("v%d: before ext program param = %v want nil", ver, got)
		}
		expectErr(t, c, INVALID_ENUM, "program COMPLETION_STATUS_KHR before ext")

		// Enable extension (case-insensitive).
		if got := c.GetExtension("khr_parallel_shader_compile"); got != "KHR_parallel_shader_compile" {
			t.Fatalf("v%d: GetExtension = %q", ver, got)
		}
		// Initial value before compile/link is true per spec.
		if got := c.GetShaderParameter(vs, COMPLETION_STATUS_KHR); got != true {
			t.Fatalf("v%d: uncompiled shader COMPLETION_STATUS_KHR = %v want true", ver, got)
		}
		if got := c.GetProgramParameter(p, COMPLETION_STATUS_KHR); got != true {
			t.Fatalf("v%d: unlinked program COMPLETION_STATUS_KHR = %v want true", ver, got)
		}
		c.CompileShader(vs)
		c.CompileShader(fs)
		c.LinkProgram(p)
		if got := c.GetShaderParameter(vs, COMPLETION_STATUS_KHR); got != true {
			t.Fatalf("v%d: compiled shader COMPLETION_STATUS_KHR = %v want true", ver, got)
		}
		if got := c.GetProgramParameter(p, COMPLETION_STATUS_KHR); got != true {
			t.Fatalf("v%d: linked program COMPLETION_STATUS_KHR = %v want true", ver, got)
		}
		expectErr(t, c, NO_ERROR, "after compile/link")

		// Context lost returns nil.
		c.LoseContext()
		if got := c.GetShaderParameter(vs, COMPLETION_STATUS_KHR); got != nil {
			t.Fatalf("v%d: lost shader param = %v want nil", ver, got)
		}
		if got := c.GetProgramParameter(p, COMPLETION_STATUS_KHR); got != nil {
			t.Fatalf("v%d: lost program param = %v want nil", ver, got)
		}
	}
}

func TestOESFBORenderMipmap(t *testing.T) {
	// WebGL 2: core feature, extension is not exposed.
	c2 := newTestCtx(t, WebGL2, 4, 4)
	if slices.Contains(c2.GetSupportedExtensions(), "OES_fbo_render_mipmap") {
		t.Fatal("WebGL 2 should not advertise OES_fbo_render_mipmap")
	}
	if got := c2.GetExtension("OES_fbo_render_mipmap"); got != "" {
		t.Fatalf("WebGL 2 GetExtension = %q want empty", got)
	}

	// WebGL 1: advertised and gates non-zero mipmap level attachments.
	c := newTestCtx(t, WebGL1, 4, 4)
	if !slices.Contains(c.GetSupportedExtensions(), "OES_fbo_render_mipmap") {
		t.Fatal("WebGL 1 missing OES_fbo_render_mipmap")
	}
	tx := c.CreateTexture()
	c.BindTexture(TEXTURE_2D, tx)
	c.TexImage2D(TEXTURE_2D, 0, int32(RGBA), 4, 4, 0, RGBA, UNSIGNED_BYTE, nil, 0)
	c.TexImage2D(TEXTURE_2D, 1, int32(RGBA), 2, 2, 0, RGBA, UNSIGNED_BYTE, nil, 0)
	c.TexImage2D(TEXTURE_2D, 2, int32(RGBA), 1, 1, 0, RGBA, UNSIGNED_BYTE, nil, 0)
	fb := c.CreateFramebuffer()
	c.BindFramebuffer(FRAMEBUFFER, fb)

	// Without extension: level 1 is INVALID_VALUE.
	c.FramebufferTexture2D(FRAMEBUFFER, COLOR_ATTACHMENT0, TEXTURE_2D, tx, 1)
	expectErr(t, c, INVALID_VALUE, "level 1 without OES_fbo_render_mipmap")

	// Enable extension: level 1 succeeds and is framebuffer-complete.
	if got := c.GetExtension("oes_fbo_render_mipmap"); got != "OES_fbo_render_mipmap" {
		t.Fatalf("GetExtension = %q", got)
	}
	c.FramebufferTexture2D(FRAMEBUFFER, COLOR_ATTACHMENT0, TEXTURE_2D, tx, 1)
	expectErr(t, c, NO_ERROR, "level 1 with OES_fbo_render_mipmap")
	if st := c.CheckFramebufferStatus(FRAMEBUFFER); st != FRAMEBUFFER_COMPLETE {
		t.Fatalf("status = %#x want FRAMEBUFFER_COMPLETE", st)
	}
	if lvl := c.GetFramebufferAttachmentParameter(FRAMEBUFFER, COLOR_ATTACHMENT0, FRAMEBUFFER_ATTACHMENT_TEXTURE_LEVEL); lvl != int32(1) {
		t.Fatalf("attachment level = %v want 1", lvl)
	}
	c.Viewport(0, 0, 2, 2)
	c.ClearColor(0, 1, 0, 1)
	c.Clear(COLOR_BUFFER_BIT)
	if px := readPixel(t, c, 1, 1); px != [4]byte{0, 255, 0, 255} {
		t.Fatalf("level 1 pixel = %v want green", px)
	}
	// Out-of-range level is still INVALID_VALUE.
	c.FramebufferTexture2D(FRAMEBUFFER, COLOR_ATTACHMENT0, TEXTURE_2D, tx, -1)
	expectErr(t, c, INVALID_VALUE, "negative level")
	c.FramebufferTexture2D(FRAMEBUFFER, COLOR_ATTACHMENT0, TEXTURE_2D, tx, 30)
	expectErr(t, c, INVALID_VALUE, "huge level")

	// GPU mirror: sends OpFramebufferTexture2D with level 1.
	withEmitter(t)
	f := newFakeConn()
	gc := newGPUCtx(t, WebGL1, DefaultAttributes(), f)
	if gc.GetExtension("OES_fbo_render_mipmap") != "OES_fbo_render_mipmap" {
		t.Fatal("GPU WebGL 1 missing OES_fbo_render_mipmap")
	}
	gtx := gc.CreateTexture()
	gc.BindTexture(TEXTURE_2D, gtx)
	gc.TexImage2D(TEXTURE_2D, 0, int32(RGBA), 4, 4, 0, RGBA, UNSIGNED_BYTE, nil, 0)
	gc.TexImage2D(TEXTURE_2D, 1, int32(RGBA), 2, 2, 0, RGBA, UNSIGNED_BYTE, nil, 0)
	gc.TexImage2D(TEXTURE_2D, 2, int32(RGBA), 1, 1, 0, RGBA, UNSIGNED_BYTE, nil, 0)
	gfb := gc.CreateFramebuffer()
	gc.BindFramebuffer(FRAMEBUFFER, gfb)
	gc.FramebufferTexture2D(FRAMEBUFFER, COLOR_ATTACHMENT0, TEXTURE_2D, gtx, 1)
	expectErr(t, gc, NO_ERROR, "GPU level 1")
	gc.ClearColor(0, 0, 1, 1)
	gc.Clear(COLOR_BUFFER_BIT)
	cmds := f.take()
	att := find(cmds, proto.OpFramebufferTexture2D)
	if att == nil || len(att.args) < 5 || att.args[4] != 1 {
		t.Fatalf("GPU OpFramebufferTexture2D = %+v want level 1", att)
	}
}
