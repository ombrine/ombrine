package wasm

// Native fuzz targets for the engine:
//
//   FuzzCompile: decode + validate arbitrary bytes, then translate every
//                defined function of valid modules.
//   FuzzRun:     instantiate valid modules with stub imports and call every
//                exported function under a Poll budget.
//   FuzzGen:     the fuzzer's bytes drive the valid-module generator
//                (gen*_test.go, a per-input mix of proposals); the module
//                must validate, then runs as in FuzzRun. Uncaught
//                exceptions must carry an exported tag and a payload of
//                its type.
//
// TestGenGCCharging checks that GC objects are charged to the Store and
// that the charge comes back once they are collected.
//
// Recovered engine panics are reported through bugHook, which these targets
// turn into test failures. Seeds: the spec suite binaries, generated
// modules, and wazero's fuzz regression cases in testdata/fuzz/seeds
// (Apache-2.0, see internal/wazero/LICENSE).
//
// Campaigns: go test -run '^$' -fuzz FuzzRun -fuzztime 30m -parallel 4 ./wasm

import (
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"browser/internal/sharedmem"
)

const (
	fzMaxInput = 1 << 20
	fzSpecDir  = "internal/wazero/testdata/spectest/v2"
	fzSeedDir  = "testdata/fuzz/seeds"
	fzMaxPolls = 400 // Poll calls per export call (~400k back-edges/calls)
)

var errFzBudget = errors.New("fuzz: poll budget exhausted")

// fzFeatures is the feature set of the fuzz targets (every proposal the
// engine implements).
var fzFeatures = FeaturesChromium156

// fzHook makes recovered engine panics fail tb.
func fzHook(tb testing.TB) func() {
	old := bugHook
	bugHook = func(where string, r any) {
		tb.Fatalf("engine bug: recovered panic in %s: %v\n%s", where, r, debug.Stack())
	}
	return func() { bugHook = old }
}

// fzSeeds returns seed module binaries: spec suite files (every step-th),
// checked-in seeds and generated modules.
func fzSeeds(tb testing.TB, step int, gen int) [][]byte {
	var out [][]byte
	files, _ := filepath.Glob(filepath.Join(fzSpecDir, "*.wasm"))
	for i, p := range files {
		if i%step != 0 {
			continue
		}
		if b, err := os.ReadFile(p); err == nil && len(b) <= fzMaxInput {
			out = append(out, b)
		}
	}
	seeds, _ := filepath.Glob(filepath.Join(fzSeedDir, "*.wasm"))
	for _, p := range seeds {
		if b, err := os.ReadFile(p); err == nil {
			out = append(out, b)
		}
	}
	for i := 0; i < gen; i++ {
		out = append(out, genGenerate(&genPRNG{s: uint64(i)}, fzGenConfig(uint64(i))))
	}
	return out
}

func fzGenConfig(seed uint64) genConfig {
	cfg := genDefaultConfig()
	cfg.ImportOther = seed%3 == 0
	cfg.Bounded = seed%2 == 0
	cfg.CanonNaN = seed%4 != 1
	cfg.Start = true
	cfg.Threads = seed%5 == 2
	// M2 proposals: a mix per seed (seed%8 == 0 stays WebAssembly 2.0 +
	// threads).
	if seed%8 != 0 {
		cfg.EH = seed%3 == 1
		cfg.LegacyEH = seed%7 == 3
		cfg.TailCall = seed%4 != 0
		cfg.TypedRefs = seed%5 != 1
		cfg.ExtConst = seed%2 == 1
		cfg.SIMD = seed%3 != 2
		cfg.RelaxedSIMD = seed%6 == 1
		cfg.GC = seed%4 == 2 || seed%9 == 1
	}
	return cfg
}

func fzSeedStep() int {
	if testing.Short() {
		return 20
	}
	return 1
}

func FuzzCompile(f *testing.F) {
	for _, b := range fzSeeds(f, fzSeedStep(), 20) {
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > fzMaxInput {
			return
		}
		defer fzHook(t)()
		m, err := CompileFeatures(data, fzFeatures)
		if err != nil {
			var ce *CompileError
			if !errors.As(err, &ce) {
				t.Fatalf("Compile returned %T %v, want *CompileError", err, err)
			}
			return
		}
		for i := range m.compiled {
			if _, err := m.compile(uint32(i)); err != nil && err != errTooComplex {
				t.Fatalf("translating valid function %d: %v", i, err)
			}
		}
	})
}

