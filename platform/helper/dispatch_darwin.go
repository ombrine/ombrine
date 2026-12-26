//go:build darwin && !ios && !nogpu

package helper

import (
	"runtime"
	"sync"
	"time"
)

// On macOS a helper role runs from the program's main function, never
// from a package init function: VideoToolbox (and other system
// frameworks) call back into Go from their own threads, and the Go
// runtime holds such callbacks until package initialisation is over, so a
// role served from init would deadlock. cmd/browser checks for a helper
// invocation first thing in main (platform/gpu/helper.IsHelperInvocation,
// then Main, which calls RunIfHelper); test binaries do it from TestMain.
//
// A program whose main never checks would let a helper invocation fall
// through into its own main function, so Spawn refuses to start helpers
// until the program's main has asked IsInvocation once.

var (
	mainOnce sync.Once
	mainSeen = make(chan struct{})
)

// fromMain reports whether main.main is among the callers.
func fromMain() bool {
	pc := make([]uintptr, 64)
	n := runtime.Callers(3, pc)
	frames := runtime.CallersFrames(pc[:n])
	for {
		f, more := frames.Next()
		if f.Function == "main.main" {
			return true
		}
		if !more {
			return false
		}
	}
}

// noteMain records that the program's main function checks for helper
// invocations (called from IsInvocation).
func noteMain() {
	select {
	case <-mainSeen:
		return
	default:
	}
	if fromMain() {
		mainOnce.Do(func() { close(mainSeen) })
	}
}

// MainDispatches waits at most timeout for the program's main function to
// check for a helper invocation (IsInvocation called from main) and
// reports whether it did. Spawn requires it.
func MainDispatches(timeout time.Duration) bool {
	select {
	case <-mainSeen:
		return true
	default:
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-mainSeen:
		return true
	case <-t.C:
		return false
	}
}
