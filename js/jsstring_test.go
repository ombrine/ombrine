package js

import (
	"strings"
	"sync"
	"testing"
	"unsafe"
)

// Append buffers: s + t extends s's buffer in place only while s still
// ends the buffer's claimed bytes; every other prefix stays intact.
func TestStringAppendBufferPrefixes(t *testing.T) {
	base := concatStrings(newFlatString(strings.Repeat("a", 40)), newFlatString(strings.Repeat("b", 20)))
	if base.buf == nil {
		t.Fatal("expected a buffered string")
	}
	x := concatStrings(base, newFlatString("X"))
	y := concatStrings(base, newFlatString("Y")) // base no longer ends the buffer
	z := concatStrings(x, newFlatString("Z"))
	want := strings.Repeat("a", 40) + strings.Repeat("b", 20)
	if base.flat() != want || x.flat() != want+"X" || y.flat() != want+"Y" || z.flat() != want+"XZ" {
		t.Fatalf("got %q %q %q %q", base.flat(), x.flat(), y.flat(), z.flat())
	}
	// grow past the buffer capacity
	s := base
	var sb strings.Builder
	sb.WriteString(want)
	for i := 0; i < 5000; i++ {
		c := string(rune('a' + i%26))
		s = concatStrings(s, newFlatString(c))
		sb.WriteString(c)
	}
	if s.flat() != sb.String() || s.Len() != sb.Len() {
		t.Fatal("append loop mismatch")
	}
	if x.flat() != want+"X" {
		t.Fatal("prefix changed")
	}
}

func TestStringAppendBufferNonASCII(t *testing.T) {
	hi := newStringFromUnits([]uint16{0xD83D})
	lo := newStringFromUnits([]uint16{0xDE00})
	long := concatStrings(newFlatString(strings.Repeat("é", 30)), hi)
	r := concatStrings(long, lo)
	if r.Len() != 32 || r.GoString() != strings.Repeat("é", 30)+"😀" {
		t.Fatalf("surrogate join: %q (len %d)", r.GoString(), r.Len())
	}
	a := concatStrings(newFlatString(strings.Repeat("x", 60)), newStringFromGo("ü"))
	b := concatStrings(a, newStringFromGo("€"))
	if b.GoString() != strings.Repeat("x", 60)+"ü€" || b.Len() != 62 || b.ascii {
		t.Fatalf("got %q", b.GoString())
	}
	u := b.units()
	if len(u) != 62 || u[60] != 0xFC || u[61] != 0x20AC {
		t.Fatalf("units %v", u[58:])
	}
}

// Concurrent extension of one shared string (strings may cross goroutines
// through the host): each result must be exactly base+suffix.
func TestStringAppendBufferConcurrent(t *testing.T) {
	base := concatStrings(newFlatString(strings.Repeat("q", 50)), newFlatString("!"))
	want := base.flat()
	var wg sync.WaitGroup
	res := make([]*jsString, 16)
	for g := range res {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := concatStrings(base, newFlatString(strings.Repeat(string(rune('A'+g)), 10)))
			for i := 0; i < 100; i++ {
				s = concatStrings(s, newFlatString(string(rune('a'+g))))
			}
			res[g] = s
		}()
	}
	wg.Wait()
	for g, s := range res {
		exp := want + strings.Repeat(string(rune('A'+g)), 10) + strings.Repeat(string(rune('a'+g)), 100)
		if s.flat() != exp {
			t.Fatalf("goroutine %d: got %q", g, s.flat())
		}
	}
}

// Large substrings share the parent's arrays (recording them for the
// memory walker); small ones are copied.
func TestSubstringSharesUnits(t *testing.T) {
	s := newFlatString(strings.Repeat("hello world, ", 40)) // 520 bytes
	_ = s.units()
	sub := s.Substring(6, 406)
	if sub.u == nil || sub.bk == nil || len(sub.bk.b) != 520 || len(sub.bk.u) != 520 ||
		string(rune(sub.units()[0])) != "w" || len(sub.units()) != 400 || sub.flat() != s.flat()[6:406] {
		t.Fatalf("shared substring: %+v", sub.bk)
	}
	if sub2 := sub.Substring(1, 300); sub2.bk != sub.bk {
		t.Fatal("nested substring should reuse the backing record")
	}
	small := s.Substring(6, 11)
	if small.u != nil || small.bk != nil || small.flat() != "world" ||
		unsafe.StringData(small.s) == unsafe.StringData(s.s[6:]) {
		t.Fatal("small substring should be copied")
	}
	n := newStringFromGo("añb😀c")
	ns := n.Substring(1, 5)
	if ns.GoString() != "ñb😀" || ns.Len() != 4 || ns.bk != nil {
		t.Fatalf("got %q", ns.GoString())
	}
	big := newStringFromGo(strings.Repeat("é", 1000))
	bs := big.Substring(10, 900)
	if bs.bk == nil || len(bs.bk.u) != 1000 || bs.Len() != 890 || bs.GoString() != strings.Repeat("é", 890) {
		t.Fatal("non-ASCII shared substring")
	}
}
