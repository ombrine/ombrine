package filter

import (
	"image"
	"testing"
)

// TestConvolveMatrixOrderNoWrap: orders whose product wraps an int to 0
// (with an empty kernel, len 0 == 0) passed the kernel-size checks, and
// the source cache was then indexed out of range.
func TestConvolveMatrixOrderNoWrap(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for _, o := range [][2]int{{1 << 62, 4}, {4, 1 << 62}, {1 << 32, 1 << 32}, {1 << 31, 1 << 33}} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("order %d×%d: panic %v", o[0], o[1], r)
				}
			}()
			dst := ConvolveMatrix(src, src.Rect, o[0], o[1], nil, 0, 0, o[0]/2, o[1]/2, EdgeDuplicate, false)
			if dst == nil || dst.Rect != src.Rect {
				t.Errorf("order %d×%d: dst %v", o[0], o[1], dst)
			}
		}()
	}
}
