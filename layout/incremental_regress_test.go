package layout

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestIncrRegressions replays the differential inputs that once failed
// (testdata/incremental_regress.txt: "nopaint seed page steps width first"
// lines, the effective arguments of runIncremental, so that adding pages
// does not change them).
func TestIncrRegressions(t *testing.T) {
	b, err := os.ReadFile("testdata/incremental_regress.txt")
	if err != nil {
		t.Fatal(err)
	}
	pages := incrPages(t)
	for _, mode := range []string{"0", "1"} {
		if mode == "1" {
			t.Setenv("LAYOUT_INCR_NOPAINT", "1")
		} else {
			t.Setenv("LAYOUT_INCR_NOPAINT", "")
		}
		for _, ln := range strings.Split(string(b), "\n") {
			var np, name string
			var seed int64
			var steps, first int
			var w float64
			if strings.HasPrefix(ln, "#") {
				continue
			}
			if _, err := fmt.Sscan(ln, &np, &seed, &name, &steps, &w, &first); err != nil || np != mode {
				continue
			}
			src, ok := pages[name]
			if !ok {
				continue // page removed or renamed
			}
			if d := runIncremental(src, seed, steps, Viewport{W: w, H: 300, DPR: 1}, first == 1, nil); d != "" {
				t.Errorf("%s %d %s: %s", np, seed, name, d)
			}
		}
	}
}
