package sir

import (
	"hash/fnv"
	"math"
	"math/rand"
	"strconv"
	"testing"
	"time"
)

// Random program generator (valid by construction) and the differential
// harness comparing the Machine with refLane.

// src yields choices from fuzz bytes, then from a PRNG seeded by them.
type src struct {
	data []byte
	pos  int
	r    *rand.Rand
}

func newSrc(data []byte) *src {
	h := fnv.New64a()
	h.Write(data)
	return &src{data: data, r: rand.New(rand.NewSource(int64(h.Sum64())))}
}

func (s *src) intn(n int) int {
	if n <= 1 {
		return 0
	}
	if s.pos < len(s.data) {
		v := int(s.data[s.pos])
		s.pos++
		return v % n
	}
	return s.r.Intn(n)
}

func (s *src) chance(pct int) bool { return s.intn(100) < pct }

var fSpecial = []float32{0, float32(math.Copysign(0, -1)), 1, -1, 0.5, 2, 3.75, -2.5, 1e30, -1e30,
	float32(math.Inf(1)), float32(math.Inf(-1)), float32(math.NaN()), 1e-40, 100, 0.25, -0.75, 7, 1e-3, 65504}
var iSpecial = []int32{0, 1, -1, 2, 3, 7, 31, 32, 33, -32, math.MaxInt32, math.MinInt32, 1000, -7, 65535, 16}

func (s *src) fval() float32 {
	if s.chance(70) {
		return fSpecial[s.intn(len(fSpecial))]
	}
	return float32(s.intn(2001)-1000) / 37
}

func (s *src) ival() int32 {
	if s.chance(70) {
		return iSpecial[s.intn(len(iSpecial))]
	}
	return int32(s.intn(200) - 100)
}

type gen struct {
	s        *src
	b        *Builder
	fpool    []Reg
	ipool    []Reg
	depth    int
	loops    int
	left     int
	frag     bool
	deriv    bool // allow derivatives (no differential check)
	infinite bool // allow endless loops (robustness mode)
	uF, uI   int  // uniform word bases (8 words each)
	arrF     uint32
	arrI     uint32
	blk      uint32
	s2d      int
	sShadow  int
	sInt     int
	sArr     int // two slots
}

var genOps []Op

func init() {
	for op := Op(0); op < NumOps; op++ {
		s := &opSigs[op]
		if s.kind == kPure && op != FConst && op != IConst && op != FBits && op != Nop {
			genOps = append(genOps, op)
		}
	}
}

func (g *gen) fr() Reg { return g.fpool[g.s.intn(len(g.fpool))] }
func (g *gen) ir() Reg { return g.ipool[g.s.intn(len(g.ipool))] }

func (g *gen) reg(o opnd) Reg {
	switch o {
	case oF:
		return g.fr()
	case oI, oIopt:
		return g.ir()
	}
	return NoReg
}

// dst picks a destination: an existing variable or a fresh temporary.
func (g *gen) dst(f File) Reg {
	if g.s.chance(40) {
		r := g.b.New(f)
		if f == FileF {
			g.fpool = append(g.fpool, r)
		} else {
			g.ipool = append(g.ipool, r)
		}
		return r
	}
	if f == FileF {
		return g.fr()
	}
	return g.ir()
}

func (g *gen) emit(in Inst) {
	g.b.Raw(in)
	g.left--
}

