package brotli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// cancelAfter reports Canceled from the n-th call of Err on.
type cancelAfter struct {
	context.Context
	n, calls atomic.Int64
}

func (c *cancelAfter) Err() error {
	if c.calls.Add(1) >= c.n.Load() {
		return context.Canceled
	}
	return nil
}

// DecodeContext stops with the context's error at any of its polls (WOFF2
// conversion of a closed document: G1 of the 2026-12-24 fuzz-gap review).
func TestDecodeContextCancel(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.br")
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		full := &cancelAfter{Context: context.Background()}
		full.n.Store(1 << 62)
		want, err := DecodeContext(full, src, 64<<20)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		polls := full.calls.Load()
		if polls == 0 {
			t.Errorf("%s: ctx never polled", f)
		}
		for k := int64(1); k <= polls; k++ {
			c := &cancelAfter{Context: context.Background()}
			c.n.Store(k)
			if _, err := DecodeContext(c, src, 64<<20); !errors.Is(err, context.Canceled) {
				t.Errorf("%s: cancelled at poll %d of %d: err = %v", f, k, polls, err)
			}
		}
		if got, err := Decode(src, 64<<20); err != nil || string(got) != string(want) {
			t.Errorf("%s: Decode differs from DecodeContext (err %v)", f, err)
		}
	}
}
