package sir

import (
	"math"
	"math/bits"
	"sort"
)

// prepare: verify, optimise, classify, allocate, emit.
func prepare(p *Program, l *Limits) (*Exec, error) {
	if _, err := verify(p, l); err != nil {
		return nil, err
	}
	code := toT(p)
	code = dropUnreachable(code)
	code, w := rename(p, code)
	o := &optim{p: p, code: code, w: w}
	o.optimise()
	uni, hoist := o.uniformity()
	if o.fuseMad(uni) {
		o.compact()
		o.reanalyse()
		uni, hoist = o.uniformity()
	}
	o.uniformOutputs(uni, hoist)
	return emit(p, l, o, uni, hoist)
}

// Execution form.

type xop uint16

// Opcodes of the execution form: values below NumOps are the all-vector
// form of that IR opcode; the rest are variants.
const (
	xScalar    xop = xop(NumOps) + iota // scalar op sop on slots d <- a, b, c (sp: also splat d to vector row sp)
	xFBcast                             // vector d <- scalar slot a
	xIBcast                             //
	xIfS                                // If with a scalar (uniform) condition in slot a
	xFAddVS                             // d = a + s(b)
	xFSubVS                             // d = a - s(b)
	xFSubSV                             // d = s(a) - b
	xFMulVS                             // d = a * s(b)
	xFDivVS                             // d = a / s(b)
	xFMadVSV                            // d = a*s(b) + c
	xFMadVVS                            // d = a*b + s(c)
	xFMadVSS                            // d = a*s(b) + s(c)
	xFMinVS                             // d = min(a, s(b))
	xFMinSV                             // d = min(s(a), b)
	xFMaxVS                             //
	xFMaxSV                             //
	xFClampVSS                          // d = clamp(a, s(b), s(c))
	xFMixVVS                            // d = mix(a, b, s(c))
	xFLtVS                              // I d = a < s(b)
	xFLeVS
	xFGtVS
	xFGeVS
	xFEqVS
	xFNeVS
	xIAddVS
	xISubVS
	xIMulVS
	xIAndVS
	xIEqVS
	xINeVS
	xILtVS
	xILeVS
	xIGtVS
	xIGeVS
	xULtVS
	xULeVS
	xUGtVS
	xUGeVS
	xFPowVS  // d = pow(a, s(b))
	xFStepSV // d = step(s(a), b)
	xFStepVS // d = step(a, s(b))
)

const (
	flMask uint8 = 1 << iota // blend the result into d when the mask is partial
	flDstI                   // destination is in the I file
)

type xinst struct {
	op         xop
	fl         uint8
	sop        Op    // xScalar: the IR op
	rk         uint8 // run kind: rkVec / rkVecMask take run's fast path
	d, a, b, c int32
	sp         int32
	imm, imm2  uint32
}

// Run kinds (xinst.rk): instructions run's switch does not handle itself.
const (
	rkOther   uint8 = iota // control, scalar, Tex, stores
	rkVec                  // vector op, never blended
	rkVecMask              // vector op, blended under a partial mask
)

// runKind classifies a body instruction for run's dispatch; it must agree
// with the cases of run's switch.
func runKind(xi *xinst) uint8 {
	switch xi.op {
	case xop(If), xIfS, xop(Else), xop(EndIf), xop(Loop), xop(EndLoop), xop(Break), xop(Continue),
		xop(Ret), xop(Discard), xScalar, xop(Tex), xop(FStoreA), xop(IStoreA):
		return rkOther
	}
	if xi.fl&flMask != 0 {
		return rkVecMask
	}
	return rkVec
}

type xsplat struct {
	row  int32 // vector row offset
	slot int32
	file File
}

type xconst struct {
	slot int32
	val  uint32
	file File
}