func (g *gen) stmt() {
	s := g.s
	b := g.b
	k := s.intn(100)
	switch {
	case k < 45:
		op := genOps[s.intn(len(genOps))]
		sg := &opSigs[op]
		in := Inst{Op: op, A: g.reg(sg.a), B: g.reg(sg.b), C: g.reg(sg.c), Dst: g.dst(fileOf(sg.dst))}
		if sg.imm == immComp {
			in.Imm = uint32(s.intn(2))
		}
		g.emit(in)
	case k < 50:
		if s.chance(50) {
			g.emit(Inst{Op: FConst, Dst: g.dst(FileF), Imm: math.Float32bits(s.fval())})
		} else {
			g.emit(Inst{Op: IConst, Dst: g.dst(FileI), Imm: uint32(s.ival())})
		}
	case k < 56:
		switch s.intn(5) {
		case 0:
			g.emit(Inst{Op: FLoadU, Dst: g.dst(FileF), Imm: uint32(g.uF + s.intn(8))})
		case 1:
			g.emit(Inst{Op: ILoadU, Dst: g.dst(FileI), Imm: uint32(g.uI + s.intn(8))})
		case 2:
			g.emit(Inst{Op: FLoadUX, Dst: g.dst(FileF), A: g.ir(), Imm: uint32(g.uF), Imm2: uint32(1 + s.intn(8))})
		case 3:
			g.emit(Inst{Op: ILoadUX, Dst: g.dst(FileI), A: g.ir(), Imm: uint32(g.uI), Imm2: uint32(1 + s.intn(8))})
		case 4:
			a := NoReg
			if s.chance(50) {
				a = g.ir()
			}
			op := FLoadB
			f := FileF
			if s.chance(40) {
				op, f = ILoadB, FileI
			}
			g.emit(Inst{Op: op, Dst: g.dst(f), A: a, Imm: g.blk, Imm2: uint32(s.intn(10) * 4)})
		}
	case k < 62:
		switch s.intn(4) {
		case 0:
			g.emit(Inst{Op: FLoadA, Dst: g.dst(FileF), A: g.ir(), Imm: g.arrF})
		case 1:
			g.emit(Inst{Op: ILoadA, Dst: g.dst(FileI), A: g.ir(), Imm: g.arrI})
		case 2:
			g.emit(Inst{Op: FStoreA, Dst: NoReg, A: g.ir(), B: g.fr(), Imm: g.arrF})
		case 3:
			g.emit(Inst{Op: IStoreA, Dst: NoReg, A: g.ir(), B: g.ir(), Imm: g.arrI})
		}
	case k < 67:
		g.tex()
	case k < 70 && g.deriv && g.frag:
		ops := []Op{FDdx, FDdy, FFwidth}
		g.emit(Inst{Op: ops[s.intn(3)], Dst: g.dst(FileF), A: g.fr()})
	case k < 80 && g.depth < 4 && g.left > 4:
		g.ifStmt()
	case k < 86 && g.loops < 2 && g.depth < 4 && g.left > 6:
		g.loopStmt()
	case k < 92 && g.loops > 0:
		// conditional break/continue
		b.If(g.ir())
		g.left--
		if s.chance(50) {
			b.Ctl(Break)
		} else {
			b.Ctl(Continue)
		}
		b.Ctl(EndIf)
		g.left -= 2
	case k < 95:
		b.If(g.ir())
		if g.frag && s.chance(50) {
			b.Ctl(Discard)
		} else {
			b.Ctl(Ret)
		}
		b.Ctl(EndIf)
		g.left -= 3
	default:
		g.emit(Inst{Op: FMov, Dst: g.dst(FileF), A: g.fr()})
	}
}

func (g *gen) block(n int) {
	for i := 0; i < n && g.left > 0; i++ {
		g.stmt()
	}
}

func (g *gen) ifStmt() {
	g.depth++
	g.b.If(g.ir())
	g.left--
	g.block(1 + g.s.intn(5))
	if g.s.chance(50) {
		g.b.Ctl(Else)
		g.left--
		g.block(1 + g.s.intn(5))
	}
	g.b.Ctl(EndIf)
	g.left--
	g.depth--
}

func (g *gen) loopStmt() {
	b := g.b
	g.depth++
	g.loops++
	cnt := b.I() // reserved: not in the pool
	b.EmitTo(IConst, cnt, NoReg, NoReg, NoReg)
	var lim Reg
	if g.s.chance(50) {
		lim = b.IConst(int32(g.s.intn(5)))
	} else {
		// per-lane limit from a variable: (v & 3) + 1
		lim = b.Emit(IAdd, b.Emit(IAnd, g.ir(), b.IConst(3), NoReg), b.IConst(1), NoReg)
	}
	b.Ctl(Loop)
	endless := g.infinite && g.s.chance(30)
	if !endless {
		b.EmitTo(IAdd, cnt, cnt, b.IConst(1), NoReg)
		b.If(b.Emit(IGt, cnt, lim, NoReg))
		b.Ctl(Break)
		b.Ctl(EndIf)
	}
	g.left -= 8
	g.block(1 + g.s.intn(6))
	b.Ctl(EndLoop)
	g.left--
	g.loops--
	g.depth--
}