func FuzzRun(f *testing.F) {
	for _, b := range fzSeeds(f, fzSeedStep(), 40) {
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > fzMaxInput {
			return
		}
		defer fzHook(t)()
		fzExec(t, data, fzMaxPolls, -1)
	})
}

func FuzzGen(f *testing.F) {
	for i := 0; i < 16; i++ {
		p := &genPRNG{s: uint64(i)}
		b := make([]byte, 64+16*i)
		for j := range b {
			b[j] = byte(p.u64())
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<16 {
			return
		}
		defer fzHook(t)()
		src := &genBytes{b: data}
		var cfg genConfig
		if len(data) > 0 {
			cfg = fzGenConfig(uint64(data[0]))
		} else {
			cfg = genDefaultConfig()
		}
		bin := genGenerate(src, cfg)
		if dump := os.Getenv("WASM_GEN_DUMP"); dump != "" {
			os.WriteFile(filepath.Join(dump, "fuzzgen.wasm"), bin, 0o644)
		}
		if _, err := CompileFeatures(bin, fzFeatures); err != nil {
			t.Fatalf("generated module does not validate: %v\n%s", err, hex.EncodeToString(bin))
		}
		fzExec(t, bin, fzMaxPolls, cfg.Fuel)
	})
}

// TestGenValid checks that generated modules validate and run without
// engine bugs. WASM_GEN_DUMP=dir writes them out (for external validators
// and reference engines).
func TestGenValid(t *testing.T) {
	defer fzHook(t)()
	n := 400
	if testing.Short() {
		n = 60
	}
	dump := os.Getenv("WASM_GEN_DUMP")
	var calls, traps int
	codes := map[string]int{}
	for seed := 0; seed < n; seed++ {
		cfg := fzGenConfig(uint64(seed))
		bin := genGenerate(&genPRNG{s: uint64(seed)}, cfg)
		if dump != "" {
			os.WriteFile(filepath.Join(dump, fmt.Sprintf("gen%05d.wasm", seed)), bin, 0o644)
		}
		if _, err := CompileFeatures(bin, fzFeatures); err != nil {
			t.Fatalf("seed %d: generated module does not validate: %v", seed, err)
		}
		for _, r := range fzExec(t, bin, fzMaxPolls, cfg.Fuel) {
			calls++
			var exc *Exception
			if errors.As(r.err, &exc) {
				codes["exception"]++
			} else if IsTrap(r.err) {
				traps++
				var tr *Trap
				errors.As(r.err, &tr)
				codes[tr.Msg]++
			} else if r.err != nil {
				codes[r.err.Error()]++
			}
		}
	}
	t.Logf("%d modules, %d export calls, %d traps: %v", n, calls, traps, codes)
}

// ---- execution harness ----

// fzExtern is the externref payload passed by the harness.
type fzExtern uint32

func fzMix(h uint64) uint64 {
	h = (h ^ (h >> 30)) * 0xbf58476d1ce4e5b9
	h = (h ^ (h >> 27)) * 0x94d049bb133111eb
	return h ^ (h >> 31)
}

// fzHostResults is the deterministic behavior of the idx-th imported
// function (the differential driver implements the same function).
func fzHostResults(idx int, ft *FuncType, args []Value) []Value {
	h := 0x9e3779b97f4a7c15 * uint64(idx+1)
	var ext any
	for _, a := range args {
		switch a.Type {
		case ExternRef:
			id, _ := a.Ref.(fzExtern)
			h = fzMix(h ^ uint64(id))
			if ext == nil {
				ext = a.Ref
			}
		case FuncRef:
			if a.Ref != nil {
				h = fzMix(h ^ 1)
			} else {
				h = fzMix(h)
			}
		default:
			h = fzMix(h ^ normBits(a.Type, a.Bits))
		}
	}
	res := make([]Value, len(ft.Results))
	for i, t := range ft.Results {
		h = fzMix(h + uint64(i))
		switch t {
		case I32:
			res[i] = ValueI32(int32(h))
		case I64:
			res[i] = ValueI64(int64(h))
		case F32:
			res[i] = ValueF32(float32(int32(h >> 40)))
		case F64:
			res[i] = ValueF64(float64(int64(h >> 20)))
		case ExternRef:
			res[i] = Value{Type: ExternRef, Ref: ext}
		default:
			res[i] = Value{Type: t}
		}
	}
	return res
}

