//go:build !linux

package wayland

import (
	"errors"
	"image"

	"browser/platform/internal/ptypes"
)

// Window is unavailable on this operating system.
type Window struct{}

var errUnsupported = errors.New("wayland: only supported on Linux")

// Open always fails on this operating system.
func Open(title string, w, h int) (*Window, error) { return nil, errUnsupported }

// OpenWith always fails on this operating system.
func OpenWith(title string, w, h int, o ptypes.OpenOptions) (*Window, error) {
	return nil, errUnsupported
}

// OpenDisplay always fails on this operating system.
func OpenDisplay(display, title string, w, h int) (*Window, error) { return nil, errUnsupported }

func (*Window) Size() (int, int)                           { return 0, 0 }
func (*Window) Present(*image.RGBA, image.Rectangle) error { return errUnsupported }
func (*Window) SetTitle(string)                            {}
func (*Window) SetCursor(ptypes.Cursor)                    {}
func (*Window) Events() <-chan ptypes.Event                { return nil }
func (*Window) Close() error                               { return nil }
