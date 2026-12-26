package wasm

// WebAssembly core spec testsuite runner. The test data are JSON command
// scripts plus .wasm files (wast2json / wasm-tools json-from-wast output)
// under internal/wazero/testdata/spectest/<suite>; see
// internal/wazero/README.md for their sources. Each suite runs with its own
// feature set (specSuites):
//
//	v2                   WebAssembly 2.0 without SIMD (FeaturesM1)
//	simd                 v2/simd_*.json (FeaturesM1 + SIMD + relaxed SIMD)
//	relaxed-simd         relaxed SIMD (same features)
//	threads              atomics and shared memories (FeaturesM1)
//	exception-handling, legacy-exceptions, tail-call, function-references,
//	gc, extended-const, multi-memory, memory64, core3 (the Wasm 3.0
//	versions of core tests that changed since v2): FeaturesChromium156
//
// Subtests are TestSpec/<suite>/<file>; failures are reported as file:line.
// Text-format modules are run through the binary wasm-tools encoded for
// them when there is one (binary_filename) and skipped otherwise. Trap
// commands compare trap-vs-no-trap (the error class), not messages.
//
// Only strict suites (v2, threads) fail the test; the others log their
// failures (visible with -v) and every suite's pass/fail/skip counts are
// logged at the end: `go test -run TestSpec -v ./wasm/ | grep 'spec:'`
// measures the proposals while their runtime support is incomplete.
//
// Flags:
//
//	-spec.strict     every suite counts: any failing command fails the test
//	-spec.trapcodes  also check that trap codes match the expected trap text

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/internal/sharedmem"
)

var (
	specTrapCodes = flag.Bool("spec.trapcodes", false, "spec test: also compare trap codes with the expected trap text")
	specStrict    = flag.Bool("spec.strict", false, "spec test: failures in every suite (not only v2 and threads) fail the test")
)

const specRoot = "internal/wazero/testdata/spectest"

const specSIMD = FeaturesM1 | FeatureSIMD | FeatureRelaxedSIMD

// specSuite is one spec test suite: the .json scripts of dir selected by
// match, compiled with features.
type specSuite struct {
	name     string
	dir      string
	match    func(base string) bool // nil: every script
	features Features
	strict   bool // failures fail the test (always with -spec.strict)
}

func specIsSIMD(base string) bool { return strings.HasPrefix(base, "simd_") }

var specSuites = []specSuite{
	{name: "v2", dir: "v2", match: func(b string) bool { return !specIsSIMD(b) }, features: FeaturesM1, strict: true},
	{name: "simd", dir: "v2", match: specIsSIMD, features: specSIMD},
	{name: "relaxed-simd", dir: "relaxed-simd", features: specSIMD},
	{name: "threads", dir: "threads", features: FeaturesM1, strict: true},
	{name: "exception-handling", dir: "exception-handling", features: FeaturesChromium156},
	{name: "legacy-exceptions", dir: "legacy-exceptions", features: FeaturesChromium156},
	{name: "tail-call", dir: "tail-call", features: FeaturesChromium156},
	{name: "function-references", dir: "function-references", features: FeaturesChromium156},
	{name: "gc", dir: "gc", features: FeaturesChromium156},
	{name: "extended-const", dir: "extended-const", features: FeaturesChromium156},
	{name: "multi-memory", dir: "multi-memory", features: FeaturesChromium156},
	{name: "memory64", dir: "memory64", features: FeaturesChromium156},
	{name: "core3", dir: "core3", features: FeaturesChromium156},
}

type specScript struct {
	SourceFile string        `json:"source_filename"`
	Commands   []specCommand `json:"commands"`
}

type specCommand struct {
	Type       string     `json:"type"`
	Line       int        `json:"line"`
	Name       string     `json:"name"`
	Filename   string     `json:"filename"`
	BinaryFile string     `json:"binary_filename"` // wasm-tools: binary encoding of a text module
	As         string     `json:"as"`
	Instance   string     `json:"instance"` // module_instance: instance name
	Module     string     `json:"module"`   // module_instance: module definition name
	Action     specAction `json:"action"`
	Expected   []specVal  `json:"expected"`
	ModuleType string     `json:"module_type"`
	Text       string     `json:"text"`
}

type specAction struct {
	Type   string    `json:"type"`
	Module string    `json:"module"`
	Field  string    `json:"field"`
	Args   []specVal `json:"args"`
}

