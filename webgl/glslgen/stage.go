package glslgen

import (
	"fmt"
	"strings"

	"browser/platform/gpu/proto"
	"browser/webgl/sir"
)

// stageGen prints one stage.
type stageGen struct {
	g     *gen
	p     *sir.Program
	frag  bool
	body  strings.Builder // _main body
	usedF []bool
	usedI []bool
	samp  []int // stage sampler slot -> emitted slot
	blk   []int // stage block -> Linked.Blocks index
	usedS map[int]bool
	usedB map[int]int // Linked block index -> std140 size
	help  map[string]bool
	loops int
	depth int
	err   error
}

func (g *gen) stage(p *sir.Program) (string, error) {
	s := &stageGen{g: g, p: p, frag: p.Stage == sir.Fragment, usedF: make([]bool, p.NumF), usedI: make([]bool, p.NumI),
		usedS: map[int]bool{}, usedB: map[int]int{}, help: map[string]bool{}}
	for _, smp := range p.Samplers {
		if _, ok := samplerInfo[smp.Type]; !ok {
			return "", fmt.Errorf("%w: sampler type %d", ErrInvalid, smp.Type)
		}
		k, err := g.samplerSlot(smp)
		if err != nil {
			return "", err
		}
		s.samp = append(s.samp, k)
	}
	for _, b := range p.Blocks {
		k := -1
		for i := range g.l.Blocks {
			if g.l.Blocks[i].Name == b.Name {
				k = i
				break
			}
		}
		if k < 0 {
			return "", fmt.Errorf("%w: block %q not in the linked program", ErrInvalid, b.Name)
		}
		if b.Size < 0 || b.Size > 1<<20 {
			return "", fmt.Errorf("%w: block %q size %d", ErrInvalid, b.Name, b.Size)
		}
		s.blk = append(s.blk, k)
	}
	s.code()
	if s.err != nil {
		return "", s.err
	}
	return s.assemble()
}

func (s *stageGen) fail(err error) {
	if s.err == nil {
		s.err = err
	}
}

func (s *stageGen) f(r sir.Reg) string {
	if int64(r) < int64(len(s.usedF)) {
		s.usedF[r] = true
	} else {
		s.fail(fmt.Errorf("%w: F register %d", ErrInvalid, r))
	}
	return "f" + itoa(int(r))
}

func (s *stageGen) i(r sir.Reg) string {
	if int64(r) < int64(len(s.usedI)) {
		s.usedI[r] = true
	} else {
		s.fail(fmt.Errorf("%w: I register %d", ErrInvalid, r))
	}
	return "i" + itoa(int(r))
}

func (s *stageGen) reg(f sir.File, r sir.Reg) string {
	if f == sir.FileF {
		return s.f(r)
	}
	return s.i(r)
}

// line appends one statement line to the body.
func (s *stageGen) line(parts ...string) {
	ind := min(s.depth+1, 16)
	for k := 0; k < ind; k++ {
		s.body.WriteByte(' ')
	}
	for _, p := range parts {
		s.body.WriteString(p)
	}
	s.body.WriteByte('\n')
}

// code prints the IR body.
func (s *stageGen) code() {
	for pc := range s.p.Code {
		if s.err != nil {
			return
		}
		if s.body.Len() > proto.MaxShaderSource {
			s.fail(fmt.Errorf("%w: shader text over %d bytes", ErrTooLarge, proto.MaxShaderSource))
			return
		}
		s.inst(&s.p.Code[pc])
	}
	if s.depth != 0 {
		s.fail(fmt.Errorf("%w: unclosed construct", ErrInvalid))
	}
}

