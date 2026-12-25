package js

// SharedArrayBuffer sharing between Runtimes and the Atomics namespace.
//
// A SharedArrayBuffer is backed by a *sharedmem.Buffer. Each Runtime that
// sees the buffer (its creator, and every Runtime given it through
// NewSharedArrayBuffer: postMessage to a worker, the buffer of a shared
// WebAssembly.Memory) has its own arrayBuffer record whose data is that
// Runtime's slice of the shared bytes. The bytes never move, so the slice
// stays valid; another agent growing the buffer only makes it short. It
// is refreshed (arrayBuffer.sync) where the current length matters: the
// byteLength getters, length-tracking views, out-of-bounds slow paths,
// view constructors and Atomics. In-bounds element accesses of fixed
// length views never need it.
//
// Accounting: the creating Runtime charges the buffer's whole reservation
// (its maximum length: sharedmem allocates it up front) and its memory
// walk counts it; wrappers made by NewSharedArrayBuffer charge only the
// object. The Go heap holds the bytes once, which is what the process-wide
// ceiling sees.

import (
	"encoding/binary"
	"math"
	"math/big"
	"runtime"
	"sync/atomic"
	"time"
	"unsafe"
	"weak"

	"browser/internal/sharedmem"
)

// atomicsState is the per-Runtime state of Atomics and shared memory.
type atomicsState struct {
	agent *sharedmem.Agent
	// intr is set by Interrupt after interrupting the agent, so that the
	// outermost exit (exitAPI) clears the agent's interrupt with the flag
	intr atomic.Bool

	poster func(fn func()) bool // SetTaskPoster (runtime goroutine)

	// time limit clock paused while blocked (guarded by rt.interruptMu)
	paused   bool
	blockRem time.Duration

	waits map[*asyncWait]struct{} // pending Atomics.waitAsync promises
}

func (rt *Runtime) initAtomicsState() {
	st := &atomicsState{agent: sharedmem.NewAgent(true)}
	rt.atom = st
	// the hook holds the Runtime weakly: the agent may be referenced by a
	// wasm Store that outlives the Runtime
	wp := weak.Make(rt)
	st.agent.SetBlockHook(func(blocking bool) {
		if rt := wp.Value(); rt != nil {
			rt.blockHook(blocking)
		}
	})
}

// blockHook stops the time limit clock while the agent is blocked in a
// wait (Atomics.wait, memory.atomic.wait32/64) and restarts it with the
// time that was left. It runs on the Runtime's goroutine.
func (rt *Runtime) blockHook(blocking bool) {
	st := rt.atom
	rt.interruptMu.Lock()
	defer rt.interruptMu.Unlock()
	lt := rt.timer
	if blocking {
		if lt == nil || rt.apiDepth == 0 || lt.entry != rt.entryEpoch || st.paused {
			return
		}
		st.paused = true
		st.blockRem = time.Until(lt.deadline)
		lt.deadline = time.Now().Add(100 * 365 * 24 * time.Hour)
		return
	}
	if !st.paused {
		return
	}
	st.paused = false
	rem := st.blockRem
	lt.deadline = time.Now().Add(rem)
	lt.armed = true
	lt.t.Reset(max(rem, 0))
}

// NewSharedArrayBuffer returns a SharedArrayBuffer of this Runtime over b
// (a buffer received with postMessage, or the buffer of a shared
// WebAssembly.Memory). Every Runtime viewing b shares its bytes, length
// (growth by any of them is seen by all) and waiter lists. The wrapper
// charges only the object to this Runtime: the bytes belong to the
// buffer's creator. It returns nil for a nil b.
func (rt *Runtime) NewSharedArrayBuffer(b *sharedmem.Buffer) *Object {
	if b == nil {
		return nil
	}
	ab := &arrayBuffer{data: b.Bytes(), sm: b, shared: true, resizable: b.Growable(), maxLen: b.Max()}
	rt.alloc(allocObject)
	return &Object{shape: rt.emptyShape, proto: rt.sharedArrayBufferProto, class: classArrayBuffer, internal: ab}
}

