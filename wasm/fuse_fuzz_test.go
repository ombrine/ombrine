package wasm

// Differential test of the translator's superinstructions and classified
// shuffles against the plain IR (Module.plainIR):
//
//   FuzzFuse:     the fuzzer's bytes drive gen_fuse_test.go's generator
//                 (shapes the translator fuses), or gen_test.go's general
//                 generator (first byte % 8 == 7), or are a module binary
//                 themselves (they start with "\x00asm").
//   TestFuseDiff: a few thousand generated modules plus hand-written seeds
//                 of each shape class, deterministic.
//
// Each module is compiled twice; the second copy sets plainIR before any
// function is translated. Both are instantiated in their own Store with
// identical stub imports and every exported function is called with
// identical arguments. After each call the results (exact bits, NaN
// payloads included: both paths are ours), the error (trap code, exception
// payload), every memory's bytes and size, and every global must match.
// A call cut off by the Poll budget or by a stack limit (frame sizes may
// differ between the two IRs) ends the comparison of that module.
//
// Campaigns: go test -run '^$' -fuzz FuzzFuse -fuzztime 30m -parallel 4 ./wasm

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"sort"
	"strings"
	"testing"
)

const fuseMaxPolls = 48 // Poll calls per export call (x1024 back-edges/calls)

type fuseCase struct {
	bin    []byte
	args   func(fi, k int, ft *FuncType) []Value
	fuel   int32 // >= 0: reset an exported "fuel" global before each call
	rounds int   // calls per export
}

type fuseStats struct {
	modules, calls, traps, cut int
	fusedMods                  int            // modules whose two IRs differ
	fused                      map[string]int // opcodes only in the fused IR (count of modules)
	codes                      map[string]int // traps by message
}

