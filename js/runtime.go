package js

import (
	"runtime"
	"runtime/metrics"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/text/collate"
)

// Default limits.
const (
	DefaultMaxCallDepth = 10000
	DefaultMemoryLimit  = 1 << 30
	maxGoReentry        = 2500
	maxStackSlots       = 1 << 23
)

type globalBinding struct {
	v       Value
	isConst bool
}

// Env is a runtime scope environment (captured variables).
type Env struct {
	slots  []Value
	parent *Env
	desc   *scopeDesc
	with   *Object
	vars   map[string]Value // vars added by sloppy direct eval
}

// Runtime is an isolated JavaScript realm with its own global object, heap
// and job queue. A Runtime must only be used from one goroutine at a time
// (Interrupt may be called from any goroutine).
type Runtime struct {
	vm         *vm
	emptyShape *Shape
	// arrayShape is the root shape of Array exotic objects. Arrays keep
	// "length" and their elements outside the shape, so they must never
	// share a shape with ordinary objects: every shape-keyed inline cache
	// (own slot, prototype holder, deep, add-property transition) then
	// cannot replay a lookup made on an ordinary object for an Array.
	arrayShape *Shape
	aiCache    arrayIterCache
	clShapes   *closureShapeSet
	ctorProto  ctorProtoCache // ctorPrototype (function.go)
	global     *Object
	globalLex  map[string]*globalBinding
	// codeCachePart is the code cache partition (codecache.go; "" = off)
	codeCachePart string

	// intrinsics
	objectProto, functionProto, arrayProto, stringProto, numberProto, booleanProto    *Object
	symbolProto, bigintProto, errorProto, iteratorProto, asyncIteratorProto           *Object
	arrayIteratorProto, stringIteratorProto, mapIteratorProto, setIteratorProto       *Object
	regexpStringIteratorProto, forInIteratorProto, iteratorHelperProto                *Object
	generatorProto, asyncGeneratorProto, generatorFunctionProto                       *Object
	asyncFunctionProto, asyncGeneratorFunctionProto, asyncFromSyncIteratorProto       *Object
	promiseProto, regexpProto, dateProto, mapProto, setProto, weakMapProto            *Object
	weakSetProto, weakRefProto, finRegProto, arrayBufferProto, sharedArrayBufferProto *Object
	dataViewProto, typedArrayProto, proxyCtor                                         *Object
	typedArrayProtos                                                                  [numTypedKinds]*Object
	typedArrayCtors                                                                   [numTypedKinds]*Object
	errorProtos                                                                       [numErrorKinds]*Object
	errorCtors                                                                        [numErrorKinds]*Object
	capturedStackGet, capturedStackSet                                                *Object // Error.captureStackTrace's "stack" accessor
	objectCtor, functionCtor, arrayCtor, promiseCtor, regexpCtor, symbolCtor          *Object
	arraySpeciesGetter                                                                *Object // original get Array[@@species]
	stringCtor, numberCtor, booleanCtor, mapCtor, setCtor, dateCtor, typedArrayCtor   *Object
	arrayBufferCtor                                                                   *Object
	evalFn, throwTypeErrorFn, arrayProtoValues, promiseResolveFn, promiseThen         *Object
	mapSetFn, setAddFn                                                                *Object
	arrayIterNext, regexpExecFn                                                       *Object
	taLengthGetter                                                                    *Object // original %TypedArray%.prototype.length getter
	promiseSpecies                                                                    *Object // original %Promise%[@@species] getter
	psCache                                                                           promiseSpeciesCache
	genNext                                                                           *Object // original %GeneratorPrototype%.next
	iterResultShape                                                                   *Shape
	regexpProtoShape                                                                  *Shape
	regexpProtoVersion                                                                uint32
	regexpExecSlot                                                                    int // slot of RegExp.prototype.exec (pinned by regexpProtoShape)

	symbolRegistry map[string]*Symbol
	joinStack      map[*Object]bool
	jsonDepth      int

	// jobs
	jobs              []job
	pendingRejections []*Object
	jobsHead          int

	// limits / interrupts
	interruptFlag   atomic.Int32
	interruptMu     sync.Mutex
	interruptReason any
	entryEpoch      uint64 // guarded by interruptMu; bumped at every outermost entry and exit
	maxCallDepth    int
	callDepth       int
	timeLimit       time.Duration
	memWatch        *memWatch
	nativeIterNexts map[*Object]bool
	moduleHost      ModuleHost
	fromAsyncFn     *Object
	modules         map[string]*moduleRecord
	timer           *time.Timer
	apiDepth        int
	memLimit        int64
	mem             memStats

	// host
	hostClasses        map[*Class]bool
	unhandledRejection func(promise *Object, reason Value)
	taggedRejection    func(promise *Object, reason Value, tag any)
	rejectAttr         *any // tag the next rejection is attributed to (instead of the running code's)
	randState          uint64
	regexpStepLimit    int
	legacyRE           *legacyRegExp // RegExp.$1 etc. (builtins_regexp_legacy.go); nil before the first match
	rx                 *rxState      // regexp caches (builtins_regexp.go; owned by the regexp/strings work)
	dateNow            func() time.Time
	location           *time.Location
	collator           *collate.Collator // lazily created by localeCompare

	// Intl
	defaultLocale         string
	intlObj               *Object
	intlNumberFormatProto *Object
	defaultNF             *numberFormat
	defaultNFLocale       string
	collators             map[string]*collate.Collator
	dtfCache              map[string]*dateTimeFormat
	defaultCollator       *collatorObj

	// weak references
	weakQ      *weakQueue
	weakNotify *weakNotify
	kept       []Value // WeakRef targets kept alive until the end of the job

	compileStringsCheck func() error // HostEnsureCanCompileStrings (hostcompile.go)
}

