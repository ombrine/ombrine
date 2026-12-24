//go:build gpue2e && linux

package webgl

// Real-GPU end-to-end tests of the GPU mirror: the test binary is the
// GPU helper too (client.Open re-executes /proc/self/exe), the helper runs
// platform/gpu/gles on the machine's GPU. Each scene runs on a GPU context
// and on a software context and the results are compared.
//
//	go test -tags gpue2e -run GPUE2E ./webgl
//
// The tag keeps purego (linked through the helper) out of the normal test
// binaries.

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"browser/platform/gpu/client"
	"browser/platform/gpu/helper"
	_ "browser/platform/gpu/helper/glesbackend" // the GPU server for the helper role
	"browser/platform/gpu/proto"
	phelper "browser/platform/helper"
)

func TestMain(m *testing.M) {
	if helper.IsHelperInvocation() {
		helper.Main()
		return
	}
	code := m.Run()
	client.Shutdown()
	os.Exit(code)
}

const e2eW, e2eH = 64, 64

func e2eFlags(a ContextAttributes) proto.ContextFlag {
	var f proto.ContextFlag
	if a.Alpha {
		f |= proto.FlagAlpha
	}
	if a.Depth {
		f |= proto.FlagDepth
	}
	if a.Stencil {
		f |= proto.FlagStencil
	}
	if a.PremultipliedAlpha {
		f |= proto.FlagPremultipliedAlpha
	}
	if a.PreserveDrawingBuffer {
		f |= proto.FlagPreserveDrawingBuffer
	}
	return f
}

var e2eSite = 0

