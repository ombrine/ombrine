package sir

import (
	"encoding/binary"
	"math"
)

// Interpreter. A batch runs the per-batch scalar prologue (uniform
// expressions), then the body: vector instructions loop over the batch's
// lanes (nl = lane count rounded up to 8) on contiguous float32/int32 rows,
// scalar instructions update lane-invariant slots, and structured control
// flow maintains execution masks. A vector write under a partial mask is
// computed into a scratch row and blended, unless the optimiser proved
// that no inactive lane can need the destination's old value.

// frame is one open If or Loop.
type frame struct {
	saved uint64 // exec at the construct's entry
	then  uint64 // If: lanes that took the then-arm
	brk   uint64 // Loop: lanes that left the loop
	cont  uint64 // Loop: lanes waiting for the next iteration
	outer int32  // Loop: index of the enclosing loop frame (-1)
}

func newMachine(e *Exec) *Machine {
	x := e.code
	m := &Machine{e: e, x: x, stage: e.Stage}
	m.vf = make([]float32, x.nVF*MaxLanes)
	m.vi = make([]int32, x.nVI*MaxLanes)
	m.sf = make([]float32, x.nSF)
	m.si = make([]int32, x.nSI)
	m.stack = make([]frame, x.maxDepth+1)
	m.proWords = make([]uint32, x.proKeyN)
	row := func() []float32 { return make([]float32, MaxLanes) }
	rowI := func() []int32 { return make([]int32, MaxLanes) }
	for k := 0; k < 4; k++ {
		m.texF[k], m.texI[k] = row(), rowI()
	}
	for k := 0; k < 3; k++ {
		m.tcrd[k], m.tdx[k], m.tdy[k] = row(), row(), row()
	}
	m.tlod, m.tref, m.tzero, m.tzi = row(), row(), row(), rowI()
	for _, c := range x.consts {
		if c.file == FileF {
			m.sf[c.slot] = math.Float32frombits(c.val)
		} else {
			m.si[c.slot] = int32(c.val)
		}
	}
	for _, s := range x.cSplat {
		m.splat(s, MaxLanes)
	}
	return m
}

// prologueValid reports whether the prologue results from an earlier
// batch can be reused: the uniform words it reads are unchanged. The body
// never writes hoisted slots or their splat rows.
func (m *Machine) prologueValid(env *Env) bool {
	if !m.proOK {
		return false
	}
	u, k := env.Uniforms, 0
	for _, r := range m.x.proKey {
		if int(r[1]) > len(u) {
			return false
		}
		for _, w := range u[r[0]:r[1]] {
			if w != m.proWords[k] {
				return false
			}
			k++
		}
	}
	return true
}

func (m *Machine) splat(s xsplat, nl int) {
	if s.file == FileF {
		v := m.sf[s.slot]
		d := m.vf[s.row : s.row+int32(nl)]
		for i := range d {
			d[i] = v
		}
	} else {
		v := m.si[s.slot]
		d := m.vi[s.row : s.row+int32(nl)]
		for i := range d {
			d[i] = v
		}
	}
}

// laneMask returns bits [0, n).
func laneMask(n int) uint64 {
	if n >= 64 {
		return ^uint64(0)
	}
	return uint64(1)<<uint(n) - 1
}

func (m *Machine) runBatch(env *Env, n int, init uint64) (disc uint64, err error) {
	x := m.x
	if env == nil || len(env.Uniforms) < m.e.UniformWords {
		return 0, ErrEnv
	}
	b := env.Budget
	if b != nil && b.reason.Load() != 0 {
		return 0, ErrBudget
	}
	defer func() {
		if r := recover(); r != nil {
			disc, err = 0, ErrInternal
		}
		m.env = nil
	}()
	nl := (n + 7) &^ 7
	m.nl = nl
	m.env = env
	m.init = init
	if !m.prologueValid(env) {
		m.proOK = false
		for i := range x.pro {
			m.scalar(&x.pro[i])
		}
		fill := nl
		if x.proCache {
			fill = MaxLanes // later batches may be wider
		}
		for _, s := range x.proSplat {
			m.splat(s, fill)
		}
		if x.proCache {
			k := 0
			for _, r := range x.proKey {
				k += copy(m.proWords[k:], env.Uniforms[r[0]:r[1]])
			}
			m.proOK = true
		}
	}
	for o := x.arrF[0]; o < x.arrF[1]; o += MaxLanes {
		clear(m.vf[o : o+int32(nl)])
	}
	for o := x.arrI[0]; o < x.arrI[1]; o += MaxLanes {
		clear(m.vi[o : o+int32(nl)])
	}
	steps, ok := m.run(b)
	if ok && b != nil {
		ok = m.charge(b, steps*int64(nl))
	}
	if !ok {
		return 0, ErrBudget
	}
	return m.discards, nil
}