// specVal is an argument or a result pattern. Value is a JSON string
// (numbers, "null", NaN classes) or, for v128, an array of lane strings.
// "either" patterns list their alternatives in Values.
type specVal struct {
	Type     string          `json:"type"`
	LaneType string          `json:"lane_type"`
	Value    json.RawMessage `json:"value"`
	Values   []specVal       `json:"values"`
}

// str returns the scalar value (ok false if absent).
func (v specVal) str() (string, bool) {
	if len(v.Value) == 0 || v.Value[0] != '"' {
		return "", false
	}
	var s string
	if json.Unmarshal(v.Value, &s) != nil {
		return "", false
	}
	return s, true
}

func (v specVal) lanes() ([]string, error) {
	var ls []string
	if err := json.Unmarshal(v.Value, &ls); err != nil {
		return nil, fmt.Errorf("bad v128 lanes %s: %v", v.Value, err)
	}
	return ls, nil
}

func (v specVal) String() string {
	if v.Type == "either" {
		s := make([]string, len(v.Values))
		for i, a := range v.Values {
			s[i] = a.String()
		}
		return "either(" + strings.Join(s, " | ") + ")"
	}
	if len(v.Value) == 0 {
		return v.Type
	}
	if v.LaneType != "" {
		return v.Type + "." + v.LaneType + ":" + string(v.Value)
	}
	s, _ := v.str()
	return v.Type + ":" + s
}

// specExtern is the host value of "ref.extern N" and "ref.host N".
type specExtern uint32

// specCounts tallies command outcomes.
type specCounts struct {
	pass, fail, skip int
}

func (c *specCounts) add(o specCounts) { c.pass += o.pass; c.fail += o.fail; c.skip += o.skip }

func TestSpec(t *testing.T) {
	type suiteResult struct {
		files  int
		counts specCounts
		failed []string
		strict bool
	}
	var (
		mu      sync.Mutex
		results = make([]suiteResult, len(specSuites))
	)
	t.Cleanup(func() {
		var total specCounts
		for i := range specSuites {
			s, r := &specSuites[i], &results[i]
			total.add(r.counts)
			mode := "log only"
			if r.strict {
				mode = "strict"
			}
			t.Logf("spec: %-20s %4d files %7d passed %6d failed %6d skipped (%s)", s.name, r.files, r.counts.pass, r.counts.fail, r.counts.skip, mode)
			if len(r.failed) > 0 {
				sort.Strings(r.failed)
				t.Logf("spec: %s failing files: %s", s.name, strings.Join(r.failed, " "))
			}
		}
		t.Logf("spec: total %d passed, %d failed, %d skipped", total.pass, total.fail, total.skip)
	})
	for si := range specSuites {
		s := &specSuites[si]
		res := &results[si]
		res.strict = s.strict || *specStrict
		all, err := filepath.Glob(filepath.Join(specRoot, s.dir, "*.json"))
		if err != nil {
			t.Fatal(err)
		}
		var files []string
		for _, f := range all {
			if s.match == nil || s.match(filepath.Base(f)) {
				files = append(files, f)
			}
		}
		sort.Strings(files)
		res.files = len(files)
		if len(files) == 0 {
			if s.strict {
				t.Fatalf("no spec test files for suite %s in %s", s.name, filepath.Join(specRoot, s.dir))
			}
			continue
		}
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			for _, f := range files {
				name := strings.TrimSuffix(filepath.Base(f), ".json")
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					c := runSpecFile(t, s, res.strict, f)
					mu.Lock()
					res.counts.add(c)
					if c.fail > 0 {
						res.failed = append(res.failed, fmt.Sprintf("%s(%d)", name, c.fail))
					}
					mu.Unlock()
				})
			}
		})
	}
}

// specRunner is the state of one script: a Store, the registered modules
// and the named instances and module definitions.
type specRunner struct {
	t        *testing.T
	file     string // wast name, for messages
	dir      string
	features Features
	strict   bool
	store    *Store
	deadline time.Time

	registered map[string]map[string]Extern // register "as" -> exports
	named      map[string]*Instance         // "$name" -> instance
	defs       map[string]*Module           // module_definition "$name" -> module
	skipped    map[string]bool              // named modules that were skipped
	last       *Instance                    // most recent module (nil if it failed)
	lastOK     bool                         // last module command succeeded
	lastSkip   bool                         // last module command was skipped

	counts specCounts
	errs   int
}

