package sir

import "math"

// Builder assembles Programs by hand (tests, benchmarks, small built-in
// shaders of other packages). It does no validation: run Verify or
// Prepare on the result.
type Builder struct {
	P Program
}

// NewBuilder starts a Program for stage (GLSL ES version 300).
func NewBuilder(stage Stage) *Builder {
	return &Builder{P: Program{Stage: stage, Version: 300}}
}

// F returns a new F register.
func (b *Builder) F() Reg { b.P.NumF++; return Reg(b.P.NumF - 1) }

// I returns a new I register.
func (b *Builder) I() Reg { b.P.NumI++; return Reg(b.P.NumI - 1) }

// New returns a new register of file f.
func (b *Builder) New(f File) Reg {
	if f == FileF {
		return b.F()
	}
	return b.I()
}

// Emit appends op with a new destination register (in the file of the
// op's signature) and returns it. Missing operands may be NoReg.
func (b *Builder) Emit(op Op, a, c1, c2 Reg) Reg {
	s := &opSigs[op]
	d := NoReg
	if s.dst != oN {
		d = b.New(fileOf(s.dst))
	}
	b.P.Code = append(b.P.Code, Inst{Op: op, Dst: d, A: a, B: c1, C: c2})
	return d
}

// EmitTo appends op writing dst (an existing register: a variable).
func (b *Builder) EmitTo(op Op, dst, a, c1, c2 Reg) {
	b.P.Code = append(b.P.Code, Inst{Op: op, Dst: dst, A: a, B: c1, C: c2})
}

// EmitImm appends op with immediates and a new destination.
func (b *Builder) EmitImm(op Op, a Reg, imm, imm2 uint32) Reg {
	s := &opSigs[op]
	d := NoReg
	if s.dst != oN {
		d = b.New(fileOf(s.dst))
	}
	b.P.Code = append(b.P.Code, Inst{Op: op, Dst: d, A: a, B: NoReg, C: NoReg, Imm: imm, Imm2: imm2})
	return d
}

// Raw appends an instruction as is.
func (b *Builder) Raw(in Inst) { b.P.Code = append(b.P.Code, in) }

// FConst returns a new register holding v.
func (b *Builder) FConst(v float32) Reg { return b.EmitImm(FConst, NoReg, math.Float32bits(v), 0) }

// IConst returns a new register holding v.
func (b *Builder) IConst(v int32) Reg { return b.EmitImm(IConst, NoReg, uint32(v), 0) }

// Ctl appends a control-flow instruction without operands (Else, EndIf,
// Loop, EndLoop, Break, Continue, Discard, Ret).
func (b *Builder) Ctl(op Op) { b.Raw(Inst{Op: op, Dst: NoReg, A: NoReg, B: NoReg, C: NoReg}) }

// If appends If on the I register c.
func (b *Builder) If(c Reg) { b.Raw(Inst{Op: If, Dst: NoReg, A: c, B: NoReg, C: NoReg}) }

// Input declares an input variable of n components and returns its
// registers.
func (b *Builder) Input(name string, t Type, f File, n int, bi Builtin) []Reg {
	v := Var{Name: name, Type: t, Location: len(b.P.Inputs), Builtin: bi, File: f}
	for k := 0; k < n; k++ {
		v.Regs = append(v.Regs, b.New(f))
	}
	b.P.Inputs = append(b.P.Inputs, v)
	return v.Regs
}

// Output declares an output variable of n components and returns its
// registers (write them with EmitTo).
func (b *Builder) Output(name string, t Type, f File, n int, bi Builtin, loc int) []Reg {
	v := Var{Name: name, Type: t, Location: loc, Builtin: bi, File: f}
	for k := 0; k < n; k++ {
		v.Regs = append(v.Regs, b.New(f))
	}
	b.P.Outputs = append(b.P.Outputs, v)
	return v.Regs
}

// Uniform declares a uniform of words 32-bit words and returns its first
// word.
func (b *Builder) Uniform(name string, t Type, words int) int {
	off := b.P.UniformWords
	b.P.Uniforms = append(b.P.Uniforms, Uniform{Name: name, Type: t, Offset: off, Stride: words})
	b.P.UniformWords += words
	return off
}

// LoadU loads uniform word w into a new register of file f.
func (b *Builder) LoadU(f File, w int) Reg {
	if f == FileF {
		return b.EmitImm(FLoadU, NoReg, uint32(w), 0)
	}
	return b.EmitImm(ILoadU, NoReg, uint32(w), 0)
}

// Sampler declares a sampler uniform and returns its slot.
func (b *Builder) Sampler(name string, t Type) int {
	w := b.Uniform(name, t, 1)
	b.P.Samplers = append(b.P.Samplers, Sampler{Name: name, Type: t, Word: w})
	return len(b.P.Samplers) - 1
}

// Array declares a local array and returns its id.
func (b *Builder) Array(f File, n int) uint32 {
	b.P.Arrays = append(b.P.Arrays, Array{File: f, Len: n})
	return uint32(len(b.P.Arrays) - 1)
}

// Block declares a uniform block and returns its index.
func (b *Builder) Block(name string, size int) uint32 {
	b.P.Blocks = append(b.P.Blocks, Block{Name: name, Size: size})
	return uint32(len(b.P.Blocks) - 1)
}

// NewTexOp returns a TexOp of kind on sampler slot with every optional
// register NoReg (set Coord, Lod, ... as needed).
func NewTexOp(kind TexKind, slot int) TexOp {
	return TexOp{Kind: kind, Sampler: slot, SampIdx: NoReg, Ref: NoReg, Lod: NoReg,
		Dst: [4]Reg{NoReg, NoReg, NoReg, NoReg}}
}

// Tex appends a texture instruction for t (start from NewTexOp). Dst
// registers left NoReg are allocated; DstF is set from the sampler type.
// The destinations are returned.
func (b *Builder) Tex(t TexOp) [4]Reg {
	sh := shapeOf(b.P.Samplers[t.Sampler].Type)
	t.DstF = FileF
	if sh.integer || t.Kind == TexSize {
		t.DstF = FileI
	}
	for k := range t.Dst {
		if t.Dst[k] == NoReg {
			t.Dst[k] = b.New(t.DstF)
		}
	}
	b.P.TexOps = append(b.P.TexOps, t)
	b.Raw(Inst{Op: Tex, Dst: NoReg, A: NoReg, B: NoReg, C: NoReg, Imm: uint32(len(b.P.TexOps) - 1)})
	return t.Dst
}

// Program returns the built program.
func (b *Builder) Program() *Program { return &b.P }
