package sir

import (
	"encoding/binary"
	"math"
	"testing"
	"time"
)

func mustPrepare(t testing.TB, p *Program) *Exec {
	t.Helper()
	if err := p.Verify(); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	e, err := Prepare(p, nil)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	return e
}

func env0(words int) *Env {
	return &Env{Uniforms: make([]uint32, words), Budget: NewBudget(0, 5*time.Second)}
}

// Divergent if/else, loop with per-lane trip counts, break and continue.
func TestDivergentControlFlow(t *testing.T) {
	b := NewBuilder(Vertex)
	x := b.Input("x", TInt, FileI, 1, NotBuiltin)[0]
	out := b.Output("o", TInt, FileI, 1, NotBuiltin, 0)[0]
	odd := b.Output("odd", TFloat, FileF, 1, NotBuiltin, 1)[0]
	// odd = (x & 1) != 0 ? 1.5 : -2.5
	c := b.Emit(INe, b.Emit(IAnd, x, b.IConst(1), NoReg), b.IConst(0), NoReg)
	b.If(c)
	b.EmitTo(FConst, odd, NoReg, NoReg, NoReg)
	b.P.Code[len(b.P.Code)-1].Imm = fb(1.5)
	b.Ctl(Else)
	b.EmitTo(FConst, odd, NoReg, NoReg, NoReg)
	b.P.Code[len(b.P.Code)-1].Imm = fb(-2.5)
	b.Ctl(EndIf)
	// sum = 0; i = 0; loop { if i >= x break; i++; if i == 3 continue; sum += i }
	sum, i := b.I(), b.I()
	b.EmitTo(IConst, sum, NoReg, NoReg, NoReg)
	b.EmitTo(IConst, i, NoReg, NoReg, NoReg)
	b.Ctl(Loop)
	b.If(b.Emit(IGe, i, x, NoReg))
	b.Ctl(Break)
	b.Ctl(EndIf)
	b.EmitTo(IAdd, i, i, b.IConst(1), NoReg)
	b.If(b.Emit(IEq, i, b.IConst(3), NoReg))
	b.Ctl(Continue)
	b.Ctl(EndIf)
	b.EmitTo(IAdd, sum, sum, i, NoReg)
	b.Ctl(EndLoop)
	b.EmitTo(IMov, out, sum, NoReg, NoReg)
	e := mustPrepare(t, b.Program())
	m := e.NewMachine()
	for l := 0; l < 64; l++ {
		m.InI(e.Inputs[0].Rows[0])[l] = int32(l % 9)
	}
	if err := m.RunVertex(env0(0), 64); err != nil {
		t.Fatal(err)
	}
	for l := 0; l < 64; l++ {
		n := l % 9
		want := int32(0)
		for k := 1; k <= n; k++ {
			if k != 3 {
				want += int32(k)
			}
		}
		if got := m.OutI(e.Outputs[0].Rows[0])[l]; got != want {
			t.Errorf("lane %d: sum %d want %d", l, got, want)
		}
		wo := float32(-2.5)
		if n&1 != 0 {
			wo = 1.5
		}
		if got := m.OutF(e.Outputs[1].Rows[0])[l]; got != wo {
			t.Errorf("lane %d: odd %v want %v", l, got, wo)
		}
	}
}

// Ret keeps outputs written before it; Discard kills lanes; helper lanes
// are not reported.
func TestRetAndDiscard(t *testing.T) {
	b := NewBuilder(Fragment)
	fc := b.Input("gl_FragCoord", TVec4, FileF, 4, FragCoord)
	col := b.Output("gl_FragColor", TVec4, FileF, 1, FragColor, 0)[0]
	b.EmitTo(FConst, col, NoReg, NoReg, NoReg)
	b.P.Code[len(b.P.Code)-1].Imm = fb(1)
	b.If(b.Emit(FLt, fc[0], b.FConst(4), NoReg)) // x < 4: return with 1
	b.Ctl(Ret)
	b.Ctl(EndIf)
	b.If(b.Emit(FLt, fc[0], b.FConst(8), NoReg)) // 4 <= x < 8: discard
	b.Ctl(Discard)
	b.Ctl(EndIf)
	b.EmitTo(FConst, col, NoReg, NoReg, NoReg)
	b.P.Code[len(b.P.Code)-1].Imm = fb(2)
	e := mustPrepare(t, b.Program())
	if !e.UsesDiscard {
		t.Error("UsesDiscard not set")
	}
	m := e.NewMachine()
	for l := 0; l < 64; l++ {
		m.InF(e.Inputs[0].Rows[0])[l] = float32(l / 4 * 2) // quad k at x = 2k
	}
	cover := uint64(0x5555555555555555) // every other lane is a helper
	write, err := m.RunFragment(env0(0), 16, cover)
	if err != nil {
		t.Fatal(err)
	}
	for l := 0; l < 64; l++ {
		x := float32(l / 4 * 2)
		inCover := cover&(1<<uint(l)) != 0
		disc := x >= 4 && x < 8
		if got := write&(1<<uint(l)) != 0; got != (inCover && !disc) {
			t.Errorf("lane %d: write %v", l, got)
		}
		if !inCover || disc {
			continue
		}
		want := float32(2)
		if x < 4 {
			want = 1
		}
		if got := m.OutF(e.Outputs[0].Rows[0])[l]; got != want {
			t.Errorf("lane %d: colour %v want %v", l, got, want)
		}
	}
}