func (s *stageGen) inst(in *sir.Inst) {
	f, i := s.f, s.i
	setF := func(e string) { s.line(f(in.Dst), " = ", e, ";") }
	setI := func(e string) { s.line(i(in.Dst), " = ", e, ";") }
	fa := func() string { return f(in.A) }
	fb := func() string { return f(in.B) }
	fc := func() string { return f(in.C) }
	ia := func() string { return i(in.A) }
	ib := func() string { return i(in.B) }
	ic := func() string { return i(in.C) }
	call1 := func(fn string) { setF(fn + "(" + fa() + ")") }
	callF2 := func(fn string) { setF(fn + "(" + fa() + ", " + fb() + ")") }
	binF := func(op string) { setF(fa() + " " + op + " " + fb()) }
	binI := func(op string) { setI(ia() + " " + op + " " + ib()) }
	cmpF := func(op string) { setI("int(" + fa() + " " + op + " " + fb() + ")") }
	cmpI := func(op string) { setI("int(" + ia() + " " + op + " " + ib() + ")") }
	cmpU := func(op string) { setI("int(uint(" + ia() + ") " + op + " uint(" + ib() + "))") }
	helper := func(name string, args ...string) string {
		s.help[name] = true
		return name + "(" + strings.Join(args, ", ") + ")"
	}
	switch in.Op {
	case sir.Nop:
	case sir.FMov:
		setF(fa())
	case sir.IMov:
		setI(ia())
	case sir.FConst:
		setF(fconst(in.Imm))
	case sir.IConst:
		setI(iconst(int32(in.Imm)))
	case sir.FSel:
		setF("(" + ia() + " != 0) ? " + fb() + " : " + fc())
	case sir.ISel:
		setI("(" + ia() + " != 0) ? " + ib() + " : " + ic())

	case sir.FAdd:
		binF("+")
	case sir.FSub:
		binF("-")
	case sir.FMul:
		binF("*")
	case sir.FDiv:
		binF("/")
	case sir.FMin:
		callF2("min")
	case sir.FMax:
		callF2("max")
	case sir.FMod:
		callF2("mod")
	case sir.FPow:
		callF2("pow")
	case sir.FAtan2:
		callF2("atan")
	case sir.FStep:
		callF2("step")

	case sir.FNeg:
		setF("-" + fa())
	case sir.FAbs:
		call1("abs")
	case sir.FSign:
		call1("sign")
	case sir.FFloor:
		call1("floor")
	case sir.FCeil:
		call1("ceil")
	case sir.FFract:
		call1("fract")
	case sir.FTrunc:
		call1("trunc")
	case sir.FRound:
		setF(helper("_round", fa()))
	case sir.FRoundEven:
		call1("roundEven")
	case sir.FSqrt:
		call1("sqrt")
	case sir.FInvSqrt:
		call1("inversesqrt")
	case sir.FExp:
		call1("exp")
	case sir.FExp2:
		call1("exp2")
	case sir.FLog:
		call1("log")
	case sir.FLog2:
		call1("log2")
	case sir.FSin:
		call1("sin")
	case sir.FCos:
		call1("cos")
	case sir.FTan:
		call1("tan")
	case sir.FAsin:
		call1("asin")
	case sir.FAcos:
		call1("acos")
	case sir.FAtan:
		call1("atan")
	case sir.FSinh:
		call1("sinh")
	case sir.FCosh:
		call1("cosh")
	case sir.FTanh:
		call1("tanh")
	case sir.FAsinh:
		call1("asinh")
	case sir.FAcosh:
		call1("acosh")
	case sir.FAtanh:
		call1("atanh")

	case sir.FMad:
		// May be fused into an FMA by the driver (allowed by WebGL).
		setF(fa() + " * " + fb() + " + " + fc())
	case sir.FClamp:
		setF("min(max(" + fa() + ", " + fb() + "), " + fc() + ")")
	case sir.FMix:
		setF("mix(" + fa() + ", " + fb() + ", " + fc() + ")")
	case sir.FSmoothstep:
		setF(helper("_smooth", fa(), fb(), fc()))

	case sir.FDdx, sir.FDdy, sir.FFwidth:
		if !s.frag {
			s.fail(fmt.Errorf("%w: derivative in the vertex stage", ErrInvalid))
			return
		}
		fn := map[sir.Op]string{sir.FDdx: "dFdx", sir.FDdy: "dFdy", sir.FFwidth: "fwidth"}[in.Op]
		call1(fn)

	case sir.FEq:
		cmpF("==")
	case sir.FNe:
		cmpF("!=")
	case sir.FLt:
		cmpF("<")
	case sir.FLe:
		cmpF("<=")
	case sir.FGt:
		cmpF(">")
	case sir.FGe:
		cmpF(">=")
	case sir.FIsNan:
		// Bit tests: fast-math compilers may fold isnan(x) to false.
		setI("int((floatBitsToUint(" + fa() + ") & 0x7fffffffu) > 0x7f800000u)")
	case sir.FIsInf:
		setI("int((floatBitsToUint(" + fa() + ") & 0x7fffffffu) == 0x7f800000u)")

	case sir.IAdd:
		binI("+")
	case sir.ISub:
		binI("-")
	case sir.IMul:
		binI("*")
	case sir.IDiv:
		setI(helper("_idiv", ia(), ib()))
	case sir.UDiv:
		setI(helper("_udiv", ia(), ib()))
	case sir.IMod:
		setI(helper("_imod", ia(), ib()))
	case sir.UMod:
		setI(helper("_umod", ia(), ib()))
	case sir.IMin:
		setI("min(" + ia() + ", " + ib() + ")")
	case sir.IMax:
		setI("max(" + ia() + ", " + ib() + ")")
	case sir.UMin:
		setI("int(min(uint(" + ia() + "), uint(" + ib() + ")))")
	case sir.UMax:
		setI("int(max(uint(" + ia() + "), uint(" + ib() + ")))")
	case sir.IAnd:
		binI("&")
	case sir.IOr:
		binI("|")
	case sir.IXor:
		binI("^")
	case sir.IShl:
		setI(ia() + " << (" + ib() + " & 31)")
	case sir.IShr:
		setI(ia() + " >> (" + ib() + " & 31)")
	case sir.UShr:
		setI("int(uint(" + ia() + ") >> uint(" + ib() + " & 31))")

	case sir.INeg:
		setI("-" + ia())
	case sir.IAbs:
		setI("abs(" + ia() + ")")
	case sir.ISign:
		setI("sign(" + ia() + ")")
	case sir.INot:
		setI("~" + ia())
	case sir.BNot:
		setI("int(" + ia() + " == 0)")
	case sir.IClamp:
		setI("min(max(" + ia() + ", " + ib() + "), " + ic() + ")")
	case sir.UClamp:
		setI("int(min(max(uint(" + ia() + "), uint(" + ib() + ")), uint(" + ic() + ")))")

	case sir.IEq:
		cmpI("==")
	case sir.INe:
		cmpI("!=")
	case sir.ILt:
		cmpI("<")
	case sir.ILe:
		cmpI("<=")
	case sir.IGt:
		cmpI(">")
	case sir.IGe:
		cmpI(">=")
	case sir.ULt:
		cmpU("<")
	case sir.ULe:
		cmpU("<=")
	case sir.UGt:
		cmpU(">")
	case sir.UGe:
		cmpU(">=")

	case sir.IToF:
		setF("float(" + ia() + ")")
	case sir.UToF:
		setF("float(uint(" + ia() + "))")
	case sir.FToI:
		setI(helper("_ftoi", fa()))
	case sir.FToU:
		setI(helper("_ftou", fa()))
	case sir.FBits:
		setI("floatBitsToInt(" + fa() + ")")
	case sir.BitsF:
		setF("intBitsToFloat(" + ia() + ")")

	case sir.PackSnorm2x16, sir.PackUnorm2x16, sir.PackHalf2x16:
		fn := map[sir.Op]string{sir.PackSnorm2x16: "packSnorm2x16", sir.PackUnorm2x16: "packUnorm2x16", sir.PackHalf2x16: "packHalf2x16"}[in.Op]
		setI("int(" + fn + "(vec2(" + fa() + ", " + fb() + ")))")
	case sir.UnpackSnorm2x16, sir.UnpackUnorm2x16, sir.UnpackHalf2x16:
		fn := map[sir.Op]string{sir.UnpackSnorm2x16: "unpackSnorm2x16", sir.UnpackUnorm2x16: "unpackUnorm2x16", sir.UnpackHalf2x16: "unpackHalf2x16"}[in.Op]
		c := ".x"
		if in.Imm != 0 {
			c = ".y"
		}
		setF(fn + "(uint(" + ia() + "))" + c)

	case sir.FLoadA, sir.ILoadA, sir.FStoreA, sir.IStoreA:
		s.array(in)

	case sir.FLoadU, sir.ILoadU, sir.FLoadUX, sir.ILoadUX:
		s.uniform(in)

	case sir.FLoadB, sir.ILoadB:
		s.block(in)

	case sir.Tex:
		if int64(in.Imm) >= int64(len(s.p.TexOps)) {
			s.fail(fmt.Errorf("%w: TexOp %d", ErrInvalid, in.Imm))
			return
		}
		s.tex(&s.p.TexOps[in.Imm])

	case sir.If:
		s.line("if (", ia(), " != 0) {")
		s.depth++
	case sir.Else:
		s.depth--
		s.line("} else {")
		s.depth++
	case sir.EndIf:
		s.depth--
		s.line("}")
	case sir.Loop:
		k := itoa(s.loops)
		s.loops++
		s.line("{")
		s.depth++
		s.line("int _l", k, " = 0;")
		s.line("while (true) {")
		s.depth++
		s.line("_l", k, "++;")
		s.line("_it++;")
		s.line("if (_l", k, " > ", itoa(s.g.opts.MaxLoopIterations), " || _it > ", itoa(s.g.opts.MaxTotalIterations), ") break;")
	case sir.EndLoop:
		s.depth--
		s.line("}")
		s.depth--
		s.line("}")
	case sir.Break:
		s.line("break;")
	case sir.Continue:
		s.line("continue;")
	case sir.Discard:
		if !s.frag {
			s.fail(fmt.Errorf("%w: discard in the vertex stage", ErrInvalid))
			return
		}
		s.line("discard;")
	case sir.Ret:
		s.line("return;")
	default:
		s.fail(fmt.Errorf("%w: opcode %d", ErrInvalid, in.Op))
	}
	if s.depth < 0 {
		s.fail(fmt.Errorf("%w: unbalanced control flow", ErrInvalid))
		s.depth = 0
	}
}

