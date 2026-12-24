package js

import (
	"math/big"
	"reflect"
	"runtime"
	"runtime/metrics"
	"sort"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

// Per-runtime memory accounting.
//
// Each Runtime keeps an approximate figure of the memory it holds, so that
// a hostile page can only get its own scripts terminated, never those of
// other Runtimes in the process.
//
//   - Allocations made by the engine on behalf of a script (objects,
//     elements and property storage growth, strings, closures and
//     environments, buffers, collections, compiled code, regexps) are
//     charged to a counter of the Runtime that makes them (alloc and
//     chargeMem).
//   - When the bytes charged since the last measurement would take the
//     Runtime past its limit, the Runtime measures what it really holds:
//     it walks the graph reachable from its roots (global object, VM stack
//     and frames, job queue, modules, intrinsics, ...) and adds up
//     approximate sizes. Garbage is thereby credited back: only reachable
//     memory counts. The walk runs on the Runtime's own goroutine, its cost
//     is proportional to the live size, and the pacing (the next walk only
//     after another max(limit-live, limit/4) bytes are charged) keeps its
//     amortized cost low, like a tracing collector's.
//   - The walk is incremental: it runs in slices of walkSlice, driven by
//     further charges (one slice per walkSliceCharge bytes) and by the
//     watcher (one slice per tick), so a big page (hundreds of MB of JS
//     heap, a second or more of walking) is not stalled at once. Charges
//     made while it runs stay pending for the next walk (objects linked
//     into parts already walked are missed by this one), which comes
//     after another trigger's worth of charges. Slices take at most a
//     third of the thread. Past limit/4 over the limit (by the smallest
//     upper bound: last measurement, last walk plus charges since, process
//     heap), or when the process heap grows by limit/4 during the walk,
//     slices come faster (a walk known to be short then finishes at
//     once); past twice the limit, or for a reservation of at least
//     limit/16 (a native about to allocate) that does not fit under the
//     bound, the walk finishes at once. A Runtime whose last walk took
//     under walkShort walks in one go if its usage bound is under
//     walkSmall, else for up to walkShort before slicing. The walk reads the VM's own
//     structures, so it stays on the Runtime's goroutine, between
//     instructions.
//   - A watcher request starts a walk only when this Runtime has charged
//     at least watchMinCharge since its last measurement: process heap
//     growth caused by others (layout, images, other tabs) does not.
//   - Memory being built by a native that is still running (the result
//     array of a map, a JSON.parse tree) is not reachable from the roots
//     yet; what natives charge while they run is added to the measurement
//     until they return.
//   - Allocations that no charge covers are still caught: while a Runtime
//     runs script, a watcher samples the process heap every 25 ms and asks
//     the Runtime for a measurement when the heap has grown a lot since its
//     last one.
//   - A process-wide ceiling (SetProcessMemoryLimit) is the last resort:
//     when the live process heap exceeds it, the running Runtime with the
//     largest measured usage is terminated.

// memStats are the accounting fields of a Runtime.
type memStats struct {
	alloc    int64 // bytes charged since the last walk
	live     int64 // reachable bytes measured by the last walk
	trigger  int64 // walk when alloc exceeds this
	inflight int64 // charged by natives still running
	inNative bool  // a native (not the VM) is running
	walking  bool
	walks    int
	lastDur  time.Duration // CPU of the last complete walk (all its slices)
	lastWalk time.Time

	pw      *memWalker    // incremental walk in progress (nil: none)
	pwBase  int64         // alloc when it started
	pwHeap  int64         // process heap when it started
	pwCPU   time.Duration // spent in its slices so far
	pwNext  time.Time     // no slice before this (duty cycle), unless urgent
	walked  int64         // result of the last complete walk
	folded  int64         // charges folded into live without a walk since
	pending atomic.Bool   // pw != nil (read by the watcher)

	usage     atomic.Int64 // last measured usage (read by the watchers)
	walkHeap  atomic.Int64 // process heap at the last walk
	walkReqAt atomic.Int64 // unix nanos of the last watcher request
	walkDur   atomic.Int64 // duration of the last walk
}

// Charges for the common allocations of the VM (approximate Go sizes).
const (
	allocObject  = 240
	allocClosure = 400 // function object, funcData, length/name slots
	allocEnv     = 80
	allocRope    = 64
)

const (
	flagInterrupt = 1 // Interrupt / limit: terminate
	flagMemCheck  = 2 // the watcher asks for a memory measurement
)

// MemoryUsage reports the Runtime's approximate memory usage in bytes as
// of its last measurement plus what was charged since. It must be called
// on the Runtime's goroutine.
func (rt *Runtime) MemoryUsage() int64 {
	return rt.mem.live + rt.mem.alloc
}

// MeasureMemory walks the memory reachable from the Runtime now and
// returns its approximate size in bytes. It must be called on the
// Runtime's goroutine while no script is running.
func (rt *Runtime) MeasureMemory() int64 {
	rt.dropWalk()
	n, _ := rt.measure()
	rt.mem.live = n
	rt.mem.walked, rt.mem.folded = n, 0
	rt.mem.alloc = 0
	rt.setTrigger(n)
	return n
}

// alloc charges n bytes for an allocation that cannot fail on the spot
// (hot paths in the VM). If the Runtime turns out to be over its limit,
// the running entry is interrupted and stops at the next check.
func (rt *Runtime) alloc(n int) {
	m := &rt.mem
	m.alloc += int64(n)
	if m.inNative {
		m.inflight += int64(n)
	}
	if m.alloc > m.trigger {
		rt.allocSlow()
	}
}

func (rt *Runtime) allocSlow() {
	if rt.memLimit <= 0 {
		rt.mem.alloc = 0
		rt.mem.trigger = 1 << 62
		return
	}
	if !rt.memCheck(0) {
		rt.interruptCurrent(oomReason)
	}
}

const oomReason = "out of memory: heap limit exceeded"

// interruptCurrent interrupts the current engine entry.
func (rt *Runtime) interruptCurrent(reason any) {
	rt.interruptMu.Lock()
	rt.interruptReason = reason
	rt.interruptFlag.Store(flagInterrupt)
	rt.interruptMu.Unlock()
}

// chargeMem accounts for an allocation of n bytes made (or about to be
// made) by a native. It returns an uncatchable InterruptedError when the
// Runtime would exceed its memory limit.
func (rt *Runtime) chargeMem(n int) error {
	if n <= 0 {
		return nil
	}
	m := &rt.mem
	m.alloc += int64(n)
	if m.inNative {
		m.inflight += int64(n)
	}
	if rt.memLimit <= 0 {
		if m.alloc > 1<<40 {
			m.alloc = 0
		}
		return nil
	}
	// A single request larger than the whole budget can never be satisfied.
	if int64(n) > rt.memLimit {
		m.alloc -= int64(n)
		if m.inNative {
			m.inflight -= int64(n)
		}
		return &InterruptedError{Reason: oomReason}
	}
	if m.alloc <= m.trigger {
		return nil
	}
	// Requests of at least chargeUpFront bytes are reservations for an
	// allocation not made yet: the walk cannot see them.
	extra := int64(0)
	if n >= chargeUpFront && !m.inNative {
		extra = int64(n)
	}
	if !rt.memCheck(extra) {
		return &InterruptedError{Reason: oomReason}
	}
	return nil
}

// chargeUpFront is the request size from which chargeMem treats a charge as
// a reservation for an allocation that has not happened yet.
const chargeUpFront = 8 << 20

// memCheck measures the Runtime and reports whether it is within its
// limit (with extra more bytes about to be allocated).
func (rt *Runtime) memCheck(extra int64) bool {
	m := &rt.mem
	if m.walking {
		return true
	}
	if rt.interruptFlag.Load() == flagInterrupt {
		// the entry is being terminated already: a walk would only be cut
		// short (and redone on every later allocation, each costing time
		// proportional to the live heap, until the VM next polls)
		rt.dropWalk()
		rt.rearmAfterAbort()
		return true
	}
	// The walk measures what this Runtime can reach, which is part of the
	// process heap. When the whole heap (live objects plus garbage not yet
	// swept) fits in the limit, the walk cannot fail: skip it (it costs
	// ~1 ms per MB of JS heap, and the watcher's heap figure includes
	// garbage, so on big pages it used to fire after ordinary GC swings).
	// The usage figure becomes an upper bound (last measurement plus what
	// was charged since, at most the heap). A walk already under way goes
	// on (the heap of a big page swings around the limit: dropping it
	// there would restart it from scratch again and again).
	h := heapObjectBytes()
	if h+extra <= rt.memLimit && m.pw == nil {
		u := m.live + m.alloc + m.inflight
		if u > h {
			u = h
		}
		m.live = u - m.inflight
		if m.live < 0 {
			m.live = 0
		}
		m.folded += m.alloc
		m.alloc = 0
		m.usage.Store(u)
		m.walkHeap.Store(h)
		rt.setTrigger(u)
		return true
	}
	// Incremental walk (see the package comment): a slice now, the rest
	// on later charges and watcher ticks. Three upper bounds of the usage:
	// the figure above, the last walk plus every charge since, and the
	// process heap (on a busy page most of what is charged is garbage, and
	// the heap is shared with everything else: take the smallest).
	limit := rt.memLimit
	bound := min(m.live+m.alloc, m.walked+m.folded+m.alloc, h) + m.inflight
	// The rest of the walk runs at once far past the limit, or for a
	// large reservation that does not fit under the bound (a native about
	// to allocate it needs an answer). Past limit/4 over, or when the
	// process heap grows by limit/4 while the walk is under way (memory
	// the charges undercount, or garbage: the heap of a big page swings
	// by hundreds of MB between collections), slices get longer and come
	// without the duty cycle gap, four times as often: a script
	// allocating fast finishes the walk within a few MB of charges, while
	// a page made of short tasks still pays only a slice per task. If
	// the last walk took under walkShort, the walk is finished at once
	// then.
	grew := m.pw != nil && h-m.pwHeap > limit/4
	urgent := bound > 2*limit || (extra >= limit/16 && bound+extra > limit) ||
		(grew && m.lastDur < walkShort)
	hurry := bound > limit+limit/4 || grew
	start := time.Now()
	if m.pw != nil && !urgent && !hurry && start.Before(m.pwNext) {
		m.trigger = m.alloc + walkSliceCharge
		return true
	}
	if m.pw == nil {
		m.pw = newMemWalker(rt)
		m.pwBase = m.alloc
		m.pwHeap = h
		m.pwCPU = 0
		m.pending.Store(true)
	}
	var deadline time.Time
	switch {
	case urgent:
	case m.lastDur < walkShort && bound < walkSmall:
		// small enough to walk in one go (~1.5 ms per MB), as when every
		// check was a full walk: an entry that allocates past its limit
		// in a short burst is still stopped within it
	case m.lastDur < walkShort && m.pwCPU < walkShort:
		// a small Runtime: finish the walk now (as when every check was
		// a full walk), within walkShort
		deadline = start.Add(walkShort - m.pwCPU)
	case hurry:
		deadline = start.Add(4 * walkSlice)
	default:
		deadline = start.Add(walkSlice)
	}
	m.walking = true
	n, done, ok := m.pw.run(deadline)
	m.walking = false
	m.pwCPU += time.Since(start)
	if !done {
		if hurry {
			m.trigger = m.alloc + walkSliceCharge/4
		} else {
			m.trigger = m.alloc + walkSliceCharge
		}
		m.pwNext = time.Now().Add(2 * walkSlice) // at most a third of the thread
		return true
	}
	m.pw = nil
	m.pending.Store(false)
	m.walks++
	m.lastWalk = time.Now()
	m.lastDur = m.pwCPU
	m.walkDur.Store(int64(m.lastDur))
	m.walkHeap.Store(heapObjectBytes())
	if !ok {
		// interrupted: the termination is already on its way
		rt.rearmAfterAbort()
		return true
	}
	// What was charged while the walk ran stays pending (mostly garbage
	// on a busy page; what is still live is seen by the next walk, due
	// after a trigger's worth of charges counted from the walk's start).
	m.live = n
	m.walked, m.folded = n, 0
	m.alloc = max(m.alloc-m.pwBase, 0)
	u := n + m.inflight
	m.usage.Store(u)
	rt.setTrigger(u)
	m.trigger += m.alloc // pace the next walk from this one's end
	return u+extra <= limit
}

// walkSlice is the time an incremental walk runs per slice, and
// walkSliceCharge the bytes charged between slices.
const (
	walkSlice       = 3 * time.Millisecond
	walkSliceCharge = 1 << 20
	walkShort       = 100 * time.Millisecond
	walkSmall       = 64 << 20 // usage bound under which a walk is done in one go
)

// dropWalk abandons the incremental walk in progress, if any.
func (rt *Runtime) dropWalk() {
	if rt.mem.pw != nil {
		rt.mem.pw = nil
		rt.mem.pending.Store(false)
	}
}

// rearmAfterAbort paces the next memory check after one that did not
// measure because the entry is being terminated: the charges since the
// last walk are kept in live (the figure stays an upper bound) and the
// next check comes after another trigger's worth of charges, not on the
// very next allocation.
func (rt *Runtime) rearmAfterAbort() {
	m := &rt.mem
	m.live += m.alloc
	m.folded += m.alloc
	m.alloc = 0
	rt.setTrigger(m.live + m.inflight)
}

// setTrigger paces the next walk after a measurement of u bytes.
func (rt *Runtime) setTrigger(u int64) {
	limit := rt.memLimit
	if limit <= 0 {
		rt.mem.trigger = 1 << 62
		return
	}
	gap := limit - u
	if gap < limit/4 {
		gap = limit / 4
	}
	if gap < 1<<20 {
		gap = 1 << 20
	}
	rt.mem.trigger = gap
}

// resetMemAccounting is called when the limit changes.
func (rt *Runtime) resetMemAccounting() {
	rt.dropWalk()
	rt.mem.folded += rt.mem.alloc
	rt.mem.alloc = 0
	rt.setTrigger(rt.mem.live)
}

// measure walks the reachable graph. ok is false if the walk was cut short
// by an interrupt.
func (rt *Runtime) measure() (int64, bool) {
	m := &rt.mem
	m.walking = true
	defer func() { m.walking = false }()
	start := time.Now()
	w := newMemWalker(rt)
	n, _, ok := w.run(time.Time{})
	m.walks++
	m.lastWalk = time.Now()
	m.lastDur = m.lastWalk.Sub(start)
	m.walkDur.Store(int64(m.lastDur))
	m.walkHeap.Store(heapObjectBytes())
	return n, ok
}

// memCheckRequested handles a measurement requested by the watcher.
func (rt *Runtime) memCheckRequested() error {
	rt.interruptFlag.CompareAndSwap(flagMemCheck, 0)
	m := &rt.mem
	if rt.memLimit <= 0 || m.walking {
		return nil
	}
	if m.pw == nil && m.alloc < watchMinCharge {
		// The process heap grew, but this Runtime has charged almost
		// nothing since its last measurement: the growth is someone
		// else's (layout, images, another tab). Move the watcher's
		// baseline instead of walking. Allocations no charge covers come
		// with charged ones (the objects or strings that hold them), so a
		// Runtime growing by itself still passes this gate; the process
		// ceiling covers the rest.
		m.walkHeap.Store(heapObjectBytes())
		return nil
	}
	if !rt.memCheck(0) {
		rt.interruptCurrent(oomReason)
		return &InterruptedError{Reason: oomReason}
	}
	return nil
}

// watchMinCharge is the charge since the last measurement below which a
// watcher request does not start a walk.
const watchMinCharge = 256 << 10

// ---- the reachability walk ----

type memInterval struct{ lo, hi uintptr }

type memWalker struct {
	rt      *Runtime
	seen    map[uintptr]struct{}
	objs    []*Object
	strs    []*jsString
	envs    []*Env
	shapes  []*Shape
	rvs     []reflect.Value
	valss   [][]Value // long Value slices, walked in chunks
	large   []memInterval
	total   int64
	steps   int
	abort   bool
	started bool
}

func newMemWalker(rt *Runtime) *memWalker {
	return &memWalker{rt: rt, seen: make(map[uintptr]struct{}, 4096)}
}

// largeRegion is the size from which a backing array is recorded as an
// interval, so that memory shared by several strings or slices (substrings,
// views) is counted once.
const largeRegion = 4096

var (
	sizeObject    = int64(unsafe.Sizeof(Object{}))
	sizeValue     = int64(unsafe.Sizeof(Value{}))
	sizeString    = int64(unsafe.Sizeof(jsString{}))
	sizeEnv       = int64(unsafe.Sizeof(Env{}))
	sizeShape     = int64(unsafe.Sizeof(Shape{}))
	sizeShapeProp = int64(unsafe.Sizeof(shapeProp{}))
	sizeFuncData  = int64(unsafe.Sizeof(funcData{}))
	sizePriv      = int64(unsafe.Sizeof(privEntry{}))
	sizeKey       = int64(unsafe.Sizeof(PropertyKey{}))

	typValue   = reflect.TypeOf(Value{})
	typObject  = reflect.TypeOf((*Object)(nil))
	typString  = reflect.TypeOf((*jsString)(nil))
	typEnv     = reflect.TypeOf((*Env)(nil))
	typShape   = reflect.TypeOf((*Shape)(nil))
	typRuntime = reflect.TypeOf((*Runtime)(nil))
	typBigInt  = reflect.TypeOf((*big.Int)(nil))
	// host bookkeeping mutated off the script goroutine (the memory
	// watcher's tick reassigns memWatch.t under memWatch.mu from the timer
	// goroutine): never reflect into it, it is not JS-reachable memory
	typMemWatch  = reflect.TypeOf((*memWatch)(nil))
	typTimer     = reflect.TypeOf((*time.Timer)(nil))
	typMemWalker = reflect.TypeOf((*memWalker)(nil))
	// Runtime fields written by other goroutines (Interrupt, the time
	// limit timer, the memory watcher) under interruptMu: skipped by the
	// walk (reading them would race; none holds JS-reachable memory)
	// (atom: the agent and waitAsync waiters, shared with other agents)
	runtimeSkipField = runtimeFieldSet("interruptReason", "memWatch", "timer", "atom")
	// buffers reached by reflection (a DataView's) go through any(): a
	// SharedArrayBuffer's store is shared state, accounted by its creator
	typArrayBuffer = reflect.TypeOf((*arrayBuffer)(nil))

	// types the walk descends into, by package
	memWalkPkgs = map[string]bool{"browser/js": true, "browser/js/regexp": true, "browser/js/syntax": true}
	descendMemo sync.Map // reflect.Type -> bool
)

// runtimeFieldSet returns the indexes of the named Runtime fields.
func runtimeFieldSet(names ...string) map[int]bool {
	m := map[int]bool{}
	t := reflect.TypeOf(Runtime{})
	for _, n := range names {
		f, ok := t.FieldByName(n)
		if !ok || len(f.Index) != 1 {
			panic("js: no Runtime field " + n)
		}
		m[f.Index[0]] = true
	}
	return m
}

func (w *memWalker) mark(p unsafe.Pointer) bool {
	k := uintptr(p)
	if _, ok := w.seen[k]; ok {
		return false
	}
	w.seen[k] = struct{}{}
	return true
}

func (w *memWalker) region(p unsafe.Pointer, n int64) {
	if n < largeRegion {
		w.total += n
		return
	}
	w.large = append(w.large, memInterval{uintptr(p), uintptr(p) + uintptr(n)})
}

func (w *memWalker) str(s *jsString) {
	if s != nil && w.mark(unsafe.Pointer(s)) {
		w.strs = append(w.strs, s)
	}
}

func (w *memWalker) obj(o *Object) {
	if o != nil && w.mark(unsafe.Pointer(o)) {
		w.objs = append(w.objs, o)
	}
}

func (w *memWalker) env(e *Env) {
	if e != nil && w.mark(unsafe.Pointer(e)) {
		w.envs = append(w.envs, e)
	}
}

func (w *memWalker) shape(s *Shape) {
	if s != nil && w.mark(unsafe.Pointer(s)) {
		w.shapes = append(w.shapes, s)
	}
}

func (w *memWalker) sym(s *Symbol) {
	if s != nil && w.mark(unsafe.Pointer(s)) {
		w.total += int64(unsafe.Sizeof(Symbol{}))
		w.str(s.desc)
	}
}

func (w *memWalker) bigint(b *big.Int) {
	if b != nil && w.mark(unsafe.Pointer(b)) {
		w.total += 32 + int64(b.BitLen()/8)
	}
}

func (w *memWalker) val(v Value) {
	switch r := v.ref.(type) {
	case nil:
	case *jsString:
		w.str(r)
	case *Object:
		w.obj(r)
	case *Symbol:
		w.sym(r)
	case *big.Int:
		w.bigint(r)
	case *accessor:
		if w.mark(unsafe.Pointer(r)) {
			w.total += int64(unsafe.Sizeof(accessor{}))
			w.obj(r.get)
			w.obj(r.set)
		}
	case LazyProperty:
		// a lazy property's placeholder: the host's record is not walked
		w.total += lazySlotBytes
	case *lazyProto:
		// a function's prototype not created yet: one shared placeholder
	default:
		w.any(r)
	}
}

func (w *memWalker) vals(vs []Value) {
	if cap(vs) == 0 {
		return
	}
	w.region(unsafe.Pointer(unsafe.SliceData(vs)), int64(cap(vs))*sizeValue)
	if len(vs) > valsChunk {
		// (an incremental walk must be able to stop inside it)
		w.valss = append(w.valss, vs)
		return
	}
	w.valsItems(vs)
}

// valsChunk is the number of elements of a Value slice walked in one step.
const valsChunk = 1024

func (w *memWalker) valsItems(vs []Value) {
	for i := range vs {
		if vs[i].ref != nil {
			w.val(vs[i])
		}
	}
}

func (w *memWalker) any(x any) {
	switch r := x.(type) {
	case nil:
	case *Object:
		w.obj(r)
	case *jsString:
		w.str(r)
	case *Env:
		w.env(r)
	case *Shape:
		w.shape(r)
	case *Symbol:
		w.sym(r)
	case *big.Int:
		w.bigint(r)
	case Value:
		w.val(r)
	case *orderedMap:
		w.orderedMap(r)
	case *arrayBuffer:
		if w.mark(unsafe.Pointer(r)) {
			w.total += int64(unsafe.Sizeof(arrayBuffer{}))
			if r.sm != nil {
				w.walkShared(r) // charged once, by its creator (atomics.go)
			} else if cap(r.data) > 0 && !r.hostOwned { // host memory is the host's to account
				w.region(unsafe.Pointer(unsafe.SliceData(r.data)), int64(cap(r.data)))
			}
		}
	case *typedArray:
		if w.mark(unsafe.Pointer(r)) {
			w.total += int64(unsafe.Sizeof(typedArray{}))
			w.obj(r.buf)
			w.any(r.ab)
		}
	default:
		w.rv(reflect.ValueOf(x))
	}
}

func (w *memWalker) orderedMap(m *orderedMap) {
	if !w.mark(unsafe.Pointer(m)) {
		return
	}
	w.total += int64(unsafe.Sizeof(orderedMap{}))
	n := int64(len(m.index))
	w.total += mapBytes(n, int64(unsafe.Sizeof(mapKey{}))+8)
	for e := m.head; e != nil; e = e.next {
		w.total += int64(unsafe.Sizeof(mapEntry{}))
		w.val(e.key)
		w.val(e.val)
		// string keys are flattened copies held by the index
		if e.key.kind == KindString {
			w.total += int64(e.key.str().nb)
		}
		if w.tick() {
			return
		}
	}
}

// mapBytes estimates the size of a Go map with n entries of slot bytes
// (swiss tables: groups of 8 slots plus control words, 7/8 load).
func mapBytes(n, slot int64) int64 {
	if n == 0 {
		return 48
	}
	slots := n*8/7 + 1
	if slots < 8 {
		slots = 8
	}
	return slots*(slot+1) + 48
}

func (w *memWalker) tick() bool {
	w.steps++
	if w.steps&0xffff == 0 && w.rt.interruptFlag.Load() == flagInterrupt {
		w.abort = true
	}
	return w.abort
}

// descend reports whether the walk looks inside values of type t.
func descend(t reflect.Type) bool {
	if v, ok := descendMemo.Load(t); ok {
		return v.(bool)
	}
	d := computeDescend(t, 0)
	descendMemo.Store(t, d)
	return d
}

func computeDescend(t reflect.Type, depth int) bool {
	if depth > 8 {
		return true
	}
	if t.Name() != "" && t.PkgPath() != "" && !memWalkPkgs[t.PkgPath()] {
		return false
	}
	switch t.Kind() {
	case reflect.Ptr, reflect.Slice, reflect.Array:
		return computeDescend(t.Elem(), depth+1) || t.Kind() != reflect.Array
	case reflect.Map:
		return true
	case reflect.Interface, reflect.String:
		return true
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			if computeDescend(t.Field(i).Type, depth+1) {
				return true
			}
		}
		return false
	}
	return false
}

