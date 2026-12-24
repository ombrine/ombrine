package sir

import (
	"math"
	"testing"
	"time"
)

func fb(f float32) uint32 { return math.Float32bits(f) }
func bf(u uint32) float32 { return math.Float32frombits(u) }

var (
	inf  = float32(math.Inf(1))
	ninf = float32(math.Inf(-1))
	nan  = float32(math.NaN())
	negz = float32(math.Copysign(0, -1))
)

// TestScalarSemantics pins the defined results of edge cases (ir.go).
func TestScalarSemantics(t *testing.T) {
	type c struct {
		op      Op
		a, b, c uint32
		imm     uint32
		want    uint32
		nanOK   bool // want any NaN
	}
	i := func(v int32) uint32 { return uint32(v) }
	h := float32(1 + 1.0/4096)
	cases := []c{
		{op: IDiv, a: i(7), b: 0, want: i(math.MaxInt32)},
		{op: IDiv, a: i(-7), b: 0, want: i(math.MinInt32)},
		{op: IDiv, a: 0, b: 0, want: 0},
		{op: IDiv, a: i(math.MinInt32), b: i(-1), want: i(math.MinInt32)},
		{op: IDiv, a: i(7), b: i(-2), want: i(-3)},
		{op: UDiv, a: 5, b: 0, want: 0xFFFFFFFF},
		{op: UDiv, a: 0xFFFFFFFE, b: 2, want: 0x7FFFFFFF},
		{op: IMod, a: i(7), b: 0, want: 0},
		{op: IMod, a: i(-7), b: i(2), want: i(-1)},
		{op: IMod, a: i(math.MinInt32), b: i(-1), want: 0},
		{op: UMod, a: 7, b: 0, want: 0},
		{op: IShl, a: 1, b: 32, want: 1},
		{op: IShl, a: 1, b: 33, want: 2},
		{op: IShl, a: 1, b: i(-1), want: 0x80000000},
		{op: IShr, a: i(-8), b: 1, want: i(-4)},
		{op: IShr, a: i(-8), b: 35, want: i(-1)},
		{op: UShr, a: i(-8), b: 1, want: 0x7FFFFFFC},
		{op: IAbs, a: i(math.MinInt32), want: i(math.MinInt32)},
		{op: INeg, a: i(math.MinInt32), want: i(math.MinInt32)},
		{op: ISign, a: i(-5), want: i(-1)},
		{op: BNot, a: 5, want: 0},
		{op: BNot, a: 0, want: 1},
		{op: IClamp, a: i(-5), b: 0, c: 3, want: 0},
		{op: UClamp, a: 0xFFFFFFFF, b: 0, c: 3, want: 3},
		{op: UMin, a: 0xFFFFFFFF, b: 1, want: 1},
		{op: IMin, a: 0xFFFFFFFF, b: 1, want: 0xFFFFFFFF},
		{op: ULt, a: 1, b: 0xFFFFFFFF, want: 1},
		{op: ILt, a: 1, b: 0xFFFFFFFF, want: 0},
		{op: FToI, a: fb(nan), want: 0},
		{op: FToI, a: fb(1e10), want: i(math.MaxInt32)},
		{op: FToI, a: fb(-1e10), want: i(math.MinInt32)},
		{op: FToI, a: fb(inf), want: i(math.MaxInt32)},
		{op: FToI, a: fb(-2.7), want: i(-2)},
		{op: FToI, a: fb(2147483520), want: i(2147483520)},
		{op: FToU, a: fb(-1), want: 0},
		{op: FToU, a: fb(5e9), want: 0xFFFFFFFF},
		{op: FToU, a: fb(nan), want: 0},
		{op: FToU, a: fb(3.9), want: 3},
		{op: FToU, a: fb(4294967040), want: 4294967040},
		{op: IToF, a: i(16777217), want: fb(16777216)},
		{op: UToF, a: 0xFFFFFFFF, want: fb(4294967296)},
		{op: FDiv, a: fb(1), b: 0, want: fb(inf)},
		{op: FDiv, a: fb(-1), b: 0, want: fb(ninf)},
		{op: FDiv, a: 0, b: 0, nanOK: true},
		{op: FMin, a: fb(nan), b: fb(1), nanOK: true},
		{op: FMin, a: fb(1), b: fb(nan), want: fb(1)},
		{op: FMax, a: fb(nan), b: fb(1), nanOK: true},
		{op: FMax, a: fb(1), b: fb(nan), want: fb(1)},
		{op: FMin, a: 0, b: fb(negz), want: 0}, // B < A is false: A
		{op: FClamp, a: fb(2), b: 0, c: fb(1), want: fb(1)},
		{op: FClamp, a: fb(-2), b: 0, c: fb(1), want: 0},
		{op: FStep, a: fb(0.5), b: fb(0.4), want: 0},
		{op: FStep, a: fb(0.5), b: fb(0.5), want: fb(1)},
		{op: FMod, a: fb(5.5), b: fb(2), want: fb(1.5)},
		{op: FMod, a: fb(-1), b: fb(3), want: fb(2)},
		{op: FSign, a: fb(-3), want: fb(-1)},
		{op: FSign, a: fb(negz), want: fb(negz)},
		{op: FRound, a: fb(2.5), want: fb(3)},
		{op: FRound, a: fb(-2.5), want: fb(-3)},
		{op: FRoundEven, a: fb(2.5), want: fb(2)},
		{op: FRoundEven, a: fb(3.5), want: fb(4)},
		{op: FFract, a: fb(-1.25), want: fb(0.75)},
		{op: FTrunc, a: fb(-1.75), want: fb(-1)},
		{op: FCeil, a: fb(-1.75), want: fb(-1)},
		{op: FInvSqrt, a: fb(4), want: fb(0.5)},
		{op: FInvSqrt, a: 0, want: fb(inf)},
		{op: FSqrt, a: fb(-1), nanOK: true},
		{op: FAbs, a: fb(negz), want: 0},
		{op: FNeg, a: 0, want: fb(negz)},
		{op: FExp2, a: fb(10), want: fb(1024)},
		{op: FLog2, a: fb(8), want: fb(3)},
		{op: FLog2, a: 0, want: fb(ninf)},
		{op: FPow, a: fb(2), b: fb(10), want: fb(1024)},
		{op: FPow, a: fb(-2), b: fb(3), want: fb(-8)},
		{op: FPow, a: fb(2), b: fb(-2), want: fb(0.25)},
		{op: FPow, a: fb(nan), b: 0, want: fb(1)},
		{op: FPow, a: fb(negz), b: fb(-1), want: fb(ninf)},
		{op: FPow, a: fb(1e30), b: fb(2), want: fb(inf)},
		{op: FPow, a: fb(4), b: fb(0.5), want: fb(2)},
		{op: FAtan2, a: fb(1), b: 0, want: fb(float32(math.Pi / 2))},
		// FMad rounds after the multiply: fused would give 2^-24.
		{op: FMad, a: fb(h), b: fb(h), c: fb(-(1 + 1.0/2048)), want: 0},
		{op: FMix, a: fb(1), b: fb(3), c: fb(0.5), want: fb(2)},
		{op: FSmoothstep, a: 0, b: fb(1), c: fb(0.5), want: fb(0.5)},
		{op: FSmoothstep, a: 0, b: fb(1), c: fb(2), want: fb(1)},
		{op: FEq, a: fb(nan), b: fb(nan), want: 0},
		{op: FNe, a: fb(nan), b: fb(nan), want: 1},
		{op: FEq, a: 0, b: fb(negz), want: 1},
		{op: FIsNan, a: fb(nan), want: 1},
		{op: FIsInf, a: fb(ninf), want: 1},
		{op: FIsInf, a: fb(math.MaxFloat32), want: 0},
		{op: FSel, a: 1, b: fb(2), c: fb(3), want: fb(2)},
		{op: ISel, a: 0, b: 2, c: 3, want: 3},
		{op: BitsF, a: 0x7FA00001, want: 0x7FA00001},
		{op: PackHalf2x16, a: fb(1), b: fb(-2), want: 0x3C00 | 0xC000<<16},
		{op: PackHalf2x16, a: fb(65504), b: fb(65520), want: 0x7BFF | 0x7C00<<16},
		{op: PackHalf2x16, a: fb(nan), b: fb(float32(math.Ldexp(1, -24))), want: 0x7E00 | 0x0001<<16},
		{op: PackHalf2x16, a: fb(1e-9), b: fb(negz), want: 0 | 0x8000<<16},
		{op: PackHalf2x16, a: 0xFFC00000, b: 0xFF800001, want: 0x7E00 | 0x7E00<<16}, // NaN sign/payload dropped
		{op: UnpackHalf2x16, a: 0x3C00 | 0xC000<<16, imm: 1, want: fb(-2)},
		{op: UnpackHalf2x16, a: 0x0001, imm: 0, want: fb(float32(math.Ldexp(1, -24)))},
		{op: PackSnorm2x16, a: fb(1), b: fb(-1), want: 0x7FFF | 0x8001<<16},
		{op: PackSnorm2x16, a: fb(nan), b: fb(5), want: 0 | 0x7FFF<<16},
		{op: PackUnorm2x16, a: fb(0.5), b: fb(2), want: 0x8000 | 0xFFFF<<16},
		{op: UnpackSnorm2x16, a: 0x8000, imm: 0, want: fb(-1)},
		{op: UnpackUnorm2x16, a: 0xFFFF0000, imm: 1, want: fb(1)},
	}
	for _, k := range cases {
		got := evalPure(k.op, k.a, k.b, k.c, k.imm)
		if k.nanOK {
			if f := bf(got); f == f {
				t.Errorf("%s(%#x,%#x,%#x) = %#x, want NaN", k.op, k.a, k.b, k.c, got)
			}
			continue
		}
		if got != k.want {
			t.Errorf("%s(%#x,%#x,%#x) = %#x (%g), want %#x (%g)", k.op, k.a, k.b, k.c, got, bf(got), k.want, bf(k.want))
		}
	}
}