// Derivatives across quads (fine): ddx/ddy of x*x + 10*y.
func TestDerivatives(t *testing.T) {
	b := NewBuilder(Fragment)
	fc := b.Input("gl_FragCoord", TVec4, FileF, 4, FragCoord)
	o := b.Output("o", TVec4, FileF, 3, NotBuiltin, 0)
	v := b.Emit(FMad, fc[0], fc[0], b.Emit(FMul, fc[1], b.FConst(10), NoReg))
	b.EmitTo(FDdx, o[0], v, NoReg, NoReg)
	b.EmitTo(FDdy, o[1], v, NoReg, NoReg)
	b.EmitTo(FFwidth, o[2], v, NoReg, NoReg)
	e := mustPrepare(t, b.Program())
	if !e.UsesDerivatives {
		t.Error("UsesDerivatives not set")
	}
	m := e.NewMachine()
	for l := 0; l < 64; l++ {
		q := l / 4
		x := float32(q*2 + l&1)
		y := float32(l >> 1 & 1)
		m.InF(e.Inputs[0].Rows[0])[l] = x
		m.InF(e.Inputs[0].Rows[1])[l] = y
	}
	if _, err := m.RunFragment(env0(0), 16, ^uint64(0)); err != nil {
		t.Fatal(err)
	}
	for l := 0; l < 64; l++ {
		x0 := float32(l / 4 * 2)
		wantDx := (x0+1)*(x0+1) - x0*x0
		if got := m.OutF(e.Outputs[0].Rows[0])[l]; got != wantDx {
			t.Errorf("lane %d ddx %v want %v", l, got, wantDx)
		}
		if got := m.OutF(e.Outputs[0].Rows[1])[l]; got != 10 {
			t.Errorf("lane %d ddy %v want 10", l, got)
		}
		if got := m.OutF(e.Outputs[0].Rows[2])[l]; got != wantDx+10 {
			t.Errorf("lane %d fwidth %v", l, got)
		}
	}
}

// An endless loop must stop at the deadline, on every worker, quickly.
func TestBudgetEndlessLoop(t *testing.T) {
	for _, stage := range []Stage{Vertex, Fragment} {
		b := NewBuilder(stage)
		x := b.Input("x", TFloat, FileF, 1, NotBuiltin)[0]
		o := b.Output("o", TFloat, FileF, 1, NotBuiltin, 0)[0]
		b.Ctl(Loop)
		b.EmitTo(FAdd, o, o, x, NoReg)
		b.Ctl(EndLoop)
		e := mustPrepare(t, b.Program())
		bud := NewBudget(0, 50*time.Millisecond)
		env := &Env{Budget: bud}
		m := e.NewMachine()
		start := time.Now()
		var err error
		if stage == Vertex {
			err = m.RunVertex(env, 3)
		} else {
			_, err = m.RunFragment(env, 1, 1)
		}
		el := time.Since(start)
		if err != ErrBudget || bud.Reason() != BudgetDeadline || !bud.Exceeded() {
			t.Fatalf("err %v reason %v", err, bud.Reason())
		}
		if el > 500*time.Millisecond {
			t.Errorf("stopped after %v (deadline 50ms)", el)
		}
		// Later batches fail immediately.
		if err := m.RunVertex(env, 1); err == nil {
			t.Error("run after expiry succeeded")
		}
	}
}