// e2ePair returns a GPU context and a software context alike.
func e2ePair(t *testing.T, v Version, a ContextAttributes) (gpu, sw *Context) {
	t.Helper()
	if ok, why := client.Available(); !ok {
		t.Skip("GPU helper unavailable: " + why)
	}
	e2eSite++
	conn, err := client.Open(client.OpenOptions{Version: int(v), Flags: e2eFlags(a), Width: e2eW, Height: e2eH,
		Site: "e2e" + strconv.Itoa(e2eSite) + ".test"})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	gpu, err = New(Options{Version: v, Attributes: a, Width: e2eW, Height: e2eH, GPU: conn})
	if err != nil {
		t.Fatal(err)
	}
	if !gpu.UsesGPU() {
		t.Fatal("context fell back to software")
	}
	sw, err = New(Options{Version: v, Attributes: a, Width: e2eW, Height: e2eH, Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { gpu.Release(); sw.Release() })
	return gpu, sw
}

func e2eAlive(t *testing.T, c *Context) {
	t.Helper()
	c.TaskBoundary()
	if c.IsContextLost() {
		t.Fatalf("GPU context lost: %v: %s", c.LossReason(), c.LossDetail())
	}
	if !c.UsesGPU() {
		t.Fatal("GPU context no longer on the GPU")
	}
}

func readAll(t *testing.T, c *Context, w, h int32) []byte {
	t.Helper()
	b := make([]byte, w*h*4)
	c.ReadPixels(0, 0, w, h, RGBA, UNSIGNED_BYTE, &View{Bytes: b, Type: ViewUint8}, 0)
	expectErr(t, c, NO_ERROR, "readPixels")
	return b
}

// compareRGBA fails when more than maxBad pixels differ by more than tol
// in a channel.
func compareRGBA(t *testing.T, what string, gpu, sw []byte, w int, tol, maxBad int) {
	t.Helper()
	if len(gpu) != len(sw) {
		t.Fatalf("%s: sizes %d vs %d", what, len(gpu), len(sw))
	}
	bad, first := 0, -1
	for i := 0; i+4 <= len(gpu); i += 4 {
		for k := 0; k < 4; k++ {
			d := int(gpu[i+k]) - int(sw[i+k])
			if d < -tol || d > tol {
				if first < 0 {
					first = i
				}
				bad++
				break
			}
		}
	}
	if bad > maxBad {
		p := first / 4
		t.Errorf("%s: %d pixels differ (first at %d,%d: gpu %v sw %v)", what, bad, p%w, p/w, gpu[first:first+4], sw[first:first+4])
	}
	if bad > 0 {
		t.Logf("%s: %d pixels differ (allowed %d)", what, bad, maxBad)
	}
}

// both runs a scene on both contexts.
func both(gpu, sw *Context, f func(c *Context)) {
	f(gpu)
	f(sw)
}

func e2eProgram(t *testing.T, c *Context, vs, fs string, tf []string) *Program {
	t.Helper()
	if tf == nil {
		return mustProgram(t, c, vs, fs)
	}
	v := c.CreateShader(VERTEX_SHADER)
	c.ShaderSource(v, vs)
	c.CompileShader(v)
	f := c.CreateShader(FRAGMENT_SHADER)
	c.ShaderSource(f, fs)
	c.CompileShader(f)
	p := c.CreateProgram()
	c.AttachShader(p, v)
	c.AttachShader(p, f)
	c.TransformFeedbackVaryings(p, tf, INTERLEAVED_ATTRIBS)
	c.LinkProgram(p)
	if ok, _ := c.GetProgramParameter(p, LINK_STATUS).(bool); !ok {
		log, _ := c.GetProgramInfoLog(p)
		t.Fatalf("link: %s", log)
	}
	return p
}

// fullscreen binds a buffer with a full-screen triangle to attribute loc.
func fullscreen(c *Context, loc uint32) {
	b := c.CreateBuffer()
	c.BindBuffer(ARRAY_BUFFER, b)
	c.BufferData(ARRAY_BUFFER, f32View(-1, -1, 3, -1, -1, 3), STATIC_DRAW, 0, 0)
	c.EnableVertexAttribArray(loc)
	c.VertexAttribPointer(loc, 2, FLOAT, false, 0, 0)
}

// ---------------------------------------------------------------------------

func TestGPUE2EClearPresent(t *testing.T) {
	a := DefaultAttributes()
	gpu, sw := e2ePair(t, WebGL1, a)
	both(gpu, sw, func(c *Context) {
		c.ClearColor(0.25, 0.5, 0.75, 1)
		c.Clear(COLOR_BUFFER_BIT)
	})
	compareRGBA(t, "clear", readAll(t, gpu, e2eW, e2eH), readAll(t, sw, e2eW, e2eH), e2eW, 1, 0)
	gi, si := gpu.Present(), sw.Present()
	if gi == nil || si == nil {
		t.Fatal("no frame")
	}
	compareRGBA(t, "present", gi.Pix, si.Pix, e2eW, 1, 0)
	if !near([4]byte(gi.Pix[:4]), [4]byte{64, 128, 191, 255}, 1) {
		t.Errorf("presented %v", gi.Pix[:4])
	}
	// after presentation without preserveDrawingBuffer: cleared
	compareRGBA(t, "after present", readAll(t, gpu, e2eW, e2eH), readAll(t, sw, e2eW, e2eH), e2eW, 0, 0)
	if p := readPixel(t, gpu, 3, 3); p != [4]byte{} {
		t.Errorf("drawing buffer not cleared after present: %v", p)
	}
	// semi-transparent clear, presented premultiplied
	both(gpu, sw, func(c *Context) {
		c.ClearColor(1, 0.5, 0, 0.5)
		c.Clear(COLOR_BUFFER_BIT)
	})
	compareRGBA(t, "present alpha", gpu.Present().Pix, sw.Present().Pix, e2eW, 1, 0)
	e2eAlive(t, gpu)
}

const texVS = `attribute vec2 p; varying vec2 uv; void main() { uv = p * 0.5 + 0.5; gl_Position = vec4(p, 0.0, 1.0); }`
const texFS = `precision mediump float; varying vec2 uv; uniform sampler2D s; uniform vec4 tint; void main() { gl_FragColor = texture2D(s, uv) * tint; }`

func TestGPUE2ETexturedTriangle(t *testing.T) {
	gpu, sw := e2ePair(t, WebGL1, DefaultAttributes())
	both(gpu, sw, func(c *Context) {
		p := mustProgram(t, c, texVS, texFS)
		c.UseProgram(p)
		fullscreen(c, uint32(c.GetAttribLocation(p, "p")))
		tx := c.CreateTexture()
		c.ActiveTexture(TEXTURE3)
		c.BindTexture(TEXTURE_2D, tx)
		px := make([]byte, 4*4*4)
		for i := 0; i < 16; i++ {
			v := byte(0)
			if (i%4+i/4)%2 == 0 {
				v = 255
			}
			copy(px[i*4:], []byte{v, byte(i * 16), 255 - v, 255})
		}
		c.TexImage2D(TEXTURE_2D, 0, RGBA, 4, 4, 0, RGBA, UNSIGNED_BYTE, &View{Bytes: px, Type: ViewUint8}, 0)
		c.TexParameteri(TEXTURE_2D, TEXTURE_MIN_FILTER, NEAREST)
		c.TexParameteri(TEXTURE_2D, TEXTURE_MAG_FILTER, NEAREST)
		c.Uniformi(c.GetUniformLocation(p, "s"), 1, []int32{3}, false)
		c.Uniformf(c.GetUniformLocation(p, "tint"), 4, []float32{1, 1, 1, 1}, true)
		c.DrawArrays(TRIANGLES, 0, 3)
	})
	compareRGBA(t, "nearest", readAll(t, gpu, e2eW, e2eH), readAll(t, sw, e2eW, e2eH), e2eW, 1, 0)
	// linear filtering and a changed uniform
	both(gpu, sw, func(c *Context) {
		c.TexParameteri(TEXTURE_2D, TEXTURE_MAG_FILTER, LINEAR)
		c.Uniformf(c.GetUniformLocation(c.st.program, "tint"), 4, []float32{0.5, 1, 1, 1}, true)
		c.DrawArrays(TRIANGLES, 0, 3)
	})
	compareRGBA(t, "linear", readAll(t, gpu, e2eW, e2eH), readAll(t, sw, e2eW, e2eH), e2eW, 3, 0)
	// luminance texture (emulated with a swizzle)
	both(gpu, sw, func(c *Context) {
		c.TexImage2D(TEXTURE_2D, 0, LUMINANCE_ALPHA, 2, 1, 0, LUMINANCE_ALPHA, UNSIGNED_BYTE, &View{Bytes: []byte{200, 255, 50, 128}, Type: ViewUint8}, 0)
		c.TexParameteri(TEXTURE_2D, TEXTURE_MAG_FILTER, NEAREST)
		c.TexParameteri(TEXTURE_2D, TEXTURE_WRAP_S, CLAMP_TO_EDGE)
		c.TexParameteri(TEXTURE_2D, TEXTURE_WRAP_T, CLAMP_TO_EDGE)
		c.Uniformf(c.GetUniformLocation(c.st.program, "tint"), 4, []float32{1, 1, 1, 1}, true)
		c.DrawArrays(TRIANGLES, 0, 3)
	})
	compareRGBA(t, "luminance alpha", readAll(t, gpu, e2eW, e2eH), readAll(t, sw, e2eW, e2eH), e2eW, 1, 0)
	e2eAlive(t, gpu)
}

func newColorTex(c *Context, ifmt uint32, w, h int32) *Texture {
	tx := c.CreateTexture()
	c.BindTexture(TEXTURE_2D, tx)
	c.TexStorage2D(TEXTURE_2D, 1, int32(ifmt), w, h)
	c.TexParameteri(TEXTURE_2D, TEXTURE_MIN_FILTER, NEAREST)
	c.TexParameteri(TEXTURE_2D, TEXTURE_MAG_FILTER, NEAREST)
	return tx
}

const mrtVS = "#version 300 es\nin vec2 p; void main() { gl_Position = vec4(p, 0.0, 1.0); }"
const mrtFS = `#version 300 es
precision highp float;
layout(location = 0) out vec4 a;
layout(location = 1) out vec4 b;
void main() {
	vec2 q = floor(gl_FragCoord.xy);
	a = vec4(q.x / 32.0, q.y / 32.0, 0.25, 1.0);
	b = vec4(1.0 - q.x / 32.0, 0.5, q.y / 32.0, 0.75);
}`

func TestGPUE2EMRT(t *testing.T) {
	gpu, sw := e2ePair(t, WebGL2, DefaultAttributes())
	both(gpu, sw, func(c *Context) {
		p := mustProgram(t, c, mrtVS, mrtFS)
		c.UseProgram(p)
		fullscreen(c, 0)
		fb := c.CreateFramebuffer()
		c.BindFramebuffer(FRAMEBUFFER, fb)
		t0, t1 := newColorTex(c, RGBA8, 32, 32), newColorTex(c, RGBA8, 32, 32)
		c.FramebufferTexture2D(FRAMEBUFFER, COLOR_ATTACHMENT0, TEXTURE_2D, t0, 0)
		c.FramebufferTexture2D(FRAMEBUFFER, COLOR_ATTACHMENT1, TEXTURE_2D, t1, 0)
		c.DrawBuffers([]uint32{COLOR_ATTACHMENT0, COLOR_ATTACHMENT1})
		if s := c.CheckFramebufferStatus(FRAMEBUFFER); s != FRAMEBUFFER_COMPLETE {
			t.Fatalf("status 0x%x", s)
		}
		c.Viewport(0, 0, 32, 32)
		c.DrawArrays(TRIANGLES, 0, 3)
	})
	for i, att := range []uint32{COLOR_ATTACHMENT0, COLOR_ATTACHMENT1} {
		gpu.ReadBuffer(att)
		sw.ReadBuffer(att)
		compareRGBA(t, fmt.Sprint("attachment ", i), readAll(t, gpu, 32, 32), readAll(t, sw, 32, 32), 32, 1, 0)
	}
	e2eAlive(t, gpu)
}

func TestGPUE2ERenderToTexture(t *testing.T) {
	gpu, sw := e2ePair(t, WebGL2, DefaultAttributes())
	both(gpu, sw, func(c *Context) {
		// pass 1: a gradient into a 32x32 texture (with depth)
		p1 := mustProgram(t, c, mrtVS, "#version 300 es\nprecision highp float; out vec4 o; void main() { o = vec4(gl_FragCoord.xy / 32.0, 0.5, 1.0); }")
		c.UseProgram(p1)
		fullscreen(c, 0)
		fb := c.CreateFramebuffer()
		c.BindFramebuffer(FRAMEBUFFER, fb)
		tx := newColorTex(c, RGBA8, 32, 32)
		c.FramebufferTexture2D(FRAMEBUFFER, COLOR_ATTACHMENT0, TEXTURE_2D, tx, 0)
		rb := c.CreateRenderbuffer()
		c.BindRenderbuffer(RENDERBUFFER, rb)
		c.RenderbufferStorage(RENDERBUFFER, DEPTH_COMPONENT16, 32, 32)
		c.FramebufferRenderbuffer(FRAMEBUFFER, DEPTH_ATTACHMENT, RENDERBUFFER, rb)
		c.Enable(DEPTH_TEST)
		c.Viewport(0, 0, 32, 32)
		c.Clear(COLOR_BUFFER_BIT | DEPTH_BUFFER_BIT)
		c.DrawArrays(TRIANGLES, 0, 3)
		c.Disable(DEPTH_TEST)
		// pass 2: sample it on the drawing buffer
		c.BindFramebuffer(FRAMEBUFFER, nil)
		c.Viewport(0, 0, e2eW, e2eH)
		p2 := mustProgram(t, c, texVS, texFS)
		c.UseProgram(p2)
		fullscreen(c, uint32(c.GetAttribLocation(p2, "p")))
		c.BindTexture(TEXTURE_2D, tx)
		c.TexParameteri(TEXTURE_2D, TEXTURE_MAG_FILTER, LINEAR)
		c.Uniformi(c.GetUniformLocation(p2, "s"), 1, []int32{0}, false)
		c.Uniformf(c.GetUniformLocation(p2, "tint"), 4, []float32{1, 1, 1, 1}, true)
		c.DrawArrays(TRIANGLES, 0, 3)
	})
	compareRGBA(t, "render to texture", readAll(t, gpu, e2eW, e2eH), readAll(t, sw, e2eW, e2eH), e2eW, 3, 0)
	e2eAlive(t, gpu)
}

func TestGPUE2EBlit(t *testing.T) {
	a := DefaultAttributes()
	a.Antialias = false // an antialias-requested back buffer is no blit target
	gpu, sw := e2ePair(t, WebGL2, a)
	both(gpu, sw, func(c *Context) {
		p := mustProgram(t, c, mrtVS, "#version 300 es\nprecision highp float; out vec4 o; void main() { vec2 q = floor(gl_FragCoord.xy); o = vec4(mod(q.x, 2.0), q.y / 16.0, 0.5, 1.0); }")
		c.UseProgram(p)
		fullscreen(c, 0)
		fb := c.CreateFramebuffer()
		c.BindFramebuffer(FRAMEBUFFER, fb)
		rb := c.CreateRenderbuffer()
		c.BindRenderbuffer(RENDERBUFFER, rb)
		c.RenderbufferStorage(RENDERBUFFER, RGBA8, 16, 16)
		c.FramebufferRenderbuffer(FRAMEBUFFER, COLOR_ATTACHMENT0, RENDERBUFFER, rb)
		c.Viewport(0, 0, 16, 16)
		c.DrawArrays(TRIANGLES, 0, 3)
		c.BindFramebuffer(READ_FRAMEBUFFER, fb)
		c.BindFramebuffer(DRAW_FRAMEBUFFER, nil)
		c.ClearColor(0, 0, 1, 1)
		c.Clear(COLOR_BUFFER_BIT)
		c.BlitFramebuffer(0, 0, 16, 16, 8, 8, 56, 40, COLOR_BUFFER_BIT, NEAREST)
		// multisampled renderbuffer, resolved (fully covered: same as 1 sample)
		ms := c.CreateFramebuffer()
		c.BindFramebuffer(FRAMEBUFFER, ms)
		mrb := c.CreateRenderbuffer()
		c.BindRenderbuffer(RENDERBUFFER, mrb)
		c.RenderbufferStorageMultisample(RENDERBUFFER, 4, RGBA8, 16, 16)
		c.FramebufferRenderbuffer(FRAMEBUFFER, COLOR_ATTACHMENT0, RENDERBUFFER, mrb)
		c.ClearColor(1, 0.5, 0.25, 1)
		c.Clear(COLOR_BUFFER_BIT)
		c.BindFramebuffer(READ_FRAMEBUFFER, ms)
		c.BindFramebuffer(DRAW_FRAMEBUFFER, fb)
		c.BlitFramebuffer(0, 0, 16, 16, 0, 0, 16, 16, COLOR_BUFFER_BIT, NEAREST)
		c.BindFramebuffer(READ_FRAMEBUFFER, fb)
		c.BindFramebuffer(DRAW_FRAMEBUFFER, nil)
		c.BlitFramebuffer(0, 0, 16, 16, 0, 48, 16, 64, COLOR_BUFFER_BIT, NEAREST)
		c.BindFramebuffer(FRAMEBUFFER, nil)
		if e := c.GetError(); e != NO_ERROR {
			t.Fatalf("blit scene: error 0x%x", e)
		}
	})
	compareRGBA(t, "blit", readAll(t, gpu, e2eW, e2eH), readAll(t, sw, e2eW, e2eH), e2eW, 1, 0)
	e2eAlive(t, gpu)
}

func TestGPUE2ECopyTexImage(t *testing.T) {
	gpu, sw := e2ePair(t, WebGL1, DefaultAttributes())
	both(gpu, sw, func(c *Context) {
		c.Enable(SCISSOR_TEST)
		c.Scissor(0, 0, 32, 64)
		c.ClearColor(1, 0, 0, 1)
		c.Clear(COLOR_BUFFER_BIT)
		c.Scissor(32, 0, 32, 64)
		c.ClearColor(0, 1, 0, 1)
		c.Clear(COLOR_BUFFER_BIT)
		c.Disable(SCISSOR_TEST)
		tx := c.CreateTexture()
		c.BindTexture(TEXTURE_2D, tx)
		// partly outside the drawing buffer: those texels are zero
		c.CopyTexImage2D(TEXTURE_2D, 0, RGBA, 48, -8, 32, 32, 0)
		c.CopyTexSubImage2D(TEXTURE_2D, 0, 0, 24, 0, 0, 8, 8)
		c.TexParameteri(TEXTURE_2D, TEXTURE_MIN_FILTER, NEAREST)
		c.TexParameteri(TEXTURE_2D, TEXTURE_MAG_FILTER, NEAREST)
		fb := c.CreateFramebuffer()
		c.BindFramebuffer(FRAMEBUFFER, fb)
		c.FramebufferTexture2D(FRAMEBUFFER, COLOR_ATTACHMENT0, TEXTURE_2D, tx, 0)
	})
	compareRGBA(t, "copyTexImage", readAll(t, gpu, 32, 32), readAll(t, sw, 32, 32), 32, 0, 0)
	if p := readPixel(t, gpu, 31, 0); p != [4]byte{} {
		t.Errorf("outside texel %v, want zero", p)
	}
	e2eAlive(t, gpu)
}

func TestGPUE2EReadPixelsFormats(t *testing.T) {
	gpu, sw := e2ePair(t, WebGL2, DefaultAttributes())
	for _, c := range []*Context{gpu, sw} {
		if c.GetExtension("EXT_color_buffer_float") == "" {
			t.Fatal("no EXT_color_buffer_float")
		}
	}
	type rcase struct {
		name        string
		ifmt        uint32
		clear       func(c *Context)
		format, typ uint32
		size        int
		vt          ViewType
	}
	cases := []rcase{
		{"RGBA32F", RGBA32F, func(c *Context) { c.ClearBufferfv(COLOR, 0, []float32{0.1, -2, 1e5, 0.5}) }, RGBA, FLOAT, 16, ViewFloat32},
		{"RGBA16F", RGBA16F, func(c *Context) { c.ClearBufferfv(COLOR, 0, []float32{0.25, -1, 300, 1}) }, RGBA, FLOAT, 16, ViewFloat32},
		{"RGBA32I", RGBA32I, func(c *Context) { c.ClearBufferiv(COLOR, 0, []int32{-7, 1 << 20, 0, 42}) }, RGBA_INTEGER, INT, 16, ViewInt32},
		{"RGBA8UI", RGBA8UI, func(c *Context) { c.ClearBufferuiv(COLOR, 0, []uint32{1, 200, 255, 9}) }, RGBA_INTEGER, UNSIGNED_INT, 16, ViewUint32},
		{"R8", R8, func(c *Context) { c.ClearColor(0.5, 1, 1, 1); c.Clear(COLOR_BUFFER_BIT) }, RGBA, UNSIGNED_BYTE, 4, ViewUint8},
		{"RGB10_A2", RGB10_A2, func(c *Context) { c.ClearColor(0.3, 0.6, 0.9, 0.34); c.Clear(COLOR_BUFFER_BIT) }, RGBA, UNSIGNED_INT_2_10_10_10_REV, 4, ViewUint32},
		{"SRGB8_A8", SRGB8_ALPHA8, func(c *Context) { c.ClearColor(0.2, 0.5, 0.8, 1); c.Clear(COLOR_BUFFER_BIT) }, RGBA, UNSIGNED_BYTE, 4, ViewUint8},
	}
	for _, rc := range cases {
		var out [2][]byte
		for i, c := range []*Context{gpu, sw} {
			fb := c.CreateFramebuffer()
			c.BindFramebuffer(FRAMEBUFFER, fb)
			tx := newColorTex(c, rc.ifmt, 8, 8)
			c.FramebufferTexture2D(FRAMEBUFFER, COLOR_ATTACHMENT0, TEXTURE_2D, tx, 0)
			if s := c.CheckFramebufferStatus(FRAMEBUFFER); s != FRAMEBUFFER_COMPLETE {
				t.Fatalf("%s: status 0x%x", rc.name, s)
			}
			rc.clear(c)
			// a sub-rectangle partly outside, with row length and skips
			c.PixelStorei(PACK_ROW_LENGTH, 12)
			c.PixelStorei(PACK_SKIP_PIXELS, 1)
			c.PixelStorei(PACK_SKIP_ROWS, 1)
			b := make([]byte, 12*rc.size*12)
			for k := range b {
				b[k] = 0x5A
			}
			c.ReadPixels(-2, 4, 6, 6, rc.format, rc.typ, &View{Bytes: b, Type: rc.vt}, 0)
			expectErr(t, c, NO_ERROR, rc.name)
			c.PixelStorei(PACK_ROW_LENGTH, 0)
			c.PixelStorei(PACK_SKIP_PIXELS, 0)
			c.PixelStorei(PACK_SKIP_ROWS, 0)
			out[i] = b
		}
		if !bytes.Equal(out[0], out[1]) {
			if rc.typ == FLOAT && rc.ifmt == RGBA16F && closeFloats(out[0], out[1], 1e-3) {
				continue
			}
			// x.5 float to unorm conversions may round either way (GL)
			if rc.typ == UNSIGNED_BYTE && nearBytes(out[0], out[1], 1) {
				continue
			}
			if rc.typ == UNSIGNED_INT_2_10_10_10_REV && near1010102(out[0], out[1]) {
				continue
			}
			t.Errorf("%s: GPU and software readbacks differ\n gpu %x\n sw  %x", rc.name, out[0][:64], out[1][:64])
		}
	}
	e2eAlive(t, gpu)
}

func nearBytes(a, b []byte, tol int) bool {
	for i := range a {
		if d := int(a[i]) - int(b[i]); d < -tol || d > tol {
			return false
		}
	}
	return true
}

// near1010102 compares packed RGB10_A2 words channel by channel (±1).
func near1010102(a, b []byte) bool {
	for i := 0; i+4 <= len(a); i += 4 {
		x, y := binary.LittleEndian.Uint32(a[i:]), binary.LittleEndian.Uint32(b[i:])
		for _, f := range [][2]uint{{0, 10}, {10, 10}, {20, 10}, {30, 2}} {
			m := uint32(1)<<f[1] - 1
			d := int((x>>f[0])&m) - int((y>>f[0])&m)
			if d < -1 || d > 1 {
				return false
			}
		}
	}
	return true
}

func closeFloats(a, b []byte, eps float64) bool {
	for i := 0; i+4 <= len(a); i += 4 {
		x := math.Float32frombits(binary.LittleEndian.Uint32(a[i:]))
		y := math.Float32frombits(binary.LittleEndian.Uint32(b[i:]))
		if math.Abs(float64(x-y)) > eps*math.Max(1, math.Abs(float64(y))) {
			return false
		}
	}
	return true
}

func TestGPUE2EInstancing(t *testing.T) {
	gpu, sw := e2ePair(t, WebGL2, DefaultAttributes())
	vs := "#version 300 es\nin vec2 p; in vec2 off; in vec4 col; out vec4 v; void main() { v = col; gl_Position = vec4(p * 0.25 + off, 0.0, 1.0); }"
	fs := "#version 300 es\nprecision mediump float; in vec4 v; out vec4 o; void main() { o = v; }"
	both(gpu, sw, func(c *Context) {
		p := mustProgram(t, c, vs, fs)
		c.UseProgram(p)
		vao := c.CreateVertexArray()
		c.BindVertexArray(vao)
		lp, lo, lc := uint32(c.GetAttribLocation(p, "p")), uint32(c.GetAttribLocation(p, "off")), uint32(c.GetAttribLocation(p, "col"))
		b := c.CreateBuffer()
		c.BindBuffer(ARRAY_BUFFER, b)
		c.BufferData(ARRAY_BUFFER, f32View(-1, -1, 1, -1, -1, 1, 1, -1, 1, 1, -1, 1), STATIC_DRAW, 0, 0)
		c.EnableVertexAttribArray(lp)
		c.VertexAttribPointer(lp, 2, FLOAT, false, 0, 0)
		ib := c.CreateBuffer()
		c.BindBuffer(ARRAY_BUFFER, ib)
		c.BufferData(ARRAY_BUFFER, f32View(-0.5, -0.5, 0.5, -0.5, -0.5, 0.5, 0.5, 0.5), STATIC_DRAW, 0, 0)
		c.EnableVertexAttribArray(lo)
		c.VertexAttribPointer(lo, 2, FLOAT, false, 0, 0)
		c.VertexAttribDivisor(lo, 1)
		cb := c.CreateBuffer()
		c.BindBuffer(ARRAY_BUFFER, cb)
		c.BufferData(ARRAY_BUFFER, &View{Bytes: []byte{255, 0, 0, 255, 0, 255, 0, 255}, Type: ViewUint8}, STATIC_DRAW, 0, 0)
		c.EnableVertexAttribArray(lc)
		c.VertexAttribPointer(lc, 4, UNSIGNED_BYTE, true, 0, 0)
		c.VertexAttribDivisor(lc, 2)
		c.DrawArraysInstanced(TRIANGLES, 0, 6, 4)
		// a constant attribute in another VAO
		c.BindVertexArray(nil)
		fullscreen(c, lp)
		c.VertexAttribf(lc, []float32{0, 0, 1, 1})
		c.VertexAttribf(lo, []float32{0.75, 0.75})
		c.DrawArrays(TRIANGLES, 0, 3)
	})
	compareRGBA(t, "instancing", readAll(t, gpu, e2eW, e2eH), readAll(t, sw, e2eW, e2eH), e2eW, 1, 0)
	e2eAlive(t, gpu)
}

func TestGPUE2EUniformBlocks(t *testing.T) {
	gpu, sw := e2ePair(t, WebGL2, DefaultAttributes())
	vs := "#version 300 es\nin vec2 p; layout(std140) uniform T { vec4 scale; vec2 shift; }; void main() { gl_Position = vec4(p * scale.xy + shift, 0.0, 1.0); }"
	fs := "#version 300 es\nprecision mediump float; layout(std140) uniform C { vec4 color; float k; }; out vec4 o; void main() { o = color * k; }"
	both(gpu, sw, func(c *Context) {
		p := mustProgram(t, c, vs, fs)
		c.UseProgram(p)
		fullscreen(c, 0)
		c.UniformBlockBinding(p, c.GetUniformBlockIndex(p, "T"), 3)
		c.UniformBlockBinding(p, c.GetUniformBlockIndex(p, "C"), 1)
		ub := c.CreateBuffer()
		c.BindBuffer(UNIFORM_BUFFER, ub)
		data := make([]float32, 128)
		copy(data[0:], []float32{0.5, 0.5, 1, 1, 0.25, 0.25})
		copy(data[64:], []float32{0.2, 0.4, 0.6, 1, 0.5})
		c.BufferData(UNIFORM_BUFFER, f32View(data...), DYNAMIC_DRAW, 0, 0)
		c.BindBufferRange(UNIFORM_BUFFER, 3, ub, 0, 32)
		c.BindBufferRange(UNIFORM_BUFFER, 1, ub, 256, 32)
		c.DrawArrays(TRIANGLES, 0, 3)
		// update the block and draw again (shifted)
		c.BufferSubData(UNIFORM_BUFFER, 16, f32View(-0.5, -0.5), 0, 0)
		c.DrawArrays(TRIANGLES, 0, 3)
	})
	compareRGBA(t, "uniform blocks", readAll(t, gpu, e2eW, e2eH), readAll(t, sw, e2eW, e2eH), e2eW, 1, 0)
	e2eAlive(t, gpu)
}

func TestGPUE2ETransformFeedback(t *testing.T) {
	gpu, sw := e2ePair(t, WebGL2, DefaultAttributes())
	vs := "#version 300 es\nin vec2 p; out vec4 o; out float k; void main() { o = vec4(p * 2.0, float(gl_VertexID), 1.0); k = p.x + p.y; gl_Position = vec4(p, 0.0, 1.0); }"
	fs := "#version 300 es\nprecision mediump float; out vec4 c; void main() { c = vec4(1.0); }"
	var outs [2][]byte
	for i, c := range []*Context{gpu, sw} {
		chk := func(step string) { // localises GPU errors
			if c.UsesGPU() {
				c.Finish()
				c.TaskBoundary()
				if c.IsContextLost() {
					t.Fatalf("lost after %s: %s", step, c.LossDetail())
				}
			}
		}
		p := e2eProgram(t, c, vs, fs, []string{"o", "k"})
		chk("link")
		c.UseProgram(p)
		b := c.CreateBuffer()
		c.BindBuffer(ARRAY_BUFFER, b)
		c.BufferData(ARRAY_BUFFER, f32View(0.5, 0.25, 1, 0, 0, 1, -1, -1, 0.125, 0.75), STATIC_DRAW, 0, 0)
		c.EnableVertexAttribArray(0)
		c.VertexAttribPointer(0, 2, FLOAT, false, 0, 0)
		chk("c.EnableVertexAttribArray")
		ob := c.CreateBuffer()
		c.BindBufferBase(TRANSFORM_FEEDBACK_BUFFER, 0, ob)
		c.BufferDataSize(TRANSFORM_FEEDBACK_BUFFER, 5*20, STATIC_READ)
		chk("c.BufferDataSize")
		c.Enable(RASTERIZER_DISCARD)
		q := c.CreateQuery()
		c.BeginQuery(TRANSFORM_FEEDBACK_PRIMITIVES_WRITTEN, q)
		c.BeginTransformFeedback(POINTS)
		chk("c.BeginTransformFeedback")
		c.DrawArrays(POINTS, 0, 5)
		chk("c.DrawArrays")
		c.EndTransformFeedback()
		chk("c.EndTransformFeedback")
		c.EndQuery(TRANSFORM_FEEDBACK_PRIMITIVES_WRITTEN)
		c.Disable(RASTERIZER_DISCARD)
		c.BindBufferBase(TRANSFORM_FEEDBACK_BUFFER, 0, nil)
		c.BindBuffer(COPY_READ_BUFFER, ob)
		out := make([]byte, 100)
		c.GetBufferSubData(COPY_READ_BUFFER, 0, &View{Bytes: out, Type: ViewUint8}, 0, 0)
		expectErr(t, c, NO_ERROR, "transform feedback")
		outs[i] = out
		c.TaskBoundary()
		if n := c.GetQueryParameter(q, QUERY_RESULT); n != uint32(5) {
			t.Errorf("primitives written %v", n)
		}
	}
	if !bytes.Equal(outs[0], outs[1]) {
		t.Errorf("captured data differs\n gpu %x\n sw  %x", outs[0], outs[1])
	}
	e2eAlive(t, gpu)
}

func TestGPUE2EOcclusionQuery(t *testing.T) {
	gpu, _ := e2ePair(t, WebGL2, DefaultAttributes())
	c := gpu
	p := mustProgram(t, c, mrtVS, "#version 300 es\nprecision mediump float; out vec4 o; void main() { o = vec4(1.0); }")
	c.UseProgram(p)
	fullscreen(c, 0)
	c.Enable(DEPTH_TEST)
	run := func(fn uint32) bool {
		c.Clear(DEPTH_BUFFER_BIT)
		c.DepthFunc(fn)
		q := c.CreateQuery()
		c.BeginQuery(ANY_SAMPLES_PASSED, q)
		c.DrawArrays(TRIANGLES, 0, 3)
		c.EndQuery(ANY_SAMPLES_PASSED)
		deadline := time.Now().Add(5 * time.Second)
		for c.GetQueryParameter(q, QUERY_RESULT_AVAILABLE) != true {
			if time.Now().After(deadline) {
				t.Fatal("query result never became available")
			}
			time.Sleep(time.Millisecond)
			c.TaskBoundary()
		}
		v, _ := c.GetQueryParameter(q, QUERY_RESULT).(uint32)
		return v != 0
	}
	if !run(LESS) {
		t.Error("visible draw: no samples passed")
	}
	if run(NEVER) {
		t.Error("hidden draw: samples passed")
	}
	// fences
	s := c.FenceSync(SYNC_GPU_COMMANDS_COMPLETE, 0)
	deadline := time.Now().Add(5 * time.Second)
	for c.GetSyncParameter(s, SYNC_STATUS) != uint32(SIGNALED) {
		if time.Now().After(deadline) {
			t.Fatal("fence never signaled")
		}
		time.Sleep(time.Millisecond)
		c.TaskBoundary()
	}
	e2eAlive(t, gpu)
}

// helperPIDs lists the GPU helper processes started by this process
// (descendants whose argv[1] is the helper marker).
func helperPIDs() []int {
	self := os.Getpid()
	parent := map[int]int{}
	role := map[int]bool{}
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		st, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		s := string(st)
		if i := strings.LastIndexByte(s, ')'); i > 0 {
			f := strings.Fields(s[i+1:])
			if len(f) > 2 {
				parent[pid], _ = strconv.Atoi(f[1])
			}
		}
		cl, _ := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		args := strings.Split(string(cl), "\x00")
		role[pid] = len(args) > 1 && args[1] == phelper.Marker
	}
	var out []int
	for pid, ok := range role {
		if !ok {
			continue
		}
		for p, n := parent[pid], 0; p > 1 && n < 8; p, n = parent[p], n+1 {
			if p == self {
				out = append(out, pid)
				break
			}
		}
	}
	return out
}

