package webgl

import (
	"image"
	"runtime"
	"testing"
	"time"
)

// Regression tests for the security review of the WebGL package.

// Instanced draws must not amplify a small index buffer into a huge raster
// index list (prims x instances).
func TestSecInstancedIndexAmplification(t *testing.T) {
	c := newTestCtx(t, WebGL2, 8, 8)
	c.SetDrawDeadline(300 * time.Millisecond)
	p := mustProgram(t, c, `#version 300 es
in vec4 a; void main() { gl_Position = a; }`, `#version 300 es
precision mediump float; out vec4 o; void main() { o = vec4(1.0); }`)
	c.UseProgram(p)
	eb := c.CreateBuffer()
	c.BindBuffer(ELEMENT_ARRAY_BUFFER, eb)
	c.BufferData(ELEMENT_ARRAY_BUFFER, &View{Bytes: make([]byte, 49152), Type: ViewUint8}, STATIC_DRAW, 0, 0)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	c.DrawElementsInstanced(TRIANGLES, 49152, UNSIGNED_BYTE, 0, 65536)
	runtime.ReadMemStats(&after)
	if d := after.TotalAlloc - before.TotalAlloc; d > 512<<20 {
		t.Errorf("draw allocated %d MiB", d>>20)
	}
	if n := cap(c.pipe.idx); n > 2*maxGroupIndices {
		t.Errorf("raster index list holds %d entries", n)
	}
}

// The transform feedback room check must not overflow.
func TestSecTFRoomOverflow(t *testing.T) {
	c := newTestCtx(t, WebGL2, 4, 4)
	vs := `#version 300 es
in vec4 x; out vec4 y; void main() { y = x; gl_Position = vec4(0.0); }`
	fs := `#version 300 es
precision mediump float; out vec4 o; void main() { o = vec4(1.0); }`
	v := c.CreateShader(VERTEX_SHADER)
	c.ShaderSource(v, vs)
	c.CompileShader(v)
	f := c.CreateShader(FRAGMENT_SHADER)
	c.ShaderSource(f, fs)
	c.CompileShader(f)
	p := c.CreateProgram()
	c.AttachShader(p, v)
	c.AttachShader(p, f)
	c.TransformFeedbackVaryings(p, []string{"y"}, INTERLEAVED_ATTRIBS)
	c.LinkProgram(p)
	c.UseProgram(p)
	out := c.CreateBuffer()
	c.BindBufferBase(TRANSFORM_FEEDBACK_BUFFER, 0, out)
	c.BufferDataSize(TRANSFORM_FEEDBACK_BUFFER, 16, STREAM_READ)
	c.Enable(RASTERIZER_DISCARD)
	c.BeginTransformFeedback(POINTS)
	expectErr(t, c, NO_ERROR, "setup")
	c.DrawArraysInstanced(POINTS, 0, 1<<30, 1<<30) // 2^60 vertices x 16 bytes wraps to 0
	expectErr(t, c, INVALID_OPERATION, "tf overflow")
}

// Tightly packed 2_10_10_10 attributes are 4 bytes per vertex.
func TestSecPackedAttribStride(t *testing.T) {
	c := newTestCtx(t, WebGL2, 4, 4)
	p := mustProgram(t, c, `#version 300 es
in vec4 a; void main() { gl_Position = a; gl_PointSize = 1.0; }`, `#version 300 es
precision mediump float; out vec4 o; void main() { o = vec4(1.0); }`)
	c.UseProgram(p)
	b := c.CreateBuffer()
	c.BindBuffer(ARRAY_BUFFER, b)
	c.BufferData(ARRAY_BUFFER, &View{Bytes: make([]byte, 12), Type: ViewUint8}, STATIC_DRAW, 0, 0)
	c.EnableVertexAttribArray(0)
	c.VertexAttribPointer(0, 4, INT_2_10_10_10_REV, true, 0, 0)
	c.DrawArrays(POINTS, 0, 3)
	expectErr(t, c, NO_ERROR, "3 packed vertices in 12 bytes")
	c.DrawArrays(POINTS, 0, 4)
	expectErr(t, c, INVALID_OPERATION, "4 packed vertices in 12 bytes")
}

// Negative dimensions are INVALID_VALUE (not "use the source size").
func TestSecSourceNegativeSize(t *testing.T) {
	c := newTestCtx(t, WebGL2, 4, 4)
	c.BindTexture(TEXTURE_2D, c.CreateTexture())
	src := &Source{Img: image.NewRGBA(image.Rect(0, 0, 4, 4))}
	c.TexImage2DSource(TEXTURE_2D, 0, int32(RGBA), -1, 4, 0, RGBA, UNSIGNED_BYTE, src)
	expectErr(t, c, INVALID_VALUE, "negative width")
	c.TexImage2DSource(TEXTURE_2D, 0, int32(RGBA), 4, 4, 0, RGBA, UNSIGNED_BYTE, src)
	expectErr(t, c, NO_ERROR, "explicit size")
	c.TexSubImage2DSource(TEXTURE_2D, 0, 0, 0, 2, -2, RGBA, UNSIGNED_BYTE, src)
	expectErr(t, c, INVALID_VALUE, "negative sub height")
	src.SourceSize = true
	c.TexSubImage2DSource(TEXTURE_2D, 0, 0, 0, -1, -1, RGBA, UNSIGNED_BYTE, src)
	expectErr(t, c, NO_ERROR, "source size")
}