var errSpecTimeout = errors.New("spec test: time limit exceeded")

const specMaxErrsPerFile = 40

func runSpecFile(t *testing.T, s *specSuite, strict bool, path string) specCounts {
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var sc specScript
	if err := json.Unmarshal(raw, &sc); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	r := &specRunner{
		t:          t,
		file:       s.name + "/" + filepath.Base(sc.SourceFile),
		dir:        filepath.Dir(path),
		features:   s.features,
		strict:     strict,
		registered: map[string]map[string]Extern{},
		named:      map[string]*Instance{},
		defs:       map[string]*Module{},
		skipped:    map[string]bool{},
		deadline:   time.Now().Add(60 * time.Second),
	}
	r.store = NewStore(Config{
		Poll: func() error {
			if time.Now().After(r.deadline) {
				return errSpecTimeout
			}
			return nil
		},
		// An agent that can block, so memory.atomic.wait returns
		// "not-equal" / "timed-out" instead of trapping.
		Agent: sharedmem.NewAgent(true),
	})
	r.registered["spectest"] = specHostModule(r.store)
	for i := range sc.Commands {
		c := &sc.Commands[i]
		if err := r.run(c); err != nil {
			if err == errSpecSkip {
				r.counts.skip++
				continue
			}
			r.counts.fail++
			r.errs++
			if r.errs <= specMaxErrsPerFile {
				r.report("%s:%d %s: %v", r.file, c.Line, c.Type, err)
			}
			continue
		}
		r.counts.pass++
	}
	if r.errs > specMaxErrsPerFile {
		r.report("%s: %d more failures not shown", r.file, r.errs-specMaxErrsPerFile)
	}
	return r.counts
}

func (r *specRunner) report(format string, args ...any) {
	if r.strict {
		r.t.Errorf(format, args...)
	} else {
		r.t.Logf(format, args...)
	}
}

var errSpecSkip = errors.New("skip")

// binFile returns the binary module file of a module command, or "" for a
// text module without a binary encoding.
func (c *specCommand) binFile() string {
	if c.ModuleType == "text" {
		if c.BinaryFile != "" {
			return c.BinaryFile
		}
		return ""
	}
	return c.Filename
}

