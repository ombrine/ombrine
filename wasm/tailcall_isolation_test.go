package wasm

// Regression tests for cross-instance frame switches (security re-audit
// finding WASM-1, 2026-12-24): a return_call, return_call_indirect or
// return_call_ref to a function of another instance, a return into the
// caller's instance, a host call that re-enters, and an exception caught
// in another instance must all leave the running code on its own
// instance's memory. Before the fix, a tail call switched the byte view
// but kept the caller's shared-memory handle, so the callee's next
// slow-path instruction swapped the caller's memory back in.
//
// Instance B (the callee) has one page holding 222 at address 0; A (the
// caller) has two pages holding 111. The different sizes make a stale
// shared-memory handle visible: the slow path's growth check sees a
// length mismatch and refreshes. A zero-length memory.fill forces B's
// code through the slow path before its load.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"testing"
)

func tciLEB(n int) []byte {
	var b []byte
	for {
		x := byte(n & 127)
		n >>= 7
		if n == 0 {
			return append(b, x)
		}
		b = append(b, x|128)
	}
}

func tciVec(items ...[]byte) []byte {
	b := tciLEB(len(items))
	for _, it := range items {
		b = append(b, it...)
	}
	return b
}

func tciName(s string) []byte { return append(tciLEB(len(s)), s...) }

func tciCat(parts ...[]byte) []byte {
	var b []byte
	for _, p := range parts {
		b = append(b, p...)
	}
	return b
}

// tciMod is a module under construction: each field holds the entries
// of one section, already encoded.
type tciMod struct {
	types, imports, funcs, tables, mems, tags, exports, elems, codes, datas [][]byte
}

func (m *tciMod) bytes() []byte {
	b := []byte("\x00asm\x01\x00\x00\x00")
	for _, s := range []struct {
		id    byte
		items [][]byte
	}{{1, m.types}, {2, m.imports}, {3, m.funcs}, {4, m.tables}, {5, m.mems}, {13, m.tags},
		{7, m.exports}, {9, m.elems}, {10, m.codes}, {11, m.datas}} {
		if len(s.items) == 0 {
			continue
		}
		body := tciVec(s.items...)
		b = append(append(append(b, s.id), tciLEB(len(body))...), body...)
	}
	return b
}

// func adds a function of type 0 (() -> i32) with this body (no locals;
// the body includes its final end).
func (m *tciMod) fn(body ...byte) {
	m.funcs = append(m.funcs, []byte{0})
	b := append([]byte{0}, body...)
	m.codes = append(m.codes, append(tciLEB(len(b)), b...))
}

func tciMem(shared bool, pages byte) []byte {
	if shared {
		return []byte{3, pages, pages}
	}
	return []byte{1, pages, pages}
}

func tciWord(v byte) []byte { return []byte{0, 0x41, 0, 0x0b, 4, v, 0, 0, 0} } // active data: v at 0

var (
	tciTypeI32  = []byte{0x60, 0, 1, 0x7f} // () -> i32
	tciTypeVoid = []byte{0x60, 0, 0}       // () -> ()
	tciFill0    = []byte{0x41, 0, 0x41, 0, 0x41, 0, 0xfc, 0x0b, 0}
	tciLoad0    = []byte{0x41, 0, 0x28, 2, 0}
	tciOrShl16  = []byte{0x41, 16, 0x74, 0x72} // x y -> x | y<<16
)

// B's function bodies and their direct results.
var tciBodies = []struct {
	name string
	body []byte
	want uint32
	word uint32 // B's memory[0:4] afterwards
}{
	{"read", tciCat(tciFill0, tciLoad0, []byte{0x0b}), 222, 222},
	{"write", tciCat([]byte{0x41, 0, 0x41, 42, 0x41, 4, 0xfc, 0x0b, 0}, tciLoad0, []byte{0x0b}), 0x2a2a2a2a, 0x2a2a2a2a},
	{"size", []byte{0x3f, 0, 0x0b}, 1, 222},
	{"grow0", []byte{0x41, 0, 0x40, 0, 0x0b}, 1, 222},
}

type tciCalleeOpts struct {
	shared bool
	body   []byte
	host   bool // import "h" "h" (() -> i32) as function 0
	tag    bool // define and export tag "tag" (() -> ())
}

