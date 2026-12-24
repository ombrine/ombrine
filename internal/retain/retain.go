// Package retain explains why objects are still reachable: it writes a
// Go heap dump (runtime/debug.WriteHeapDump), then searches the shortest
// path from a GC root (a global variable or a goroutine's stack frame)
// to each object, naming what it can along the way: globals and closures
// by their symbols, objects reached through an interface by their type.
//
// It is a diagnostic for tests and developer tools (cmd/soak): the dump
// stops the world and copies the whole heap to a temporary file. Pass
// addresses (Addr), not pointers, and drop every reference you hold, or
// the path found is your own stack.
package retain

import (
	"bufio"
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
)

// Addr returns the address of the object p points to (a pointer, map,
// slice, func or channel), for Why.
func Addr(p any) uintptr {
	v := reflect.ValueOf(p)
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return v.Pointer()
	}
	return 0
}

const (
	tagEOF             = 0
	tagObject          = 1
	tagOtherRoot       = 2
	tagType            = 3
	tagGoroutine       = 4
	tagStackFrame      = 5
	tagParams          = 6
	tagFinalizer       = 7
	tagItab            = 8
	tagOSThread        = 9
	tagMemStats        = 10
	tagQueuedFinalizer = 11
	tagData            = 12
	tagBSS             = 13
	tagDefer           = 14
	tagPanic           = 15
	tagMemProf         = 16
	tagAllocSample     = 17
)

type field struct{ off, val uint64 }

type object struct {
	addr, size uint64
	word0      uint64 // first word (a closure's code pointer)
	fields     []field
}

type root struct {
	what   string // "data", "bss" or the frame's function
	base   uint64
	fields []field
}

type dump struct {
	objs  []object // sorted by addr
	roots []root
	types map[uint64]string // type and itab addresses seen in the dump
}

// Why writes a heap dump and returns, for each address in addrs, the
// shortest path from a root that keeps it alive ("not reachable" if
// none: it is garbage, or only the runtime holds it).
func Why(addrs ...uintptr) (string, error) {
	f, err := os.CreateTemp("", "retain-*.heapdump")
	if err != nil {
		return "", err
	}
	name := f.Name()
	defer os.Remove(name)
	runtime.GC()
	debug.WriteHeapDump(f.Fd())
	f.Close()
	d, err := parse(name)
	if err != nil {
		return "", err
	}
	sym := loadSymbols()
	var b strings.Builder
	for _, a := range addrs {
		fmt.Fprintf(&b, "%#x: %s\n", a, d.path(uint64(a), sym))
	}
	return b.String(), nil
}

type reader struct {
	r   *bufio.Reader
	err error
}

func (r *reader) int() uint64 {
	if r.err != nil {
		return 0
	}
	v, err := binary.ReadUvarint(r.r)
	if err != nil {
		r.err = err
	}
	return v
}

func (r *reader) bytes() []byte {
	n := r.int()
	if r.err != nil {
		return nil
	}
	if n > 1<<34 {
		r.err = errors.New("retain: bad length")
		return nil
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r.r, b); err != nil {
		r.err = err
	}
	return b
}

func (r *reader) skip(n int) {
	for i := 0; i < n; i++ {
		r.int()
	}
}

// fields reads (kind, offset) pairs up to the end marker and returns the
// pointer values found at those offsets of mem.
func (r *reader) fields(mem []byte) []field {
	var out []field
	for r.err == nil {
		kind := r.int()
		if kind == 0 {
			break
		}
		off := r.int()
		if off+8 <= uint64(len(mem)) {
			if v := binary.LittleEndian.Uint64(mem[off:]); v != 0 {
				out = append(out, field{off, v})
			}
		}
	}
	return out
}

