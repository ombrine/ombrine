package raster

import (
	"math"
	"math/rand"
	"sync/atomic"
	"testing"

	"browser/webgl/tex"
)

type funcShader func(b *FragBatch)

func (f funcShader) Shade(b *FragBatch) { f(b) }

func shaderOf(f func(b *FragBatch)) func(int) Shader {
	return func(int) Shader { return funcShader(f) }
}

// constant colour shader (Out[0] = c).
func solid(c [4]float32) func(int) Shader {
	return shaderOf(func(b *FragBatch) {
		for i := 0; i < b.N; i++ {
			for k := 0; k < 4; k++ {
				b.Out[0][k][i] = c[k]
			}
		}
	})
}

// varying shader: Out[0] = Var[0..3].
func varShader() func(int) Shader {
	return shaderOf(func(b *FragBatch) {
		for i := 0; i < b.N; i++ {
			for k := 0; k < 4 && k < b.NVar; k++ {
				b.Out[0][k][i] = b.Var[k][i]
			}
		}
	})
}

func newFB(t testing.TB, w, h int, color, ds uint32) *Framebuffer {
	fb := &Framebuffer{DrawBuffers: DefaultDrawBuffers}
	if color != 0 {
		img, err := tex.NewImage(tex.Lookup(color), color, w, h, 1)
		if err != nil {
			t.Fatal(err)
		}
		fb.Color[0] = Attachment{Img: img}
	}
	if ds != 0 {
		img, err := tex.NewImage(tex.Lookup(ds), ds, w, h, 1)
		if err != nil {
			t.Fatal(err)
		}
		if img.Fmt.HasDepth() {
			fb.Depth = Attachment{Img: img}
		}
		if img.Fmt.HasStencil() {
			fb.Stencil = Attachment{Img: img}
		}
	}
	return fb
}

func px(fb *Framebuffer, x, y int) []byte {
	img := fb.Color[0].Img
	o := img.Offset(x, y, 0)
	return img.Data[o : o+img.Fmt.Bytes]
}

// ndc builds clip positions from window-space-like NDC pairs (w = 1).
func verts(xy ...float32) *Vertices {
	v := &Vertices{}
	for i := 0; i+1 < len(xy); i += 2 {
		v.Pos = append(v.Pos, xy[i], xy[i+1], 0, 1)
	}
	return v
}

// win converts window coordinates to NDC for a w x h viewport.
func win(w, h int, xy ...float32) []float32 {
	out := make([]float32, len(xy))
	for i := range xy {
		if i%2 == 0 {
			out[i] = xy[i]/float32(w)*2 - 1
		} else {
			out[i] = xy[i]/float32(h)*2 - 1
		}
	}
	return out
}

func countShader() func(int) Shader {
	return solid([4]float32{1.0 / 255, 0, 0, 0})
}

func additive(st *State) {
	st.Blend[0] = BlendState{Enable: true, SrcRGB: ONE, DstRGB: ONE, SrcAlpha: ONE, DstAlpha: ONE, EqRGB: FUNC_ADD, EqAlpha: FUNC_ADD}
}

// TestFillConvention: a mesh of triangles sharing edges hits every pixel
// inside exactly once.
func TestFillConvention(t *testing.T) {
	const W, H = 40, 40
	for _, workers := range []int{1, 4} {
		r := NewWithWorkers(workers)
		fb := newFB(t, W, H, tex.RGBA8, 0)
		st := DefaultState(W, H)
		additive(&st)
		rng := rand.New(rand.NewSource(3))
		// Grid of jittered points, triangulated.
		const N = 6
		var pts [N + 1][N + 1][2]float32
		for j := 0; j <= N; j++ {
			for i := 0; i <= N; i++ {
				x := float32(i) * W / N
				y := float32(j) * H / N
				if i > 0 && i < N {
					x += float32(rng.Intn(3)-1) + 0.37*float32(rng.Intn(2))
				}
				if j > 0 && j < N {
					y += float32(rng.Intn(3)-1) + 0.5*float32(rng.Intn(2))
				}
				pts[j][i] = [2]float32{x, y}
			}
		}
		var xy []float32
		for j := 0; j < N; j++ {
			for i := 0; i < N; i++ {
				a, b, c, d := pts[j][i], pts[j][i+1], pts[j+1][i], pts[j+1][i+1]
				if (i+j)&1 == 0 {
					xy = append(xy, a[0], a[1], b[0], b[1], d[0], d[1], a[0], a[1], d[0], d[1], c[0], c[1])
				} else {
					xy = append(xy, a[0], a[1], b[0], b[1], c[0], c[1], b[0], b[1], d[0], d[1], c[0], c[1])
				}
			}
		}
		if err := r.Draw(&Draw{Mode: TRIANGLES, Verts: verts(win(W, H, xy...)...), State: &st, FB: fb, NewShader: countShader()}); err != nil {
			t.Fatal(err)
		}
		for y := 0; y < H; y++ {
			for x := 0; x < W; x++ {
				if v := px(fb, x, y)[0]; v != 1 {
					t.Fatalf("workers %d: pixel %d,%d hit %d times", workers, x, y, v)
				}
			}
		}
	}
}

func TestFanAndStripShareEdges(t *testing.T) {
	const W, H = 32, 32
	r := New()
	fb := newFB(t, W, H, tex.RGBA8, 0)
	st := DefaultState(W, H)
	additive(&st)
	// Fan around the centre covering the whole viewport.
	c := []float32{16.3, 15.7}
	ring := [][2]float32{{0, 0}, {11, 0}, {32, 0}, {32, 13}, {32, 32}, {20, 32}, {0, 32}, {0, 9}, {0, 0}}
	xy := []float32{c[0], c[1]}
	for _, p := range ring {
		xy = append(xy, p[0], p[1])
	}
	r.Draw(&Draw{Mode: TRIANGLE_FAN, Verts: verts(win(W, H, xy...)...), State: &st, FB: fb, NewShader: countShader()})
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			if v := px(fb, x, y)[0]; v != 1 {
				t.Fatalf("fan: pixel %d,%d hit %d times", x, y, v)
			}
		}
	}
}