func (w *memWalker) rv(v reflect.Value) {
	switch v.Kind() {
	case reflect.Ptr:
		if v.IsNil() {
			return
		}
		t := v.Type()
		p := unsafe.Pointer(v.Pointer())
		switch t {
		case typObject:
			w.obj((*Object)(p))
			return
		case typString:
			w.str((*jsString)(p))
			return
		case typEnv:
			w.env((*Env)(p))
			return
		case typShape:
			w.shape((*Shape)(p))
			return
		case typBigInt:
			w.bigint((*big.Int)(p))
			return
		case typRuntime:
			if (*Runtime)(p) != w.rt {
				return // never walk into another Runtime
			}
		case typMemWatch, typTimer:
			return // concurrently mutated host state (see typMemWatch)
		case typArrayBuffer:
			w.any((*arrayBuffer)(p))
			return
		case typMemWalker:
			return // the pending incremental walk: bookkeeping, not JS memory
		}
		if !w.mark(p) {
			return
		}
		et := t.Elem()
		w.total += int64(et.Size())
		if descend(et) {
			w.rvs = append(w.rvs, v.Elem())
		}
	case reflect.Interface:
		if v.IsNil() {
			return
		}
		e := v.Elem()
		switch e.Kind() {
		case reflect.Ptr, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.UnsafePointer:
		default:
			w.total += int64(e.Type().Size()) // boxed
		}
		if e.Kind() == reflect.Ptr || descend(e.Type()) {
			w.rv(e)
		}
	case reflect.Struct:
		t := v.Type()
		if t == typValue {
			if v.CanAddr() {
				w.val(*(*Value)(unsafe.Pointer(v.UnsafeAddr())))
			} else {
				w.rv(v.Field(2))
			}
			return
		}
		if !descend(t) {
			return
		}
		isRT := t == typRuntime.Elem()
		for i := 0; i < v.NumField(); i++ {
			if isRT && runtimeSkipField[i] {
				continue
			}
			f := v.Field(i)
			switch f.Kind() {
			case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
				reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
				reflect.Float32, reflect.Float64, reflect.Func, reflect.Chan, reflect.UnsafePointer:
				continue
			}
			w.rv(f)
		}
	case reflect.Slice:
		if v.IsNil() || v.Cap() == 0 {
			return
		}
		et := v.Type().Elem()
		p := unsafe.Pointer(v.Pointer())
		w.region(p, int64(v.Cap())*int64(et.Size()))
		if et == typValue {
			vs := unsafe.Slice((*Value)(p), v.Len())
			for i := range vs {
				if vs[i].ref != nil {
					w.val(vs[i])
				}
			}
			return
		}
		if et.Kind() == reflect.Func {
			// queued jobs: count what a typical closure holds
			w.total += int64(v.Len()) * 96
			return
		}
		if !descend(et) {
			return
		}
		for i, n := 0, v.Len(); i < n; i++ {
			w.rv(v.Index(i))
			if w.tick() {
				return
			}
		}
	case reflect.Array:
		if !descend(v.Type().Elem()) {
			return
		}
		for i, n := 0, v.Len(); i < n; i++ {
			w.rv(v.Index(i))
		}
	case reflect.Map:
		if v.IsNil() {
			return
		}
		if !w.mark(unsafe.Pointer(v.Pointer())) {
			return
		}
		t := v.Type()
		w.total += mapBytes(int64(v.Len()), int64(t.Key().Size())+int64(t.Elem().Size()))
		dk, de := descend(t.Key()), descend(t.Elem())
		if !dk && !de {
			return
		}
		it := v.MapRange()
		for it.Next() {
			if dk {
				w.rv(it.Key())
			}
			if de {
				w.rv(it.Value())
			}
			if w.tick() {
				return
			}
		}
	case reflect.String:
		n := v.Len()
		if n >= largeRegion {
			w.region(unsafe.Pointer(unsafe.StringData(v.String())), int64(n))
		} else {
			w.total += int64(n)
		}
	}
}

