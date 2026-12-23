package video

import (
	"errors"
	"math"
	"testing"
)

func TestCheckI420(t *testing.T) {
	ok := NewI420(17, 9)
	if err := CheckI420(ok, 17, 9); err != nil {
		t.Fatal(err)
	}
	if err := CheckI420(ok, 16, 9); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("size mismatch: %v", err)
	}
	// A stride so large that (h-1)*stride overflows must not pass.
	bad := cloneFrame(ok)
	bad.YStride = math.MaxInt/4 + 1
	if err := CheckI420(bad, 17, 9); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("overflowing stride accepted: %v", err)
	}
	short := cloneFrame(ok)
	short.V = short.V[:len(short.V)-1]
	if err := CheckI420(short, 17, 9); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("short plane accepted: %v", err)
	}
	hbd := cloneFrame(ok)
	hbd.BitDepth = 10
	if err := CheckI420(hbd, 17, 9); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("10-bit accepted: %v", err)
	}
	if err := CheckI420(nil, 1, 1); err == nil {
		t.Fatal("nil accepted")
	}
}
