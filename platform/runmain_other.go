//go:build !darwin || ios

package platform

// RunMain runs fn and returns when it returns. It exists so that main()
// can be written portably: on macOS (open_darwin.go) it runs the Cocoa
// event loop on the main thread while fn runs on another goroutine.
func RunMain(fn func()) { fn() }