// New creates a runtime with a fresh global environment.
func New() *Runtime {
	rt := &Runtime{
		emptyShape:      newRootShape(),
		arrayShape:      newRootShape(),
		globalLex:       map[string]*globalBinding{},
		symbolRegistry:  map[string]*Symbol{},
		maxCallDepth:    DefaultMaxCallDepth,
		memLimit:        DefaultMemoryLimit,
		randState:       uint64(time.Now().UnixNano()) | 1,
		regexpStepLimit: 50_000_000,
		location:        time.Local,
		weakQ:           &weakQueue{},
	}
	rt.vm = newVM(rt)
	rt.initRealm()
	return rt
}

// SetMaxCallDepth bounds the JS call stack depth (RangeError beyond it).
func (rt *Runtime) SetMaxCallDepth(n int) {
	if n < 10 {
		n = 10
	}
	// Natives that recurse in Go (nested joins, proxy chains, JSON) are
	// bounded by this depth too, so it must stay well below what the Go
	// stack can take: a Go stack overflow cannot be recovered.
	if n > MaxCallDepthLimit {
		n = MaxCallDepthLimit
	}
	rt.maxCallDepth = n
}

// MaxCallDepthLimit is the largest depth SetMaxCallDepth accepts.
const MaxCallDepthLimit = 100000

// SetMemoryLimit sets an approximate heap budget in bytes for large
// allocations made by scripts (0 disables). Exceeding it terminates the
// running script with an uncatchable InterruptedError.
//
// The budget is per Runtime: the engine charges the allocations it makes
// for this Runtime's scripts and periodically measures the memory reachable
// from this Runtime, so a Runtime over its limit cannot get the scripts of
// other Runtimes terminated. See SetProcessMemoryLimit for the process-wide
// safety net.
func (rt *Runtime) SetMemoryLimit(bytes int64) {
	rt.memLimit = bytes
	rt.resetMemAccounting()
}

