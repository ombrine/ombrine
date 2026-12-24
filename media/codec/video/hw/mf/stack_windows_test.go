//go:build windows

package mf

import (
	"fmt"
	"runtime"
	"testing"
)

// atStackDepths runs fn at depths 0..n-1 of a recursion, collecting
// garbage first so that the stack shrinks back: fn's frames then sit at a
// different distance from the next stack-growth check each time, and some
// runs grow (and move) the stack between packing native arguments and the
// native call.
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

// TestEnumMFTsStackDepths checks that MFTEnumEx's outputs (array and
// count) reach enumMFTs whatever the stack does around the call.
func TestEnumMFTsStackDepths(t *testing.T) {
	w, err := newWorker()
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	skip := ""
	err = w.do(probeTimeout*20, func() error {
		if err := startup(); err != nil {
			return err
		}
		in := regType{MFMediaType_Video, MFVideoFormat_H264}
		base, err := enumMFTs(&MFT_CATEGORY_VIDEO_DECODER, 0x3f, &in, nil)
		releaseAll(base)
		if err != nil || len(base) == 0 {
			skip = fmt.Sprintf("no H.264 decoder transforms (%v)", err)
			return nil
		}
		atStackDepths(300, func(d int) {
			l, err := enumMFTs(&MFT_CATEGORY_VIDEO_DECODER, 0x3f, &in, nil)
			releaseAll(l)
			if err != nil || len(l) != len(base) {
				t.Errorf("depth %d: %d transforms (%v), want %d", d, len(l), err, len(base))
			}
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if skip != "" {
		t.Skip(skip)
	}
}
