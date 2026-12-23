package layout

import (
	"testing"
	"unsafe"
)

// Boxes are the bulk of what a relayout allocates (the builder makes one
// per element and text node it does not reuse): keep the struct from
// growing unnoticed. Move rarely used fields to side structs (replaced,
// boxRare, gridData, mmCache) and put small fields in the packed groups
// rather than raising the bound (680 bytes: the 704-byte size class).
func TestBoxSize(t *testing.T) {
	if s := unsafe.Sizeof(Box{}); s > 680 {
		t.Fatalf("Box is %d bytes", s)
	}
}