func TestInterpolation(t *testing.T) {
	const W, H = 16, 16
	r := New()
	fb := newFB(t, W, H, tex.RGBA32F, 0)
	st := DefaultState(W, H)
	// Perspective: a full-screen quad with per-vertex w; varying u = x_ndc.
	v := &Vertices{NVar: 1}
	ws := []float32{1, 3, 1, 3}
	corners := [][2]float32{{-1, -1}, {1, -1}, {-1, 1}, {1, 1}}
	us := []float32{0, 1, 0, 1}
	for i, c := range corners {
		w := ws[i]
		v.Pos = append(v.Pos, c[0]*w, c[1]*w, 0, w)
		v.Var = append(v.Var, us[i])
	}
	r.Draw(&Draw{Mode: TRIANGLE_STRIP, Verts: v, State: &st, FB: fb, NewShader: varShader()})
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			// screen-space s along x; perspective-correct u = s/w1 / ((1-s)/w0 + s/w1)
			s := (float64(x) + 0.5) / W
			want := (s / 3) / ((1-s)/1 + s/3)
			got := float64(tex.Lookup(tex.RGBA32F).LoadF(px(fb, x, y))[0])
			if math.Abs(got-want) > 1e-5 {
				t.Fatalf("pixel %d,%d u = %v want %v", x, y, got, want)
			}
		}
	}
}

func TestFlatProvoking(t *testing.T) {
	const W, H = 8, 8
	r := New()
	fb := newFB(t, W, H, tex.RGBA32UI, 0)
	st := DefaultState(W, H)
	v := &Vertices{NVar: 1, Flat: []bool{true}}
	nan := math.Float32frombits(0x7F800001) // signalling NaN bits must survive
	for i, p := range [][2]float32{{-1, -1}, {1, -1}, {-1, 1}} {
		v.Pos = append(v.Pos, p[0], p[1], 0, 1)
		v.Var = append(v.Var, []float32{1, 2, nan}[i])
	}
	r.Draw(&Draw{Mode: TRIANGLES, Verts: v, State: &st, FB: fb, NewShader: shaderOf(func(b *FragBatch) {
		for i := 0; i < b.N; i++ {
			b.OutI[0][0][i] = int32(math.Float32bits(b.Var[0][i]))
		}
	})})
	if got := tex.Lookup(tex.RGBA32UI).LoadI(px(fb, 0, 0))[0]; uint32(got) != 0x7F800001 {
		t.Fatalf("flat value bits %#x", uint32(got))
	}
}

func TestClipping(t *testing.T) {
	const W, H = 16, 16
	r := New()
	st := DefaultState(W, H)
	// A huge triangle covering everything, partly behind the eye.
	fb := newFB(t, W, H, tex.RGBA8, 0)
	v := &Vertices{Pos: []float32{-1e6, -1e6, 0, 1, 1e6, -1e6, 0, 1, 0, 1e6, 0.5, 1, 0, 0, -5, -1}}
	r.Draw(&Draw{Mode: TRIANGLES, Verts: v, State: &st, FB: fb, NewShader: solid([4]float32{1, 1, 1, 1})})
	n := 0
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			if px(fb, x, y)[0] == 255 {
				n++
			}
		}
	}
	if n != W*H {
		t.Fatalf("huge triangle covered %d pixels", n)
	}
	// Triangle entirely beyond the far plane: nothing.
	fb = newFB(t, W, H, tex.RGBA8, 0)
	v = &Vertices{Pos: []float32{-1, -1, 2, 1, 1, -1, 2, 1, 0, 1, 2, 1}}
	r.Draw(&Draw{Mode: TRIANGLES, Verts: v, State: &st, FB: fb, NewShader: solid([4]float32{1, 1, 1, 1})})
	if px(fb, 8, 8)[0] != 0 {
		t.Fatal("triangle beyond far plane drawn")
	}
	// Near clipping keeps the visible half: z from -2 (outside) to 0.
	fb = newFB(t, W, H, tex.RGBA8, 0)
	v = &Vertices{Pos: []float32{-1, -1, -3, 1, 1, -1, -3, 1, -1, 1, 1, 1, 1, 1, 1, 1}}
	r.Draw(&Draw{Mode: TRIANGLE_STRIP, Verts: v, State: &st, FB: fb, NewShader: solid([4]float32{1, 1, 1, 1})})
	if px(fb, 8, 2)[0] != 0 || px(fb, 8, 13)[0] != 255 {
		t.Fatalf("near clip: bottom %d top %d", px(fb, 8, 2)[0], px(fb, 8, 13)[0])
	}
	// NaN and Inf positions are dropped without panics.
	v = &Vertices{Pos: []float32{float32(math.NaN()), 0, 0, 1, 1, 0, 0, 1, 0, 1, 0, 1, float32(math.Inf(1)), 0, 0, 1, 1, 1, 0, 1, 0, 0, 0, 0}}
	if err := r.Draw(&Draw{Mode: TRIANGLES, Verts: v, State: &st, FB: fb, NewShader: solid([4]float32{1, 1, 1, 1})}); err != nil {
		t.Fatal(err)
	}
}

func TestCullAndFacing(t *testing.T) {
	const W, H = 8, 8
	r := New()
	st := DefaultState(W, H)
	st.CullFace = true
	cw := verts(-1, -1, -1, 1, 1, -1) // clockwise in window space (y up)
	fb := newFB(t, W, H, tex.RGBA8, 0)
	r.Draw(&Draw{Mode: TRIANGLES, Verts: cw, State: &st, FB: fb, NewShader: solid([4]float32{1, 1, 1, 1})})
	if px(fb, 1, 1)[0] != 0 {
		t.Fatal("back face not culled")
	}
	st.FrontFace = CW
	var front uint64
	r.Draw(&Draw{Mode: TRIANGLES, Verts: cw, State: &st, FB: fb, NewShader: shaderOf(func(b *FragBatch) {
		front |= b.Front & b.Covered
		for i := 0; i < b.N; i++ {
			b.Out[0][0][i] = 1
		}
	})})
	if px(fb, 1, 1)[0] != 255 || front == 0 {
		t.Fatal("CW front face not drawn / not front facing")
	}
}

