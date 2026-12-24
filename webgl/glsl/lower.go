package glsl

import (
	"browser/webgl/sir"
)

// Lowering of a checked translation unit to sir: scalarisation, inlining,
// storage assignment, index clamping.

type storeKind uint8

const (
	skRegs storeKind = iota
	skArray
	skUniform
	skBlock
	skAlias
)

type varStore struct {
	kind   storeKind
	regs   []slot // skRegs
	arr    [2]int // skArray: array id per file (-1 none)
	uoff   int    // skUniform: first word
	uwords int    // skUniform: words of the variable
	sbase  int    // skUniform: first sampler slot (-1 none)
	scnt   int    // sampler slots of the variable
	blk    int    // skBlock: first block index
	boff   int    // skBlock: byte offset of an instance-less member
	rm     bool
	member bool // skBlock: the variable is an instance-less member
	alias  *ref
	v      *variable
}

type dynTerm struct {
	idx slot // clamped index (I)
	n   int  // index range
	su  int
	sf  [2]int
	ss  int
	sb  int
}

// ref is an access path to (part of) a variable.
type ref struct {
	vs    *varStore
	t     Type
	u     int
	fo    [2]int
	s     int
	b     int
	blk   int
	rm    bool
	colRM bool
	dyn   []dynTerm
	comps []int // selected leaves of ct (swizzle), nil: all
	ct    Type  // the vector type comps index into
	dsel  *slot // dynamic selection among comps
}

type breakable struct {
	isSwitch  bool
	contFlag  sir.Reg
	contUsed  bool
	hasReturn bool
}

type inlineCtx struct {
	fn        *function
	isMain    bool
	ret       val
	retFlag   slot
	hasFlag   bool
	loopDepth int
}

type lowerer struct {
	b           *builder
	u           *unit
	prog        *sir.Program
	lay         map[layoutKey]*tlayout
	stores      map[*variable]*varStore
	ctx         *inlineCtx
	brk         []*breakable
	link        *linkLayout
	retMemo     map[*stmt]bool
	callDepth   int
	err         string
	privScalars int
	vals        int // scalar slots of all values built so far (budget)
}

// maxLowerSlots bounds the total size of the values built while lowering
// one stage or folding the constants of one shader: unused huge
// expressions emit no code but would still allocate.
const maxLowerSlots = 1 << 22

func (l *lowerer) mkval(n int) val {
	l.vals += n
	if l.vals > maxLowerSlots {
		if l.b.constOnly {
			panic(notConst{})
		}
		panic(linkErr{"program too complex: expression values exceed the compiler budget"})
	}
	return make(val, n)
}

func newConstLowerer(cache map[layoutKey]*tlayout) *lowerer {
	b := newBuilder(0)
	b.constOnly = true
	return &lowerer{b: b, lay: cache, stores: map[*variable]*varStore{}}
}

func (l *lowerer) layout(t Type) *tlayout { return layoutOf(t, l.lay) }

// ---- constants ----

func (l *lowerer) constVal(t Type, cv []uint32) val {
	lay := l.layout(t)
	out := l.mkval(len(lay.leaves))
	for i, lf := range lay.leaves {
		var c uint32
		if i < len(cv) {
			c = cv[i]
		}
		out[i] = slot{f: lf.file, k: true, c: c}
	}
	return out
}

// ---- storage ----

// localStore returns (creating) the storage of a local/global/param.
func (l *lowerer) localStore(v *variable) *varStore {
	if vs := l.stores[v]; vs != nil {
		return vs
	}
	lay := l.layout(v.t)
	vs := &varStore{v: v, arr: [2]int{-1, -1}, sbase: -1}
	iface := false
	switch v.storage {
	case sqVertexIn, sqVaryingIn, sqVaryingOut, sqFragOut, sqBuiltinIn, sqBuiltinOut:
		// Interface variables need registers (sir Var.Regs); dynamic
		// indices into them use select chains (they are small).
		iface = true
	}
	if v.dynIndex && v.t.isArray() && !iface {
		vs.kind = skArray
		for f := 0; f < 2; f++ {
			n := lay.size(sir.File(f))
			if n > 0 {
				l.privScalars += n
				if l.privScalars > l.u.limits().MaxPrivateScalars {
					panic(linkErr{"private variable storage limit exceeded"})
				}
				vs.arr[f] = len(l.prog.Arrays)
				l.prog.Arrays = append(l.prog.Arrays, sir.Array{File: sir.File(f), Len: n})
			}
		}
	} else {
		vs.kind = skRegs
		vs.regs = make([]slot, len(lay.leaves))
		for i, lf := range lay.leaves {
			vs.regs[i] = slot{f: lf.file, r: l.b.reg(lf.file)}
		}
	}
	l.stores[v] = vs
	return vs
}

