package webapi_test

import "testing"

func TestWebGLExtensionsParallelCompileAndFBOMipmap(t *testing.T) {
	e := glEnv(t)
	// WebGL 1: both KHR_parallel_shader_compile and OES_fbo_render_mipmap.
	e.Run(`var gl = c.getContext('webgl');`)
	e.Expect(`gl.COMPLETION_STATUS_KHR === undefined`, "true")
	e.Expect(`gl.getSupportedExtensions().includes('KHR_parallel_shader_compile')`, "true")
	e.Expect(`gl.getSupportedExtensions().includes('OES_fbo_render_mipmap')`, "true")
	e.Expect(`var psc = gl.getExtension('KHR_parallel_shader_compile'); psc !== null && psc.COMPLETION_STATUS_KHR === 0x91B1`, "true")
	e.Expect(`var vs = gl.createShader(gl.VERTEX_SHADER); gl.shaderSource(vs, 'attribute vec4 a; void main(){gl_Position=a;}'); gl.compileShader(vs); gl.getShaderParameter(vs, psc.COMPLETION_STATUS_KHR)`, "true")
	e.Expect(`var fs = gl.createShader(gl.FRAGMENT_SHADER); gl.shaderSource(fs, 'precision mediump float; void main(){gl_FragColor=vec4(1.0);}'); gl.compileShader(fs); var p = gl.createProgram(); gl.attachShader(p, vs); gl.attachShader(p, fs); gl.linkProgram(p); gl.getProgramParameter(p, psc.COMPLETION_STATUS_KHR)`, "true")
	e.Expect(`gl.getExtension('OES_fbo_render_mipmap') !== null`, "true")
	e.Expect(`
		var tx = gl.createTexture();
		gl.bindTexture(gl.TEXTURE_2D, tx);
		gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, 4, 4, 0, gl.RGBA, gl.UNSIGNED_BYTE, null);
		gl.texImage2D(gl.TEXTURE_2D, 1, gl.RGBA, 2, 2, 0, gl.RGBA, gl.UNSIGNED_BYTE, null);
		gl.texImage2D(gl.TEXTURE_2D, 2, gl.RGBA, 1, 1, 0, gl.RGBA, gl.UNSIGNED_BYTE, null);
		var fb = gl.createFramebuffer();
		gl.bindFramebuffer(gl.FRAMEBUFFER, fb);
		gl.framebufferTexture2D(gl.FRAMEBUFFER, gl.COLOR_ATTACHMENT0, gl.TEXTURE_2D, tx, 1);
		gl.getError() === 0 && gl.checkFramebufferStatus(gl.FRAMEBUFFER) === gl.FRAMEBUFFER_COMPLETE
	`, "true")

	// WebGL 2: KHR_parallel_shader_compile present, OES_fbo_render_mipmap absent.
	e.Run(`var d = document.getElementById('d'); var gl2 = d.getContext('webgl2');`)
	e.Expect(`gl2.COMPLETION_STATUS_KHR === undefined`, "true")
	e.Expect(`gl2.getSupportedExtensions().includes('KHR_parallel_shader_compile')`, "true")
	e.Expect(`gl2.getSupportedExtensions().includes('OES_fbo_render_mipmap')`, "false")
	e.Expect(`gl2.getExtension('OES_fbo_render_mipmap')`, "null")
	e.Expect(`var psc2 = gl2.getExtension('KHR_parallel_shader_compile'); psc2 !== null && psc2.COMPLETION_STATUS_KHR === 0x91B1`, "true")
	e.Expect(`var vs2 = gl2.createShader(gl2.VERTEX_SHADER); gl2.getShaderParameter(vs2, psc2.COMPLETION_STATUS_KHR)`, "true")
}
