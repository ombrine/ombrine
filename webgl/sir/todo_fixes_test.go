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
