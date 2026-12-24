package webapi_test

import (
	"image/color"
	"strings"
	"testing"
	"time"

	"browser/webapi"
	"browser/webapi/webapitest"
)

const glPage = `<!doctype html><body><canvas id=c width=32 height=16></canvas><canvas id=d width=8 height=8></canvas>
<img id=xo src="http://other.test/a.png"></body>`

func glEnv(t *testing.T) *webapitest.Env {
	t.Helper()
	e := webapitest.New(t, glPage)
	e.Run(`var c = document.getElementById('c');`)
	return e
}

func TestWebGLGetContext(t *testing.T) {
	e := glEnv(t)
	e.Expect(`var gl = c.getContext('webgl'); gl instanceof WebGLRenderingContext`, "true")
	e.Expect(`c.getContext('webgl') === gl && c.getContext('experimental-webgl') === gl`, "true")
	e.Expect(`c.getContext('webgl2') === null && c.getContext('2d') === null`, "true")
	e.Expect(`gl.canvas === c`, "true")
	e.Expect(`gl.drawingBufferWidth + 'x' + gl.drawingBufferHeight`, "32x16")
	e.Expect(`gl.drawingBufferColorSpace`, "srgb")
	e.Expect(`JSON.stringify(gl.getContextAttributes())`,
		`{"alpha":true,"antialias":false,"depth":true,"desynchronized":false,"failIfMajorPerformanceCaveat":false,"powerPreference":"default","premultipliedAlpha":true,"preserveDrawingBuffer":false,"stencil":false,"xrCompatible":false}`)
	e.Expect(`var d = document.getElementById('d'); var gl2 = d.getContext('webgl2', {antialias: false, stencil: true}); gl2 instanceof WebGL2RenderingContext`, "true")
	e.Expect(`gl2.getContextAttributes().stencil && gl2.getParameter(gl2.STENCIL_BITS)`, "8")
	e.Expect(`document.createElement('canvas').getContext('webgl', {failIfMajorPerformanceCaveat: true})`, "null")
	e.Expect(`var oc = new OffscreenCanvas(4, 4); var og = oc.getContext('webgl2'); og instanceof WebGL2RenderingContext && og.canvas === oc`, "true")
	e.Expect(cvErr(`c.getContext('webgl', {powerPreference: 'fast'})`), "none") // context exists: attributes ignored
	e.Expect(cvErr(`document.createElement('canvas').getContext('webgl', {powerPreference: 'fast'})`), "TypeError")
	// resize follows the canvas
	e.Expect(`c.width = 20; gl.drawingBufferWidth`, "20")
	c := e.Doc.GetElementByID("c")
	if img := e.W.CanvasBitmap(c); img == nil || img.Rect.Dx() != 20 || img.Rect.Dy() != 16 {
		t.Errorf("CanvasBitmap %v", img)
	}
}