func (st *fuseStats) String() string {
	var names []string
	for k := range st.fused {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	fmt.Fprintf(&b, "%d modules, %d calls compared, %d traps, %d cut off, %d with fused IR",
		st.modules, st.calls, st.traps, st.cut, st.fusedMods)
	for _, n := range names {
		fmt.Fprintf(&b, " %s:%d", n, st.fused[n])
	}
	fmt.Fprintf(&b, "; traps: %v", st.codes)
	return b.String()
}

type fuseSide struct {
	m      *Module
	s      *Store
	inst   *Instance
	polls  int
	budget int
}

func fuseNewSide(m *Module, pollInterval int) *fuseSide {
	sd := &fuseSide{m: m, budget: fuseMaxPolls * 1024 / pollInterval}
	cfg := Config{MaxMemoryPages: 16, MaxStoreMemory: 64 << 20, PollInterval: pollInterval, MaxCallDepth: 4000}
	cfg.Poll = func() error {
		sd.polls++
		if sd.polls > sd.budget {
			return errFzBudget
		}
		return nil
	}
	sd.s = NewStore(cfg)
	return sd
}

// fuseCut reports outcomes that end the comparison (budget, stack).
func fuseCut(err error) bool {
	return errors.Is(err, errFzBudget) || errors.Is(err, ErrStackOverflow)
}

func fuseRefKey(r any) string {
	switch v := r.(type) {
	case nil:
		return "null"
	case fzExtern:
		return fmt.Sprintf("extern %d", uint32(v))
	case I31:
		return fmt.Sprintf("i31 %d", uint32(v))
	}
	return fmt.Sprintf("%T", r)
}

func fuseValKey(v Value) string {
	if v.Type.IsRef() {
		return fmt.Sprintf("%v:%s", v.Type, fuseRefKey(v.Ref))
	}
	return fmt.Sprintf("%v:%#x:%#x", v.Type, v.Bits, v.Hi)
}

// fuseNaNLoose (WASM_FUSE_NAN=loose) accepts results, globals and memory
// words that differ only in NaN payloads (f32 or f64 NaN on both sides;
// for memory, any 4- or 8-byte window covering the byte). The default
// compares exact bits.
var fuseNaNLoose = os.Getenv("WASM_FUSE_NAN") == "loose"

func fuseNaN32(x uint32) bool { return x&0x7f800000 == 0x7f800000 && x&0x7fffff != 0 }
func fuseNaN64(x uint64) bool {
	return x&0x7ff0000000000000 == 0x7ff0000000000000 && x&0xfffffffffffff != 0
}

// fuseNaN64Same: equal, both f64 NaNs, or each 32-bit half equal or both
// f32 NaNs.
func fuseNaN64Same(x, y uint64) bool {
	if x == y || fuseNaN64(x) && fuseNaN64(y) {
		return true
	}
	for sh := 0; sh < 64; sh += 32 {
		a, b := uint32(x>>sh), uint32(y>>sh)
		if a != b && !(fuseNaN32(a) && fuseNaN32(b)) {
			return false
		}
	}
	return true
}

func fuseNaNSame(a, b Value) bool {
	if !fuseNaNLoose || a.Type != b.Type {
		return false
	}
	switch a.Type {
	case F32, F64, V128:
		return fuseNaN64Same(a.Bits, b.Bits) && fuseNaN64Same(a.Hi, b.Hi)
	}
	return false
}

// fuseNaNByte reports whether byte j differs inside a 4- or 8-byte window
// holding a NaN in both memories.
func fuseNaNByte(ma, mb []byte, j int) bool {
	for _, w := range []int{4, 8} {
		for o := max(0, j-w+1); o <= j && o+w <= len(ma); o++ {
			if w == 4 && fuseNaN32(binary.LittleEndian.Uint32(ma[o:])) && fuseNaN32(binary.LittleEndian.Uint32(mb[o:])) {
				return true
			}
			if w == 8 && fuseNaN64(binary.LittleEndian.Uint64(ma[o:])) && fuseNaN64(binary.LittleEndian.Uint64(mb[o:])) {
				return true
			}
		}
	}
	return false
}

func fuseErrKey(err error) string {
	if err == nil {
		return "ok"
	}
	var tr *Trap
	if errors.As(err, &tr) {
		return fmt.Sprintf("trap %d (%s)", tr.Code, tr.Msg)
	}
	var exc *Exception
	if errors.As(err, &exc) {
		var b strings.Builder
		b.WriteString("exception")
		for _, v := range exc.Payload() {
			b.WriteString(" " + fuseValKey(v))
		}
		return b.String()
	}
	return err.Error()
}

// fuseCompareState fails tb if the instances' memories or globals differ.
func fuseCompareState(tb testing.TB, a, b *Instance, ctx string, bin []byte) {
	if len(a.mems) != len(b.mems) || len(a.globals) != len(b.globals) {
		tb.Fatalf("%s: instances differ in shape", ctx)
	}
	for i := range a.mems {
		ma, mb := a.mems[i].Bytes(), b.mems[i].Bytes()
		if len(ma) != len(mb) {
			fuseFail(tb, bin, "%s: memory %d has %d bytes fused, %d plain", ctx, i, len(ma), len(mb))
		}
		if !bytes.Equal(ma, mb) {
			for j := range ma {
				if ma[j] != mb[j] && !(fuseNaNLoose && fuseNaNByte(ma, mb, j)) {
					s, e := j&^7, min(j&^7+16, len(ma))
					fuseFail(tb, bin, "%s: memory %d differs at %#x: fused % x, plain % x (from %#x)", ctx, i, j, ma[s:e], mb[s:e], s)
				}
			}
		}
	}
	for i := range a.globals {
		va, vb := a.globals[i].Get(), b.globals[i].Get()
		if ka, kb := fuseValKey(va), fuseValKey(vb); ka != kb && !fuseNaNSame(va, vb) {
			fuseFail(tb, bin, "%s: global %d is %s fused, %s plain", ctx, i, ka, kb)
		}
	}
}

func fuseFail(tb testing.TB, bin []byte, format string, args ...any) {
	tb.Helper()
	tb.Fatalf(format+"\nmodule (%d bytes): %x", append(args, len(bin), bin)...)
}

// fuseOps returns the IR opcodes of m's translated functions.
func fuseOps(m *Module) map[uint16]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	ops := map[uint16]bool{}
	for _, cf := range m.compiled {
		if cf == nil {
			continue
		}
		for _, in := range cf.code {
			ops[in.op] = true
		}
	}
	return ops
}

