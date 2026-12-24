package platform

import (
	"image"

	"browser/platform/internal/ptypes"
)

// Window placement (ptypes/placement.go): OpenWith opens a window at a
// saved placement, Placer reports a window's placement for saving.
type (
	OpenOptions = ptypes.OpenOptions
	Placement   = ptypes.Placement
	Placer      = ptypes.Placer
	Monitor     = ptypes.Monitor
	Insets      = ptypes.Insets
	// WindowStateEvent: the window was minimized or fully hidden, or
	// shown again.
	WindowStateEvent = ptypes.WindowStateEvent
)

const (
	MinRestoreW = ptypes.MinRestoreW
	MinRestoreH = ptypes.MinRestoreH
)

// FitRect fits a restored window's client rectangle into the work area
// of one of mons (see ptypes.FitRect).
func FitRect(r, hint image.Rectangle, mons []Monitor, in Insets) image.Rectangle {
	return ptypes.FitRect(r, hint, mons, in)
}