func (l *lowerer) storeOf(v *variable) *varStore {
	if vs := l.stores[v]; vs != nil {
		return vs
	}
	switch v.storage {
	case sqUniform, sqBuiltinUniform:
		return l.uniformStore(v)
	case sqVertexIn, sqVaryingIn, sqVaryingOut, sqFragOut, sqBuiltinIn, sqBuiltinOut:
		// interface variables are set up front; an unknown one (e.g.
		// declared but not in the interface) gets plain registers.
		return l.localStore(v)
	}
	return l.localStore(v)
}

// zeroInit writes zero to every leaf of a variable.
func (l *lowerer) zeroInit(v *variable) {
	r := l.varRef(v)
	lay := l.layout(v.t)
	z := l.mkval(len(lay.leaves))
	for i, lf := range lay.leaves {
		z[i] = slot{f: lf.file, k: true}
	}
	l.write(r, z)
}

func (l *lowerer) varRef(v *variable) *ref {
	vs := l.storeOf(v)
	if vs.kind == skAlias {
		r := *vs.alias
		return &r
	}
	r := &ref{vs: vs, t: v.t, rm: vs.rm, blk: vs.blk}
	if vs.kind == skBlock && vs.member {
		r.b = vs.boff
	}
	return r
}

// ---- access paths ----

// access builds a ref for an expression (materialising rvalues).
func (l *lowerer) access(e *expr) *ref {
	if e.cv == nil {
		switch e.kind {
		case eVar:
			return l.varRef(e.v)
		case eIndex:
			return l.accessIndex(e)
		case eField:
			return l.accessField(e)
		case eSwizzle:
			r := l.access(e.args[0])
			l.forceStatic(r)
			if r.comps == nil {
				r.ct = r.t
			}
			comps := make([]int, len(e.swz))
			for i, k := range e.swz {
				if r.comps != nil {
					comps[i] = r.comps[k]
				} else {
					comps[i] = int(k)
				}
			}
			r.comps = comps
			r.t = e.t
			return r
		}
	}
	vals := l.expr(e)
	return &ref{vs: &varStore{kind: skRegs, regs: vals, arr: [2]int{-1, -1}, sbase: -1}, t: e.t}
}

// forceStatic resolves a pending dynamic selection by materialising.
func (l *lowerer) forceStatic(r *ref) {
	if r.dsel == nil {
		return
	}
	v := l.read(r)
	*r = ref{vs: &varStore{kind: skRegs, regs: v, arr: [2]int{-1, -1}, sbase: -1}, t: r.t}
}

func (l *lowerer) clampIndex(idx slot, isUint bool, n int) slot {
	if isUint {
		return l.b.op(sir.UMin, idx, kI(int32(n-1)))
	}
	return l.b.op(sir.IClamp, idx, kI(0), kI(int32(n-1)))
}

func (l *lowerer) accessIndex(e *expr) *ref {
	base := e.args[0]
	r := l.access(base)
	idxE := e.args[1]
	bt := base.t
	var idx slot
	isConst := idxE.cv != nil
	if isConst {
		idx = kI(int32(idxE.cv[0]))
	} else {
		iv := l.expr(idxE)
		idx = iv[0]
	}
	if r.comps != nil {
		// indexing a swizzled vector
		if isConst {
			r.comps = []int{r.comps[idx.c]}
		} else {
			l.forceStatic(r)
			c := l.clampIndex(idx, idxE.t.base == tUint, len(r.comps))
			r.dsel = &c
		}
		r.t = e.t
		return r
	}
	var t dynTerm
	switch {
	case bt.isArray():
		et := bt.elem()
		lay := l.layout(et)
		t = dynTerm{n: bt.arr, su: lay.nU, sf: [2]int{lay.nF, lay.nI}, ss: lay.nS}
		if bt.blk != nil {
			// block instance array: selects the block
			if isConst {
				r.blk += int(idx.c)
			}
			r.t = et
			return r
		}
		t.sb = std140ArrayStride(bt, r.rm)
	case bt.isMatrix():
		rows := int(bt.rows)
		t = dynTerm{n: int(bt.cols), su: rows, sf: [2]int{rows, 0}}
		if r.rm {
			t.sb = 4
		} else {
			t.sb = 16
		}
	default: // vector
		t = dynTerm{n: int(bt.rows), su: 1, ss: 0}
		t.sf[fileOf(bt.base)] = 1
		if r.colRM {
			t.sb = 16
		} else {
			t.sb = 4
		}
	}
	if isConst {
		k := int(idx.c)
		r.u += k * t.su
		r.fo[0] += k * t.sf[0]
		r.fo[1] += k * t.sf[1]
		r.s += k * t.ss
		r.b += k * t.sb
	} else {
		t.idx = l.clampIndex(idx, idxE.t.base == tUint, t.n)
		r.dyn = append(r.dyn, t)
	}
	if bt.isMatrix() && r.rm {
		r.colRM = true
	}
	r.t = e.t
	return r
}