func TestWebGLConstantsAndTypes(t *testing.T) {
	e := glEnv(t)
	e.Run(`var gl = c.getContext('webgl');`)
	e.Expect(`WebGLRenderingContext.TRIANGLES === 4 && gl.TRIANGLES === 4 && WebGLRenderingContext.prototype.DEPTH_BUFFER_BIT === 256`, "true")
	e.Expect(`WebGL2RenderingContext.RGBA32F === 0x8814 && WebGLRenderingContext.RGBA32F === undefined`, "true")
	e.Expect(`typeof gl.bindVertexArray`, "undefined")
	e.Expect(`gl.getParameter(gl.VERSION).startsWith('WebGL 1.0')`, "true")
	e.Expect(`var b = gl.createBuffer(); b instanceof WebGLBuffer && b instanceof WebGLObject`, "true")
	e.Expect(`gl.bindBuffer(gl.ARRAY_BUFFER, b); gl.getParameter(gl.ARRAY_BUFFER_BINDING) === b`, "true")
	e.Expect(cvErr(`gl.bindBuffer(gl.ARRAY_BUFFER, {})`), "TypeError")
	e.Expect(cvErr(`gl.attachShader(null, null)`), "TypeError")
	e.Expect(cvErr(`gl.bindBuffer(gl.ARRAY_BUFFER)`), "TypeError")
	e.Expect(cvErr(`new WebGLBuffer()`), "TypeError")
	e.Expect(cvErr(`WebGLRenderingContext.prototype.clear.call({}, 0)`), "TypeError")
	e.Expect(`gl.bindBuffer(gl.ARRAY_BUFFER, null); gl.getError()`, "0")
	e.Expect(`gl.enable(0x1234); gl.getError() === gl.INVALID_ENUM && gl.getError() === 0`, "true")
	e.Expect(`gl.getParameter(gl.VIEWPORT) instanceof Int32Array && gl.getParameter(gl.VIEWPORT).join()`, "0,0,32,16")
	e.Expect(`gl.getParameter(gl.COLOR_CLEAR_VALUE) instanceof Float32Array`, "true")
	e.Expect(`Array.isArray(gl.getParameter(gl.COLOR_WRITEMASK))`, "true")
	e.Expect(`var p = gl.getShaderPrecisionFormat(gl.FRAGMENT_SHADER, gl.HIGH_FLOAT); p.precision + ',' + p.rangeMax`, "23,127")
	e.Expect(`gl.getSupportedExtensions().includes('OES_vertex_array_object')`, "true")
	e.Expect(`var ext = gl.getExtension('oes_vertex_array_object'); ext === gl.getExtension('OES_vertex_array_object') && ext.VERTEX_ARRAY_BINDING_OES`, "34229")
	e.Expect(`var vao = ext.createVertexArrayOES(); ext.bindVertexArrayOES(vao); gl.getParameter(ext.VERTEX_ARRAY_BINDING_OES) === vao`, "true")
	e.Expect(`gl.getExtension('WEBGL_compressed_texture_s3tc')`, "null")
	e.Expect(`gl.bufferData(gl.ARRAY_BUFFER, 8, gl.STATIC_DRAW); gl.getError()`, "1282") // no buffer bound: INVALID_OPERATION
	e.Expect(`gl.bindBuffer(gl.ARRAY_BUFFER, b); gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([1, 2]), gl.STATIC_DRAW); gl.getBufferParameter(gl.ARRAY_BUFFER, gl.BUFFER_SIZE)`, "8")
	e.Expect(`gl.bufferData(gl.ARRAY_BUFFER, null, gl.STATIC_DRAW); gl.getError() === gl.INVALID_VALUE`, "true")
	e.Expect(cvErr(`gl.uniform4fv(null, 5)`), "TypeError")
	e.Expect(cvErr(`gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, {})`), "TypeError")
	e.Expect(cvErr(`gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, 1, 1, 0, gl.RGBA)`), "TypeError")
	e.Expect(cvErr(`gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, document.getElementById('xo'))`), "none")
}

func TestWebGLCrossOriginTexture(t *testing.T) {
	e := glEnv(t)
	xo := e.Doc.GetElementByID("xo")
	e.Images[xo] = solidImage(2, 2, color.RGBA{255, 0, 0, 255})
	e.Run(`var gl = c.getContext('webgl'); gl.bindTexture(gl.TEXTURE_2D, gl.createTexture());`)
	e.Expect(cvErr(`gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, document.getElementById('xo'))`), "SecurityError")
}

