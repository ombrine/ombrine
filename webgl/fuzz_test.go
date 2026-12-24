package webgl

import (
	"testing"
	"time"
)

// fuzzShaders are compiled once per fuzz run context; programs give the
// draw calls something to execute.
var fuzzVS = []string{
	`attribute vec4 a; attribute vec2 b; varying vec2 v; void main() { v = b; gl_Position = a; gl_PointSize = 4.0; }`,
	`#version 300 es
in vec4 a; in ivec2 i; flat out ivec2 fi; out float y;
void main() { fi = i; y = a.x; gl_Position = a + vec4(float(gl_InstanceID) * 0.1); }`,
}

var fuzzFS = []string{
	`precision mediump float; varying vec2 v; uniform sampler2D s; uniform vec4 c;
void main() { gl_FragColor = texture2D(s, v) + c; }`,
	`#version 300 es
precision highp float; flat in ivec2 fi; in float y; uniform highp sampler2D s; uniform int n;
layout(location = 0) out vec4 o;
void main() { float x = y; for (int k = 0; k < n; k++) { x += sin(x); } o = texture(s, vec2(x)) + vec4(fi, 0, 1); }`,
}

// fuzzReader hands out bounded values from the fuzz input.
type fuzzReader struct {
	b []byte
	i int
}

func (r *fuzzReader) done() bool { return r.i >= len(r.b) }

func (r *fuzzReader) u8() uint8 {
	if r.i >= len(r.b) {
		return 0
	}
	v := r.b[r.i]
	r.i++
	return v
}

func (r *fuzzReader) u32() uint32 {
	var v uint32
	for k := 0; k < 4; k++ {
		v = v<<8 | uint32(r.u8())
	}
	return v
}

// small returns a mostly small int with occasional extremes.
func (r *fuzzReader) small() int32 {
	switch k := r.u8(); {
	case k < 200:
		return int32(k % 17)
	case k < 220:
		return -int32(k % 5)
	case k < 240:
		return int32(r.u32() % 70000)
	default:
		return int32(r.u32())
	}
}

// enum returns a GL enum: mostly from the constant table.
func (r *fuzzReader) enum() uint32 {
	k := r.u8()
	if k < 240 {
		i := int(r.u8())<<8 | int(r.u8())
		return Constants[i%len(Constants)].Value
	}
	return r.u32()
}

func (r *fuzzReader) view() *View {
	n := int(r.u8())
	switch r.u8() % 8 {
	case 0:
		return nil
	case 1:
		n *= 64
	}
	b := make([]byte, n)
	for i := range b {
		b[i] = r.u8()
	}
	t := ViewType(r.u8() % uint8(ViewArrayBuffer+1))
	return &View{Bytes: b, Type: t}
}