func (l *lowerer) accessField(e *expr) *ref {
	base := e.args[0]
	r := l.access(base)
	bt := base.t
	if bt.blk != nil {
		offs, _ := blockMemberOffsets(bt.blk)
		m := bt.blk.members[e.field]
		r.b = offs[e.field]
		r.rm = m.rowMajor
		r.t = m.t
		return r
	}
	st := bt.st
	off := 0
	for i := 0; i < e.field; i++ {
		lay := l.layout(st.fields[i].t)
		r.u += lay.nU
		r.fo[0] += lay.nF
		r.fo[1] += lay.nI
		r.s += lay.nS
		fa, fs := std140InfoRM(st.fields[i].t, r.rm)
		off = roundUp(off, fa) + fs
	}
	fa, _ := std140InfoRM(st.fields[e.field].t, r.rm)
	r.b += roundUp(off, fa)
	r.t = e.t
	return r
}

// dynSum computes the dynamic part of an offset in a numbering
// (0: F, 1: I per-file, 2: unified, 3: sampler, 4: bytes).
func (l *lowerer) dynSum(r *ref, which int) slot {
	sum := kI(0)
	for _, t := range r.dyn {
		var s int
		switch which {
		case 0, 1:
			s = t.sf[which]
		case 2:
			s = t.su
		case 3:
			s = t.ss
		case 4:
			s = t.sb
		}
		if s == 0 {
			continue
		}
		sum = l.b.iadd(sum, l.b.imul(t.idx, kI(int32(s))))
	}
	return sum
}

// dynOffsets enumerates the possible unified dynamic offsets.
func dynOffsets(r *ref) []int {
	offs := []int{0}
	for _, t := range r.dyn {
		var n []int
		for _, o := range offs {
			for j := 0; j < t.n; j++ {
				n = append(n, o+j*t.su)
			}
		}
		offs = n
		if len(offs) > 4096 {
			panic(linkErr{"dynamic indexing too complex"})
		}
	}
	return offs
}

// selected returns the leaf indices of r.t selected by r.
func (l *lowerer) selected(r *ref) ([]lleaf, []int) {
	lay := l.layout(r.t)
	if r.comps == nil {
		idx := make([]int, len(lay.leaves))
		for i := range idx {
			idx[i] = i
		}
		return lay.leaves, idx
	}
	return l.layout(r.ct).leaves, r.comps
}

func (l *lowerer) blockLeafOffsets(r *ref) []int {
	t := r.t
	if r.comps != nil {
		t = r.ct
	}
	if r.colRM && t.isVector() {
		o := make([]int, t.rows)
		for i := range o {
			o[i] = i * 16
		}
		return o
	}
	return std140Leaves(t, r.rm, 0, nil)
}