// charge consumes n lane-instructions and checks the deadline once per
// clockQuantum lane-instructions of this machine.
func (m *Machine) charge(b *Budget, n int64) bool {
	if !b.consume(n) {
		return false
	}
	m.clockDebt += n
	if m.clockDebt >= clockQuantum {
		m.clockDebt = 0
		return !b.Exceeded()
	}
	return true
}

// backEdgeLaneInsts is how many lane-instructions a batch may run between
// budget charges inside loops.
const backEdgeLaneInsts = 1 << 16

// run executes the body. It returns the instructions executed since the
// last charge and false when the budget expired.
func (m *Machine) run(b *Budget) (int64, bool) {
	x := m.x
	body := x.body
	nl := m.nl
	exec := m.init
	m.retired, m.discards = 0, 0
	full := m.init
	sp := 0
	lp := int32(-1)
	stack := m.stack
	var steps, charged int64
	quantum := int64(backEdgeLaneInsts / nl)
	disabled := func() uint64 {
		d := m.retired
		if lp >= 0 {
			d |= stack[lp].brk | stack[lp].cont
		}
		return d
	}
	for pc := 0; pc < len(body); pc++ {
		xi := &body[pc]
		steps++
		if rk := xi.rk; rk == rkVec || (rk == rkVecMask && exec == full) {
			m.vecOp(xi, xi.d)
			continue
		}
		switch xi.op {
		case xop(If), xIfS:
			var cm uint64
			if xi.op == xIfS {
				if m.si[xi.a] != 0 {
					cm = exec
				}
			} else {
				c := m.vi[xi.a : xi.a+int32(nl)]
				for i, v := range c {
					if v != 0 {
						cm |= 1 << uint(i)
					}
				}
			}
			f := &stack[sp]
			sp++
			f.saved = exec
			f.then = exec & cm
			exec = f.then
			if exec == 0 {
				pc = int(xi.imm) - 1
			}
		case xop(Else):
			f := &stack[sp-1]
			exec = f.saved &^ f.then &^ disabled()
			if exec == 0 {
				pc = int(xi.imm) - 1
			}
		case xop(EndIf):
			sp--
			exec = stack[sp].saved &^ disabled()
			if exec == 0 {
				pc = int(xi.imm2) - 1
			}
		case xop(Loop):
			f := &stack[sp]
			f.saved, f.brk, f.cont, f.outer = exec, 0, 0, lp
			lp = int32(sp)
			sp++
		case xop(EndLoop):
			if steps-charged >= quantum {
				if b != nil && !m.charge(b, (steps-charged)*int64(nl)) {
					return 0, false
				}
				charged = steps
			}
			f := &stack[lp]
			exec = (exec | f.cont) &^ m.retired &^ f.brk
			f.cont = 0
			if exec != 0 {
				pc = int(xi.imm) - 1
				continue
			}
			exec = f.saved &^ m.retired
			lp = f.outer
			sp--
			if exec == 0 {
				pc = int(xi.imm2) - 1
			}
		case xop(Break):
			stack[lp].brk |= exec
			exec = 0
			pc = int(xi.imm2) - 1
		case xop(Continue):
			stack[lp].cont |= exec
			exec = 0
			pc = int(xi.imm2) - 1
		case xop(Ret):
			m.retired |= exec
			exec = 0
			pc = int(xi.imm2) - 1
		case xop(Discard):
			m.retired |= exec
			m.discards |= exec
			full = m.init &^ m.discards
			exec = 0
			pc = int(xi.imm2) - 1
		case xScalar:
			m.scalar(xi)
		case xop(Tex):
			m.exec = exec
			m.texOp(&x.tex[xi.imm], exec, exec != full)
		case xop(FStoreA), xop(IStoreA):
			m.store(xi, exec, exec == full)
		default:
			d := xi.d
			blend := xi.fl&flMask != 0 && exec != full
			if blend {
				if xi.fl&flDstI != 0 {
					d = x.scrI
				} else {
					d = x.scrF
				}
			}
			m.vecOp(xi, d)
			if blend {
				if xi.fl&flDstI != 0 {
					blendI(m.vi[xi.d:xi.d+int32(nl)], m.vi[d:d+int32(nl)], exec)
				} else {
					blendF(m.vf[xi.d:xi.d+int32(nl)], m.vf[d:d+int32(nl)], exec)
				}
			}
		}
	}
	return steps - charged, true
}