func (g *gen) tex() {
	s := g.s
	switch s.intn(7) {
	case 0: // texture(s2d, uv)
		t := NewTexOp(TexSample, g.s2d)
		t.Coord = []Reg{g.fr(), g.fr()}
		if !g.frag && s.chance(50) {
			t.Kind = TexSampleLod
			t.Lod = g.fr()
		}
		g.texDst(&t, FileF)
	case 1: // textureLod / textureProj
		t := NewTexOp(TexSampleLod, g.s2d)
		t.Coord = []Reg{g.fr(), g.fr()}
		t.Lod = g.fr()
		if s.chance(50) {
			t.Proj = true
			t.Coord = append(t.Coord, g.fr())
		}
		g.texDst(&t, FileF)
	case 2:
		if !g.frag {
			return
		}
		t := NewTexOp(TexSampleBias, g.s2d)
		t.Coord = []Reg{g.fr(), g.fr()}
		t.Lod = g.fr()
		g.texDst(&t, FileF)
	case 3: // shadow
		t := NewTexOp(TexSample, g.sShadow)
		if !g.frag {
			t.Kind = TexSampleLod
			t.Lod = g.fr()
		}
		t.Coord = []Reg{g.fr(), g.fr()}
		t.Ref = g.fr()
		if s.chance(50) {
			t.Proj = true
			t.Coord = append(t.Coord, g.fr())
		}
		g.texDst(&t, FileF)
	case 4: // texelFetch on an int sampler
		t := NewTexOp(TexFetch, g.sInt)
		t.Coord = []Reg{g.ir(), g.ir()}
		t.Lod = g.ir()
		g.texDst(&t, FileI)
	case 5:
		t := NewTexOp(TexSize, g.s2d)
		t.Lod = g.ir()
		g.texDst(&t, FileI)
	case 6: // dynamically indexed sampler array, grad
		t := NewTexOp(TexSampleGrad, g.sArr)
		t.SampIdx, t.SampCnt = g.ir(), 2
		t.Coord = []Reg{g.fr(), g.fr()}
		t.DPdx = []Reg{g.fr(), g.fr()}
		t.DPdy = []Reg{g.fr(), g.fr()}
		g.texDst(&t, FileF)
	}
}

func (g *gen) texDst(t *TexOp, f File) {
	for k := 0; k < 4; k++ {
		if g.s.chance(25) {
			continue // NoReg
		}
		t.Dst[k] = g.dst(f)
	}
	g.b.Tex(*t)
	g.left--
}

// genProgram builds a random valid program.
func genProgram(s *src, frag, deriv, infinite bool) *Program {
	stage := Vertex
	if frag {
		stage = Fragment
	}
	b := NewBuilder(stage)
	g := &gen{s: s, b: b, frag: frag, deriv: deriv, infinite: infinite, left: 40 + s.intn(160)}
	g.uF = b.Uniform("uf", TVec4, 8)
	g.uI = b.Uniform("ui", TIVec4, 8)
	g.arrF = b.Array(FileF, 1+s.intn(6))
	g.arrI = b.Array(FileI, 1+s.intn(4))
	g.blk = b.Block("blk", 32)
	g.s2d = b.Sampler("s2d", TSampler2D)
	g.sShadow = b.Sampler("ssh", TSampler2DShadow)
	g.sInt = b.Sampler("si", TISampler2D)
	g.sArr = b.Sampler("sa0", TSampler2D)
	b.Sampler("sa1", TSampler2D)
	nfi := 1 + s.intn(4)
	g.fpool = append(g.fpool, b.Input("a_f", TVec4, FileF, nfi, NotBuiltin)...)
	g.ipool = append(g.ipool, b.Input("a_i", TIVec2, FileI, 1+s.intn(2), NotBuiltin)...)
	for k := s.intn(3); k > 0; k-- {
		g.fpool = append(g.fpool, b.F())
		g.ipool = append(g.ipool, b.I())
	}
	if frag {
		g.fpool = append(g.fpool, b.Input("gl_FragCoord", TVec4, FileF, 4, FragCoord)...)
		g.ipool = append(g.ipool, b.Input("gl_FrontFacing", TBool, FileI, 1, FrontFacing)...)
		g.fpool = append(g.fpool, b.Output("o", TVec4, FileF, 4, NotBuiltin, 0)...)
		g.ipool = append(g.ipool, b.Output("oi", TIVec2, FileI, 2, NotBuiltin, 1)...)
	} else {
		g.fpool = append(g.fpool, b.Output("gl_Position", TVec4, FileF, 4, Position, -1)...)
		g.fpool = append(g.fpool, b.Output("v", TVec2, FileF, 2, NotBuiltin, 0)...)
		g.ipool = append(g.ipool, b.Output("vi", TInt, FileI, 1, NotBuiltin, 1)...)
	}
	for g.left > 0 {
		g.stmt()
	}
	return b.Program()
}