func TestBudgetInstructions(t *testing.T) {
	b := NewBuilder(Vertex)
	x := b.Input("x", TFloat, FileF, 1, NotBuiltin)[0]
	o := b.Output("o", TFloat, FileF, 1, NotBuiltin, 0)[0]
	b.EmitTo(FAdd, o, x, x, NoReg)
	e := mustPrepare(t, b.Program())
	bud := NewBudget(1000, 0)
	env := &Env{Budget: bud}
	m := e.NewMachine()
	var err error
	for k := 0; k < 100 && err == nil; k++ {
		err = m.RunVertex(env, 64)
	}
	if err != ErrBudget || bud.Reason() != BudgetInstructions {
		t.Fatalf("err %v reason %v", err, bud.Reason())
	}
	// Abort is seen by other machines.
	bud2 := NewBudget(0, 0)
	bud2.Abort()
	if err := e.NewMachine().RunVertex(&Env{Budget: bud2}, 1); err != ErrBudget {
		t.Fatalf("abort: %v", err)
	}
}

// A huge loop count terminates through the lane-instruction budget too.
func TestBudgetHugeLoop(t *testing.T) {
	b := NewBuilder(Fragment)
	o := b.Output("o", TInt, FileI, 1, NotBuiltin, 0)[0]
	lim := b.IConst(math.MaxInt32)
	b.Ctl(Loop)
	b.If(b.Emit(IGe, o, lim, NoReg))
	b.Ctl(Break)
	b.Ctl(EndIf)
	b.EmitTo(IAdd, o, o, b.IConst(1), NoReg)
	b.Ctl(EndLoop)
	e := mustPrepare(t, b.Program())
	bud := NewBudget(1e8, 10*time.Second)
	start := time.Now()
	_, err := e.NewMachine().RunFragment(&Env{Budget: bud}, 16, ^uint64(0))
	if err != ErrBudget || bud.Reason() != BudgetInstructions {
		t.Fatalf("err %v reason %v", err, bud.Reason())
	}
	if el := time.Since(start); el > 5*time.Second {
		t.Errorf("took %v", el)
	}
}

// Uniform-only control flow: a uniform loop with uniform-indexed loads
// runs as scalar code.
func TestUniformLoop(t *testing.T) {
	b := NewBuilder(Fragment)
	cnt := b.Uniform("n", TInt, 1)
	arr := b.Uniform("w", TFloat, 4)
	x := b.Input("x", TFloat, FileF, 1, NotBuiltin)[0]
	o := b.Output("o", TFloat, FileF, 1, NotBuiltin, 0)[0]
	n := b.LoadU(FileI, cnt)
	i := b.I()
	b.EmitTo(IConst, i, NoReg, NoReg, NoReg)
	b.EmitTo(FMov, o, x, NoReg, NoReg)
	b.Ctl(Loop)
	b.If(b.Emit(IGe, i, n, NoReg))
	b.Ctl(Break)
	b.Ctl(EndIf)
	w := b.EmitImm(FLoadUX, i, uint32(arr), 4)
	b.EmitTo(FMad, o, o, w, x)
	b.EmitTo(IAdd, i, i, b.IConst(1), NoReg)
	b.Ctl(EndLoop)
	e := mustPrepare(t, b.Program())
	if e.Stats.ScalarCode == 0 {
		t.Errorf("expected scalar code for the uniform loop: %+v", e.Stats)
	}
	m := e.NewMachine()
	env := env0(5)
	env.Uniforms[0] = 3
	for k := 0; k < 4; k++ {
		env.Uniforms[1+k] = fb(float32(k + 2))
	}
	for l := 0; l < 64; l++ {
		m.InF(e.Inputs[0].Rows[0])[l] = float32(l)
	}
	if _, err := m.RunFragment(env, 16, ^uint64(0)); err != nil {
		t.Fatal(err)
	}
	for l := 0; l < 64; l++ {
		x := float32(l)
		v := x
		for k := 0; k < 3; k++ {
			v = float32(v*float32(k+2)) + x
		}
		if got := m.OutF(e.Outputs[0].Rows[0])[l]; got != v {
			t.Errorf("lane %d: %v want %v", l, got, v)
		}
	}
}