func TestGPUE2ELossAndSoftwareRestore(t *testing.T) {
	gpu, sw := e2ePair(t, WebGL1, DefaultAttributes())
	_ = sw
	var lost []LossReason
	gpu.OnLost = func(r LossReason) { lost = append(lost, r) }
	woke := make(chan struct{}, 16)
	gpu.OnTaskWork = func() {
		select {
		case woke <- struct{}{}:
		default:
		}
	}
	gpu.ClearColor(0, 0, 1, 1)
	gpu.Clear(COLOR_BUFFER_BIT)
	if p := readPixel(t, gpu, 1, 1); p != [4]byte{0, 0, 255, 255} {
		t.Fatalf("before loss: %v", p)
	}
	pids := helperPIDs()
	if len(pids) == 0 {
		t.Fatal("no helper process found")
	}
	for _, pid := range pids {
		syscall.Kill(pid, syscall.SIGKILL)
	}
	// the loss arrives asynchronously and requests a task
	deadline := time.After(10 * time.Second)
	for !gpu.IsContextLost() {
		select {
		case <-woke:
			gpu.TaskBoundary()
		case <-deadline:
			t.Fatal("helper death not noticed")
		case <-time.After(20 * time.Millisecond):
			gpu.Clear(COLOR_BUFFER_BIT) // commands fail fast on a lost Conn
		}
	}
	if gpu.LossReason() != LossGPU || len(lost) != 1 {
		t.Fatalf("reason %v callbacks %v detail %q", gpu.LossReason(), lost, gpu.LossDetail())
	}
	t.Logf("loss detail: %s", gpu.LossDetail())
	if !gpu.CanRestore() || !gpu.RestoreContext() {
		t.Fatal("not restorable")
	}
	if gpu.UsesGPU() {
		t.Fatal("restored on the GPU")
	}
	gpu.ClearColor(0, 1, 0, 1)
	gpu.Clear(COLOR_BUFFER_BIT)
	if p := readPixel(t, gpu, 1, 1); p != [4]byte{0, 255, 0, 255} {
		t.Fatalf("software after restore: %v", p)
	}
	// a GL error reported by the helper (an op it refuses) also loses the
	// context, at the next task boundary
	conn, err := client.Open(client.OpenOptions{Version: 1, Flags: e2eFlags(DefaultAttributes()), Width: 4, Height: 4, Site: "e2e-refuse.test"})
	if err != nil {
		t.Skipf("reopen after the crash: %v", err)
	}
	c, err := New(Options{Width: 4, Height: 4, GPU: conn})
	if err != nil || !c.UsesGPU() {
		t.Fatalf("reopen: %v", err)
	}
	conn.Enc().Op(proto.OpTestHang, 0) // refused outside test mode
	c.Finish()
	c.TaskBoundary()
	if c.LossReason() != LossGPU {
		t.Fatalf("refused op: lost=%v reason %v", c.IsContextLost(), c.LossReason())
	}
	t.Logf("refused op loss detail: %s", c.LossDetail())
	c.Release()
}