func (r *specRunner) run(c *specCommand) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	switch c.Type {
	case "module":
		file := c.binFile()
		if file == "" {
			r.last, r.lastOK, r.lastSkip = nil, false, true
			if c.Name != "" {
				r.skipped[c.Name] = true
			}
			return errSpecSkip
		}
		inst, err := r.instantiateFile(file)
		r.last, r.lastOK, r.lastSkip = inst, err == nil, false
		if err != nil {
			return err
		}
		if c.Name != "" {
			r.named[c.Name] = inst
		}
		return nil
	case "module_definition":
		file := c.binFile()
		if file == "" {
			if c.Name != "" {
				r.skipped[c.Name] = true
			}
			return errSpecSkip
		}
		m, err := r.compileFile(file)
		if err != nil {
			return err
		}
		if c.Name != "" {
			r.defs[c.Name] = m
		}
		return nil
	case "module_instance":
		if r.skipped[c.Module] {
			r.skipped[c.Instance] = true
			r.last, r.lastOK, r.lastSkip = nil, false, true
			return errSpecSkip
		}
		m := r.defs[c.Module]
		if m == nil {
			r.last, r.lastOK, r.lastSkip = nil, false, false
			return fmt.Errorf("module definition %s not available", c.Module)
		}
		inst, err := r.instantiate(m)
		r.last, r.lastOK, r.lastSkip = inst, err == nil, false
		if err != nil {
			return err
		}
		if c.Instance != "" {
			r.named[c.Instance] = inst
		}
		return nil
	case "register":
		inst := r.last
		if c.Name != "" {
			inst = r.named[c.Name]
			if inst == nil && r.skipped[c.Name] {
				return errSpecSkip
			}
		} else if inst == nil && r.lastSkip {
			return errSpecSkip
		}
		if inst == nil {
			return fmt.Errorf("register %q: module not available", c.As)
		}
		ex := map[string]Extern{}
		for _, e := range inst.Exports() {
			ex[e.Name] = e.Extern
		}
		r.registered[c.As] = ex
		return nil
	case "action":
		_, err := r.do(&c.Action)
		return err
	case "assert_return":
		got, err := r.do(&c.Action)
		if err != nil {
			return err
		}
		return specCheckResults(got, c.Expected)
	case "assert_trap":
		if c.Action.Type == "" && c.Filename != "" { // a module whose start traps
			file := c.binFile()
			if file == "" {
				return errSpecSkip
			}
			_, err := r.instantiateFile(file)
			return r.checkTrap(err, c.Text)
		}
		_, err := r.do(&c.Action)
		return r.checkTrap(err, c.Text)
	case "assert_exception":
		_, err := r.do(&c.Action)
		var ex *Exception
		if errors.As(err, &ex) {
			return nil
		}
		if err == errSpecSkip {
			return err
		}
		if err == nil {
			return fmt.Errorf("%s: returned, want exception", specActionString(&c.Action))
		}
		return fmt.Errorf("%s: want exception, got %T %v", specActionString(&c.Action), err, err)
	case "assert_exhaustion":
		_, err := r.do(&c.Action)
		if errors.Is(err, ErrStackOverflow) {
			return nil
		}
		if err == errSpecSkip {
			return err
		}
		return fmt.Errorf("%s: want stack overflow, got %v", specActionString(&c.Action), err)
	case "assert_invalid", "assert_malformed":
		file := c.binFile()
		if file == "" {
			return errSpecSkip
		}
		_, err := r.compileFile(file)
		var ce *CompileError
		if errors.As(err, &ce) {
			return nil
		}
		if err == nil {
			return fmt.Errorf("%s compiled, want CompileError (%s)", file, c.Text)
		}
		return fmt.Errorf("%s: want CompileError (%s), got %T %v", file, c.Text, err, err)
	case "assert_unlinkable":
		file := c.binFile()
		if file == "" {
			return errSpecSkip
		}
		_, err := r.instantiateFile(file)
		var le *LinkError
		if errors.As(err, &le) {
			return nil
		}
		return fmt.Errorf("%s: want LinkError (%s), got %v", file, c.Text, err)
	case "assert_uninstantiable":
		file := c.binFile()
		if file == "" {
			return errSpecSkip
		}
		_, err := r.instantiateFile(file)
		var ex *Exception
		if errors.As(err, &ex) { // the start function threw
			return nil
		}
		return r.checkTrap(err, c.Text)
	}
	return fmt.Errorf("unsupported command type %q", c.Type)
}

func (r *specRunner) compileFile(file string) (*Module, error) {
	bin, err := os.ReadFile(filepath.Join(r.dir, file))
	if err != nil {
		return nil, err
	}
	return CompileFeatures(bin, r.features)
}

// instantiateFile compiles and instantiates a module file.
func (r *specRunner) instantiateFile(file string) (*Instance, error) {
	m, err := r.compileFile(file)
	if err != nil {
		return nil, err
	}
	return r.instantiate(m)
}

// instantiate instantiates m, resolving imports from the registered
// modules. Unresolvable imports are a *LinkError.
func (r *specRunner) instantiate(m *Module) (*Instance, error) {
	imps := make([]Extern, len(m.Imports()))
	for i, d := range m.Imports() {
		ex := r.registered[d.Module][d.Name]
		if ex == nil {
			return nil, &LinkError{Msg: fmt.Sprintf("spec harness: unknown import %q.%q", d.Module, d.Name)}
		}
		imps[i] = ex
	}
	r.deadline = time.Now().Add(30 * time.Second)
	return r.store.Instantiate(m, imps)
}

func (r *specRunner) checkTrap(err error, text string) error {
	if err == errSpecSkip {
		return err
	}
	if err == nil {
		return fmt.Errorf("no trap, want trap %q", text)
	}
	var tr *Trap
	if !errors.As(err, &tr) {
		return fmt.Errorf("want trap %q, got %T %v", text, err, err)
	}
	if *specTrapCodes {
		if want, ok := specTrapTexts[text]; ok {
			for _, c := range want {
				if tr.Code == c {
					return nil
				}
			}
			return fmt.Errorf("trap code %d (%s), want %q", tr.Code, tr.Msg, text)
		}
	}
	return nil
}