// Out-of-range uniform-block reads give 0; dynamic arrays clamp.
func TestRobustAccess(t *testing.T) {
	b := NewBuilder(Vertex)
	blk := b.Block("B", 8)
	idx := b.Input("i", TInt, FileI, 1, NotBuiltin)[0]
	o := b.Output("o", TFloat, FileF, 3, NotBuiltin, 0)
	a := b.Array(FileF, 3)
	b.Raw(Inst{Op: FLoadB, Dst: o[0], A: idx, Imm: blk, Imm2: 0})
	for k := 0; k < 3; k++ {
		b.Raw(Inst{Op: FStoreA, Dst: NoReg, A: b.IConst(int32(k)), B: b.FConst(float32(k + 1)), Imm: a})
	}
	b.Raw(Inst{Op: FLoadA, Dst: o[1], A: idx, Imm: a})
	u := b.Uniform("u", TFloat, 2)
	b.Raw(Inst{Op: FLoadUX, Dst: o[2], A: idx, Imm: uint32(u), Imm2: 2})
	e := mustPrepare(t, b.Program())
	m := e.NewMachine()
	vals := []int32{-100, -4, -1, 0, 1, 2, 3, 4, 5, 7, 8, math.MaxInt32, math.MinInt32}
	for l, v := range vals {
		m.InI(e.Inputs[0].Rows[0])[l] = v
	}
	env := env0(2)
	env.Uniforms[0], env.Uniforms[1] = fb(10), fb(20)
	env.Blocks = [][]byte{{0, 0, 0x80, 0x3F, 0, 0, 0, 0x40}} // 1.0, 2.0
	if err := m.RunVertex(env, len(vals)); err != nil {
		t.Fatal(err)
	}
	for l, v := range vals {
		wantB := float32(0)
		if bl := env.Blocks[0]; v >= 0 && v <= int32(len(bl))-4 {
			wantB = math.Float32frombits(binary.LittleEndian.Uint32(bl[v:]))
		}
		if got := m.OutF(e.Outputs[0].Rows[0])[l]; got != wantB {
			t.Errorf("block[%d] = %v want %v", v, got, wantB)
		}
		k := min(max(v, 0), 2)
		if got := m.OutF(e.Outputs[0].Rows[1])[l]; got != float32(k+1) {
			t.Errorf("array[%d] = %v", v, got)
		}
		wu := float32(10)
		if v >= 1 {
			wu = 20
		}
		if got := m.OutF(e.Outputs[0].Rows[2])[l]; got != wu {
			t.Errorf("uniform[%d] = %v", v, got)
		}
	}
	// Unbound block: zeros.
	env.Blocks = nil
	if err := m.RunVertex(env, 4); err != nil {
		t.Fatal(err)
	}
	if got := m.OutF(e.Outputs[0].Rows[0])[3]; got != 0 {
		t.Errorf("unbound block read %v", got)
	}
	// Short uniform storage is a pipeline error, not a crash.
	if err := m.RunVertex(&Env{}, 4); err != ErrEnv {
		t.Errorf("short uniforms: %v", err)
	}
}

// Registers read before written read 0, also outputs never written.
func TestUninitialisedReadsZero(t *testing.T) {
	b := NewBuilder(Vertex)
	x := b.Input("x", TFloat, FileF, 1, NotBuiltin)[0]
	o := b.Output("o", TFloat, FileF, 2, NotBuiltin, 0)
	junk := b.F()
	b.EmitTo(FAdd, o[0], x, junk, NoReg)
	e := mustPrepare(t, b.Program())
	m := e.NewMachine()
	for l := 0; l < 64; l++ {
		m.InF(e.Inputs[0].Rows[0])[l] = float32(l)
	}
	// Run twice: the second run must not depend on leftovers of the first
	// (output rows are read-only for callers, so no garbage is injected).
	if err := m.RunVertex(env0(0), 64); err != nil {
		t.Fatal(err)
	}
	if err := m.RunVertex(env0(0), 64); err != nil {
		t.Fatal(err)
	}
	for l := 0; l < 64; l++ {
		if m.OutF(e.Outputs[0].Rows[0])[l] != float32(l) || m.OutF(e.Outputs[0].Rows[1])[l] != 0 {
			t.Fatalf("lane %d: %v %v", l, m.OutF(e.Outputs[0].Rows[0])[l], m.OutF(e.Outputs[0].Rows[1])[l])
		}
	}
}

// recTex records the queries it gets.
type recTex struct {
	q []TexQuery
	c [][3][]float32
	d [][3][]float32
}

func (r *recTex) Sample(q *TexQuery) {
	cp := func(s []float32) []float32 { return append([]float32(nil), s[:q.N]...) }
	r.q = append(r.q, *q)
	r.c = append(r.c, [3][]float32{cp(q.Coord[0]), cp(q.Coord[1]), cp(q.Coord[2])})
	r.d = append(r.d, [3][]float32{cp(q.DPdx[0]), cp(q.DPdy[0]), cp(q.DPdx[1])})
	for i := 0; i < q.N; i++ {
		q.Out[0][i] = q.Coord[0][i]
		q.Out[1][i] = q.Coord[1][i]
		q.Out[2][i] = 0.5
		q.Out[3][i] = 1
	}
}