// TestGPUE2EAttachmentTargets attaches color and depth images of every
// target kind at levels 0 and 1 (conformance2/rendering/
// framebuffer-mismatched-attachment-targets.html) and clears them.
func TestGPUE2EAttachmentTargets(t *testing.T) {
	gpu, sw := e2ePair(t, WebGL2, DefaultAttributes())
	type res struct {
		name   string
		attach func(c *Context, att uint32, level int32)
	}
	mk := func(c *Context, target, format uint32) res {
		const size = 2
		switch target {
		case RENDERBUFFER:
			rbs := []*Renderbuffer{c.CreateRenderbuffer(), c.CreateRenderbuffer()}
			for i, rb := range rbs {
				c.BindRenderbuffer(RENDERBUFFER, rb)
				c.RenderbufferStorage(RENDERBUFFER, format, size>>i, size>>i)
			}
			return res{"renderbuffer", func(c *Context, att uint32, level int32) {
				c.FramebufferRenderbuffer(FRAMEBUFFER, att, RENDERBUFFER, rbs[level])
			}}
		case TEXTURE_2D, TEXTURE_CUBE_MAP:
			tx := c.CreateTexture()
			c.BindTexture(target, tx)
			c.TexStorage2D(target, 2, int32(format), size, size)
			it := target
			if it == TEXTURE_CUBE_MAP {
				it = TEXTURE_CUBE_MAP_POSITIVE_X + 2
			}
			return res{fmt.Sprintf("tex 0x%x", target), func(c *Context, att uint32, level int32) {
				c.FramebufferTexture2D(FRAMEBUFFER, att, it, tx, level)
			}}
		default:
			tx := c.CreateTexture()
			c.BindTexture(target, tx)
			c.TexStorage3D(target, 2, int32(format), size, size, 1)
			return res{fmt.Sprintf("tex 0x%x", target), func(c *Context, att uint32, level int32) {
				c.FramebufferTextureLayer(FRAMEBUFFER, att, tx, level, 0)
			}}
		}
	}
	colorT := []uint32{RENDERBUFFER, TEXTURE_2D, TEXTURE_CUBE_MAP, TEXTURE_3D, TEXTURE_2D_ARRAY}
	depthT := []uint32{RENDERBUFFER, TEXTURE_2D, TEXTURE_CUBE_MAP, TEXTURE_2D_ARRAY}
	var outs [2][]string
	for i, c := range []*Context{gpu, sw} {
		var colors, depths []res
		for _, tg := range colorT {
			colors = append(colors, mk(c, tg, RGBA8))
		}
		for _, tg := range depthT {
			depths = append(depths, mk(c, tg, DEPTH_COMPONENT16))
		}
		fb := c.CreateFramebuffer()
		c.BindFramebuffer(FRAMEBUFFER, fb)
		c.ClearColor(1, 0, 0, 1)
		for _, col := range colors {
			for _, d := range depths {
				for level := int32(0); level < 2; level++ {
					col.attach(c, COLOR_ATTACHMENT0, level)
					d.attach(c, DEPTH_ATTACHMENT, level)
					st := c.CheckFramebufferStatus(FRAMEBUFFER)
					line := fmt.Sprintf("%s + %s level %d: status 0x%x", col.name, d.name, level, st)
					if st == FRAMEBUFFER_COMPLETE {
						c.Clear(COLOR_BUFFER_BIT | DEPTH_BUFFER_BIT)
						line += fmt.Sprint(" pixel ", readPixel(t, c, 0, 0))
					}
					outs[i] = append(outs[i], line)
				}
			}
		}
		expectErr(t, c, NO_ERROR, "attachments")
	}
	for k := range outs[0] {
		if outs[0][k] != outs[1][k] {
			t.Errorf("gpu %s\n    sw  %s", outs[0][k], outs[1][k])
		}
	}
	e2eAlive(t, gpu)
}