var specTrapTexts = map[string][]TrapCode{
	"indirect call type mismatch":   {TrapIndirectCallType},
	"integer divide by zero":        {TrapIntegerDivideByZero, TrapRemainderByZero},
	"integer overflow":              {TrapIntegerOverflow, TrapDivideUnrepresentable},
	"invalid conversion to integer": {TrapInvalidConversion},
	"out of bounds memory access":   {TrapMemoryOutOfBounds, TrapDataSegmentOutOfBounds},
	"out of bounds table access":    {TrapTableOutOfBounds, TrapElemSegmentOutOfBounds},
	"undefined element":             {TrapUndefinedElement, TrapTableOutOfBounds},
	"uninitialized element":         {TrapUninitializedElement, TrapIndirectCallNull},
	"uninitialized element 2":       {TrapUninitializedElement, TrapIndirectCallNull},
	"unreachable":                   {TrapUnreachable},
	"unaligned atomic":              {TrapUnalignedAtomic},
	"expected shared memory":        {TrapWaitUnshared},
	"null reference":                {TrapNullReference, TrapNullDeref},
	"null function reference":       {TrapNullReference, TrapIndirectCallNull, TrapNullDeref},
	"null structure reference":      {TrapNullReference, TrapNullDeref},
	"null array reference":          {TrapNullReference, TrapNullDeref},
	"null i31 reference":            {TrapNullReference, TrapNullDeref},
	"null exception reference":      {TrapRethrowNull},
	"out of bounds array access":    {TrapArrayOutOfBounds},
	"cast failure":                  {TrapCastFailure},
}

func (r *specRunner) instanceFor(a *specAction) (*Instance, error) {
	if a.Module != "" {
		inst := r.named[a.Module]
		if inst == nil {
			if r.skipped[a.Module] {
				return nil, errSpecSkip
			}
			return nil, fmt.Errorf("module %s not available", a.Module)
		}
		return inst, nil
	}
	if r.last == nil || !r.lastOK {
		if r.lastSkip {
			return nil, errSpecSkip
		}
		return nil, errors.New("no current module (last module command failed)")
	}
	return r.last, nil
}

// do performs an invoke or get action.
func (r *specRunner) do(a *specAction) ([]Value, error) {
	inst, err := r.instanceFor(a)
	if err != nil {
		return nil, err
	}
	ex := inst.Export(a.Field)
	switch a.Type {
	case "invoke":
		f, ok := ex.(*Func)
		if !ok {
			return nil, fmt.Errorf("no exported function %q", a.Field)
		}
		args := make([]Value, len(a.Args))
		for i, v := range a.Args {
			if args[i], err = specParseVal(v); err != nil {
				return nil, err
			}
		}
		r.deadline = time.Now().Add(30 * time.Second)
		res, err := f.Call(args...)
		var ie *ErrInternal
		if errors.As(err, &ie) {
			return nil, fmt.Errorf("%s: INTERNAL ERROR: %v", specActionString(a), err)
		}
		return res, err
	case "get":
		g, ok := ex.(*Global)
		if !ok {
			return nil, fmt.Errorf("no exported global %q", a.Field)
		}
		return []Value{g.Get()}, nil
	}
	return nil, fmt.Errorf("unsupported action %q", a.Type)
}

func specActionString(a *specAction) string {
	var b strings.Builder
	if a.Module != "" {
		b.WriteString(a.Module + ".")
	}
	b.WriteString(a.Field + "(")
	for i, v := range a.Args {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(v.String())
	}
	b.WriteString(")")
	return b.String()
}

// specValType maps a JSON value type name to a ValType. "refnull" (a null
// of any type, wasm-tools' `(ref.null)` pattern) maps to NullRef.
func specValType(s string) (ValType, error) {
	switch s {
	case "i32":
		return I32, nil
	case "i64":
		return I64, nil
	case "f32":
		return F32, nil
	case "f64":
		return F64, nil
	case "v128":
		return V128, nil
	case "funcref":
		return FuncRef, nil
	case "externref":
		return ExternRef, nil
	case "anyref":
		return AnyRef, nil
	case "eqref":
		return EqRef, nil
	case "i31ref":
		return I31Ref, nil
	case "structref":
		return StructRef, nil
	case "arrayref":
		return ArrayRef, nil
	case "exnref":
		return ExnRef, nil
	case "nullref", "refnull":
		return NullRef, nil
	case "nullfuncref":
		return NullFuncRef, nil
	case "nullexternref":
		return NullExternRef, nil
	case "nullexnref":
		return NullExnRef, nil
	}
	return 0, fmt.Errorf("unsupported value type %q", s)
}