func (w *memWalker) walkObject(o *Object) {
	w.total += sizeObject + o.deadInlineSlots()
	w.shape(o.shape)
	w.vals(o.slots)
	w.vals(o.elems)
	w.obj(o.proto)
	if fd := o.fn; fd != nil && w.mark(unsafe.Pointer(fd)) {
		w.total += sizeFuncData
		if fd.code != nil {
			w.rv(reflect.ValueOf(fd.code))
		}
		w.env(fd.env)
		w.obj(fd.home)
		w.obj(fd.fields)
		w.obj(fd.lexFunc)
		if b := fd.bound; b != nil {
			w.total += int64(unsafe.Sizeof(boundFunc{}))
			w.obj(b.target)
			w.val(b.this)
			w.vals(b.args)
		}
		if fd.hostClass != nil {
			w.rv(reflect.ValueOf(fd.hostClass))
		}
	}
	if o.internal != nil {
		w.any(o.internal)
	}
	if o.ex != nil {
		w.any(o.ex)
	}
	if x := o.x; x != nil && w.mark(unsafe.Pointer(x)) {
		w.total += int64(unsafe.Sizeof(objExtra{}))
		if x.primitive.ref != nil {
			w.val(x.primitive)
		}
		// x.host belongs to the embedder: not counted
		if x.eph != nil {
			w.total += mapBytes(int64(len(x.eph)), 8+sizeValue)
			for _, v := range x.eph {
				w.val(v)
			}
		}
		if cap(x.priv) > 0 {
			w.total += int64(cap(x.priv)) * sizePriv
			for i := range x.priv {
				p := &x.priv[i]
				w.val(p.value)
				w.obj(p.get)
				w.obj(p.set)
				if p.name != nil {
					w.rv(reflect.ValueOf(p.name))
				}
			}
		}
	}
}

