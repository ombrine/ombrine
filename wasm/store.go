package wasm

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"sync/atomic"

	"browser/internal/sharedmem"
)

// Config holds the resource limits and hooks of a Store. Zero fields take
// the defaults below.
type Config struct {
	// Poll must not call into WebAssembly of this Store (such calls fail);
	// the same holds for memory grow hooks.
	// Poll is called periodically while WebAssembly code runs (about every
	// PollInterval loop back-edges and calls). A non-nil error aborts the
	// running code and is returned unchanged by the outermost Call. The JS
	// bindings wire it to the JS runtime's interrupt / time limit check.
	Poll func() error

	// PollInterval is the number of back-edges and calls between Poll
	// calls (default 1024).
	PollInterval int

	// MaxCallDepth bounds nested WebAssembly calls (default 20000).
	MaxCallDepth int

	// MaxStackSlots bounds the value stack, in 8-byte slots shared by all
	// active frames (default 1<<20, 8 MiB).
	MaxStackSlots int

	// MaxMemoryPages caps each memory (default: DefaultMaxMemoryPages).
	MaxMemoryPages uint32

	// MaxStoreMemory caps the bytes of all memories and tables of this
	// Store (default: DefaultMaxStoreMemory).
	MaxStoreMemory int64

	// MaxHostDepth bounds re-entry (host function calling back into
	// WebAssembly, recursively); default 200. Each level recurses on the Go
	// stack.
	MaxHostDepth int

	// Agent is the thread of execution the Store runs on (the JS
	// runtime's agent, shared with it). memory.atomic.wait32/wait64 block
	// through it: they trap ("Atomics.wait cannot be called in this
	// context", as V8) when it is nil or cannot block (a window's main
	// thread), and an Interrupt of the agent wakes a blocked wait, which
	// then aborts the running code through Poll's error (see Store.wait).
	Agent *sharedmem.Agent
}

// Default limits. Memories are ordinary Go byte slices: nothing is
// reserved up front, every access is bounds checked, and growth copies.
// Shared memories reserve (and charge) their effective maximum at
// creation instead (see newSharedMemory).
var (
	// DefaultMaxMemoryPages is 2 GiB minus one page on 64-bit platforms
	// (a JS ArrayBuffer holds at most 2^31-1 bytes, so memory.buffer must
	// not be larger) and 512 MiB on 32-bit ones.
	DefaultMaxMemoryPages uint32 = 32767
	// DefaultMaxStoreMemory is the per-Store total (memories + tables).
	DefaultMaxStoreMemory int64 = 4 << 30
	// processLimit caps the memories and tables of all Stores of the
	// process together.
	processLimit int64 = 8 << 30
)

func init() {
	if strconv.IntSize == 32 {
		DefaultMaxMemoryPages = 8192 // 512 MiB
		DefaultMaxStoreMemory = 768 << 20
		processLimit = 1 << 30
	}
}

// SetProcessMemoryLimit sets the cap on the bytes of all WebAssembly
// memories and tables in the process (all Stores together).
func SetProcessMemoryLimit(n int64) { atomic.StoreInt64(&processLimit, n) }

var processUsed atomic.Int64

// processAcct charges memory that belongs to no Store (compiled modules,
// interned signatures) to the process budget only.
var processAcct = &storeAcct{max: math.MaxInt64}

// ProcessMemoryUsed returns the bytes currently charged by all Stores.
func ProcessMemoryUsed() int64 { return processUsed.Load() }

// Store is the runtime state of one agent: it owns instances, memories,
// tables and globals created in it, and the call stack used to run their
// code. Not safe for concurrent use.
type Store struct {
	cfg Config

	stack     []uint64 // value slots of all active frames
	refs      []any    // reference slots, parallel to stack (grown on demand)
	hi        []uint64 // v128 high halves, parallel to stack (grown on demand)
	frames    []frame  // call frames of active WebAssembly calls
	sp        int      // first free slot in stack
	hooks     int      // > 0 while a Poll or grow hook runs
	hostDepth int

	pollLeft int

	refsHW int // refs[:refsHW] may hold references of active or aborted frames

	// acct is the byte budget of the Store's memories and tables. It is a
	// separate object because the GC cleanups that return bytes refer to
	// it: if they referred to the Store, a Memory reachable from the Store
	// would be reachable from its own cleanup and never collected.
	acct *storeAcct
	// pollAborted is set when Poll aborts running code; the outermost
	// Func.Call marks the instances on the aborted stack and clears it.
	pollAborted bool
	// releasePending is set when Release is called while a call or hook is
	// active, so the stack slices are dropped once the outermost call exits.
	releasePending bool

	gc gcHeap // GC object allocation (accounting cohorts)
}

