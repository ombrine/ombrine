//go:build windows

package platform

import "browser/platform/windows"

// Open creates a top-level Win32 window whose client area is w×h device
// pixels (the process is per-monitor DPI aware; see Scaler).
func Open(title string, w, h int) (Window, error) {
	return OpenWith(title, w, h, OpenOptions{})
}

// OpenWith is Open at a saved placement: the client area's top left at
// o.X, o.Y (screen device px), fitted into a monitor's work area, and
// maximized with SetWindowPlacement when o.Maximized.
func OpenWith(title string, w, h int, o OpenOptions) (Window, error) {
	win, err := windows.OpenWith(title, w, h, o)
	if err != nil {
		return nil, err
	}
	return win, nil
}