func TestDepthStencil(t *testing.T) {
	const W, H = 4, 4
	r := New()
	fb := newFB(t, W, H, tex.RGBA8, tex.DEPTH24_STENCIL8)
	st := DefaultState(W, H)
	r.Clear(fb, &st, COLOR_BUFFER_BIT|DEPTH_BUFFER_BIT|STENCIL_BUFFER_BIT, [4]float32{0, 0, 0, 0}, 1, 0)
	st.DepthTest = true
	full := func(z float32) *Vertices {
		return &Vertices{Pos: []float32{-1, -1, z, 1, 3, -1, z, 1, -1, 3, z, 1}}
	}
	var samples atomic.Int64
	r.Draw(&Draw{Mode: TRIANGLES, Verts: full(0), State: &st, FB: fb, NewShader: solid([4]float32{1, 0, 0, 1}), Samples: &samples})
	r.Draw(&Draw{Mode: TRIANGLES, Verts: full(0.5), State: &st, FB: fb, NewShader: solid([4]float32{0, 1, 0, 1}), Samples: &samples})
	if p := px(fb, 1, 1); p[0] != 255 || p[1] != 0 {
		t.Fatalf("depth LESS: %v", p)
	}
	if samples.Load() != W*H {
		t.Fatalf("samples %d", samples.Load())
	}
	for _, c := range []struct {
		fn   uint32
		z    float32
		pass bool
	}{{LEQUAL, 0, true}, {EQUAL, 0, true}, {GREATER, 0, false}, {GREATER, -0.5, false}, {GEQUAL, -0.5, false}, {NOTEQUAL, 0, false}, {ALWAYS, 0.9, true}, {NEVER, -1, false}} {
		st.DepthFunc = c.fn
		st.DepthMask = false
		var n atomic.Int64
		r.Draw(&Draw{Mode: TRIANGLES, Verts: full(c.z), State: &st, FB: fb, NewShader: solid([4]float32{0, 0, 1, 1}), Samples: &n})
		if (n.Load() == W*H) != c.pass {
			t.Errorf("depth func %#x z %v: %d passed", c.fn, c.z, n.Load())
		}
	}
	// Stencil: write 3 with REPLACE, then draw only where stencil == 3,
	// incrementing; check values.
	st = DefaultState(W, H)
	st.StencilTest = true
	st.StencilFront = StencilFace{Func: ALWAYS, Ref: 3, ValueMask: 0xFF, WriteMask: 0xFF, Fail: KEEP, ZFail: KEEP, ZPass: REPLACE}
	half := &Vertices{Pos: []float32{-1, -1, 0, 1, 0, -1, 0, 1, -1, 3, 0, 1, 0, -1, 0, 1, 0, 3, 0, 1, -1, 3, 0, 1}}
	r.Draw(&Draw{Mode: TRIANGLES, Verts: half, State: &st, FB: fb, NewShader: solid([4]float32{0, 0, 0, 1})})
	st.StencilFront = StencilFace{Func: EQUAL, Ref: 3, ValueMask: 0xFF, WriteMask: 0x0F, Fail: INVERT, ZFail: KEEP, ZPass: INCR}
	r.Draw(&Draw{Mode: TRIANGLES, Verts: full(0), State: &st, FB: fb, NewShader: solid([4]float32{1, 1, 1, 1})})
	sf := tex.Lookup(tex.DEPTH24_STENCIL8)
	sv := func(x, y int) uint8 {
		img := fb.Stencil.Img
		return sf.LoadStencil(img.Data[img.Offset(x, y, 0):])
	}
	if sv(0, 0) != 4 || sv(3, 0) != 0x0F {
		t.Fatalf("stencil values %d %d", sv(0, 0), sv(3, 0))
	}
	if px(fb, 0, 0)[0] != 255 || px(fb, 3, 0)[0] == 255 {
		t.Fatalf("stencil test colours %v %v", px(fb, 0, 0), px(fb, 3, 0))
	}
	// Stencil ops table.
	for _, c := range []struct {
		op      uint32
		in, out uint8
	}{{KEEP, 5, 5}, {ZERO, 5, 0}, {REPLACE, 5, 9}, {INCR, 255, 255}, {DECR, 0, 0}, {INVERT, 0x0F, 0xF0}, {INCR_WRAP, 255, 0}, {DECR_WRAP, 0, 255}} {
		if got := stencilOp(c.op, c.in, 9); got != c.out {
			t.Errorf("stencil op %#x(%d) = %d want %d", c.op, c.in, got, c.out)
		}
	}
}