// glDrawScript draws a three.js-style scene: a shader program with a
// uniform matrix, an interleaved vertex buffer, an index buffer, a
// texture from ImageData and depth testing.
const glDrawScript = `
var gl = c.getContext('webgl2');
function sh(type, src) {
	const s = gl.createShader(type); gl.shaderSource(s, src); gl.compileShader(s);
	if (!gl.getShaderParameter(s, gl.COMPILE_STATUS)) throw new Error(gl.getShaderInfoLog(s));
	return s;
}
const prog = gl.createProgram();
gl.attachShader(prog, sh(gl.VERTEX_SHADER, ` + "`" + `#version 300 es
precision highp float;
uniform mat4 modelViewMatrix;
uniform mat4 projectionMatrix;
in vec3 position;
in vec2 uv;
out vec2 vUv;
void main() {
	vUv = uv;
	gl_Position = projectionMatrix * modelViewMatrix * vec4(position, 1.0);
}` + "`" + `));
gl.attachShader(prog, sh(gl.FRAGMENT_SHADER, ` + "`" + `#version 300 es
precision highp float;
uniform sampler2D map;
uniform vec3 diffuse;
in vec2 vUv;
out vec4 fragColor;
void main() {
	vec4 t = texture(map, vUv);
	fragColor = vec4(diffuse * t.rgb, t.a);
}` + "`" + `));
gl.linkProgram(prog);
if (!gl.getProgramParameter(prog, gl.LINK_STATUS)) throw new Error(gl.getProgramInfoLog(prog));
gl.useProgram(prog);
const vao = gl.createVertexArray();
gl.bindVertexArray(vao);
// interleaved position (3) + uv (2)
const data = new Float32Array([
	-1, -1, 0,  0, 0,
	 1, -1, 0,  1, 0,
	 1,  1, 0,  1, 1,
	-1,  1, 0,  0, 1]);
const vb = gl.createBuffer();
gl.bindBuffer(gl.ARRAY_BUFFER, vb);
gl.bufferData(gl.ARRAY_BUFFER, data, gl.STATIC_DRAW);
const pos = gl.getAttribLocation(prog, 'position'), uvl = gl.getAttribLocation(prog, 'uv');
gl.enableVertexAttribArray(pos);
gl.vertexAttribPointer(pos, 3, gl.FLOAT, false, 20, 0);
gl.enableVertexAttribArray(uvl);
gl.vertexAttribPointer(uvl, 2, gl.FLOAT, false, 20, 12);
const ib = gl.createBuffer();
gl.bindBuffer(gl.ELEMENT_ARRAY_BUFFER, ib);
gl.bufferData(gl.ELEMENT_ARRAY_BUFFER, new Uint16Array([0, 1, 2, 0, 2, 3]), gl.STATIC_DRAW);
const img = new ImageData(new Uint8ClampedArray([255,255,255,255, 0,0,0,255, 0,0,0,255, 255,255,255,255]), 2, 2);
const tex = gl.createTexture();
gl.activeTexture(gl.TEXTURE0);
gl.bindTexture(gl.TEXTURE_2D, tex);
gl.pixelStorei(gl.UNPACK_FLIP_Y_WEBGL, true);
gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, img);
gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.NEAREST);
gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, gl.NEAREST);
gl.uniform1i(gl.getUniformLocation(prog, 'map'), 0);
gl.uniform3f(gl.getUniformLocation(prog, 'diffuse'), 1, 0.5, 0.25);
const ident = new Float32Array([1,0,0,0, 0,1,0,0, 0,0,1,0, 0,0,0,1]);
gl.uniformMatrix4fv(gl.getUniformLocation(prog, 'modelViewMatrix'), false, ident);
gl.uniformMatrix4fv(gl.getUniformLocation(prog, 'projectionMatrix'), false, ident);
gl.enable(gl.DEPTH_TEST);
gl.viewport(0, 0, gl.drawingBufferWidth, gl.drawingBufferHeight);
gl.clearColor(0, 0, 0, 1);
gl.clear(gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT);
gl.drawElements(gl.TRIANGLES, 6, gl.UNSIGNED_SHORT, 0);
var px = new Uint8Array(4);
function at(x, y) { gl.readPixels(x, y, 1, 1, gl.RGBA, gl.UNSIGNED_BYTE, px); return px.join(); }
`

func TestWebGLDrawEndToEnd(t *testing.T) {
	e := glEnv(t)
	e.Run(glDrawScript)
	e.Expect(`gl.getError()`, "0")
	// ImageData row 0 is the top; with UNPACK_FLIP_Y it becomes the last
	// texture row, so the top-left quadrant (uv y > 0.5) is white.
	e.Expect(`at(2, 12)`, "255,128,64,255")
	e.Expect(`at(2, 2)`, "0,0,0,255")
	e.Expect(`at(28, 2)`, "255,128,64,255")
	e.Expect(`at(28, 12)`, "0,0,0,255")
	e.Expect(`var out = new Uint8Array(32 * 16 * 4); gl.readPixels(0, 0, 32, 16, gl.RGBA, gl.UNSIGNED_BYTE, out); out[3]`, "255")
	e.Expect(`gl.readPixels(0, 0, 1, 1, gl.RGBA, gl.UNSIGNED_BYTE, new Float32Array(4)); gl.getError() === gl.INVALID_OPERATION`, "true")
	e.Expect(cvErr(`gl.readPixels(0, 0, 1, 1, gl.RGBA, gl.UNSIGNED_BYTE)`), "TypeError")
	// the presented frame: top-down, premultiplied
	cn := e.Doc.GetElementByID("c")
	img := e.W.CanvasBitmap(cn)
	if img == nil {
		t.Fatal("no bitmap")
	}
	if o := img.PixOffset(2, 1); img.Pix[o] != 255 || img.Pix[o+1] != 128 {
		t.Errorf("presented top-left %v", img.Pix[o:o+4])
	}
	// toDataURL and drawImage read the drawing buffer, which reads as
	// cleared after a presentation without preserveDrawingBuffer (as in
	// other browsers; CTS context-attribute-preserve-drawing-buffer)
	e.Expect(`c.toDataURL().startsWith('data:image/png;base64,')`, "true")
	e.Expect(`var d2 = document.createElement('canvas'); d2.width = 32; d2.height = 16; var x2 = d2.getContext('2d'); x2.drawImage(c, 0, 0); x2.getImageData(2, 1, 1, 1).data.join()`, "0,0,0,0")
	// drawn again: drawImage sees the new frame
	e.Run(`gl.clear(gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT); gl.drawElements(gl.TRIANGLES, 6, gl.UNSIGNED_SHORT, 0);`)
	e.Expect(`x2.drawImage(c, 0, 0); x2.getImageData(2, 1, 1, 1).data.join()`, "255,128,64,255")
	// after presentation the drawing buffer was cleared (preserveDrawingBuffer false)
	e.W.CanvasBitmap(cn)
	e.Expect(`at(2, 12)`, "0,0,0,0")
}

