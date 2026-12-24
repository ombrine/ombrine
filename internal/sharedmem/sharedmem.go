// Package sharedmem is the memory shared between agents (a window and its
// dedicated workers): the backing store of SharedArrayBuffers and shared
// WebAssembly memories, the atomic operations on it (ECMAScript Atomics,
// the Wasm threads proposal) and the waiter lists of Atomics.wait /
// Atomics.notify / Atomics.waitAsync and memory.atomic.wait / notify.
//
// js and wasm both build on it, so a SharedArrayBuffer and the shared
// Wasm memory it views use one Buffer, one set of atomics and one waiter
// table: Atomics.notify wakes memory.atomic.wait32 and the reverse, as in
// browsers. Neither package depends on the other; webapi bridges them.
//
// Memory model. A Buffer is allocated once at its maximum length (a
// growable buffer reserves its maximum; growing only publishes a larger
// length, the bytes never move), so every agent's slice of it stays valid
// for the buffer's lifetime. Atomic operations use sync/atomic on the
// naturally aligned word that contains the access (8-bit and 16-bit
// operations are compare-and-swap loops on the enclosing 32-bit word),
// which makes them sequentially consistent, as ECMAScript's SeqCst
// accesses require. Ordinary accesses through Bytes are plain Go memory
// accesses: unsynchronised accesses from several goroutines are data races
// in Go's terms but, being byte or word sized non-pointer data, cannot
// corrupt the Go runtime (Go's memory model: a racy read observes some
// earlier or concurrent write of that location). That is the "unordered"
// access of the ECMAScript memory model. The race detector reports such
// accesses, so tests that race plain accesses on purpose are excluded from
// -race runs.
//
// Agents. An Agent stands for one thread of execution (a js.Runtime and
// the wasm Store it shares a goroutine with). It carries [[CanBlock]]
// (false on a window's event loop: Atomics.wait throws there) and the
// interrupt that wakes a blocked wait (worker termination, the stop-script
// button, the time limit): Wait returns WaitInterrupted and the caller
// then raises its uncatchable termination.
//
// Bounds: a Buffer is at most MaxBytes; asynchronous waiters are capped per
// buffer (MaxAsyncWaiters); synchronous waiters are blocked goroutines,
// one per agent at most. Nothing here panics on bad offsets: out-of-range
// or misaligned operations are no-ops returning zero (callers validate and
// throw first).
package sharedmem

import (
	"encoding/binary"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"unsafe"
)

// MaxBytes is the largest Buffer: 4 GiB (a full 32-bit Wasm memory) on
// 64-bit platforms, math.MaxInt on 32-bit ones.
const MaxBytes = int(min(uint64(math.MaxInt), 1<<32))

// MaxAsyncWaiters caps the pending Atomics.waitAsync waiters of one Buffer.
const MaxAsyncWaiters = 1 << 18

// ErrTooLarge is returned by New for lengths above MaxBytes.
var ErrTooLarge = errors.New("sharedmem: buffer too large")

// ErrInvalidLength is returned by New for negative lengths or a length
// above the maximum.
var ErrInvalidLength = errors.New("sharedmem: invalid length")

// Buffer is a shared, possibly growable, block of memory. All methods are
// safe for concurrent use.
type Buffer struct {
	words    []uint64 // backing store (8-byte aligned, also on 32-bit platforms)
	data     []byte   // words as bytes: len(data) == max
	length   atomic.Int64
	max      int
	growable bool
	growMu   sync.Mutex

	wmu     sync.Mutex
	waiters map[int]*waitList
	nasync  int
}

// New allocates a zeroed Buffer of length bytes. A growable buffer may grow
// up to maxLength (its memory is reserved now); for a fixed-length one
// maxLength is ignored.
func New(length, maxLength int, growable bool) (*Buffer, error) {
	if !growable {
		maxLength = length
	}
	if length < 0 || maxLength < length {
		return nil, ErrInvalidLength
	}
	if maxLength > MaxBytes {
		return nil, ErrTooLarge
	}
	b := &Buffer{max: maxLength, growable: growable}
	if maxLength > 0 {
		b.words = make([]uint64, (uint64(maxLength)+7)/8)
		b.data = unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(b.words))), maxLength)
	} else {
		b.data = []byte{}
	}
	b.length.Store(int64(length))
	return b, nil
}

