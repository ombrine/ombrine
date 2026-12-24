package sir

import (
	"errors"
	"math"
)

// Optimiser. The Program is copied into tinst form (registers of both
// files in one id space), unreachable code is dropped, registers are split
// into webs (connected def-use chains, so most temporaries become
// single-definition values), and then constant folding, algebraic
// simplification, copy propagation, coalescing, CSE and dead-code
// elimination run to a fixpoint. Uniformity analysis (uniform.go) and
// register allocation (alloc.go) follow.

// tinst is an instruction of the optimiser: like Inst, with register ids
// (or web ids after renaming) and -1 for unused operands.
type tinst struct {
	op        Op
	dst       int32
	a, b, c   int32
	imm, imm2 uint32
	tex       *ttex
}

// ttex is a TexOp with id operands (one copy per Tex instruction).
type ttex struct {
	op    TexOp // scalar fields (Kind, Sampler, SampCnt, Proj, Offset, HasOff, DstF)
	samp  int32
	coord []int32
	ref   int32
	lod   int32
	dpdx  []int32
	dpdy  []int32
	dst   [4]int32
}

// forUses calls fn with a pointer to every register operand read by in.
func (in *tinst) forUses(fn func(p *int32)) {
	if in.tex != nil {
		t := in.tex
		if t.samp >= 0 {
			fn(&t.samp)
		}
		for k := range t.coord {
			fn(&t.coord[k])
		}
		if t.ref >= 0 {
			fn(&t.ref)
		}
		if t.lod >= 0 {
			fn(&t.lod)
		}
		for k := range t.dpdx {
			fn(&t.dpdx[k])
		}
		for k := range t.dpdy {
			fn(&t.dpdy[k])
		}
		return
	}
	if in.a >= 0 {
		fn(&in.a)
	}
	if in.b >= 0 {
		fn(&in.b)
	}
	if in.c >= 0 {
		fn(&in.c)
	}
}

// forDefs calls fn with a pointer to every register written by in.
func (in *tinst) forDefs(fn func(p *int32)) {
	if in.tex != nil {
		for k := range in.tex.dst {
			if in.tex.dst[k] >= 0 {
				fn(&in.tex.dst[k])
			}
		}
		return
	}
	if in.dst >= 0 {
		fn(&in.dst)
	}
}

func (in *tinst) singleDef() bool { return in.tex == nil && in.dst >= 0 }

// isPure: no side effects, result depends only on operands (and uniform
// storage for kUniform), so the instruction can be removed or shared.
func (in *tinst) kind() opKind { return opSigs[in.op].kind }

var errTooComplex = errors.New("sir: program too complex for the back end")

// toT converts a verified Program into tinst form. Register ids: F reg r
// is r, I reg r is NumF+r.
func toT(p *Program) []tinst {
	nf := int32(p.NumF)
	id := func(f File, r Reg) int32 {
		if r == NoReg {
			return -1
		}
		if f == FileF {
			return int32(r)
		}
		return nf + int32(r)
	}
	out := make([]tinst, 0, len(p.Code))
	for i := range p.Code {
		in := &p.Code[i]
		s := &opSigs[in.Op]
		t := tinst{op: in.Op, dst: -1, a: -1, b: -1, c: -1, imm: in.Imm, imm2: in.Imm2}
		if in.Op == Nop {
			continue
		}
		if s.dst != oN {
			t.dst = id(fileOf(s.dst), in.Dst)
		}
		ops := s.operands()
		regs := [3]Reg{in.A, in.B, in.C}
		dsts := [3]*int32{&t.a, &t.b, &t.c}
		for k, o := range ops {
			if o != oN {
				*dsts[k] = id(fileOf(o), regs[k])
			}
		}
		if in.Op == Tex {
			to := &p.TexOps[in.Imm]
			tt := &ttex{op: *to, samp: id(FileI, to.SampIdx), ref: -1, lod: -1}
			tt.op.Coord, tt.op.DPdx, tt.op.DPdy = nil, nil, nil
			cf := FileF
			if to.Kind == TexFetch {
				cf = FileI
			}
			for _, r := range to.Coord {
				tt.coord = append(tt.coord, id(cf, r))
			}
			sh := shapeOf(p.Samplers[to.Sampler].Type)
			if sh.shadow && to.Kind != TexSize && to.Kind != TexFetch {
				tt.ref = id(FileF, to.Ref)
			}
			switch to.Kind {
			case TexSampleBias, TexSampleLod:
				tt.lod = id(FileF, to.Lod)
			case TexFetch, TexSize:
				tt.lod = id(FileI, to.Lod)
			case TexSampleGrad:
				for _, r := range to.DPdx {
					tt.dpdx = append(tt.dpdx, id(FileF, r))
				}
				for _, r := range to.DPdy {
					tt.dpdy = append(tt.dpdy, id(FileF, r))
				}
			}
			if to.SampIdx == NoReg {
				tt.samp = -1
			}
			for k := 0; k < 4; k++ {
				tt.dst[k] = id(to.DstF, to.Dst[k])
			}
			t.tex = tt
		}
		out = append(out, t)
	}
	return out
}

