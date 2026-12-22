package js

import (
	"testing"
	"unsafe"
)

// TestStructSizes guards the sizes the allocator fast paths rely on: an
// Object fits the 128-byte size class (192 with 2 inline slots, 256 with
// 4), a funcData 80 bytes.
func TestStructSizes(t *testing.T) {
	t.Logf("Object=%d Value=%d Env=%d frame=%d funcData=%d Shape=%d jsString=%d", unsafe.Sizeof(Object{}), unsafe.Sizeof(Value{}), unsafe.Sizeof(Env{}), unsafe.Sizeof(frame{}), unsafe.Sizeof(funcData{}), unsafe.Sizeof(Shape{}), unsafe.Sizeof(jsString{}))
	if n := unsafe.Sizeof(Object{}); n > 128 {
		t.Errorf("Object is %d bytes, want <= 128", n)
	}
	if n := unsafe.Sizeof(funcData{}); n > 80 {
		t.Errorf("funcData is %d bytes, want <= 80", n)
	}
	if n := unsafe.Sizeof(objInline4{}); n > 256 {
		t.Errorf("objInline4 is %d bytes, want <= 256", n)
	}
}