// array prints a dynamically indexed local array access.
func (s *stageGen) array(in *sir.Inst) {
	if int64(in.Imm) >= int64(len(s.p.Arrays)) {
		s.fail(fmt.Errorf("%w: array %d", ErrInvalid, in.Imm))
		return
	}
	a := s.p.Arrays[in.Imm]
	idx := "_a" + itoa(int(in.Imm)) + "[clamp(" + s.i(in.A) + ", 0, " + itoa(a.Len-1) + ")]"
	switch in.Op {
	case sir.FLoadA:
		s.line(s.f(in.Dst), " = ", idx, ";")
	case sir.ILoadA:
		s.line(s.i(in.Dst), " = ", idx, ";")
	case sir.FStoreA:
		s.line(idx, " = ", s.f(in.B), ";")
	case sir.IStoreA:
		s.line(idx, " = ", s.i(in.B), ";")
	}
}

// uniform prints a default-block uniform load.
func (s *stageGen) uniform(in *sir.Inst) {
	var w string
	switch in.Op {
	case sir.FLoadU, sir.ILoadU:
		w = "_u[" + itoa(int(in.Imm>>2)) + "]" + swz[in.Imm&3]
	default:
		s.help["_uw"] = true
		w = "_uw(" + itoa(int(in.Imm)) + " + clamp(" + s.i(in.A) + ", 0, " + itoa(int(in.Imm2)-1) + "))"
	}
	if in.Op == sir.FLoadU || in.Op == sir.FLoadUX {
		s.line(s.f(in.Dst), " = uintBitsToFloat(", w, ");")
	} else {
		s.line(s.i(in.Dst), " = int(", w, ");")
	}
}