func TestBlend(t *testing.T) {
	s := [4]float32{0.8, 0.4, 0.2, 0.5}
	d := [4]float32{0.2, 0.6, 1, 0.25}
	c := [4]float32{0.1, 0.2, 0.3, 0.4}
	for _, cs := range []struct {
		bs   BlendState
		want [4]float32
	}{
		{BlendState{SrcRGB: SRC_ALPHA, DstRGB: ONE_MINUS_SRC_ALPHA, SrcAlpha: ONE, DstAlpha: ZERO, EqRGB: FUNC_ADD, EqAlpha: FUNC_ADD}, [4]float32{0.5, 0.5, 0.6, 0.5}},
		{BlendState{SrcRGB: ONE, DstRGB: ONE, SrcAlpha: ONE, DstAlpha: ONE, EqRGB: FUNC_SUBTRACT, EqAlpha: FUNC_REVERSE_SUBTRACT}, [4]float32{0.6, -0.2, -0.8, -0.25}},
		{BlendState{EqRGB: MIN, EqAlpha: MAX}, [4]float32{0.2, 0.4, 0.2, 0.5}},
		{BlendState{SrcRGB: CONSTANT_COLOR, DstRGB: ONE_MINUS_CONSTANT_ALPHA, SrcAlpha: CONSTANT_ALPHA, DstAlpha: ZERO, EqRGB: FUNC_ADD, EqAlpha: FUNC_ADD}, [4]float32{0.8*0.1 + 0.2*0.6, 0.4*0.2 + 0.6*0.6, 0.2*0.3 + 1*0.6, 0.5 * 0.4}},
		{BlendState{SrcRGB: SRC_ALPHA_SATURATE, DstRGB: DST_COLOR, SrcAlpha: SRC_ALPHA_SATURATE, DstAlpha: ONE_MINUS_DST_ALPHA, EqRGB: FUNC_ADD, EqAlpha: FUNC_ADD}, [4]float32{0.8*0.5 + 0.04, 0.4*0.5 + 0.36, 0.2*0.5 + 1, 0.5 + 0.25*0.75}},
	} {
		got := blend(&cs.bs, &s, &d, &c)
		for k := 0; k < 4; k++ {
			if math.Abs(float64(got[k]-cs.want[k])) > 1e-6 {
				t.Errorf("blend %+v = %v want %v", cs.bs, got, cs.want)
				break
			}
		}
	}
	// Fixed-point target clamps the source; float target does not.
	const W, H = 2, 2
	r := New()
	for _, f := range []uint32{tex.RGBA8, tex.RGBA16F} {
		fb := newFB(t, W, H, f, 0)
		st := DefaultState(W, H)
		additive(&st)
		tri := verts(-1, -1, 3, -1, -1, 3)
		r.Draw(&Draw{Mode: TRIANGLES, Verts: tri, State: &st, FB: fb, NewShader: solid([4]float32{2, -1, 0.5, 1})})
		v := fb.Color[0].Img.Fmt.LoadF(px(fb, 0, 0))
		if f == tex.RGBA8 && (v[0] != 1 || v[1] != 0) {
			t.Errorf("RGBA8 clamp %v", v)
		}
		if f == tex.RGBA16F && (v[0] != 2 || v[1] != -1) {
			t.Errorf("RGBA16F unclamped %v", v)
		}
	}
	// sRGB target: blending in linear space, stored encoded.
	fb := newFB(t, W, H, tex.SRGB8_ALPHA8, 0)
	st := DefaultState(W, H)
	r.Draw(&Draw{Mode: TRIANGLES, Verts: verts(-1, -1, 3, -1, -1, 3), State: &st, FB: fb, NewShader: solid([4]float32{0.5, 0, 0, 1})})
	if got := px(fb, 0, 0)[0]; got != 188 {
		t.Errorf("sRGB encode %d", got)
	}
}

// TestBlendFastPaths checks the dc.simple "over" path (and the integer
// depth compare) against blend() and the generic per-fragment path.
func TestBlendFastPaths(t *testing.T) {
	const W, H = 8, 8
	r := New()
	rng := rand.New(rand.NewSource(3))
	for _, bs := range []BlendState{
		{Enable: true, SrcRGB: ONE, DstRGB: ONE_MINUS_SRC_ALPHA, SrcAlpha: ONE, DstAlpha: ONE_MINUS_SRC_ALPHA, EqRGB: FUNC_ADD, EqAlpha: FUNC_ADD},
		{Enable: true, SrcRGB: SRC_ALPHA, DstRGB: ONE_MINUS_SRC_ALPHA, SrcAlpha: ONE, DstAlpha: ONE_MINUS_SRC_ALPHA, EqRGB: FUNC_ADD, EqAlpha: FUNC_ADD},
		{Enable: true, SrcRGB: SRC_ALPHA, DstRGB: ONE_MINUS_SRC_ALPHA, SrcAlpha: SRC_ALPHA, DstAlpha: ONE_MINUS_SRC_ALPHA, EqRGB: FUNC_ADD, EqAlpha: FUNC_ADD},
	} {
		if overMode(&bs) == overNone {
			t.Fatalf("%+v not a fast mode", bs)
		}
		for _, src := range [][4]float32{{0.3, 0.6, 0.9, 0.5}, {1.5, -0.2, 0.7, 1}, {0.2, 0.1, 0, 0}, {0.9, 0.9, 0.9, 0.01}} {
			for _, dsf := range []uint32{0, tex.DEPTH24_STENCIL8, tex.DEPTH_COMPONENT16} {
				fb := newFB(t, W, H, tex.RGBA8, dsf)
				img := fb.Color[0].Img
				rng.Read(img.Data)
				before := append([]byte(nil), img.Data...)
				st := DefaultState(W, H)
				st.Blend[0] = bs
				if dsf != 0 {
					st.DepthTest, st.DepthFunc, st.DepthMask = true, LESS, true
					for i := range fb.Depth.Img.Data {
						fb.Depth.Img.Data[i] = 0xff
					}
				}
				r.Draw(&Draw{Mode: TRIANGLES, Verts: verts(-1, -1, 3, -1, -1, 3), State: &st, FB: fb, NewShader: solid(src)})
				s := clamp4(src)
				var c [4]float32
				for i := 0; i < len(before); i += 4 {
					d := [4]float32{u8f[before[i]], u8f[before[i+1]], u8f[before[i+2]], u8f[before[i+3]]}
					want := blend(&bs, &s, &d, &c)
					for k := 0; k < 4; k++ {
						if img.Data[i+k] != to8(want[k]) {
							t.Fatalf("%+v src %v ds %#x: byte %d = %d want %d", bs, src, dsf, i+k, img.Data[i+k], to8(want[k]))
						}
					}
				}
				if dsf != 0 {
					// depth 0.5 written and a second, farther draw fails
					f := fb.Depth.Img.Fmt
					if z := f.LoadDepth(fb.Depth.Img.Texel(3, 3, 0)); math.Abs(float64(z)-0.5) > 1e-4 {
						t.Fatalf("depth %v", z)
					}
					snap := append([]byte(nil), img.Data...)
					far := verts(-1, -1, 3, -1, -1, 3)
					for i := 2; i < len(far.Pos); i += 4 {
						far.Pos[i] = 0.01
					}
					r.Draw(&Draw{Mode: TRIANGLES, Verts: far, State: &st, FB: fb, NewShader: solid(src)})
					if string(snap) != string(img.Data) {
						t.Fatalf("farther draw passed the depth test")
					}
					st.DepthFunc = EQUAL
					r.Draw(&Draw{Mode: TRIANGLES, Verts: verts(-1, -1, 3, -1, -1, 3), State: &st, FB: fb, NewShader: solid([4]float32{0, 0, 0, 1})})
					if px(fb, 3, 3)[0] != 0 || px(fb, 3, 3)[3] != 255 {
						t.Fatalf("EQUAL depth draw failed %v", px(fb, 3, 3))
					}
				}
			}
		}
	}
	// Colour writes off with a stencil-only draw: the shader is skipped
	// but the stencil is written and samples are counted.
	fb := newFB(t, W, H, tex.RGBA8, tex.DEPTH24_STENCIL8)
	st := DefaultState(W, H)
	st.ColorMask[0] = [4]bool{}
	st.StencilTest = true
	sf := StencilFace{Func: ALWAYS, Ref: 7, ValueMask: 255, WriteMask: 255, Fail: KEEP, ZFail: KEEP, ZPass: REPLACE}
	st.StencilFront, st.StencilBack = sf, sf
	var shaded, samples atomic.Int64
	r.Draw(&Draw{Mode: TRIANGLES, Verts: verts(-1, -1, 3, -1, -1, 3), State: &st, FB: fb, Samples: &samples,
		NewShader: shaderOf(func(b *FragBatch) { shaded.Add(1) })})
	if shaded.Load() != 0 || samples.Load() != W*H || fb.Stencil.Img.Fmt.LoadStencil(fb.Stencil.Img.Texel(5, 5, 0)) != 7 {
		t.Fatalf("stencil-only draw: shaded %d samples %d", shaded.Load(), samples.Load())
	}
}

