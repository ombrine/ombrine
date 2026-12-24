package sir

import (
	"math"
	"testing"
	"time"
)

// Benchmarks reproducing the research prototype's shaders (REPORT.md
// section 0) as scalar IR, run over 64-lane batches (16 quads) and 4-lane
// batches (one quad, small triangles). Mlanes/s counts shaded lanes per
// second on one goroutine; unlike the prototype's Mpix/s it excludes
// rasterisation and interpolation.

// benchTex is a 256x256 bilinear REPEAT texture like the prototype's.
type benchTex struct{ texels [256 * 256][4]float32 }

func newBenchTex() *benchTex {
	t := &benchTex{}
	for y := 0; y < 256; y++ {
		for x := 0; x < 256; x++ {
			c := float32(((x>>4)^(y>>4))&1)*0.6 + 0.2
			t.texels[y*256+x] = [4]float32{c, float32(x) / 256, float32(y) / 256, 1}
		}
	}
	return t
}

func (t *benchTex) Sample(q *TexQuery) {
	for i := 0; i < q.N; i++ {
		if q.Active&(1<<uint(i)) == 0 {
			continue
		}
		u, v := q.Coord[0][i], q.Coord[1][i]
		fu := (u-float32(math.Floor(float64(u))))*256 - 0.5
		fv := (v-float32(math.Floor(float64(v))))*256 - 0.5
		x0, y0 := int(math.Floor(float64(fu))), int(math.Floor(float64(fv)))
		ax, ay := fu-float32(x0), fv-float32(y0)
		x1, y1 := (x0+1)&255, (y0+1)&255
		x0, y0 = x0&255, y0&255
		t00, t10, t01, t11 := &t.texels[y0*256+x0], &t.texels[y0*256+x1], &t.texels[y1*256+x0], &t.texels[y1*256+x1]
		w00, w10, w01, w11 := (1-ax)*(1-ay), ax*(1-ay), (1-ax)*ay, ax*ay
		for k := 0; k < 4; k++ {
			q.Out[k][i] = t00[k]*w00 + t10[k]*w10 + t01[k]*w01 + t11[k]*w11
		}
	}
}

type benchShader struct {
	p   *Program
	tex bool
}

// fragment interface shared by the benchmark shaders: v_color (4), v_uv
// (2), v_normal (3).
func benchFS() (*Builder, []Reg, []Reg, []Reg, []Reg) {
	b := NewBuilder(Fragment)
	col := b.Input("v_color", TVec4, FileF, 4, NotBuiltin)
	uv := b.Input("v_uv", TVec2, FileF, 2, NotBuiltin)
	nrm := b.Input("v_normal", TVec3, FileF, 3, NotBuiltin)
	out := b.Output("gl_FragColor", TVec4, FileF, 4, FragColor, 0)
	return b, col, uv, nrm, out
}

func shaderVColor() *Program {
	b, col, _, _, out := benchFS()
	for k := 0; k < 4; k++ {
		b.EmitTo(FMov, out[k], col[k], NoReg, NoReg)
	}
	return b.Program()
}

func texSample(b *Builder, uv []Reg) [4]Reg {
	s := b.Sampler("u_tex", TSampler2D)
	op := NewTexOp(TexSample, s)
	op.Coord = []Reg{uv[0], uv[1]}
	return b.Tex(op)
}

func shaderTexColor() *Program {
	b, col, uv, _, out := benchFS()
	t := texSample(b, uv)
	for k := 0; k < 4; k++ {
		b.EmitTo(FMul, out[k], t[k], col[k], NoReg)
	}
	return b.Program()
}