type diffCase struct {
	n     int // lanes
	nq    int
	cover uint64
	in    [][]uint32 // per lane: unified reg -> value (dense)
	env   *refEnv
}

func makeEnv(s *src, p *Program) *refEnv {
	env := &refEnv{uniforms: make([]uint32, p.UniformWords)}
	for i := range env.uniforms {
		if s.chance(50) {
			env.uniforms[i] = math.Float32bits(s.fval())
		} else {
			env.uniforms[i] = uint32(s.ival())
		}
	}
	for range p.Blocks {
		bl := make([]byte, s.intn(40))
		for i := range bl {
			bl[i] = byte(s.intn(256))
		}
		env.blocks = append(env.blocks, bl)
	}
	for i := range p.Samplers {
		if i == 0 && s.chance(10) {
			env.tex = append(env.tex, nil)
			continue
		}
		env.tex = append(env.tex, &fakeTex{salt: float32(i) * 0.125})
	}
	return env
}

func eqBits(f File, a, b uint32) bool {
	if a == b {
		return true
	}
	if f == FileF {
		x, y := math.Float32frombits(a), math.Float32frombits(b)
		return x != x && y != y
	}
	return false
}

// checkDiff runs p on the Machine and the reference and compares outputs.
// It returns an error string ("" when equal).
func checkDiff(t testing.TB, p *Program, s *src, diff bool) {
	t.Helper()
	ex, err := Prepare(p, nil)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	st, err := verify(p, ptrLimits())
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	env := makeEnv(s, p)
	m := ex.NewMachine()
	for round := 0; round < 3; round++ {
		if round == 2 {
			// Change some uniforms in place: the Machine's cached prologue
			// must notice.
			for i := range env.uniforms {
				if s.intn(3) == 0 {
					env.uniforms[i] = math.Float32bits(s.fval())
				}
			}
		}
		n := 1 + s.intn(64)
		nq := (n + 3) / 4
		lanes := n
		if p.Stage == Fragment {
			lanes = 4 * nq
		}
		cover := laneMask(lanes) & (uint64(s.intn(1<<16)) | uint64(s.intn(1<<16))<<16 | uint64(s.intn(1<<16))<<32 | uint64(s.intn(1<<16))<<48 | 1)
		ins := make([]map[int]uint32, lanes)
		for l := range ins {
			ins[l] = map[int]uint32{}
		}
		for vi := range p.Inputs {
			v := &p.Inputs[vi]
			for k, r := range v.Regs {
				for l := 0; l < lanes; l++ {
					var raw uint32
					if v.File == FileF {
						f := s.fval()
						raw = math.Float32bits(f)
						m.InF(ex.Inputs[vi].Rows[k])[l] = f
						ins[l][int(r)] = raw
					} else {
						iv := s.ival()
						if v.Builtin == FrontFacing {
							iv &= 1
						}
						m.InI(ex.Inputs[vi].Rows[k])[l] = iv
						ins[l][p.NumF+int(r)] = uint32(iv)
					}
				}
			}
		}
		e := &Env{Uniforms: env.uniforms, Blocks: env.blocks, Textures: env.tex, Budget: NewBudget(0, 5*time.Second)}
		var write uint64
		if p.Stage == Fragment {
			write, err = m.RunFragment(e, nq, cover)
		} else {
			err = m.RunVertex(e, n)
			write = laneMask(n)
		}
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if !diff {
			continue
		}
		for l := 0; l < lanes; l++ {
			if p.Stage == Fragment && cover&(1<<uint(l)) == 0 {
				continue
			}
			ref := refLane(p, st, env, ins[l], 1<<20)
			if !ref.ok {
				continue
			}
			if p.Stage == Fragment && ref.discarded != (write&(1<<uint(l)) == 0) {
				t.Fatalf("lane %d: discard mismatch (ref %v)\n%s", l, ref.discarded, dumpProgram(p))
			}
			if ref.discarded {
				continue
			}
			for vi := range p.Outputs {
				v := &p.Outputs[vi]
				for k, r := range v.Regs {
					var got, want uint32
					if v.File == FileF {
						got = math.Float32bits(m.OutF(ex.Outputs[vi].Rows[k])[l])
						want = ref.regs[int(r)]
					} else {
						got = uint32(m.OutI(ex.Outputs[vi].Rows[k])[l])
						want = ref.regs[p.NumF+int(r)]
					}
					if !eqBits(v.File, got, want) {
						t.Fatalf("round %d lane %d output %s[%d]: got %#x want %#x\n%s", round, l, v.Name, k, got, want, dumpProgram(p))
					}
				}
			}
		}
	}
}