// SetTimeLimit bounds the wall-clock time of each top-level entry into the
// engine (RunScript, Call, Construct, RunJobs). 0 disables.
func (rt *Runtime) SetTimeLimit(d time.Duration) { rt.timeLimit = d }

// SetTimeZone sets the local time zone used by Date.
func (rt *Runtime) SetTimeZone(loc *time.Location) {
	if loc != nil {
		rt.location = loc
	}
}

// SetNow overrides the clock used by Date.now / new Date().
func (rt *Runtime) SetNow(f func() time.Time) { rt.dateNow = f }

// SetUnhandledRejectionHandler registers a callback for promises rejected
// without handlers (reported after the job queue drains).
func (rt *Runtime) SetUnhandledRejectionHandler(f func(promise *Object, reason Value)) {
	rt.unhandledRejection = f
}

// SetUnhandledRejectionTagHandler is like SetUnhandledRejectionHandler, but
// the callback also receives the tag (see RunScriptTagged, Script.SetTag)
// of the script whose code was running when the promise was rejected: the
// code that called reject() / Promise.reject / threw in a promise job, or
// the async function whose body threw. The tag is nil for untagged code
// and for rejections made by the host with no script on the stack. When
// set, it is called instead of the untagged handler. Tags are only tracked
// while a tag handler is registered.
func (rt *Runtime) SetUnhandledRejectionTagHandler(f func(promise *Object, reason Value, tag any)) {
	rt.taggedRejection = f
}

// Interrupt makes running script code throw an uncatchable termination as
// soon as possible. Safe to call from any goroutine. The flag is cleared
// when the outermost engine entry returns.
func (rt *Runtime) Interrupt(reason any) {
	rt.interruptMu.Lock()
	rt.interruptReason = reason
	rt.interruptMu.Unlock()
	rt.interruptFlag.Store(flagInterrupt)
}

// ClearInterrupt resets a pending interrupt.
func (rt *Runtime) ClearInterrupt() {
	rt.interruptFlag.Store(0)
}

func (rt *Runtime) checkInterrupt() error {
	if f := rt.interruptFlag.Load(); f != 0 {
		if f == flagMemCheck {
			return rt.memCheckRequested()
		}
		rt.interruptMu.Lock()
		r := rt.interruptReason
		rt.interruptMu.Unlock()
		if r == nil {
			r = "interrupted"
		}
		return &InterruptedError{Reason: r}
	}
	return nil
}

// chargeKeys accounts for an own-key list of n integer-indexed keys (the
// key slice plus the index strings) before it is built.
func (rt *Runtime) chargeKeys(n int) error {
	if n < 1<<12 {
		return nil
	}
	if rt.memLimit > 0 && int64(n)*40 > rt.memLimit/2 {
		// catchable: listing the indices of a huge typed array or string
		// is a script error, not a reason to kill the script
		return rt.rangeError("Too many properties to enumerate")
	}
	return rt.chargeMem(n * 40)
}

// heapObjectBytes is the memory currently occupied by heap objects, live or
// not yet collected.
func heapObjectBytes() int64 {
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(s)
	if s[0].Value.Kind() == metrics.KindUint64 {
		return int64(s[0].Value.Uint64())
	}
	return 0
}