// tstruct computes the control structure of tinst code (already valid).
func tstruct(code []tinst) *structure {
	n := len(code)
	st := &structure{match: make([]int32, n), encl: make([]int32, n)}
	var stack []int32
	var hasElse []bool
	for pc := 0; pc < n; pc++ {
		st.match[pc] = -1
		st.encl[pc] = -1
		if len(stack) > 0 {
			st.encl[pc] = stack[len(stack)-1]
		}
		switch code[pc].op {
		case If, Loop:
			stack = append(stack, int32(pc))
			hasElse = append(hasElse, false)
			if len(stack) > st.maxDepth {
				st.maxDepth = len(stack)
			}
		case Else:
			top := stack[len(stack)-1]
			st.match[top] = int32(pc)
			hasElse[len(hasElse)-1] = true
		case EndIf, EndLoop:
			top := stack[len(stack)-1]
			if code[pc].op == EndIf && hasElse[len(hasElse)-1] {
				st.match[st.match[top]] = int32(pc)
			} else {
				st.match[top] = int32(pc)
			}
			st.match[pc] = top
			stack = stack[:len(stack)-1]
			hasElse = hasElse[:len(hasElse)-1]
		case Break, Continue:
			for k := len(stack) - 1; k >= 0; k-- {
				if code[stack[k]].op == Loop {
					st.match[pc] = stack[k]
					break
				}
			}
		}
	}
	return st
}

// armEnd returns the instruction closing the arm that contains pc at the
// level of construct c (c = st.encl of that level): the Else or EndIf of
// an If (whichever ends pc's arm), the EndLoop of a Loop, or len(code).
func armEnd(code []tinst, st *structure, c int32, pc int) int {
	if c < 0 {
		return len(code)
	}
	m := st.match[c]
	if code[c].op == Loop {
		return int(m)
	}
	if code[m].op == Else && pc > int(m) {
		return int(st.match[m])
	}
	return int(m)
}

// dropUnreachable removes the code after Break/Continue/Ret/Discard up to
// the end of the arm.
func dropUnreachable(code []tinst) []tinst {
	st := tstruct(code)
	out := code[:0:0]
	out = make([]tinst, 0, len(code))
	for pc := 0; pc < len(code); pc++ {
		out = append(out, code[pc])
		switch code[pc].op {
		case Break, Continue, Ret, Discard:
			e := armEnd(code, st, st.encl[pc], pc)
			pc = e - 1
		}
	}
	return out
}

// webs is the result of renaming.
type webs struct {
	n     int
	file  []File
	isIn  []bool
	isOut []bool
	// interface: original (file, reg) -> web
	inWeb  [2]map[Reg]int32
	outWeb [2]map[Reg]int32
}