var fzArgI32 = []uint32{0, 1, 0xffffffff, 7, 100, 0x80000000, 0x7fffffff, 3}

// fzArg is the deterministic argument p of exported function number fi
// (null for nullable references; non-null references are not supplied:
// the harness skips such functions).
func fzArg(fi, p int, t ValType) Value {
	k := uint32(fi*3+p) % uint32(len(fzArgI32))
	switch t {
	case V128:
		lo := uint64(fzArgI32[k]) | uint64(fzArgI32[(k+1)%8])<<32
		return ValueV128(lo, ^lo*0x9e3779b97f4a7c15)
	case I32:
		return ValueI32(int32(fzArgI32[k]))
	case I64:
		return ValueI64(int64(int32(fzArgI32[k])) * 0x100000001)
	case F32:
		return ValueF32(float32(int32(fzArgI32[k])) / 4)
	case F64:
		return ValueF64(float64(int32(fzArgI32[k])) / 8)
	case ExternRef:
		if p%2 == 0 {
			return Value{Type: ExternRef, Ref: fzExtern(p + 1)}
		}
	}
	return Value{Type: t}
}

// fzImports builds stub imports for m; ok=false if they would exceed the
// harness's resource limits.
func fzImports(s *Store, m *Module) (imps []Extern, ok bool) {
	nf := 0
	for _, d := range m.Imports() {
		switch d.Kind {
		case KindFunc:
			idx, ft := nf, d.Func
			nf++
			imps = append(imps, s.NewHostFunc(ft, func(args []Value) ([]Value, error) {
				return fzHostResults(idx, ft, args), nil
			}))
		case KindTable:
			if d.Table.Min > 1<<16 {
				return nil, false
			}
			tb, err := s.NewTable(*d.Table, Value{Type: d.Table.Elem})
			if err != nil {
				return nil, false
			}
			imps = append(imps, tb)
		case KindMemory:
			if d.Memory.Min > 256 {
				return nil, false
			}
			mem, err := s.NewMemory(*d.Memory)
			if err != nil {
				return nil, false
			}
			imps = append(imps, mem)
		case KindGlobal:
			v := Value{Type: d.Global.Type}
			if !d.Global.Type.IsRef() {
				v.Bits = normBits(d.Global.Type, 0x4142434445464748)
			}
			g, err := s.NewGlobal(*d.Global, v)
			if err != nil {
				return nil, false
			}
			imps = append(imps, g)
		case KindTag:
			if d.Tag == nil || d.Tag.Type == nil {
				return nil, false
			}
			imps = append(imps, NewTag(d.Tag.Type))
		default:
			return nil, false
		}
	}
	return imps, true
}

// fzResult is the outcome of one export call.
type fzResult struct {
	name  string
	vals  []Value
	err   error
	mem   uint32   // crc32 of the memory after the call
	pages uint32   // memory size after the call
	globs []uint64 // exported globals after the call (refs: id or 1 for non-null)
}

func fzAllowed(err error) bool {
	var exc *Exception
	return err == nil || IsTrap(err) || errors.Is(err, ErrStackOverflow) ||
		errors.Is(err, ErrMemoryLimit) || errors.Is(err, errFzBudget) || errors.As(err, &exc)
}