// TestGPUE2ELargePresent presents a drawing buffer larger than the
// download chunk (read in strips).
func TestGPUE2ELargePresent(t *testing.T) {
	if ok, why := client.Available(); !ok {
		t.Skip(why)
	}
	for _, preserve := range []bool{false, true} {
		a := DefaultAttributes()
		a.PreserveDrawingBuffer = preserve
		const w, h = 2048, 2048 // 16 MiB
		conn, err := client.Open(client.OpenOptions{Version: 1, Flags: e2eFlags(a), Width: w, Height: h, Site: "e2e-large.test"})
		if err != nil {
			t.Fatal(err)
		}
		c, err := New(Options{Attributes: a, Width: w, Height: h, GPU: conn})
		if err != nil || !c.UsesGPU() {
			t.Fatal(err)
		}
		c.Enable(SCISSOR_TEST)
		c.Scissor(0, 0, 16, 16) // bottom-left corner
		c.ClearColor(0, 1, 0, 1)
		c.Clear(COLOR_BUFFER_BIT)
		img := c.Present()
		if img == nil || !bytes.Equal(img.Pix[(h-1)*img.Stride:(h-1)*img.Stride+4], []byte{0, 255, 0, 255}) || img.Pix[3] != 0 {
			t.Fatalf("preserve %v: presented bottom-left %v top-left %v", preserve, img.Pix[(h-1)*img.Stride:(h-1)*img.Stride+4], img.Pix[:4])
		}
		want := [4]byte{}
		if preserve {
			want = [4]byte{0, 255, 0, 255}
		}
		if p := readPixel(t, c, 1, 1); p != want {
			t.Errorf("preserve %v: after present %v, want %v", preserve, p, want)
		}
		e2eAlive(t, c)
		c.Release()
	}
}

