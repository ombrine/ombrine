package spell

import (
	"strings"
	"testing"
	"time"
)

// FuzzLoad: arbitrary .aff/.dic files must load or fail without
// panicking, and checking/suggesting on them must terminate.
func FuzzLoad(f *testing.F) {
	f.Add([]byte(testAff), []byte(testDic), "helo")
	f.Add([]byte("FLAG long\nSFX Aa Y 1\nSFX Aa 0 s/Bb [^a]\nCOMPOUNDFLAG Cc\n"), []byte("2\nword/AaCc\nfoo/Cc\n"), "wordsfoo")
	f.Add([]byte("COMPOUNDRULE 1\nCOMPOUNDRULE (a)*(b)?\nCOMPOUNDMIN 1\nFLAG num\n"), []byte("1\nx/1,2\n"), "xxx")
	f.Add([]byte("SET ISO8859-1\nTRY \xe9\xe8\nMAP 1\nMAP e\xe9\n"), []byte("1\ncaf\xe9\n"), "cafe")
	f.Fuzz(func(t *testing.T, aff, dic []byte, word string) {
		if len(aff) > 1<<16 || len(dic) > 1<<16 || len(word) > 200 {
			return
		}
		start := time.Now()
		d, err := Load(aff, dic)
		if err != nil {
			return
		}
		loaded := time.Since(start)
		d.Check(word)
		d.Check(strings.ToUpper(word))
		d.Suggest(word, 5)
		// generous bounds (the fuzzer runs many workers): a slow input
		// is a bug
		if el := time.Since(start); el > 2*time.Second {
			t.Fatalf("slow input: load %v, total %v", loaded, el)
		}
	})
}

// FuzzWords: the word breaker returns ordered, in-range, non-overlapping
// ranges.
func FuzzWords(f *testing.F) {
	f.Add("Hello wrold, https://x.y/z me@x.org don’t")
	f.Fuzz(func(t *testing.T, s string) {
		prev := 0
		for _, r := range Words(s) {
			if r.Start < prev || r.End <= r.Start || r.End > len(s) {
				t.Fatalf("bad range %v in %q", r, s)
			}
			prev = r.End
		}
	})
}