func TestWebGLContextLostEvents(t *testing.T) {
	e := glEnv(t)
	e.Run(`var gl = c.getContext('webgl'); var log = [];
c.addEventListener('webglcontextlost', ev => { log.push('lost:' + (ev instanceof WebGLContextEvent) + ':' + ev.cancelable); ev.preventDefault(); });
c.addEventListener('webglcontextrestored', ev => { log.push('restored'); });
var lc = gl.getExtension('WEBGL_lose_context'); var buf = gl.createBuffer();
lc.loseContext();`)
	e.Expect(`gl.isContextLost() && gl.getError() === gl.CONTEXT_LOST_WEBGL && gl.getError() === 0`, "true")
	e.Expect(`gl.getParameter(gl.VERSION) === null && gl.createBuffer() !== null && gl.getContextAttributes() === null`, "true")
	e.Expect(`log.join()`, "")
	e.Run(`lc.restoreContext()`)
	e.RunTasks()
	e.Expect(`log.join()`, "lost:true:true,restored")
	e.Expect(`gl.isContextLost() || gl.isBuffer(buf)`, "false")
	e.Expect(`new WebGLContextEvent('x', {statusMessage: 'm'}).statusMessage`, "m")
	// a lost event that is not canceled forbids restoring
	e.Run(`var d = document.getElementById('d'); var g2 = d.getContext('webgl'); var l2 = g2.getExtension('WEBGL_lose_context'); l2.loseContext(); l2.restoreContext();`)
	e.RunTasks()
	e.Expect(`g2.isContextLost()`, "true")
}

func TestWebGLQueriesAfterTask(t *testing.T) {
	e := glEnv(t)
	e.Run(`var gl = c.getContext('webgl2'); var s = gl.fenceSync(gl.SYNC_GPU_COMMANDS_COMPLETE, 0);`)
	e.Expect(`gl.getSyncParameter(s, gl.SYNC_STATUS) === gl.UNSIGNALED && gl.clientWaitSync(s, 0, 0) === gl.TIMEOUT_EXPIRED`, "true")
	e.RunTasks()
	e.Expect(`gl.getSyncParameter(s, gl.SYNC_STATUS) === gl.SIGNALED`, "true")
}

type glOffHost struct {
	*webapitest.Host
}

func (glOffHost) WebGLEnabled() bool { return false }

func TestWebGLKillSwitch(t *testing.T) {
	e := webapitest.New(t, glPage, webapitest.Options{WrapHost: func(h *webapitest.Host) webapi.Host { return glOffHost{h} }})
	e.Run(`var c = document.getElementById('c'); var ev = 0; c.addEventListener('webglcontextcreationerror', () => ev++);`)
	e.Expect(`c.getContext('webgl') === null && ev`, "1")
}

