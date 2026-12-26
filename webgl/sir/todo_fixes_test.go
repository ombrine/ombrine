package sir

import (
	"math"
	"testing"
)

// TestTexFetchNilReturnsZero checks the documented contract of Env.Textures:
// a nil/missing texture returns (0,0,0,0) for TexFetch (like TexSize), and
// (0,0,0,1) for sampling.
func TestTexFetchNilReturnsZero(t *testing.T) {
	b := NewBuilder(Fragment)
	s := b.Sampler("s", TSampler2D)
	tFetch := NewTexOp(TexFetch, s)
	tFetch.Coord = []Reg{b.IConst(0), b.IConst(0)}
	tFetch.Lod = b.IConst(0)
	out := b.Output("o", TVec4, FileF, 4, NotBuiltin, 0)
	tFetch.DstF = FileF
	copy(tFetch.Dst[:], out)
	b.Tex(tFetch)

	e := mustPrepare(t, b.Program())
	m := e.NewMachine()
	env := env0(1)
	env.Textures = []Texture{nil}
	if _, err := m.RunFragment(env, 1, 0xF); err != nil {
		t.Fatal(err)
	}
	for k := 0; k < 4; k++ {
		if got := m.OutF(e.Outputs[0].Rows[k])[0]; got != 0 {
			t.Errorf("nil TexFetch chan %d = %v want 0", k, got)
		}
	}
}

type spyDerivTex struct {
	nonZero [3]bool
}

func (s *spyDerivTex) Sample(q *TexQuery) {
	for k := 0; k < 3; k++ {
		for i := 0; i < q.N; i++ {
			if q.DPdx[k][i] != 0 || q.DPdy[k][i] != 0 {
				s.nonZero[k] = true
			}
		}
	}
	for k := 0; k < 4; k++ {
		clear(q.Out[k][:q.N])
	}
}

// TestTex2DArrayDerivativesOnlyGrad checks that TexSample on a 2D array
// texture only builds per-quad derivatives for the 2 texture coordinates,
// not the unused layer coordinate.
func TestTex2DArrayDerivativesOnlyGrad(t *testing.T) {
	b := NewBuilder(Fragment)
	s := b.Sampler("sa", TSampler2DArray)
	in := b.Input("uvl", TVec3, FileF, 3, NotBuiltin)
	out := b.Output("o", TVec4, FileF, 4, NotBuiltin, 0)
	to := NewTexOp(TexSample, s)
	to.Coord = in
	to.DstF = FileF
	copy(to.Dst[:], out)
	b.Tex(to)

	e := mustPrepare(t, b.Program())
	m := e.NewMachine()
	for q := 0; q < 4; q++ {
		// Distinct values per pixel in all 3 coordinates including layer.
		m.InF(e.Inputs[0].Rows[0])[q] = float32(q)
		m.InF(e.Inputs[0].Rows[1])[q] = float32(q * 2)
		m.InF(e.Inputs[0].Rows[2])[q] = float32(q * 3)
	}
	spy := &spyDerivTex{}
	env := env0(1)
	env.Textures = []Texture{spy}
	if _, err := m.RunFragment(env, 1, 0xF); err != nil {
		t.Fatal(err)
	}
	if !spy.nonZero[0] || !spy.nonZero[1] {
		t.Errorf("expected non-zero derivatives for u,v: %v", spy.nonZero)
	}
	if spy.nonZero[2] {
		t.Errorf("unexpected derivative computed for unused 2D array layer coordinate")
	}
}