func blendF(d, s []float32, mask uint64) {
	s = s[:len(d)]
	for i := range d {
		if mask&(1<<uint(i)) != 0 {
			d[i] = s[i]
		}
	}
}

func blendI(d, s []int32, mask uint64) {
	s = s[:len(d)]
	for i := range d {
		if mask&(1<<uint(i)) != 0 {
			d[i] = s[i]
		}
	}
}

func (m *Machine) store(xi *xinst, exec uint64, full bool) {
	nl := m.nl
	base := int(xi.imm)
	ln := int32(xi.imm2)
	idx := m.vi[xi.a : xi.a+int32(nl)]
	for i := 0; i < nl; i++ {
		if !full && exec&(1<<uint(i)) == 0 {
			continue
		}
		k := min(max(idx[i], 0), ln-1)
		o := base + int(k)*MaxLanes + i
		if xi.op == xop(FStoreA) {
			m.vf[o] = m.vf[int(xi.b)+i]
		} else {
			m.vi[o] = m.vi[int(xi.b)+i]
		}
	}
}

// uniform storage access (bounds: Env.Uniforms has at least UniformWords
// words, checked per batch; Verify bounds Imm/Imm2).
func (m *Machine) uword(w uint32) uint32 { return m.env.Uniforms[w] }

func (m *Machine) blockWord(blk uint32, off int64) uint32 {
	bl := m.env.Blocks
	if int64(blk) >= int64(len(bl)) {
		return 0
	}
	b := bl[blk]
	if off < 0 || off+4 > int64(len(b)) {
		return 0
	}
	return binary.LittleEndian.Uint32(b[off : off+4])
}

func clampIdx(i int32, n uint32) uint32 {
	if i < 0 {
		return 0
	}
	if uint32(i) >= n {
		return n - 1
	}
	return uint32(i)
}

// scalar executes a scalar instruction on slots.
func (m *Machine) scalar(xi *xinst) {
	s := &opSigs[xi.sop]
	rd := func(o opnd, sl int32) uint32 {
		if sl < 0 || o == oN {
			return 0
		}
		if o == oF {
			return math.Float32bits(m.sf[sl])
		}
		return uint32(m.si[sl])
	}
	var r uint32
	switch xi.sop {
	case FLoadU, ILoadU:
		r = m.uword(xi.imm)
	case FLoadUX, ILoadUX:
		r = m.uword(xi.imm + clampIdx(m.si[xi.a], xi.imm2))
	case FLoadB, ILoadB:
		off := int64(xi.imm2)
		if xi.a >= 0 {
			off += int64(m.si[xi.a])
		}
		r = m.blockWord(xi.imm, off)
	default:
		r = evalPure(xi.sop, rd(s.a, xi.a), rd(s.b, xi.b), rd(s.c, xi.c), xi.imm)
	}
	if s.dst == oF {
		v := math.Float32frombits(r)
		m.sf[xi.d] = v
		if xi.sp >= 0 {
			d := m.vf[xi.sp : xi.sp+int32(m.nl)]
			for i := range d {
				d[i] = v
			}
		}
	} else {
		v := int32(r)
		m.si[xi.d] = v
		if xi.sp >= 0 {
			d := m.vi[xi.sp : xi.sp+int32(m.nl)]
			for i := range d {
				d[i] = v
			}
		}
	}
}