// tciCallee builds B: exports "f" (the body), its table "t" holding f,
// its memory "mem" (one page, 222 at 0) and optionally a tag.
func tciCallee(o tciCalleeOpts) []byte {
	m := &tciMod{types: [][]byte{tciTypeI32, tciTypeVoid}}
	f := 0
	if o.host {
		m.imports = append(m.imports, tciCat(tciName("h"), tciName("h"), []byte{0, 0}))
		f = 1
	}
	m.fn(o.body...)
	m.tables = [][]byte{{0x70, 0, 1}}
	m.mems = [][]byte{tciMem(o.shared, 1)}
	m.exports = [][]byte{
		tciCat(tciName("f"), []byte{0, byte(f)}),
		tciCat(tciName("t"), []byte{1, 0}),
		tciCat(tciName("mem"), []byte{2, 0}),
	}
	if o.tag {
		m.tags = [][]byte{{0, 1}}
		m.exports = append(m.exports, tciCat(tciName("tag"), []byte{4, 0}))
	}
	m.elems = [][]byte{{0, 0x41, 0, 0x0b, 1, byte(f)}}
	m.datas = [][]byte{tciWord(222)}
	return m.bytes()
}

// tciCaller builds A: imports "m" "f" (() -> i32) as function 0 and,
// with importTable, "m" "t" as table 0 (else its own table holds
// function 0). bodies become functions 1, 2, ...; function 1 is exported
// as "run". Memory: two pages, 111 at 0, exported as "mem".
func tciCaller(shared, importTable bool, bodies ...[]byte) []byte {
	m := &tciMod{types: [][]byte{tciTypeI32}}
	m.imports = [][]byte{tciCat(tciName("m"), tciName("f"), []byte{0, 0})}
	if importTable {
		m.imports = append(m.imports, tciCat(tciName("m"), tciName("t"), []byte{1, 0x70, 0, 1}))
		m.elems = [][]byte{{3, 0, 1, 0}} // declare function 0 for ref.func
	} else {
		m.tables = [][]byte{{0x70, 0, 1}}
		m.elems = [][]byte{{0, 0x41, 0, 0x0b, 1, 0}}
	}
	for _, b := range bodies {
		m.fn(b...)
	}
	m.mems = [][]byte{tciMem(shared, 2)}
	m.exports = [][]byte{tciCat(tciName("run"), []byte{0, 1}), tciCat(tciName("mem"), []byte{2, 0})}
	m.datas = [][]byte{tciWord(111)}
	return m.bytes()
}

func tciStore() *Store { return NewStore(Config{MaxMemoryPages: 2, MaxStoreMemory: 1 << 20}) }

func tciInstantiate(t *testing.T, s *Store, bin []byte, imports []Extern) *Instance {
	t.Helper()
	m, err := Compile(bin)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	i, err := s.Instantiate(m, imports)
	if err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	return i
}

func tciCall(t *testing.T, i *Instance, name string) uint32 {
	t.Helper()
	r, err := i.Export(name).(*Func).Call()
	var internal *ErrInternal
	if errors.As(err, &internal) {
		t.Fatalf("%s: internal error: %v", name, err)
	}
	if err != nil || len(r) != 1 {
		t.Fatalf("%s = %v, %v", name, r, err)
	}
	return uint32(r[0].Bits)
}

func tciWordOf(i *Instance) uint32 { return binary.LittleEndian.Uint32(i.Memory().Bytes()) }

var tciMemKinds = []struct {
	name    string
	aShared bool
	bShared bool
}{{"private-private", false, false}, {"shared-private", true, false}, {"private-shared", false, true}, {"shared-shared", true, true}}

// The three tail-call forms, as A's instruction sequence before end.
var tciTails = []struct {
	name        string
	seq         []byte
	importTable bool
}{
	{"return_call", []byte{0x12, 0}, false},
	{"return_call_indirect", []byte{0x41, 0, 0x13, 0, 0}, false},
	{"return_call_indirect_imported_table", []byte{0x41, 0, 0x13, 0, 0}, true},
	{"return_call_ref", []byte{0xd2, 0, 0x15, 0}, false},
}