// block prints a uniform-block load: reads outside [0, Size) return 0.
func (s *stageGen) block(in *sir.Inst) {
	if int64(in.Imm) >= int64(len(s.blk)) {
		s.fail(fmt.Errorf("%w: block %d", ErrInvalid, in.Imm))
		return
	}
	k := s.blk[in.Imm]
	size := s.p.Blocks[in.Imm].Size
	s.usedB[k] = max(s.usedB[k], size)
	off := int64(in.Imm2)
	var w string
	switch {
	case off > maxBlockOff:
		s.fail(fmt.Errorf("%w: uniform block offset %d", ErrUnsupported, off))
		return
	case in.A == sir.NoReg:
		if off%4 != 0 {
			s.fail(fmt.Errorf("%w: unaligned uniform block offset %d", ErrUnsupported, off))
			return
		}
		if off+4 <= int64(size) {
			w = "_b" + itoa(k) + "._d[" + itoa(int(off>>4)) + "]" + swz[off>>2&3]
		} else {
			w = "0u"
		}
	default:
		s.help["_rb"+itoa(k)] = true
		w = "_rb" + itoa(k) + "(" + s.i(in.A) + ", " + itoa(int(off)) + ")"
	}
	if in.Op == sir.FLoadB {
		s.line(s.f(in.Dst), " = uintBitsToFloat(", w, ");")
	} else {
		s.line(s.i(in.Dst), " = int(", w, ");")
	}
}