type xtex struct {
	op      TexOp // scalar fields
	typ     Type
	shape   samplerShape
	samp    int32 // sampler index: vector offset, scalar slot, or -1
	sampS   bool  // samp is a scalar slot
	ncoord  int
	coord   [4]int32
	ref     int32
	lod     int32
	ngrad   int
	dpdx    [3]int32
	dpdy    [3]int32
	dst     [4]int32 // vector offsets or -1
	maskDst [4]bool
	scalarD [4]int32 // unused (uniform texture results are never scalar)
}

type xcode struct {
	stage      Stage
	body       []xinst
	pro        []xinst // per-batch scalar prologue
	proSplat   []xsplat
	proCache   bool        // the prologue reads only proKey words: reuse it while they are unchanged
	proKey     [][2]uint32 // uniform word ranges [lo, hi) the prologue reads
	proKeyN    int         // words in proKey
	consts     []xconst    // filled once per Machine
	cSplat     []xsplat    // constant splats filled once per Machine
	nVF, nVI   int         // vector rows per file
	nSF, nSI   int         // scalar slots
	arrF       [2]int32    // row offset range of F arrays (zeroed per batch)
	arrI       [2]int32
	scrF       int32 // blend scratch row offsets
	scrI       int32
	dumF       int32 // dummy rows (unused inputs)
	dumI       int32
	tex        []xtex
	maxDepth   int
	inF, inI   []int32
	outF, outI []int32
}

const maxDataflowBits = 1 << 25

// debugAlloc, when set (tests), receives allocation traces.
var debugAlloc func(format string, args ...any)