// read loads the value of a ref.
func (l *lowerer) read(r *ref) val {
	if r.dsel != nil {
		rr := *r
		rr.dsel = nil
		all := l.read(&rr)
		out := all[0]
		for k := 1; k < len(all); k++ {
			c := l.b.op(sir.IEq, *r.dsel, kI(int32(k)))
			out = l.b.sel(c, all[k], out)
		}
		return val{out}
	}
	leaves, sel := l.selected(r)
	out := l.mkval(len(sel))
	vs := r.vs
	var boffs []int
	if vs.kind == skBlock {
		boffs = l.blockLeafOffsets(r)
	}
	var dynU slot
	var offs []int
	if len(r.dyn) > 0 && vs.kind == skRegs {
		dynU = l.dynSum(r, 2)
		offs = dynOffsets(r)
	}
	for i, k := range sel {
		lf := leaves[k]
		switch vs.kind {
		case skRegs:
			pos := r.u + lf.u
			if len(r.dyn) == 0 {
				out[i] = vs.regs[pos]
				continue
			}
			var v slot
			first := true
			for _, o := range offs {
				if pos+o >= len(vs.regs) {
					continue
				}
				if first {
					v = vs.regs[pos+o]
					first = false
					continue
				}
				c := l.b.op(sir.IEq, dynU, kI(int32(o)))
				v = l.b.sel(c, vs.regs[pos+o], v)
			}
			out[i] = v
		case skArray:
			f := lf.file
			idx := l.b.iadd(kI(int32(r.fo[f]+lf.fi)), l.dynSum(r, int(f)))
			op := sir.FLoadA
			if f == sir.FileI {
				op = sir.ILoadA
			}
			out[i] = l.b.opImm(op, uint32(vs.arr[f]), idx)
		case skUniform:
			word := r.u + lf.u
			if len(r.dyn) == 0 {
				op := sir.FLoadU
				if lf.file == sir.FileI {
					op = sir.ILoadU
				}
				dst := l.b.reg(lf.file)
				l.b.emit(sir.Inst{Op: op, Dst: dst, A: sir.NoReg, B: sir.NoReg, C: sir.NoReg, Imm: uint32(vs.uoff + word)})
				out[i] = slot{f: lf.file, r: dst}
				continue
			}
			idx := l.b.iadd(kI(int32(word)), l.dynSum(r, 2))
			op := sir.FLoadUX
			if lf.file == sir.FileI {
				op = sir.ILoadUX
			}
			dst := l.b.reg(lf.file)
			l.b.emit(sir.Inst{Op: op, Dst: dst, A: l.b.rr(idx), B: sir.NoReg, C: sir.NoReg, Imm: uint32(vs.uoff), Imm2: uint32(vs.uwords)})
			out[i] = slot{f: lf.file, r: dst}
		case skBlock:
			static := r.b + boffs[k]
			a := sir.NoReg
			if len(r.dyn) > 0 {
				a = l.b.rr(l.dynSum(r, 4))
			}
			op := sir.FLoadB
			if lf.file == sir.FileI {
				op = sir.ILoadB
			}
			dst := l.b.reg(lf.file)
			l.b.emit(sir.Inst{Op: op, Dst: dst, A: a, B: sir.NoReg, C: sir.NoReg, Imm: uint32(r.blk), Imm2: uint32(static)})
			s := slot{f: lf.file, r: dst}
			if lf.base == tBool {
				s = l.b.op(sir.INe, s, kI(0))
			}
			out[i] = s
		}
	}
	return out
}

// write stores a value through a ref.
func (l *lowerer) write(r *ref, v val) {
	if r.dsel != nil {
		rr := *r
		rr.dsel = nil
		cur := l.read(&rr)
		nv := l.mkval(len(cur))
		for k := range cur {
			c := l.b.op(sir.IEq, *r.dsel, kI(int32(k)))
			nv[k] = l.b.sel(c, v[0], cur[k])
		}
		l.write(&rr, nv)
		return
	}
	leaves, sel := l.selected(r)
	vs := r.vs
	if vs.v != nil {
		switch vs.v.builtin {
		case sir.PointSize:
			v = val{l.b.op(sir.FMin, l.b.op(sir.FMax, kF(1), v[0]), kF(1024))}
		case sir.FragDepth:
			v = val{l.b.op(sir.FMin, l.b.op(sir.FMax, kF(0), v[0]), kF(1))}
		}
	}
	var dynU slot
	var offs []int
	if len(r.dyn) > 0 && vs.kind == skRegs {
		dynU = l.dynSum(r, 2)
		offs = dynOffsets(r)
	}
	for i, k := range sel {
		if i >= len(v) {
			break
		}
		lf := leaves[k]
		switch vs.kind {
		case skRegs:
			pos := r.u + lf.u
			if len(r.dyn) == 0 {
				if pos < len(vs.regs) && !vs.regs[pos].k {
					l.b.mov(lf.file, vs.regs[pos].r, v[i])
				}
				continue
			}
			for _, o := range offs {
				if pos+o >= len(vs.regs) || vs.regs[pos+o].k {
					continue
				}
				c := l.b.op(sir.IEq, dynU, kI(int32(o)))
				nv := l.b.sel(c, v[i], vs.regs[pos+o])
				l.b.mov(lf.file, vs.regs[pos+o].r, nv)
			}
		case skArray:
			f := lf.file
			idx := l.b.iadd(kI(int32(r.fo[f]+lf.fi)), l.dynSum(r, int(f)))
			op := sir.FStoreA
			if f == sir.FileI {
				op = sir.IStoreA
			}
			l.b.emit(sir.Inst{Op: op, Dst: sir.NoReg, A: l.b.rr(idx), B: l.b.rr(v[i]), C: sir.NoReg, Imm: uint32(vs.arr[f])})
		default:
			panic(linkErr{"internal error: write to read-only storage"})
		}
	}
}