// specParseNum parses a decimal bit pattern of the given width; negative
// values (wasm-tools writes some lanes and results signed) are two's
// complement.
func specParseNum(s string, bits int) (uint64, error) {
	if n, err := strconv.ParseUint(s, 10, bits); err == nil {
		return n, nil
	}
	n, err := strconv.ParseInt(s, 10, bits)
	if err != nil {
		return 0, err
	}
	if bits == 64 {
		return uint64(n), nil
	}
	return uint64(n) & (1<<bits - 1), nil
}

// specLane describes a v128 lane interpretation.
func specLane(laneType string) (bits int, isFloat bool, err error) {
	switch laneType {
	case "i8":
		return 8, false, nil
	case "i16":
		return 16, false, nil
	case "i32":
		return 32, false, nil
	case "i64":
		return 64, false, nil
	case "f32":
		return 32, true, nil
	case "f64":
		return 64, true, nil
	}
	return 0, false, fmt.Errorf("bad v128 lane type %q", laneType)
}

func specV128(v specVal) (lo, hi uint64, err error) {
	bits, _, err := specLane(v.LaneType)
	if err != nil {
		return 0, 0, err
	}
	ls, err := v.lanes()
	if err != nil {
		return 0, 0, err
	}
	if len(ls) != 128/bits {
		return 0, 0, fmt.Errorf("v128 %s: %d lanes", v.LaneType, len(ls))
	}
	var b [16]byte
	for i, s := range ls {
		n, err := specParseNum(s, bits)
		if err != nil {
			return 0, 0, fmt.Errorf("bad v128 lane %q: %v", s, err)
		}
		specPutLane(b[:], i, bits, n)
	}
	return binary.LittleEndian.Uint64(b[:8]), binary.LittleEndian.Uint64(b[8:]), nil
}

func specPutLane(b []byte, i, bits int, n uint64) {
	switch bits {
	case 8:
		b[i] = byte(n)
	case 16:
		binary.LittleEndian.PutUint16(b[2*i:], uint16(n))
	case 32:
		binary.LittleEndian.PutUint32(b[4*i:], uint32(n))
	case 64:
		binary.LittleEndian.PutUint64(b[8*i:], n)
	}
}