// fzCheckException checks an uncaught exception: its tag is one of the
// instance's (exported) tags and its payload matches the tag's type.
func fzCheckException(tb testing.TB, s *Store, inst *Instance, name string, err error) {
	var exc *Exception
	if !errors.As(err, &exc) {
		return
	}
	var tag *Tag
	for _, e := range inst.Exports() {
		if t, ok := e.Extern.(*Tag); ok && exc.HasTag(t) {
			tag = t
		}
	}
	if tag == nil {
		tb.Fatalf("calling %q: uncaught exception with a tag the instance does not export", name)
	}
	ps := tag.Type().Params
	pl := exc.Payload()
	if len(pl) != len(ps) {
		tb.Fatalf("calling %q: exception payload has %d values, tag has %d params", name, len(pl), len(ps))
	}
	for i, v := range pl {
		if v.Type != ps[i] {
			tb.Fatalf("calling %q: exception payload %d has type %v, want %v", name, i, v.Type, ps[i])
		}
		if v.Type.IsRef() {
			if _, e := s.importRef(v.Type, v.Ref, fzDef(inst.module, v.Type)...); e != nil {
				tb.Fatalf("calling %q: exception payload %d (%v) is not a valid reference: %v", name, i, v.Type, e)
			}
		} else if v.Type != V128 && v.Hi != 0 {
			tb.Fatalf("calling %q: exception payload %d (%v) has Hi bits", name, i, v.Type)
		}
	}
}

// fzExec compiles bin, instantiates it with stub imports and calls each
// exported function. fuel >= 0 resets an exported "fuel" global before
// each call (generated modules). Unexpected errors fail tb.
func fzExec(tb testing.TB, bin []byte, maxPolls int, fuel int32) []fzResult {
	m, err := CompileFeatures(bin, fzFeatures)
	if err != nil {
		return nil
	}
	// Vary the interrupt and stack limits with the input: a tiny
	// PollInterval exercises the budget exit/resume path at every back-edge
	// and call; small stack limits must give ErrStackOverflow.
	k := crc32.ChecksumIEEE(bin)
	cfg := Config{MaxMemoryPages: 256, MaxStoreMemory: 64 << 20}
	cfg.PollInterval = []int{1024, 1, 2, 3}[k%4]
	if (k>>2)%4 == 0 {
		cfg.MaxCallDepth = 1 + int(k>>4)%64
	}
	if (k>>8)%4 == 0 {
		cfg.MaxStackSlots = 16 + int(k>>10)%4096
	}
	budget := maxPolls * 1024 / cfg.PollInterval
	polls := 0
	cfg.Poll = func() error {
		polls++
		if polls > budget {
			return errFzBudget
		}
		return nil
	}
	// Waits on shared memories block through a blocking agent; a watchdog
	// interrupts calls that wait too long (waits without timeout).
	agent := sharedmem.NewAgent(true)
	cfg.Agent = agent
	s := NewStore(cfg)
	imps, ok := fzImports(s, m)
	if !ok {
		return nil
	}
	inst, err := s.Instantiate(m, imps)
	if err != nil {
		var le *LinkError
		if errors.As(err, &le) {
			tb.Fatalf("Instantiate with matching stub imports: %v", err)
		}
		// Resource limits (RangeError) may also fail instantiation.
		if !fzAllowed(err) && !strings.HasPrefix(err.Error(), "RangeError:") {
			tb.Fatalf("Instantiate: unexpected error %T: %v", err, err)
		}
		return nil
	}
	var fuelG *Global
	if g, ok := inst.Export("fuel").(*Global); ok && fuel >= 0 {
		fuelG = g
	}
	var out []fzResult
	fi := 0
	for _, e := range inst.Exports() {
		fn, ok := e.Extern.(*Func)
		if !ok {
			continue
		}
		ft := fn.Type()
		args := make([]Value, len(ft.Params))
		skip := false
		for p, pt := range ft.Params {
			args[p] = fzArg(fi, p, pt)
			if pt.IsRef() && !pt.Nullable() {
				args[p].Ref = fzNonNull(s, inst, pt)
				skip = skip || args[p].Ref == nil
			}
		}
		fi++
		if skip {
			continue
		}
		if fuelG != nil {
			fuelG.Set(ValueI32(fuel))
		}
		polls = 0
		var watchdog *time.Timer
		if m.memShared {
			watchdog = time.AfterFunc(200*time.Millisecond, agent.Interrupt)
		}
		vals, err := fn.Call(args...)
		if watchdog != nil {
			watchdog.Stop()
			agent.ClearInterrupt()
		}
		if !fzAllowed(err) {
			tb.Fatalf("calling %q: unexpected error %T: %v", e.Name, err, err)
		}
		if err == nil {
			if len(vals) != len(ft.Results) {
				tb.Fatalf("calling %q: %d results, want %d", e.Name, len(vals), len(ft.Results))
			}
			for i, v := range vals {
				if v.Type != ft.Results[i] {
					tb.Fatalf("calling %q: result %d has type %v (%#x), want %v (%#x)", e.Name, i, v.Type, uint64(v.Type), ft.Results[i], uint64(ft.Results[i]))
				}
				if v.Type.IsRef() {
					if _, err := s.importRef(v.Type, v.Ref, fzDef(m, v.Type)...); err != nil {
						tb.Fatalf("calling %q: result %d (%v) is not a valid reference (%T): %v", e.Name, i, v.Type, v.Ref, err)
					}
				}
				if (v.Type == I32 || v.Type == F32) && v.Bits>>32 != 0 {
					tb.Fatalf("calling %q: result %d (%v) has high bits set: %#x", e.Name, i, v.Type, v.Bits)
				}
				if v.Type != V128 && v.Hi != 0 {
					tb.Fatalf("calling %q: result %d (%v) has Hi bits set: %#x", e.Name, i, v.Type, v.Hi)
				}
				if v.Type.IsRef() && !v.Type.Nullable() && v.Ref == nil {
					tb.Fatalf("calling %q: result %d (%v) is null", e.Name, i, v.Type)
				}
				if g, ok := v.Ref.(*Func); ok && v.Type.IsConcrete() && m.features&FeatureGC == 0 {
					if want := m.types[v.Type.TypeIndex()]; !g.Type().Equal(want) {
						tb.Fatalf("calling %q: result %d (%v) is a function of type %v", e.Name, i, v.Type, g.Type())
					}
				}
			}
		}
		fzCheckException(tb, s, inst, e.Name, err)
		r := fzResult{name: e.Name, vals: vals, err: err}
		if mem := inst.Memory(); mem != nil {
			r.mem = crc32.ChecksumIEEE(mem.Bytes())
			r.pages = mem.Pages()
		}
		for _, ge := range inst.Exports() {
			if g, ok := ge.Extern.(*Global); ok && ge.Name != "fuel" {
				r.globs = append(r.globs, fzGlobalBits(g.Get()))
			}
		}
		out = append(out, r)
		if errors.Is(err, errFzBudget) {
			break
		}
	}
	return out
}