func TestTextureQueries(t *testing.T) {
	b := NewBuilder(Fragment)
	s := b.Sampler("s", TSampler2D)
	fc := b.Input("gl_FragCoord", TVec4, FileF, 4, FragCoord)
	o := b.Output("o", TVec4, FileF, 4, NotBuiltin, 0)
	op := NewTexOp(TexSample, s)
	op.Proj = true
	op.Coord = []Reg{fc[0], fc[1], b.FConst(2)}
	op.Dst = [4]Reg{o[0], o[1], o[2], o[3]}
	b.Tex(op)
	e := mustPrepare(t, b.Program())
	m := e.NewMachine()
	for l := 0; l < 64; l++ {
		m.InF(e.Inputs[0].Rows[0])[l] = float32(l/4*2 + l&1)
		m.InF(e.Inputs[0].Rows[1])[l] = float32(l >> 1 & 1)
	}
	rt := &recTex{}
	env := env0(1)
	env.Textures = []Texture{rt}
	if _, err := m.RunFragment(env, 2, 0xFF); err != nil {
		t.Fatal(err)
	}
	if len(rt.q) != 1 {
		t.Fatalf("%d queries", len(rt.q))
	}
	q := rt.q[0]
	if q.N != 8 || q.Active != 0xFF || q.Vertex || q.Kind != TexSample || q.Type != TSampler2D {
		t.Fatalf("query %+v", q)
	}
	for l := 0; l < 8; l++ {
		x := float32(l/4*2+l&1) / 2
		if rt.c[0][0][l] != x || rt.d[0][0][l] != 0.5 || rt.d[0][1][l] != 0 || rt.d[0][2][l] != 0 {
			t.Errorf("lane %d: coord %v dsdx %v dsdy %v dtdx %v", l, rt.c[0][0][l], rt.d[0][0][l], rt.d[0][1][l], rt.d[0][2][l])
		}
		if m.OutF(e.Outputs[0].Rows[0])[l] != x || m.OutF(e.Outputs[0].Rows[2])[l] != 0.5 {
			t.Errorf("lane %d: result %v", l, m.OutF(e.Outputs[0].Rows[0])[l])
		}
	}
	// No texture bound: (0,0,0,1).
	env.Textures = nil
	if _, err := m.RunFragment(env, 1, 0xF); err != nil {
		t.Fatal(err)
	}
	if m.OutF(e.Outputs[0].Rows[0])[0] != 0 || m.OutF(e.Outputs[0].Rows[3])[0] != 1 {
		t.Error("unbound texture result")
	}
}

func TestVertexTextureLOD(t *testing.T) {
	b := NewBuilder(Vertex)
	s := b.Sampler("s", TSampler2D)
	uv := b.Input("uv", TVec2, FileF, 2, NotBuiltin)
	o := b.Output("o", TVec4, FileF, 4, NotBuiltin, 0)
	op := NewTexOp(TexSample, s)
	op.Coord = uv
	op.Dst = [4]Reg{o[0], o[1], o[2], o[3]}
	b.Tex(op)
	e := mustPrepare(t, b.Program())
	rt := &recTex{}
	env := env0(1)
	env.Textures = []Texture{rt}
	if err := e.NewMachine().RunVertex(env, 5); err != nil {
		t.Fatal(err)
	}
	if len(rt.q) != 1 || !rt.q[0].Vertex || rt.q[0].Active != 0x1F {
		t.Fatalf("queries %+v", rt.q)
	}
}