func (w *memWalker) walkString(s *jsString) {
	w.total += sizeString
	if s.left != nil && s.left != unitsLeaf {
		w.str(s.left)
		w.str(s.right)
	}
	// Arrays shared between strings (append buffers, substrings that
	// share their parent's data) are charged whole: large regions are
	// merged across sharers, small ones are counted per string.
	switch {
	case s.bk != nil && s.bk.b != nil:
		w.region(unsafe.Pointer(unsafe.SliceData(s.bk.b)), int64(cap(s.bk.b)))
	case s.buf != nil:
		w.region(unsafe.Pointer(unsafe.SliceData(s.buf.b)), int64(cap(s.buf.b)))
	case len(s.s) > 0:
		w.region(unsafe.Pointer(unsafe.StringData(s.s)), int64(len(s.s)))
	}
	switch {
	case s.bk != nil && s.bk.u != nil:
		w.region(unsafe.Pointer(unsafe.SliceData(s.bk.u)), int64(cap(s.bk.u))*2)
	case s.u != nil:
		w.region(unsafe.Pointer(s.u), int64(s.n)*2)
	}
}

func (w *memWalker) walkEnv(e *Env) {
	w.total += sizeEnv
	w.vals(e.slots)
	w.env(e.parent)
	if e.desc != nil {
		w.rv(reflect.ValueOf(e.desc))
	}
	w.obj(e.with)
	if e.vars != nil {
		w.rv(reflect.ValueOf(e.vars))
	}
}