func fuseOpName(op uint16) string {
	if int(op) < len(opNames) && opNames[op] != "" {
		return opNames[op]
	}
	return fmt.Sprintf("op%d", op)
}

// fuseDiff runs c's module on the fused and the plain IR and compares.
// It returns false if the module does not compile.
func fuseDiff(tb testing.TB, c fuseCase, st *fuseStats) bool {
	ma, err := CompileFeatures(c.bin, fzFeatures)
	if err != nil {
		return false
	}
	mb, err := CompileFeatures(c.bin, fzFeatures)
	if err != nil {
		tb.Fatalf("second Compile failed: %v", err)
	}
	mb.plainIR = true
	st.modules++
	k := crc32.ChecksumIEEE(c.bin)
	pi := []int{1024, 1024, 1, 3, 17}[k%5]
	a, b := fuseNewSide(ma, pi), fuseNewSide(mb, pi)
	defer func() {
		oa, ob := fuseOps(ma), fuseOps(mb)
		diff := false
		for op := range oa {
			if !ob[op] {
				diff = true
				if st.fused == nil {
					st.fused = map[string]int{}
				}
				st.fused[fuseOpName(op)]++
			}
		}
		if diff {
			st.fusedMods++
		}
	}()
	impA, okA := fzImports(a.s, ma)
	impB, okB := fzImports(b.s, mb)
	if !okA || !okB {
		return true
	}
	var errA, errB error
	a.inst, errA = a.s.Instantiate(ma, impA)
	b.inst, errB = b.s.Instantiate(mb, impB)
	if fuseCut(errA) || fuseCut(errB) {
		st.cut++
		return true
	}
	if ka, kb := fuseErrKey(errA), fuseErrKey(errB); ka != kb {
		fuseFail(tb, c.bin, "Instantiate: fused %s, plain %s", ka, kb)
	}
	if errA != nil {
		return true
	}
	fuseCompareState(tb, a.inst, b.inst, "after instantiation", c.bin)
	var fuelA, fuelB *Global
	if c.fuel >= 0 {
		fuelA, _ = a.inst.Export("fuel").(*Global)
		fuelB, _ = b.inst.Export("fuel").(*Global)
	}
	exA, exB := a.inst.Exports(), b.inst.Exports()
	fi := 0
	for i, e := range exA {
		fa, ok := e.Extern.(*Func)
		if !ok {
			continue
		}
		fb := exB[i].Extern.(*Func)
		ft := fa.Type()
		skip := false
		for _, pt := range ft.Params {
			skip = skip || (pt.IsRef() && !pt.Nullable())
		}
		fi++
		if skip {
			continue
		}
		for round := 0; round < c.rounds; round++ {
			args := c.args(fi-1, round, ft)
			if fuelA != nil && fuelB != nil {
				fuelA.Set(ValueI32(c.fuel))
				fuelB.Set(ValueI32(c.fuel))
			}
			a.polls, b.polls = 0, 0
			va, errA := fa.Call(args...)
			vb, errB := fb.Call(args...)
			if fuseCut(errA) || fuseCut(errB) {
				st.cut++
				return true
			}
			ctx := fmt.Sprintf("call %q%v", e.Name, args)
			if ka, kb := fuseErrKey(errA), fuseErrKey(errB); ka != kb {
				fuseFail(tb, c.bin, "%s: fused %s, plain %s", ctx, ka, kb)
			}
			if IsTrap(errA) {
				st.traps++
				if st.codes == nil {
					st.codes = map[string]int{}
				}
				var tr *Trap
				errors.As(errA, &tr)
				st.codes[tr.Msg]++
			}
			if len(va) != len(vb) {
				fuseFail(tb, c.bin, "%s: %d results fused, %d plain", ctx, len(va), len(vb))
			}
			for j := range va {
				if ka, kb := fuseValKey(va[j]), fuseValKey(vb[j]); ka != kb && !fuseNaNSame(va[j], vb[j]) {
					fuseFail(tb, c.bin, "%s: result %d is %s fused, %s plain", ctx, j, ka, kb)
				}
			}
			fuseCompareState(tb, a.inst, b.inst, ctx, c.bin)
			st.calls++
		}
	}
	return true
}