func TestCrossInstanceTailCallMemory(t *testing.T) {
	for _, mk := range tciMemKinds {
		for _, tail := range tciTails {
			for _, bb := range tciBodies {
				for _, nested := range []bool{false, true} {
					name := fmt.Sprintf("%s/%s/%s", mk.name, tail.name, bb.name)
					if nested {
						name += "/nested"
					}
					t.Run(name, func(t *testing.T) {
						s := tciStore()
						b := tciInstantiate(t, s, tciCallee(tciCalleeOpts{shared: mk.bShared, body: bb.body}), nil)
						var bodies [][]byte
						want := bb.want
						if nested {
							// run calls mid (same instance), mid tail-calls B;
							// back in run, A's own memory must be in place.
							bodies = [][]byte{
								tciCat([]byte{0x10, 2}, tciFill0, tciLoad0, tciOrShl16, []byte{0x0b}),
								tciCat(tail.seq, []byte{0x0b}),
							}
							want |= 111 << 16
						} else {
							bodies = [][]byte{tciCat(tail.seq, []byte{0x0b})}
						}
						imports := []Extern{b.Export("f")}
						if tail.importTable {
							imports = append(imports, b.Export("t"))
						}
						a := tciInstantiate(t, s, tciCaller(mk.aShared, tail.importTable, bodies...), imports)
						for round := 0; round < 2; round++ {
							if got := tciCall(t, a, "run"); got != want {
								t.Errorf("round %d: A.run = %#x, want %#x", round, got, want)
							}
							if got := tciWordOf(a); got != 111 {
								t.Errorf("round %d: A memory[0:4] = %#x; B must not touch A's memory", round, got)
							}
							if got := tciWordOf(b); got != bb.word {
								t.Errorf("round %d: B memory[0:4] = %#x, want %#x", round, got, bb.word)
							}
						}
						if got := tciCall(t, b, "f"); got != bb.want {
							t.Errorf("B.f direct = %#x, want %#x", got, bb.want)
						}
					})
				}
			}
		}
	}
}

// B tail-calls a host function; the return then lands in A's frame.
func TestCrossInstanceHostTailCallReturn(t *testing.T) {
	for _, mk := range tciMemKinds {
		t.Run(mk.name, func(t *testing.T) {
			s := tciStore()
			host := s.NewHostFunc(&FuncType{Results: []ValType{I32}}, func([]Value) ([]Value, error) {
				return []Value{ValueI32(7)}, nil
			})
			b := tciInstantiate(t, s, tciCallee(tciCalleeOpts{shared: mk.bShared, host: true,
				body: []byte{0x12, 0, 0x0b}}), []Extern{host})
			a := tciInstantiate(t, s, tciCaller(mk.aShared, false,
				tciCat([]byte{0x10, 0}, tciFill0, tciLoad0, tciOrShl16, []byte{0x0b})), []Extern{b.Export("f")})
			if got, want := tciCall(t, a, "run"), uint32(7|111<<16); got != want {
				t.Errorf("A.run = %#x, want %#x", got, want)
			}
		})
	}
}

// A calls (and tail-calls) a host function that re-enters B.
func TestCrossInstanceHostReentry(t *testing.T) {
	for _, mk := range tciMemKinds {
		for _, tailcall := range []bool{false, true} {
			name := mk.name + "/call"
			if tailcall {
				name = mk.name + "/return_call"
			}
			t.Run(name, func(t *testing.T) {
				s := tciStore()
				b := tciInstantiate(t, s, tciCallee(tciCalleeOpts{shared: mk.bShared, body: tciBodies[0].body}), nil)
				bf := b.Export("f").(*Func)
				host := s.NewHostFunc(&FuncType{Results: []ValType{I32}}, func([]Value) ([]Value, error) {
					return bf.Call()
				})
				var bodies [][]byte
				if tailcall {
					bodies = [][]byte{
						tciCat([]byte{0x10, 2}, tciFill0, tciLoad0, tciOrShl16, []byte{0x0b}),
						{0x12, 0, 0x0b},
					}
				} else {
					bodies = [][]byte{tciCat([]byte{0x10, 0}, tciFill0, tciLoad0, tciOrShl16, []byte{0x0b})}
				}
				a := tciInstantiate(t, s, tciCaller(mk.aShared, false, bodies...), []Extern{host})
				if got, want := tciCall(t, a, "run"), uint32(222|111<<16); got != want {
					t.Errorf("A.run = %#x, want %#x", got, want)
				}
			})
		}
	}
}