// NewFixedSharedArrayBuffer returns a fixed-length SharedArrayBuffer over
// the first length bytes of b (clamped to b.Len()), even if b is growable:
// the buffer of a shared WebAssembly.Memory, which keeps its length when
// the memory grows (a grow makes a new buffer object). It shares b's
// bytes, atomics and waiter lists, charges only the object, and its
// SharedBuffer is b. It returns nil for a nil b.
func (rt *Runtime) NewFixedSharedArrayBuffer(b *sharedmem.Buffer, length int) *Object {
	if b == nil {
		return nil
	}
	data := b.Bytes()
	length = min(max(length, 0), len(data))
	ab := &arrayBuffer{data: data[:length:length], sm: b, shared: true, maxLen: length}
	rt.alloc(allocObject)
	return &Object{shape: rt.emptyShape, proto: rt.sharedArrayBufferProto, class: classArrayBuffer, internal: ab}
}

// NewHostGrowableSharedArrayBuffer is NewSharedArrayBuffer for a store the
// host grows itself (WebAssembly.Memory.prototype.toResizableBuffer of a
// shared memory): growable, maxByteLength maxLen (at least the current
// length), tracking b's length. SharedArrayBuffer.prototype.grow(n) on it
// checks n (RangeError above maxLen or below the current length) and then
// calls grow(n) instead of b.GrowTo; a non-nil error is thrown as is. It
// charges only the object; its SharedBuffer is b. Nil for a nil b or grow.
func (rt *Runtime) NewHostGrowableSharedArrayBuffer(b *sharedmem.Buffer, maxLen int, grow func(n int) error) *Object {
	if b == nil || grow == nil {
		return nil
	}
	o := rt.NewSharedArrayBuffer(b)
	ab := abOf(o)
	ab.resizable, ab.maxLen, ab.hostResize = true, max(maxLen, len(ab.data)), grow
	return o
}

// SharedBuffer returns the shared backing store of a SharedArrayBuffer, nil
// for any other object.
func (o *Object) SharedBuffer() *sharedmem.Buffer {
	ab := abOf(o)
	if ab == nil || !ab.shared {
		return nil
	}
	return ab.sm
}

// Agent returns the Runtime's agent: its [[CanBlock]] and the interrupt
// that wakes a blocked Atomics.wait (Interrupt interrupts it too). Give it
// to the wasm Store sharing this Runtime's goroutine (wasm.Config.Agent),
// so that Wasm waits obey CanBlock, stop the time limit clock while
// blocked and wake on Interrupt.
func (rt *Runtime) Agent() *sharedmem.Agent { return rt.atom.agent }

// SetCanBlock sets the agent's [[CanBlock]] (default true). A window's
// event loop sets false: Atomics.wait then throws a TypeError.
func (rt *Runtime) SetCanBlock(canBlock bool) { rt.atom.agent.SetCanBlock(canBlock) }

// SetTaskPoster registers the function that queues fn as a task on this
// Runtime's event loop; it is called from arbitrary goroutines, must not
// block, and returns false when the loop is gone (fn is then dropped).
// Atomics.waitAsync settles its promises through it. Without a poster
// (plain embedders, tests), settlements are queued inside the Runtime and
// run by the next RunJobs / RunJobsErr, which the callback of
// SetWeakNotify (if any) is asked to arrange. A poster set later applies
// to later waitAsync calls only.
func (rt *Runtime) SetTaskPoster(post func(fn func()) bool) { rt.atom.poster = post }

// CancelAsyncWaits drops every pending Atomics.waitAsync of the Runtime
// (its promises stay pending): a worker being terminated. Runtimes that
// are simply dropped cancel theirs when collected.
func (rt *Runtime) CancelAsyncWaits() {
	for w := range rt.atom.waits {
		w.cancel()
	}
	clear(rt.atom.waits)
}