// rename splits registers into webs. code is rewritten in place; the
// returned code may have constant definitions prepended.
func rename(p *Program, code []tinst) ([]tinst, *webs) {
	nv := p.NumF + p.NumI
	st := tstruct(code)
	r := &renamer{code: code, st: st}
	r.parent = make([]int32, nv, nv+len(code)+16)
	r.nodeV = make([]int32, nv, nv+len(code)+16)
	for i := range r.parent {
		r.parent[i] = int32(i)
		r.nodeV[i] = int32(i)
	}
	r.cur = make([]int32, nv)
	for i := range r.cur {
		r.cur[i] = int32(i)
	}
	r.stamp = make([]int32, nv)
	r.tmpT = make([]int32, nv)
	r.tmpE = make([]int32, nv)
	id := func(f File, reg Reg) int32 {
		if f == FileF {
			return int32(reg)
		}
		return int32(p.NumF) + int32(reg)
	}
	// Output nodes.
	r.outV = nil
	r.outNode = map[int32]int32{}
	for i := range p.Outputs {
		for _, reg := range p.Outputs[i].Regs {
			v := id(p.Outputs[i].File, reg)
			if _, ok := r.outNode[v]; !ok {
				r.outNode[v] = r.newNode(v)
				r.outV = append(r.outV, v)
			}
		}
	}
	if r.walk(0, len(code)) {
		r.exitOutputs()
	}
	// Compact webs.
	webOf := make(map[int32]int32)
	w := &webs{}
	get := func(node int32) int32 {
		root := r.find(node)
		if x, ok := webOf[root]; ok {
			return x
		}
		x := int32(w.n)
		w.n++
		webOf[root] = x
		v := r.nodeV[root]
		f := FileF
		if int(v) >= p.NumF {
			f = FileI
		}
		w.file = append(w.file, f)
		w.isIn = append(w.isIn, false)
		w.isOut = append(w.isOut, false)
		return x
	}
	for pc := range code {
		in := &code[pc]
		in.forUses(func(q *int32) { *q = get(*q) })
		in.forDefs(func(q *int32) { *q = get(*q) })
	}
	for f := 0; f < 2; f++ {
		w.inWeb[f] = map[Reg]int32{}
		w.outWeb[f] = map[Reg]int32{}
	}
	for i := range p.Inputs {
		for _, reg := range p.Inputs[i].Regs {
			x := get(id(p.Inputs[i].File, reg))
			w.isIn[x] = true
			w.inWeb[p.Inputs[i].File][reg] = x
		}
	}
	for i := range p.Outputs {
		for _, reg := range p.Outputs[i].Regs {
			x := get(r.outNode[id(p.Outputs[i].File, reg)])
			w.isOut[x] = true
			w.outWeb[p.Outputs[i].File][reg] = x
		}
	}
	// entry: webs containing an entry node of a non-input register that
	// are read (or are outputs) read 0 before any write: make that
	// explicit with a constant definition at the start.
	isInReg := make([]bool, nv)
	for i := range p.Inputs {
		for _, reg := range p.Inputs[i].Regs {
			isInReg[id(p.Inputs[i].File, reg)] = true
		}
	}
	var zeros []tinst
	seen := map[int32]bool{}
	for v := 0; v < nv; v++ {
		if isInReg[v] {
			continue
		}
		root := r.find(int32(v))
		x, ok := webOf[root]
		if !ok || seen[x] {
			continue
		}
		seen[x] = true
		op := FConst
		if w.file[x] == FileI {
			op = IConst
		}
		zeros = append(zeros, tinst{op: op, dst: x, a: -1, b: -1, c: -1})
	}
	if len(zeros) > 0 {
		code = append(zeros, code...)
	}
	r.w = w
	return code, w
}

type renamer struct {
	code    []tinst
	st      *structure
	parent  []int32
	nodeV   []int32 // register of each node
	cur     []int32 // current node of each register
	log     []undo
	stamp   []int32
	stampN  int32
	tmpT    []int32
	tmpE    []int32
	loops   []*loopCtx
	outV    []int32
	outNode map[int32]int32
	w       *webs
}

type undo struct{ v, old int32 }

type loopCtx struct {
	defs []int32
	hdr  []int32
	exit []int32
}

func (r *renamer) newNode(v int32) int32 {
	n := int32(len(r.parent))
	r.parent = append(r.parent, n)
	r.nodeV = append(r.nodeV, v)
	return n
}

func (r *renamer) find(x int32) int32 {
	for r.parent[x] != x {
		r.parent[x] = r.parent[r.parent[x]]
		x = r.parent[x]
	}
	return x
}

func (r *renamer) union(a, b int32) {
	a, b = r.find(a), r.find(b)
	if a != b {
		r.parent[b] = a
	}
}