// fzNonNull returns an exported function of inst usable as a value of the
// non-null reference type t, or nil.
func fzNonNull(s *Store, inst *Instance, t ValType) any {
	switch t.Heap() {
	case AnyRef, EqRef, I31Ref:
		return I31(0x1234567)
	}
	for _, e := range inst.Exports() {
		fn, ok := e.Extern.(*Func)
		if !ok {
			continue
		}
		if _, err := s.importRef(t, fn, fzDef(inst.module, t)...); err == nil {
			return fn
		}
	}
	return nil
}

// fzDef is the canonical type of a concrete reference type of m (for
// importRef's subtype check).
func fzDef(m *Module, t ValType) []*typeDef {
	if t.IsConcrete() && int(t.TypeIndex()) < len(m.defs) {
		return []*typeDef{m.defs[t.TypeIndex()]}
	}
	return nil
}

func fzGlobalBits(v Value) uint64 {
	switch v.Type {
	case ExternRef:
		if id, ok := v.Ref.(fzExtern); ok {
			return uint64(id)
		}
		if v.Ref != nil {
			return math.MaxUint64
		}
		return 0
	}
	if v.Type.IsRef() {
		if v.Ref != nil {
			return 1
		}
		return 0
	}
	return v.Bits ^ v.Hi*0x9e3779b97f4a7c15
}

// fzDescribe formats results (debugging aid).
func fzDescribe(rs []fzResult) string {
	var b strings.Builder
	for _, r := range rs {
		fmt.Fprintf(&b, "%s: %v err=%v mem=%08x/%d globs=%x\n", r.name, r.vals, r.err, r.mem, r.pages, r.globs)
	}
	return b.String()
}

// fzCharged collects garbage until the process-wide charge stops falling
// below want (cleanups run asynchronously) and returns it.
func fzCharged(want int64) int64 {
	var n int64
	for i := 0; i < 40; i++ {
		runtime.GC()
		time.Sleep(2 * time.Millisecond)
		if n = ProcessMemoryUsed(); n <= want {
			break
		}
	}
	return n
}

