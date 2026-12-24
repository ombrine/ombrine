package engine

import (
	"strconv"
	"testing"
)

// The bfcache budget follows physical memory within its bounds.
func TestBFBudgetFor(t *testing.T) {
	if strconv.IntSize == 32 {
		if got := bfBudgetFor(8<<30, 192<<20); got != 192<<20 {
			t.Errorf("32-bit budget %d", got)
		}
		return
	}
	for _, c := range []struct{ total, want int64 }{
		{0, 1 << 30},           // unknown: the default
		{2 << 30, bfBudgetMin}, // small machines still restore one heavy page
		{8 << 30, 8 << 30 / 10},
		{12 << 30, 12 << 30 / 10},
		{64 << 30, bfBudgetMax},
	} {
		if got := bfBudgetFor(c.total, 1<<30); got != c.want {
			t.Errorf("budget for %d MB = %d MB, want %d MB", c.total>>20, got>>20, c.want>>20)
		}
	}
	if bfBudgetMin < 600<<20 {
		t.Error("the minimum must hold one Washington Post front page (523 MB)")
	}
}