func (r *renamer) set(v, node int32) {
	r.log = append(r.log, undo{v, r.cur[v]})
	r.cur[v] = node
}

func (r *renamer) unwind(mark int) {
	for len(r.log) > mark {
		u := r.log[len(r.log)-1]
		r.cur[u.v] = u.old
		r.log = r.log[:len(r.log)-1]
	}
}

// changed returns the distinct registers assigned since mark, saving
// their current nodes in save.
func (r *renamer) changed(mark int, save []int32, into []int32) []int32 {
	r.stampN++
	for _, u := range r.log[mark:] {
		if r.stamp[u.v] != r.stampN {
			r.stamp[u.v] = r.stampN
			into = append(into, u.v)
		}
	}
	for _, v := range into {
		save[v] = r.cur[v]
	}
	return into
}

func (r *renamer) exitOutputs() {
	for _, v := range r.outV {
		r.union(r.outNode[v], r.cur[v])
	}
}

func (r *renamer) defsIn(lo, hi int) []int32 {
	r.stampN++
	var out []int32
	for pc := lo; pc < hi; pc++ {
		r.code[pc].forDefs(func(q *int32) {
			v := *q
			if r.stamp[v] != r.stampN {
				r.stamp[v] = r.stampN
				out = append(out, v)
			}
		})
	}
	return out
}

// walk renames code[lo:hi] (one nesting level) and reports whether its
// end is reachable.
func (r *renamer) walk(lo, hi int) bool {
	code, st := r.code, r.st
	for pc := lo; pc < hi; pc++ {
		in := &code[pc]
		switch in.op {
		case If:
			in.a = r.cur[in.a]
			e := int(st.match[pc])
			end := e
			if code[e].op == Else {
				end = int(st.match[e])
			}
			mark := len(r.log)
			tlive := r.walk(pc+1, e)
			tch := r.changed(mark, r.tmpT, nil)
			tvals := make([]int32, len(tch))
			for i, v := range tch {
				tvals[i] = r.tmpT[v]
			}
			r.unwind(mark)
			elive := true
			var ech, evals []int32
			if code[e].op == Else {
				elive = r.walk(e+1, end)
				ech = r.changed(mark, r.tmpE, nil)
				evals = make([]int32, len(ech))
				for i, v := range ech {
					evals[i] = r.tmpE[v]
				}
				r.unwind(mark)
			}
			// Merge.
			tv := map[int32]int32{}
			for i, v := range tch {
				tv[v] = tvals[i]
			}
			ev := map[int32]int32{}
			for i, v := range ech {
				ev[v] = evals[i]
			}
			apply := func(v int32) {
				t, ok := tv[v]
				if !ok {
					t = r.cur[v]
				}
				e, ok := ev[v]
				if !ok {
					e = r.cur[v]
				}
				switch {
				case tlive && elive:
					r.union(t, e)
					r.set(v, r.find(t))
				case tlive:
					r.set(v, t)
				case elive:
					r.set(v, e)
				}
			}
			for _, v := range tch {
				apply(v)
			}
			for _, v := range ech {
				if _, ok := tv[v]; !ok {
					apply(v)
				}
			}
			pc = end
			if !tlive && !elive {
				return false
			}
		case Loop:
			end := int(st.match[pc])
			lc := &loopCtx{defs: r.defsIn(pc+1, end)}
			lc.hdr = make([]int32, len(lc.defs))
			lc.exit = make([]int32, len(lc.defs))
			for i, v := range lc.defs {
				h := r.newNode(v)
				r.union(h, r.cur[v])
				r.set(v, h)
				lc.hdr[i] = h
				lc.exit[i] = -1
			}
			r.loops = append(r.loops, lc)
			if r.walk(pc+1, end) {
				for i, v := range lc.defs {
					r.union(lc.hdr[i], r.cur[v])
				}
			}
			r.loops = r.loops[:len(r.loops)-1]
			for i, v := range lc.defs {
				if lc.exit[i] >= 0 {
					r.set(v, lc.exit[i])
				} else {
					r.set(v, lc.hdr[i])
				}
			}
			pc = end
		case Break:
			lc := r.loops[len(r.loops)-1]
			for i, v := range lc.defs {
				if lc.exit[i] < 0 {
					lc.exit[i] = r.newNode(v)
				}
				r.union(lc.exit[i], r.cur[v])
			}
			return false
		case Continue:
			lc := r.loops[len(r.loops)-1]
			for i, v := range lc.defs {
				r.union(lc.hdr[i], r.cur[v])
			}
			return false
		case Ret:
			r.exitOutputs()
			return false
		case Discard:
			return false
		case Else, EndIf, EndLoop:
			// not reached: arms are walked between them
		default:
			in.forUses(func(q *int32) { *q = r.cur[*q] })
			in.forDefs(func(q *int32) {
				v := *q
				n := r.newNode(v)
				*q = n
				r.set(v, n)
			})
		}
	}
	return true
}