func emit(p *Program, l *Limits, o *optim, uni, hoist []bool) (*Exec, error) {
	w := o.w
	// Split prologue (hoisted) from body.
	var pro, body []tinst
	for _, in := range o.code {
		if in.singleDef() && hoist[in.dst] {
			pro = append(pro, in)
		} else {
			body = append(body, in)
		}
	}
	n := len(body)
	st := tstruct(body)
	x := &xcode{stage: p.Stage, maxDepth: st.maxDepth}

	// Scalar slots for uniform webs.
	slot := make([]int32, w.n)
	for i := range slot {
		slot[i] = -1
		if uni[i] {
			if w.file[i] == FileF {
				slot[i] = int32(x.nSF)
				x.nSF++
			} else {
				slot[i] = int32(x.nSI)
				x.nSI++
			}
		}
	}

	// Use ranges, partial flags.
	minUse := make([]int32, w.n)
	maxUse := make([]int32, w.n)
	for i := range minUse {
		minUse[i] = math.MaxInt32
		maxUse[i] = -1
	}
	for pc := range body {
		body[pc].forUses(func(q *int32) {
			minUse[*q] = min(minUse[*q], int32(pc))
			maxUse[*q] = max(maxUse[*q], int32(pc))
		})
	}
	partial := make([]bool, n)
	seenRet := false
	for pc := range body {
		partial[pc] = st.encl[pc] >= 0 || seenRet
		if body[pc].op == Ret && st.encl[pc] >= 0 {
			seenRet = true
		}
	}
	ndef := o.a.ndef
	// masked: the write at pc of web v must be blended under a partial mask.
	masked := func(pc int, v int32) bool {
		if !partial[pc] {
			return false
		}
		if w.isOut[v] {
			return true
		}
		c := st.encl[pc]
		if c < 0 {
			return false // top level after a conditional Ret: retired lanes only need outputs
		}
		if ndef[v] != 1 || w.isIn[v] {
			return true
		}
		start := c
		if body[c].op == If {
			if m := st.match[c]; body[m].op == Else && int32(pc) > m {
				start = m
			}
		}
		end := int32(armEnd(body, st, c, pc))
		return !(minUse[v] > start && maxUse[v] < end)
	}

	// Varying webs that need registers.
	vidx := make([]int32, w.n)
	for i := range vidx {
		vidx[i] = -1
	}
	var vlist []int32
	addV := func(v int32) {
		if v >= 0 && !uni[v] && vidx[v] < 0 {
			vidx[v] = int32(len(vlist))
			vlist = append(vlist, v)
		}
	}
	for pc := range body {
		body[pc].forUses(func(q *int32) { addV(*q) })
		body[pc].forDefs(func(q *int32) { addV(*q) })
	}
	nv := len(vlist)

	// Blocks of the linearised CFG: control instructions are blocks of
	// their own.
	blockOf := make([]int32, n)
	type blk struct{ first, last int32 }
	var blocks []blk
	for pc := 0; pc < n; pc++ {
		ctl := body[pc].kind() == kCtrl
		if pc == 0 || ctl || body[pc-1].kind() == kCtrl {
			blocks = append(blocks, blk{int32(pc), int32(pc)})
		}
		blocks[len(blocks)-1].last = int32(pc)
		blockOf[pc] = int32(len(blocks) - 1)
	}
	nb := len(blocks)
	if (nb+1)*nv > maxDataflowBits {
		return nil, errTooComplex
	}
	words := (nv + 63) / 64
	set := func() []uint64 { return make([]uint64, (nb+1)*words) }
	gen, kill, lin, lout := set(), set(), set(), set()
	row := func(s []uint64, b int) []uint64 { return s[b*words : (b+1)*words] }
	setBit := func(s []uint64, i int32) { s[i>>6] |= 1 << uint(i&63) }
	hasBit := func(s []uint64, i int32) bool { return s[i>>6]&(1<<uint(i&63)) != 0 }
	for b, bk := range blocks {
		g, k := row(gen, b), row(kill, b)
		for pc := bk.first; pc <= bk.last; pc++ {
			in := &body[pc]
			in.forUses(func(q *int32) {
				if i := vidx[*q]; i >= 0 && !hasBit(k, i) {
					setBit(g, i)
				}
			})
			in.forDefs(func(q *int32) {
				if i := vidx[*q]; i >= 0 && !masked(int(pc), *q) {
					setBit(k, i)
				}
			})
		}
	}
	exitB := nb
	ex := row(lin, exitB)
	for v := range vlist {
		if w.isOut[vlist[v]] {
			setBit(ex, int32(v))
		}
	}
	succ := func(b int, fn func(int)) {
		bk := blocks[b]
		pc := int(bk.last)
		next := func(q int) int {
			if q >= n {
				return exitB
			}
			return int(blockOf[q])
		}
		fn(next(pc + 1))
		switch body[pc].op {
		case If, Else:
			fn(next(int(st.match[pc])))
		case EndLoop:
			fn(next(int(st.match[pc]) + 1))
		case Break:
			fn(next(int(st.match[st.match[pc]]) + 1))
		case Continue:
			fn(next(int(st.match[st.match[pc]])))
		case Ret, Discard:
			fn(exitB)
		}
	}
	for pass := 0; ; pass++ {
		if pass > 4*l.MaxNesting+8 {
			return nil, errTooComplex
		}
		changed := false
		for b := nb - 1; b >= 0; b-- {
			out := row(lout, b)
			succ(b, func(s int) {
				si := row(lin, s)
				for k := range out {
					out[k] |= si[k]
				}
			})
			in, g, k := row(lin, b), row(gen, b), row(kill, b)
			for j := range in {
				nw := g[j] | (out[j] &^ k[j])
				if nw != in[j] {
					in[j] = nw
					changed = true
				}
			}
		}
		if !changed {
			break
		}
	}
	// Intervals over points 2*pc (reads) and 2*pc+1 (writes); exit = 2n.
	lo := make([]int32, nv)
	hi := make([]int32, nv)
	for i := range lo {
		lo[i] = math.MaxInt32
		hi[i] = -1
	}
	cover := func(i int32, pt int32) {
		lo[i] = min(lo[i], pt)
		hi[i] = max(hi[i], pt)
	}
	forBits := func(s []uint64, fn func(int32)) {
		for j, wd := range s {
			for wd != 0 {
				t := bits.TrailingZeros64(wd)
				fn(int32(j*64 + t))
				wd &= wd - 1
			}
		}
	}
	for b, bk := range blocks {
		forBits(row(lin, b), func(i int32) { cover(i, 2*bk.first) })
		forBits(row(lout, b), func(i int32) { cover(i, 2*bk.last+1) })
	}
	forBits(row(lin, exitB), func(i int32) { cover(i, int32(2*n)) })
	for pc := range body {
		body[pc].forUses(func(q *int32) {
			if i := vidx[*q]; i >= 0 {
				cover(i, int32(2*pc))
			}
		})
		body[pc].forDefs(func(q *int32) {
			if i := vidx[*q]; i >= 0 {
				cover(i, int32(2*pc+1))
			}
		})
	}
	// Linear scan per file.
	phys := make([]int32, nv) // row index in its file
	order := make([]int32, 0, nv)
	for i := 0; i < nv; i++ {
		if hi[i] >= 0 {
			order = append(order, int32(i))
		} else {
			phys[i] = -1
		}
	}
	sort.Slice(order, func(a, b int) bool { return lo[order[a]] < lo[order[b]] })
	var nphys [2]int32
	var free [2][]int32
	var active [2][]int32
	for _, i := range order {
		f := w.file[vlist[i]]
		act := active[f][:0]
		for _, j := range active[f] {
			if hi[j] < lo[i] {
				free[f] = append(free[f], phys[j])
			} else {
				act = append(act, j)
			}
		}
		active[f] = act
		if k := len(free[f]); k > 0 {
			phys[i] = free[f][k-1]
			free[f] = free[f][:k-1]
		} else {
			phys[i] = nphys[f]
			nphys[f]++
		}
		active[f] = append(active[f], i)
	}

	if debugAlloc != nil {
		for i, v := range vlist {
			debugAlloc("web %d file %d in %v out %v lo %d hi %d phys %d ndef %d", v, w.file[v], w.isIn[v], w.isOut[v], lo[i], hi[i], phys[i], ndef[v])
		}
		for b, bk := range blocks {
			debugAlloc("block %d [%d,%d] in %x out %x gen %x kill %x", b, bk.first, bk.last, row(lin, b), row(lout, b), row(gen, b), row(kill, b))
		}
	}
	// Vector row layout: [registers][arrays][splats][scratch, dummy].
	x.nVF, x.nVI = int(nphys[FileF]), int(nphys[FileI])
	arrBase := make([]int32, len(p.Arrays))
	x.arrF[0], x.arrI[0] = int32(x.nVF*MaxLanes), int32(x.nVI*MaxLanes)
	for i, a := range p.Arrays {
		if a.File == FileF {
			arrBase[i] = int32(x.nVF * MaxLanes)
			x.nVF += a.Len
		} else {
			arrBase[i] = int32(x.nVI * MaxLanes)
			x.nVI += a.Len
		}
	}
	x.arrF[1], x.arrI[1] = int32(x.nVF*MaxLanes), int32(x.nVI*MaxLanes)
	size := func() int { return (x.nVF+x.nVI)*MaxLanes*4 + (x.nSF+x.nSI)*4 }
	if size() > l.MaxMachineBytes {
		return nil, errTooComplex
	}
	regOff := func(v int32) int32 {
		i := vidx[v]
		if i < 0 || phys[i] < 0 {
			return -1
		}
		return phys[i] * MaxLanes
	}
	splat := make([]int32, w.n)
	for i := range splat {
		splat[i] = -1
	}
	var bodyScalarDefs [][2]int32 // (web, xinst index)
	vec := func(v int32) int32 {
		if !uni[v] {
			return regOff(v)
		}
		if splat[v] < 0 {
			if w.file[v] == FileF {
				splat[v] = int32(x.nVF * MaxLanes)
				x.nVF++
			} else {
				splat[v] = int32(x.nVI * MaxLanes)
				x.nVI++
			}
		}
		return splat[v]
	}
	sl := func(v int32) int32 {
		if v < 0 {
			return -1
		}
		return slot[v]
	}

	// Prologue and constants.
	isConst := make([]bool, w.n)
	for _, in := range pro {
		if in.op == FConst || in.op == IConst {
			isConst[in.dst] = true
			x.consts = append(x.consts, xconst{slot: slot[in.dst], val: in.imm, file: w.file[in.dst]})
			continue
		}
		x.pro = append(x.pro, xinst{op: xScalar, sop: in.op, d: slot[in.dst], a: sl(in.a), b: sl(in.b), c: sl(in.c), sp: -1, imm: in.imm, imm2: in.imm2})
	}
	x.proCache, x.proKey, x.proKeyN = prologueKey(x.pro)

	// Body.
	for pc := range body {
		in := body[pc]
		xi := xinst{op: xop(in.op), d: -1, a: -1, b: -1, c: -1, sp: -1, imm: in.imm, imm2: in.imm2}
		closeAt := func(c int32, pos int) uint32 { return uint32(armEnd(body, st, c, pos)) }
		switch in.op {
		case If:
			xi.imm = uint32(st.match[pc])
			if uni[in.a] {
				xi.op = xIfS
				xi.a = slot[in.a]
			} else {
				xi.a = regOff(in.a)
			}
		case Else:
			xi.imm = uint32(st.match[pc])
		case EndIf, EndLoop:
			op := st.match[pc]
			xi.imm = uint32(op) + 1 // EndLoop: body start
			xi.imm2 = closeAt(st.encl[op], int(op))
		case Loop:
			xi.imm = uint32(st.match[pc])
		case Break, Continue, Ret, Discard:
			xi.imm = uint32(st.match[pc])
			xi.imm2 = closeAt(st.encl[pc], pc)
		case Tex:
			t := in.tex
			xt := xtex{op: t.op, typ: p.Samplers[t.op.Sampler].Type, samp: -1, ref: -1, lod: -1}
			xt.shape = shapeOf(xt.typ)
			if t.samp >= 0 {
				if uni[t.samp] {
					xt.samp, xt.sampS = slot[t.samp], true
				} else {
					xt.samp = regOff(t.samp)
				}
			}
			xt.ncoord = len(t.coord)
			for k, c := range t.coord {
				xt.coord[k] = vec(c)
			}
			if t.ref >= 0 {
				xt.ref = vec(t.ref)
			}
			if t.lod >= 0 {
				xt.lod = vec(t.lod)
			}
			xt.ngrad = len(t.dpdx)
			for k := range t.dpdx {
				xt.dpdx[k] = vec(t.dpdx[k])
				xt.dpdy[k] = vec(t.dpdy[k])
			}
			for k := 0; k < 4; k++ {
				xt.dst[k] = -1
				if t.dst[k] >= 0 {
					xt.dst[k] = regOff(t.dst[k])
					xt.maskDst[k] = masked(pc, t.dst[k])
				}
			}
			xi.imm = uint32(len(x.tex))
			x.tex = append(x.tex, xt)
		default:
			if in.dst >= 0 && uni[in.dst] {
				xi = xinst{op: xScalar, sop: in.op, d: slot[in.dst], a: sl(in.a), b: sl(in.b), c: sl(in.c), sp: -1, imm: in.imm, imm2: in.imm2}
				bodyScalarDefs = append(bodyScalarDefs, [2]int32{in.dst, int32(len(x.body))})
				break
			}
			s := &opSigs[in.op]
			if in.dst >= 0 {
				xi.d = regOff(in.dst)
				if w.file[in.dst] == FileI {
					xi.fl |= flDstI
				}
				if masked(pc, in.dst) {
					xi.fl |= flMask
				}
			}
			switch s.kind {
			case kLoadA, kStoreA:
				xi.imm = uint32(arrBase[in.imm])
				xi.imm2 = uint32(p.Arrays[in.imm].Len)
				if s.kind == kStoreA {
					xi.fl |= flMask // stores always honour the mask
				}
			}
			selectVariant(&xi, &in, uni, slot, vec)
		}
		x.body = append(x.body, xi)
	}
	for _, d := range bodyScalarDefs {
		x.body[d[1]].sp = splat[d[0]]
	}
	for i := range x.body {
		x.body[i].rk = runKind(&x.body[i])
	}
	// Uniform outputs read their splat row.
	for i := range p.Outputs {
		ov := &p.Outputs[i]
		for _, r := range ov.Regs {
			if v, ok := w.outWeb[ov.File][r]; ok && v >= 0 && uni[v] && hoist[v] {
				vec(v)
			}
		}
	}
	// Splats of hoisted webs.
	for v := int32(0); v < int32(w.n); v++ {
		if splat[v] < 0 || !hoist[v] {
			continue
		}
		sp := xsplat{row: splat[v], slot: slot[v], file: w.file[v]}
		if isConst[v] {
			x.cSplat = append(x.cSplat, sp)
		} else {
			x.proSplat = append(x.proSplat, sp)
		}
	}
	// Scratch rows.
	x.scrF = int32(x.nVF * MaxLanes)
	x.dumF = x.scrF + MaxLanes
	x.nVF += 2
	x.scrI = int32(x.nVI * MaxLanes)
	x.dumI = x.scrI + MaxLanes
	x.nVI += 2
	if size() > l.MaxMachineBytes {
		return nil, errTooComplex
	}

	// Interface.
	e := &Exec{
		Stage:        p.Stage,
		UniformWords: p.UniformWords,
		Samplers:     append([]Sampler(nil), p.Samplers...),
		Blocks:       append([]Block(nil), p.Blocks...),
		prog:         p,
		code:         x,
	}
	for f := 0; f < 2; f++ {
		e.inRow[f] = map[Reg]int{}
		e.outRow[f] = map[Reg]int{}
	}
	ioVar := func(v *Var) IOVar {
		return IOVar{Name: v.Name, Type: v.Type, Array: v.Array, Location: v.Location, Builtin: v.Builtin, Interp: v.Interp, File: v.File}
	}
	liveAtEntry := func(v int32) bool {
		i := vidx[v]
		return i >= 0 && nb > 0 && hasBit(row(lin, 0), i)
	}
	for i := range p.Inputs {
		v := &p.Inputs[i]
		iv := ioVar(v)
		for _, r := range v.Regs {
			web := w.inWeb[v.File][r]
			off := int32(-1)
			if liveAtEntry(web) {
				off = regOff(web) // else the input value is never read
			}
			var rw int
			if v.File == FileF {
				if off < 0 {
					off = x.dumF
				}
				rw = len(x.inF)
				x.inF = append(x.inF, off)
			} else {
				if off < 0 {
					off = x.dumI
				}
				rw = len(x.inI)
				x.inI = append(x.inI, off)
			}
			iv.Rows = append(iv.Rows, rw)
			e.inRow[v.File][r] = rw
		}
		e.Inputs = append(e.Inputs, iv)
	}
	for i := range p.Outputs {
		v := &p.Outputs[i]
		iv := ioVar(v)
		for _, r := range v.Regs {
			web := w.outWeb[v.File][r]
			off := regOff(web)
			if web >= 0 && uni[web] && hoist[web] {
				off = splat[web] // read-only for callers
			}
			var rw int
			if v.File == FileF {
				if off < 0 {
					off = x.dumF
				}
				rw = len(x.outF)
				x.outF = append(x.outF, off)
			} else {
				if off < 0 {
					off = x.dumI
				}
				rw = len(x.outI)
				x.outI = append(x.outI, off)
			}
			iv.Rows = append(iv.Rows, rw)
			e.outRow[v.File][r] = rw
		}
		e.Outputs = append(e.Outputs, iv)
		if v.Builtin == FragDepth {
			e.WritesFragDepth = true
		}
	}
	e.NumInF, e.NumInI, e.NumOutF, e.NumOutI = len(x.inF), len(x.inI), len(x.outF), len(x.outI)
	for _, xi := range x.body {
		switch {
		case xi.op == xop(Discard):
			e.UsesDiscard = true
		case xi.op == xop(FDdx) || xi.op == xop(FDdy) || xi.op == xop(FFwidth):
			e.UsesDerivatives = true
		}
	}
	for _, t := range x.tex {
		if t.op.Kind == TexSample || t.op.Kind == TexSampleBias {
			if p.Stage == Fragment {
				e.UsesDerivatives = true
			}
		}
	}
	scal := 0
	for _, xi := range x.body {
		if xi.op == xScalar {
			scal++
		}
	}
	e.Stats = ExecStats{
		InCode: len(p.Code), BodyCode: len(x.body) - scal, ScalarCode: scal, Prologue: len(x.pro),
		VecRegsF: int(nphys[FileF]), VecRegsI: int(nphys[FileI]), ScalarSlots: x.nSF + x.nSI, MachineSize: size(),
	}
	return e, nil
}