func (w *memWalker) walkShape(s *Shape) {
	// a props backing array is shared along a transition chain: count the
	// entries this shape added (and the shared index once, with the
	// shape that indexed its last entry)
	own := int(s.own)
	if own > len(s.props) {
		w.total += int64(own-len(s.props)) * sizeShapeProp // spare capacity
		own = len(s.props)
	}
	w.total += sizeShape + int64(own)*sizeShapeProp
	for i := len(s.props) - own; i < len(s.props); i++ {
		k := s.props[i].key
		w.total += int64(len(k.name))
		if k.sym != nil {
			w.sym(k.sym)
		}
	}
	if l := s.lin; l != nil && l.tab != nil && (s.dict || int(l.n) == len(s.props)) {
		w.total += int64(unsafe.Sizeof(shapeLineage{})) + int64(cap(l.tab))*4
	}
	if s.trans1 != nil {
		w.shape(s.trans1)
	}
	if s.trans != nil {
		w.total += mapBytes(int64(len(s.trans)), sizeKey+8+8)
		for _, c := range s.trans {
			w.shape(c)
		}
	}
}

// run walks everything reachable from the Runtime's roots.
// run walks until done, until deadline (not zero) has passed, or until
// the entry is interrupted. done is false when the deadline cut the walk
// short (call run again to go on); ok is false when it was interrupted.
func (w *memWalker) run(deadline time.Time) (n int64, done, ok bool) {
	rt := w.rt
	if !w.started {
		w.started = true
		w.rv(reflect.ValueOf(rt))
		// queued jobs are closures; count a typical size for each
		w.total += int64(len(rt.jobs)-rt.jobsHead) * 128
	}
	for i := 1; !w.abort; i++ {
		if i&1023 == 0 && !deadline.IsZero() && time.Now().After(deadline) {
			return 0, false, true
		}
		switch {
		case len(w.objs) > 0:
			o := w.objs[len(w.objs)-1]
			w.objs = w.objs[:len(w.objs)-1]
			w.walkObject(o)
		case len(w.strs) > 0:
			s := w.strs[len(w.strs)-1]
			w.strs = w.strs[:len(w.strs)-1]
			w.walkString(s)
		case len(w.envs) > 0:
			e := w.envs[len(w.envs)-1]
			w.envs = w.envs[:len(w.envs)-1]
			w.walkEnv(e)
		case len(w.shapes) > 0:
			s := w.shapes[len(w.shapes)-1]
			w.shapes = w.shapes[:len(w.shapes)-1]
			w.walkShape(s)
		case len(w.rvs) > 0:
			v := w.rvs[len(w.rvs)-1]
			w.rvs = w.rvs[:len(w.rvs)-1]
			w.rv(v)
		case len(w.valss) > 0:
			last := len(w.valss) - 1
			vs := w.valss[last]
			if len(vs) > valsChunk {
				w.valss[last] = vs[valsChunk:]
				vs = vs[:valsChunk]
			} else {
				w.valss[last] = nil
				w.valss = w.valss[:last]
			}
			w.valsItems(vs)
			i |= 1023 // check the deadline after each chunk
		default:
			return w.total + w.largeTotal(), true, true
		}
		w.tick()
	}
	return 0, true, false
}

