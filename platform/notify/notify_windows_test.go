//go:build windows

package notify

import (
	"runtime"
	"sync"
	"syscall"
	"testing"
	"unsafe"
)

// fakeOut is a COM object with one method (slot 3) that grows the
// goroutine stack, collects garbage and only then writes 42 through its
// output pointer: a Go output variable left on the stack by comCall would
// have moved by the time the write lands.
type fakeOut struct{ vtbl *[4]uintptr }

var (
	fakeOnce sync.Once
	fakeVtbl [4]uintptr
	fakeObj  = &fakeOut{vtbl: &fakeVtbl}
)

//go:noinline
func growStack(d int) int {
	var pad [16]int
	pad[d%16] = d
	if d == 0 {
		return pad[0]
	}
	return growStack(d-1) + pad[d%16]
}

func fakeOutMethod(this, out uintptr) uintptr {
	growStack(20000) // well past any small starting stack
	runtime.GC()
	*(*uint64)(ptrFromUintptr(out)) = 42
	return hrOK
}

//go:noinline
func callFakeOut() uint64 {
	var v uint64 // stack-allocated unless comCall keeps it on the heap
	comCall(uintptr(unsafe.Pointer(fakeObj)), 3, uintptr(unsafe.Pointer(&v)))
	return v
}

// TestComCallOutputSurvivesStackGrowth is the regression test for output
// arguments passed through comCall: the callee moves the caller's stack
// before writing.
func TestComCallOutputSurvivesStackGrowth(t *testing.T) {
	fakeOnce.Do(func() { fakeVtbl[3] = syscall.NewCallback(fakeOutMethod) })
	for i := range 20 {
		if v := callFakeOut(); v != 42 {
			t.Fatalf("run %d: output %d, want 42 (write went to a moved stack)", i, v)
		}
	}
}