// opProgram builds "t = op(a, b, c); out = mov t" where operand k comes
// from a uniform word (scal[k]) or a per-lane input.
func opProgram(op Op, scal [3]bool, imm uint32) *Program {
	s := &opSigs[op]
	b := NewBuilder(Vertex)
	b.Uniform("u", TVec4, 3)
	ops := s.operands()
	var regs [3]Reg
	for k := range regs {
		regs[k] = NoReg
		if ops[k] == oN {
			continue
		}
		f := fileOf(ops[k])
		if scal[k] {
			regs[k] = b.LoadU(f, k)
		} else {
			regs[k] = b.Input("a", TFloat, f, 1, NotBuiltin)[0]
		}
	}
	df := fileOf(s.dst)
	out := b.Output("o", TFloat, df, 1, NotBuiltin, 0)[0]
	tmp := b.New(df)
	b.Raw(Inst{Op: op, Dst: tmp, A: regs[0], B: regs[1], C: regs[2], Imm: imm})
	if df == FileF {
		b.EmitTo(FMov, out, tmp, NoReg, NoReg)
	} else {
		b.EmitTo(IMov, out, tmp, NoReg, NoReg)
	}
	return b.Program()
}

func laneVal(o opnd, l, k, seed int) uint32 {
	if o == oF {
		return fb(fSpecial[(l*7+k*13+seed*3)%len(fSpecial)])
	}
	return uint32(iSpecial[(l*5+k*11+seed)%len(iSpecial)])
}