// largeTotal is the size of the union of the large regions.
func (w *memWalker) largeTotal() int64 {
	if len(w.large) == 0 {
		return 0
	}
	sort.Slice(w.large, func(i, j int) bool { return w.large[i].lo < w.large[j].lo })
	var total int64
	cur := w.large[0]
	for _, iv := range w.large[1:] {
		if iv.lo < cur.hi {
			if iv.hi > cur.hi {
				cur.hi = iv.hi
			}
			continue
		}
		total += int64(cur.hi - cur.lo)
		cur = iv
	}
	total += int64(cur.hi - cur.lo)
	return total
}

// ---- process-wide ceiling ----

// DefaultProcessMemoryLimit is the default process-wide ceiling.
const DefaultProcessMemoryLimit = 4 << 30

var (
	processLimit  atomic.Int64
	activeMu      sync.Mutex
	activeRTs     = map[*Runtime]struct{}{}
	lastCeilingGC atomic.Int64
)

func init() { processLimit.Store(DefaultProcessMemoryLimit) }

// SetBackground marks the Runtime as running for a page the user does not
// look at (a background tab): when the process-wide ceiling is crossed,
// the largest background Runtime is terminated before any other.
func (rt *Runtime) SetBackground(on bool) { rt.background.Store(on) }

// SetProcessMemoryLimit sets the process-wide safety net (0 disables).
// When the live Go heap of the whole process exceeds it, the running
// Runtime with the largest measured memory usage is terminated. Per-Runtime
// limits (SetMemoryLimit) should be well below it; it only matters for
// allocations the per-Runtime accounting misses.
func SetProcessMemoryLimit(bytes int64) { processLimit.Store(bytes) }