func FuzzContextCalls(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20})
	f.Add([]byte{1, 30, 2, 31, 3, 0, 0, 3, 4, 9, 10, 1, 1, 11, 200, 12, 0, 0, 0, 3})
	f.Add([]byte{0, 0, 30, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4096 {
			return
		}
		r := &fuzzReader{b: data}
		v := WebGL1
		if r.u8()&1 == 1 {
			v = WebGL2
		}
		c, err := New(Options{Version: v, Attributes: DefaultAttributes(), Width: int(r.u8()%40) + 1,
			Height: int(r.u8()%40) + 1, Workers: 2, ContextBudget: 8 << 20, DrawDeadline: 50 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		var bufs []*Buffer
		var texs []*Texture
		var fbs []*Framebuffer
		var rbs []*Renderbuffer
		var progs []*Program
		pick := func(n int) int { return int(r.u8()) % (n + 1) }
		buf := func() *Buffer {
			if i := pick(len(bufs)); i < len(bufs) {
				return bufs[i]
			}
			return nil
		}
		tx := func() *Texture {
			if i := pick(len(texs)); i < len(texs) {
				return texs[i]
			}
			return nil
		}
		for k := range fuzzVS {
			if v == WebGL1 && k == 1 {
				break
			}
			vs := c.CreateShader(VERTEX_SHADER)
			c.ShaderSource(vs, fuzzVS[k])
			c.CompileShader(vs)
			fs := c.CreateShader(FRAGMENT_SHADER)
			c.ShaderSource(fs, fuzzFS[k])
			c.CompileShader(fs)
			p := c.CreateProgram()
			c.AttachShader(p, vs)
			c.AttachShader(p, fs)
			c.LinkProgram(p)
			progs = append(progs, p)
		}
		start := time.Now()
		defer func() {
			if el := time.Since(start); el > 8*time.Second {
				t.Fatalf("input took %v", el)
			}
		}()
		deadline := start.Add(5 * time.Second)
		for steps := 0; !r.done() && steps < 300 && time.Now().Before(deadline); steps++ {
			switch r.u8() % 48 {
			case 0:
				bufs = append(bufs, c.CreateBuffer())
			case 1:
				c.BindBuffer(r.enum(), buf())
			case 2:
				c.BufferData(r.enum(), r.view(), r.enum(), uint64(r.small()), uint64(r.small()))
			case 3:
				c.BufferDataSize(r.enum(), int64(r.small()), STATIC_DRAW)
			case 4:
				c.BufferSubData(r.enum(), int64(r.small()), r.view(), uint64(r.small()), 0)
			case 5:
				texs = append(texs, c.CreateTexture())
			case 6:
				c.BindTexture(r.enum(), tx())
			case 7:
				c.TexImage2D(r.enum(), r.small(), int32(r.enum()), r.small(), r.small(), r.small(), r.enum(), r.enum(), r.view(), uint64(r.small()))
			case 8:
				c.TexParameteri(r.enum(), r.enum(), int32(r.enum()))
			case 9:
				if len(progs) > 0 {
					c.UseProgram(progs[pick(len(progs)-1)%len(progs)])
				}
			case 10:
				c.EnableVertexAttribArray(uint32(r.small()))
			case 11:
				c.VertexAttribPointer(uint32(r.small()), r.small(), r.enum(), r.u8()&1 == 1, r.small(), int64(r.small()))
			case 12:
				c.DrawArrays(r.enum()%8, r.small(), r.small())
			case 13:
				c.DrawElements(r.enum()%8, r.small(), r.enum(), int64(r.small()))
			case 14:
				c.Clear(r.enum())
			case 15:
				c.ClearColor(float32(r.small())/8, 0.5, 0.25, 1)
			case 16:
				c.Enable(r.enum())
			case 17:
				c.Disable(r.enum())
			case 18:
				c.Viewport(r.small(), r.small(), r.small(), r.small())
			case 19:
				c.Scissor(r.small(), r.small(), r.small(), r.small())
			case 20:
				fbs = append(fbs, c.CreateFramebuffer())
			case 21:
				var fb *Framebuffer
				if i := pick(len(fbs)); i < len(fbs) {
					fb = fbs[i]
				}
				c.BindFramebuffer(r.enum(), fb)
			case 22:
				c.FramebufferTexture2D(r.enum(), r.enum(), r.enum(), tx(), r.small())
			case 23:
				rbs = append(rbs, c.CreateRenderbuffer())
			case 24:
				var rb *Renderbuffer
				if i := pick(len(rbs)); i < len(rbs) {
					rb = rbs[i]
				}
				c.BindRenderbuffer(RENDERBUFFER, rb)
				c.RenderbufferStorage(RENDERBUFFER, r.enum(), r.small(), r.small())
				c.FramebufferRenderbuffer(FRAMEBUFFER, r.enum(), RENDERBUFFER, rb)
			case 25:
				c.ReadPixels(r.small(), r.small(), r.small(), r.small(), r.enum(), r.enum(), r.view(), uint64(r.small()))
			case 26:
				c.CopyTexImage2D(r.enum(), r.small(), r.enum(), r.small(), r.small(), r.small(), r.small(), 0)
			case 27:
				c.CopyTexSubImage2D(r.enum(), r.small(), r.small(), r.small(), r.small(), r.small(), r.small(), r.small())
			case 28:
				c.GenerateMipmap(r.enum())
			case 29:
				c.DeleteBuffer(buf())
			case 30:
				c.DeleteTexture(tx())
			case 31:
				if len(progs) > 0 {
					p := progs[pick(len(progs)-1)%len(progs)]
					if l := c.GetUniformLocation(p, "c"); l != nil {
						c.Uniformf(l, 4, []float32{1, 0, 0, 1}, false)
					}
					if l := c.GetUniformLocation(p, "n"); l != nil {
						c.Uniformi(l, 1, []int32{r.small()}, false)
					}
				}
			case 32:
				c.Present()
			case 33:
				c.Resize(int(r.u8()%64), int(r.u8()%64))
			case 34:
				c.BlendFunc(r.enum(), r.enum())
			case 35:
				c.DepthFunc(r.enum())
			case 36:
				c.StencilFunc(r.enum(), r.small(), r.u32())
			case 37:
				c.PixelStorei(r.enum(), r.small())
			case 38:
				c.GetParameter(r.enum())
			case 39:
				c.GetExtension(extensions1[int(r.u8())%len(extensions1)])
			case 40:
				c.DrawArraysInstanced(r.enum()%8, r.small(), r.small(), r.small())
			case 41:
				c.VertexAttribDivisor(uint32(r.small()), uint32(r.small()))
			case 42:
				c.TexStorage2D(r.enum(), r.small(), int32(r.enum()), r.small(), r.small())
			case 43:
				c.BlitFramebuffer(r.small(), r.small(), r.small(), r.small(), r.small(), r.small(), r.small(), r.small(), r.enum(), r.enum())
			case 44:
				c.ClearBufferfv(r.enum(), r.small(), []float32{1, 2, 3, 4})
			case 45:
				c.BindBufferBase(r.enum(), uint32(r.small()), buf())
			case 46:
				c.LoseContext()
				c.RestoreContext()
			case 47:
				c.TaskBoundary()
				c.GetError()
			}
		}
	})
}
