package wasm

import (
	"encoding/binary"
	"math"
	"time"

	"browser/internal/sharedmem"
)

// Atomic instructions (threads proposal). On a shared memory they go
// through sharedmem (sequentially consistent, safe against other agents
// touching the same buffer). A non-shared memory is only touched by its
// own agent's goroutine, so there they are ordinary accesses that
// additionally trap when the address is not aligned to the access size.

// atomicEA computes and checks the effective address of an access of
// 1<<log2 bytes, in V8's order: an access whose static offset cannot fit
// the memory's declared maximum (limit, in bytes) is out of bounds; else
// misalignment is checked before the bounds (an unaligned out-of-bounds
// access is "unaligned").
func atomicEA(mem []byte, addr uint64, off uint32, log2 uint32, limit uint64) (uint64, error) {
	ea := uint64(uint32(addr)) + uint64(off)
	n := uint64(1) << log2
	if uint64(off)+n > limit {
		return 0, trap(TrapMemoryOutOfBounds)
	}
	if ea&(n-1) != 0 {
		return 0, trap(TrapUnalignedAtomic)
	}
	if ea+n > uint64(len(mem)) {
		return 0, trap(TrapMemoryOutOfBounds)
	}
	return ea, nil
}

func loadN(mem []byte, ea uint64, log2 uint32) uint64 {
	switch log2 {
	case 0:
		return uint64(mem[ea])
	case 1:
		return uint64(binary.LittleEndian.Uint16(mem[ea:]))
	case 2:
		return uint64(binary.LittleEndian.Uint32(mem[ea:]))
	default:
		return binary.LittleEndian.Uint64(mem[ea:])
	}
}

func storeN(mem []byte, ea uint64, log2 uint32, v uint64) {
	switch log2 {
	case 0:
		mem[ea] = byte(v)
	case 1:
		binary.LittleEndian.PutUint16(mem[ea:], uint16(v))
	case 2:
		binary.LittleEndian.PutUint32(mem[ea:], uint32(v))
	default:
		binary.LittleEndian.PutUint64(mem[ea:], v)
	}
}

func sizeMask(log2 uint32) uint64 {
	if log2 >= 3 {
		return ^uint64(0)
	}
	return 1<<(8<<log2) - 1
}

// atomicLog2 returns log2 of the access size of an atomic IR instruction.
func atomicLog2(in *instr) uint32 {
	if in.op == opAtomicRMW {
		return in.b & 15
	}
	return in.b
}

// memLimit is the declared maximum size in bytes of inst's memory (4 GiB
// without a maximum).
func memLimit(inst *Instance) uint64 { return memLimitOf(inst.mem) }

// memLimitOf is memLimit for memory m.
func memLimitOf(m *Memory) uint64 {
	if m != nil && m.typ.HasMax {
		return uint64(m.typ.Max) * PageSize
	}
	return MaxPages * PageSize
}

// atomicOp executes one atomic IR instruction of inst on the frame r; mem
// is the caller's view of inst's memory (refreshed by run before slow-path
// instructions).
func (s *Store) atomicOp(inst *Instance, in *instr, r []uint64, mem []byte) error {
	return s.atomicOpMem(inst, inst.mem, 0, in, r, mem)
}

// atomicOpMem is atomicOp on memory m, whose bytes from base on are mem
// (multi-memory and memory64 accesses, see memSel).
func (s *Store) atomicOpMem(inst *Instance, m *Memory, base uint64, in *instr, r []uint64, mem []byte) error {
	log2 := atomicLog2(in)
	ea, err := atomicEA(mem, r[in.a], in.c, log2, memLimitOf(m))
	if err != nil {
		return err
	}
	if m != nil && m.buf != nil {
		return s.atomicShared(inst, m.buf, in, r, int(base+ea), 1<<log2)
	}
	switch in.op {
	case opAtomicLoad:
		r[in.a] = loadN(mem, ea, log2)
	case opAtomicStore:
		storeN(mem, ea, log2, r[in.a+1])
	case opAtomicRMW:
		old, v := loadN(mem, ea, log2), r[in.a+1]
		var n uint64
		switch in.b >> 4 {
		case 0:
			n = old + v
		case 1:
			n = old - v
		case 2:
			n = old & v
		case 3:
			n = old | v
		case 4:
			n = old ^ v
		default:
			n = v
		}
		storeN(mem, ea, log2, n)
		r[in.a] = old
	case opAtomicCmpxchg:
		old := loadN(mem, ea, log2)
		if old == r[in.a+1]&sizeMask(log2) {
			storeN(mem, ea, log2, r[in.a+2])
		}
		r[in.a] = old
	case opAtomicNotify:
		r[in.a] = 0 // nobody can wait on a non-shared memory
	case opAtomicWait:
		return trap(TrapWaitUnshared)
	}
	return nil
}

// atomicShared executes an atomic instruction on a shared memory; off and
// size are checked (in bounds of the agent's view, aligned).
func (s *Store) atomicShared(inst *Instance, b *sharedmem.Buffer, in *instr, r []uint64, off, size int) error {
	switch in.op {
	case opAtomicLoad:
		r[in.a] = b.Load(off, size)
	case opAtomicStore:
		b.Store(off, size, r[in.a+1])
	case opAtomicRMW:
		r[in.a] = b.RMW(off, size, sharedmem.Op(in.b>>4), r[in.a+1])
	case opAtomicCmpxchg:
		r[in.a] = b.CompareExchange(off, size, r[in.a+1], r[in.a+2])
	case opAtomicNotify:
		count := -1 // all waiters
		if c := uint32(r[in.a+1]); uint64(c) <= math.MaxInt32 {
			count = int(c)
		}
		r[in.a] = uint64(uint32(b.Notify(off, count)))
	case opAtomicWait:
		res, err := s.wait(inst, b, off, size, r[in.a+1], int64(r[in.a+2]))
		if err != nil {
			return err
		}
		r[in.a] = res
	}
	return nil
}

// errWaitInterrupted is returned when a wait was interrupted through the
// agent but Config.Poll did not report an error.
var errWaitInterrupted = &Trap{Code: TrapInterrupted, Msg: "memory.atomic.wait interrupted"}

// wait implements memory.atomic.wait32/64 on a shared memory: result 0
// "ok" (notified), 1 "not-equal", 2 "timed-out"; timeout in nanoseconds,
// negative for none. It traps when the agent cannot block (V8 does so even
// when the value differs). An interrupt of the agent (worker termination,
// stop-script, time limit) wakes it; the running code is then aborted
// through Config.Poll's error, as a Poll abort is (inst left trapped).
func (s *Store) wait(inst *Instance, b *sharedmem.Buffer, off, size int, expected uint64, timeout int64) (uint64, error) {
	a := s.cfg.Agent
	if !a.CanBlock() {
		return 0, trap(TrapWaitUnshared)
	}
	d := sharedmem.Forever
	if timeout >= 0 {
		d = time.Duration(timeout)
	}
	switch b.Wait(a, off, size, expected, d) {
	case sharedmem.WaitOK:
		return 0, nil
	case sharedmem.WaitNotEqual:
		return 1, nil
	case sharedmem.WaitTimedOut:
		return 2, nil
	case sharedmem.WaitInterrupted:
		if err := s.pollAt(inst); err != nil {
			return 0, err
		}
		s.pollAborted = true
		inst.interrupted = true
		return 0, errWaitInterrupted
	}
	return 0, trap(TrapMemoryOutOfBounds) // WaitInvalid: checked by the caller
}
