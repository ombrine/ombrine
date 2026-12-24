package layout

import (
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"io"
	"reflect"
	"sync"

	"browser/css"
)

// Generated style hashing (stylehash_gen.go, written by
// TestStyleHashGenerated): styleHash and hashItem's filter hash walk the
// values with plain code that writes the words hashReflect writes and
// counts its steps (so the hashes, and the cases marked over, are the
// same). A stale generated file (the style types or geometryOnly changed)
// is detected by its signature and reflection is used instead.

// styleHashSignature summarises the types the generated code walks and
// the hashed fields.
func styleHashSignature() uint64 {
	h := fnv.New64a()
	seen := map[reflect.Type]bool{}
	for _, p := range stylePlan() {
		fs := planFields(p)
		for _, g := range fs[:len(fs)-1] {
			fmt.Fprintf(h, "%s/%d.", g.Name, g.Type.Kind())
		}
		f := fs[len(fs)-1]
		fmt.Fprintf(h, "%s:", f.Name)
		sigType(h, f.Type, seen)
	}
	sigType(h, reflect.TypeOf([]css.FilterFunc(nil)), seen)
	return h.Sum64()
}

func sigType(w io.Writer, t reflect.Type, seen map[reflect.Type]bool) {
	fmt.Fprintf(w, "%s/%s/%d;", t.PkgPath(), t.String(), t.Kind())
	if seen[t] {
		return
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			fmt.Fprintf(w, "{%s %v ", f.Name, f.IsExported())
			sigType(w, f.Type, seen)
			io.WriteString(w, "}")
		}
	case reflect.Array:
		fmt.Fprintf(w, "[%d]", t.Len())
		sigType(w, t.Elem(), seen)
	case reflect.Slice, reflect.Pointer:
		sigType(w, t.Elem(), seen)
	}
}

var (
	styleHashGenOnce sync.Once
	styleHashGenUse  bool
)

// styleHashGenOK reports whether stylehash_gen.go matches the types.
func styleHashGenOK() bool {
	styleHashGenOnce.Do(func() {
		styleHashGenUse = styleHashSignature() == styleHashGenSig && initZeroHashes()
	})
	return styleHashGenUse
}

// zeroHash is what hashReflect writes for the zero value of a type: its
// words, steps and nesting depth (fields of fields).
type zeroHash struct {
	words []uint64
	steps int
	depth int
}

var zeroHashes []zeroHash

func initZeroHashes() bool {
	types := hashZeroTypes()
	zs := make([]zeroHash, len(types))
	for i, t := range types {
		var h hasher
		h.reset()
		init := binary.LittleEndian.Uint64(h.buf[:])
		hashReflect(&h, reflect.Zero(t), 0)
		if h.over || binary.LittleEndian.Uint64(h.buf[:]) != init {
			return false // too large to replay from the block
		}
		for o := 8; o < h.n; o += 8 {
			zs[i].words = append(zs[i].words, binary.LittleEndian.Uint64(h.buf[o:]))
		}
		zs[i].steps = h.steps
		zs[i].depth = zeroDepth(t, 0)
		if zs[i].depth < 0 {
			return false
		}
	}
	zeroHashes = zs
	return true
}

// zeroDepth is the depth below a zero value of t that hashReflect visits
// (pointers, slices, maps and interfaces are nil: leaves); -1 if too deep.
func zeroDepth(t reflect.Type, n int) int {
	if n > 32 {
		return -1
	}
	d := 0
	switch t.Kind() {
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			k := zeroDepth(t.Field(i).Type, n+1)
			if k < 0 {
				return -1
			}
			d = max(d, k+1)
		}
	case reflect.Array:
		if t.Len() > 0 {
			k := zeroDepth(t.Elem(), n+1)
			if k < 0 {
				return -1
			}
			d = k + 1
		}
	}
	return d
}

// hashZeroField is hashReflect of the zero value of hashZeroTypes()[k]
// at depth.
func hashZeroField(h *hasher, k, depth int) {
	z := &zeroHashes[k]
	if depth+z.depth > reflectMaxDepth {
		h.over = true
		return
	}
	h.steps += z.steps
	for _, w := range z.words {
		h.wu(w)
	}
}

// wsBytes is h.ws(string(s)) for byte-kind slices.
func wsBytes[T ~uint8](h *hasher, s []T) {
	h.wu(uint64(len(s)))
	for len(s) >= 8 {
		h.wu(uint64(s[0]) | uint64(s[1])<<8 | uint64(s[2])<<16 | uint64(s[3])<<24 |
			uint64(s[4])<<32 | uint64(s[5])<<40 | uint64(s[6])<<48 | uint64(s[7])<<56)
		s = s[8:]
	}
	var x uint64
	for i := 0; i < len(s); i++ {
		x |= uint64(s[i]) << (8 * i)
	}
	h.wu(x)
}
