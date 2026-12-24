package css

import (
	"testing"
	"unsafe"
)

// TestComputedStyleSize guards the size of ComputedStyle: every computed
// style is one allocation of it, rounded up to a malloc size class
// (..., 384, 416, 448, 480, 512, ...). The property groups are held by
// pointer and shared copy on write (InheritedStyle, the reset sub-groups,
// RareResetStyle): add a property to a group rather than inline in
// ResetStyle, and keep ComputedStyle within 416 bytes.
func TestComputedStyleSize(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("64-bit layout")
	}
	if s := unsafe.Sizeof(ComputedStyle{}); s > 416 {
		t.Errorf("unsafe.Sizeof(ComputedStyle{}) = %d, want <= 416 (InheritedStyle %d, ResetStyle %d)",
			s, unsafe.Sizeof(InheritedStyle{}), unsafe.Sizeof(ResetStyle{}))
	} else {
		t.Logf("ComputedStyle %d bytes (InheritedStyle %d, ResetStyle %d, RareResetStyle %d, reset sub-groups %d)",
			s, unsafe.Sizeof(InheritedStyle{}), unsafe.Sizeof(ResetStyle{}), unsafe.Sizeof(RareResetStyle{}), unsafe.Sizeof(resetGroups{}))
	}
}