func liveHeapBytes() int64 {
	s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(s)
	if s[0].Value.Kind() == metrics.KindUint64 {
		return int64(s[0].Value.Uint64())
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return int64(ms.HeapAlloc)
}

// Global returns the global object.
func (rt *Runtime) Global() *Object { return rt.global }

// ---- API entry/exit (panic safety, timers) ----

// enterAPI is called at every public entry point.
func (rt *Runtime) enterAPI() {
	if rt.apiDepth == 0 {
		rt.interruptMu.Lock()
		rt.entryEpoch++
		epoch := rt.entryEpoch
		rt.interruptMu.Unlock()
		if rt.timeLimit > 0 {
			d := rt.timeLimit
			rt.timer = time.AfterFunc(d, func() { rt.interruptEntry(epoch, "time limit exceeded") })
		}
		if rt.memLimit > 0 {
			rt.startMemWatch(epoch)
		}
	}
	rt.apiDepth++
}

// memWatch periodically samples the live heap while script code runs, so
// that loops making many small allocations (which are not individually
// charged) are still terminated when the heap exceeds the memory limit.
type memWatch struct {
	mu      sync.Mutex
	stopped bool
	t       *time.Timer
}

const memWatchInterval = 25 * time.Millisecond

// interruptEntry interrupts the engine entry identified by epoch. The limit
// timers use it so that a timer firing just as its entry returns cannot
// terminate the next, unrelated entry.
func (rt *Runtime) interruptEntry(epoch uint64, reason any) {
	rt.interruptMu.Lock()
	if rt.entryEpoch == epoch {
		rt.interruptReason = reason
		rt.interruptFlag.Store(flagInterrupt)
	}
	rt.interruptMu.Unlock()
}

func (rt *Runtime) startMemWatch(epoch uint64) {
	w := &memWatch{}
	limit := rt.memLimit
	rt.mem.walkHeap.Store(heapObjectBytes())
	registerActive(rt)
	var tick func()
	tick = func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.stopped {
			return
		}
		ceilingCheck()
		// Ask the Runtime to measure itself when the process heap has grown
		// a lot since its last measurement: some allocation was not
		// charged (or another Runtime is allocating; the request is cheap
		// and rate-limited by the cost of the previous walk).
		growth := heapObjectBytes() - rt.mem.walkHeap.Load()
		min := limit / 4
		if min < 32<<20 {
			min = 32 << 20
		}
		if growth > min {
			now := time.Now().UnixNano()
			gap := 10 * rt.mem.walkDur.Load()
			if gap < int64(100*time.Millisecond) {
				gap = int64(100 * time.Millisecond)
			}
			if now-rt.mem.walkReqAt.Load() > gap {
				rt.mem.walkReqAt.Store(now)
				rt.interruptMu.Lock()
				if rt.entryEpoch == epoch {
					rt.interruptFlag.CompareAndSwap(0, flagMemCheck)
				}
				rt.interruptMu.Unlock()
			}
		}
		w.t = time.AfterFunc(memWatchInterval, tick)
	}
	// (tick also assigns w.t, from the timer goroutine, and may already be
	// running by the time AfterFunc returns)
	w.mu.Lock()
	w.t = time.AfterFunc(memWatchInterval, tick)
	w.mu.Unlock()
	rt.memWatch = w
}

func (w *memWatch) stop() {
	w.mu.Lock()
	w.stopped = true
	if w.t != nil {
		w.t.Stop()
	}
	w.mu.Unlock()
}

func (rt *Runtime) exitAPI() {
	rt.apiDepth--
	if rt.apiDepth == 0 {
		if rt.timer != nil {
			rt.timer.Stop()
			rt.timer = nil
		}
		if rt.memWatch != nil {
			rt.memWatch.stop()
			rt.memWatch = nil
			unregisterActive(rt)
		}
		rt.mem.inNative = false
		rt.mem.inflight = 0
		rt.clearKeptObjects()
		rt.interruptMu.Lock()
		rt.entryEpoch++ // limit timers of this entry are now void
		rt.interruptFlag.Store(0)
		rt.interruptMu.Unlock()
		rt.vm.resetIfIdle()
	}
}

