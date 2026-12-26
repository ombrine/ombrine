package sir

import (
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
