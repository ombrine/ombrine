package sir

// Operand signatures of the opcodes (the semantics of the Op comments in
// ir.go, as tables for Verify and the optimiser).

type opnd uint8

const (
	oN    opnd = iota // unused
	oF                // F register
	oI                // I register
	oIopt             // I register or NoReg
)

type immKind uint8

const (
	immNone   immKind = iota
	immBits           // FConst/IConst value
	immComp           // 0 or 1 (unpack component)
	immArrayF         // index of an F array
	immArrayI         // index of an I array
	immUWord          // uniform word (Imm < UniformWords)
	immUWordX         // Imm + Imm2 <= UniformWords, Imm2 >= 1
	immBlock          // block index; Imm2 byte offset
	immTexOp          // TexOps index
)

type opKind uint8

const (
	kPure    opKind = iota // value of operands only (lane-local)
	kUniform               // reads uniform storage (lane-invariant when operands are)
	kDeriv                 // cross-lane (quad) derivative
	kLoadA                 // array load
	kStoreA                // array store (no Dst)
	kTex                   // texture op
	kCtrl                  // control flow
	kNop
)

type opSig struct {
	name       string
	dst        opnd
	a, b, c    opnd
	imm        immKind
	kind       opKind
	fragOnly   bool
	commutes   bool // A and B may be swapped
}

func sigFF(n string) opSig    { return opSig{name: n, dst: oF, a: oF, b: oF} }
func sigFFc(n string) opSig   { return opSig{name: n, dst: oF, a: oF, b: oF, commutes: true} }
func sigF(n string) opSig     { return opSig{name: n, dst: oF, a: oF} }
func sigFFF(n string) opSig   { return opSig{name: n, dst: oF, a: oF, b: oF, c: oF} }
func sigII(n string) opSig    { return opSig{name: n, dst: oI, a: oI, b: oI} }
func sigIIc(n string) opSig   { return opSig{name: n, dst: oI, a: oI, b: oI, commutes: true} }
func sigI(n string) opSig     { return opSig{name: n, dst: oI, a: oI} }
func sigIII(n string) opSig   { return opSig{name: n, dst: oI, a: oI, b: oI, c: oI} }
func sigCmpF(n string) opSig  { return opSig{name: n, dst: oI, a: oF, b: oF} }
func sigCmpFc(n string) opSig { return opSig{name: n, dst: oI, a: oF, b: oF, commutes: true} }
func sigCtl(n string) opSig   { return opSig{name: n, kind: kCtrl} }