// ---------------------------------------------------------------------------
// Shared buffer helpers

// sync refreshes the data of a growable SharedArrayBuffer from its shared
// store (another agent may have grown it). No-op for other buffers: a
// fixed-length SharedArrayBuffer keeps its length even over a growable
// store (NewFixedSharedArrayBuffer).
func (ab *arrayBuffer) sync() {
	if ab.sm != nil && ab.resizable && len(ab.data) != ab.sm.Len() {
		ab.data = ab.sm.Bytes()
	}
}

// sabCreate allocates a SharedArrayBuffer (AllocateSharedArrayBuffer).
// The reservation (the maximum length) is charged to this Runtime.
func (rt *Runtime) sabCreate(proto *Object, byteLen, maxLen int64, growable bool) (*Object, error) {
	if !growable {
		maxLen = byteLen
	}
	if byteLen < 0 || maxLen > abMaxBytes {
		return nil, rt.rangeError("Array buffer allocation failed")
	}
	if err := rt.chargeMem(int(maxLen)); err != nil {
		return nil, err
	}
	b, err := sharedmem.New(int(byteLen), int(maxLen), growable)
	if err != nil {
		return nil, rt.rangeError("Array buffer allocation failed")
	}
	if proto == nil {
		proto = rt.sharedArrayBufferProto
	}
	ab := &arrayBuffer{data: b.Bytes(), sm: b, smOwner: true, shared: true, resizable: growable, maxLen: int(maxLen)}
	rt.alloc(allocObject)
	return &Object{shape: rt.emptyShape, proto: proto, class: classArrayBuffer, internal: ab}, nil
}

// sabGrow implements the length change of SharedArrayBuffer.prototype.grow
// (n is within the maximum).
func (rt *Runtime) sabGrow(ab *arrayBuffer, n int) error {
	if ab.hostResize != nil { // NewHostGrowableSharedArrayBuffer
		ab.sync()
		if n < len(ab.data) {
			return rt.rangeError("SharedArrayBuffer.prototype.grow: Invalid length parameter")
		}
		if err := ab.hostResize(n); err != nil {
			return err
		}
		ab.sync()
		return nil
	}
	if !ab.sm.GrowTo(n) {
		return rt.rangeError("SharedArrayBuffer.prototype.grow: Invalid length parameter")
	}
	ab.sync()
	return nil
}

// walkShared accounts a SharedArrayBuffer's bytes in the memory walk: the
// reservation, once, by its creator only.
func (w *memWalker) walkShared(r *arrayBuffer) {
	if !r.smOwner || r.sm.Max() == 0 {
		return
	}
	full := r.sm.Bytes()
	w.region(unsafe.Pointer(unsafe.SliceData(full)), int64(r.sm.Max()))
}

// ---------------------------------------------------------------------------
// Atomics

