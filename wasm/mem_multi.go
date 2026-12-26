package wasm

import (
	"math"

	"browser/wasm/internal/wazero/leb128"
)

// Multi-memory and memory64 (64-bit addresses on memories and tables).
//
// Accesses to memory 0 of a 32-bit memory keep the fast encoding (address
// slot + 32-bit offset). Any other access is preceded by opMemSel{a: aux}
// whose aux entries hold the memory index and the 64-bit offset: run
// computes the effective address in 64 bits, checks it against the chosen
// memory and executes the access instruction on a rebased view of that
// memory (see memSel). Bulk instructions on memories other than 0 use the
// opMemory*X forms. 64-bit operands of bulk memory and table instructions
// are first saturated to 32 bits by opSat64: memories and tables are far
// smaller than 2^32 bytes or entries, so a saturated operand is out of
// bounds exactly when the original one is.

// memType returns memory mi's type at translation time.
func (t *translator) memType(mi uint32) *MemoryType {
	if uint64(mi) >= uint64(len(t.m.mems)) {
		panic(errBadBody)
	}
	return t.m.mems[mi]
}

// memarg reads a memory immediate: alignment flags (bit 6: a memory index
// follows), the memory index and the offset (64-bit on 64-bit memories).
func (t *translator) memarg() (mi uint32, off uint64) {
	if t.u32()&0x40 != 0 {
		mi = t.u32()
	}
	if t.memType(mi).Is64 {
		return mi, t.u64()
	}
	return mi, uint64(t.u32())
}

// memSel returns the offset immediate for an access to memory mi at off,
// after emitting opMemSel when the access needs the general path. Call it
// right before emitting the access (after its operands are in slots).
func (t *translator) memSel(mi uint32, off uint64) uint32 {
	if mi == 0 && off <= math.MaxUint32 && !t.memType(0).Is64 {
		return uint32(off)
	}
	i := len(t.brTable)
	t.brTable = append(t.brTable, mi, uint32(off), uint32(off>>32))
	t.emit(opMemSel, uint32(i), 0, 0)
	return 0
}

func (t *translator) u64() uint64 {
	if t.pc > len(t.body) {
		panic(errBadBody)
	}
	v, n, err := leb128.LoadUint64(t.body[t.pc:])
	if err != nil {
		panic(errBadBody)
	}
	t.pc += int(n)
	return v
}

// sat64 saturates the 64-bit operand at stack index i to 32 bits.
func (t *translator) sat64(i int) {
	o := t.stack[i]
	if o.kind == kConst {
		if o.k > math.MaxUint32 {
			o.k = math.MaxUint32
		}
		o.t = I32
		t.stack[i] = o
		return
	}
	h := t.home(i)
	t.emit(opSat64, h, t.slotOf(o, i), 0)
	t.stack[i] = opnd{kind: kTemp, t: I32, slot: h}
}

// sat64Top saturates those of the top n operands whose bit is set in mask
// (bit 0: the deepest of the n).
func (t *translator) sat64Top(n int, mask uint) {
	base := len(t.stack) - n
	if base < 0 {
		panic(errBadBody)
	}
	for k := 0; k < n; k++ {
		if mask&(1<<k) != 0 {
			t.sat64(base + k)
		}
	}
}

// grow64 sign-extends a 32-bit grow result into the i64 result of a 64-bit
// memory or table (-1 stays -1).
func (t *translator) grow64() {
	top := len(t.stack) - 1
	o := t.stack[top]
	t.emitDest(opI64ExtendI32S, o.slot, o.slot, 0)
	t.stack[top].t = I64
}

func (t *translator) tableIs64(tab uint32) bool {
	if uint64(tab) >= uint64(len(t.m.tableTypes)) {
		panic(errBadBody)
	}
	return t.m.tableTypes[tab].Is64
}

// ---- interpreter ----

// memAt returns memory mi of inst.
func (inst *Instance) memAt(mi uint32) *Memory {
	if mi == 0 {
		return inst.mem
	}
	return inst.mems[mi]
}

func isAtomicOp(op uint16) bool { return op >= opAtomicLoad && op <= opAtomicWait }

func isLaneMemOp(op uint16) bool { return op >= opV128Load8Lane && op <= opV128Store64Lane }

func memAddrSlot(in *instr) uint32 {
	switch {
	case isAtomicOp(in.op):
		return in.a
	case isLaneMemOp(in.op):
		return in.b & 0xffffff
	}
	return in.b
}

