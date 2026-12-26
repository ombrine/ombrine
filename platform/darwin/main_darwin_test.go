//go:build darwin && !ios

package darwin

// Test entry point for the darwin-only tests.
//
// Two kinds of darwin tests exist (see README.md):
//   - headless_darwin_test.go: no WindowServer needed (Objective-C
//     runtime, struct-passing ABI, CoreGraphics rendering and readback).
//     They pass over SSH without a GUI session (e.g. on an arm64 build
//     host).
//   - gui_darwin_test.go: real windows, input, IME and clipboard; they
//     need a logged-in GUI session and skip cleanly without one.
//
// When a GUI session is available, TestMain runs all tests inside
// RunMain so that the Cocoa event loop owns the main thread. Set
// BROWSER_DARWIN_NO_GUI=1 to force headless mode.

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := 0
	if os.Getenv("BROWSER_DARWIN_NO_GUI") == "" && GUIAvailable() {
		RunMain(func() { code = m.Run() })
	} else {
		code = m.Run()
	}
	os.Exit(code)
}