func registerActive(rt *Runtime) {
	activeMu.Lock()
	activeRTs[rt] = struct{}{}
	activeMu.Unlock()
}

func unregisterActive(rt *Runtime) {
	activeMu.Lock()
	delete(activeRTs, rt)
	activeMu.Unlock()
}

// ceilingGCInterval is the least time between two collections the
// ceiling forces. A full collection of a heap of several GB takes about
// a second of every core: forced every 200 ms (as it once was), the
// collector never stopped once the heap passed the ceiling.
const ceilingGCInterval = 5 * time.Second

// Readings and actions of ceilingCheck (replaced by tests).
var (
	ceilingReadHeap = heapObjectBytes // heap objects, garbage included
	ceilingReadLive = liveHeapBytes   // live heap marked by the last completed cycle
	ceilingReadGCs  = gcCycles        // completed collections
	ceilingGC       = runtime.GC
	ceilingNow      = time.Now
)

// lastCeilingKill is the collection count at the last interrupt: one
// Runtime per completed collection, so that the memory the previous
// victim frees is measured before another one is chosen.
var lastCeilingKill atomic.Uint64

func gcCycles() uint64 {
	s := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}}
	metrics.Read(s)
	if s[0].Value.Kind() == metrics.KindUint64 {
		return s[0].Value.Uint64()
	}
	return 0
}