// selectVariant fills the operands of a vector instruction, picking a
// variant with scalar operands where one exists and splat rows otherwise.
func selectVariant(xi *xinst, in *tinst, uni []bool, slot []int32, vec func(int32) int32) {
	a, b, c := in.a, in.b, in.c
	isU := func(v int32) bool { return v >= 0 && uni[v] }
	setVec := func() {
		if a >= 0 {
			xi.a = vec(a)
		}
		if b >= 0 {
			xi.b = vec(b)
		}
		if c >= 0 {
			xi.c = vec(c)
		}
	}
	ua, ub, uc := isU(a), isU(b), isU(c)
	switch in.op {
	case FMov, IMov:
		if ua {
			xi.op = xFBcast
			if in.op == IMov {
				xi.op = xIBcast
			}
			xi.a = slot[a]
			return
		}
	case FAdd, FMul:
		vs := xFAddVS
		if in.op == FMul {
			vs = xFMulVS
		}
		if ua != ub {
			if ua {
				a, b = b, a
			}
			xi.op, xi.a, xi.b = vs, vec(a), slot[b]
			return
		}
	case FSub:
		if ub && !ua {
			xi.op, xi.a, xi.b = xFSubVS, vec(a), slot[b]
			return
		}
		if ua && !ub {
			xi.op, xi.a, xi.b = xFSubSV, slot[a], vec(b)
			return
		}
	case FDiv:
		if ub && !ua {
			xi.op, xi.a, xi.b = xFDivVS, vec(a), slot[b]
			return
		}
	case FMin, FMax:
		vs, sv := xFMinVS, xFMinSV
		if in.op == FMax {
			vs, sv = xFMaxVS, xFMaxSV
		}
		if ub && !ua {
			xi.op, xi.a, xi.b = vs, vec(a), slot[b]
			return
		}
		if ua && !ub {
			xi.op, xi.a, xi.b = sv, slot[a], vec(b)
			return
		}
	case FMad:
		if ua && !ub {
			a, b = b, a
			ua, ub = ub, ua
		}
		switch {
		case !ua && ub && !uc:
			xi.op, xi.a, xi.b, xi.c = xFMadVSV, vec(a), slot[b], vec(c)
			return
		case !ua && !ub && uc:
			xi.op, xi.a, xi.b, xi.c = xFMadVVS, vec(a), vec(b), slot[c]
			return
		case !ua && ub && uc:
			xi.op, xi.a, xi.b, xi.c = xFMadVSS, vec(a), slot[b], slot[c]
			return
		}
	case FClamp:
		if !ua && ub && uc {
			xi.op, xi.a, xi.b, xi.c = xFClampVSS, vec(a), slot[b], slot[c]
			return
		}
	case FPow:
		if !ua && ub {
			xi.op, xi.a, xi.b = xFPowVS, vec(a), slot[b]
			return
		}
	case FStep:
		if ua && !ub {
			xi.op, xi.a, xi.b = xFStepSV, slot[a], vec(b)
			return
		}
		if ub && !ua {
			xi.op, xi.a, xi.b = xFStepVS, vec(a), slot[b]
			return
		}
	case FMix:
		if !ua && !ub && uc {
			xi.op, xi.a, xi.b, xi.c = xFMixVVS, vec(a), vec(b), slot[c]
			return
		}
	case FLt, FLe, FGt, FGe, FEq, FNe:
		op := in.op
		if ua && !ub {
			a, b = b, a
			ua, ub = ub, ua
			op = swapCmp(op)
		}
		if ub && !ua {
			xi.op, xi.a, xi.b = cmpVS(op), vec(a), slot[b]
			return
		}
	case IAdd, ISub, IMul, IAnd, IEq, INe, ILt, ILe, IGt, IGe, ULt, ULe, UGt, UGe:
		op := in.op
		if ua && !ub && op != ISub {
			a, b = b, a
			ua, ub = ub, ua
			op = swapCmp(op)
		}
		if ub && !ua {
			xi.op, xi.a, xi.b = intVS(op), vec(a), slot[b]
			return
		}
	}
	setVec()
}

