package glslgen

import (
	"errors"
	"hash/fnv"
	"math"
	"math/rand"
	"strings"
	"testing"

	"browser/webgl/glsl"
	"browser/webgl/sir"
)

// Random valid IR programs (both stages and the link reflection), for the
// differential check and the fuzzer. Valid by construction: sir.Verify
// accepts them and every texture operation is expressible in GLSL ES 3.00.

type gsrc struct {
	data []byte
	pos  int
	r    *rand.Rand
}

func newGsrc(data []byte) *gsrc {
	h := fnv.New64a()
	h.Write(data)
	return &gsrc{data: data, r: rand.New(rand.NewSource(int64(h.Sum64())))}
}

func (s *gsrc) intn(n int) int {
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

func (s *gsrc) chance(pct int) bool { return s.intn(100) < pct }

type gop struct {
	op      sir.Op
	dst     sir.File
	args    string // operand files: "F", "FF", "IFF", ...
	imm     bool   // unpack component
	fragOny bool
}

var genOps = func() []gop {
	var ops []gop
	add := func(dst sir.File, args string, list ...sir.Op) {
		for _, o := range list {
			ops = append(ops, gop{op: o, dst: dst, args: args})
		}
	}
	F, I := sir.FileF, sir.FileI
	add(F, "F", sir.FMov, sir.FNeg, sir.FAbs, sir.FSign, sir.FFloor, sir.FCeil, sir.FFract, sir.FTrunc, sir.FRound, sir.FRoundEven,
		sir.FSqrt, sir.FInvSqrt, sir.FExp, sir.FExp2, sir.FLog, sir.FLog2, sir.FSin, sir.FCos, sir.FTan, sir.FAsin, sir.FAcos,
		sir.FAtan, sir.FSinh, sir.FCosh, sir.FTanh, sir.FAsinh, sir.FAcosh, sir.FAtanh)
	add(F, "FF", sir.FAdd, sir.FSub, sir.FMul, sir.FDiv, sir.FMin, sir.FMax, sir.FMod, sir.FPow, sir.FAtan2, sir.FStep)
	add(F, "FFF", sir.FMad, sir.FClamp, sir.FMix, sir.FSmoothstep)
	add(I, "FF", sir.FEq, sir.FNe, sir.FLt, sir.FLe, sir.FGt, sir.FGe, sir.PackSnorm2x16, sir.PackUnorm2x16, sir.PackHalf2x16)
	add(I, "F", sir.FIsNan, sir.FIsInf, sir.FToI, sir.FToU, sir.FBits)
	add(I, "II", sir.IAdd, sir.ISub, sir.IMul, sir.IDiv, sir.UDiv, sir.IMod, sir.UMod, sir.IMin, sir.IMax, sir.UMin, sir.UMax,
		sir.IAnd, sir.IOr, sir.IXor, sir.IShl, sir.IShr, sir.UShr, sir.IEq, sir.INe, sir.ILt, sir.ILe, sir.IGt, sir.IGe,
		sir.ULt, sir.ULe, sir.UGt, sir.UGe)
	add(I, "I", sir.IMov, sir.INeg, sir.IAbs, sir.ISign, sir.INot, sir.BNot)
	add(I, "III", sir.IClamp, sir.UClamp, sir.ISel)
	add(F, "IFF", sir.FSel)
	add(F, "I", sir.IToF, sir.UToF, sir.BitsF)
	for _, o := range []sir.Op{sir.UnpackSnorm2x16, sir.UnpackUnorm2x16, sir.UnpackHalf2x16} {
		ops = append(ops, gop{op: o, dst: F, args: "I", imm: true})
	}
	return ops
}()

var genFconsts = []float32{0, float32(math.Copysign(0, -1)), 1, -1, 0.5, 2, 3.75, -2.5, 1e30, -1e30,
	float32(math.Inf(1)), float32(math.Inf(-1)), float32(math.NaN()), 1e-40, 100, 0.25, -0.75, 7, 1e-3, 65504, 0.49999997}
var genIconsts = []int32{0, 1, -1, 2, 3, 7, 31, 32, 33, -32, math.MaxInt32, math.MinInt32, 1000, -7, 65535, 16, 4, 8}

type gsamp struct {
	name string
	typ  sir.Type
	word int
	n    int // array count (consecutive slots)
}

type igen struct {
	s      *gsrc
	b      *sir.Builder
	frag   bool
	fpool  []sir.Reg
	ipool  []sir.Reg
	depth  int
	loops  int
	left   int
	words  int
	arrF   uint32
	arrI   uint32
	blocks []int // sizes
	samps  []gsamp
	slot   []int // samps index -> first stage slot
	// diverged: a Ret or Discard was emitted, so lanes may be inactive
	// from here on (derivatives would read stale neighbour values)
	diverged bool
}

// quadUniform: every lane of every quad is active here (derivatives and
// implicit-LOD sampling are well defined, on sir and on GPUs).
func (g *igen) quadUniform() bool { return g.depth == 0 && !g.diverged }

func (g *igen) fr() sir.Reg { return g.fpool[g.s.intn(len(g.fpool))] }
func (g *igen) ir() sir.Reg { return g.ipool[g.s.intn(len(g.ipool))] }

func (g *igen) reg(f sir.File) sir.Reg {
	if f == sir.FileF {
		return g.fr()
	}
	return g.ir()
}

func (g *igen) dst(f sir.File) sir.Reg {
	if g.s.chance(40) {
		r := g.b.New(f)
		if g.depth > 0 {
			return r // written conditionally: never read later
		}
		if f == sir.FileF {
			g.fpool = append(g.fpool, r)
		} else {
			g.ipool = append(g.ipool, r)
		}
		return r
	}
	return g.reg(f)
}

func (g *igen) emit(in sir.Inst) {
	g.b.Raw(in)
	g.left--
}

func (g *igen) konst(f sir.File) sir.Reg {
	if f == sir.FileF {
		v := float32(g.s.intn(2001)-1000) / 37
		if g.s.chance(60) {
			v = genFconsts[g.s.intn(len(genFconsts))]
		}
		return g.b.FConst(v)
	}
	v := int32(g.s.intn(200) - 100)
	if g.s.chance(60) {
		v = genIconsts[g.s.intn(len(genIconsts))]
	}
	return g.b.IConst(v)
}

func (g *igen) stmt() {
	s := g.s
	b := g.b
	k := s.intn(100)
	switch {
	case k < 40:
		o := genOps[s.intn(len(genOps))]
		in := sir.Inst{Op: o.op, A: sir.NoReg, B: sir.NoReg, C: sir.NoReg}
		regs := []*sir.Reg{&in.A, &in.B, &in.C}
		for j, c := range o.args {
			if c == 'F' {
				*regs[j] = g.fr()
			} else {
				*regs[j] = g.ir()
			}
		}
		if o.imm {
			in.Imm = uint32(s.intn(2))
		}
		in.Dst = g.dst(o.dst)
		g.emit(in)
	case k < 45:
		f := sir.FileF
		if s.chance(50) {
			f = sir.FileI
		}
		v := g.konst(f)
		g.left--
		g.emit(sir.Inst{Op: map[sir.File]sir.Op{sir.FileF: sir.FMov, sir.FileI: sir.IMov}[f], Dst: g.dst(f), A: v, B: sir.NoReg, C: sir.NoReg})
	case k < 52:
		switch s.intn(5) {
		case 0:
			g.emit(sir.Inst{Op: sir.FLoadU, Dst: g.dst(sir.FileF), A: sir.NoReg, B: sir.NoReg, C: sir.NoReg, Imm: uint32(s.intn(g.words))})
		case 1:
			g.emit(sir.Inst{Op: sir.ILoadU, Dst: g.dst(sir.FileI), A: sir.NoReg, B: sir.NoReg, C: sir.NoReg, Imm: uint32(s.intn(g.words))})
		case 2, 3:
			base := s.intn(g.words)
			n := 1 + s.intn(g.words-base)
			op, f := sir.FLoadUX, sir.FileF
			if s.chance(40) {
				op, f = sir.ILoadUX, sir.FileI
			}
			g.emit(sir.Inst{Op: op, Dst: g.dst(f), A: g.ir(), B: sir.NoReg, C: sir.NoReg, Imm: uint32(base), Imm2: uint32(n)})
		case 4:
			blk := s.intn(len(g.blocks))
			a := sir.NoReg
			if s.chance(60) {
				// dynamic byte offsets are multiples of 4 (std140 strides)
				a = b.Emit(sir.IAnd, g.ir(), b.IConst(-4), sir.NoReg)
				if s.chance(60) {
					// mostly in range: (x & 60) - 8
					m := b.Emit(sir.IAnd, a, b.IConst(60), sir.NoReg)
					a = b.Emit(sir.ISub, m, b.IConst(8), sir.NoReg)
					g.left -= 4
				}
			}
			op, f := sir.FLoadB, sir.FileF
			if s.chance(40) {
				op, f = sir.ILoadB, sir.FileI
			}
			g.emit(sir.Inst{Op: op, Dst: g.dst(f), A: a, B: sir.NoReg, C: sir.NoReg, Imm: uint32(blk), Imm2: uint32(s.intn(g.blocks[blk]/4+3) * 4)})
		}
	case k < 58:
		switch s.intn(4) {
		case 0:
			g.emit(sir.Inst{Op: sir.FLoadA, Dst: g.dst(sir.FileF), A: g.ir(), B: sir.NoReg, C: sir.NoReg, Imm: g.arrF})
		case 1:
			g.emit(sir.Inst{Op: sir.ILoadA, Dst: g.dst(sir.FileI), A: g.ir(), B: sir.NoReg, C: sir.NoReg, Imm: g.arrI})
		case 2:
			g.emit(sir.Inst{Op: sir.FStoreA, Dst: sir.NoReg, A: g.ir(), B: g.fr(), C: sir.NoReg, Imm: g.arrF})
		case 3:
			g.emit(sir.Inst{Op: sir.IStoreA, Dst: sir.NoReg, A: g.ir(), B: g.ir(), C: sir.NoReg, Imm: g.arrI})
		}
	case k < 66:
		g.tex()
	case k < 69 && g.frag && g.quadUniform():
		ops := []sir.Op{sir.FDdx, sir.FDdy, sir.FFwidth}
		g.emit(sir.Inst{Op: ops[s.intn(3)], Dst: g.dst(sir.FileF), A: g.fr(), B: sir.NoReg, C: sir.NoReg})
	case k < 79 && g.depth < 5 && g.left > 4:
		g.depth++
		b.If(g.ir())
		g.left--
		g.block(1 + s.intn(5))
		if s.chance(50) {
			b.Ctl(sir.Else)
			g.left--
			g.block(1 + s.intn(5))
		}
		b.Ctl(sir.EndIf)
		g.left--
		g.depth--
	case k < 85 && g.loops < 2 && g.depth < 5 && g.left > 6:
		g.loop()
	case k < 91 && g.loops > 0:
		b.If(g.ir())
		if s.chance(50) {
			b.Ctl(sir.Break)
		} else {
			b.Ctl(sir.Continue)
		}
		b.Ctl(sir.EndIf)
		g.left -= 3
	case k < 94:
		b.If(g.ir())
		g.diverged = true
		if g.frag && s.chance(50) {
			b.Ctl(sir.Discard)
		} else {
			b.Ctl(sir.Ret)
		}
		b.Ctl(sir.EndIf)
		g.left -= 3
	default:
		g.emit(sir.Inst{Op: sir.FMov, Dst: g.dst(sir.FileF), A: g.fr(), B: sir.NoReg, C: sir.NoReg})
	}
}

func (g *igen) block(n int) {
	for i := 0; i < n && g.left > 0; i++ {
		g.stmt()
	}
}

func (g *igen) loop() {
	b := g.b
	g.depth++
	g.loops++
	cnt := b.I()
	b.EmitTo(sir.IConst, cnt, sir.NoReg, sir.NoReg, sir.NoReg)
	var lim sir.Reg
	if g.s.chance(50) {
		lim = b.IConst(int32(g.s.intn(5)))
	} else {
		lim = b.Emit(sir.IAdd, b.Emit(sir.IAnd, g.ir(), b.IConst(3), sir.NoReg), b.IConst(1), sir.NoReg)
	}
	b.Ctl(sir.Loop)
	b.EmitTo(sir.IAdd, cnt, cnt, b.IConst(1), sir.NoReg)
	b.If(b.Emit(sir.IGt, cnt, lim, sir.NoReg))
	b.Ctl(sir.Break)
	b.Ctl(sir.EndIf)
	g.left -= 8
	g.block(1 + g.s.intn(6))
	b.Ctl(sir.EndLoop)
	g.left--
	g.loops--
	g.depth--
}

// tex emits a texture operation on a random sampler of the stage.
func (g *igen) tex() {
	s := g.s
	if len(g.samps) == 0 {
		return
	}
	k := s.intn(len(g.samps))
	sm := g.samps[k]
	si := samplerInfo[sm.typ]
	t := sir.NewTexOp(sir.TexSample, g.slot[k])
	dyn := sm.n > 1
	if dyn {
		t.SampIdx, t.SampCnt = g.ir(), sm.n
	}
	kinds := []sir.TexKind{sir.TexSample, sir.TexSampleLod, sir.TexSampleGrad, sir.TexSize}
	if g.frag {
		kinds = append(kinds, sir.TexSampleBias)
	}
	if !si.cube && !si.shadow {
		kinds = append(kinds, sir.TexFetch, sir.TexFetch)
	}
	t.Kind = kinds[s.intn(len(kinds))]
	if (dyn || !g.quadUniform()) && g.frag && (t.Kind == sir.TexSample || t.Kind == sir.TexSampleBias) {
		// implicit derivatives need a dynamically uniform index
		t.Kind = sir.TexSampleGrad
	}
	arrShadow := sm.typ == sir.TSampler2DArrayShadow
	switch {
	case t.Kind == sir.TexSampleLod && (arrShadow || sm.typ == sir.TSamplerCubeShadow):
		t.Kind = sir.TexSampleGrad
	case t.Kind == sir.TexSampleBias && arrShadow:
		t.Kind = sir.TexSample
	}
	switch t.Kind {
	case sir.TexSize:
		t.Lod = g.ir()
		if s.chance(50) {
			t.Lod = g.b.IConst(int32(s.intn(6) - 1))
		}
	case sir.TexFetch:
		for c := 0; c < si.dims; c++ {
			r := g.ir()
			if s.chance(70) {
				r = g.b.Emit(sir.ISub, g.b.Emit(sir.IAnd, r, g.b.IConst(31), sir.NoReg), g.b.IConst(4), sir.NoReg)
			}
			t.Coord = append(t.Coord, r)
		}
		t.Lod = g.ir()
		if s.chance(60) {
			t.Lod = g.b.IConst(int32(s.intn(6) - 1))
		}
	default:
		for c := 0; c < si.dims; c++ {
			t.Coord = append(t.Coord, g.fr())
		}
		if si.shadow {
			t.Ref = g.fr()
		}
		if !si.cube && !si.array && s.chance(25) {
			t.Proj = true
			t.Coord = append(t.Coord, g.fr())
		}
		switch t.Kind {
		case sir.TexSampleLod, sir.TexSampleBias:
			t.Lod = g.fr()
		case sir.TexSampleGrad:
			n := si.grad
			if s.chance(20) {
				n = 1 + s.intn(3)
			}
			for c := 0; c < n; c++ {
				t.DPdx = append(t.DPdx, g.fr())
				t.DPdy = append(t.DPdy, g.fr())
			}
		}
	}
	if si.offDim > 0 && t.Kind != sir.TexSize && s.chance(30) {
		ok := true
		if arrShadow && t.Kind != sir.TexSampleGrad {
			ok = false
		}
		if ok {
			t.HasOff = true
			for c := 0; c < si.offDim; c++ {
				t.Offset[c] = int8(s.intn(16) - 8)
			}
		}
	}
	f := sir.FileF
	if si.kind != 'f' || t.Kind == sir.TexSize {
		f = sir.FileI
	}
	for c := 0; c < 4; c++ {
		if s.chance(25) {
			continue
		}
		t.Dst[c] = g.dst(f)
	}
	g.b.Tex(t)
	g.left--
}

var genSamplers = []gsamp{
	{"s2", sir.TSampler2D, 0, 1}, {"s3", sir.TSampler3D, 0, 1}, {"sc", sir.TSamplerCube, 0, 1},
	{"sa", sir.TSampler2DArray, 0, 1}, {"ss", sir.TSampler2DShadow, 0, 1}, {"scs", sir.TSamplerCubeShadow, 0, 1},
	{"sas", sir.TSampler2DArrayShadow, 0, 1}, {"is2", sir.TISampler2D, 0, 1}, {"us3", sir.TUSampler3D, 0, 1},
	{"isa", sir.TISampler2DArray, 0, 1}, {"usc", sir.TUSamplerCube, 0, 1}, {"arr", sir.TSampler2D, 0, 3},
}

// genLinked builds a random linked program.
func genLinked(s *gsrc) (*glsl.Linked, bool) {
	// shared uniform layout: 16 data words, then the samplers
	words := 16
	samps := append([]gsamp(nil), genSamplers...)
	for i := range samps {
		samps[i].word = words
		words += samps[i].n
	}
	blocks := []int{48, 20}
	l := &glsl.Linked{OK: true, UniformWords: words}
	for i, sz := range blocks {
		l.Blocks = append(l.Blocks, glsl.ActiveBlock{Name: []string{"blkA", "blkB"}[i], DataSize: sz, VS: true, FS: true})
	}
	type vary struct {
		typ    sir.Type
		file   sir.File
		n      int
		array  int
		interp sir.Interp
	}
	varys := []vary{{sir.TVec2, sir.FileF, 2, 0, sir.Smooth}, {sir.TInt, sir.FileI, 1, 0, sir.Flat},
		{sir.TFloat, sir.FileF, 2, 2, sir.Smooth}, {sir.TUVec2, sir.FileI, 2, 0, sir.Flat}, {sir.TVec3, sir.FileF, 3, 0, sir.Centroid}}
	interpOf := func(v vary) sir.Interp { return v.interp }
	fragOut := s.intn(3)
	var vsOuts []sir.Var
	for stage := 0; stage < 2; stage++ {
		frag := stage == 1
		st := sir.Vertex
		if frag {
			st = sir.Fragment
		}
		b := sir.NewBuilder(st)
		b.P.UniformWords = words
		g := &igen{s: s, b: b, frag: frag, words: words, blocks: blocks, left: 30 + s.intn(150)}
		for i, sz := range blocks {
			b.Block([]string{"blkA", "blkB"}[i], sz)
		}
		g.arrF = b.Array(sir.FileF, 1+s.intn(6))
		g.arrI = b.Array(sir.FileI, 1+s.intn(4))
		// stage samplers: a random subset in random order, arrays contiguous
		perm := s.r.Perm(len(samps))
		for _, k := range perm {
			if !s.chance(70) {
				continue
			}
			sm := samps[k]
			first := len(b.P.Samplers)
			for e := 0; e < sm.n; e++ {
				b.P.Samplers = append(b.P.Samplers, sir.Sampler{Name: sm.name, Type: sm.typ, Word: sm.word + e})
			}
			g.samps = append(g.samps, sm)
			g.slot = append(g.slot, first)
		}
		// interface
		if !frag {
			g.fpool = append(g.fpool, b.Input("a0", sir.TVec4, sir.FileF, 4, sir.NotBuiltin)...)
			b.P.Inputs[len(b.P.Inputs)-1].Location = 0
			g.ipool = append(g.ipool, b.Input("a1", sir.TIVec2, sir.FileI, 2, sir.NotBuiltin)...)
			b.P.Inputs[len(b.P.Inputs)-1].Location = 1
			g.ipool = append(g.ipool, b.Input("a2", sir.TUVec3, sir.FileI, 3, sir.NotBuiltin)...)
			b.P.Inputs[len(b.P.Inputs)-1].Location = 2
			g.fpool = append(g.fpool, b.Input("a3", sir.TMat2, sir.FileF, 4, sir.NotBuiltin)...)
			b.P.Inputs[len(b.P.Inputs)-1].Location = 3
			if s.chance(50) {
				g.ipool = append(g.ipool, b.Input("gl_VertexID", sir.TInt, sir.FileI, 1, sir.VertexID)...)
				g.ipool = append(g.ipool, b.Input("gl_InstanceID", sir.TInt, sir.FileI, 1, sir.InstanceID)...)
			}
			b.Output("gl_Position", sir.TVec4, sir.FileF, 4, sir.Position, 0)
			if s.chance(50) {
				b.Output("gl_PointSize", sir.TFloat, sir.FileF, 1, sir.PointSize, 0)
			}
			for k, v := range varys {
				b.Output("v"+itoa(k), v.typ, v.file, v.n, sir.NotBuiltin, k)
				b.P.Outputs[len(b.P.Outputs)-1].Array = v.array
				b.P.Outputs[len(b.P.Outputs)-1].Interp = interpOf(v)
			}
		} else {
			for k, v := range varys {
				if !s.chance(70) {
					continue
				}
				regs := b.Input("v"+itoa(k), v.typ, v.file, v.n, sir.NotBuiltin)
				in := &b.P.Inputs[len(b.P.Inputs)-1]
				in.Location, in.Array, in.Interp = k, v.array, interpOf(v)
				if v.file == sir.FileF {
					g.fpool = append(g.fpool, regs...)
				} else {
					g.ipool = append(g.ipool, regs...)
				}
			}
			// an input the vertex stage does not write
			g.fpool = append(g.fpool, b.Input("unlinked", sir.TVec2, sir.FileF, 2, sir.NotBuiltin)...)
			b.P.Inputs[len(b.P.Inputs)-1].Location = -1
			g.fpool = append(g.fpool, b.Input("gl_FragCoord", sir.TVec4, sir.FileF, 4, sir.FragCoord)...)
			g.ipool = append(g.ipool, b.Input("gl_FrontFacing", sir.TBool, sir.FileI, 1, sir.FrontFacing)...)
			g.fpool = append(g.fpool, b.Input("gl_PointCoord", sir.TVec2, sir.FileF, 2, sir.PointCoord)...)
			switch fragOut {
			case 0:
				b.Output("o0", sir.TVec4, sir.FileF, 4, sir.NotBuiltin, 0)
				b.Output("o1", sir.TIVec4, sir.FileI, 4, sir.NotBuiltin, 1)
				b.Output("o2", sir.TUVec2, sir.FileI, 2, sir.NotBuiltin, 2)
				b.Output("o3", sir.TFloat, sir.FileF, 1, sir.NotBuiltin, 3)
			case 1:
				b.Output("gl_FragColor", sir.TVec4, sir.FileF, 4, sir.FragColor, 0)
			case 2:
				b.Output("gl_FragData", sir.TVec4, sir.FileF, 8, sir.FragData, 0)
				b.P.Outputs[len(b.P.Outputs)-1].Array = 2
			}
			if s.chance(40) {
				b.Output("gl_FragDepth", sir.TFloat, sir.FileF, 1, sir.FragDepth, 0)
			}
		}
		// outputs join the pools (initialised below: no reads of unwritten registers)
		for _, o := range b.P.Outputs {
			for _, r := range o.Regs {
				if o.File == sir.FileF {
					g.fpool = append(g.fpool, r)
				} else {
					g.ipool = append(g.ipool, r)
				}
			}
		}
		for k := 1 + s.intn(3); k > 0; k-- {
			g.fpool = append(g.fpool, g.konst(sir.FileF))
			g.ipool = append(g.ipool, g.konst(sir.FileI))
		}
		for _, o := range b.P.Outputs {
			for _, r := range o.Regs {
				op := sir.FConst
				if o.File == sir.FileI {
					op = sir.IConst
				}
				b.Raw(sir.Inst{Op: op, Dst: r, A: sir.NoReg, B: sir.NoReg, C: sir.NoReg, Imm: uint32(s.intn(5))})
			}
		}
		for g.left > 0 {
			g.stmt()
		}
		p := b.Program()
		if err := p.Verify(); err != nil {
			return nil, false
		}
		if frag {
			l.FS = p
		} else {
			l.VS = p
			vsOuts = p.Outputs
		}
	}
	// transform feedback selections
	if s.chance(50) {
		for i, o := range vsOuts {
			if o.Builtin == sir.PointSize || !s.chance(50) {
				continue
			}
			tf := glsl.ActiveVarying{Name: o.Name, Type: o.Type, Size: max(o.Array, 1), Output: i, First: 0, Count: len(o.Regs)}
			if o.Array > 0 && s.chance(50) {
				n := len(o.Regs) / o.Array
				e := s.intn(o.Array)
				tf = glsl.ActiveVarying{Name: o.Name, Type: o.Type, Size: 1, Output: i, First: e * n, Count: n}
			}
			l.TF = append(l.TF, tf)
		}
	}
	return l, true
}

// genCheck runs one random program through Emit, the recompile and the
// differential check.
func genCheck(t testing.TB, data []byte) {
	s := newGsrc(data)
	l, ok := genLinked(s)
	if !ok {
		t.Fatalf("generator produced an invalid program")
	}
	p, err := diffProgram(l, nil, s.chance(50), int64(s.intn(1<<20)), 2)
	if err != nil {
		dump := ""
		if p != nil {
			dump = "\n--- VS ---\n" + numbered(p.VS) + "\n--- FS ---\n" + numbered(p.FS)
		}
		t.Fatalf("%v%s", err, dump)
	}
}

func TestGenIR(t *testing.T) {
	n := 400
	if testing.Short() {
		n = 50
	}
	for i := 0; i < n; i++ {
		genCheck(t, []byte{byte(i), byte(i >> 8), 0x5a})
	}
}

// FuzzEmitIR: random IR programs; Emit never panics, its output always
// recompiles and computes what the original computes.
func FuzzEmitIR(f *testing.F) {
	for i := 0; i < 16; i++ {
		f.Add([]byte{byte(i), 0x11, byte(i * 7)})
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		genCheck(t, data)
	})
}