// ceilingCheck enforces the process-wide ceiling (from a watcher). The
// heap objects include garbage: a Runtime is interrupted only when the
// live heap of a completed collection is over the ceiling. A collection
// is forced to refresh that figure at most every ceilingGCInterval.
func ceilingCheck() {
	limit := processLimit.Load()
	if limit <= 0 || ceilingReadHeap() <= limit {
		return
	}
	now := ceilingNow().UnixNano()
	last := lastCeilingGC.Load()
	if now-last >= int64(ceilingGCInterval) && lastCeilingGC.CompareAndSwap(last, now) {
		ceilingGC()
	}
	if ceilingReadLive() <= limit {
		return // garbage only: the collector reclaims it
	}
	gcs := ceilingReadGCs()
	if k := lastCeilingKill.Load(); gcs <= k || !lastCeilingKill.CompareAndSwap(k, gcs) {
		return // the last victim's memory is not measured yet
	}
	activeMu.Lock()
	var victim *Runtime
	var best int64 = -1
	bg := false // a background Runtime (SetBackground) is chosen first
	for rt := range activeRTs {
		b := rt.background.Load()
		if u := rt.mem.usage.Load(); (b && !bg) || (b == bg && u > best) {
			best, victim, bg = u, rt, b
		}
		// refresh the figures of the others for the next round
		rt.interruptFlag.CompareAndSwap(0, flagMemCheck)
	}
	activeMu.Unlock()
	if victim != nil {
		victim.Interrupt("out of memory: process heap limit exceeded")
	}
}
