package js

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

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

// TestParsePhases prints the parse / analyze / code generation split for
// every bundle in $JSBENCH_BUNDLES (best of 5; skipped without it).
func TestParsePhases(t *testing.T) {
	dir := os.Getenv("JSBENCH_BUNDLES")
	if dir == "" {
		t.Skip("JSBENCH_BUNDLES not set")
	}
	for _, f := range corpusFiles(t, dir) {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		best := [3]time.Duration{1 << 62, 1 << 62, 1 << 62}
		for i := 0; i < 5; i++ {
			t0 := time.Now()
			prog, err := syntax.ParseScript(syntax.NewSource(f, string(src)), syntax.ParseOptions{})
			module := false
			if err != nil {
				module = true
				if prog, err = syntax.ParseModule(syntax.NewSource(f, string(src))); err != nil {
					t.Fatal(err)
				}
			}
			t1 := time.Now()
			if module {
				_, err = analyzeModule(prog, &syntax.Function{Span: prog.Span, Body: prog.Body, Strict: true, Async: prog.Module.HasTLA, SimpleParams: true, Source: prog.Source})
			} else {
				_, err = analyzeProgram(prog, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			t2 := time.Now()
			if module {
				_, err = compileModule(prog)
			} else {
				_, err = compileProgram(prog, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			t3 := time.Now()
			// compile* analyzes again: subtract the analysis time
			d := [3]time.Duration{t1.Sub(t0), t2.Sub(t1), t3.Sub(t2) - t2.Sub(t1)}
			for j := range d {
				best[j] = min(best[j], d[j])
			}
		}
		fmt.Printf("%-20s %7dKB  parse %6.1fms  analyze %6.1fms  codegen %6.1fms\n", filepath.Base(f), len(src)/1024,
			best[0].Seconds()*1e3, best[1].Seconds()*1e3, best[2].Seconds()*1e3)
	}
}
