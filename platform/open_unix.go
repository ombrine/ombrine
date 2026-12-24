//go:build !windows && !darwin && !(js && wasm)

package platform

import (
	"errors"
	"os"
	"strings"

	"browser/internal/androidenv"
	"browser/platform/wayland"
	"browser/platform/x11"
)

// Open creates a top-level window of the given client size.
//
// Backend selection: $BROWSER_PLATFORM=x11 or =wayland forces a backend.
// Otherwise Wayland is used when $WAYLAND_DISPLAY is set and the
// compositor accepts the connection, else X11 when $DISPLAY is set, else
// ErrNoDisplay. Under the Android app's Java shell
// ($OMBRINE_ANDROID_SOCK set) the window is the shell's surface
// (platform/android). On X11, w and h are device pixels; on Wayland they are
// logical pixels (the buffer is ScaleFactor times larger, see Scaler).
func Open(title string, w, h int) (Window, error) {
	return OpenWith(title, w, h, OpenOptions{})
}

// OpenWith is Open at a saved placement (placement.go): X11 honours the
// position and the maximized state, Wayland only the maximized state, the
// Android shell neither (its window is always fullscreen).
func OpenWith(title string, w, h int, o OpenOptions) (Window, error) {
	if androidenv.Active() {
		return openAndroid() // android_open_linux.go: the Android app's shell
	}
	switch strings.ToLower(os.Getenv("BROWSER_PLATFORM")) {
	case "x11":
		return openX11(title, w, h, o)
	case "wayland":
		return openWayland(title, w, h, o)
	case "", "auto":
	default:
		return nil, errors.New("platform: $BROWSER_PLATFORM must be x11 or wayland")
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		win, err := openWayland(title, w, h, o)
		if err == nil {
			return win, nil
		}
		if os.Getenv("DISPLAY") == "" {
			return nil, err
		}
	}
	if os.Getenv("DISPLAY") == "" {
		return nil, ErrNoDisplay
	}
	return openX11(title, w, h, o)
}

func openX11(title string, w, h int, o OpenOptions) (Window, error) {
	win, err := x11.OpenWith(title, w, h, o)
	if err != nil {
		return nil, err
	}
	return win, nil
}

func openWayland(title string, w, h int, o OpenOptions) (Window, error) {
	win, err := wayland.OpenWith(title, w, h, o)
	if err != nil {
		return nil, err
	}
	return win, nil
}