func parse(name string) (*dump, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := &reader{r: bufio.NewReaderSize(f, 1<<20)}
	hdr := make([]byte, 16)
	if _, err := io.ReadFull(r.r, hdr); err != nil || string(hdr) != "go1.7 heap dump\n" {
		return nil, errors.New("retain: not a heap dump")
	}
	d := &dump{types: map[uint64]string{}}
	for r.err == nil {
		switch tag := r.int(); tag {
		case tagEOF:
			sort.Slice(d.objs, func(i, j int) bool { return d.objs[i].addr < d.objs[j].addr })
			return d, nil
		case tagObject:
			addr := r.int()
			mem := r.bytes()
			o := object{addr: addr, size: uint64(len(mem)), fields: r.fields(mem)}
			if len(mem) >= 8 {
				o.word0 = binary.LittleEndian.Uint64(mem)
			}
			d.objs = append(d.objs, o)
		case tagOtherRoot:
			r.bytes()
			r.int()
		case tagType:
			addr := r.int()
			r.int()
			d.types[addr] = string(r.bytes())
			r.int()
		case tagGoroutine:
			r.skip(8)
			r.bytes()
			r.skip(4)
		case tagStackFrame:
			r.skip(3)
			mem := r.bytes()
			r.skip(3)
			name := string(r.bytes())
			d.roots = append(d.roots, root{what: "stack frame of " + name, fields: r.fields(mem)})
		case tagParams:
			r.skip(4)
			r.bytes()
			r.bytes()
			r.int()
		case tagFinalizer, tagQueuedFinalizer:
			obj := r.int()
			fn := r.int() // the finalizer's closure keeps what it captured
			r.skip(3)
			d.roots = append(d.roots, root{what: "finalizer", fields: []field{{0, obj}, {8, fn}}})
		case tagItab:
			tab := r.int()
			typ := r.int()
			if n, ok := d.types[typ]; ok {
				d.types[tab] = n
			}
		case tagOSThread:
			r.skip(3)
		case tagMemStats:
			r.skip(24 + 256 + 1)
		case tagData, tagBSS:
			base := r.int()
			mem := r.bytes()
			what := "data"
			if tag == tagBSS {
				what = "bss"
			}
			d.roots = append(d.roots, root{what: what, base: base, fields: r.fields(mem)})
		case tagDefer:
			r.skip(7)
		case tagPanic:
			r.skip(6)
		case tagMemProf:
			r.skip(2)
			n := r.int()
			for i := uint64(0); i < n && r.err == nil; i++ {
				r.bytes()
				r.bytes()
				r.int()
			}
			r.skip(2)
		case tagAllocSample:
			r.skip(2)
		default:
			return nil, fmt.Errorf("retain: unknown record %d", tag)
		}
	}
	return nil, r.err
}

// find returns the index of the object containing a, or -1.
func (d *dump) find(a uint64) int {
	i := sort.Search(len(d.objs), func(i int) bool { return d.objs[i].addr > a }) - 1
	if i >= 0 && a < d.objs[i].addr+d.objs[i].size {
		return i
	}
	return -1
}

// step is how the search reached an object.
type step struct {
	from    int    // object index, or -1 for a root
	root    int    // root index when from == -1
	off     uint64 // field offset in from (or in the root)
	viaType uint64 // the interface type word before the field (0: none)
}

// path is the shortest path from a root to the object at a.
func (d *dump) path(a uint64, sym *symbols) string {
	target := d.find(a)
	if target < 0 {
		return "not in the heap (freed)"
	}
	prev := make(map[int]step)
	var queue []int
	// typed returns the word before off in fs (an interface's type).
	typed := func(fs []field, i int) uint64 {
		if i > 0 && fs[i-1].off+8 == fs[i].off {
			return fs[i-1].val
		}
		return 0
	}
	for ri, rt := range d.roots {
		for fi, f := range rt.fields {
			if j := d.find(f.val); j >= 0 {
				if _, seen := prev[j]; !seen {
					prev[j] = step{from: -1, root: ri, off: f.off, viaType: typed(rt.fields, fi)}
					queue = append(queue, j)
				}
			}
		}
	}
	for len(queue) > 0 {
		i := queue[0]
		queue = queue[1:]
		if i == target {
			break
		}
		fs := d.objs[i].fields
		for fi, f := range fs {
			if j := d.find(f.val); j >= 0 {
				if _, seen := prev[j]; !seen {
					prev[j] = step{from: i, off: f.off, viaType: typed(fs, fi)}
					queue = append(queue, j)
				}
			}
		}
	}
	st, ok := prev[target]
	if !ok {
		return "not reachable from the dumped roots; held from outside the dump " +
			"(a runtime.AddCleanup argument, a runtime structure) through:\n    " + d.upward(target, sym)
	}
	var chain []string
	cur := target
	for n := 0; n < 10000; n++ {
		desc := d.describe(cur, st.viaType, sym)
		chain = append(chain, desc)
		if st.from < 0 {
			rt := d.roots[st.root]
			where := rt.what
			if rt.base != 0 {
				where = sym.data(rt.base + st.off)
			}
			chain = append(chain, fmt.Sprintf("root %s (+%d)", where, st.off))
			break
		}
		chain[len(chain)-1] = fmt.Sprintf("%s <-[+%d]", desc, st.off-mallocHeader(d.objs[st.from].size))
		cur = st.from
		st = prev[cur]
	}
	// root first
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return strings.Join(chain, "\n    -> ")
}

