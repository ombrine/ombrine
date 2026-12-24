package webgl

import (
	"encoding/binary"
	"math"
	"testing"
	"time"
)

func newTestCtx(t *testing.T, v Version, w, h int) *Context {
	t.Helper()
	a := DefaultAttributes()
	c, err := New(Options{Version: v, Attributes: a, Width: w, Height: h, Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func f32View(vals ...float32) *View {
	b := make([]byte, 4*len(vals))
	for i, v := range vals {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(v))
	}
	return &View{Bytes: b, Type: ViewFloat32}
}

func u16View(vals ...uint16) *View {
	b := make([]byte, 2*len(vals))
	for i, v := range vals {
		binary.LittleEndian.PutUint16(b[2*i:], v)
	}
	return &View{Bytes: b, Type: ViewUint16}
}

func mustProgram(t *testing.T, c *Context, vs, fs string) *Program {
	t.Helper()
	v := c.CreateShader(VERTEX_SHADER)
	c.ShaderSource(v, vs)
	c.CompileShader(v)
	if ok, _ := c.GetShaderParameter(v, COMPILE_STATUS).(bool); !ok {
		log, _ := c.GetShaderInfoLog(v)
		t.Fatalf("vertex shader: %s", log)
	}
	f := c.CreateShader(FRAGMENT_SHADER)
	c.ShaderSource(f, fs)
	c.CompileShader(f)
	if ok, _ := c.GetShaderParameter(f, COMPILE_STATUS).(bool); !ok {
		log, _ := c.GetShaderInfoLog(f)
		t.Fatalf("fragment shader: %s", log)
	}
	p := c.CreateProgram()
	c.AttachShader(p, v)
	c.AttachShader(p, f)
	c.LinkProgram(p)
	if ok, _ := c.GetProgramParameter(p, LINK_STATUS).(bool); !ok {
		log, _ := c.GetProgramInfoLog(p)
		t.Fatalf("link: %s", log)
	}
	return p
}

func readPixel(t *testing.T, c *Context, x, y int32) [4]byte {
	t.Helper()
	var b [4]byte
	c.ReadPixels(x, y, 1, 1, RGBA, UNSIGNED_BYTE, &View{Bytes: b[:], Type: ViewUint8}, 0)
	return b
}

func expectErr(t *testing.T, c *Context, want uint32, what string) {
	t.Helper()
	if e := c.GetError(); e != want {
		t.Errorf("%s: error 0x%x, want 0x%x", what, e, want)
	}
}

func near(a, b [4]byte, tol int) bool {
	for i := range a {
		d := int(a[i]) - int(b[i])
		if d < -tol || d > tol {
			return false
		}
	}
	return true
}

func TestClearAndReadPixels(t *testing.T) {
	for _, v := range []Version{WebGL1, WebGL2} {
		c := newTestCtx(t, v, 16, 8)
		if w, h := c.DrawingBufferSize(); w != 16 || h != 8 {
			t.Fatalf("drawing buffer %dx%d", w, h)
		}
		c.ClearColor(1, 0.5, 0, 1)
		c.Clear(COLOR_BUFFER_BIT)
		expectErr(t, c, NO_ERROR, "clear")
		if p := readPixel(t, c, 3, 3); !near(p, [4]byte{255, 128, 0, 255}, 1) {
			t.Errorf("v%d pixel %v", v, p)
		}
		// out of bounds parts are left untouched
		buf := make([]byte, 4*4)
		for i := range buf {
			buf[i] = 7
		}
		c.ReadPixels(15, 7, 2, 2, RGBA, UNSIGNED_BYTE, &View{Bytes: buf, Type: ViewUint8}, 0)
		expectErr(t, c, NO_ERROR, "readPixels oob")
		if buf[0] != 255 || buf[4] != 7 || buf[8] != 7 {
			t.Errorf("robust readPixels: %v", buf)
		}
		// scissored clear
		c.Enable(SCISSOR_TEST)
		c.Scissor(0, 0, 2, 2)
		c.ClearColor(0, 0, 1, 1)
		c.Clear(COLOR_BUFFER_BIT)
		c.Disable(SCISSOR_TEST)
		if p := readPixel(t, c, 1, 1); p != [4]byte{0, 0, 255, 255} {
			t.Errorf("scissor inside %v", p)
		}
		if p := readPixel(t, c, 5, 5); !near(p, [4]byte{255, 128, 0, 255}, 1) {
			t.Errorf("scissor outside %v", p)
		}
		// view type mismatch
		c.ReadPixels(0, 0, 1, 1, RGBA, UNSIGNED_BYTE, &View{Bytes: make([]byte, 16), Type: ViewFloat32}, 0)
		expectErr(t, c, INVALID_OPERATION, "readPixels view type")
		c.ReadPixels(0, 0, 2, 2, RGBA, UNSIGNED_BYTE, &View{Bytes: make([]byte, 8), Type: ViewUint8}, 0)
		expectErr(t, c, INVALID_OPERATION, "readPixels too small")
	}
}

const triVS = `attribute vec2 p; void main() { gl_Position = vec4(p, 0.0, 1.0); }`
const triFS = `precision mediump float; uniform vec4 col; void main() { gl_FragColor = col; }`

func TestTriangle(t *testing.T) {
	for _, v := range []Version{WebGL1, WebGL2} {
		c := newTestCtx(t, v, 32, 32)
		p := mustProgram(t, c, triVS, triFS)
		c.UseProgram(p)
		b := c.CreateBuffer()
		c.BindBuffer(ARRAY_BUFFER, b)
		c.BufferData(ARRAY_BUFFER, f32View(-1, -1, 1, -1, -1, 1), STATIC_DRAW, 0, 0)
		loc := c.GetAttribLocation(p, "p")
		if loc < 0 {
			t.Fatal("no attribute p")
		}
		c.EnableVertexAttribArray(uint32(loc))
		c.VertexAttribPointer(uint32(loc), 2, FLOAT, false, 0, 0)
		c.Uniformf(c.GetUniformLocation(p, "col"), 4, []float32{0, 1, 0, 1}, false)
		c.DrawArrays(TRIANGLES, 0, 3)
		expectErr(t, c, NO_ERROR, "draw")
		if px := readPixel(t, c, 4, 4); px != [4]byte{0, 255, 0, 255} {
			t.Errorf("v%d inside %v", v, px)
		}
		if px := readPixel(t, c, 28, 28); px != [4]byte{0, 0, 0, 0} {
			t.Errorf("v%d outside %v", v, px)
		}
		// out of range vertex fetch
		c.DrawArrays(TRIANGLES, 1, 3)
		expectErr(t, c, INVALID_OPERATION, "draw past buffer end")
		// indexed with out-of-range index
		eb := c.CreateBuffer()
		c.BindBuffer(ELEMENT_ARRAY_BUFFER, eb)
		c.BufferData(ELEMENT_ARRAY_BUFFER, u16View(0, 1, 3), STATIC_DRAW, 0, 0)
		c.DrawElements(TRIANGLES, 3, UNSIGNED_SHORT, 0)
		expectErr(t, c, INVALID_OPERATION, "index out of range")
		c.BufferSubData(ELEMENT_ARRAY_BUFFER, 4, u16View(2), 0, 0)
		c.DrawElements(TRIANGLES, 3, UNSIGNED_SHORT, 0)
		expectErr(t, c, NO_ERROR, "index fixed")
		c.DrawElements(TRIANGLES, 3, UNSIGNED_SHORT, 1)
		expectErr(t, c, INVALID_OPERATION, "misaligned offset")
		// presentation: premultiplied, top-down
		img := c.Present()
		if img == nil || img.Rect.Dx() != 32 {
			t.Fatal("present")
		}
		if o := img.PixOffset(4, 27); img.Pix[o+1] != 255 {
			t.Errorf("present row order: %v", img.Pix[o:o+4])
		}
		// preserveDrawingBuffer false: cleared before next use
		if px := readPixel(t, c, 4, 4); px != [4]byte{0, 0, 0, 0} {
			t.Errorf("after present %v", px)
		}
	}
}

func TestTexturedQuadAndDepthBlend(t *testing.T) {
	c := newTestCtx(t, WebGL2, 8, 8)
	vs := `#version 300 es
in vec2 p; out vec2 uv;
void main() { uv = p * 0.5 + 0.5; gl_Position = vec4(p, 0.5, 1.0); }`
	fs := `#version 300 es
precision mediump float;
in vec2 uv; uniform sampler2D s; out vec4 o;
void main() { o = texture(s, uv); }`
	p := mustProgram(t, c, vs, fs)
	c.UseProgram(p)
	b := c.CreateBuffer()
	c.BindBuffer(ARRAY_BUFFER, b)
	c.BufferData(ARRAY_BUFFER, f32View(-1, -1, 1, -1, -1, 1, 1, 1), STATIC_DRAW, 0, 0)
	c.EnableVertexAttribArray(0)
	c.VertexAttribPointer(0, 2, FLOAT, false, 0, 0)
	tx := c.CreateTexture()
	c.BindTexture(TEXTURE_2D, tx)
	px := []byte{255, 0, 0, 255, 0, 255, 0, 255, 0, 0, 255, 255, 255, 255, 255, 255}
	c.TexImage2D(TEXTURE_2D, 0, RGBA, 2, 2, 0, RGBA, UNSIGNED_BYTE, &View{Bytes: px, Type: ViewUint8}, 0)
	c.TexParameteri(TEXTURE_2D, TEXTURE_MIN_FILTER, NEAREST)
	c.TexParameteri(TEXTURE_2D, TEXTURE_MAG_FILTER, NEAREST)
	expectErr(t, c, NO_ERROR, "texture setup")
	c.DrawArrays(TRIANGLE_STRIP, 0, 4)
	expectErr(t, c, NO_ERROR, "draw")
	if got := readPixel(t, c, 1, 1); got != [4]byte{255, 0, 0, 255} {
		t.Errorf("bottom-left texel %v", got)
	}
	if got := readPixel(t, c, 6, 6); got != [4]byte{255, 255, 255, 255} {
		t.Errorf("top-right texel %v", got)
	}
	// depth: quad at z=0.5 drawn, then same quad with LESS fails
	c.Enable(DEPTH_TEST)
	c.Clear(COLOR_BUFFER_BIT | DEPTH_BUFFER_BIT)
	c.DrawArrays(TRIANGLE_STRIP, 0, 4)
	c.Enable(BLEND)
	c.BlendFunc(ONE, ONE)
	c.DrawArrays(TRIANGLE_STRIP, 0, 4)
	if got := readPixel(t, c, 1, 1); got != [4]byte{255, 0, 0, 255} {
		t.Errorf("depth test LESS should reject: %v", got)
	}
	c.DepthFunc(LEQUAL)
	c.ClearColor(0, 0, 0.5, 0)
	c.Clear(COLOR_BUFFER_BIT)
	c.DrawArrays(TRIANGLE_STRIP, 0, 4)
	if got := readPixel(t, c, 1, 1); !near(got, [4]byte{255, 0, 128, 255}, 1) {
		t.Errorf("additive blend %v", got)
	}
	expectErr(t, c, NO_ERROR, "end")
}

func TestRenderToTexture(t *testing.T) {
	c := newTestCtx(t, WebGL1, 4, 4)
	tx := c.CreateTexture()
	c.BindTexture(TEXTURE_2D, tx)
	c.TexImage2D(TEXTURE_2D, 0, RGBA, 4, 4, 0, RGBA, UNSIGNED_BYTE, nil, 0)
	fb := c.CreateFramebuffer()
	c.BindFramebuffer(FRAMEBUFFER, fb)
	c.FramebufferTexture2D(FRAMEBUFFER, COLOR_ATTACHMENT0, TEXTURE_2D, tx, 0)
	if s := c.CheckFramebufferStatus(FRAMEBUFFER); s != FRAMEBUFFER_COMPLETE {
		t.Fatalf("status 0x%x", s)
	}
	c.ClearColor(0, 0, 1, 1)
	c.Clear(COLOR_BUFFER_BIT)
	if got := readPixel(t, c, 2, 2); got != [4]byte{0, 0, 255, 255} {
		t.Errorf("fbo pixel %v", got)
	}
	// feedback loop: sampling the attached (complete) texture
	c.TexParameteri(TEXTURE_2D, TEXTURE_MIN_FILTER, int32(NEAREST))
	p := mustProgram(t, c, triVS, `precision mediump float; uniform sampler2D s; void main() { gl_FragColor = texture2D(s, vec2(0.5)); }`)
	c.UseProgram(p)
	b := c.CreateBuffer()
	c.BindBuffer(ARRAY_BUFFER, b)
	c.BufferData(ARRAY_BUFFER, f32View(-1, -1, 1, -1, -1, 1), STATIC_DRAW, 0, 0)
	c.EnableVertexAttribArray(0)
	c.VertexAttribPointer(0, 2, FLOAT, false, 0, 0)
	c.DrawArrays(TRIANGLES, 0, 3)
	expectErr(t, c, INVALID_OPERATION, "feedback loop")
	// default framebuffer untouched
	c.BindFramebuffer(FRAMEBUFFER, nil)
	if got := readPixel(t, c, 2, 2); got != [4]byte{} {
		t.Errorf("default fb %v", got)
	}
	// copyTexImage2D from the default framebuffer
	c.ClearColor(1, 1, 0, 1)
	c.Clear(COLOR_BUFFER_BIT)
	t2 := c.CreateTexture()
	c.BindTexture(TEXTURE_2D, t2)
	c.CopyTexImage2D(TEXTURE_2D, 0, RGBA, 0, 0, 4, 4, 0)
	expectErr(t, c, NO_ERROR, "copyTexImage2D")
	c.BindFramebuffer(FRAMEBUFFER, fb)
	c.FramebufferTexture2D(FRAMEBUFFER, COLOR_ATTACHMENT0, TEXTURE_2D, t2, 0)
	if got := readPixel(t, c, 0, 0); got != [4]byte{255, 255, 0, 255} {
		t.Errorf("copied texture %v", got)
	}
}

func TestInstancing(t *testing.T) {
	c := newTestCtx(t, WebGL2, 8, 2)
	vs := `#version 300 es
in vec2 p; in float off;
void main() { gl_Position = vec4(p.x * 0.25 - 0.75 + off, p.y, 0.0, 1.0); }`
	fs := `#version 300 es
precision mediump float; out vec4 o; void main() { o = vec4(1.0); }`
	p := mustProgram(t, c, vs, fs)
	c.UseProgram(p)
	lp, lo := uint32(c.GetAttribLocation(p, "p")), uint32(c.GetAttribLocation(p, "off"))
	b := c.CreateBuffer()
	c.BindBuffer(ARRAY_BUFFER, b)
	// unit square (as two triangles) scaled to a quarter of the width
	c.BufferData(ARRAY_BUFFER, f32View(-1, -1, 1, -1, -1, 1, -1, 1, 1, -1, 1, 1), STATIC_DRAW, 0, 0)
	c.EnableVertexAttribArray(lp)
	c.VertexAttribPointer(lp, 2, FLOAT, false, 0, 0)
	ib := c.CreateBuffer()
	c.BindBuffer(ARRAY_BUFFER, ib)
	c.BufferData(ARRAY_BUFFER, f32View(0, 1), STATIC_DRAW, 0, 0) // instances at quarters 0 and 2
	c.EnableVertexAttribArray(lo)
	c.VertexAttribPointer(lo, 1, FLOAT, false, 0, 0)
	c.VertexAttribDivisor(lo, 1)
	c.DrawArraysInstanced(TRIANGLES, 0, 6, 2)
	expectErr(t, c, NO_ERROR, "instanced draw")
	want := []byte{255, 0, 255, 0}
	for q := 0; q < 4; q++ {
		got := readPixel(t, c, int32(q*2), 1)
		if got[0] != want[q] {
			t.Errorf("quarter %d: %v", q, got)
		}
	}
	c.DrawArraysInstanced(TRIANGLES, 0, 6, 3)
	expectErr(t, c, INVALID_OPERATION, "instance attribute out of range")
}

func TestTransformFeedback(t *testing.T) {
	c := newTestCtx(t, WebGL2, 4, 4)
	vs := `#version 300 es
in float x; out float y;
void main() { y = x * 2.0 + 1.0; gl_Position = vec4(0.0); }`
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
	if ok, _ := c.GetProgramParameter(p, LINK_STATUS).(bool); !ok {
		log, _ := c.GetProgramInfoLog(p)
		t.Fatalf("link: %s", log)
	}
	c.UseProgram(p)
	in := c.CreateBuffer()
	c.BindBuffer(ARRAY_BUFFER, in)
	c.BufferData(ARRAY_BUFFER, f32View(1, 2, 3), STATIC_DRAW, 0, 0)
	c.EnableVertexAttribArray(0)
	c.VertexAttribPointer(0, 1, FLOAT, false, 0, 0)
	out := c.CreateBuffer()
	c.BindBufferBase(TRANSFORM_FEEDBACK_BUFFER, 0, out)
	c.BufferDataSize(TRANSFORM_FEEDBACK_BUFFER, 12, STREAM_READ)
	q := c.CreateQuery()
	c.BeginQuery(TRANSFORM_FEEDBACK_PRIMITIVES_WRITTEN, q)
	c.Enable(RASTERIZER_DISCARD)
	c.BeginTransformFeedback(POINTS)
	c.DrawArrays(POINTS, 0, 3)
	c.EndTransformFeedback()
	c.Disable(RASTERIZER_DISCARD)
	c.EndQuery(TRANSFORM_FEEDBACK_PRIMITIVES_WRITTEN)
	expectErr(t, c, NO_ERROR, "tf")
	if a, _ := c.GetQueryParameter(q, QUERY_RESULT_AVAILABLE).(bool); a {
		t.Error("query available before the task boundary")
	}
	c.TaskBoundary()
	if n, _ := c.GetQueryParameter(q, QUERY_RESULT).(uint32); n != 3 {
		t.Errorf("primitives written %v", c.GetQueryParameter(q, QUERY_RESULT))
	}
	c.BindBufferBase(TRANSFORM_FEEDBACK_BUFFER, 0, nil)
	c.BindBuffer(COPY_READ_BUFFER, out)
	res := make([]byte, 12)
	c.GetBufferSubData(COPY_READ_BUFFER, 0, &View{Bytes: res, Type: ViewFloat32}, 0, 0)
	for i, want := range []float32{3, 5, 7} {
		if g := math.Float32frombits(binary.LittleEndian.Uint32(res[4*i:])); g != want {
			t.Errorf("tf[%d] = %v, want %v", i, g, want)
		}
	}
}

func TestStateErrors(t *testing.T) {
	c := newTestCtx(t, WebGL1, 4, 4)
	c.Enable(0x1234)
	expectErr(t, c, INVALID_ENUM, "enable bogus")
	c.Enable(RASTERIZER_DISCARD)
	expectErr(t, c, INVALID_ENUM, "WebGL 2 cap in WebGL 1")
	c.BlendFunc(CONSTANT_COLOR, CONSTANT_ALPHA)
	expectErr(t, c, INVALID_OPERATION, "constant color + alpha")
	c.DepthRange(1, 0)
	expectErr(t, c, INVALID_OPERATION, "depthRange near > far")
	c.LineWidth(0)
	expectErr(t, c, INVALID_VALUE, "lineWidth 0")
	c.Viewport(0, 0, -1, 1)
	expectErr(t, c, INVALID_VALUE, "negative viewport")
	c.BindBuffer(ARRAY_BUFFER, nil)
	c.BufferDataSize(ARRAY_BUFFER, 4, STATIC_DRAW)
	expectErr(t, c, INVALID_OPERATION, "bufferData without buffer")
	b := c.CreateBuffer()
	c.BindBuffer(ARRAY_BUFFER, b)
	c.BindBuffer(ELEMENT_ARRAY_BUFFER, b)
	expectErr(t, c, INVALID_OPERATION, "array buffer as element buffer")
	c.DeleteBuffer(b)
	c.BindBuffer(ARRAY_BUFFER, b)
	expectErr(t, c, INVALID_OPERATION, "bind deleted")
	c.DrawArrays(TRIANGLES, 0, 3)
	expectErr(t, c, INVALID_OPERATION, "draw without program")
	if c.GetParameter(VERSION).(string) == "" {
		t.Error("VERSION")
	}
	c.GetParameter(COPY_READ_BUFFER)
	expectErr(t, c, INVALID_ENUM, "WebGL 2 pname")
	other := newTestCtx(t, WebGL1, 1, 1)
	ob := other.CreateBuffer()
	c.BindBuffer(ARRAY_BUFFER, ob)
	expectErr(t, c, INVALID_OPERATION, "object of another context")
	// multiple errors are reported one per call
	c.Enable(0x1)
	c.LineWidth(-1)
	expectErr(t, c, INVALID_ENUM, "first error")
	expectErr(t, c, INVALID_VALUE, "second error")
	expectErr(t, c, NO_ERROR, "no more errors")
}

func TestMemoryBudget(t *testing.T) {
	c, err := New(Options{Version: WebGL2, Attributes: DefaultAttributes(), Width: 4, Height: 4, ContextBudget: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	b := c.CreateBuffer()
	c.BindBuffer(ARRAY_BUFFER, b)
	c.BufferDataSize(ARRAY_BUFFER, 2<<20, STATIC_DRAW)
	expectErr(t, c, OUT_OF_MEMORY, "buffer over budget")
	c.BufferDataSize(ARRAY_BUFFER, 1<<19, STATIC_DRAW)
	expectErr(t, c, NO_ERROR, "buffer in budget")
	tx := c.CreateTexture()
	c.BindTexture(TEXTURE_2D, tx)
	c.TexStorage2D(TEXTURE_2D, 1, RGBA8, 1024, 1024)
	expectErr(t, c, OUT_OF_MEMORY, "texture over budget")
	c.DeleteBuffer(b)
	c.TexImage2D(TEXTURE_2D, 0, RGBA, 256, 256, 0, RGBA, UNSIGNED_BYTE, nil, 0)
	expectErr(t, c, NO_ERROR, "texture after freeing buffer")
}

func TestContextLimitAndLoss(t *testing.T) {
	pg := NewPage(0)
	var first *Context
	lost := 0
	for i := 0; i <= MaxContextsPerPage; i++ {
		c, err := New(Options{Version: WebGL1, Attributes: DefaultAttributes(), Width: 2, Height: 2, Page: pg})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = c
			c.OnLost = func(LossReason) { lost++ }
		}
	}
	if !first.IsContextLost() || lost != 1 || first.LossReason() != LossEvicted {
		t.Errorf("oldest context not evicted: lost=%v reason=%v", first.IsContextLost(), first.LossReason())
	}
	if pg.Live() != MaxContextsPerPage {
		t.Errorf("live %d", pg.Live())
	}
	expectErr(t, first, CONTEXT_LOST_WEBGL, "lost error")
	expectErr(t, first, NO_ERROR, "after lost error")
	// WEBGL_lose_context round trip
	c := newTestCtx(t, WebGL1, 2, 2)
	c.GetExtension("WEBGL_lose_context")
	b := c.CreateBuffer()
	c.LoseContext()
	if !c.IsContextLost() || !c.CanRestore() {
		t.Fatal("not lost")
	}
	if !c.RestoreContext() {
		t.Fatal("restore failed")
	}
	if c.IsBuffer(b) {
		t.Error("old object valid after restore")
	}
	c.BindBuffer(ARRAY_BUFFER, b)
	expectErr(t, c, INVALID_OPERATION, "old-generation object")
	if _, err := New(Options{Attributes: ContextAttributes{FailIfMajorPerformanceCaveat: true}}); err != ErrPerformanceCaveat {
		t.Errorf("caveat: %v", err)
	}
}

func TestInfiniteLoopLosesContext(t *testing.T) {
	c := newTestCtx(t, WebGL2, 64, 64)
	c.SetDrawDeadline(150 * time.Millisecond)
	vs := `#version 300 es
in vec2 p; void main() { gl_Position = vec4(p, 0.0, 1.0); }`
	fs := `#version 300 es
precision highp float; uniform int n; out vec4 o;
void main() { float x = 0.0; for (int i = 0; i < n; i++) { x += sin(x); } o = vec4(x); }`
	p := mustProgram(t, c, vs, fs)
	c.UseProgram(p)
	c.Uniformi(c.GetUniformLocation(p, "n"), 1, []int32{math.MaxInt32}, false)
	b := c.CreateBuffer()
	c.BindBuffer(ARRAY_BUFFER, b)
	c.BufferData(ARRAY_BUFFER, f32View(-1, -1, 3, -1, -1, 3), STATIC_DRAW, 0, 0)
	c.EnableVertexAttribArray(0)
	c.VertexAttribPointer(0, 2, FLOAT, false, 0, 0)
	// one draw with the default deadline stops within about a second
	c.SetDrawDeadline(time.Second)
	t0 := time.Now()
	c.DrawArrays(TRIANGLES, 0, 3)
	if el := time.Since(t0); el > 2*time.Second || el < 500*time.Millisecond {
		t.Errorf("single aborted draw took %v", el)
	}
	c.SetDrawDeadline(150 * time.Millisecond)
	start := time.Now()
	reason := LossNone
	c.OnLost = func(r LossReason) { reason = r }
	for i := 0; i < 5 && !c.IsContextLost(); i++ {
		c.DrawArrays(TRIANGLES, 0, 3)
	}
	el := time.Since(start)
	if !c.IsContextLost() || reason != LossDrawAbuse {
		t.Fatalf("context not lost (reason %v)", reason)
	}
	if el > 3*time.Second {
		t.Errorf("took %v", el)
	}
}