// FuzzEmitGLSL: any shader webgl/glsl accepts; Emit never panics, refuses
// only with ErrUnsupported/ErrTooLarge, and its output recompiles and
// computes what the original computes.
func FuzzEmitGLSL(f *testing.F) {
	for _, c := range handCases {
		f.Add(c.vs, uint8(0))
		f.Add(c.fs, uint8(1))
	}
	f.Fuzz(func(t *testing.T, src string, flags uint8) {
		if len(src) > 1<<16 {
			return
		}
		for _, c := range pairFor("fuzz", src) {
			l := c.link()
			if l == nil {
				continue
			}
			p, err := diffProgram(l, nil, c.tfInt, int64(flags), 1)
			if err != nil && !errors.Is(err, ErrUnsupported) && !errors.Is(err, ErrTooLarge) {
				dump := ""
				if p != nil {
					dump = "\n--- VS ---\n" + numbered(p.VS) + "\n--- FS ---\n" + numbered(p.FS)
				}
				t.Fatalf("%s: %v\n--- VS ---\n%s\n--- FS ---\n%s%s", c.name, err, c.vs, c.fs, dump)
			}
		}
	})
}

// FuzzEmitRaw: arbitrary (possibly invalid) IR mutations must never make
// Emit panic.
func FuzzEmitRaw(f *testing.F) {
	f.Add([]byte{1, 2, 3}, uint16(5), uint32(7))
	f.Fuzz(func(t *testing.T, data []byte, at uint16, val uint32) {
		s := newGsrc(data)
		l, ok := genLinked(s)
		if !ok {
			return
		}
		mutate(l, s, int(at), val)
		p, err := Emit(l, nil)
		if err == nil && (p == nil || !strings.HasPrefix(p.VS, "#version 300 es")) {
			t.Fatal("bad result")
		}
	})
}