// fuseSeedI32 are the i32 arguments for modules without their own pools:
// small values, addresses near the end of 1-3 pages, wrap-around values.
var fuseSeedI32 = []uint32{0, 4, 65532, 65535, 0xfffffffc, 100, 65528, 7, 131068, 1, 0x80000000, 196600, 3, 0xffffffff}

func fuseSeedArgs(fi, k int, ft *FuncType) []Value {
	out := make([]Value, len(ft.Params))
	for p, t := range ft.Params {
		j := (fi*5 + k*3 + p*7) % len(fuseSeedI32)
		switch t {
		case I32:
			out[p] = ValueI32(int32(fuseSeedI32[j]))
		case I64:
			out[p] = ValueI64(int64(uint64(fuseSeedI32[j])*0x9e3779b97f4a7c15 + uint64(j)))
		default:
			out[p] = fzArg(fi+k, p, t)
		}
	}
	return out
}

// fuseCaseOf turns a fuzz input (or a seed) into a case.
func fuseCaseOf(data []byte) fuseCase {
	if len(data) >= 4 && string(data[:4]) == "\x00asm" {
		return fuseCase{bin: data, args: fuseSeedArgs, fuel: -1, rounds: 2}
	}
	if len(data) > 1 && data[0]%8 == 7 {
		cfg := fzGenConfig(uint64(data[1]))
		cfg.Threads = false
		bin := genGenerate(&genBytes{b: data[2:]}, cfg)
		return fuseCase{bin: bin, args: fuseSeedArgs, fuel: cfg.Fuel, rounds: 2}
	}
	var src genBytes
	if len(data) > 0 {
		src.b = data[1:]
	}
	bin, g := fuGenerate(&src)
	return fuseCase{bin: bin, args: g.args, fuel: -1, rounds: 3}
}

func FuzzFuse(f *testing.F) {
	for _, s := range fuseSeeds() {
		f.Add(s)
	}
	for i := 0; i < 24; i++ {
		p := &genPRNG{s: uint64(i) * 0x51ed}
		b := make([]byte, 200+40*i)
		for j := range b {
			b[j] = byte(p.u64())
		}
		if i%8 == 7 {
			b[0] = 7
		} else if b[0]%8 == 7 {
			b[0]++
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<16 {
			return
		}
		defer fzHook(t)()
		c := fuseCaseOf(data)
		var st fuseStats
		if !fuseDiff(t, c, &st) && !(len(data) >= 4 && string(data[:4]) == "\x00asm") {
			_, err := CompileFeatures(c.bin, fzFeatures)
			t.Fatalf("generated module does not validate: %v\n%x", err, c.bin)
		}
	})
}

// TestFuseDiff runs the differential on hand-written seeds and generated
// modules (the fuse generator, and some of the general generator's).
func TestFuseDiff(t *testing.T) {
	defer fzHook(t)()
	var st fuseStats
	for i, s := range fuseSeeds() {
		if !fuseDiff(t, fuseCaseOf(s), &st) {
			_, err := CompileFeatures(s, fzFeatures)
			t.Fatalf("seed %d does not validate: %v", i, err)
		}
	}
	n := 3000
	if testing.Short() {
		n = 300
	}
	for seed := 0; seed < n; seed++ {
		var c fuseCase
		if seed%10 == 9 {
			cfg := fzGenConfig(uint64(seed))
			cfg.Threads = false
			bin := genGenerate(&genPRNG{s: uint64(seed) ^ 0xf05e}, cfg)
			c = fuseCase{bin: bin, args: fuseSeedArgs, fuel: cfg.Fuel, rounds: 2}
		} else {
			bin, g := fuGenerate(&genPRNG{s: uint64(seed) * 0x9e37})
			c = fuseCase{bin: bin, args: g.args, fuel: -1, rounds: 3}
		}
		if !fuseDiff(t, c, &st) {
			_, err := CompileFeatures(c.bin, fzFeatures)
			t.Fatalf("seed %d: generated module does not validate: %v\n%x", seed, err, c.bin)
		}
	}
	t.Log(st.String())
}