// ---------------------------------------------------------------------
// Analysis over web-form code.

type wana struct {
	ndef  []int32
	nuse  []int32
	defAt []int32 // position of the last definition
}

func analyse(code []tinst, n int) *wana {
	a := &wana{ndef: make([]int32, n), nuse: make([]int32, n), defAt: make([]int32, n)}
	for pc := range code {
		in := &code[pc]
		in.forUses(func(q *int32) { a.nuse[*q]++ })
		in.forDefs(func(q *int32) { a.ndef[*q]++; a.defAt[*q] = int32(pc) })
	}
	return a
}

// optimiser state
type optim struct {
	p    *Program
	code []tinst
	w    *webs
	a    *wana
}

func (o *optim) reanalyse() { o.a = analyse(o.code, o.w.n) }

// stable reports whether web x holds one value for the whole program run
// once defined: one definition (which then dominates every use), or an
// input never written.
func (o *optim) stable(x int32) bool {
	if o.w.isIn[x] {
		return o.a.ndef[x] == 0
	}
	return o.a.ndef[x] == 1
}

func (o *optim) constOf(x int32) (uint32, bool) {
	if x < 0 || o.w.isIn[x] || o.a.ndef[x] != 1 {
		return 0, false
	}
	d := &o.code[o.a.defAt[x]]
	if d.op == FConst || d.op == IConst {
		return d.imm, true
	}
	return 0, false
}

func (o *optim) compact() {
	out := o.code[:0]
	for _, in := range o.code {
		if in.op != Nop {
			out = append(out, in)
		}
	}
	o.code = out
}

func nopify(in *tinst) { *in = tinst{op: Nop, dst: -1, a: -1, b: -1, c: -1} }

func mov(in *tinst, f File, src int32) {
	op := FMov
	if f == FileI {
		op = IMov
	}
	*in = tinst{op: op, dst: in.dst, a: src, b: -1, c: -1}
}

func setConst(in *tinst, f File, v uint32) {
	op := FConst
	if f == FileI {
		op = IConst
	}
	*in = tinst{op: op, dst: in.dst, a: -1, b: -1, c: -1, imm: v}
}

var (
	fOne    = math.Float32bits(1)
	fMinus1 = math.Float32bits(-1)
	fNegZ   = math.Float32bits(float32(math.Copysign(0, -1)))
	fPosZ   = uint32(0)
)

// fold does constant folding, algebraic simplification and removal of
// constant Ifs. It returns whether anything changed.
func (o *optim) fold() bool {
	changed := false
	code := o.code
	var st *structure // built on the first constant If; stays valid (no compaction during the pass)
	for pc := range code {
		in := &code[pc]
		s := &opSigs[in.op]
		if in.tex != nil {
			continue
		}
		if in.op == FConst || in.op == IConst {
			continue
		}
		var cv [3]uint32
		var ck [3]bool
		allConst := true
		ops := [3]int32{in.a, in.b, in.c}
		for k, opnd := range s.operands() {
			if opnd == oN || ops[k] < 0 {
				continue
			}
			cv[k], ck[k] = o.constOf(ops[k])
			if !ck[k] {
				allConst = false
			}
		}
		switch s.kind {
		case kPure:
			if allConst {
				setConst(in, o.w.file[in.dst], evalPure(in.op, cv[0], cv[1], cv[2], in.imm))
				changed = true
				continue
			}
		case kDeriv:
			if ck[0] {
				setConst(in, FileF, 0)
				changed = true
				continue
			}
			continue
		case kCtrl:
			if in.op == If && ck[0] {
				if st == nil {
					st = tstruct(code)
				}
				o.foldIf(st, pc, cv[0] != 0)
				changed = true
			}
			continue
		default:
			continue
		}
		if o.simplify(in, cv, ck) {
			changed = true
		}
	}
	return changed
}

