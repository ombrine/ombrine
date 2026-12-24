package webapi

import (
	"runtime"
	"testing"
	"weak"
)

// TestWithoutAt: the result is s minus element i in order, in a fresh
// array (old headers held by readers stay intact), and the removed
// element is not kept reachable by the result (rtc localStreams, font
// faces, highlight ranges, observers and registries use it).
func TestWithoutAt(t *testing.T) {
	type item struct {
		n int
		_ *int // not a tiny (combined) allocation
	}
	for n := 1; n <= 4; n++ {
		for i := 0; i < n; i++ {
			var s []*item
			for k := 0; k < n; k++ {
				s = append(s, &item{n: k})
			}
			wk := weak.Make(s[i])
			held := s // a reader's header
			out := withoutAt(s, i)
			s = nil
			if len(out) != n-1 || (n == 1) != (out == nil) {
				t.Fatalf("n=%d i=%d: len %d nil=%v", n, i, len(out), out == nil)
			}
			for k, x := range out {
				want := k
				if k >= i {
					want++
				}
				if x.n != want {
					t.Fatalf("n=%d i=%d: s[%d]=%d, want %d", n, i, k, x.n, want)
				}
			}
			if held[i] == nil || held[i].n != i {
				t.Fatalf("n=%d i=%d: the reader's header changed", n, i)
			}
			held = nil
			collected := false
			for r := 0; r < 10 && !collected; r++ {
				runtime.GC()
				collected = wk.Value() == nil
			}
			if !collected {
				t.Errorf("n=%d i=%d: removed element still reachable", n, i)
			}
			runtime.KeepAlive(out)
		}
	}
}