// ---- expressions ----

func (l *lowerer) expr(e *expr) val {
	if e.cv != nil {
		return l.constVal(e.t, e.cv)
	}
	switch e.kind {
	case eVar, eIndex, eField, eSwizzle:
		if e.t.containsSampler() {
			return nil
		}
		return l.read(l.access(e))
	case eBinary:
		return l.binary(e)
	case eUnary:
		return l.unary(e)
	case eAssign:
		return l.assign(e)
	case eTernary:
		return l.ternary(e)
	case eComma:
		l.expr(e.args[0])
		return l.expr(e.args[1])
	case eCall:
		return l.inlineCall(e)
	case eBuiltin:
		return l.builtin(e)
	case eConstruct:
		return l.construct(e)
	}
	return nil
}

func (l *lowerer) tempRegs(t Type) val {
	lay := l.layout(t)
	out := l.mkval(len(lay.leaves))
	for i, lf := range lay.leaves {
		out[i] = slot{f: lf.file, r: l.b.reg(lf.file)}
	}
	return out
}

func (l *lowerer) movVal(dst, src val) {
	for i := range dst {
		if i < len(src) {
			l.b.mov(dst[i].f, dst[i].r, src[i])
		}
	}
}

func (l *lowerer) ternary(e *expr) val {
	c := l.expr(e.args[0])[0]
	if c.k {
		if c.c != 0 {
			return l.expr(e.args[1])
		}
		return l.expr(e.args[2])
	}
	if !e.args[1].sideEffects() && !e.args[2].sideEffects() && e.args[1].depth+e.args[2].depth < 24 {
		a := l.expr(e.args[1])
		b := l.expr(e.args[2])
		out := l.mkval(len(a))
		for i := range a {
			out[i] = l.b.sel(c, a[i], b[i])
		}
		return out
	}
	res := l.tempRegs(e.t)
	l.b.ctl(sir.If, c)
	l.movVal(res, l.expr(e.args[1]))
	l.b.ctl(sir.Else)
	l.movVal(res, l.expr(e.args[2]))
	l.b.ctl(sir.EndIf)
	return res
}

func broadcast(v val, n int) val {
	if len(v) == 1 && n > 1 {
		out := make(val, n)
		for i := range out {
			out[i] = v[0]
		}
		return out
	}
	return v
}

func (l *lowerer) arith(op string, base baseType, a, b slot) slot {
	bl := l.b
	if base == tFloat {
		switch op {
		case "+":
			return bl.op(sir.FAdd, a, b)
		case "-":
			return bl.op(sir.FSub, a, b)
		case "*":
			return bl.op(sir.FMul, a, b)
		case "/":
			return bl.op(sir.FDiv, a, b)
		}
	}
	u := base == tUint
	switch op {
	case "+":
		return bl.op(sir.IAdd, a, b)
	case "-":
		return bl.op(sir.ISub, a, b)
	case "*":
		return bl.op(sir.IMul, a, b)
	case "/":
		if u {
			return bl.op(sir.UDiv, a, b)
		}
		return bl.op(sir.IDiv, a, b)
	case "%":
		if u {
			return bl.op(sir.UMod, a, b)
		}
		return bl.op(sir.IMod, a, b)
	case "&":
		return bl.op(sir.IAnd, a, b)
	case "|":
		return bl.op(sir.IOr, a, b)
	case "^":
		return bl.op(sir.IXor, a, b)
	case "<<":
		return bl.op(sir.IShl, a, b)
	case ">>":
		if u {
			return bl.op(sir.UShr, a, b)
		}
		return bl.op(sir.IShr, a, b)
	}
	panic(linkErr{"internal error: bad operator " + op})
}

// binOp applies a binary arithmetic operator to lowered operands.
func (l *lowerer) binOp(op string, lt, rt Type, a, b val) val {
	if op == "*" && (lt.isMatrix() || rt.isMatrix()) && !(lt.isScalar() || rt.isScalar()) {
		return l.matMul(lt, rt, a, b)
	}
	n := len(a)
	if len(b) > n {
		n = len(b)
	}
	a, b = broadcast(a, n), broadcast(b, n)
	out := l.mkval(n)
	for i := 0; i < n; i++ {
		out[i] = l.arith(op, lt.base, a[i], b[i])
	}
	return out
}

