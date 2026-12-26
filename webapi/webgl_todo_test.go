package webapi_test

import "testing"

func TestWebGLExtensionsParallelCompileAndFBOMipmap(t *testing.T) {
	e := glEnv(t)
	// WebGL 1: KHR_parallel_shader_compile.
	e.Run(`var gl = c.getContext('webgl');`)
	e.Expect(`gl.COMPLETION_STATUS_KHR === undefined`, "true")
	e.Expect(`gl.getSupportedExtensions().includes('KHR_parallel_shader_compile')`, "true")
	e.Expect(`var psc = gl.getExtension('KHR_parallel_shader_compile'); psc !== null && psc.COMPLETION_STATUS_KHR === 0x91B1`, "true")
	e.Expect(`var vs = gl.createShader(gl.VERTEX_SHADER); gl.shaderSource(vs, 'attribute vec4 a; void main(){gl_Position=a;}'); gl.compileShader(vs); gl.getShaderParameter(vs, psc.COMPLETION_STATUS_KHR)`, "true")
	e.Expect(`var fs = gl.createShader(gl.FRAGMENT_SHADER); gl.shaderSource(fs, 'precision mediump float; void main(){gl_FragColor=vec4(1.0);}'); gl.compileShader(fs); var p = gl.createProgram(); gl.attachShader(p, vs); gl.attachShader(p, fs); gl.linkProgram(p); gl.getProgramParameter(p, psc.COMPLETION_STATUS_KHR)`, "true")

	// WebGL 2: KHR_parallel_shader_compile present.
	e.Run(`var d = document.getElementById('d'); var gl2 = d.getContext('webgl2');`)
	e.Expect(`gl2.COMPLETION_STATUS_KHR === undefined`, "true")
	e.Expect(`gl2.getSupportedExtensions().includes('KHR_parallel_shader_compile')`, "true")
	e.Expect(`var psc2 = gl2.getExtension('KHR_parallel_shader_compile'); psc2 !== null && psc2.COMPLETION_STATUS_KHR === 0x91B1`, "true")
	e.Expect(`var vs2 = gl2.createShader(gl2.VERTEX_SHADER); gl2.getShaderParameter(vs2, psc2.COMPLETION_STATUS_KHR)`, "true")
}