// TestVerifyRejects lists producer bugs Verify must report.
func TestVerifyRejects(t *testing.T) {
	base := func() *Builder {
		b := NewBuilder(Vertex)
		b.Output("o", TFloat, FileF, 1, NotBuiltin, 0)
		return b
	}
	cases := map[string]func(b *Builder){
		"bad dst":         func(b *Builder) { b.Raw(Inst{Op: FAdd, Dst: 99, A: 0, B: 0}) },
		"bad operand":     func(b *Builder) { b.Raw(Inst{Op: FAdd, Dst: 0, A: 0, B: 7}) },
		"wrong file":      func(b *Builder) { b.Raw(Inst{Op: IAdd, Dst: 0, A: 0, B: 0}) },
		"unknown op":      func(b *Builder) { b.Raw(Inst{Op: NumOps + 3}) },
		"else alone":      func(b *Builder) { b.Ctl(Else) },
		"endif alone":     func(b *Builder) { b.Ctl(EndIf) },
		"unclosed if":     func(b *Builder) { b.If(b.IConst(1)) },
		"unclosed loop":   func(b *Builder) { b.Ctl(Loop) },
		"break outside":   func(b *Builder) { b.Ctl(Break) },
		"continue in if":  func(b *Builder) { b.If(b.IConst(1)); b.Ctl(Continue); b.Ctl(EndIf) },
		"two elses":       func(b *Builder) { b.If(b.IConst(1)); b.Ctl(Else); b.Ctl(Else); b.Ctl(EndIf) },
		"crossed":         func(b *Builder) { b.Ctl(Loop); b.If(b.IConst(1)); b.Ctl(EndLoop); b.Ctl(EndIf) },
		"discard in vs":   func(b *Builder) { b.Ctl(Discard) },
		"ddx in vs":       func(b *Builder) { b.Raw(Inst{Op: FDdx, Dst: 0, A: 0}) },
		"uniform word":    func(b *Builder) { b.EmitImm(FLoadU, NoReg, 5, 0) },
		"uniform range":   func(b *Builder) { b.Uniform("u", TFloat, 2); b.EmitImm(FLoadUX, b.IConst(0), 1, 2) },
		"array":           func(b *Builder) { b.EmitImm(FLoadA, b.IConst(0), 0, 0) },
		"array file":      func(b *Builder) { b.Array(FileI, 2); b.EmitImm(FLoadA, b.IConst(0), 0, 0) },
		"block":           func(b *Builder) { b.EmitImm(FLoadB, NoReg, 0, 0) },
		"texop":           func(b *Builder) { b.Raw(Inst{Op: Tex, Imm: 0}) },
		"unpack comp":     func(b *Builder) { b.EmitImm(UnpackHalf2x16, b.IConst(0), 2, 0) },
		"dup input": func(b *Builder) {
			r := b.Input("a", TFloat, FileF, 1, NotBuiltin)
			b.P.Inputs = append(b.P.Inputs, Var{Name: "b", File: FileF, Regs: r})
		},
		"builtin dir": func(b *Builder) { b.Input("p", TVec4, FileF, 4, Position) },
		"tex coords": func(b *Builder) {
			s := b.Sampler("s", TSampler2D)
			op := NewTexOp(TexSample, s)
			op.Coord = []Reg{b.FConst(0)}
			b.Tex(op)
		},
		"tex bias vs": func(b *Builder) {
			s := b.Sampler("s", TSampler2D)
			op := NewTexOp(TexSampleBias, s)
			op.Coord = []Reg{b.FConst(0), b.FConst(0)}
			op.Lod = b.FConst(0)
			b.Tex(op)
		},
		"tex shadow ref": func(b *Builder) {
			s := b.Sampler("s", TSampler2DShadow)
			op := NewTexOp(TexSampleLod, s)
			op.Coord = []Reg{b.FConst(0), b.FConst(0)}
			op.Lod = b.FConst(0)
			b.Tex(op)
		},
		"tex dst file": func(b *Builder) {
			s := b.Sampler("s", TSampler2D)
			op := NewTexOp(TexSampleLod, s)
			op.Coord = []Reg{b.FConst(0), b.FConst(0)}
			op.Lod = b.FConst(0)
			b.Tex(op)
			b.P.TexOps[0].DstF = FileI
		},
		"sampler word": func(b *Builder) { b.P.Samplers = append(b.P.Samplers, Sampler{Type: TSampler2D, Word: 9}) },
		"sampler type": func(b *Builder) { b.Uniform("x", TFloat, 1); b.P.Samplers = append(b.P.Samplers, Sampler{Type: TFloat}) },
		"negative regs": func(b *Builder) { b.P.NumF = -1 },
	}
	for name, f := range cases {
		b := base()
		f(b)
		if err := b.Program().Verify(); err == nil {
			t.Errorf("%s: Verify accepted", name)
		}
		if _, err := Prepare(b.Program(), nil); err == nil {
			t.Errorf("%s: Prepare accepted", name)
		}
	}
	if err := (*Program)(nil).Verify(); err == nil {
		t.Error("nil program accepted")
	}
	// Nesting limit.
	b := base()
	c := b.IConst(1)
	for k := 0; k < 300; k++ {
		b.If(c)
	}
	for k := 0; k < 300; k++ {
		b.Ctl(EndIf)
	}
	if err := b.Program().Verify(); err == nil {
		t.Error("deep nesting accepted")
	}
}