func (l *lowerer) dotSlots(a, b []slot) slot {
	s := l.b.op(sir.FMul, a[0], b[0])
	for i := 1; i < len(a); i++ {
		s = l.b.op(sir.FMad, a[i], b[i], s)
	}
	return s
}

func (l *lowerer) matMul(lt, rt Type, a, b val) val {
	switch {
	case lt.isMatrix() && rt.isMatrix():
		// (C2 x R1) = (C1 x R1) * (C2 x C1)
		r1, c1, c2 := int(lt.rows), int(lt.cols), int(rt.cols)
		out := l.mkval(c2 * r1)
		for j := 0; j < c2; j++ {
			for i := 0; i < r1; i++ {
				row := make([]slot, c1)
				col := make([]slot, c1)
				for k := 0; k < c1; k++ {
					row[k] = a[k*r1+i]
					col[k] = b[j*c1+k]
				}
				out[j*r1+i] = l.dotSlots(row, col)
			}
		}
		return out
	case lt.isMatrix(): // mat * vec
		r, c := int(lt.rows), int(lt.cols)
		out := l.mkval(r)
		for i := 0; i < r; i++ {
			row := make([]slot, c)
			for k := 0; k < c; k++ {
				row[k] = a[k*r+i]
			}
			out[i] = l.dotSlots(row, b)
		}
		return out
	default: // vec * mat
		r, c := int(rt.rows), int(rt.cols)
		out := l.mkval(c)
		for j := 0; j < c; j++ {
			out[j] = l.dotSlots(a, b[j*r:(j+1)*r])
		}
		return out
	}
}

func (l *lowerer) compare(op string, base baseType, a, b slot) slot {
	if base == tFloat {
		switch op {
		case "<":
			return l.b.op(sir.FLt, a, b)
		case ">":
			return l.b.op(sir.FGt, a, b)
		case "<=":
			return l.b.op(sir.FLe, a, b)
		case ">=":
			return l.b.op(sir.FGe, a, b)
		case "==":
			return l.b.op(sir.FEq, a, b)
		case "!=":
			return l.b.op(sir.FNe, a, b)
		}
	}
	u := base == tUint
	switch op {
	case "<":
		if u {
			return l.b.op(sir.ULt, a, b)
		}
		return l.b.op(sir.ILt, a, b)
	case ">":
		if u {
			return l.b.op(sir.UGt, a, b)
		}
		return l.b.op(sir.IGt, a, b)
	case "<=":
		if u {
			return l.b.op(sir.ULe, a, b)
		}
		return l.b.op(sir.ILe, a, b)
	case ">=":
		if u {
			return l.b.op(sir.UGe, a, b)
		}
		return l.b.op(sir.IGe, a, b)
	case "==":
		return l.b.op(sir.IEq, a, b)
	case "!=":
		return l.b.op(sir.INe, a, b)
	}
	panic(linkErr{"internal error: bad comparison " + op})
}

func (l *lowerer) binary(e *expr) val {
	a0, b0 := e.args[0], e.args[1]
	switch e.op {
	case "&&", "||":
		a := l.expr(a0)[0]
		if a.k {
			if (e.op == "&&") == (a.c != 0) {
				return val{l.expr(b0)[0]}
			}
			return val{a}
		}
		if !b0.sideEffects() && b0.depth < 24 {
			b := l.expr(b0)[0]
			if e.op == "&&" {
				return val{l.b.op(sir.IAnd, a, b)}
			}
			return val{l.b.op(sir.IOr, a, b)}
		}
		res := l.b.reg(sir.FileI)
		l.b.mov(sir.FileI, res, a)
		cond := a
		if e.op == "||" {
			cond = l.b.op(sir.BNot, a)
		}
		l.b.ctl(sir.If, cond)
		l.b.mov(sir.FileI, res, l.expr(b0)[0])
		l.b.ctl(sir.EndIf)
		return val{{f: sir.FileI, r: res}}
	case "^^":
		a := l.expr(a0)[0]
		b := l.expr(b0)[0]
		return val{l.b.op(sir.IXor, a, b)}
	case "==", "!=":
		a := l.expr(a0)
		b := l.expr(b0)
		lay := l.layout(a0.t)
		var acc slot
		for i := range a {
			base := lay.leaves[i].base
			c := l.compare(e.op, base, a[i], b[i])
			if i == 0 {
				acc = c
			} else if e.op == "==" {
				acc = l.b.op(sir.IAnd, acc, c)
			} else {
				acc = l.b.op(sir.IOr, acc, c)
			}
		}
		return val{acc}
	case "<", ">", "<=", ">=":
		a := l.expr(a0)
		b := l.expr(b0)
		return val{l.compare(e.op, a0.t.base, a[0], b[0])}
	}
	a := l.expr(a0)
	b := l.expr(b0)
	return l.binOp(e.op, a0.t, b0.t, a, b)
}

