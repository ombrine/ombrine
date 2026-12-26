package webgl

import (
	"slices"
	"testing"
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