func (rt *Runtime) initAtomics() {
	rt.initAtomicsState()
	a := rt.NewObject()
	rt.setGlobal("Atomics", a.Value())
	a.setOwn(SymKey(SymToStringTag), wstr("Atomics"), pConfigurable)
	rmw := func(name string, op sharedmem.Op) {
		full := "Atomics." + name
		rt.defineMethod(a, name, 3, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			return rt.atomicsRMW(args, op, full)
		})
	}
	rmw("add", sharedmem.OpAdd)
	rmw("and", sharedmem.OpAnd)
	rt.defineMethod(a, "compareExchange", 4, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		const name = "Atomics.compareExchange"
		ta, off, err := rt.atomicsAccess(arg(args, 0), arg(args, 1), false, name)
		if err != nil {
			return Undefined, err
		}
		exp, _, err := rt.atomicsOperand(ta, arg(args, 2))
		if err != nil {
			return Undefined, err
		}
		rep, _, err := rt.atomicsOperand(ta, arg(args, 3))
		if err != nil {
			return Undefined, err
		}
		if err := rt.atomicsRevalidate(ta, off, name); err != nil {
			return Undefined, err
		}
		size := ta.size()
		var old uint64
		if sm := ta.ab.sm; sm != nil {
			old = sm.CompareExchange(off, size, exp, rep)
		} else {
			b := ta.ab.data[off : off+size]
			old = rawLoadLE(b)
			m := sizeMask(size)
			if old == exp&m {
				rawStoreLE(b, rep)
			}
		}
		return atomicsValue(ta.kind, old), nil
	})
	rmw("exchange", sharedmem.OpXchg)
	rt.defineMethod(a, "isLockFree", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		n, err := rt.toIntegerOrInfinity(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		return Bool(n == 1 || n == 2 || n == 4 || n == 8), nil
	})
	rt.defineMethod(a, "load", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		const name = "Atomics.load"
		ta, off, err := rt.atomicsAccess(arg(args, 0), arg(args, 1), false, name)
		if err != nil {
			return Undefined, err
		}
		if err := rt.atomicsRevalidate(ta, off, name); err != nil {
			return Undefined, err
		}
		size := ta.size()
		var v uint64
		if sm := ta.ab.sm; sm != nil {
			v = sm.Load(off, size)
		} else {
			v = rawLoadLE(ta.ab.data[off : off+size])
		}
		return atomicsValue(ta.kind, v), nil
	})
	rt.defineMethod(a, "notify", 3, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		ta, off, err := rt.atomicsAccess(arg(args, 0), arg(args, 1), true, "Atomics.notify")
		if err != nil {
			return Undefined, err
		}
		count := -1
		if c := arg(args, 2); c.kind != KindUndefined {
			f, err := rt.toIntegerOrInfinity(c)
			if err != nil {
				return Undefined, err
			}
			switch {
			case f <= 0:
				count = 0
			case f < math.MaxInt32:
				count = int(f)
			}
		}
		if ta.ab.sm == nil {
			return Int(0), nil
		}
		return Int(ta.ab.sm.Notify(off, count)), nil
	})
	rmw("or", sharedmem.OpOr)
	rt.defineMethod(a, "store", 3, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		const name = "Atomics.store"
		ta, off, err := rt.atomicsAccess(arg(args, 0), arg(args, 1), false, name)
		if err != nil {
			return Undefined, err
		}
		raw, v, err := rt.atomicsOperand(ta, arg(args, 2))
		if err != nil {
			return Undefined, err
		}
		if err := rt.atomicsRevalidate(ta, off, name); err != nil {
			return Undefined, err
		}
		size := ta.size()
		if sm := ta.ab.sm; sm != nil {
			sm.Store(off, size, raw)
		} else {
			rawStoreLE(ta.ab.data[off:off+size], raw)
		}
		return v, nil
	})
	rmw("sub", sharedmem.OpSub)
	rt.defineMethod(a, "wait", 4, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return rt.atomicsWait(args, false)
	})
	rt.defineMethod(a, "waitAsync", 4, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return rt.atomicsWait(args, true)
	})
	rmw("xor", sharedmem.OpXor)
	rt.defineMethod(a, "pause", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if n := arg(args, 0); n.kind != KindUndefined {
			if n.kind != KindNumber || math.IsInf(n.num, 0) || n.num != math.Trunc(n.num) {
				return Undefined, rt.typeError("Atomics.pause argument must be undefined or an integer")
			}
		}
		// a spin-wait hint: nothing to do in an interpreter
		return Undefined, nil
	})
}

// atomicsDescribe renders the receiver of a failed Atomics validation like
// V8 does.
func (rt *Runtime) atomicsDescribe(v Value) string {
	if v.kind == KindObject {
		if ta := taOf(v.obj()); ta != nil {
			return "[object " + taInfos[ta.kind].name + "]"
		}
		if !v.obj().isCallable() {
			return "#<Object>"
		}
	}
	return rt.v8Str(v)
}