// phongBody emits the prototype's first 10 Phong ops and returns the
// colour before the final clamp.
func phongBody(b *Builder, col, uv, nrm []Reg) [4]Reg {
	// n = normalize(v_normal)
	l2 := b.Emit(FMad, nrm[2], nrm[2], b.Emit(FMad, nrm[1], nrm[1], b.Emit(FMul, nrm[0], nrm[0], NoReg)))
	k := b.Emit(FInvSqrt, l2, NoReg, NoReg)
	n := [3]Reg{b.Emit(FMul, nrm[0], k, NoReg), b.Emit(FMul, nrm[1], k, NoReg), b.Emit(FMul, nrm[2], k, NoReg)}
	dot := func(c [3]float32) Reg {
		d := b.Emit(FMul, n[0], b.FConst(c[0]), NoReg)
		d = b.Emit(FMad, n[1], b.FConst(c[1]), d)
		return b.Emit(FMad, n[2], b.FConst(c[2]), d)
	}
	zero := b.FConst(0)
	diff := b.Emit(FMax, dot([3]float32{0.577, 0.577, 0.577}), zero, NoReg)
	spec := b.Emit(FPow, b.Emit(FMax, dot([3]float32{0, 0, 1}), zero, NoReg), b.FConst(32), NoReg)
	t := texSample(b, uv)
	amb := b.FConst(0.1)
	var c [4]Reg
	for i := 0; i < 4; i++ {
		ambi := amb
		if i == 3 {
			ambi = zero
		}
		m := b.Emit(FMul, t[i], col[i], NoReg)
		m = b.Emit(FMad, m, diff, ambi)
		if i < 3 {
			m = b.Emit(FAdd, m, spec, NoReg)
		}
		c[i] = m
	}
	return c
}

func shaderPhong() *Program {
	b, col, uv, nrm, out := benchFS()
	c := phongBody(b, col, uv, nrm)
	zero, one := b.FConst(0), b.FConst(1)
	for i := 0; i < 4; i++ {
		b.EmitTo(FClamp, out[i], c[i], zero, one)
	}
	return b.Program()
}

// shaderHeavy: Phong plus 100 vec4 MADs (the prototype's ~110-op "PBR").
func shaderHeavy() *Program {
	b, col, uv, nrm, out := benchFS()
	c := phongBody(b, col, uv, nrm)
	kv := [4]float32{1.0001, 0.9999, 1.0, 1}
	zero, one := b.FConst(0), b.FConst(1)
	var ks [4]Reg
	for i := range ks {
		ks[i] = b.FConst(kv[i])
	}
	for r := 0; r < 100; r++ {
		for i := 0; i < 4; i++ {
			c[i] = b.Emit(FMad, c[i], ks[i], zero)
		}
	}
	for i := 0; i < 4; i++ {
		b.EmitTo(FClamp, out[i], c[i], zero, one)
	}
	return b.Program()
}

// shaderMVP: vertex shader gl_Position = u_mvp * a_pos; v_color = a_color;
// v_uv = a_uv.
func shaderMVP() *Program {
	b := NewBuilder(Vertex)
	mvp := b.Uniform("u_mvp", TMat4, 16)
	pos := b.Input("a_pos", TVec4, FileF, 4, NotBuiltin)
	col := b.Input("a_color", TVec4, FileF, 4, NotBuiltin)
	uv := b.Input("a_uv", TVec2, FileF, 2, NotBuiltin)
	gp := b.Output("gl_Position", TVec4, FileF, 4, Position, -1)
	vc := b.Output("v_color", TVec4, FileF, 4, NotBuiltin, 0)
	vu := b.Output("v_uv", TVec2, FileF, 2, NotBuiltin, 1)
	for r := 0; r < 4; r++ {
		acc := b.Emit(FMul, b.LoadU(FileF, mvp+r), pos[0], NoReg)
		for c := 1; c < 4; c++ {
			acc = b.Emit(FMad, b.LoadU(FileF, mvp+c*4+r), pos[c], acc)
		}
		b.EmitTo(FMov, gp[r], acc, NoReg, NoReg)
	}
	for k := 0; k < 4; k++ {
		b.EmitTo(FMov, vc[k], col[k], NoReg, NoReg)
	}
	for k := 0; k < 2; k++ {
		b.EmitTo(FMov, vu[k], uv[k], NoReg, NoReg)
	}
	return b.Program()
}

// MapLibre-like fragment shaders (fill, line, SDF symbol), with plain
// uniforms for the paint properties.