// An exception thrown in B (by B's code, or by a host function B
// tail-calls) is caught in A, which then reads its own memory.
func TestCrossInstanceExceptionUnwind(t *testing.T) {
	// block; try_table (catch_all 0); call 0; drop; end; end; fill0; load0
	run := tciCat([]byte{0x02, 0x40, 0x1f, 0x40, 1, 2, 0, 0x10, 0, 0x1a, 0x0b, 0x0b}, tciFill0, tciLoad0, []byte{0x0b})
	for _, mk := range tciMemKinds {
		for _, viaHost := range []bool{false, true} {
			name := mk.name + "/throw"
			if viaHost {
				name = mk.name + "/host_tail_throw"
			}
			t.Run(name, func(t *testing.T) {
				s := tciStore()
				var b *Instance
				var imports []Extern
				opts := tciCalleeOpts{shared: mk.bShared, tag: true, body: tciCat(tciFill0, []byte{0x08, 0, 0x0b})}
				if viaHost {
					opts.host, opts.body = true, []byte{0x12, 0, 0x0b}
					imports = []Extern{s.NewHostFunc(&FuncType{Results: []ValType{I32}}, func([]Value) ([]Value, error) {
						exc, err := s.NewException(b.Export("tag").(*Tag), nil)
						if err != nil {
							return nil, err
						}
						return nil, exc
					})}
				}
				b = tciInstantiate(t, s, tciCallee(opts), imports)
				a := tciInstantiate(t, s, tciCaller(mk.aShared, false, run), []Extern{b.Export("f")})
				if got := tciCall(t, a, "run"); got != 111 {
					t.Errorf("A.run after catching B's exception = %#x, want A's 111", got)
				}
			})
		}
	}
}

// Growth of B's shared memory between calls must be seen by B through
// A's tail call, and must not change A's view.
func TestCrossInstanceTailCallSharedGrowth(t *testing.T) {
	s := NewStore(Config{MaxMemoryPages: 3, MaxStoreMemory: 1 << 20})
	bm := &tciMod{types: [][]byte{tciTypeI32}}
	bm.fn(0x3f, 0, 0x0b) // memory.size
	bm.mems = [][]byte{{3, 1, 3}}
	bm.exports = [][]byte{tciCat(tciName("f"), []byte{0, 0})}
	b := tciInstantiate(t, s, bm.bytes(), nil)
	a := tciInstantiate(t, s, tciCaller(true, false, []byte{0x12, 0, 0x0b}), []Extern{b.Export("f")})
	if got := tciCall(t, a, "run"); got != 1 {
		t.Fatalf("B memory.size via A = %d, want 1", got)
	}
	if _, ok := b.Memory().Grow(1); !ok {
		t.Fatal("grow B")
	}
	if got := tciCall(t, a, "run"); got != 2 {
		t.Errorf("B memory.size via A after growth = %d, want 2", got)
	}
	if got := a.Memory().Pages(); got != 2 {
		t.Errorf("A pages = %d, want 2", got)
	}
}

// One memory imported twice (multi-memory): growing it through index 1
// must update the running code's view of index 0, which is the same
// memory.
func TestAliasedMemoryGrowRefreshesView(t *testing.T) {
	s := tciStore()
	bm := &tciMod{types: [][]byte{tciTypeI32}}
	bm.mems = [][]byte{{1, 1, 2}}
	bm.exports = [][]byte{tciCat(tciName("mem"), []byte{2, 0})}
	b := tciInstantiate(t, s, bm.bytes(), nil)
	am := &tciMod{types: [][]byte{tciTypeI32}}
	am.imports = [][]byte{
		tciCat(tciName("m"), tciName("mem"), []byte{2, 0, 1}),
		tciCat(tciName("m"), tciName("mem"), []byte{2, 0, 1}),
	}
	// memory.grow 1 (1 page); drop; i32.store 0 [65536] = 42; i32.load 0 [65536]
	am.fn(0x41, 1, 0x40, 1, 0x1a,
		0x41, 0x80, 0x80, 0x04, 0x41, 42, 0x36, 2, 0,
		0x41, 0x80, 0x80, 0x04, 0x28, 2, 0, 0x0b)
	am.exports = [][]byte{tciCat(tciName("run"), []byte{0, 0})}
	mem := b.Export("mem")
	a := tciInstantiate(t, s, am.bytes(), []Extern{mem, mem})
	if got := tciCall(t, a, "run"); got != 42 {
		t.Errorf("load after growth through the alias = %d, want 42", got)
	}
	if got := b.Memory().Bytes()[65536]; got != 42 {
		t.Errorf("memory[65536] = %d, want 42: the store went to a stale view", got)
	}
}