// atomicsAccess implements ValidateIntegerTypedArray and
// ValidateAtomicAccess: it returns the view and the byte index of the
// element in the buffer.
func (rt *Runtime) atomicsAccess(tv, iv Value, waitable bool, name string) (*typedArray, int, error) {
	ta, err := rt.atomicsTA(tv, waitable, name)
	if err != nil {
		return nil, 0, err
	}
	off, err := rt.atomicsIndex(ta, iv)
	return ta, off, err
}

// atomicsTA implements ValidateIntegerTypedArray.
func (rt *Runtime) atomicsTA(tv Value, waitable bool, name string) (*typedArray, error) {
	var ta *typedArray
	if tv.kind == KindObject {
		ta = taOf(tv.obj())
	}
	ok := ta != nil
	if ok {
		if waitable {
			ok = ta.kind == taInt32 || ta.kind == taBigInt64
		} else {
			ok = ta.kind <= taUint32 && ta.kind != taUint8Clamped || ta.kind == taBigInt64 || ta.kind == taBigUint64
		}
	}
	if !ok {
		if waitable {
			return nil, rt.typeError("%s is not an int32 or BigInt64 typed array.", rt.atomicsDescribe(tv))
		}
		return nil, rt.typeError("%s is not an integer typed array.", rt.atomicsDescribe(tv))
	}
	if ta.outOfBounds() {
		return nil, rt.typeError("Cannot perform %s on a detached or out-of-bounds ArrayBuffer", name)
	}
	return ta, nil
}

// atomicsIndex implements ValidateAtomicAccess: the byte index of element
// iv in the buffer.
func (rt *Runtime) atomicsIndex(ta *typedArray, iv Value) (int, error) {
	n := ta.length()
	f, err := rt.toIntegerOrInfinity(iv)
	if err != nil {
		return 0, err
	}
	if f < 0 || f >= float64(n) {
		return 0, rt.rangeError("Invalid atomic access index")
	}
	return ta.offset + int(f)*ta.size(), nil
}

// atomicsRevalidate implements RevalidateAtomicAccess (the operands'
// conversions may have run script that shrank or detached the buffer).
func (rt *Runtime) atomicsRevalidate(ta *typedArray, off int, name string) error {
	if ta.outOfBounds() {
		return rt.typeError("Cannot perform %s on a detached or out-of-bounds ArrayBuffer", name)
	}
	if off+ta.size() > len(ta.ab.data) {
		return rt.rangeError("Invalid atomic access index")
	}
	return nil
}

// atomicsOperand converts an operand for the view's element type: ToBigInt
// or ToIntegerOrInfinity. It returns the raw bits and the converted value.
func (rt *Runtime) atomicsOperand(ta *typedArray, v Value) (uint64, Value, error) {
	if ta.isBig() {
		b, err := rt.taToBigInt(v)
		if err != nil {
			return 0, Undefined, err
		}
		return taBigToUint64(b), bigVal(b), nil
	}
	f, err := rt.toIntegerOrInfinity(v)
	if err != nil {
		return 0, Undefined, err
	}
	return uint64(toUint32(f)), Number(f), nil
}

// atomicsValue converts raw element bits to a Value.
func atomicsValue(k taKind, raw uint64) Value {
	switch k {
	case taInt8:
		return Int(int(int8(raw)))
	case taUint8:
		return Int(int(uint8(raw)))
	case taInt16:
		return Int(int(int16(raw)))
	case taUint16:
		return Int(int(uint16(raw)))
	case taInt32:
		return Number(float64(int32(raw)))
	case taUint32:
		return Number(float64(uint32(raw)))
	case taBigInt64:
		return bigVal(big.NewInt(int64(raw)))
	case taBigUint64:
		return bigVal(new(big.Int).SetUint64(raw))
	}
	return Undefined
}