// Len returns the current length in bytes.
func (b *Buffer) Len() int { return int(b.length.Load()) }

// Max returns the maximum length (the length of a fixed-length buffer).
func (b *Buffer) Max() int { return b.max }

// Growable reports whether the buffer can grow.
func (b *Buffer) Growable() bool { return b.growable }

// Bytes returns the buffer's live bytes at its current length (capacity
// equals length). The slice stays valid for the buffer's lifetime; after
// a Grow it simply does not cover the new bytes (call Bytes again).
func (b *Buffer) Bytes() []byte {
	n := b.Len()
	return b.data[:n:n]
}

// GrowTo sets the length to n. It fails if the buffer is not growable, n is
// smaller than the current length or larger than the maximum. Growing to
// the current length succeeds and changes nothing.
func (b *Buffer) GrowTo(n int) bool {
	if !b.growable {
		return n == b.Len()
	}
	b.growMu.Lock()
	defer b.growMu.Unlock()
	cur := b.Len()
	if n < cur || n > b.max {
		return false
	}
	b.length.Store(int64(n))
	return true
}

// GrowBy adds delta bytes to the length and returns the previous length
// (memory.grow). It fails if the result would exceed the maximum.
func (b *Buffer) GrowBy(delta int) (old int, ok bool) {
	b.growMu.Lock()
	defer b.growMu.Unlock()
	cur := b.Len()
	if delta < 0 || (delta > 0 && !b.growable) || delta > b.max-cur {
		return cur, false
	}
	b.length.Store(int64(cur + delta))
	return cur, true
}

// ---------------------------------------------------------------------------
// Atomic operations.
//
// off is a byte offset, size 1, 2, 4 or 8; the access must be naturally
// aligned and inside the current length (callers check and throw; a bad
// access here is a no-op returning 0). Values travel as uint64: stores and
// operands are truncated to size, results zero-extended.

// Op is a read-modify-write operation.
type Op uint8

// Read-modify-write operations.
const (
	OpAdd Op = iota
	OpSub
	OpAnd
	OpOr
	OpXor
	OpXchg
)

// le reports whether the platform is little-endian.
var le = binary.NativeEndian.Uint16([]byte{1, 0}) == 1

func (b *Buffer) valid(off, size int) bool {
	return off >= 0 && size > 0 && off&(size-1) == 0 && off <= b.Len()-size
}

func (b *Buffer) p32(off int) *uint32 { return (*uint32)(unsafe.Pointer(&b.data[off])) }
func (b *Buffer) p64(off int) *uint64 { return (*uint64)(unsafe.Pointer(&b.data[off])) }

// subword returns the aligned 32-bit word containing a 1- or 2-byte access
// at off, the shift of the access within it and its mask.
func (b *Buffer) subword(off, size int) (*uint32, uint, uint32) {
	w := off &^ 3
	pos := uint(off & 3)
	if !le {
		pos = 4 - uint(size) - pos
	}
	return b.p32(w), pos * 8, uint32(1)<<(8*uint(size)) - 1
}

// Load atomically reads size bytes at off.
func (b *Buffer) Load(off, size int) uint64 {
	if !b.valid(off, size) {
		return 0
	}
	switch size {
	case 1, 2:
		p, sh, m := b.subword(off, size)
		return uint64(atomic.LoadUint32(p) >> sh & m)
	case 4:
		return uint64(atomic.LoadUint32(b.p32(off)))
	case 8:
		return atomic.LoadUint64(b.p64(off))
	}
	return 0
}