// guard runs f converting Go panics into JS errors and keeping the VM
// consistent.
func (rt *Runtime) guard(f func() (Value, error)) (v Value, err error) {
	rt.enterAPI()
	frames, sp, handlers, depth := len(rt.vm.frames), rt.vm.sp, len(rt.vm.handlers), rt.callDepth
	reentry := rt.vm.reentry
	inNative, inflight := rt.mem.inNative, rt.mem.inflight
	defer func() {
		if r := recover(); r != nil {
			rt.mem.inNative, rt.mem.inflight = inNative, inflight
			// restore VM state
			rt.vm.truncateFrames(frames)
			rt.vm.sp = sp
			rt.vm.handlers = rt.vm.handlers[:handlers]
			rt.callDepth = depth
			rt.vm.reentry = reentry
			if ie, ok := r.(*InterruptedError); ok {
				err = ie
			} else if e, ok := r.(error); ok && isStackOverflow(e) {
				err = rt.rangeError("Maximum call stack size exceeded")
			} else {
				err = rt.internalError(r)
			}
			v = Undefined
		}
		if e, ok := err.(*Exception); ok {
			e.materialize(rt)
		}
		rt.exitAPI()
	}()
	return f()
}

func isStackOverflow(e error) bool { return false }

func (rt *Runtime) internalError(r any) error {
	defer func() { recover() }()
	return rt.newError(GenericError, "internal error: %v", r)
}

// ---- jobs ----

// EnqueueJob schedules a microtask.
func (rt *Runtime) EnqueueJob(f func()) {
	rt.jobs = append(rt.jobs, job{fn: func() error { f(); return nil }})
}

func (rt *Runtime) enqueue(f func() error) { rt.jobs = append(rt.jobs, job{fn: f}) }

// job is a queued microtask: fn, or a promise reaction (which holds its
// argument).
type job struct {
	fn func() error
	r  *promiseReaction
}

func (rt *Runtime) runJob(j job) error {
	if j.r != nil {
		return rt.runReaction(j.r, j.r.val, j.r.rejected)
	}
	return j.fn()
}

// RunJobs drains the microtask queue (including jobs enqueued while
// running). If a job is terminated (Interrupt, time or memory limit) the
// remaining queue is discarded.
func (rt *Runtime) RunJobs() { rt.RunJobsErr() }

// RunJobsErr is like RunJobs but reports an uncatchable termination
// (*InterruptedError) or an internal error that stopped the queue.
func (rt *Runtime) RunJobsErr() error {
	var stop error
	rt.guard(func() (Value, error) {
		rt.drainWeak()
		for rt.jobsHead < len(rt.jobs) {
			if err := rt.checkInterrupt(); err != nil {
				stop = err
				break
			}
			j := rt.jobs[rt.jobsHead]
			rt.jobs[rt.jobsHead] = job{}
			rt.jobsHead++
			_, err := rt.guard(func() (Value, error) { return Undefined, rt.runJob(j) })
			if err != nil && !isCatchable(err) {
				stop = err
				break
			}
		}
		return Undefined, nil
	})
	if stop != nil {
		for i := range rt.jobs {
			rt.jobs[i] = job{}
		}
		rt.jobs = rt.jobs[:0]
		rt.jobsHead = 0
		rt.pendingRejections = nil
		return stop
	}
	if rt.jobsHead >= len(rt.jobs) {
		rt.jobs = rt.jobs[:0]
		rt.jobsHead = 0
	}
	rt.reportUnhandled()
	return nil
}

// PendingJobs reports whether microtasks are queued.
// This includes FinalizationRegistry callbacks queued by the collector.
func (rt *Runtime) PendingJobs() bool { return rt.jobsHead < len(rt.jobs) || rt.weakQ.n.Load() > 0 }

// ---- object creation ----

func (rt *Runtime) newObjectProto(proto *Object) *Object {
	rt.alloc(allocObject)
	return &Object{shape: rt.emptyShape, proto: proto}
}

// NewObject creates an ordinary object inheriting from Object.prototype.
func (rt *Runtime) NewObject() *Object { return rt.newObjectProto(rt.objectProto) }

// NewArray creates an array with the given elements.
func (rt *Runtime) NewArray(vals ...Value) *Object {
	elems := make([]Value, len(vals))
	copy(elems, vals)
	return rt.newArrayFromSlice(elems)
}

