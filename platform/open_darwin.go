//go:build darwin && !ios

package platform

import (
	"errors"

	"browser/platform/darwin"
)

// Open creates a top-level Cocoa window whose client area is w×h points
// (logical pixels; on Retina displays Size and Present use device
// pixels, ScaleFactor times larger, see Scaler).
//
// On macOS, AppKit runs only on the main thread: main() must call
// RunMain, and Open is then called from the function passed to it (from
// any goroutine). Without a GUI session (e.g. over SSH) Open returns an
// error wrapping ErrNoDisplay.
func Open(title string, w, h int) (Window, error) {
	return OpenWith(title, w, h, OpenOptions{})
}

// OpenWith is Open at a saved placement: o.X, o.Y are the content's top
// left in points from the primary screen's top left (fitted to a current
// screen), o.Maximized zooms the window (see ptypes/placement.go).
func OpenWith(title string, w, h int, o OpenOptions) (Window, error) {
	win, err := darwin.OpenWith(title, w, h, o)
	if err != nil {
		if errors.Is(err, darwin.ErrNoGUI) {
			return nil, errors.Join(ErrNoDisplay, err)
		}
		return nil, err
	}
	return win, nil
}

// RunMain runs fn while the native event loop owns the main thread, and
// returns when fn returns. Call it from main() and run the whole GUI
// (platform.Open, the event loop over Window.Events) inside fn:
//
//	func init() { runtime.LockOSThread() }
//	func main() { platform.RunMain(func() { ... ui.Run(cfg) ... }) }
//
// On macOS the Cocoa event loop ([NSApp run]) runs on the main thread
// and fn on another goroutine. On other systems RunMain just calls fn.
// Without a GUI session fn runs directly (headless modes keep working).
func RunMain(fn func()) { darwin.RunMain(fn) }
