package idb

import (
	"bytes"
	"math"
	"math/rand"
	"testing"

	"browser/internal/fuzzcheck"
)

func randKey(r *rand.Rand, depth int) Key {
	switch n := r.Intn(10); {
	case n < 3:
		vals := []float64{0, math.Copysign(0, -1), 1, -1, 0.5, -0.5, math.Inf(1), math.Inf(-1), 1e300, -1e-300, 42, 43}
		if r.Intn(2) == 0 {
			return NumberKey(vals[r.Intn(len(vals))])
		}
		return NumberKey(r.NormFloat64() * 1e6)
	case n < 4:
		return DateKey(float64(r.Intn(5) - 2))
	case n < 7:
		u := make([]uint16, r.Intn(4))
		for i := range u {
			u[i] = []uint16{0, 1, 0xFF, 'a', 'b', 0xD800, 0xDC00, 0xFFFF}[r.Intn(8)]
		}
		return StringKey(u)
	case n < 8:
		b := make([]byte, r.Intn(4))
		for i := range b {
			b[i] = []byte{0, 1, 0xFF, 0x7F}[r.Intn(4)]
		}
		return BinaryKey(b)
	default:
		if depth > 3 {
			return NumberKey(1)
		}
		a := make([]Key, r.Intn(3))
		for i := range a {
			a[i] = randKey(r, depth+1)
		}
		return ArrayKey(a)
	}
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

// The encoding must order exactly like the IndexedDB key comparison and
// round-trip.
func TestKeyEncodingOrder(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 20000; i++ {
		a, b := randKey(r, 0), randKey(r, 0)
		ea, eb := a.Encode(), b.Encode()
		if c, e := sign(Compare(a, b)), sign(bytes.Compare(ea, eb)); c != e {
			t.Fatalf("order mismatch %v vs %v: compare %d, bytes %d", a, b, c, e)
		}
		d, n, err := DecodeKey(ea)
		if err != nil || n != len(ea) || !Equal(d, a) {
			t.Fatalf("round trip %v: %v %d %v", a, d, n, err)
		}
	}
}

func TestKeyTypeOrder(t *testing.T) {
	keys := []Key{
		NumberKey(math.Inf(-1)), NumberKey(-1), NumberKey(0), NumberKey(math.Inf(1)),
		DateKey(-1), DateKey(0),
		StrKey(""), StrKey("\x00"), StrKey("A"), StrKey("a"), StringKey([]uint16{0xD800}), StrKey("\uFFFF"),
		BinaryKey([]byte{}), BinaryKey([]byte{0}), BinaryKey([]byte{0xFF}),
		ArrayKey(nil), ArrayKey([]Key{NumberKey(1)}), ArrayKey([]Key{StrKey("a")}), ArrayKey([]Key{ArrayKey(nil)}),
	}
	for i := range keys {
		for j := range keys {
			if got, want := sign(Compare(keys[i], keys[j])), sign(i-j); got != want {
				t.Errorf("Compare(%d, %d) = %d, want %d", i, j, got, want)
			}
		}
	}
	if Compare(NumberKey(0), NumberKey(math.Copysign(0, -1))) != 0 {
		t.Error("-0 and +0 must be equal keys")
	}
}

func TestKeyRangeContains(t *testing.T) {
	lo, hi := NumberKey(1), NumberKey(5)
	r := &KeyRange{Lower: &lo, Upper: &hi, LowerOpen: true}
	for _, c := range []struct {
		k    float64
		want bool
	}{{0, false}, {1, false}, {2, true}, {5, true}, {6, false}} {
		if got := r.Contains(NumberKey(c.k)); got != c.want {
			t.Errorf("Contains(%v) = %v", c.k, got)
		}
	}
	if !OnlyRange(StrKey("x")).Contains(StrKey("x")) || OnlyRange(StrKey("x")).Contains(StrKey("y")) {
		t.Error("only range")
	}
}

func TestWTF8Names(t *testing.T) {
	for _, u := range [][]uint16{{0xD800}, {0xDC00, 0xD800}, {'a', 0xD83D, 0xDE00, 'b'}, {}} {
		s := WTF8FromUTF16(u)
		if got := UTF16FromWTF8(s); !equalU16(got, u) {
			t.Errorf("%x: round trip %x", u, got)
		}
		if unescName(escName(s)) != s {
			t.Errorf("%x: name escape round trip", u)
		}
	}
}

func equalU16(a, b []uint16) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Corrupt key bytes (from disk) must never panic or recurse unboundedly.
func FuzzDecodeKey(f *testing.F) {
	f.Add(ArrayKey([]Key{StrKey("a\x00b"), BinaryKey([]byte{0, 1}), NumberKey(-3)}).Encode())
	f.Add(bytes.Repeat([]byte{0x50}, 10000))
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			k, n, err := DecodeKey(b)
			if err == nil {
				if n > len(b) {
					t.Fatalf("consumed %d of %d", n, len(b))
				}
				if !bytes.Equal(k.Encode(), b[:n]) {
					// non-canonical encodings may decode; they must
					// still re-encode to a valid key
					if _, _, err := DecodeKey(k.Encode()); err != nil {
						t.Fatalf("re-encode invalid: %v", err)
					}
				}
			}
		}, b)
	})
}

func FuzzSchema(f *testing.F) {
	sc := &Schema{Name: "db", Version: 3, NextStoreID: 2, NextIndexID: 2,
		Stores: []*StoreMeta{{ID: 1, Name: "s", KeyPath: StringPath("a.b"), Indexes: []*IndexMeta{{ID: 1, Name: "i", KeyPath: ArrayPath([]string{"x", "y"})}}}}}
	f.Add(sc.marshal())
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			if s, ok := unmarshalSchema(b); ok {
				s.marshal()
				s.Clone()
			}
		}, b)
	})
}