// foldIf removes an If with a constant condition.
func (o *optim) foldIf(st *structure, pc int, cond bool) {
	code := o.code
	e := int(st.match[pc])
	end := e
	if code[e].op == Else {
		end = int(st.match[e])
	}
	kill := func(lo, hi int) {
		for i := lo; i <= hi; i++ {
			nopify(&code[i])
		}
	}
	if cond {
		nopify(&code[pc])
		kill(e, end) // Else..EndIf or just EndIf
	} else {
		if code[e].op == Else {
			kill(pc, e)
			nopify(&code[end])
		} else {
			kill(pc, end)
		}
	}
}

// simplify applies exact algebraic identities.
func (o *optim) simplify(in *tinst, cv [3]uint32, ck [3]bool) bool {
	f := FileF
	if in.dst >= 0 {
		f = o.w.file[in.dst]
	}
	switch in.op {
	case FSel, ISel:
		if ck[0] {
			if int32(cv[0]) != 0 {
				mov(in, f, in.b)
			} else {
				mov(in, f, in.c)
			}
			return true
		}
		if in.b == in.c {
			mov(in, f, in.b)
			return true
		}
	case FMul:
		if ck[1] && cv[1] == fOne {
			mov(in, f, in.a)
			return true
		}
		if ck[0] && cv[0] == fOne {
			mov(in, f, in.b)
			return true
		}
		if ck[1] && cv[1] == fMinus1 {
			*in = tinst{op: FNeg, dst: in.dst, a: in.a, b: -1, c: -1}
			return true
		}
	case FAdd:
		if ck[1] && cv[1] == fNegZ {
			mov(in, f, in.a)
			return true
		}
		if ck[0] && cv[0] == fNegZ {
			mov(in, f, in.b)
			return true
		}
	case FSub:
		if ck[1] && cv[1] == fPosZ {
			mov(in, f, in.a)
			return true
		}
	case FDiv:
		if ck[1] && cv[1] == fOne {
			mov(in, f, in.a)
			return true
		}
	case FMad:
		if ck[1] && cv[1] == fOne {
			*in = tinst{op: FAdd, dst: in.dst, a: in.a, b: in.c, c: -1}
			return true
		}
		if ck[0] && cv[0] == fOne {
			*in = tinst{op: FAdd, dst: in.dst, a: in.b, b: in.c, c: -1}
			return true
		}
		if ck[2] && cv[2] == fNegZ {
			*in = tinst{op: FMul, dst: in.dst, a: in.a, b: in.b, c: -1}
			return true
		}
	case IAdd, IOr, IXor:
		if ck[1] && cv[1] == 0 {
			mov(in, f, in.a)
			return true
		}
		if ck[0] && cv[0] == 0 {
			mov(in, f, in.b)
			return true
		}
	case ISub, IShl, IShr, UShr:
		if ck[1] && (cv[1] == 0 || (in.op != ISub && cv[1]&31 == 0)) {
			mov(in, f, in.a)
			return true
		}
	case IMul:
		if ck[1] && cv[1] == 1 {
			mov(in, f, in.a)
			return true
		}
		if ck[0] && cv[0] == 1 {
			mov(in, f, in.b)
			return true
		}
		if (ck[0] && cv[0] == 0) || (ck[1] && cv[1] == 0) {
			setConst(in, f, 0)
			return true
		}
	case IAnd:
		if (ck[0] && cv[0] == 0) || (ck[1] && cv[1] == 0) {
			setConst(in, f, 0)
			return true
		}
		if ck[1] && cv[1] == 0xFFFFFFFF {
			mov(in, f, in.a)
			return true
		}
	}
	return false
}