// FuzzVerify feeds arbitrary instruction streams: Verify must not panic,
// and whatever it accepts must prepare and run without panicking.
func FuzzVerify(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9})
	f.Add([]byte{byte(If), 0, 0, byte(Loop), byte(Break), byte(EndLoop), byte(EndIf)})
	f.Fuzz(func(t *testing.T, data []byte) {
		s := newSrc(data)
		p := &Program{Stage: Stage(s.intn(3)), NumF: s.intn(6), NumI: s.intn(6), UniformWords: s.intn(4)}
		if s.chance(50) {
			p.Arrays = []Array{{File: File(s.intn(3)), Len: s.intn(4)}}
		}
		if s.chance(30) {
			p.Blocks = []Block{{Size: 16}}
		}
		if s.chance(30) {
			p.Samplers = []Sampler{{Type: Type(20 + s.intn(25)), Word: s.intn(3)}}
			p.TexOps = []TexOp{{Kind: TexKind(s.intn(7)), Sampler: s.intn(2), SampIdx: Reg(s.intn(3)) - 1,
				SampCnt: s.intn(3), Proj: s.chance(30), Coord: []Reg{Reg(s.intn(4)), Reg(s.intn(4)), Reg(s.intn(4))}[:s.intn(4)],
				Ref: Reg(s.intn(4)), Lod: Reg(s.intn(5)) - 1, Dst: [4]Reg{Reg(s.intn(4)), NoReg, Reg(s.intn(7)), NoReg}, DstF: File(s.intn(2))}}
		}
		reg := func() Reg {
			if s.chance(5) {
				return NoReg
			}
			return Reg(s.intn(7))
		}
		if s.chance(70) {
			p.Inputs = []Var{{File: File(s.intn(2)), Regs: []Reg{reg()}, Builtin: Builtin(s.intn(4))}}
			p.Outputs = []Var{{File: File(s.intn(2)), Regs: []Reg{reg(), reg()}}}
		}
		n := s.intn(40)
		for i := 0; i < n; i++ {
			p.Code = append(p.Code, Inst{Op: Op(s.intn(int(NumOps) + 2)), Dst: reg(), A: reg(), B: reg(), C: reg(),
				Imm: uint32(s.intn(4)), Imm2: uint32(s.intn(4))})
		}
		if p.Verify() != nil {
			return
		}
		e, err := Prepare(p, nil)
		if err != nil {
			return
		}
		m := e.NewMachine()
		env := &Env{Uniforms: make([]uint32, p.UniformWords), Budget: NewBudget(1e6, time.Second)}
		if p.Stage == Fragment {
			m.RunFragment(env, 1+s.intn(16), ^uint64(0))
		} else {
			m.RunVertex(env, 1+s.intn(64))
		}
	})
}

// Large programs near the producer's caps must prepare (or be rejected)
// quickly.
func TestPrepareLarge(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	cases := map[string]func() *Program{
		"mov chain": func() *Program {
			b := NewBuilder(Vertex)
			x := b.Input("x", TFloat, FileF, 1, NotBuiltin)[0]
			o := b.Output("o", TFloat, FileF, 1, NotBuiltin, 0)[0]
			for k := 0; k < 60000; k++ {
				x = b.Emit(FMov, x, NoReg, NoReg)
			}
			b.EmitTo(FMov, o, x, NoReg, NoReg)
			return b.Program()
		},
		"many ifs": func() *Program {
			b := NewBuilder(Vertex)
			x := b.Input("x", TFloat, FileF, 1, NotBuiltin)[0]
			c := b.Input("c", TInt, FileI, 1, NotBuiltin)[0]
			o := b.Output("o", TFloat, FileF, 1, NotBuiltin, 0)[0]
			vars := make([]Reg, 3000)
			for k := range vars {
				vars[k] = b.F()
			}
			for k := 0; k < 15000; k++ {
				b.If(c)
				v := vars[k%len(vars)]
				b.EmitTo(FAdd, v, v, x, NoReg)
				b.Ctl(EndIf)
			}
			acc := x
			for _, v := range vars {
				acc = b.Emit(FAdd, acc, v, NoReg)
			}
			b.EmitTo(FMov, o, acc, NoReg, NoReg)
			return b.Program()
		},
		"deep loops": func() *Program {
			b := NewBuilder(Fragment)
			x := b.Input("x", TFloat, FileF, 1, NotBuiltin)[0]
			c := b.Input("c", TInt, FileI, 1, NotBuiltin)[0]
			o := b.Output("o", TFloat, FileF, 1, NotBuiltin, 0)[0]
			for r := 0; r < 40; r++ {
				for k := 0; k < 250; k++ {
					if k%2 == 0 {
						b.Ctl(Loop)
						b.If(c)
						b.Ctl(Break)
						b.Ctl(EndIf)
					} else {
						b.If(c)
					}
					b.EmitTo(FAdd, o, o, x, NoReg)
				}
				for k := 249; k >= 0; k-- {
					if k%2 == 0 {
						b.Ctl(EndLoop)
					} else {
						b.Ctl(EndIf)
					}
				}
			}
			return b.Program()
		},
		"const ifs": func() *Program {
			b := NewBuilder(Vertex)
			x := b.Input("x", TFloat, FileF, 1, NotBuiltin)[0]
			o := b.Output("o", TFloat, FileF, 1, NotBuiltin, 0)[0]
			one := b.IConst(1)
			for k := 0; k < 15000; k++ {
				b.If(one)
				b.EmitTo(FAdd, o, o, x, NoReg)
				b.Ctl(EndIf)
			}
			return b.Program()
		},
	}
	for name, mk := range cases {
		p := mk()
		start := time.Now()
		e, err := Prepare(p, nil)
		el := time.Since(start)
		t.Logf("%s: %d insts, %v, err %v", name, len(p.Code), el, err)
		if el > 10*time.Second {
			t.Errorf("%s: Prepare took %v", name, el)
		}
		if err == nil {
			m := e.NewMachine()
			env := &Env{Uniforms: nil, Budget: NewBudget(1e9, 5*time.Second)}
			if p.Stage == Vertex {
				m.RunVertex(env, 64)
			} else {
				m.RunFragment(env, 16, ^uint64(0))
			}
		}
	}
}

