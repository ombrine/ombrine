package glsl

import (
	"fmt"

	"browser/webgl/sir"
)

// slot is one scalar value during lowering: a constant or a register.
type slot struct {
	f sir.File
	k bool   // constant
	c uint32 // constant bits
	r sir.Reg
}

type val []slot

func kF(f float32) slot { return slot{f: sir.FileF, k: true, c: f32bits(f)} }
func kI(i int32) slot   { return slot{f: sir.FileI, k: true, c: uint32(i)} }
func kU(u uint32) slot  { return slot{f: sir.FileI, k: true, c: u} }

// notConst is panicked by a constant-only builder when a value is not a
// compile-time constant.
type notConst struct{}

// tooBig is panicked when the program exceeds the instruction budget.
type tooBig struct{}

// builder accumulates sir instructions.
type builder struct {
	constOnly bool
	code      []sir.Inst
	nF, nI    int
	maxCode   int
	pool      map[[2]uint32]sir.Reg
	poolOrder [][2]uint32
	nesting   int
	maxNest   int
}

func newBuilder(maxCode int) *builder {
	return &builder{maxCode: maxCode, pool: map[[2]uint32]sir.Reg{}}
}

func (b *builder) reg(f sir.File) sir.Reg {
	if f == sir.FileF {
		b.nF++
		if b.nF > 1<<16 {
			panic(tooBig{})
		}
		return sir.Reg(b.nF - 1)
	}
	b.nI++
	if b.nI > 1<<16 {
		panic(tooBig{})
	}
	return sir.Reg(b.nI - 1)
}

func (b *builder) emit(in sir.Inst) {
	if b.constOnly {
		panic(notConst{})
	}
	if len(b.code) >= b.maxCode {
		panic(tooBig{})
	}
	switch in.Op {
	case sir.If, sir.Loop:
		b.nesting++
		if b.nesting > b.maxNest {
			b.maxNest = b.nesting
		}
	case sir.EndIf, sir.EndLoop:
		b.nesting--
	}
	b.code = append(b.code, in)
}

// rr returns a register holding the slot's value (constants come from a
// pool initialised in the prologue).
func (b *builder) rr(s slot) sir.Reg {
	if !s.k {
		return s.r
	}
	if b.constOnly {
		panic(notConst{})
	}
	key := [2]uint32{uint32(s.f), s.c}
	if r, ok := b.pool[key]; ok {
		return r
	}
	r := b.reg(s.f)
	b.pool[key] = r
	b.poolOrder = append(b.poolOrder, key)
	return r
}

// op emits (or folds) an operation.
func (b *builder) op(op sir.Op, args ...slot) slot {
	return b.opImm(op, 0, args...)
}

func (b *builder) opImm(op sir.Op, imm uint32, args ...slot) slot {
	sig := opSigs[op]
	if !sig.known {
		panic(fmt.Sprintf("glsl: op %v has no signature", op))
	}
	allK := sig.pure
	for _, a := range args {
		if !a.k {
			allK = false
		}
	}
	if allK {
		var v [3]uint32
		for i, a := range args {
			v[i] = a.c
		}
		return slot{f: sig.dst, k: true, c: evalOp(op, imm, v[0], v[1], v[2])}
	}
	if b.constOnly {
		panic(notConst{})
	}
	in := sir.Inst{Op: op, A: sir.NoReg, B: sir.NoReg, C: sir.NoReg, Imm: imm}
	for i, a := range args {
		r := b.rr(a)
		switch i {
		case 0:
			in.A = r
		case 1:
			in.B = r
		case 2:
			in.C = r
		}
	}
	in.Dst = b.reg(sig.dst)
	b.emit(in)
	return slot{f: sig.dst, r: in.Dst}
}

// mov copies src into the fixed register dst (file f).
func (b *builder) mov(f sir.File, dst sir.Reg, src slot) {
	if b.constOnly {
		panic(notConst{})
	}
	if src.k {
		op := sir.FConst
		if f == sir.FileI {
			op = sir.IConst
		}
		b.emit(sir.Inst{Op: op, Dst: dst, A: sir.NoReg, B: sir.NoReg, C: sir.NoReg, Imm: src.c})
		return
	}
	if src.r == dst {
		return
	}
	op := sir.FMov
	if f == sir.FileI {
		op = sir.IMov
	}
	b.emit(sir.Inst{Op: op, Dst: dst, A: src.r, B: sir.NoReg, C: sir.NoReg})
}

// ctl emits a control instruction.
func (b *builder) ctl(op sir.Op, a ...slot) {
	in := sir.Inst{Op: op, Dst: sir.NoReg, A: sir.NoReg, B: sir.NoReg, C: sir.NoReg}
	if len(a) > 0 {
		in.A = b.rr(a[0])
	}
	b.emit(in)
}

// finish returns the code with the constant pool prologue.
func (b *builder) finish() []sir.Inst {
	out := make([]sir.Inst, 0, len(b.poolOrder)+len(b.code))
	for _, k := range b.poolOrder {
		op := sir.FConst
		if sir.File(k[0]) == sir.FileI {
			op = sir.IConst
		}
		out = append(out, sir.Inst{Op: op, Dst: b.pool[k], A: sir.NoReg, B: sir.NoReg, C: sir.NoReg, Imm: k[1]})
	}
	return append(out, b.code...)
}

// ---- helpers on slots ----

func (b *builder) fadd(x, y slot) slot { return b.op(sir.FAdd, x, y) }
func (b *builder) fmul(x, y slot) slot { return b.op(sir.FMul, x, y) }
func (b *builder) fsub(x, y slot) slot { return b.op(sir.FSub, x, y) }
func (b *builder) iadd(x, y slot) slot {
	if y.k && y.c == 0 {
		return x
	}
	if x.k && x.c == 0 {
		return y
	}
	return b.op(sir.IAdd, x, y)
}
func (b *builder) imul(x, y slot) slot {
	if y.k && y.c == 1 {
		return x
	}
	if y.k && y.c == 0 {
		return kI(0)
	}
	return b.op(sir.IMul, x, y)
}

// sel selects between two slots of the same file.
func (b *builder) sel(cond, x, y slot) slot {
	if x.f == sir.FileF {
		return b.op(sir.FSel, cond, x, y)
	}
	return b.op(sir.ISel, cond, x, y)
}