// TestScratchBounds: huge draws keep the retained scratch bounded
// (review suspected #1) by splitting into passes that give the same image
// as small draws; Release frees the scratch and the rasterizer still works.
func TestScratchBounds(t *testing.T) {
	const W, H, N = 2048, 2048, 70000
	// Thin diagonal slivers: each is binned to ~60 tiles (4M entries
	// in all) but covers few pixels. Some cross the guard band.
	v := &Vertices{}
	for i := 0; i < N; i++ {
		o := float32(i%97) / 97 * 0.01
		v.Pos = append(v.Pos, -1-o, -1, 0, 1, 1, 1-o, 0, 1, 1, 1-o-0.0002, 0, 1)
	}
	v.Pos[0], v.Pos[1] = -9, -9 // one crosses the guard band
	run := func(r *Rasterizer, parts int) *Framebuffer {
		fb := newFB(t, W, H, tex.RGBA8, 0)
		st := DefaultState(W, H)
		additive(&st)
		per := N / parts
		for p := 0; p < parts; p++ {
			vv := &Vertices{Pos: v.Pos[p*per*12 : (p+1)*per*12]}
			if err := r.Draw(&Draw{Mode: TRIANGLES, Verts: vv, State: &st, FB: fb, NewShader: countShader()}); err != nil {
				t.Fatal(err)
			}
		}
		return fb
	}
	r := NewWithWorkers(4)
	big := run(r, 1)
	if sb := r.ScratchBytes(); sb > 48<<20 {
		t.Fatalf("scratch %d bytes after a huge draw", sb)
	}
	small := run(New(), 70)
	if string(big.Color[0].Img.Data) != string(small.Color[0].Img.Data) {
		t.Fatal("multi-pass draw differs from small draws")
	}
	r.Release()
	if sb := r.ScratchBytes(); sb != 0 {
		t.Fatalf("scratch %d bytes after Release", sb)
	}
	fb := newFB(t, 4, 4, tex.RGBA8, 0)
	st := DefaultState(4, 4)
	r.Draw(&Draw{Mode: TRIANGLES, Verts: verts(-1, -1, 3, -1, -1, 3), State: &st, FB: fb, NewShader: solid([4]float32{1, 0, 0, 1})})
	if px(fb, 2, 2)[0] != 255 {
		t.Fatal("draw after Release")
	}
}

// TestDepthStencilPaths compares the combined D24S8 path with separate
// DEPTH_COMPONENT24 + STENCIL_INDEX8 attachments (the generic path).
func TestDepthStencilPaths(t *testing.T) {
	const W, H = 32, 32
	rng := rand.New(rand.NewSource(11))
	funcs := []uint32{NEVER, LESS, EQUAL, LEQUAL, GREATER, NOTEQUAL, GEQUAL, ALWAYS}
	ops := []uint32{KEEP, ZERO, REPLACE, INCR, DECR, INVERT, INCR_WRAP, DECR_WRAP}
	combined := newFB(t, W, H, tex.RGBA8, tex.DEPTH24_STENCIL8)
	split := newFB(t, W, H, tex.RGBA8, tex.DEPTH_COMPONENT24)
	sImg, _ := tex.NewImage(tex.Lookup(tex.STENCIL_INDEX8), tex.STENCIL_INDEX8, W, H, 1)
	split.Stencil = Attachment{Img: sImg}
	r := New()
	for i := 0; i < 200; i++ {
		st := DefaultState(W, H)
		st.DepthTest, st.StencilTest = true, true
		st.DepthFunc = funcs[rng.Intn(8)]
		st.DepthMask = rng.Intn(2) == 0
		for k := 0; k < 2; k++ {
			f := StencilFace{Func: funcs[rng.Intn(8)], Ref: int32(rng.Intn(4)), ValueMask: uint32(rng.Intn(256)), WriteMask: uint32(rng.Intn(256)),
				Fail: ops[rng.Intn(8)], ZFail: ops[rng.Intn(8)], ZPass: ops[rng.Intn(8)]}
			if rng.Intn(3) == 0 {
				f.Fail, f.ZFail, f.ZPass = KEEP, KEEP, KEEP
			}
			if k == 0 {
				st.StencilFront = f
			} else {
				st.StencilBack = f
			}
		}
		v := &Vertices{}
		for j := 0; j < 3; j++ {
			v.Pos = append(v.Pos, rng.Float32()*3-1.5, rng.Float32()*3-1.5, rng.Float32()*2-1, 1)
		}
		c := [4]float32{rng.Float32(), rng.Float32(), rng.Float32(), 1}
		for _, fb := range []*Framebuffer{combined, split} {
			r.Draw(&Draw{Mode: TRIANGLES, Verts: v, State: &st, FB: fb, NewShader: solid(c)})
		}
	}
	df := tex.Lookup(tex.DEPTH24_STENCIL8)
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			cp := combined.Depth.Img.Texel(x, y, 0)
			sp := split.Depth.Img.Texel(x, y, 0)
			if df.LoadStencil(cp) != sImg.Texel(x, y, 0)[0] || df.LoadDepth(cp) != split.Depth.Img.Fmt.LoadDepth(sp) ||
				string(px(combined, x, y)) != string(px(split, x, y)) {
				t.Fatalf("pixel %d,%d differs: stencil %d/%d depth %v/%v colour %v/%v", x, y, df.LoadStencil(cp), sImg.Texel(x, y, 0)[0],
					df.LoadDepth(cp), split.Depth.Img.Fmt.LoadDepth(sp), px(combined, x, y), px(split, x, y))
			}
		}
	}
}