func ptrLimits() *Limits { l := DefaultLimits(); return &l }

func dumpProgram(p *Program) string {
	var out []byte
	for i, in := range p.Code {
		out = append(out, []byte(fmtInst(i, in))...)
	}
	return string(out)
}

func fmtInst(i int, in Inst) string {
	r := func(x Reg) string {
		if x == NoReg {
			return "-"
		}
		return itoa(int(x))
	}
	return itoa(i) + ": " + in.Op.String() + " d=" + r(in.Dst) + " a=" + r(in.A) + " b=" + r(in.B) + " c=" + r(in.C) +
		" imm=" + itoa(int(in.Imm)) + "/" + itoa(int(in.Imm2)) + "\n"
}

func itoa(v int) string { return strconv.Itoa(v) }

func TestDifferentialRandom(t *testing.T) {
	n := 400
	if testing.Short() {
		n = 100
	}
	for i := 0; i < n; i++ {
		seed := []byte{byte(i), byte(i >> 8), 0xA5}
		s := newSrc(seed)
		frag := i%2 == 1
		p := genProgram(s, frag, false, false)
		if err := p.Verify(); err != nil {
			t.Fatalf("seed %d: generated program invalid: %v\n%s", i, err, dumpProgram(p))
		}
		func() {
			defer func() {
				if t.Failed() {
					t.Logf("seed %d", i)
				}
			}()
			checkDiff(t, p, s, true)
		}()
	}
}

// FuzzExec generates random valid programs from the fuzz input, runs them
// (differentially against the reference when lane-independent) and
// requires no panic and no hang: endless loops must hit the budget.
func FuzzExec(f *testing.F) {
	for i := 0; i < 16; i++ {
		f.Add([]byte{byte(i), byte(i * 7), byte(i * 13), 1, 2, 3})
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 {
			return
		}
		mode := data[0]
		s := newSrc(data[1:])
		frag := mode&1 != 0
		deriv := mode&2 != 0
		infinite := mode&4 != 0
		p := genProgram(s, frag, deriv, infinite)
		if err := p.Verify(); err != nil {
			t.Fatalf("generated program invalid: %v", err)
		}
		if !infinite {
			checkDiff(t, p, s, !deriv)
			return
		}
		ex, err := Prepare(p, nil)
		if err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		env := makeEnv(s, p)
		m := ex.NewMachine()
		start := time.Now()
		bud := NewBudget(1<<30, 100*time.Millisecond)
		e := &Env{Uniforms: env.uniforms, Blocks: env.blocks, Textures: env.tex, Budget: bud}
		for k := 0; k < 4; k++ {
			if frag {
				_, err = m.RunFragment(e, 16, ^uint64(0))
			} else {
				err = m.RunVertex(e, 64)
			}
			if err == ErrBudget {
				break
			}
			if err != nil {
				t.Fatalf("run: %v", err)
			}
		}
		if el := time.Since(start); el > 2*time.Second {
			t.Fatalf("run took %v despite a 100ms budget", el)
		}
	})
}