// memSel executes the access that follows the opMemSel at code[pc-1] and
// returns the pc after it.
func (s *Store) memSel(fc *fastCtx, inst *Instance, cf *compiledFunc, pc int, r, h []uint64) (int, error) {
	code := cf.code
	sel := &code[pc-1]
	aux := cf.brTable[sel.a : sel.a+3]
	m := inst.memAt(aux[0])
	off := uint64(aux[1]) | uint64(aux[2])<<32
	var buf [3]instr
	n := 0
	if code[pc].op == opSIMDExt {
		buf[0] = code[pc]
		n = 1
	}
	acc := code[pc+n]
	slot := memAddrSlot(&acc)
	addr := r[slot]
	if !m.typ.Is64 {
		addr = uint64(uint32(addr))
	}
	if isAtomicOp(acc.op) {
		n := uint64(1) << atomicLog2(&acc)
		lim := memLimitOf(m)
		if off > lim || n > lim-off {
			return pc, trap(TrapMemoryOutOfBounds) // V8: static bound before alignment
		}
	}
	m.refresh()
	data := m.data
	ea := addr + off
	if ea < addr || ea > uint64(len(data)) {
		return pc, trap(TrapMemoryOutOfBounds)
	}
	// ea <= len(data) < 2^32, so addr fits 32 bits and equals the slot's
	// low half: rebase the memory so that slot + c' addresses ea, with c'
	// keeping ea's alignment (atomics check it).
	c := off & 7
	base := ea - uint64(uint32(r[slot])) - c
	mem := data[base:]
	if n == 1 && acc.op <= opV128Load64Lane && isLaneMemOp(acc.op) {
		buf[0].a = uint32(c)
	} else {
		acc.c = uint32(c)
	}
	buf[n] = acc
	buf[n+1] = instr{op: opMemSel}
	next := pc + n + 1
	switch {
	case acc.op >= opSIMDBase:
		simdRun(fc, buf[:n+2], 0, r, h, mem)
	case isAtomicOp(acc.op):
		if err := s.atomicOpMem(inst, m, base, &buf[n], r, mem); err != nil {
			return next, err
		}
	default:
		fast(fc, buf[:n+2], 0, r, mem)
	}
	if fc.err != nil {
		err := fc.err
		fc.err = nil
		return next, err
	}
	return next, nil
}

// memGrowX implements memory.grow on memory mi (delta already saturated).
func (s *Store) memGrowX(fc *fastCtx, inst *Instance, mi uint32, delta uint32) (uint64, error) {
	m := inst.memAt(mi)
	if err := s.bulkPoll(fc, inst, uint64(delta)+uint64(len(m.data)>>16)); err != nil {
		return 0, err
	}
	old, ok := m.Grow(delta)
	if !ok {
		return 0xffffffff, nil
	}
	return uint64(old), nil
}

// memBulkX implements memory.fill/copy/init on non-zero or 64-bit memories
// (operands at r[a...], checked in full 64-bit arithmetic for memory64).
func (s *Store) memBulkX(fc *fastCtx, inst *Instance, in *instr, r []uint64) error {
	a := in.a
	switch in.op {
	case opMemoryFillX:
		m := inst.memAt(in.c)
		m.refresh()
		d, n := r[a], r[a+2]
		if !m.typ.Is64 {
			d, n = uint64(uint32(d)), uint64(uint32(n))
		}
		if err := s.bulkPoll(fc, inst, n>>16); err != nil {
			return err
		}
		size := uint64(len(m.data))
		if d > size || n > size-d {
			return trap(TrapMemoryOutOfBounds)
		}
		fill(m.data[d:d+n], byte(r[a+1]))
	case opMemoryCopyX:
		dm, sm := inst.memAt(in.b), inst.memAt(in.c)
		dm.refresh()
		sm.refresh()
		d, sa, n := r[a], r[a+1], r[a+2]
		if !dm.typ.Is64 {
			d = uint64(uint32(d))
		}
		if !sm.typ.Is64 {
			sa = uint64(uint32(sa))
		}
		if !dm.typ.Is64 || !sm.typ.Is64 {
			n = uint64(uint32(n))
		}
		if err := s.bulkPoll(fc, inst, n>>16); err != nil {
			return err
		}
		dsize, ssize := uint64(len(dm.data)), uint64(len(sm.data))
		if d > dsize || n > dsize-d || sa > ssize || n > ssize-sa {
			return trap(TrapMemoryOutOfBounds)
		}
		copy(dm.data[d:d+n], sm.data[sa:sa+n])
	case opMemoryInitX:
		m := inst.memAt(in.c)
		m.refresh()
		seg := inst.data[in.b]
		d := r[a]
		if !m.typ.Is64 {
			d = uint64(uint32(d))
		}
		sa := uint64(uint32(r[a+1]))
		n := uint64(uint32(r[a+2]))
		if err := s.bulkPoll(fc, inst, n>>16); err != nil {
			return err
		}
		msize, ssize := uint64(len(m.data)), uint64(len(seg))
		if d > msize || n > msize-d {
			return trap(TrapMemoryOutOfBounds)
		}
		if sa > ssize || n > ssize-sa {
			return trap(TrapDataSegmentOutOfBounds)
		}
		copy(m.data[d:d+n], seg[sa:sa+n])
	}
	return nil
}

func sat32(v uint64) uint64 {
	if v > math.MaxUint32 {
		return math.MaxUint32
	}
	return v
}

// copyMask64 is the sat64Top mask of a copy between a destination and a source
// of the given address widths (the length is 64-bit when both are).
func copyMask64(d, s bool) uint {
	var m uint
	if d {
		m |= 1
	}
	if s {
		m |= 2
	}
	if d && s {
		m |= 4
	}
	return m
}

// atomicOperands is the operand count of atomic instruction sub (0: none
// or unknown).
func atomicOperands(sub uint32) int {
	switch {
	case sub == 0x00:
		return 2
	case sub == 0x01 || sub == 0x02:
		return 3
	case sub >= 0x10 && sub <= 0x16:
		return 1
	case sub >= 0x17 && sub <= 0x47:
		return 2
	case sub >= 0x48 && sub <= 0x4e:
		return 3
	}
	return 0
}