// swapCmp returns op' with op(a, b) == op'(b, a).
func swapCmp(op Op) Op {
	switch op {
	case FLt:
		return FGt
	case FGt:
		return FLt
	case FLe:
		return FGe
	case FGe:
		return FLe
	case ILt:
		return IGt
	case IGt:
		return ILt
	case ILe:
		return IGe
	case IGe:
		return ILe
	case ULt:
		return UGt
	case UGt:
		return ULt
	case ULe:
		return UGe
	case UGe:
		return ULe
	}
	return op // commutative
}

func cmpVS(op Op) xop {
	switch op {
	case FLt:
		return xFLtVS
	case FLe:
		return xFLeVS
	case FGt:
		return xFGtVS
	case FGe:
		return xFGeVS
	case FEq:
		return xFEqVS
	}
	return xFNeVS
}

func intVS(op Op) xop {
	switch op {
	case IAdd:
		return xIAddVS
	case ISub:
		return xISubVS
	case IMul:
		return xIMulVS
	case IAnd:
		return xIAndVS
	case IEq:
		return xIEqVS
	case INe:
		return xINeVS
	case ILt:
		return xILtVS
	case ILe:
		return xILeVS
	case IGt:
		return xIGtVS
	case IGe:
		return xIGeVS
	case ULt:
		return xULtVS
	case ULe:
		return xULeVS
	case UGt:
		return xUGtVS
	}
	return xUGeVS
}