// TestGPUE2ECopyTexImageSameTexture copies level 1 of a texture into its
// level 2 (conformance2/textures/misc/copy-texture-image-same-texture.html).
func TestGPUE2ECopyTexImageSameTexture(t *testing.T) {
	gpu, sw := e2ePair(t, WebGL2, DefaultAttributes())
	var outs [2][]byte
	for i, c := range []*Context{gpu, sw} {
		fb := c.CreateFramebuffer()
		c.BindFramebuffer(FRAMEBUFFER, fb)
		tx := c.CreateTexture()
		c.BindTexture(TEXTURE_2D, tx)
		px := make([]byte, 64*64*4)
		for k := 0; k < len(px); k += 4 {
			copy(px[k:], []byte{255, 0, 0, 255})
		}
		c.TexImage2D(TEXTURE_2D, 0, RGBA8, 64, 64, 0, RGBA, UNSIGNED_BYTE, &View{Bytes: px, Type: ViewUint8}, 0)
		c.GenerateMipmap(TEXTURE_2D)
		c.FramebufferTexture2D(FRAMEBUFFER, COLOR_ATTACHMENT0, TEXTURE_2D, tx, 1)
		c.CopyTexImage2D(TEXTURE_2D, 2, RGBA8, 0, 0, 64, 64, 0)
		expectErr(t, c, NO_ERROR, "copyTexImage2D")
		if s := c.CheckFramebufferStatus(FRAMEBUFFER); s != FRAMEBUFFER_INCOMPLETE_ATTACHMENT {
			t.Errorf("status 0x%x", s)
		}
		c.FramebufferTexture2D(FRAMEBUFFER, COLOR_ATTACHMENT0, TEXTURE_2D, tx, 2)
		c.TexParameteri(TEXTURE_2D, TEXTURE_BASE_LEVEL, 2)
		c.TexParameteri(TEXTURE_2D, TEXTURE_MAX_LEVEL, 2)
		outs[i] = readAll(t, c, 64, 64)
	}
	compareRGBA(t, "same texture copy", outs[0], outs[1], 64, 0, 0)
	if !bytes.Equal(outs[0][:4], []byte{255, 0, 0, 255}) || !bytes.Equal(outs[0][len(outs[0])-4:], []byte{0, 0, 0, 0}) {
		t.Errorf("corners %v %v", outs[0][:4], outs[0][len(outs[0])-4:])
	}
	e2eAlive(t, gpu)
}