// copyProp replaces uses of x (defined once by a move from a stable y)
// with y.
func (o *optim) copyProp() bool {
	n := o.w.n
	repl := make([]int32, n)
	for i := range repl {
		repl[i] = int32(i)
	}
	any := false
	for pc := range o.code {
		in := &o.code[pc]
		if (in.op == FMov || in.op == IMov) && !o.w.isOut[in.dst] && !o.w.isIn[in.dst] &&
			o.a.ndef[in.dst] == 1 && o.stable(in.a) && in.a != in.dst {
			repl[in.dst] = in.a
			any = true
		}
	}
	if !any {
		return false
	}
	// Resolve chains with path compression (no cycles: each replacement
	// points to a web defined earlier or never redefined).
	var stack []int32
	find := func(x int32) int32 {
		stack = stack[:0]
		for k := 0; repl[x] != x && k < n; k++ {
			stack = append(stack, x)
			x = repl[x]
		}
		for _, y := range stack {
			repl[y] = x
		}
		return x
	}
	changed := false
	for pc := range o.code {
		in := &o.code[pc]
		in.forUses(func(q *int32) {
			if r := find(*q); r != *q {
				*q = r
				changed = true
			}
		})
	}
	return changed
}

// coalesce turns "t = op(...); ... x = mov t" into "x = op(...)" when t
// is used only by the move and both are in one straight-line block with
// no access to x in between.
func (o *optim) coalesce() bool {
	changed := false
	code := o.code
	for q := range code {
		mv := &code[q]
		if mv.op != FMov && mv.op != IMov {
			continue
		}
		t, x := mv.a, mv.dst
		if t == x || o.w.isIn[t] || o.w.isOut[t] || o.a.ndef[t] != 1 || o.a.nuse[t] != 1 {
			continue
		}
		p := int(o.a.defAt[t])
		if p >= q || q-p > coalesceWindow || !code[p].singleDef() {
			continue
		}
		ok := true
		for k := p + 1; k < q && ok; k++ {
			in := &code[k]
			if in.kind() == kCtrl {
				ok = false
				break
			}
			in.forUses(func(r *int32) {
				if *r == x {
					ok = false
				}
			})
			in.forDefs(func(r *int32) {
				if *r == x {
					ok = false
				}
			})
		}
		if !ok {
			continue
		}
		code[p].dst = x
		nopify(mv)
		o.a.ndef[t] = 0
		o.a.nuse[t] = 0
		o.a.defAt[x] = int32(p) // ndef of x unchanged
		changed = true
	}
	return changed
}

// coalesceWindow bounds the distance between a definition and the move
// that coalesces it (keeps the pass linear).
const coalesceWindow = 64

type cseKey struct {
	op        Op
	a, b, c   int32
	imm, imm2 uint32
}

// cse shares pure computations of stable operands along dominance
// (structured: a definition dominates the rest of its arm and nested
// arms).
func (o *optim) cse() bool {
	code := o.code
	st := tstruct(code)
	table := map[cseKey]int32{}
	var log []cseKey
	changed := false
	var walk func(lo, hi int)
	walk = func(lo, hi int) {
		for pc := lo; pc < hi; pc++ {
			in := &code[pc]
			switch in.op {
			case If:
				e := int(st.match[pc])
				end := e
				if code[e].op == Else {
					end = int(st.match[e])
				}
				mark := len(log)
				walk(pc+1, e)
				for len(log) > mark {
					delete(table, log[len(log)-1])
					log = log[:len(log)-1]
				}
				if e != end {
					walk(e+1, end)
					for len(log) > mark {
						delete(table, log[len(log)-1])
						log = log[:len(log)-1]
					}
				}
				pc = end
				continue
			case Loop:
				end := int(st.match[pc])
				mark := len(log)
				walk(pc+1, end)
				for len(log) > mark {
					delete(table, log[len(log)-1])
					log = log[:len(log)-1]
				}
				pc = end
				continue
			}
			k := in.kind()
			if (k != kPure && k != kUniform) || in.tex != nil || in.dst < 0 {
				continue
			}
			if in.op == FMov || in.op == IMov {
				continue
			}
			if o.w.isOut[in.dst] || o.a.ndef[in.dst] != 1 {
				continue
			}
			okOps := true
			in.forUses(func(q *int32) {
				if !o.stable(*q) {
					okOps = false
				}
			})
			if !okOps {
				continue
			}
			key := cseKey{in.op, in.a, in.b, in.c, in.imm, in.imm2}
			if in.op == FConst || in.op == IConst {
				key.a = int32(o.w.file[in.dst])
			}
			if opSigs[in.op].commutes && key.b < key.a {
				key.a, key.b = key.b, key.a
			}
			if prev, ok := table[key]; ok {
				mov(in, o.w.file[in.dst], prev)
				changed = true
				continue
			}
			table[key] = in.dst
			log = append(log, key)
		}
	}
	walk(0, len(code))
	return changed
}