// maxProKeyWords bounds the per-batch comparison that decides whether the
// cached prologue is still valid.
const maxProKeyWords = 1024

// prologueKey returns the uniform word ranges the prologue reads (merged,
// sorted) and whether caching it is allowed: block loads (whose backing
// bytes the caller may change in place) and very large key sets disable it.
func prologueKey(pro []xinst) (bool, [][2]uint32, int) {
	var rs [][2]uint32
	for i := range pro {
		xi := &pro[i]
		switch xi.sop {
		case FLoadU, ILoadU:
			rs = append(rs, [2]uint32{xi.imm, xi.imm + 1})
		case FLoadUX, ILoadUX:
			rs = append(rs, [2]uint32{xi.imm, xi.imm + xi.imm2})
		case FLoadB, ILoadB:
			return false, nil, 0
		default:
			if opSigs[xi.sop].kind != kPure {
				return false, nil, 0
			}
		}
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i][0] < rs[j][0] })
	var out [][2]uint32
	total := 0
	for _, r := range rs {
		if r[1] <= r[0] {
			continue
		}
		if k := len(out) - 1; k >= 0 && r[0] <= out[k][1] {
			out[k][1] = max(out[k][1], r[1])
			continue
		}
		out = append(out, r)
	}
	for _, r := range out {
		total += int(r[1] - r[0])
	}
	if total > maxProKeyWords {
		return false, nil, 0
	}
	return true, out, total
}