func mutate(l *glsl.Linked, s *gsrc, at int, val uint32) {
	p := l.VS
	if s.chance(50) {
		p = l.FS
	}
	switch s.intn(8) {
	case 0:
		if len(p.Code) > 0 {
			in := &p.Code[at%len(p.Code)]
			switch s.intn(5) {
			case 0:
				in.Op = sir.Op(val % uint32(sir.NumOps+2))
			case 1:
				in.Dst = sir.Reg(val)
			case 2:
				in.A = sir.Reg(val)
			case 3:
				in.Imm = val
			case 4:
				in.Imm2 = val
			}
		}
	case 1:
		if len(p.TexOps) > 0 {
			t := &p.TexOps[at%len(p.TexOps)]
			switch s.intn(6) {
			case 0:
				t.Kind = sir.TexKind(val % 8)
			case 1:
				t.Sampler = int(int32(val))
			case 2:
				t.Offset[0] = int8(val)
			case 3:
				t.SampCnt = int(int32(val))
			case 4:
				t.Coord = t.Coord[:len(t.Coord)/2]
			case 5:
				t.DstF = sir.File(val % 3)
			}
		}
	case 2:
		if len(p.Outputs) > 0 {
			v := &p.Outputs[at%len(p.Outputs)]
			switch s.intn(4) {
			case 0:
				v.Location = int(int32(val))
			case 1:
				v.Type = sir.Type(val % 64)
			case 2:
				v.Array = int(int32(val))
			case 3:
				v.Builtin = sir.Builtin(val % 12)
			}
		}
	case 3:
		if len(p.Inputs) > 0 {
			v := &p.Inputs[at%len(p.Inputs)]
			v.Location = int(int32(val) % 40)
			v.Type = sir.Type(val % 40)
		}
	case 4:
		if len(l.TF) > 0 {
			tf := &l.TF[at%len(l.TF)]
			tf.First, tf.Count, tf.Output = int(int32(val)), int(val%9), int(val%7)
		}
	case 5:
		l.UniformWords = int(int32(val))
	case 6:
		if len(p.Blocks) > 0 {
			p.Blocks[at%len(p.Blocks)].Size = int(int32(val))
			p.Blocks[at%len(p.Blocks)].Name = "x"
		}
	case 7:
		if len(p.Samplers) > 0 {
			p.Samplers[at%len(p.Samplers)].Type = sir.Type(val % 50)
		}
	}
}
