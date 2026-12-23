package css

import (
	"testing"
	"unsafe"
)

// TestComputedStyleSize guards the size of ComputedStyle: every computed
// style is one allocation of it, rounded up to a malloc size class
// (..., 2688, 3072, 3200, 3456, ...). Move rarely set properties into
// RareResetStyle rather than growing it past 3072 bytes.
func TestComputedStyleSize(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("64-bit layout")
	}
	if s := unsafe.Sizeof(ComputedStyle{}); s > 3072 {
		t.Errorf("unsafe.Sizeof(ComputedStyle{}) = %d, want <= 3072 (InheritedStyle %d, ResetStyle %d)",
			s, unsafe.Sizeof(InheritedStyle{}), unsafe.Sizeof(ResetStyle{}))
	} else {
		t.Logf("ComputedStyle %d bytes (InheritedStyle %d, ResetStyle %d, RareResetStyle %d)",
			s, unsafe.Sizeof(InheritedStyle{}), unsafe.Sizeof(ResetStyle{}), unsafe.Sizeof(RareResetStyle{}))
	}
}