// ---- hand-written seeds ----

// fuAsm assembles a function body.
type fuAsm struct{ b []byte }

func (a *fuAsm) o(b ...byte) *fuAsm                    { a.b = append(a.b, b...); return a }
func (a *fuAsm) get(l uint32) *fuAsm                   { return a.o(0x20).u(l) }
func (a *fuAsm) set(l uint32) *fuAsm                   { return a.o(0x21).u(l) }
func (a *fuAsm) tee(l uint32) *fuAsm                   { return a.o(0x22).u(l) }
func (a *fuAsm) u(v uint32) *fuAsm                     { a.b = genU32(a.b, v); return a }
func (a *fuAsm) c32(v uint32) *fuAsm                   { a.o(0x41); a.b = genS32(a.b, int32(v)); return a }
func (a *fuAsm) c64(v uint64) *fuAsm                   { a.o(0x42); a.b = genS64(a.b, int64(v)); return a }
func (a *fuAsm) mem(op byte, align, off uint32) *fuAsm { return a.o(op).u(align).u(off) }
func (a *fuAsm) v(code uint32) *fuAsm                  { return a.o(0xfd).u(code) }
func (a *fuAsm) vmem(code, align, off uint32) *fuAsm   { return a.v(code).u(align).u(off) }
func (a *fuAsm) shuf(s [16]byte) *fuAsm                { return a.v(0x0d).o(s[:]...) }
func (a *fuAsm) vconst(b []byte) *fuAsm                { return a.v(0x0c).o(b...) }

type fuSeedFunc struct {
	params, results, locals []byte
	body                    *fuAsm
}

// fuSeedModule builds a module with the given functions (exported f0..),
// an exported memory of pages pages (max pages+2) whose first KiB and last
// 64 bytes hold pseudo-random data, and two exported mutable globals
// (i32, i64).
func fuSeedModule(pages uint32, fns ...fuSeedFunc) []byte {
	g := &fuGen{r: &genPRNG{s: 0x5eed}, pages: pages, maxPages: pages + 2, hasMax: true}
	out := []byte{0, 'a', 's', 'm', 1, 0, 0, 0}
	var b []byte
	b = genU32(b, uint32(len(fns)))
	for _, fn := range fns {
		b = append(b, 0x60)
		b = genU32(b, uint32(len(fn.params)))
		b = append(b, fn.params...)
		b = genU32(b, uint32(len(fn.results)))
		b = append(b, fn.results...)
	}
	out = genSection(out, 1, b)
	b = genU32(nil, uint32(len(fns)))
	for i := range fns {
		b = genU32(b, uint32(i))
	}
	out = genSection(out, 3, b)
	out = genSection(out, 5, genLimits([]byte{1}, g.pages, g.maxPages, true))
	b = []byte{2, genI32, 1, 0x41, 5, 0x0b, genI64, 1, 0x42, 7, 0x0b}
	out = genSection(out, 6, b)
	b = genU32(nil, uint32(len(fns)+3))
	for i := range fns {
		b = genName(b, fmt.Sprintf("f%d", i))
		b = append(b, 0)
		b = genU32(b, uint32(i))
	}
	b = append(genName(b, "mem"), 2, 0)
	b = append(genName(b, "g0"), 3, 0)
	b = append(genName(b, "g1"), 3, 1)
	out = genSection(out, 7, b)
	b = genU32(nil, uint32(len(fns)))
	for _, fn := range fns {
		var body []byte
		body = genU32(body, uint32(len(fn.locals)))
		for _, t := range fn.locals {
			body = append(body, 1, t)
		}
		body = append(body, fn.body.b...)
		body = append(body, 0x0b)
		b = genU32(b, uint32(len(body)))
		b = append(b, body...)
	}
	out = genSection(out, 10, b)
	b = genU32(nil, 2)
	b = append(b, 0, 0x41, 0, 0x0b)
	b = genU32(b, 1024)
	for i := 0; i < 1024; i++ {
		b = append(b, byte(g.r.u64()))
	}
	b = append(b, 0, 0x41)
	b = genS32(b, int32(g.memBytes()-64))
	b = append(b, 0x0b)
	b = genU32(b, 64)
	for i := 0; i < 64; i++ {
		b = append(b, byte(g.r.u64()))
	}
	return genSection(out, 11, b)
}