func sizeMask(size int) uint64 {
	if size >= 8 {
		return math.MaxUint64
	}
	return 1<<(8*uint(size)) - 1
}

// rawLoadLE / rawStoreLE access a 1, 2, 4 or 8 byte little-endian element
// (typed arrays use little-endian order).
func rawLoadLE(b []byte) uint64 {
	switch len(b) {
	case 1:
		return uint64(b[0])
	case 2:
		return uint64(binary.LittleEndian.Uint16(b))
	case 4:
		return uint64(binary.LittleEndian.Uint32(b))
	case 8:
		return binary.LittleEndian.Uint64(b)
	}
	return 0
}

func rawStoreLE(b []byte, v uint64) {
	switch len(b) {
	case 1:
		b[0] = byte(v)
	case 2:
		binary.LittleEndian.PutUint16(b, uint16(v))
	case 4:
		binary.LittleEndian.PutUint32(b, uint32(v))
	case 8:
		binary.LittleEndian.PutUint64(b, v)
	}
}

func atomicsApply(op sharedmem.Op, old, v uint64) uint64 {
	switch op {
	case sharedmem.OpAdd:
		return old + v
	case sharedmem.OpSub:
		return old - v
	case sharedmem.OpAnd:
		return old & v
	case sharedmem.OpOr:
		return old | v
	case sharedmem.OpXor:
		return old ^ v
	}
	return v
}

// atomicsRMW implements AtomicReadModifyWrite.
func (rt *Runtime) atomicsRMW(args []Value, op sharedmem.Op, name string) (Value, error) {
	ta, off, err := rt.atomicsAccess(arg(args, 0), arg(args, 1), false, name)
	if err != nil {
		return Undefined, err
	}
	raw, _, err := rt.atomicsOperand(ta, arg(args, 2))
	if err != nil {
		return Undefined, err
	}
	if err := rt.atomicsRevalidate(ta, off, name); err != nil {
		return Undefined, err
	}
	size := ta.size()
	var old uint64
	if sm := ta.ab.sm; sm != nil {
		old = sm.RMW(off, size, op, raw)
	} else {
		b := ta.ab.data[off : off+size]
		old = rawLoadLE(b)
		rawStoreLE(b, atomicsApply(op, old, raw))
	}
	return atomicsValue(ta.kind, old), nil
}

// atomicsWait implements DoWait for Atomics.wait (sync) and
// Atomics.waitAsync.
func (rt *Runtime) atomicsWait(args []Value, async bool) (Value, error) {
	name := "Atomics.wait"
	if async {
		name = "Atomics.waitAsync"
	}
	tv := arg(args, 0)
	ta, err := rt.atomicsTA(tv, true, name)
	if err != nil {
		return Undefined, err
	}
	if ta.ab.sm == nil {
		return Undefined, rt.typeError("%s is not a shared typed array.", rt.atomicsDescribe(tv))
	}
	off, err := rt.atomicsIndex(ta, arg(args, 1))
	if err != nil {
		return Undefined, err
	}
	var v uint64
	if ta.kind == taBigInt64 {
		b, err := rt.taToBigInt(arg(args, 2))
		if err != nil {
			return Undefined, err
		}
		v = taBigToUint64(b)
	} else {
		i, err := rt.toInt32(arg(args, 2))
		if err != nil {
			return Undefined, err
		}
		v = uint64(uint32(i))
	}
	q, err := rt.ToNumber(arg(args, 3))
	if err != nil {
		return Undefined, err
	}
	timeout := sharedmem.TimeoutFromMillis(q)
	st := rt.atom
	size := ta.size()
	sm := ta.ab.sm
	if !async {
		if !st.agent.CanBlock() {
			return Undefined, rt.typeError("Atomics.wait cannot be called in this context")
		}
		switch r := sm.Wait(st.agent, off, size, v, timeout); r {
		case sharedmem.WaitOK, sharedmem.WaitNotEqual, sharedmem.WaitTimedOut:
			return wstr(r.String()), nil
		case sharedmem.WaitInterrupted:
			if err := rt.checkInterrupt(); err != nil {
				return Undefined, err
			}
			return Undefined, &InterruptedError{Reason: "interrupted"}
		}
		return Undefined, rt.rangeError("Invalid atomic access index")
	}
	return rt.waitAsync(ta.ab, sm, off, size, v, timeout)
}

