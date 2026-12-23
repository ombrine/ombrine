package layout

import (
	"testing"
	"unsafe"
)

// TestDitemSize guards the size of a display item: lists are rebuilt for
// every new tree (animation frames included) and were ~5% of all bytes
// allocated in the perfbench scenarios at 144 bytes per item.
func TestDitemSize(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("64-bit layout")
	}
	if s := unsafe.Sizeof(ditem{}); s > 128 {
		t.Errorf("unsafe.Sizeof(ditem{}) = %d, want <= 128", s)
	}
}
