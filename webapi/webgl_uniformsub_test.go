package webapi_test

import (
	"testing"
	"time"
)

const uniformSubShaders = `
var vs = gl.createShader(gl.VERTEX_SHADER);
gl.shaderSource(vs, '#version 300 es\nuniform vec4 u4; uniform mat3 m3; uniform ivec2 i2; uniform uvec2 w2; uniform mat2x3 m23;\nvoid main(){ gl_Position = u4 + vec4(m3[0], 0.0) + vec4(float(i2.x), float(w2.y), 0.0, 0.0) + vec4(m23[1], 0.0); }');
gl.compileShader(vs);
var fs = gl.createShader(gl.FRAGMENT_SHADER);
gl.shaderSource(fs, '#version 300 es\nprecision mediump float; out vec4 o; void main(){ o = vec4(1); }');
gl.compileShader(fs);
var prog = gl.createProgram(); gl.attachShader(prog, vs); gl.attachShader(prog, fs); gl.linkProgram(prog); gl.useProgram(prog);
var L = function(n) { return gl.getUniformLocation(prog, n); };
`

// TestWebGLUniformSubWindow checks the WebGL 2 (srcOffset, srcLength)
// overloads of uniform*v with a view of a large heap, the way
// WebAssembly toolkits call them: only the window is used, the bounds
// are checked, and a heap-sized view no longer costs a full conversion.
func TestWebGLUniformSubWindow(t *testing.T) {
	e := glEnv(t)
	e.Run(`var gl = document.getElementById('d').getContext('webgl2');` + uniformSubShaders)
	e.Expect(`gl.getProgramParameter(prog, gl.LINK_STATUS)`, "true")
	e.Run(`var heap = new Float32Array(1 << 22); for (var k = 0; k < 16; k++) heap[1000 + k] = k + 1;
var iheap = new Int32Array(1 << 22); iheap[500] = 7; iheap[501] = -3;
var uheap = new Uint32Array(1 << 22); uheap[600] = 9; uheap[601] = 4000000000;`)
	e.Expect(`gl.uniform4fv(L('u4'), heap, 1000, 4); gl.getError() + ':' + Array.from(gl.getUniform(prog, L('u4'))).join()`, "0:1,2,3,4")
	e.Expect(`gl.uniformMatrix3fv(L('m3'), false, heap, 1003, 9); gl.getError() + ':' + Array.from(gl.getUniform(prog, L('m3'))).join()`, "0:4,5,6,7,8,9,10,11,12")
	e.Expect(`gl.uniformMatrix2x3fv(L('m23'), false, heap, 1001, 6); gl.getError() + ':' + Array.from(gl.getUniform(prog, L('m23'))).join()`, "0:2,3,4,5,6,7")
	e.Expect(`gl.uniform2iv(L('i2'), iheap, 500, 2); gl.getError() + ':' + Array.from(gl.getUniform(prog, L('i2'))).join()`, "0:7,-3")
	e.Expect(`gl.uniform2uiv(L('w2'), uheap, 600, 2); gl.getError() + ':' + Array.from(gl.getUniform(prog, L('w2'))).join()`, "0:9,4000000000")
	// srcLength 0 means "to the end"; offset past the end and windows
	// past the end are INVALID_VALUE and leave the uniform unchanged
	e.Expect(`gl.uniform4fv(L('u4'), heap.subarray(0, 1004), 1000); gl.getError() + ':' + Array.from(gl.getUniform(prog, L('u4'))).join()`, "0:1,2,3,4")
	e.Expect(`gl.uniform4fv(L('u4'), heap, heap.length + 1, 4); gl.getError() === gl.INVALID_VALUE`, "true")
	e.Expect(`gl.uniform4fv(L('u4'), heap, heap.length - 2, 4); gl.getError() === gl.INVALID_VALUE`, "true")
	e.Expect(`gl.uniform2iv(L('i2'), iheap, iheap.length - 1, 2); gl.getError() === gl.INVALID_VALUE`, "true")
	e.Expect(`gl.uniform2uiv(L('w2'), uheap, uheap.length + 5, 0); gl.getError() === gl.INVALID_VALUE`, "true")
	e.Expect(`Array.from(gl.getUniform(prog, L('u4'))).join()`, "1,2,3,4")
	// plain arrays still work through the sequence path
	e.Expect(`gl.uniform4fv(L('u4'), [9, 8, 7, 6, 5], 1, 4); gl.getError() + ':' + Array.from(gl.getUniform(prog, L('u4'))).join()`, "0:8,7,6,5")
	// a 16 MB heap view with a 4-element window, many times: before the
	// fix this converted the whole view on every call (minutes)
	start := time.Now()
	e.Run(`for (var r = 0; r < 2000; r++) gl.uniform4fv(L('u4'), heap, 1000, 4);`)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("2000 windowed uniform4fv calls on a 16 MB view took %v", d)
	}
}

// TestWebGL1UniformNoWindow checks that WebGL 1 uniform*v still take the
// whole array (no srcOffset overload).
func TestWebGL1UniformNoWindow(t *testing.T) {
	e := glEnv(t)
	e.Run(`var gl = c.getContext('webgl');
var vs = gl.createShader(gl.VERTEX_SHADER); gl.shaderSource(vs, 'uniform vec4 u4; void main(){ gl_Position = u4; }'); gl.compileShader(vs);
var fs = gl.createShader(gl.FRAGMENT_SHADER); gl.shaderSource(fs, 'void main(){ gl_FragColor = vec4(1); }'); gl.compileShader(fs);
var prog = gl.createProgram(); gl.attachShader(prog, vs); gl.attachShader(prog, fs); gl.linkProgram(prog); gl.useProgram(prog);`)
	e.Expect(`var l = gl.getUniformLocation(prog, 'u4'); gl.uniform4fv(l, new Float32Array([1, 2, 3, 4]), 99, 99); gl.getError() + ':' + Array.from(gl.getUniform(prog, l)).join()`, "0:1,2,3,4")
}