func TestMRTAndMasks(t *testing.T) {
	const W, H = 2, 2
	r := New()
	fb := newFB(t, W, H, tex.RGBA8, 0)
	img2, _ := tex.NewImage(tex.Lookup(tex.R32I), tex.R32I, W, H, 1)
	fb.Color[2] = Attachment{Img: img2}
	fb.DrawBuffers = [4]int{0, 2, -1, -1}
	st := DefaultState(W, H)
	st.ColorMask[0] = [4]bool{true, false, true, false}
	r.Draw(&Draw{Mode: TRIANGLES, Verts: verts(-1, -1, 3, -1, -1, 3), State: &st, FB: fb, NewShader: shaderOf(func(b *FragBatch) {
		for i := 0; i < b.N; i++ {
			b.Out[0][0][i], b.Out[0][1][i], b.Out[0][2][i], b.Out[0][3][i] = 1, 1, 1, 1
			b.OutI[1][0][i] = -42
		}
	})})
	if p := px(fb, 1, 1); p[0] != 255 || p[1] != 0 || p[2] != 255 || p[3] != 0 {
		t.Fatalf("masked write %v", p)
	}
	if v := img2.Fmt.LoadI(img2.Data[img2.Offset(1, 1, 0):]); v[0] != -42 {
		t.Fatalf("integer MRT %v", v)
	}
}

func TestScissorAndViewport(t *testing.T) {
	const W, H = 16, 16
	r := New()
	fb := newFB(t, W, H, tex.RGBA8, 0)
	st := DefaultState(W, H)
	st.ScissorTest = true
	st.Scissor = [4]int{2, 3, 4, 5}
	st.Viewport = [4]int{0, 0, 8, 8}
	r.Draw(&Draw{Mode: TRIANGLES, Verts: verts(-1, -1, 3, -1, -1, 3), State: &st, FB: fb, NewShader: solid([4]float32{1, 1, 1, 1})})
	n := 0
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			in := x >= 2 && x < 6 && y >= 3 && y < 8
			if (px(fb, x, y)[0] == 255) != in {
				t.Fatalf("pixel %d,%d", x, y)
			}
			if in {
				n++
			}
		}
	}
}

func TestPointsAndLines(t *testing.T) {
	const W, H = 16, 16
	r := New()
	fb := newFB(t, W, H, tex.RGBA8, 0)
	st := DefaultState(W, H)
	v := verts(win(W, H, 8, 8)...)
	v.PointSize = []float32{4}
	var minS, maxS float32 = 9, -9
	r.Draw(&Draw{Mode: POINTS, Verts: v, State: &st, FB: fb, NewShader: shaderOf(func(b *FragBatch) {
		for i := 0; i < b.N; i++ {
			if b.Covered&(1<<uint(i)) != 0 {
				minS, maxS = min(minS, b.PointCoord[0][i]), max(maxS, b.PointCoord[0][i])
			}
			b.Out[0][0][i] = 1
		}
	})})
	n := 0
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			if px(fb, x, y)[0] == 255 {
				n++
				if x < 6 || x > 9 || y < 6 || y > 9 {
					t.Fatalf("point pixel %d,%d", x, y)
				}
			}
		}
	}
	if n != 16 || math.Abs(float64(minS)-0.125) > 1e-6 || math.Abs(float64(maxS)-0.875) > 1e-6 {
		t.Fatalf("point covered %d, point coord %v..%v", n, minS, maxS)
	}
	// Line strip: horizontal then vertical, shared vertex hit once.
	fb = newFB(t, W, H, tex.RGBA8, 0)
	additive(&st)
	lv := verts(win(W, H, 2, 4.5, 12, 4.5, 12, 14)...)
	r.Draw(&Draw{Mode: LINE_STRIP, Verts: lv, State: &st, FB: fb, NewShader: countShader()})
	n = 0
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			v := px(fb, x, y)[0]
			if v > 1 {
				t.Fatalf("line pixel %d,%d hit %d times", x, y, v)
			}
			n += int(v)
		}
	}
	if n != 20 {
		t.Fatalf("line strip covered %d pixels, want 20", n)
	}
	// Line loop closes.
	fb = newFB(t, W, H, tex.RGBA8, 0)
	r.Draw(&Draw{Mode: LINE_LOOP, Verts: verts(win(W, H, 2, 2, 12, 2, 12, 12)...), State: &st, FB: fb, NewShader: countShader()})
	if px(fb, 7, 7)[0] == 0 {
		t.Fatal("line loop not closed")
	}
	// Wide points whose centre is just outside the viewport still draw
	// their visible part (WebGL conformance clipping-wide-points).
	for _, c := range [][2]float32{{1.01, 0.5}, {0.5, 1.01}, {-1.01, 0.5}, {0.5, -1.01}} {
		fb = newFB(t, 1, 1, tex.RGBA8, 0)
		st1 := DefaultState(1, 1)
		pv := &Vertices{Pos: []float32{c[0], c[1], 0, 1}, PointSize: []float32{2}}
		r.Draw(&Draw{Mode: POINTS, Verts: pv, State: &st1, FB: fb, NewShader: solid([4]float32{0, 1, 0, 1})})
		if px(fb, 0, 0)[1] != 255 {
			t.Fatalf("wide point at %v not drawn", c)
		}
	}
	// Far outside (and with huge/inf window coordinates) nothing is drawn.
	for _, p := range [][4]float32{{3, 0, 0, 1}, {1e30, 0, 0, 1}, {1, 1, 0, 1e-39}, {0, 0, 2, 1}} {
		fb = newFB(t, 4, 4, tex.RGBA8, 0)
		st1 := DefaultState(4, 4)
		pv := &Vertices{Pos: p[:], PointSize: []float32{2}}
		r.Draw(&Draw{Mode: POINTS, Verts: pv, State: &st1, FB: fb, NewShader: solid([4]float32{0, 1, 0, 1})})
		for y := 0; y < 4; y++ {
			for x := 0; x < 4; x++ {
				if px(fb, x, y)[1] != 0 {
					t.Fatalf("point %v drew pixel %d,%d", p, x, y)
				}
			}
		}
	}
}

