package engine

import (
	"strconv"
	"testing"

	"browser/js"
)

// The JS process ceiling is the last resort: above the GC soft limit
// (70% of memory on desktops) and so above Memory Saver and the memory
// governor, and below the machine's memory, for phones and desktops.
func TestJSProcessCeilingScaling(t *testing.T) {
	if strconv.IntSize == 32 {
		t.Skip("64-bit figures")
	}
	for _, gb := range []int64{2, 4, 6, 8, 16, 32, 64} {
		phys := gb << 30
		c := jsProcessCeiling(phys)
		soft := phys / 10 * 7
		if c <= soft {
			t.Errorf("%d GB: ceiling %d MB at or below the soft limit %d MB", gb, c>>20, soft>>20)
		}
		if c >= phys {
			t.Errorf("%d GB: ceiling %d MB at or above the memory", gb, c>>20)
		}
	}
	if c := jsProcessCeiling(0); c != js.DefaultProcessMemoryLimit {
		t.Errorf("unknown memory: ceiling %d, want the default %d", c, int64(js.DefaultProcessMemoryLimit))
	}
	if c := jsProcessCeiling(512 << 20); c < 1<<30 {
		t.Errorf("small machine: ceiling %d MB under the 1 GiB floor", c>>20)
	}
}