// TestFStepAndUnsignedCmpVSVariants verifies FStep (scalar edge / scalar x)
// and unsigned integer comparisons (ULt, ULe, UGt, UGe) with scalar operands
// use dedicated VS/SV variants (no splat row) and match refLane bit-identically.
func TestFStepAndUnsignedCmpVSVariants(t *testing.T) {
	// FStep with scalar edge: step(0.5, x) and scalar x: step(x, 0.5).
	t.Run("FStep", func(t *testing.T) {
		b := NewBuilder(Vertex)
		x := b.Input("x", TFloat, FileF, 1, NotBuiltin)[0]
		o1 := b.Output("o1", TFloat, FileF, 1, NotBuiltin, 0)[0]
		o2 := b.Output("o2", TFloat, FileF, 1, NotBuiltin, 1)[0]
		edge := b.FConst(0.5)
		b.EmitTo(FStep, o1, edge, x, NoReg)
		b.EmitTo(FStep, o2, x, edge, NoReg)
		p := b.Program()
		e := mustPrepare(t, p)
		if len(e.code.cSplat) != 0 {
			t.Fatalf("FStep SV/VS allocated %d constant splats; want 0", len(e.code.cSplat))
		}
		m := e.NewMachine()
		vals := []float32{-1, 0, 0.49999997, 0.5, 0.50000006, 1, float32(math.NaN()), float32(math.Inf(-1)), float32(math.Inf(1))}
		for l := 0; l < 64; l++ {
			m.InF(e.Inputs[0].Rows[0])[l] = vals[l%len(vals)]
		}
		if err := m.RunVertex(env0(0), 64); err != nil {
			t.Fatal(err)
		}
		st, _ := verify(p, func() *Limits { l := DefaultLimits(); return &l }())
		for l := 0; l < 64; l++ {
			v := vals[l%len(vals)]
			res := refLane(p, st, &refEnv{}, map[int]uint32{int(x): math.Float32bits(v)}, 1000)
			w1 := math.Float32frombits(res.regs[o1])
			w2 := math.Float32frombits(res.regs[o2])
			g1 := m.OutF(e.Outputs[0].Rows[0])[l]
			g2 := m.OutF(e.Outputs[1].Rows[0])[l]
			if math.Float32bits(g1) != math.Float32bits(w1) || math.Float32bits(g2) != math.Float32bits(w2) {
				t.Fatalf("lane %d (v=%v): got (%v,%v) want (%v,%v)", l, v, g1, g2, w1, w2)
			}
		}
	})

	// Unsigned compares with scalar RHS and scalar LHS (swapped).
	t.Run("UnsignedCmp", func(t *testing.T) {
		b := NewBuilder(Vertex)
		x := b.Input("x", TUint, FileI, 1, NotBuiltin)[0]
		c := b.IConst(int32(-2147483648)) // 0x80000000 as uint32
		ops := []Op{ULt, ULe, UGt, UGe}
		outs := make([]Reg, 0, 8)
		for idx, op := range ops {
			oVS := b.Output("vs", TInt, FileI, 1, NotBuiltin, idx*2)[0]
			oSV := b.Output("sv", TInt, FileI, 1, NotBuiltin, idx*2+1)[0]
			b.EmitTo(op, oVS, x, c, NoReg)
			b.EmitTo(op, oSV, c, x, NoReg)
			outs = append(outs, oVS, oSV)
		}
		p := b.Program()
		e := mustPrepare(t, p)
		if len(e.code.cSplat) != 0 {
			t.Fatalf("unsigned cmp VS allocated %d constant splats; want 0", len(e.code.cSplat))
		}
		m := e.NewMachine()
		vals := []int32{0, 1, 0x7fffffff, -0x80000000, -0x7fffffff, -2, -1, 42}
		for l := 0; l < 64; l++ {
			m.InI(e.Inputs[0].Rows[0])[l] = vals[l%len(vals)]
		}
		if err := m.RunVertex(env0(0), 64); err != nil {
			t.Fatal(err)
		}
		st, _ := verify(p, func() *Limits { l := DefaultLimits(); return &l }())
		for l := 0; l < 64; l++ {
			v := vals[l%len(vals)]
			res := refLane(p, st, &refEnv{}, map[int]uint32{p.NumF + int(x): uint32(v)}, 1000)
			for oi, oreg := range outs {
				want := int32(res.regs[p.NumF+int(oreg)])
				got := m.OutI(e.Outputs[oi].Rows[0])[l]
				if got != want {
					t.Fatalf("lane %d out %d (x=%#x): got %d want %d", l, oi, uint32(v), got, want)
				}
			}
		}
	})
}