func TestPolygonOffset(t *testing.T) {
	const W, H = 4, 4
	r := New()
	fb := newFB(t, W, H, tex.RGBA8, tex.DEPTH_COMPONENT16)
	st := DefaultState(W, H)
	r.Clear(fb, &st, DEPTH_BUFFER_BIT, [4]float32{}, 1, 0)
	st.DepthTest = true
	full := &Vertices{Pos: []float32{-1, -1, 0, 1, 3, -1, 0, 1, -1, 3, 0, 1}}
	r.Draw(&Draw{Mode: TRIANGLES, Verts: full, State: &st, FB: fb, NewShader: solid([4]float32{1, 0, 0, 1})})
	st.DepthFunc = LEQUAL
	st.PolygonOffsetFill = true
	st.OffsetUnits = -2
	r.Draw(&Draw{Mode: TRIANGLES, Verts: full, State: &st, FB: fb, NewShader: solid([4]float32{0, 1, 0, 1})})
	st.OffsetUnits = 2
	r.Draw(&Draw{Mode: TRIANGLES, Verts: full, State: &st, FB: fb, NewShader: solid([4]float32{0, 0, 1, 1})})
	if p := px(fb, 1, 1); p[1] != 255 || p[2] != 0 {
		t.Fatalf("polygon offset %v", p)
	}
}

func TestEarlyZAndDiscard(t *testing.T) {
	const W, H = 8, 8
	r := New()
	fb := newFB(t, W, H, tex.RGBA8, tex.DEPTH_COMPONENT32F)
	st := DefaultState(W, H)
	r.Clear(fb, &st, DEPTH_BUFFER_BIT, [4]float32{}, 1, 0)
	st.DepthTest = true
	full := func(z float32) *Vertices { return &Vertices{Pos: []float32{-1, -1, z, 1, 3, -1, z, 1, -1, 3, z, 1}} }
	r.Draw(&Draw{Mode: TRIANGLES, Verts: full(0), State: &st, FB: fb, NewShader: solid([4]float32{1, 0, 0, 1})})
	shaded := 0
	r.Draw(&Draw{Mode: TRIANGLES, Verts: full(0.5), State: &st, FB: fb, NewShader: shaderOf(func(b *FragBatch) {
		for i := 0; i < b.N; i++ {
			if b.Covered&(1<<uint(i)) != 0 {
				shaded++
			}
		}
	})})
	if shaded != 0 {
		t.Fatalf("early-Z shaded %d occluded fragments", shaded)
	}
	// A discarding shader that kills every other lane, writing depth.
	r.Draw(&Draw{Mode: TRIANGLES, Verts: full(0.9), State: &st, FB: fb, Discards: true, WritesDepth: true,
		NewShader: shaderOf(func(b *FragBatch) {
			for i := 0; i < b.N; i++ {
				b.Out[0][1][i], b.Out[0][3][i] = 1, 1
				b.Depth[i] = 0.1
				if i&1 == 1 {
					b.Kill |= 1 << uint(i)
				}
			}
		})})
	if p := px(fb, 0, 0); p[1] != 255 {
		t.Fatalf("gl_FragDepth write %v", p)
	}
	if p := px(fb, 1, 0); p[1] == 255 {
		t.Fatalf("discarded lane written %v", p)
	}
}

func TestAbort(t *testing.T) {
	const W, H = 256, 256
	r := NewWithWorkers(2)
	fb := newFB(t, W, H, tex.RGBA8, 0)
	st := DefaultState(W, H)
	var ab atomic.Bool
	err := r.Draw(&Draw{Mode: TRIANGLES, Verts: verts(-1, -1, 3, -1, -1, 3), State: &st, FB: fb, Abort: &ab,
		NewShader: shaderOf(func(b *FragBatch) { ab.Store(true) })})
	if err != ErrAborted {
		t.Fatalf("abort: %v", err)
	}
	err = r.Draw(&Draw{Mode: TRIANGLES, Verts: verts(-1, -1, 3, -1, -1, 3), State: &st, FB: fb,
		NewShader: shaderOf(func(b *FragBatch) { panic("boom") })})
	if _, ok := err.(*PanicError); !ok {
		t.Fatalf("panic: %v", err)
	}
}