// fzGCModule is (type $a (array (mut i64))) (type $s (struct (field i32)))
// (global $g (mut (ref null $a)) (ref.null $a)), exports alloc(n) (global
// $g = array.new_default $a n), clear() ($g = null) and churn(n) (n times
// struct.new $s, dropped).
func fzGCModule() []byte {
	out := []byte{0, 'a', 's', 'm', 1, 0, 0, 0}
	// Types: 0 array, 1 struct, 2 (func (param i32)), 3 (func).
	types := []byte{4, 0x5e, 0x7e, 1, 0x5f, 1, 0x7f, 0, 0x60, 1, 0x7f, 0, 0x60, 0, 0}
	out = genSection(out, 1, types)
	out = genSection(out, 3, []byte{3, 2, 3, 2})
	out = genSection(out, 6, []byte{1, 0x63, 0, 1, 0xd0, 0, 0x0b})
	var exps []byte
	exps = append(exps, 3)
	exps = append(genName(exps, "alloc"), 0, 0)
	exps = append(genName(exps, "clear"), 0, 1)
	exps = append(genName(exps, "churn"), 0, 2)
	out = genSection(out, 7, exps)
	alloc := []byte{0, 0x20, 0, 0xfb, 7, 0, 0x24, 0, 0x0b}
	clear := []byte{0, 0xd0, 0, 0x24, 0, 0x0b}
	// loop: local0 != 0: struct.new $s (local0) drop, local0--, br_if.
	churn := []byte{0, 0x02, 0x40, 0x03, 0x40,
		0x20, 0, 0x45, 0x0d, 1,
		0x20, 0, 0xfb, 0, 1, 0x1a,
		0x20, 0, 0x41, 1, 0x6b, 0x21, 0,
		0x0c, 0, 0x0b, 0x0b, 0x0b}
	code := []byte{3}
	for _, b := range [][]byte{alloc, clear, churn} {
		code = genU32(code, uint32(len(b)))
		code = append(code, b...)
	}
	return genSection(out, 10, code)
}

// TestGenGCCharging checks GC allocation charging: Store.MemoryUsed grows
// with live objects and the charge comes back once they are dropped and
// collected, for a targeted module and for generated GC modules.
func TestGenGCCharging(t *testing.T) {
	defer fzHook(t)()
	m, err := CompileFeatures(fzGCModule(), fzFeatures)
	if err != nil {
		t.Fatal(err)
	}
	base := fzCharged(0)
	func() {
		s := NewStore(Config{})
		inst, err := s.Instantiate(m, nil)
		if err != nil {
			t.Fatal(err)
		}
		call := func(name string, args ...Value) {
			if _, err := inst.Export(name).(*Func).Call(args...); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		u0 := s.MemoryUsed()
		call("alloc", ValueI32(100000))
		if u1 := s.MemoryUsed(); u1-u0 < 800000 {
			t.Fatalf("array.new_default of 100000 i64: MemoryUsed %d -> %d", u0, u1)
		}
		call("clear")
		call("churn", ValueI32(200000))
		// The Store's current cohort (at most cohortBytes) stays charged
		// while the Store can still allocate into it.
		for i := 0; i < 40 && s.MemoryUsed() > u0+cohortBytes; i++ {
			runtime.GC()
			time.Sleep(2 * time.Millisecond)
		}
		if u := s.MemoryUsed(); u > u0+cohortBytes {
			t.Fatalf("after dropping every object: MemoryUsed %d, was %d", u, u0)
		}
	}()
	// Generated GC modules: nothing stays charged once their stores are
	// unreachable.
	n := 300
	if testing.Short() {
		n = 40
	}
	for seed := 0; seed < n; seed++ {
		cfg := fzGenConfig(uint64(seed))
		cfg.GC = true
		bin := genGenerate(&genPRNG{s: uint64(seed) ^ 0x6763}, cfg)
		fzExec(t, bin, fzMaxPolls, cfg.Fuel)
	}
	if got := fzCharged(base); got > base {
		t.Fatalf("after %d generated GC modules: process charge %d, was %d", n, got, base)
	}
}