func specGetLane(b []byte, i, bits int) uint64 {
	switch bits {
	case 8:
		return uint64(b[i])
	case 16:
		return uint64(binary.LittleEndian.Uint16(b[2*i:]))
	case 32:
		return uint64(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return binary.LittleEndian.Uint64(b[8*i:])
}

// specParseVal converts an argument (a concrete value, never a NaN class).
func specParseVal(v specVal) (Value, error) {
	t, err := specValType(v.Type)
	if err != nil {
		return Value{}, err
	}
	if t == V128 {
		lo, hi, err := specV128(v)
		if err != nil {
			return Value{}, err
		}
		return ValueV128(lo, hi), nil
	}
	s, ok := v.str()
	if t.IsRef() {
		if !ok || s == "null" {
			return Value{Type: t}, nil
		}
		switch t {
		case ExternRef, AnyRef: // ref.extern N, ref.host N
			n, err := strconv.ParseUint(s, 10, 32)
			if err != nil {
				return Value{}, err
			}
			return Value{Type: t, Ref: specExtern(n)}, nil
		}
		return Value{}, fmt.Errorf("non-null %s argument %q", v.Type, s)
	}
	if !ok {
		return Value{}, fmt.Errorf("argument %s without value", v.Type)
	}
	bits := 64
	if t == I32 || t == F32 {
		bits = 32
	}
	n, err := specParseNum(s, bits)
	if err != nil {
		return Value{}, fmt.Errorf("bad %s value %q: %v", v.Type, s, err)
	}
	return Value{Type: t, Bits: n}, nil
}

func specFmtRef(r any) string {
	switch v := r.(type) {
	case nil:
		return "null"
	case specExtern:
		return fmt.Sprintf("host %d", uint32(v))
	case I31:
		return fmt.Sprintf("i31 %d", uint32(v))
	}
	return fmt.Sprintf("%T", r)
}

func specFmtValue(v Value) string {
	switch v.Type {
	case I32:
		return fmt.Sprintf("i32:%d", uint32(v.Bits))
	case I64:
		return fmt.Sprintf("i64:%d", v.Bits)
	case F32:
		return fmt.Sprintf("f32:%d(%g)", uint32(v.Bits), math.Float32frombits(uint32(v.Bits)))
	case F64:
		return fmt.Sprintf("f64:%d(%g)", v.Bits, math.Float64frombits(v.Bits))
	case V128:
		return fmt.Sprintf("v128:%#016x_%016x", v.Hi, v.Bits)
	}
	if v.Type.IsRef() {
		return v.Type.String() + ":" + specFmtRef(v.Ref)
	}
	return fmt.Sprintf("%v:%#x", v.Type, v.Bits)
}

func specFmtValues(vs []Value) string {
	s := make([]string, len(vs))
	for i, v := range vs {
		s[i] = specFmtValue(v)
	}
	return "[" + strings.Join(s, ", ") + "]"
}

func specCheckResults(got []Value, want []specVal) error {
	if len(got) != len(want) {
		return fmt.Errorf("got %d results %s, want %v", len(got), specFmtValues(got), want)
	}
	for i, w := range want {
		if err := specMatch(got[i], w); err != nil {
			return fmt.Errorf("result %d: %v (got %s, want %v)", i, err, specFmtValues(got), want)
		}
	}
	return nil
}

func specMatch(g Value, w specVal) error {
	if w.Type == "either" {
		if len(w.Values) == 0 {
			return errors.New("empty either")
		}
		var first error
		for _, a := range w.Values {
			err := specMatch(g, a)
			if err == nil {
				return nil
			}
			if first == nil {
				first = err
			}
		}
		return fmt.Errorf("no alternative matches (first: %v)", first)
	}
	t, err := specValType(w.Type)
	if err != nil {
		return err
	}
	if t.IsRef() {
		if !g.Type.IsRef() {
			return fmt.Errorf("type %v, want a reference", g.Type)
		}
		return specMatchRef(g, w, t)
	}
	if g.Type != t {
		return fmt.Errorf("type %v, want %v", g.Type, t)
	}
	if t == V128 {
		return specMatchV128(g, w)
	}
	s, ok := w.str()
	if !ok {
		return errors.New("expected value missing")
	}
	bits := 64
	if t == I32 || t == F32 {
		bits = 32
	}
	if t == F32 || t == F64 {
		if ok, isNaN := specMatchNaN(s, bits, g.Bits); isNaN {
			if !ok {
				return errors.New("not a " + s + " NaN")
			}
			return nil
		}
	}
	n, err := specParseNum(s, bits)
	if err != nil {
		return fmt.Errorf("bad expected value %q: %v", s, err)
	}
	if normBits(t, g.Bits) != n {
		return errors.New("value mismatch")
	}
	return nil
}

// specMatchNaN checks a NaN class pattern; isNaN is false if s is not one.
func specMatchNaN(s string, bits int, v uint64) (ok, isNaN bool) {
	switch s {
	case "nan:canonical":
		if bits == 32 {
			return uint32(v)&0x7fffffff == 0x7fc00000, true
		}
		return v&0x7fffffffffffffff == 0x7ff8000000000000, true
	case "nan:arithmetic":
		if bits == 32 {
			return uint32(v)&0x7fc00000 == 0x7fc00000, true
		}
		return v&0x7ff8000000000000 == 0x7ff8000000000000, true
	}
	return false, false
}

func specMatchV128(g Value, w specVal) error {
	bits, isFloat, err := specLane(w.LaneType)
	if err != nil {
		return err
	}
	ls, err := w.lanes()
	if err != nil {
		return err
	}
	if len(ls) != 128/bits {
		return fmt.Errorf("v128 %s: %d lanes", w.LaneType, len(ls))
	}
	var b [16]byte
	binary.LittleEndian.PutUint64(b[:8], g.Bits)
	binary.LittleEndian.PutUint64(b[8:], g.Hi)
	for i, s := range ls {
		lane := specGetLane(b[:], i, bits)
		if isFloat {
			if ok, isNaN := specMatchNaN(s, bits, lane); isNaN {
				if !ok {
					return fmt.Errorf("lane %d: not a %s NaN", i, s)
				}
				continue
			}
		}
		n, err := specParseNum(s, bits)
		if err != nil {
			return fmt.Errorf("bad expected lane %q: %v", s, err)
		}
		if lane != n {
			return fmt.Errorf("lane %d (%s) is %d, want %d", i, w.LaneType, lane, n)
		}
	}
	return nil
}

// specMatchRef matches a reference result. The result's static type is
// not compared (functions return their declared type); patterns check
// nullness and the dynamic kind:
//
//	refnull, nullref, nullfuncref, nullexternref, nullexnref: null
//	any type with value "null": null
//	funcref (no value, or any value): a *Func
//	externref "N", anyref "N": host value N (ref.extern N, ref.host N)
//	externref (no value): any non-null reference
//	anyref (no value): non-null, not a function or an exception
//	eqref: *Struct, *Array or I31; structref: *Struct; arrayref: *Array;
//	i31ref: I31; exnref (no value): an *Exception
func specMatchRef(g Value, w specVal, t ValType) error {
	s, hasVal := w.str()
	switch {
	case w.Type == "refnull", (t == NullRef || t == NullFuncRef || t == NullExternRef || t == NullExnRef) && !hasVal,
		hasVal && s == "null":
		if g.Ref != nil {
			return errors.New("non-null, want null")
		}
		return nil
	}
	if g.Ref == nil {
		return errors.New("null, want non-null " + w.Type)
	}
	if hasVal && (t == ExternRef || t == AnyRef) {
		n, err := strconv.ParseUint(s, 10, 32)
		if err != nil {
			return fmt.Errorf("bad expected %s %q", w.Type, s)
		}
		if e, ok := g.Ref.(specExtern); !ok || e != specExtern(n) {
			return fmt.Errorf("got %s, want host %d", specFmtRef(g.Ref), n)
		}
		return nil
	}
	ok := false
	switch t {
	case FuncRef:
		_, ok = g.Ref.(*Func)
	case ExternRef:
		ok = true
	case AnyRef:
		switch g.Ref.(type) {
		case *Func, *Exception:
		default:
			ok = true
		}
	case EqRef:
		switch g.Ref.(type) {
		case *Struct, *Array, I31:
			ok = true
		}
	case StructRef:
		_, ok = g.Ref.(*Struct)
	case ArrayRef:
		_, ok = g.Ref.(*Array)
	case I31Ref:
		_, ok = g.Ref.(I31)
	case ExnRef:
		_, ok = g.Ref.(*Exception)
	}
	if !ok {
		return fmt.Errorf("got %s, want %s", specFmtRef(g.Ref), w.Type)
	}
	return nil
}

// specHostModule builds the standard "spectest" module of the reference
// interpreter's script runner.
func specHostModule(s *Store) map[string]Extern {
	nop := func([]Value) ([]Value, error) { return nil, nil }
	fn := func(params ...ValType) Extern { return s.NewHostFunc(&FuncType{Params: params}, nop) }
	glob := func(v Value) Extern {
		g, err := s.NewGlobal(GlobalType{Type: v.Type}, v)
		if err != nil {
			panic(err)
		}
		return g
	}
	tab, err := s.NewTable(TableType{Elem: FuncRef, Limits: Limits{Min: 10, Max: 20, HasMax: true}}, Value{Type: FuncRef})
	if err != nil {
		panic(err)
	}
	tab64, err := s.NewTable(TableType{Elem: FuncRef, Limits: Limits{Min: 10, Max: 20, HasMax: true}, Is64: true}, Value{Type: FuncRef})
	if err != nil {
		panic(err)
	}
	mem, err := s.NewMemory(MemoryType{Limits: Limits{Min: 1, Max: 2, HasMax: true}})
	if err != nil {
		panic(err)
	}
	return map[string]Extern{
		"print":         fn(),
		"print_i32":     fn(I32),
		"print_i64":     fn(I64),
		"print_f32":     fn(F32),
		"print_f64":     fn(F64),
		"print_i32_f32": fn(I32, F32),
		"print_f64_f64": fn(F64, F64),
		"global_i32":    glob(ValueI32(666)),
		"global_i64":    glob(ValueI64(666)),
		"global_f32":    glob(ValueF32(666.6)),
		"global_f64":    glob(ValueF64(666.6)),
		"table":         tab,
		"table64":       tab64,
		"memory":        mem,
	}
}