// fuseSeeds returns hand-written modules, one or more per shape class.
func fuseSeeds() [][]byte {
	I, L, V := genI32, genI64, genV128
	var seeds [][]byte

	// AES-style rounds: x = T0[(x>>24)&0xff] ^ T1[(x>>16)&0xff] ^ ... over
	// a 1 KiB table at base, 16 rounds, base and x from the arguments.
	// params: x 0, base 1; locals: i 2, y 3.
	aes := &fuAsm{}
	aes.c32(16).set(2).o(0x03, 0x40)
	for k, sh := range []uint32{24, 16, 8, 0} {
		aes.get(1).get(0).c32(sh).o(0x76).c32(0xff).o(0x71).c32(2).o(0x74).o(0x6a).mem(0x28, 2, uint32(k)*4)
		if k > 0 {
			aes.o(0x73)
		}
	}
	aes.get(0).o(0x73).tee(3).set(0)
	// The same lookup with the index added first, and i32.mul for the scale.
	aes.get(3).c32(8).o(0x76).c32(0xff).o(0x71).c32(4).o(0x6c).get(1).o(0x6a).mem(0x2d, 0, 3)
	aes.get(0).o(0x6a).set(0)
	aes.get(2).c32(1).o(0x6b).tee(2).o(0x0d, 0, 0x0b)
	aes.get(0)
	aesF := fuSeedFunc{params: []byte{I, I}, results: []byte{I}, locals: []byte{I, I}, body: aes}
	seeds = append(seeds, fuSeedModule(1, aesF))

	// GHASH-style 4-bit table multiply on i64 halves.
	// params: zl 0, zh 1, base 2; locals: i 3, idx 4.
	gh := &fuAsm{}
	gh.c32(32).set(3).o(0x03, 0x40)
	gh.get(0).o(0xa7).c32(0xf).o(0x71).c32(4).o(0x74).tee(4)
	gh.get(2).o(0x6a).mem(0x29, 3, 0).get(0).c64(4).o(0x88).o(0x85)
	gh.get(1).c64(60).o(0x86).o(0x85).set(0)
	gh.get(2).get(4).o(0x6a).mem(0x29, 3, 8).get(1).c64(4).o(0x88).o(0x85).set(1)
	gh.get(3).c32(1).o(0x6b).tee(3).c32(0).o(0x4a).o(0x0d, 0, 0x0b)
	gh.get(0).get(1).o(0x85)
	ghF := fuSeedFunc{params: []byte{L, L, I}, results: []byte{L}, locals: []byte{I, I}, body: gh}
	seeds = append(seeds, fuSeedModule(1, ghF))

	// Accesses near the end of memory: base+offset crossing the end, i32
	// wrap-around of base+index, every width.
	// params: p 0, q 1.
	for pages := uint32(1); pages <= 3; pages++ {
		end := pages * PageSize
		ne := &fuAsm{}
		for _, op := range []struct {
			code byte
			size uint32
		}{{0x28, 4}, {0x29, 8}, {0x2c, 1}, {0x2d, 1}, {0x2e, 2}, {0x2f, 2}, {0x30, 1}, {0x33, 2}, {0x34, 4}, {0x35, 4}} {
			ne.get(0).mem(op.code, 0, 0).o(0x1a)
			ne.get(0).c32(op.size).o(0x6a).mem(op.code, 0, end-2*op.size).o(0x1a)
			ne.get(0).get(1).o(0x6a).mem(op.code, 0, 0).o(0x1a)
		}
		ne.get(0).get(1).c32(2).o(0x74).o(0x6a).get(0).o(0x36, 2, 0)
		ne.get(1).get(0).o(0x6a).get(1).o(0xad).mem(0x37, 0, 0x7fffffff)
		ne.get(0).c32(0xfffffffc).o(0x6a).mem(0x28, 2, 4)
		nef := fuSeedFunc{params: []byte{I, I}, results: []byte{I}, body: ne}
		// v128 at the end.
		nv := &fuAsm{}
		nv.get(0).get(0).vmem(0, 4, end-16).vmem(0x0b, 0, end-17)
		nv.get(0).vmem(9, 2, end-4).get(0).vmem(0, 0, 0).v(0x51)
		nvf := fuSeedFunc{params: []byte{I}, results: []byte{V}, body: nv}
		seeds = append(seeds, fuSeedModule(pages, nef, nvf))
	}

	// Compare-and-branch: loops with every compare form, if and select on
	// compares against constants.
	// params: n 0, x 1; locals: i 2, acc 3.
	cb := &fuAsm{}
	cb.c32(0).set(2).o(0x03, 0x40)
	cb.get(3).get(2).get(1).o(0x6c).o(0x6a).set(3)
	cb.get(2).c32(5).o(0x48).o(0x04, 0x40).get(3).c32(1).o(0x6a).set(3).o(0x05).get(3).c32(3).o(0x73).set(3).o(0x0b)
	cb.get(2).c32(1).o(0x6a).tee(2).c32(20).o(0x49).o(0x0d, 0, 0x0b)
	cb.o(0x02, 0x40, 0x03, 0x40).get(2).o(0x45).o(0x0d, 1)
	cb.get(2).c32(1).o(0x6b).set(2).get(3).get(2).o(0x46).o(0x0d, 1).o(0x0c, 0, 0x0b, 0x0b)
	cb.get(3).get(1).get(0).c32(100).o(0x4e).o(0x1b)
	cb.get(1).c32(0xffffffff).o(0x46).get(0).o(0x45).o(0x72).o(0x6a)
	cbF := fuSeedFunc{params: []byte{I, I}, results: []byte{I}, locals: []byte{I, I}, body: cb}
	seeds = append(seeds, fuSeedModule(1, cbF))

	// Local moves: copies, tee chains, a local set in the expression that
	// reads it.
	// params: a 0, b 1; locals 2..5.
	lm := &fuAsm{}
	lm.get(0).set(2).get(2).tee(3).set(4).get(1).set(5)
	lm.get(2).get(3).tee(2).o(0x6a).set(3)
	lm.get(4).get(4).c32(3).o(0x6a).tee(4).o(0x6c).set(5)
	lm.get(5).set(0).get(0).set(1).get(1).set(5)
	lm.get(2).get(3).o(0x73).get(4).get(5).o(0x6b).o(0x6a)
	lmF := fuSeedFunc{params: []byte{I, I}, results: []byte{I}, locals: []byte{I, I, I, I}, body: lm}
	seeds = append(seeds, fuSeedModule(1, lmF))

	// Shuffles: one function per pattern class over v128 params a, b
	// (and a with itself).
	var shufFns []fuSeedFunc
	r := &genPRNG{s: 77}
	for k := 0; k < 14; k++ {
		sh := &fuAsm{}
		for j := 0; j < 3; j++ {
			s := fuShuffle(r)
			sh.get(0).get(uint32(j % 2)).shuf(s)
			if j > 0 {
				sh.v(0x51) // xor with the previous
			}
		}
		shufFns = append(shufFns, fuSeedFunc{params: []byte{V, V}, results: []byte{V}, body: sh})
	}
	seeds = append(seeds, fuSeedModule(1, shufFns...))
	// Fixed classic patterns, each its own function.
	var classic []fuSeedFunc
	pats := [][16]byte{
		{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
		{16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31},
		{4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19},
		{0, 1, 2, 3, 20, 21, 22, 23, 8, 9, 10, 11, 28, 29, 30, 31},
		{0, 1, 2, 3, 8, 9, 10, 11, 0, 1, 2, 3, 8, 9, 10, 11},
		{0, 16, 1, 17, 2, 18, 3, 19, 4, 20, 5, 21, 6, 22, 7, 23},
		{8, 24, 9, 25, 10, 26, 11, 27, 12, 28, 13, 29, 14, 30, 15, 31},
		{15, 14, 13, 12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1, 0},
		{3, 2, 1, 0, 7, 6, 5, 4, 11, 10, 9, 8, 15, 14, 13, 12},
		{5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5},
		{8, 9, 10, 11, 12, 13, 14, 15, 0, 1, 2, 3, 4, 5, 6, 7},
		{0, 1, 16, 17, 2, 3, 18, 19, 4, 5, 20, 21, 6, 7, 22, 23},
		{12, 13, 14, 15, 12, 13, 14, 15, 12, 13, 14, 15, 12, 13, 14, 15},
		{31, 30, 29, 28, 27, 26, 25, 24, 23, 22, 21, 20, 19, 18, 17, 16},
	}
	for i, p := range pats {
		sh := &fuAsm{}
		sh.get(0)
		if i%3 == 2 {
			sh.get(0)
		} else {
			sh.get(1)
		}
		sh.shuf(p)
		classic = append(classic, fuSeedFunc{params: []byte{V, V}, results: []byte{V}, body: sh})
	}
	seeds = append(seeds, fuSeedModule(1, classic...))

	// Dot products with extreme values, mixed with scalar code.
	// params: a 0 (v128), p 1 (i32); locals: v 2, s 3.
	dt := &fuAsm{}
	ext := make([]byte, 16)
	for i := 0; i < 8; i++ {
		ext[2*i], ext[2*i+1] = []byte{0x00, 0xff, 0x01, 0xff}[i%4], []byte{0x80, 0x7f, 0x80, 0xff}[i%4]
	}
	dt.vconst(ext).vconst(ext).v(0xba).get(0).v(0xba).set(2)
	dt.get(2).v(0x1b).o(0).get(1).o(0x6a).set(3)
	dt.get(1).c32(0x7fff).o(0x71)
	dt.get(3).c32(0xff).o(0x71).c32(2).o(0x74).vmem(0, 0, 0).get(2).v(0xae).get(3).v(0x11).v(0xb5)
	dt.vmem(0x0b, 0, 0)
	dt.get(2).get(0).v(0xe4).get(0).v(0xe6)
	dtF := fuSeedFunc{params: []byte{V, I}, results: []byte{V}, locals: []byte{V, I}, body: dt}
	seeds = append(seeds, fuSeedModule(1, dtF))

	// memory.grow between accesses at the old and the new end.
	// params: p 0; locals: old 1.
	mg := &fuAsm{}
	mg.c32(PageSize-4).mem(0x28, 2, 0).o(0x1a)
	mg.c32(1).o(0x40, 0).set(1)
	mg.get(1).c32(16).o(0x74).get(0).o(0x6a).mem(0x28, 2, 0).o(0x1a)
	mg.c32(2*PageSize-1).get(0).o(0x3a, 0, 0)
	mg.get(0).c32(2*PageSize-8).o(0x6a).mem(0x29, 3, 0).o(0x1a)
	mg.c32(0xffffffff).o(0x40, 0).o(0x1a).o(0x3f, 0)
	mgF := fuSeedFunc{params: []byte{I}, results: []byte{I}, locals: []byte{I}, body: mg}
	seeds = append(seeds, fuSeedModule(1, mgF))
	return seeds
}