func (l *lowerer) unary(e *expr) val {
	x := e.args[0]
	switch e.op {
	case "-":
		v := l.expr(x)
		out := l.mkval(len(v))
		for i := range v {
			if x.t.base == tFloat {
				out[i] = l.b.op(sir.FNeg, v[i])
			} else {
				out[i] = l.b.op(sir.INeg, v[i])
			}
		}
		return out
	case "!":
		return val{l.b.op(sir.BNot, l.expr(x)[0])}
	case "~":
		v := l.expr(x)
		out := l.mkval(len(v))
		for i := range v {
			out[i] = l.b.op(sir.INot, v[i])
		}
		return out
	}
	// ++ / --
	r := l.access(x)
	old := l.read(r)
	one := kI(1)
	if x.t.base == tFloat {
		one = kF(1)
	}
	op := "+"
	if e.op == "--" || e.op == "post--" {
		op = "-"
	}
	nv := l.mkval(len(old))
	for i := range old {
		nv[i] = l.arith(op, x.t.base, old[i], one)
	}
	if e.op == "post++" || e.op == "post--" {
		// keep the old value in fresh registers before the store
		keep := l.mkval(len(old))
		for i := range old {
			if old[i].k {
				keep[i] = old[i]
				continue
			}
			keep[i] = slot{f: old[i].f, r: l.b.reg(old[i].f)}
			l.b.mov(old[i].f, keep[i].r, old[i])
		}
		l.write(r, nv)
		return keep
	}
	l.write(r, nv)
	return nv
}

func (l *lowerer) assign(e *expr) val {
	lhs := e.args[0]
	r := l.access(lhs)
	var v val
	if e.op == "=" {
		v = l.expr(e.args[1])
	} else {
		cur := l.read(r)
		rhs := l.expr(e.args[1])
		v = l.binOp(assignOps[e.op], lhs.t, e.args[1].t, cur, rhs)
	}
	// Copy into fresh registers when the value aliases registers that the
	// store may overwrite (e.g. v = v.yx).
	v = l.stable(v)
	l.write(r, v)
	return v
}

// stable copies non-constant slots into fresh temporaries.
func (l *lowerer) stable(v val) val {
	out := l.mkval(len(v))
	for i, s := range v {
		if s.k {
			out[i] = s
			continue
		}
		out[i] = slot{f: s.f, r: l.b.reg(s.f)}
		l.b.mov(s.f, out[i].r, s)
	}
	return out
}

// ---- constructors ----

func (l *lowerer) convert(s slot, from, to baseType) slot {
	if from == to {
		return s
	}
	switch to {
	case tFloat:
		switch from {
		case tInt, tBool:
			return l.b.op(sir.IToF, s)
		case tUint:
			return l.b.op(sir.UToF, s)
		}
	case tInt:
		switch from {
		case tFloat:
			return l.b.op(sir.FToI, s)
		case tUint, tBool:
			return s
		}
	case tUint:
		switch from {
		case tFloat:
			return l.b.op(sir.FToU, s)
		case tInt, tBool:
			return s
		}
	case tBool:
		switch from {
		case tFloat:
			return l.b.op(sir.FNe, s, kF(0))
		case tInt, tUint:
			return l.b.op(sir.INe, s, kI(0))
		}
	}
	return s
}