// dce removes instructions whose results are never used.
func (o *optim) dce() bool {
	code := o.code
	// arrays that are loaded
	loaded := make([]bool, len(o.p.Arrays))
	for pc := range code {
		if code[pc].op == FLoadA || code[pc].op == ILoadA {
			loaded[code[pc].imm] = true
		}
	}
	nuse := o.a.nuse
	defsOf := make([][]int32, o.w.n)
	for pc := range code {
		code[pc].forDefs(func(q *int32) { defsOf[*q] = append(defsOf[*q], int32(pc)) })
	}
	dead := func(in *tinst) bool {
		switch in.kind() {
		case kPure, kUniform, kDeriv, kLoadA, kTex:
		case kStoreA:
			return !loaded[in.imm]
		default:
			return false
		}
		live := false
		in.forDefs(func(q *int32) {
			if nuse[*q] > 0 || o.w.isOut[*q] {
				live = true
			}
		})
		return !live
	}
	changed := false
	var work []int32
	for pc := range code {
		work = append(work, int32(pc))
	}
	for len(work) > 0 {
		pc := work[len(work)-1]
		work = work[:len(work)-1]
		in := &code[pc]
		if in.op == Nop || !dead(in) {
			continue
		}
		in.forUses(func(q *int32) {
			nuse[*q]--
			if nuse[*q] == 0 {
				work = append(work, defsOf[*q]...)
			}
		})
		nopify(in)
		changed = true
	}
	return changed
}

// optimise runs the passes to a fixpoint (bounded).
func (o *optim) optimise() {
	for iter := 0; iter < 8; iter++ {
		changed := false
		o.reanalyse()
		if o.fold() {
			changed = true
			o.compact()
		}
		o.reanalyse()
		if o.copyProp() {
			changed = true
		}
		o.reanalyse()
		if o.cse() {
			changed = true
		}
		o.reanalyse()
		if o.copyProp() {
			changed = true
		}
		o.reanalyse()
		if o.dce() {
			changed = true
			o.compact()
		}
		o.reanalyse()
		if o.coalesce() {
			changed = true
			o.compact()
		}
		if !changed {
			break
		}
	}
	o.reanalyse()
}

// fuseMad rewrites "t = a*b; d = t + c" (or c + t) in one block as
// "d = FMad(a, b, c)" when t has no other use. FMad rounds after the
// multiply, so the result is bit-identical (NaN payloads aside, which are
// unspecified for arithmetic anyway). Uniform products are left alone:
// they are computed once per batch. The dead FMul is left for DCE.
func (o *optim) fuseMad(uni []bool) bool {
	changed := false
	code := o.code
	for q := range code {
		add := &code[q]
		if add.op != FAdd {
			continue
		}
		t, c := add.a, add.b
		for side := 0; side < 2; side++ {
			if side == 1 {
				t, c = add.b, add.a
			}
			if t < 0 || t == c || o.w.isIn[t] || o.w.isOut[t] || uni[t] || o.a.ndef[t] != 1 || o.a.nuse[t] != 1 {
				continue
			}
			p := int(o.a.defAt[t])
			if p >= q || q-p > coalesceWindow || code[p].op != FMul || !code[p].singleDef() {
				continue
			}
			a, b := code[p].a, code[p].b
			ok := true
			for k := p + 1; k < q && ok; k++ {
				in := &code[k]
				if in.kind() == kCtrl {
					ok = false
					break
				}
				in.forDefs(func(r *int32) {
					if *r == a || *r == b {
						ok = false
					}
				})
			}
			if !ok {
				continue
			}
			add.op, add.a, add.b, add.c = FMad, a, b, c
			nopify(&code[p])
			o.a.ndef[t], o.a.nuse[t] = 0, 0
			changed = true
			break
		}
	}
	return changed
}