// TestGPUE2ELargeReadPixels reads a drawing buffer larger than the
// download chunk (read in strips).
func TestGPUE2ELargeReadPixels(t *testing.T) {
	if ok, why := client.Available(); !ok {
		t.Skip(why)
	}
	a := DefaultAttributes()
	const w, h = 2048, 2048
	conn, err := client.Open(client.OpenOptions{Version: 2, Flags: e2eFlags(a), Width: w, Height: h, Site: "e2e-largeread.test"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(Options{Version: WebGL2, Attributes: a, Width: w, Height: h, GPU: conn})
	if err != nil || !c.UsesGPU() {
		t.Fatal(err)
	}
	defer c.Release()
	c.Enable(SCISSOR_TEST)
	for i, y := range []int32{0, 512, 1024, 1536} {
		c.Scissor(0, y, w, 512)
		c.ClearColor(float32(i)/4, 1, 0, 1)
		c.Clear(COLOR_BUFFER_BIT)
	}
	b := readAll(t, c, w, h)
	for i, y := range []int{0, 511, 512, 1023, 1024, 1535, 1536, 2047} {
		got := b[y*w*4 : y*w*4+4]
		want := []byte{byte(i / 2 * 255 / 4), 255, 0, 255}
		if !nearBytes(got, want, 1) {
			t.Errorf("row %d: %v, want %v", y, got, want)
		}
	}
	e2eAlive(t, c)
}
