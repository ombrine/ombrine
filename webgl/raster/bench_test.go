package raster

import (
	"math/rand"
	"testing"

	"browser/webgl/sir"
	"browser/webgl/tex"
)

func benchDraw(b *testing.B, d *Draw, pixels float64) {
	r := New()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := r.Draw(d); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(pixels*float64(b.N)/b.Elapsed().Seconds()/1e6, "Mpix/s")
}

// BenchmarkFill1080p: two triangles covering 1920x1080, constant colour.
func BenchmarkFill1080p(b *testing.B) {
	fb := newFB(b, 1920, 1080, tex.RGBA8, 0)
	st := DefaultState(1920, 1080)
	v := verts(-1, -1, 1, -1, -1, 1, 1, 1)
	benchDraw(b, &Draw{Mode: TRIANGLE_STRIP, Verts: v, State: &st, FB: fb, NewShader: solid([4]float32{1, 0.5, 0.25, 1})}, 1920*1080)
}

// BenchmarkFill1080pVarying: same with a vec4 colour varying.
func BenchmarkFill1080pVarying(b *testing.B) {
	fb := newFB(b, 1920, 1080, tex.RGBA8, 0)
	st := DefaultState(1920, 1080)
	v := verts(-1, -1, 1, -1, -1, 1, 1, 1)
	v.NVar = 4
	v.Var = []float32{1, 0, 0, 1, 0, 1, 0, 1, 0, 0, 1, 1, 1, 1, 1, 1}
	benchDraw(b, &Draw{Mode: TRIANGLE_STRIP, Verts: v, State: &st, FB: fb, NewShader: varShader()}, 1920*1080)
}

// BenchmarkFill1080pDepthBlend: varying colour, depth test and alpha blending.
func BenchmarkFill1080pDepthBlend(b *testing.B) {
	fb := newFB(b, 1920, 1080, tex.RGBA8, tex.DEPTH24_STENCIL8)
	st := DefaultState(1920, 1080)
	st.DepthTest, st.DepthFunc = true, ALWAYS
	st.Blend[0] = BlendState{Enable: true, SrcRGB: SRC_ALPHA, DstRGB: ONE_MINUS_SRC_ALPHA, SrcAlpha: ONE, DstAlpha: ONE_MINUS_SRC_ALPHA, EqRGB: FUNC_ADD, EqAlpha: FUNC_ADD}
	v := verts(-1, -1, 1, -1, -1, 1, 1, 1)
	v.NVar = 4
	v.Var = []float32{1, 0, 0, 0.5, 0, 1, 0, 0.5, 0, 0, 1, 0.5, 1, 1, 1, 0.5}
	benchDraw(b, &Draw{Mode: TRIANGLE_STRIP, Verts: v, State: &st, FB: fb, NewShader: varShader()}, 1920*1080)
}

// BenchmarkSmallTris100k: 100k right triangles with 12-pixel legs (72
// pixels each) at random positions, vec4 varying.
func BenchmarkSmallTris100k(b *testing.B) {
	const W, H = 1920, 1080
	fb := newFB(b, W, H, tex.RGBA8, 0)
	st := DefaultState(W, H)
	rng := rand.New(rand.NewSource(1))
	v := &Vertices{NVar: 4}
	for i := 0; i < 100000; i++ {
		x := rng.Float32() * (W - 12)
		y := rng.Float32() * (H - 12)
		for _, p := range [][2]float32{{x, y}, {x + 12, y}, {x, y + 12}} {
			v.Pos = append(v.Pos, p[0]/W*2-1, p[1]/H*2-1, 0, 1)
			v.Var = append(v.Var, rng.Float32(), rng.Float32(), rng.Float32(), 1)
		}
	}
	benchDraw(b, &Draw{Mode: TRIANGLES, Verts: v, State: &st, FB: fb, NewShader: varShader()}, 100000*72)
}

// BenchmarkSampleBilinearRGBA8: tex.Bound RGBA8 2D LINEAR/REPEAT, 64 lanes per call.
func BenchmarkSampleBilinearRGBA8(b *testing.B)  { benchSample(b, tex.RGBA8, tex.LINEAR) }
func BenchmarkSampleTrilinearRGBA8(b *testing.B) { benchSample(b, tex.RGBA8, tex.LINEAR_MIPMAP_LINEAR) }
func BenchmarkSampleBilinearSRGB8A8(b *testing.B) {
	benchSample(b, tex.SRGB8_ALPHA8, tex.LINEAR)
}
func BenchmarkSampleTrilinearSRGB8A8(b *testing.B) {
	benchSample(b, tex.SRGB8_ALPHA8, tex.LINEAR_MIPMAP_LINEAR)
}

// benchSample measures 64-lane 2D lookups of a 256x256 texture (with
// mipmaps and derivatives of 2.5 texels per pixel for mipmap filters).
func benchSample(b *testing.B, internal, minFilter uint32) {
	t := tex.NewTexture(tex.Target2D)
	img, _ := t.Allocate(0, 0, tex.Lookup(internal), internal, 256, 256, 1)
	for i := range img.Data {
		img.Data[i] = byte(i * 13)
	}
	t.GenerateMipmap(tex.Caps{WebGL2: true})
	s := tex.DefaultSampler()
	s.MinFilter = minFilter
	bd := tex.Bind(t, &s, tex.Caps{WebGL2: true})
	q := &sir.TexQuery{Kind: sir.TexSample, Type: sir.TSampler2D, N: 64, Active: ^uint64(0)}
	rng := rand.New(rand.NewSource(1))
	for k := 0; k < 3; k++ {
		q.Coord[k] = make([]float32, 64)
		q.DPdx[k] = make([]float32, 64)
		q.DPdy[k] = make([]float32, 64)
	}
	for k := 0; k < 4; k++ {
		q.Out[k] = make([]float32, 64)
	}
	for i := 0; i < 64; i++ {
		q.Coord[0][i], q.Coord[1][i] = rng.Float32()*3, rng.Float32()*3
		q.DPdx[0][i], q.DPdy[1][i] = 2.5/256, 2.5/256
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bd.Sample(q)
	}
	b.ReportMetric(64*float64(b.N)/b.Elapsed().Seconds()/1e6, "Msamples/s")
}