var opSigs = [NumOps]opSig{
	Nop:    {name: "Nop", kind: kNop},
	FMov:   sigF("FMov"),
	IMov:   sigI("IMov"),
	FConst: {name: "FConst", dst: oF, imm: immBits},
	IConst: {name: "IConst", dst: oI, imm: immBits},
	FSel:   {name: "FSel", dst: oF, a: oI, b: oF, c: oF},
	ISel:   sigIII("ISel"),

	FAdd:   sigFFc("FAdd"),
	FSub:   sigFF("FSub"),
	FMul:   sigFFc("FMul"),
	FDiv:   sigFF("FDiv"),
	FMin:   sigFF("FMin"),
	FMax:   sigFF("FMax"),
	FMod:   sigFF("FMod"),
	FPow:   sigFF("FPow"),
	FAtan2: sigFF("FAtan2"),
	FStep:  sigFF("FStep"),

	FNeg:       sigF("FNeg"),
	FAbs:       sigF("FAbs"),
	FSign:      sigF("FSign"),
	FFloor:     sigF("FFloor"),
	FCeil:      sigF("FCeil"),
	FFract:     sigF("FFract"),
	FTrunc:     sigF("FTrunc"),
	FRound:     sigF("FRound"),
	FRoundEven: sigF("FRoundEven"),
	FSqrt:      sigF("FSqrt"),
	FInvSqrt:   sigF("FInvSqrt"),
	FExp:       sigF("FExp"),
	FExp2:      sigF("FExp2"),
	FLog:       sigF("FLog"),
	FLog2:      sigF("FLog2"),
	FSin:       sigF("FSin"),
	FCos:       sigF("FCos"),
	FTan:       sigF("FTan"),
	FAsin:      sigF("FAsin"),
	FAcos:      sigF("FAcos"),
	FAtan:      sigF("FAtan"),
	FSinh:      sigF("FSinh"),
	FCosh:      sigF("FCosh"),
	FTanh:      sigF("FTanh"),
	FAsinh:     sigF("FAsinh"),
	FAcosh:     sigF("FAcosh"),
	FAtanh:     sigF("FAtanh"),

	FMad:        sigFFF("FMad"),
	FClamp:      sigFFF("FClamp"),
	FMix:        sigFFF("FMix"),
	FSmoothstep: sigFFF("FSmoothstep"),

	FDdx:    {name: "FDdx", dst: oF, a: oF, kind: kDeriv, fragOnly: true},
	FDdy:    {name: "FDdy", dst: oF, a: oF, kind: kDeriv, fragOnly: true},
	FFwidth: {name: "FFwidth", dst: oF, a: oF, kind: kDeriv, fragOnly: true},

	FEq:    sigCmpFc("FEq"),
	FNe:    sigCmpFc("FNe"),
	FLt:    sigCmpF("FLt"),
	FLe:    sigCmpF("FLe"),
	FGt:    sigCmpF("FGt"),
	FGe:    sigCmpF("FGe"),
	FIsNan: {name: "FIsNan", dst: oI, a: oF},
	FIsInf: {name: "FIsInf", dst: oI, a: oF},

	IAdd: sigIIc("IAdd"),
	ISub: sigII("ISub"),
	IMul: sigIIc("IMul"),
	IDiv: sigII("IDiv"),
	UDiv: sigII("UDiv"),
	IMod: sigII("IMod"),
	UMod: sigII("UMod"),
	IMin: sigIIc("IMin"),
	IMax: sigIIc("IMax"),
	UMin: sigIIc("UMin"),
	UMax: sigIIc("UMax"),
	IAnd: sigIIc("IAnd"),
	IOr:  sigIIc("IOr"),
	IXor: sigIIc("IXor"),
	IShl: sigII("IShl"),
	IShr: sigII("IShr"),
	UShr: sigII("UShr"),

	INeg:  sigI("INeg"),
	IAbs:  sigI("IAbs"),
	ISign: sigI("ISign"),
	INot:  sigI("INot"),
	BNot:  sigI("BNot"),

	IClamp: sigIII("IClamp"),
	UClamp: sigIII("UClamp"),

	IEq: sigIIc("IEq"),
	INe: sigIIc("INe"),
	ILt: sigII("ILt"),
	ILe: sigII("ILe"),
	IGt: sigII("IGt"),
	IGe: sigII("IGe"),
	ULt: sigII("ULt"),
	ULe: sigII("ULe"),
	UGt: sigII("UGt"),
	UGe: sigII("UGe"),

	IToF:  {name: "IToF", dst: oF, a: oI},
	UToF:  {name: "UToF", dst: oF, a: oI},
	FToI:  {name: "FToI", dst: oI, a: oF},
	FToU:  {name: "FToU", dst: oI, a: oF},
	FBits: {name: "FBits", dst: oI, a: oF},
	BitsF: {name: "BitsF", dst: oF, a: oI},

	PackSnorm2x16:   {name: "PackSnorm2x16", dst: oI, a: oF, b: oF},
	PackUnorm2x16:   {name: "PackUnorm2x16", dst: oI, a: oF, b: oF},
	PackHalf2x16:    {name: "PackHalf2x16", dst: oI, a: oF, b: oF},
	UnpackSnorm2x16: {name: "UnpackSnorm2x16", dst: oF, a: oI, imm: immComp},
	UnpackUnorm2x16: {name: "UnpackUnorm2x16", dst: oF, a: oI, imm: immComp},
	UnpackHalf2x16:  {name: "UnpackHalf2x16", dst: oF, a: oI, imm: immComp},

	FLoadA:  {name: "FLoadA", dst: oF, a: oI, imm: immArrayF, kind: kLoadA},
	ILoadA:  {name: "ILoadA", dst: oI, a: oI, imm: immArrayI, kind: kLoadA},
	FStoreA: {name: "FStoreA", a: oI, b: oF, imm: immArrayF, kind: kStoreA},
	IStoreA: {name: "IStoreA", a: oI, b: oI, imm: immArrayI, kind: kStoreA},

	FLoadU:  {name: "FLoadU", dst: oF, imm: immUWord, kind: kUniform},
	ILoadU:  {name: "ILoadU", dst: oI, imm: immUWord, kind: kUniform},
	FLoadUX: {name: "FLoadUX", dst: oF, a: oI, imm: immUWordX, kind: kUniform},
	ILoadUX: {name: "ILoadUX", dst: oI, a: oI, imm: immUWordX, kind: kUniform},

	FLoadB: {name: "FLoadB", dst: oF, a: oIopt, imm: immBlock, kind: kUniform},
	ILoadB: {name: "ILoadB", dst: oI, a: oIopt, imm: immBlock, kind: kUniform},

	Tex: {name: "Tex", imm: immTexOp, kind: kTex},

	If:       {name: "If", a: oI, kind: kCtrl},
	Else:     sigCtl("Else"),
	EndIf:    sigCtl("EndIf"),
	Loop:     sigCtl("Loop"),
	EndLoop:  sigCtl("EndLoop"),
	Break:    sigCtl("Break"),
	Continue: sigCtl("Continue"),
	Discard:  {name: "Discard", kind: kCtrl, fragOnly: true},
	Ret:      sigCtl("Ret"),
}

func (o Op) String() string {
	if o < NumOps && opSigs[o].name != "" {
		return opSigs[o].name
	}
	return "Op?"
}

// operands returns the operand kinds of A, B, C.
func (s *opSig) operands() [3]opnd { return [3]opnd{s.a, s.b, s.c} }

func fileOf(o opnd) File {
	if o == oF {
		return FileF
	}
	return FileI
}