// "t = a*b; o = c + t" becomes one FMad with the same result.
func TestFuseMad(t *testing.T) {
	b := NewBuilder(Fragment)
	in := b.Input("v", TVec3, FileF, 3, NotBuiltin)
	o := b.Output("o", TFloat, FileF, 1, NotBuiltin, 0)[0]
	p := b.Emit(FMul, in[0], in[1], NoReg)
	b.EmitTo(FAdd, o, in[2], p, NoReg)
	e := mustPrepare(t, b.Program())
	if e.Stats.BodyCode != 1 {
		t.Errorf("BodyCode = %d, want 1 (fused)", e.Stats.BodyCode)
	}
	m := e.NewMachine()
	for l := 0; l < 64; l++ {
		m.InF(e.Inputs[0].Rows[0])[l] = 1.1 + float32(l)*0.37
		m.InF(e.Inputs[0].Rows[1])[l] = 3.3 - float32(l)*0.11
		m.InF(e.Inputs[0].Rows[2])[l] = 1e-3 * float32(l)
	}
	if _, err := m.RunFragment(env0(0), 16, ^uint64(0)); err != nil {
		t.Fatal(err)
	}
	out := m.OutF(e.Outputs[0].Rows[0])
	for l := 0; l < 64; l++ {
		a, bb, c := 1.1+float32(l)*0.37, 3.3-float32(l)*0.11, 1e-3*float32(l)
		if want := c + float32(a*bb); out[l] != want {
			t.Fatalf("lane %d: %v want %v", l, out[l], want)
		}
	}
}

// A solid-colour shader runs no per-lane code; its output rows follow
// uniform changes (the prologue cache is keyed on the words it reads).
func TestUniformOutputsAndPrologueCache(t *testing.T) {
	e := mustPrepare(t, shaderFill())
	if e.Stats.BodyCode != 0 {
		t.Errorf("BodyCode = %d, want 0", e.Stats.BodyCode)
	}
	m := e.NewMachine()
	env := env0(e.UniformWords)
	set := func(r, g, b, a, op float32) {
		for i, v := range []float32{r, g, b, a, op} {
			env.Uniforms[i] = fb(v)
		}
	}
	check := func(nq int, want [4]float32) {
		t.Helper()
		if _, err := m.RunFragment(env, nq, ^uint64(0)); err != nil {
			t.Fatal(err)
		}
		for k := 0; k < 4; k++ {
			row := m.OutF(e.Outputs[0].Rows[k])
			for l := 0; l < 4*nq; l++ {
				if row[l] != want[k] {
					t.Fatalf("nq %d out[%d] lane %d = %v, want %v", nq, k, l, row[l], want[k])
				}
			}
		}
	}
	set(1, 0.5, 0.25, 1, 0.5)
	check(1, [4]float32{0.5, 0.25, 0.125, 0.5})
	check(16, [4]float32{0.5, 0.25, 0.125, 0.5}) // wider batch after a cached narrow one
	set(1, 1, 1, 1, 0.75)                         // in place, same slice
	check(16, [4]float32{0.75, 0.75, 0.75, 0.75})
	env.Uniforms = append([]uint32(nil), env.Uniforms...) // new slice, same values
	check(2, [4]float32{0.75, 0.75, 0.75, 0.75})
}