// Store atomically writes size bytes at off.
func (b *Buffer) Store(off, size int, v uint64) {
	if !b.valid(off, size) {
		return
	}
	switch size {
	case 1, 2:
		b.subRMW(off, size, OpXchg, v)
	case 4:
		atomic.StoreUint32(b.p32(off), uint32(v))
	case 8:
		atomic.StoreUint64(b.p64(off), v)
	}
}

func apply(op Op, old, v uint64) uint64 {
	switch op {
	case OpAdd:
		return old + v
	case OpSub:
		return old - v
	case OpAnd:
		return old & v
	case OpOr:
		return old | v
	case OpXor:
		return old ^ v
	}
	return v // OpXchg
}

// RMW atomically applies op with operand v to size bytes at off and returns
// the previous value.
func (b *Buffer) RMW(off, size int, op Op, v uint64) uint64 {
	if !b.valid(off, size) || op > OpXchg {
		return 0
	}
	switch size {
	case 1, 2:
		return b.subRMW(off, size, op, v)
	case 4:
		p := b.p32(off)
		switch op {
		case OpAdd:
			return uint64(atomic.AddUint32(p, uint32(v)) - uint32(v))
		case OpSub:
			return uint64(atomic.AddUint32(p, -uint32(v)) + uint32(v))
		case OpAnd:
			return uint64(atomic.AndUint32(p, uint32(v)))
		case OpOr:
			return uint64(atomic.OrUint32(p, uint32(v)))
		case OpXchg:
			return uint64(atomic.SwapUint32(p, uint32(v)))
		}
		for {
			old := atomic.LoadUint32(p)
			if atomic.CompareAndSwapUint32(p, old, uint32(apply(op, uint64(old), v))) {
				return uint64(old)
			}
		}
	case 8:
		p := b.p64(off)
		switch op {
		case OpAdd:
			return atomic.AddUint64(p, v) - v
		case OpSub:
			return atomic.AddUint64(p, -v) + v
		case OpAnd:
			return atomic.AndUint64(p, v)
		case OpOr:
			return atomic.OrUint64(p, v)
		case OpXchg:
			return atomic.SwapUint64(p, v)
		}
		for {
			old := atomic.LoadUint64(p)
			if atomic.CompareAndSwapUint64(p, old, apply(op, old, v)) {
				return old
			}
		}
	}
	return 0
}

func (b *Buffer) subRMW(off, size int, op Op, v uint64) uint64 {
	p, sh, m := b.subword(off, size)
	for {
		w := atomic.LoadUint32(p)
		old := w >> sh & m
		n := uint32(apply(op, uint64(old), v)) & m
		if atomic.CompareAndSwapUint32(p, w, w&^(m<<sh)|n<<sh) {
			return uint64(old)
		}
	}
}

// CompareExchange atomically replaces size bytes at off by replacement if
// they equal expected (both truncated to size) and returns the previous
// value.
func (b *Buffer) CompareExchange(off, size int, expected, replacement uint64) uint64 {
	if !b.valid(off, size) {
		return 0
	}
	switch size {
	case 1, 2:
		p, sh, m := b.subword(off, size)
		e, r := uint32(expected)&m, uint32(replacement)&m
		for {
			w := atomic.LoadUint32(p)
			old := w >> sh & m
			if old != e {
				return uint64(old)
			}
			if atomic.CompareAndSwapUint32(p, w, w&^(m<<sh)|r<<sh) {
				return uint64(old)
			}
		}
	case 4:
		p := b.p32(off)
		for {
			old := atomic.LoadUint32(p)
			if old != uint32(expected) {
				return uint64(old)
			}
			if atomic.CompareAndSwapUint32(p, old, uint32(replacement)) {
				return uint64(old)
			}
		}
	case 8:
		p := b.p64(off)
		for {
			old := atomic.LoadUint64(p)
			if old != expected {
				return old
			}
			if atomic.CompareAndSwapUint64(p, old, replacement) {
				return old
			}
		}
	}
	return 0
}

func mask(size int) uint64 {
	if size >= 8 {
		return math.MaxUint64
	}
	return 1<<(8*uint(size)) - 1
}
