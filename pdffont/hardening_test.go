package pdffont

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// measure runs fn and returns its duration and bytes allocated.
func measure(fn func()) (time.Duration, uint64) {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	start := time.Now()
	fn()
	d := time.Since(start)
	runtime.ReadMemStats(&b)
	return d, b.TotalAlloc - a.TotalAlloc
}

// TestHostileType1 parses large hostile Type 1 programs and checks that
// time and allocations stay proportional to the input.
func TestHostileType1(t *testing.T) {
	const size = 1 << 20
	big := func(prefix, unit string) []byte {
		var b bytes.Buffer
		b.WriteString(prefix)
		for b.Len() < size {
			b.WriteString(unit)
		}
		return b.Bytes()
	}
	inputs := map[string][]byte{
		"parens":    big("%!\n/FontName /X def\n", "(((("),
		"closers":   big("%!\n", ")>)>"),
		"oneword":   big("%!\n", "abcdefgh"),
		"numbers":   big("%!\n", "1234567 "),
		"literals":  big("%!\n", "/x "),
		"encoding":  big("%!\n/Encoding 256 array\n", "dup 1 /a put "),
		"subrs":     big("%!\n/Subrs 65536 array\n", "dup 1 0 RD  NP\n"),
		"subrsnone": big("%!\n/Subrs 65536 array\n", " "),
		"charstr":   []byte(fmt.Sprintf("%%!\n/CharStrings 65536 dict dup begin\n%s end\n", genNames(70000))),
		"hexeexec":  big("%!\ncurrentfile eexec\n", "0123456789ABCDEF"),
		"bineexec":  big("%!\ncurrentfile eexec\n", "\x80\x91\xA2\xB3"),
		"pfbsegs":   big("", "\x80\x01\x00\x00\x00\x00"),
		"eexecs":    big("%!\n", "eexecx "),
	}
	for name, data := range inputs {
		var err error
		var f *Type1
		d, alloc := measure(func() { f, err = ParseType1(data) })
		t.Logf("%s: %d bytes, %v, %d alloc, err=%v", name, len(data), d, alloc, err)
		if d > 3*time.Second {
			t.Errorf("%s: slow (%v)", name, d)
		}
		if alloc > uint64(8*len(data))+16<<20 {
			t.Errorf("%s: allocated %d for %d input bytes", name, alloc, len(data))
		}
		if f != nil && len(f.glyphs) > MaxGlyphs {
			t.Errorf("%s: %d glyphs", name, len(f.glyphs))
		}
	}
}

func genNames(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "/g%d 1 RD \x0e ND\n", i)
	}
	return b.String()
}

// TestHostileCharstrings checks the per-glyph budgets with a font whose
// glyphs call large subroutines many times.
func TestHostileCharstrings(t *testing.T) {
	f := &t1Font{name: "Work"}
	var body []any
	for i := 0; i < 4000; i++ {
		body = append(body, 1, 1, opRline)
	}
	body = append(body, opRet)
	f.subrs = [][]byte{csEnc(body...)}
	var g []any
	g = append(g, 0, 100, opHsbw, 0, 0, opRmove)
	for i := 0; i < 2000; i++ {
		g = append(g, 0, opCall)
	}
	f.glyph("work", csEnc(g...))
	ft, err := ParseType1(f.binary())
	if err != nil {
		t.Fatal(err)
	}
	var segs int
	d, _ := measure(func() {
		s, _, err := ft.Glyph("work")
		segs = len(s)
		if err != ErrBudget {
			t.Errorf("err = %v", err)
		}
	})
	if d > time.Second || segs > MaxSegments {
		t.Errorf("%v, %d segments", d, segs)
	}
}