// TestVectorMatchesScalar runs every pure opcode through the Machine with
// every scalar/vector operand combination (exercising the vector kernels,
// the variants with scalar operands, splats and the scalar prologue) and
// compares each lane with evalPure.
func TestVectorMatchesScalar(t *testing.T) {
	for op := Op(1); op < NumOps; op++ {
		s := &opSigs[op]
		if s.kind != kPure || op == FConst || op == IConst {
			continue
		}
		ops := s.operands()
		nops := 0
		for _, o := range ops {
			if o != oN {
				nops++
			}
		}
		for combo := 0; combo < 1<<nops; combo++ {
			var scal [3]bool
			for k := 0; k < nops; k++ {
				scal[k] = combo&(1<<k) != 0
			}
			imm := uint32(combo & 1)
			if s.imm != immComp {
				imm = 0
			}
			p := opProgram(op, scal, imm)
			e, err := Prepare(p, nil)
			if err != nil {
				t.Fatalf("%s: %v", op, err)
			}
			m := e.NewMachine()
			for seed := 0; seed < 6; seed++ {
				env := &Env{Uniforms: make([]uint32, 3), Budget: NewBudget(0, time.Second)}
				for k := 0; k < 3; k++ {
					if ops[k] != oN {
						env.Uniforms[k] = laneVal(ops[k], seed*5+1, k, seed)
					}
				}
				in := 0
				for k := 0; k < nops; k++ {
					if scal[k] {
						continue
					}
					for l := 0; l < 64; l++ {
						v := laneVal(ops[k], l, k, seed)
						if ops[k] == oF {
							m.InF(e.Inputs[in].Rows[0])[l] = bf(v)
						} else {
							m.InI(e.Inputs[in].Rows[0])[l] = int32(v)
						}
					}
					in++
				}
				n := 64 - seed*9
				if err := m.RunVertex(env, n); err != nil {
					t.Fatal(err)
				}
				for l := 0; l < n; l++ {
					var av [3]uint32
					for k := 0; k < nops; k++ {
						if scal[k] {
							av[k] = env.Uniforms[k]
						} else {
							av[k] = laneVal(ops[k], l, k, seed)
						}
					}
					want := evalPure(op, av[0], av[1], av[2], imm)
					var got uint32
					if s.dst == oF {
						got = fb(m.OutF(e.Outputs[0].Rows[0])[l])
					} else {
						got = uint32(m.OutI(e.Outputs[0].Rows[0])[l])
					}
					if !eqBits(fileOf(s.dst), got, want) {
						t.Fatalf("%s scal=%v lane %d (%#x,%#x,%#x): got %#x want %#x", op, scal, l, av[0], av[1], av[2], got, want)
					}
				}
			}
		}
	}
}

// TestOpTable checks that every opcode has a signature (catches opcodes
// appended to ir.go without back-end support).
func TestOpTable(t *testing.T) {
	for op := Op(0); op < NumOps; op++ {
		if opSigs[op].name == "" {
			t.Errorf("opcode %d has no signature in ops.go", op)
		}
	}
}
