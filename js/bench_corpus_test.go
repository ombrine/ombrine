package js

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"browser/js/syntax"
)

// Benchmark corpus: every testdata/bench/*.js script is run in a fresh
// Runtime (runtime creation is not timed). Each script checks its own
// result and throws on a mismatch.
//
//	go test -run '^$' -bench 'Corpus' ./js
//
// BenchmarkParseBundles parse+compiles every *.js file in $JSBENCH_BUNDLES
// (real site bundles are not checked in); BenchmarkParseCorpus does the
// same for the checked-in corpus.

func corpusFiles(tb testing.TB, dir string) []string {
	files, err := filepath.Glob(filepath.Join(dir, "*.js"))
	if err != nil {
		tb.Fatal(err)
	}
	sort.Strings(files)
	return files
}

func benchName(f string) string { return strings.TrimSuffix(filepath.Base(f), ".js") }

func BenchmarkCorpus(b *testing.B) {
	for _, f := range corpusFiles(b, filepath.Join("testdata", "bench")) {
		src, err := os.ReadFile(f)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(benchName(f), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				rt := New()
				b.StartTimer()
				if _, err := rt.RunScript(filepath.Base(f), string(src)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// TestCorpus runs each benchmark script once so the corpus stays correct.
func TestCorpus(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	for _, f := range corpusFiles(t, filepath.Join("testdata", "bench")) {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(benchName(f), func(t *testing.T) {
			rt := New()
			if _, err := rt.RunScript(filepath.Base(f), string(src)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func benchParse(b *testing.B, files []string) {
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(benchName(f), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(src)))
			rt := New()
			module := false
			if _, err := rt.compileScript(filepath.Base(f), string(src)); err != nil {
				if !strings.Contains(err.Error(), "module") {
					b.Fatal(err)
				}
				module = true
			}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if module {
					prog, err := syntax.ParseModule(rt.newSource(f, string(src)))
					if err == nil {
						_, err = compileModule(prog)
					}
					if err != nil {
						b.Fatal(err)
					}
				} else if _, err := rt.compileScript(filepath.Base(f), string(src)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkParseCorpus(b *testing.B) {
	benchParse(b, corpusFiles(b, filepath.Join("testdata", "bench")))
}

func BenchmarkParseBundles(b *testing.B) {
	dir := os.Getenv("JSBENCH_BUNDLES")
	if dir == "" {
		b.Skip("JSBENCH_BUNDLES not set")
	}
	benchParse(b, corpusFiles(b, dir))
}