func mlUniforms(b *Builder, names ...string) []Reg {
	var r []Reg
	for _, n := range names {
		r = append(r, b.LoadU(FileF, b.Uniform(n, TFloat, 1)))
	}
	return r
}

// shaderFill: gl_FragColor = u_color * u_opacity.
func shaderFill() *Program {
	b := NewBuilder(Fragment)
	out := b.Output("gl_FragColor", TVec4, FileF, 4, FragColor, 0)
	u := mlUniforms(b, "r", "g", "b", "a", "u_opacity")
	for k := 0; k < 4; k++ {
		b.EmitTo(FMul, out[k], u[k], u[4], NoReg)
	}
	return b.Program()
}

// shaderLine: MapLibre's line fragment shader (antialiased edges).
func shaderLine() *Program {
	b := NewBuilder(Fragment)
	w2 := b.Input("v_width2", TVec2, FileF, 2, NotBuiltin)
	nrm := b.Input("v_normal", TVec2, FileF, 2, NotBuiltin)
	gs := b.Input("v_gamma_scale", TFloat, FileF, 1, NotBuiltin)[0]
	out := b.Output("gl_FragColor", TVec4, FileF, 4, FragColor, 0)
	u := mlUniforms(b, "r", "g", "b", "a", "u_opacity", "u_blur", "u_device_pixel_ratio")
	l2 := b.Emit(FMad, nrm[0], nrm[0], b.Emit(FMul, nrm[1], nrm[1], NoReg))
	dist := b.Emit(FMul, b.Emit(FSqrt, l2, NoReg, NoReg), w2[0], NoReg)
	blur2 := b.Emit(FMul, b.Emit(FAdd, u[5], b.Emit(FDiv, b.FConst(1), u[6], NoReg), NoReg), gs, NoReg)
	t1 := b.Emit(FSub, dist, b.Emit(FSub, w2[1], blur2, NoReg), NoReg)
	t2 := b.Emit(FSub, w2[0], dist, NoReg)
	alpha := b.Emit(FClamp, b.Emit(FDiv, b.Emit(FMin, t1, t2, NoReg), blur2, NoReg), b.FConst(0), b.FConst(1))
	sc := b.Emit(FMul, alpha, u[4], NoReg)
	for k := 0; k < 4; k++ {
		b.EmitTo(FMul, out[k], u[k], sc, NoReg)
	}
	return b.Program()
}

// shaderSDF: MapLibre's SDF symbol (text) fragment shader without halo.
func shaderSDF() *Program {
	b := NewBuilder(Fragment)
	uv := b.Input("v_data0", TVec2, FileF, 2, NotBuiltin)
	gs := b.Input("v_gamma_scale", TFloat, FileF, 1, NotBuiltin)[0]
	out := b.Output("gl_FragColor", TVec4, FileF, 4, FragColor, 0)
	u := mlUniforms(b, "r", "g", "b", "a", "u_opacity", "u_gamma", "u_buff", "u_fade")
	t := texSample(b, uv)
	g := b.Emit(FMul, u[5], gs, NoReg)
	alpha := b.Emit(FSmoothstep, b.Emit(FSub, u[6], g, NoReg), b.Emit(FAdd, u[6], g, NoReg), t[3])
	sc := b.Emit(FMul, b.Emit(FMul, alpha, u[4], NoReg), u[7], NoReg)
	for k := 0; k < 4; k++ {
		b.EmitTo(FMul, out[k], u[k], sc, NoReg)
	}
	return b.Program()
}

// shaderPow: three.js's linear-to-sRGB output transform on v_color:
// c <= 0.0031308 ? c*12.92 : pow(c, 0.41666)*1.055 - 0.055; alpha as is.
func shaderPow() *Program {
	b, col, _, _, out := benchFS()
	e, k1, k2, k3, th := b.FConst(0.41666), b.FConst(1.055), b.FConst(-0.055), b.FConst(12.92), b.FConst(0.0031308)
	for k := 0; k < 3; k++ {
		hi := b.Emit(FMad, b.Emit(FPow, col[k], e, NoReg), k1, k2)
		lo := b.Emit(FMul, col[k], k3, NoReg)
		b.EmitTo(FSel, out[k], b.Emit(FLe, col[k], th, NoReg), lo, hi)
	}
	b.EmitTo(FMov, out[3], col[3], NoReg, NoReg)
	return b.Program()
}

