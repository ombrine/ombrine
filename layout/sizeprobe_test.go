package layout

import (
	"testing"
	"unsafe"
)

// Boxes are the bulk of what a relayout allocates (the builder makes one
// per element and text node it does not reuse): keep the struct from
// growing unnoticed. Move rarely used fields to side structs (like
// replaced) rather than raising the bound.
func TestBoxSize(t *testing.T) {
	if s := unsafe.Sizeof(Box{}); s > 1024 {
		t.Fatalf("Box is %d bytes", s)
	}
}