// describe names object i (viaType: the interface type it was reached
// through, 0 if none).
func (d *dump) describe(i int, viaType uint64, sym *symbols) string {
	o := d.objs[i]
	h := mallocHeader(o.size)
	desc := fmt.Sprintf("obj %#x (%d B)", o.addr+h, o.size)
	if n := d.typeName(viaType, sym); n != "" {
		desc += " " + n
	}
	if h != 0 {
		// the header is the object's type
		if n := sym.data(o.word0); strings.HasPrefix(n, "type:") {
			desc += " " + n
		}
	} else if fn := sym.text(o.word0); fn != "" {
		desc += " closure " + fn
	}
	return desc
}

// upwardMax bounds the referrer chain upward (each step scans the heap).
const upwardMax = 24

// upward follows referrers from object target, which no root reaches,
// one per step, up to an object nothing in the dump references: that
// top object is held from outside the dump (the argument of a
// runtime.AddCleanup, whose specials the dump omits, or a runtime
// structure). The chain is printed top first.
func (d *dump) upward(target int, sym *symbols) string {
	chain := []string{d.describe(target, 0, sym)}
	seen := map[int]bool{target: true}
	cur := target
	top := false
	for n := 0; n < upwardMax; n++ {
		lo, hi := d.objs[cur].addr, d.objs[cur].addr+d.objs[cur].size
		from, off := -1, uint64(0)
		for i := range d.objs {
			if seen[i] {
				continue
			}
			for _, f := range d.objs[i].fields {
				if f.val >= lo && f.val < hi {
					from, off = i, f.off
					break
				}
			}
			if from >= 0 {
				break
			}
		}
		if from < 0 {
			top = true
			break
		}
		seen[from] = true
		chain = append(chain, fmt.Sprintf("%s -[+%d]->", d.describe(from, 0, sym), off-mallocHeader(d.objs[from].size)))
		cur = from
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	head := "TOP "
	if !top {
		head = "... "
	}
	return head + strings.Join(chain, "\n    ")
}

// mallocHeader is the size of the type header the runtime puts before
// the fields of a small object over 512 bytes (Go 1.22+): the dump's
// object addresses and field offsets count it, Go's pointers and field
// offsets do not.
func mallocHeader(size uint64) uint64 {
	if size > 512 && size <= 32<<10 {
		return 8
	}
	return 0
}

func (d *dump) typeName(t uint64, sym *symbols) string {
	if t == 0 {
		return ""
	}
	if n, ok := d.types[t]; ok {
		return "(" + n + ")"
	}
	if n := sym.data(t); strings.HasPrefix(n, "type:") || strings.HasPrefix(n, "go:itab.") {
		return "(" + n + ")"
	}
	return ""
}

// symbols resolves addresses with the executable's symbol table.
type symbols struct {
	syms []elf.Symbol // sorted by value
}

func loadSymbols() *symbols {
	s := &symbols{}
	exe, err := os.Executable()
	if err != nil {
		return s
	}
	f, err := elf.Open(exe)
	if err != nil {
		return s
	}
	defer f.Close()
	syms, _ := f.Symbols()
	for _, y := range syms {
		if y.Value != 0 && y.Name != "" {
			s.syms = append(s.syms, y)
		}
	}
	sort.Slice(s.syms, func(i, j int) bool { return s.syms[i].Value < s.syms[j].Value })
	return s
}

func (s *symbols) lookup(a uint64) (elf.Symbol, bool) {
	i := sort.Search(len(s.syms), func(i int) bool { return s.syms[i].Value > a }) - 1
	// markers and zero-size symbols can share the address: look back a
	// little for the one that contains a
	for k := i; k >= 0 && k > i-64; k-- {
		if y := s.syms[k]; a < y.Value+y.Size {
			return y, true
		}
	}
	return elf.Symbol{}, false
}

// data names a global variable (symbol+offset).
func (s *symbols) data(a uint64) string {
	if y, ok := s.lookup(a); ok {
		if a == y.Value {
			return y.Name
		}
		return fmt.Sprintf("%s+%d", y.Name, a-y.Value)
	}
	return fmt.Sprintf("%#x", a)
}

// text names the function at code address a ("" if a is not code):
// the runtime's own table, which stripped binaries (go test) keep.
func (s *symbols) text(a uint64) string {
	if f := runtime.FuncForPC(uintptr(a)); f != nil && f.Entry() <= uintptr(a) {
		return f.Name()
	}
	if y, ok := s.lookup(a); ok && elf.ST_TYPE(y.Info) == elf.STT_FUNC {
		return y.Name
	}
	return ""
}