func TestWebGLTransferControlToOffscreen(t *testing.T) {
	e := glEnv(t)
	e.Run(`c.width = 4; c.height = 4; var oc = c.transferControlToOffscreen();
var gl = oc.getContext('webgl'); gl.clearColor(1, 0, 0, 1); gl.clear(gl.COLOR_BUFFER_BIT);`)
	e.Expect(`oc instanceof OffscreenCanvas && oc.width === 4`, "true")
	e.Expect(cvErr(`c.getContext('2d')`), "InvalidStateError")
	e.Expect(cvErr(`c.transferControlToOffscreen()`), "InvalidStateError")
	e.Expect(cvErr(`c.width = 8`), "InvalidStateError")
	e.RunTasks() // the frame is committed to the placeholder after the task
	img := e.W.CanvasBitmap(e.Doc.GetElementByID("c"))
	if img == nil || img.Rect.Dx() != 4 || img.Pix[0] != 255 || img.Pix[3] != 255 {
		t.Fatalf("placeholder bitmap %v", img)
	}
	// presented without preserveDrawingBuffer: the drawing buffer is cleared
	e.Expect(`var px = new Uint8Array(4); gl.readPixels(0, 0, 1, 1, gl.RGBA, gl.UNSIGNED_BYTE, px); px.join()`, "0,0,0,0")
	e.Expect(cvErr(`var d = document.createElement('canvas'); d.getContext('webgl'); d.transferControlToOffscreen()`), "InvalidStateError")
}

func TestWebGLReleasedOnWindowClose(t *testing.T) {
	e := glEnv(t)
	e.Run(`var gl = c.getContext('webgl2');
var oc = new OffscreenCanvas(64, 64), gl2 = oc.getContext('webgl');
gl.bindBuffer(gl.ARRAY_BUFFER, gl.createBuffer());
gl.bufferData(gl.ARRAY_BUFFER, 1 << 20, gl.STATIC_DRAW);
var t = gl.createTexture(); gl.bindTexture(gl.TEXTURE_2D, t);
gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, 256, 256, 0, gl.RGBA, gl.UNSIGNED_BYTE, null);`)
	used, live := e.W.WebGLMemory()
	if used < 1<<20 || live != 2 {
		t.Fatalf("before Close: used %d live %d", used, live)
	}
	e.W.Close()
	if used, live := e.W.WebGLMemory(); used != 0 || live != 0 {
		t.Errorf("after Close: used %d live %d", used, live)
	}
}

func TestWebGLLossEventFromAbuse(t *testing.T) {
	webapi.WebGLDrawDeadline = 50 * time.Millisecond
	defer func() { webapi.WebGLDrawDeadline = 0 }()
	e := glEnv(t)
	e.Run(`var gl = c.getContext('webgl2'); var log = [];
c.addEventListener('webglcontextlost', ev => log.push('lost'));
function sh(type, src) { const s = gl.createShader(type); gl.shaderSource(s, src); gl.compileShader(s); return s; }
var p = gl.createProgram();
gl.attachShader(p, sh(gl.VERTEX_SHADER, '#version 300 es\nin vec2 a; void main() { gl_Position = vec4(a, 0, 1); }'));
gl.attachShader(p, sh(gl.FRAGMENT_SHADER, '#version 300 es\nprecision highp float; uniform int n; out vec4 o; void main() { float x = 0.0; for (int i = 0; i < n; i++) { x += sin(x); } o = vec4(x); }'));
gl.linkProgram(p); gl.useProgram(p);
gl.uniform1i(gl.getUniformLocation(p, 'n'), 2147483647);
gl.bindBuffer(gl.ARRAY_BUFFER, gl.createBuffer());
gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 3, -1, -1, 3]), gl.STATIC_DRAW);
gl.enableVertexAttribArray(0); gl.vertexAttribPointer(0, 2, gl.FLOAT, false, 0, 0);
for (let i = 0; i < 4; i++) gl.drawArrays(gl.TRIANGLES, 0, 3);`)
	e.Expect(`gl.isContextLost()`, "true")
	e.RunTasks()
	e.Expect(`log.join()`, "lost")
	if !strings.Contains(e.ConsoleText(), "CONTEXT_LOST_WEBGL") {
		t.Errorf("no console warning: %q", e.ConsoleText())
	}
}

// A lost context on an oversized canvas must not allocate the canvas size
// when snapshotted.
func TestWebGLLostSnapshotHugeCanvas(t *testing.T) {
	e := glEnv(t)
	e.Run(`var h = document.createElement('canvas'); h.width = 100000; h.height = 100000;
var hg = h.getContext('webgl'); hg.getExtension('WEBGL_lose_context').loseContext();
var u = h.toDataURL();
var t2 = document.createElement('canvas').getContext('2d'); t2.drawImage(h, 0, 0);`)
	e.Expect(`hg.isContextLost() && hg.drawingBufferWidth <= 4096`, "true")
}