func benchRun(b *testing.B, p *Program, lanes int) {
	e, err := Prepare(p, nil)
	if err != nil {
		b.Fatal(err)
	}
	m := e.NewMachine()
	env := &Env{Uniforms: make([]uint32, e.UniformWords), Budget: NewBudget(0, time.Hour)}
	for i := range env.Uniforms {
		env.Uniforms[i] = math.Float32bits(float32(i%5) * 0.25)
	}
	if len(e.Samplers) > 0 {
		env.Textures = []Texture{newBenchTex()}
	}
	// Input rows: deterministic, plausible values.
	var saved [][]float32
	var rows []int
	for vi := range e.Inputs {
		for k, r := range e.Inputs[vi].Rows {
			row := make([]float32, MaxLanes)
			for l := range row {
				row[l] = float32(l%17)/17*float32(k+1) - 0.3*float32(vi)
			}
			saved = append(saved, row)
			rows = append(rows, r)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	nq := lanes / 4
	for i := 0; i < b.N; i++ {
		for j, r := range rows {
			copy(m.InF(r), saved[j][:lanes])
		}
		if p.Stage == Fragment {
			if _, err := m.RunFragment(env, nq, ^uint64(0)); err != nil {
				b.Fatal(err)
			}
		} else if err := m.RunVertex(env, lanes); err != nil {
			b.Fatal(err)
		}
	}
	sec := b.Elapsed().Seconds()
	if sec > 0 {
		b.ReportMetric(float64(b.N)*float64(lanes)/sec/1e6, "Mlanes/s")
	}
}

func BenchmarkVColor64(b *testing.B)   { benchRun(b, shaderVColor(), 64) }
func BenchmarkTexColor64(b *testing.B) { benchRun(b, shaderTexColor(), 64) }
func BenchmarkPhong64(b *testing.B)    { benchRun(b, shaderPhong(), 64) }
func BenchmarkHeavy64(b *testing.B)    { benchRun(b, shaderHeavy(), 64) }
func BenchmarkVColor4(b *testing.B)    { benchRun(b, shaderVColor(), 4) }
func BenchmarkTexColor4(b *testing.B)  { benchRun(b, shaderTexColor(), 4) }
func BenchmarkPhong4(b *testing.B)     { benchRun(b, shaderPhong(), 4) }
func BenchmarkHeavy4(b *testing.B)     { benchRun(b, shaderHeavy(), 4) }
func BenchmarkVertexMVP64(b *testing.B) { benchRun(b, shaderMVP(), 64) }
func BenchmarkFill64(b *testing.B)      { benchRun(b, shaderFill(), 64) }
func BenchmarkPow64(b *testing.B)       { benchRun(b, shaderPow(), 64) }
func BenchmarkLine64(b *testing.B)      { benchRun(b, shaderLine(), 64) }
func BenchmarkSDF64(b *testing.B)       { benchRun(b, shaderSDF(), 64) }
func BenchmarkFill4(b *testing.B)       { benchRun(b, shaderFill(), 4) }
func BenchmarkLine4(b *testing.B)       { benchRun(b, shaderLine(), 4) }

func BenchmarkPrepareHeavy(b *testing.B) {
	p := shaderHeavy()
	for i := 0; i < b.N; i++ {
		if _, err := Prepare(p, nil); err != nil {
			b.Fatal(err)
		}
	}
}

// TestBenchShadersCorrect checks the benchmark shaders against the
// reference interpreter.
func TestBenchShadersCorrect(t *testing.T) {
	for _, p := range []*Program{shaderVColor(), shaderTexColor(), shaderPhong(), shaderHeavy(), shaderMVP(), shaderFill(), shaderLine(), shaderSDF(), shaderPow()} {
		s := newSrc([]byte{9, 9, 9})
		checkDiff(t, p, s, true)
	}
}