func TestClearAndBlit(t *testing.T) {
	const W, H = 8, 8
	r := New()
	fb := newFB(t, W, H, tex.RGBA8, tex.DEPTH24_STENCIL8)
	st := DefaultState(W, H)
	st.ScissorTest = true
	st.Scissor = [4]int{0, 0, 4, 8}
	st.ColorMask[0] = [4]bool{true, true, false, true}
	r.Clear(fb, &st, COLOR_BUFFER_BIT|DEPTH_BUFFER_BIT|STENCIL_BUFFER_BIT, [4]float32{1, 0.5, 1, 1}, 0.5, 0x1FF)
	if p := px(fb, 1, 1); p[0] != 255 || p[1] != 128 || p[2] != 0 || p[3] != 255 {
		t.Fatalf("clear %v", p)
	}
	if p := px(fb, 5, 1); p[0] != 0 {
		t.Fatalf("scissored clear %v", p)
	}
	ds := fb.Depth.Img
	if d, s := ds.Fmt.LoadDepth(ds.Data), ds.Fmt.LoadStencil(ds.Data); math.Abs(float64(d)-0.5) > 1e-6 || s != 0xFF {
		t.Fatalf("depth/stencil clear %v %v", d, s)
	}
	// ClearBuffer on an integer attachment.
	ifb := newFB(t, W, H, tex.RGBA16UI, 0)
	r.ClearBufferUI(ifb, nil, 0, [4]uint32{1, 2, 3, 65535})
	if v := ifb.Color[0].Img.Fmt.LoadI(px(ifb, 7, 7)); v != [4]int32{1, 2, 3, 65535} {
		t.Fatalf("clearBufferuiv %v", v)
	}
	// Blit: 2x upscale with a mirror in x.
	src := newFB(t, 2, 2, tex.RGBA8, 0)
	copy(src.Color[0].Img.Data, []byte{10, 0, 0, 255, 20, 0, 0, 255, 30, 0, 0, 255, 40, 0, 0, 255})
	dst := newFB(t, 4, 4, tex.RGBA8, 0)
	r.Blit(src, 0, dst, nil, 0, 0, 2, 2, 4, 0, 0, 4, COLOR_BUFFER_BIT, NEAREST)
	if px(dst, 0, 0)[0] != 20 || px(dst, 3, 0)[0] != 10 || px(dst, 0, 3)[0] != 40 {
		t.Fatalf("blit %v %v %v", px(dst, 0, 0), px(dst, 3, 0), px(dst, 0, 3))
	}
	// Out-of-source pixels untouched.
	dst2 := newFB(t, 4, 4, tex.RGBA8, 0)
	for i := range dst2.Color[0].Img.Data {
		dst2.Color[0].Img.Data[i] = 7
	}
	r.Blit(src, 0, dst2, nil, -2, 0, 2, 2, 0, 0, 4, 2, COLOR_BUFFER_BIT, LINEAR)
	if px(dst2, 0, 0)[0] != 7 || px(dst2, 3, 0)[0] == 7 {
		t.Fatalf("blit clipping %v %v", px(dst2, 0, 0), px(dst2, 3, 0))
	}
	// Depth blit.
	d2 := newFB(t, W, H, 0, tex.DEPTH24_STENCIL8)
	r.Blit(fb, 0, d2, nil, 0, 0, W, H, 0, 0, W, H, DEPTH_BUFFER_BIT|STENCIL_BUFFER_BIT, NEAREST)
	if s := d2.Stencil.Img.Fmt.LoadStencil(d2.Stencil.Img.Data); s != 0xFF {
		t.Fatalf("stencil blit %v", s)
	}
}

// FuzzDraw throws random geometry and state at the rasteriser.
func FuzzDraw(f *testing.F) {
	f.Add(int64(1), uint8(4), uint8(0))
	f.Add(int64(2), uint8(0), uint8(255))
	f.Fuzz(func(t *testing.T, seed int64, mode, flags uint8) {
		rng := rand.New(rand.NewSource(seed))
		const W, H = 37, 29
		fb := newFB(t, W, H, []uint32{tex.RGBA8, tex.RGBA16F, tex.R32UI, tex.SRGB8_ALPHA8}[flags&3], tex.DEPTH24_STENCIL8)
		st := DefaultState(W, H)
		st.DepthTest = flags&4 != 0
		st.StencilTest = flags&8 != 0
		st.CullFace = flags&16 != 0
		st.ScissorTest = flags&32 != 0
		st.Scissor = [4]int{rng.Intn(80) - 20, rng.Intn(80) - 20, rng.Intn(80) - 20, rng.Intn(80)}
		st.Viewport = [4]int{rng.Intn(100) - 50, rng.Intn(100) - 50, rng.Intn(200), rng.Intn(200)}
		st.PolygonOffsetFill = flags&64 != 0
		st.OffsetFactor, st.OffsetUnits = rng.Float32()*1e6, rng.Float32()*1e6
		st.Blend[0].Enable = flags&128 != 0
		st.Multisample = true
		st.SampleAlphaToCoverage = flags&1 != 0
		specials := []float32{0, 1, -1, float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1)), 1e30, -1e30, 1e-30, 3.4e38}
		n := rng.Intn(40)
		v := &Vertices{NVar: rng.Intn(5)}
		for i := 0; i < n; i++ {
			for k := 0; k < 4; k++ {
				x := rng.Float32()*4 - 2
				if rng.Intn(8) == 0 {
					x = specials[rng.Intn(len(specials))]
				}
				v.Pos = append(v.Pos, x)
			}
			for k := 0; k < v.NVar; k++ {
				v.Var = append(v.Var, rng.Float32())
			}
			v.PointSize = append(v.PointSize, specials[rng.Intn(len(specials))]*100)
		}
		if rng.Intn(2) == 0 {
			v.Flat = []bool{true, false}
		}
		var idx []uint32
		if rng.Intn(2) == 0 {
			for i := 0; i < rng.Intn(60); i++ {
				idx = append(idx, uint32(rng.Intn(n+3)))
			}
			if rng.Intn(4) == 0 {
				idx = append(idx, 0xFFFFFFFF)
			}
		}
		r := NewWithWorkers(1 + int(flags&3))
		err := r.Draw(&Draw{Mode: uint32(mode % 8), Verts: v, Indices: idx, State: &st, FB: fb, NewShader: varShader(),
			Discards: flags&2 != 0, WritesDepth: flags&1 != 0})
		if err != nil {
			t.Fatal(err)
		}
		r.Clear(fb, &st, COLOR_BUFFER_BIT|DEPTH_BUFFER_BIT|STENCIL_BUFFER_BIT, [4]float32{rng.Float32(), 2, -1, float32(math.NaN())}, 2, -5)
		r.Blit(fb, 0, fb, &st, rng.Intn(100)-50, rng.Intn(100)-50, rng.Intn(100)-50, rng.Intn(100)-50,
			rng.Intn(100)-50, rng.Intn(100)-50, rng.Intn(100)-50, rng.Intn(100)-50, COLOR_BUFFER_BIT|DEPTH_BUFFER_BIT, uint32(NEAREST+rng.Intn(2)))
	})
}