// Restoring a context disables the extensions enabled before the loss.
func TestSecRestoreClearsExtensions(t *testing.T) {
	c := newTestCtx(t, WebGL1, 4, 4)
	if c.GetExtension("OES_texture_float") == "" || c.GetExtension("WEBGL_lose_context") == "" {
		t.Fatal("extensions unsupported")
	}
	c.LoseContext()
	if !c.RestoreContext() {
		t.Fatal("restore failed")
	}
	if c.ExtensionEnabled("OES_texture_float") {
		t.Error("OES_texture_float still enabled after restore")
	}
	if !c.ExtensionEnabled("WEBGL_lose_context") {
		t.Error("WEBGL_lose_context must stay usable")
	}
}

// Shader machines are charged, and a loss frees them and the pipeline
// scratch (including the last draw's texture bindings).
func TestSecLossFreesMachinesAndScratch(t *testing.T) {
	c := newTestCtx(t, WebGL2, 8, 8)
	p := mustProgram(t, c, `#version 300 es
in vec4 a; void main() { gl_Position = a; }`, `#version 300 es
precision mediump float; uniform sampler2D s; float big[2048]; out vec4 o;
void main() { for (int i = 0; i < 2048; i++) big[i] = float(i); o = texture(s, vec2(0.5)) + vec4(big[int(gl_FragCoord.x)]); }`)
	c.UseProgram(p)
	tx := c.CreateTexture()
	c.BindTexture(TEXTURE_2D, tx)
	c.TexImage2D(TEXTURE_2D, 0, int32(RGBA), 64, 64, 0, RGBA, UNSIGNED_BYTE, nil, 0)
	before := c.Charged()
	c.VertexAttribf(0, []float32{0, 0, 0, 1})
	c.DrawArrays(TRIANGLES, 0, 3)
	expectErr(t, c, NO_ERROR, "draw")
	lp := p.linked
	if lp.machBytes == 0 || c.Charged() < before+lp.machBytes {
		t.Errorf("machines uncharged: %d bytes, charged %d -> %d", lp.machBytes, before, c.Charged())
	}
	c.LoseContext()
	if lp.vsM != nil || lp.fsM != nil || lp.machBytes != 0 {
		t.Error("machines kept after loss")
	}
	if c.pipe.bounds != nil || c.pipe.idx != nil || c.pipe.rast != nil {
		t.Error("pipeline scratch kept after loss")
	}
	if c.Charged() != 0 {
		t.Errorf("charged %d after loss", c.Charged())
	}
}

// gl_DepthRange reads the DepthRange state.
func TestSecDepthRangeUniform(t *testing.T) {
	c := newTestCtx(t, WebGL1, 4, 4)
	p := mustProgram(t, c, `attribute vec4 a; void main() { gl_Position = a; }`,
		`precision mediump float; void main() { gl_FragColor = vec4(gl_DepthRange.near, gl_DepthRange.far, gl_DepthRange.diff, 1.0); }`)
	c.UseProgram(p)
	b := c.CreateBuffer()
	c.BindBuffer(ARRAY_BUFFER, b)
	c.BufferData(ARRAY_BUFFER, f32View(-1, -1, 3, -1, -1, 3), STATIC_DRAW, 0, 0)
	c.EnableVertexAttribArray(0)
	c.VertexAttribPointer(0, 2, FLOAT, false, 0, 0)
	c.DepthRange(0.25, 0.75)
	c.DrawArrays(TRIANGLES, 0, 3)
	if got := readPixel(t, c, 1, 1); !near(got, [4]byte{64, 191, 128, 255}, 2) {
		t.Errorf("gl_DepthRange = %v", got)
	}
}

// Closing the window releases its contexts and returns the page budget.
func TestSecPageReleaseAll(t *testing.T) {
	pg := NewPage(0)
	var ctxs []*Context
	for i := 0; i < 3; i++ {
		c, err := New(Options{Version: WebGL2, Attributes: DefaultAttributes(), Width: 64, Height: 64, Page: pg})
		if err != nil {
			t.Fatal(err)
		}
		b := c.CreateBuffer()
		c.BindBuffer(ARRAY_BUFFER, b)
		c.BufferDataSize(ARRAY_BUFFER, 1<<20, STATIC_DRAW)
		ctxs = append(ctxs, c)
	}
	if pg.Used() < 3<<20 || pg.Live() != 3 {
		t.Fatalf("before: used %d live %d", pg.Used(), pg.Live())
	}
	pg.ReleaseAll()
	if pg.Used() != 0 || pg.Live() != 0 {
		t.Errorf("after: used %d live %d", pg.Used(), pg.Live())
	}
	for _, c := range ctxs {
		if !c.IsContextLost() {
			t.Error("context not lost")
		}
	}
	if _, err := New(Options{Version: WebGL1, Attributes: DefaultAttributes(), Width: 2, Height: 2, Page: pg}); err == nil {
		t.Error("context created on a closed page")
	}
}

// drawElementsInstanced with no instances skips the index range check, so
// it must not scan the (too short) index buffer either.
func TestSecZeroInstanceIndexScan(t *testing.T) {
	c := newTestCtx(t, WebGL2, 4, 4)
	p := mustProgram(t, c, `#version 300 es
in vec4 a; void main() { gl_Position = a; }`, `#version 300 es
precision mediump float; out vec4 o; void main() { o = vec4(1.0); }`)
	c.UseProgram(p)
	eb := c.CreateBuffer()
	c.BindBuffer(ELEMENT_ARRAY_BUFFER, eb)
	c.BufferData(ELEMENT_ARRAY_BUFFER, &View{Bytes: make([]byte, 9), Type: ViewUint8}, STATIC_DRAW, 0, 0)
	c.DrawElementsInstanced(TRIANGLES, 10000, UNSIGNED_BYTE, 0, 0)
	if c.IsContextLost() {
		t.Fatalf("context lost: %s", c.LossDetail())
	}
	if e := c.GetError(); e != NO_ERROR {
		t.Errorf("error %#x", e)
	}
}