func (rt *Runtime) newArrayFromSlice(elems []Value) *Object {
	rt.alloc(allocObject + 32*cap(elems))
	return &Object{shape: rt.arrayShape, proto: rt.arrayProto, class: classArray, elems: elems, alen: uint32(len(elems))}
}

func (rt *Runtime) newArray(capacity int) *Object {
	if capacity > 1<<16 {
		capacity = 1 << 16
	}
	rt.alloc(allocObject + 32*capacity)
	return &Object{shape: rt.arrayShape, proto: rt.arrayProto, class: classArray, elems: make([]Value, 0, capacity)}
}

// arrayCreate implements ArrayCreate with a length.
func (rt *Runtime) arrayCreate(length int64, proto *Object) (*Object, error) {
	if length > 4294967295 {
		return nil, rt.rangeError("Invalid array length")
	}
	if proto == nil {
		proto = rt.arrayProto
	}
	rt.alloc(allocObject)
	a := &Object{shape: rt.arrayShape, proto: proto, class: classArray, alen: uint32(length)}
	if length > 0 && length <= 1<<16 {
		if err := rt.chargeMem(int(length) * 32); err != nil {
			return nil, err
		}
		a.elems = make([]Value, length)
		for i := range a.elems {
			a.elems[i] = empty
		}
	}
	return a, nil
}

func (rt *Runtime) newStringObject(s *jsString, proto *Object) *Object {
	rt.alloc(allocObject)
	o := &Object{shape: rt.emptyShape, proto: proto, class: classString, x: &objExtra{primitive: strVal(s)}}
	o.ex = stringExotic{}
	o.setOwn(wkey("length"), Number(float64(s.n)), 0)
	return o
}

// getPrototypeFromConstructor implements GetPrototypeFromConstructor.
func (rt *Runtime) getPrototypeFromCtor(newTarget *Object, def *Object) (*Object, error) {
	if newTarget == nil {
		return def, nil
	}
	p, err := newTarget.get(rt, wkey("prototype"), newTarget.Value())
	if err != nil {
		return nil, err
	}
	if p.kind == KindObject {
		return p.obj(), nil
	}
	return def, nil
}

// ordinaryCreateFromCtor creates an object whose prototype comes from newTarget.
func (rt *Runtime) ordinaryCreateFromCtor(newTarget *Object, def *Object, class objClass) (*Object, error) {
	proto, err := rt.getPrototypeFromCtor(newTarget, def)
	if err != nil {
		return nil, err
	}
	o := rt.newObjectProto(proto)
	o.class = class
	return o, nil
}

// ---- string exotic ----

type stringExotic struct{}

func (stringExotic) strOwn(o *Object, k PropertyKey) (PropertyDescriptor, bool) {
	if k.sym != nil {
		return PropertyDescriptor{}, false
	}
	s := o.prim().str()
	if i, ok := arrayIndex(k.name); ok && int(i) < s.n {
		return dataDesc(strVal(unitString(s.At(int(i)))), false, true, false), true
	}
	return PropertyDescriptor{}, false
}

func (e stringExotic) getOwn(rt *Runtime, o *Object, k PropertyKey) (PropertyDescriptor, bool, error) {
	if d, ok := e.strOwn(o, k); ok {
		return d, true, nil
	}
	d, ok := o.ordinaryGetOwn(k)
	return d, ok, nil
}

func (e stringExotic) defineOwn(rt *Runtime, o *Object, k PropertyKey, d PropertyDescriptor) (bool, error) {
	if cur, ok := e.strOwn(o, k); ok {
		// immutable: only compatible descriptors succeed
		if d.HasConfigurable && d.Configurable || d.HasEnumerable && !d.Enumerable || d.isAccessor() ||
			d.HasWritable && d.Writable || d.HasValue && !sameValue(d.Value, cur.Value) {
			return false, nil
		}
		return true, nil
	}
	return rt.ordinaryDefineOwn(o, k, d)
}