const maxRuntimeAsyncWaits = 1 << 16

// asyncWait is a pending Atomics.waitAsync promise. Only the Runtime holds
// it strongly; the buffer's waiter holds it weakly, so a discarded Runtime
// is collected and its waiter cancelled.
type asyncWait struct {
	rt      *Runtime
	p       *Object      // pending promise (walked by memWalker)
	ab      *arrayBuffer // backing SharedArrayBuffer record (walked by memWalker)
	resolve func(Value)
	poster  func(fn func()) bool
	aw      *sharedmem.AsyncWaiter
	cleanup runtime.Cleanup
	done    bool
}

func (w *asyncWait) cancel() {
	if !w.done {
		w.done = true
		w.cleanup.Stop()
		w.aw.Cancel()
	}
}

// settle resolves the promise (on the Runtime's goroutine).
func (w *asyncWait) settle(r sharedmem.WaitResult) {
	if w.done {
		return
	}
	w.done = true
	w.cleanup.Stop()
	delete(w.rt.atom.waits, w)
	w.resolve(wstr(r.String()))
}

// asyncSettle is a settlement queued without a task poster (drained by
// RunJobs through the weak queue, which does not reference the Runtime).
type asyncSettle struct {
	w weak.Pointer[asyncWait]
	r sharedmem.WaitResult
}

func (s asyncSettle) process(*Runtime) {
	if w := s.w.Value(); w != nil {
		w.settle(s.r)
	}
}

func (rt *Runtime) waitAsync(ab *arrayBuffer, sm *sharedmem.Buffer, off, size int, v uint64, timeout time.Duration) (Value, error) {
	st := rt.atom
	if len(st.waits) >= maxRuntimeAsyncWaits {
		return Undefined, rt.rangeError("Too many pending Atomics.waitAsync calls")
	}
	w := &asyncWait{rt: rt, ab: ab, poster: st.poster}
	wp := weak.Make(w)
	q := rt.weakQ
	done := func(r sharedmem.WaitResult) {
		w := wp.Value()
		if w == nil {
			return
		}
		if w.poster != nil {
			w.poster(func() {
				if w := wp.Value(); w != nil {
					w.settle(r)
				}
			})
			return
		}
		q.push(asyncSettle{w: wp, r: r})
	}
	res, aw := sm.WaitAsync(off, size, v, timeout, done)
	o := rt.NewObject()
	switch res {
	case sharedmem.WaitPending:
		p, resolve, _ := rt.NewPromise()
		w.p, w.resolve, w.aw = p, resolve, aw
		w.cleanup = runtime.AddCleanup(w, func(aw *sharedmem.AsyncWaiter) { aw.Cancel() }, aw)
		if st.waits == nil {
			st.waits = make(map[*asyncWait]struct{})
		}
		st.waits[w] = struct{}{}
		rt.alloc(allocObject)
		o.setOwn(wkey("async"), valTrue, pDefault)
		o.setOwn(wkey("value"), p.Value(), pDefault)
	case sharedmem.WaitNotEqual, sharedmem.WaitTimedOut:
		o.setOwn(wkey("async"), valFalse, pDefault)
		o.setOwn(wkey("value"), wstr(res.String()), pDefault)
	case sharedmem.WaitTooMany:
		return Undefined, rt.rangeError("Too many pending Atomics.waitAsync calls")
	default:
		return Undefined, rt.rangeError("Invalid atomic access index")
	}
	return o.Value(), nil
}
