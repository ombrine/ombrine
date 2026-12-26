//go:build darwin && !ios

package vt

import (
	"bytes"
	"runtime"
	"testing"
	"unsafe"
)

// atStackDepths runs fn at depths 0..n-1 of a recursion, collecting
// garbage first so that the stack shrinks back: fn's frames then sit at a
// different distance from the next stack-growth check each time, and some
// runs grow (and move) the stack between computing native addresses and
// the native call.
func atStackDepths(n int, fn func(depth int)) {
	for d := range n {
		runtime.GC()
		recurseThen(d, func() { fn(d) })
	}
}

//go:noinline
func recurseThen(d int, fn func()) int {
	var pad [8]int
	pad[d%8] = d
	if d == 0 {
		fn()
		return pad[0]
	}
	return recurseThen(d-1, fn) + pad[d%8]
}

// Small parameter sets (28 bytes in all, from testdata cb.h264): the size
// for which formatDescription's buffer used to be stack-allocated.
var (
	smallSPS = []byte{0x67, 0x42, 0xc0, 0x0a, 0xda, 0x1c, 0x9e, 0x7b, 0xc0, 0x44, 0x00, 0x00,
		0x03, 0x00, 0x04, 0x00, 0x00, 0x03, 0x00, 0xf0, 0x3c, 0x48, 0x9a, 0x80}
	smallPPS = []byte{0x68, 0xce, 0x0f, 0xc8}
)

// TestFormatDescriptionSmallParamSets checks that CoreMedia receives the
// exact parameter-set bytes whatever the stack does around the call.
func TestFormatDescriptionSmallParamSets(t *testing.T) {
	if err := Load(); err != nil {
		t.Skip(err)
	}
	ps := [][]byte{smallSPS, smallPPS}
	atStackDepths(300, func(d int) {
		fd, err := formatDescription(H264, ps)
		if err != nil {
			t.Fatalf("depth %d: %v", d, err)
		}
		defer release(fd)
		for i, want := range ps {
			var p, sz uintptr
			if st := cmVideoFormatDescriptionGetH264ParameterSetAtIndex(fd, uintptr(i), &p, &sz, nil, nil); st != 0 || p == 0 {
				t.Fatalf("depth %d: parameter set %d: status %d", d, i, st)
			}
			if got := unsafe.Slice((*byte)(ptrOf(p)), sz); !bytes.Equal(got, want) {
				t.Fatalf("depth %d: parameter set %d is %x, want %x", d, i, got, want)
			}
		}
	})
}