func (e stringExotic) has(rt *Runtime, o *Object, k PropertyKey) (bool, error) {
	if _, ok := e.strOwn(o, k); ok {
		return true, nil
	}
	if _, ok := o.ordinaryGetOwn(k); ok {
		return true, nil
	}
	if o.proto == nil {
		return false, nil
	}
	return o.proto.hasProperty(rt, k)
}

func (e stringExotic) get(rt *Runtime, o *Object, k PropertyKey, recv Value) (Value, error) {
	if d, ok := e.strOwn(o, k); ok {
		return d.Value, nil
	}
	return ordinaryGetFrom(rt, o, k, recv)
}

func (e stringExotic) set(rt *Runtime, o *Object, k PropertyKey, v Value, recv Value) (bool, error) {
	if _, ok := e.strOwn(o, k); ok {
		return false, nil
	}
	return rt.ordinarySetGeneric(o, k, v, recv)
}

func (e stringExotic) del(rt *Runtime, o *Object, k PropertyKey) (bool, error) {
	if _, ok := e.strOwn(o, k); ok {
		return false, nil
	}
	return o.ordinaryDelete(k), nil
}

func (e stringExotic) keys(rt *Runtime, o *Object) ([]PropertyKey, error) {
	s := o.prim().str()
	if err := rt.chargeKeys(s.n); err != nil {
		return nil, err
	}
	keys := make([]PropertyKey, 0, s.n+4)
	for i := 0; i < s.n; i++ {
		if err := rt.tick(int64(i)); err != nil {
			return nil, err
		}
		keys = append(keys, idxKey(uint32(i)))
	}
	keys = append(keys, o.ordinaryOwnKeys()...)
	return keys, nil
}

// ordinaryGetFrom performs OrdinaryGet starting with o's own ordinary
// storage then the prototype chain.
func ordinaryGetFrom(rt *Runtime, o *Object, k PropertyKey, recv Value) (Value, error) {
	if i, ok := o.findElem(k); ok {
		return o.elems[i], nil
	}
	if s := o.shape.lookup(k); s >= 0 {
		if o.shape.props[s].flags&pAccessor != 0 {
			a := o.slots[s].ref.(*accessor)
			if a.get == nil {
				return Undefined, nil
			}
			return rt.call(a.get, recv, nil)
		}
		return o.slots[s], nil
	}
	if o.proto == nil {
		return Undefined, nil
	}
	return o.proto.get(rt, k, recv)
}

// ordinarySetGeneric is OrdinarySet using the (possibly exotic) own
// property lookup of o.
func (rt *Runtime) ordinarySetGeneric(o *Object, k PropertyKey, v Value, recv Value) (bool, error) {
	d, ok, err := o.getOwnProperty(rt, k)
	if err != nil {
		return false, err
	}
	if !ok {
		p, err := o.getPrototypeOf(rt)
		if err != nil {
			return false, err
		}
		if p != nil {
			return p.set(rt, k, v, recv)
		}
		d = dataDesc(Undefined, true, true, true)
	}
	return rt.setWithOwnDesc(d, k, v, recv)
}

// setWithOwnDesc completes OrdinarySetWithOwnDescriptor.
func (rt *Runtime) setWithOwnDesc(d PropertyDescriptor, k PropertyKey, v Value, recv Value) (bool, error) {
	if d.isAccessor() {
		if d.Set.kind != KindObject {
			return false, nil
		}
		_, err := rt.call(d.Set.obj(), recv, []Value{v})
		return err == nil, err
	}
	if !d.Writable {
		return false, nil
	}
	if recv.kind != KindObject {
		return false, nil
	}
	ro := recv.obj()
	ed, has, err := ro.getOwnProperty(rt, k)
	if err != nil {
		return false, err
	}
	if has {
		if ed.isAccessor() || !ed.Writable {
			return false, nil
		}
		return ro.defineOwnProperty(rt, k, PropertyDescriptor{Value: v, HasValue: true})
	}
	return rt.createDataProperty(ro, k, v)
}
