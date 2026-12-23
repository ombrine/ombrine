package css

import (
	"runtime"
	"testing"
)

// bytesPerRun reports the average heap bytes f allocates.
func bytesPerRun(n int, f func()) uint64 {
	f()
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	for i := 0; i < n; i++ {
		f()
	}
	runtime.ReadMemStats(&b)
	return (b.TotalAlloc - a.TotalAlloc) / uint64(n)
}

// Short parses (style attributes, el.style writes, insertRule texts) must
// stay cheap: the tokenizer's name table once cost 18 KB per parse.
func TestSmallParseAllocs(t *testing.T) {
	cases := []struct {
		name     string
		f        func()
		maxBytes uint64
	}{
		{"decl", func() { ParseDeclarations("color:red") }, 3000},
		{"decl2", func() { ParseDeclarations("transform: translate3d(12px,0,0); opacity:.5") }, 8000},
		{"sheet", func() { ParseStylesheet(".dyn{color:red}", "", OriginAuthor) }, 5000},
	}
	for _, c := range cases {
		if got := bytesPerRun(200, c.f); got > c.maxBytes {
			t.Errorf("%s: %d bytes per parse, want <= %d", c.name, got, c.maxBytes)
		}
	}
	// names from the static table and short-input names don't allocate a map
	if n := testing.AllocsPerRun(100, func() { NewTokenizer("color:red;display:block").Next() }); n > 3 {
		t.Errorf("tokenizer: %v allocs, want <= 3", n)
	}
}

func BenchmarkParseDeclSmall(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		ParseDeclarations("color:red")
	}
}

func BenchmarkParseDeclTransform(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		ParseDeclarations("transform: translate3d(12px,0,0); opacity:.5")
	}
}

func BenchmarkParseSheetTiny(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		ParseStylesheet(".dyn{color:red}", "", OriginAuthor)
	}
}
