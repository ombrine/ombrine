package ui

import (
	"testing"
	"time"
)

// A tab shown again keeps the previous pixels for tabSwitchHold; when
// its page gave its layout back under memory pressure and is laying out
// again, up to tabRebuildHold, never longer.
func TestHoldLeft(t *testing.T) {
	const ms = time.Millisecond
	for _, c := range []struct {
		d          time.Duration
		rebuilding bool
		want       time.Duration
	}{
		{0, false, tabSwitchHold},
		{100 * ms, false, tabSwitchHold - 100*ms},
		{100 * ms, true, tabSwitchHold - 100*ms}, // (asked again when the first hold ends)
		{tabSwitchHold, false, 0},
		{tabSwitchHold, true, tabRebuildHold - tabSwitchHold},
		{700 * ms, true, tabRebuildHold - 700*ms},
		{700 * ms, false, 0},
		{tabRebuildHold, true, 0},
		{5 * time.Second, true, 0},
	} {
		if got := holdLeft(c.d, c.rebuilding); got != c.want {
			t.Errorf("holdLeft(%v, %v) = %v, want %v", c.d, c.rebuilding, got, c.want)
		}
	}
	if tabRebuildHold <= tabSwitchHold || tabRebuildHold > 2*time.Second {
		t.Errorf("tabRebuildHold = %v", tabRebuildHold)
	}
}