type storeAcct struct {
	used atomic.Int64
	max  int64
}

// NewStore creates a Store with the given configuration.
func NewStore(cfg Config) *Store {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 1024
	}
	if cfg.MaxCallDepth <= 0 {
		cfg.MaxCallDepth = 20000
	}
	if cfg.MaxStackSlots <= 0 {
		cfg.MaxStackSlots = 1 << 20
	}
	if cfg.MaxMemoryPages == 0 || cfg.MaxMemoryPages > MaxPages {
		cfg.MaxMemoryPages = DefaultMaxMemoryPages
	}
	if limit := uint64(math.MaxInt / PageSize); uint64(cfg.MaxMemoryPages) > limit {
		cfg.MaxMemoryPages = uint32(limit) // 32-bit: the byte length must fit an int
	}
	if cfg.MaxStoreMemory <= 0 {
		cfg.MaxStoreMemory = DefaultMaxStoreMemory
	}
	if cfg.MaxHostDepth <= 0 {
		cfg.MaxHostDepth = 200
	}
	return &Store{cfg: cfg, pollLeft: cfg.PollInterval, acct: &storeAcct{max: cfg.MaxStoreMemory}}
}

// SetPoll replaces the Poll hook.
func (s *Store) SetPoll(f func() error) { s.cfg.Poll = f }

// MemoryUsed returns the bytes charged by this Store's memories and tables.
func (s *Store) MemoryUsed() int64 { return s.acct.used.Load() }

// charge accounts n more bytes (n may be negative) against the Store and
// process limits. Goroutine-safe (cleanups release from the GC's goroutine).
func (s *Store) charge(n int64) error { return s.acct.charge(n) }

func (a *storeAcct) charge(n int64) error {
	if n <= 0 {
		a.used.Add(n)
		processUsed.Add(n)
		return nil
	}
	if a.used.Add(n) > a.max {
		a.used.Add(-n)
		return ErrMemoryLimit
	}
	if processUsed.Add(n) > atomic.LoadInt64(&processLimit) {
		processUsed.Add(-n)
		a.used.Add(-n)
		return ErrMemoryLimit
	}
	return nil
}

// errHookReentry is returned by Func.Call from inside Config.Poll or a
// memory grow hook: those run with frames whose state is not saved, so
// they must not call back into WebAssembly of the same Store.
var errHookReentry = errors.New("wasm: call into WebAssembly from a Poll or grow hook")

// runHook runs a Poll or grow hook, refusing re-entry while it runs.
func (s *Store) runHook(f func() error) error {
	s.hooks++
	defer func() { s.hooks-- }()
	return f()
}

// Release drops the Store's call stack. Memories and tables return their
// bytes to the Store and process budgets when they are garbage collected.
// If called while a WebAssembly call or hook is active, release is deferred
// until the outermost call returns.
func (s *Store) Release() {
	if s.hostDepth > 0 || s.hooks > 0 {
		s.releasePending = true
		return
	}
	s.releasePending = false
	s.stack, s.refs, s.hi, s.frames = nil, nil, nil, nil
	s.refsHW = 0
	s.gc.cur, s.gc.curObjs = nil, 0
}

// bugHook, when set, receives recovered internal panics (tests set it to
// fail loudly).
var bugHook func(where string, r any)

func reportBug(where string, r any) {
	if bugHook != nil {
		bugHook(where, r)
		return
	}
	fmt.Fprintf(os.Stderr, "wasm: BUG: recovered panic in %s: %v\n", where, r)
}