func (l *lowerer) construct(e *expr) val {
	t := e.t
	if t.isArray() || t.st != nil {
		var out val
		for _, a := range e.args {
			out = append(out, l.expr(a)...)
		}
		return out
	}
	var comps []slot
	for _, a := range e.args {
		v := l.expr(a)
		for _, s := range v {
			comps = append(comps, l.convert(s, a.t.base, t.base))
		}
	}
	n := t.components()
	zero := slot{f: fileOf(t.base), k: true}
	one := kF(1)
	switch {
	case t.isMatrix():
		C, R := int(t.cols), int(t.rows)
		out := l.mkval(n)
		if len(e.args) == 1 && e.args[0].t.isScalar() {
			for c := 0; c < C; c++ {
				for r := 0; r < R; r++ {
					if c == r {
						out[c*R+r] = comps[0]
					} else {
						out[c*R+r] = zero
					}
				}
			}
			return out
		}
		if len(e.args) == 1 && e.args[0].t.isMatrix() {
			at := e.args[0].t
			ac, ar := int(at.cols), int(at.rows)
			for c := 0; c < C; c++ {
				for r := 0; r < R; r++ {
					switch {
					case c < ac && r < ar:
						out[c*R+r] = comps[c*ar+r]
					case c == r:
						out[c*R+r] = one
					default:
						out[c*R+r] = zero
					}
				}
			}
			return out
		}
		copy(out, comps)
		return out
	case n == 1:
		return val{comps[0]}
	default:
		if len(e.args) == 1 && e.args[0].t.isScalar() {
			return broadcast(val{comps[0]}, n)
		}
		return val(comps[:n])
	}
}

// ---- function inlining ----

type linkErr struct{ msg string }

func (l *lowerer) inlineCall(e *expr) val {
	f := e.fn
	if f.body == nil {
		panic(linkErr{"function '" + f.name + "' is not defined"})
	}
	l.callDepth++
	if l.callDepth > l.u.limits().MaxCallStackDepth {
		panic(linkErr{"call stack too deep"})
	}
	defer func() { l.callDepth-- }()
	// Phase 1: evaluate arguments.
	type argv struct {
		r *ref
		v val
	}
	av := make([]argv, len(e.args))
	for i, a := range e.args {
		p := f.params[i]
		switch {
		case p.storage == sqParamIn && p.t.containsSampler():
			r := l.access(a)
			l.forceStatic(r)
			av[i].r = r
		case p.storage == sqParamIn:
			av[i].v = l.stable(l.expr(a))
		case p.storage == sqParamOut:
			av[i].r = l.access(a)
		default:
			r := l.access(a)
			av[i].r = r
			av[i].v = l.stable(l.read(r))
		}
	}
	// Phase 2: bind parameters.
	for i, p := range f.params {
		switch {
		case p.storage == sqParamIn && p.t.containsSampler():
			l.stores[p] = &varStore{kind: skAlias, alias: av[i].r, v: p}
		case p.storage == sqParamOut:
			l.zeroInit(p)
		default:
			l.write(l.varRef(p), av[i].v)
		}
	}
	ctx := &inlineCtx{fn: f}
	if !f.ret.isVoid() {
		ctx.ret = l.tempRegs(f.ret)
		lay := l.layout(f.ret)
		z := l.mkval(len(lay.leaves))
		for i, lf := range lay.leaves {
			z[i] = slot{f: lf.file, k: true}
		}
		l.movVal(ctx.ret, z)
	}
	if l.needsRetFlag(f.body) {
		ctx.hasFlag = true
		r := l.b.reg(sir.FileI)
		ctx.retFlag = slot{f: sir.FileI, r: r}
		l.b.mov(sir.FileI, r, kI(1))
	}
	saved, savedBrk := l.ctx, l.brk
	l.ctx, l.brk = ctx, nil
	l.stmts(f.body.body, true)
	l.ctx, l.brk = saved, savedBrk
	// Copy back out/inout parameters.
	for i, p := range f.params {
		if p.storage == sqParamOut || p.storage == sqParamInOut {
			v := l.read(l.varRef(p))
			l.write(av[i].r, v)
		}
	}
	return ctx.ret
}

// needsRetFlag reports whether a function body has a return that is not
// its final top-level statement.
func (l *lowerer) needsRetFlag(body *stmt) bool {
	for i, s := range body.body {
		if i == len(body.body)-1 && s.kind == sReturn {
			return false
		}
		if l.mayReturn(s) {
			return true
		}
	}
	return false
}

func (l *lowerer) mayReturn(s *stmt) bool {
	if s == nil {
		return false
	}
	if v, ok := l.retMemo[s]; ok {
		return v
	}
	r := false
	switch s.kind {
	case sReturn:
		r = true
	case sBlock, sSwitch:
		for _, c := range s.body {
			if l.mayReturn(c) {
				r = true
				break
			}
		}
	case sIf:
		r = l.mayReturn(s.then) || l.mayReturn(s.els)
	case sFor, sWhile, sDo:
		r = l.mayReturn(s.then)
	}
	if l.retMemo == nil {
		l.retMemo = map[*stmt]bool{}
	}
	l.retMemo[s] = r
	return r
}
