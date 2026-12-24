package windows

import (
	"image"

	"browser/platform/internal/ptypes"
)

// Window placement (platform.OpenWith, platform.Placer): the portable
// part, tested on every OS. placement_windows.go has the Win32 calls.
//
// Placement coordinates are the client area's top left in screen device
// pixels. WINDOWPLACEMENT's rcNormalPosition is the outer frame in
// workspace coordinates: relative to the primary monitor's work area
// (they differ from screen coordinates when the taskbar is on the left or
// at the top).

// Win32 show commands and WINDOWPLACEMENT flags.
const (
	swShowMinimized       = 2
	swShowMaximized       = 3
	swMinimize            = 6
	swShowMinNoActive     = 7
	swForceMinimize       = 11
	wpfRestoreToMaximized = 2
)

// insetsFromAdjusted returns the frame extents from the rectangle that
// AdjustWindowRectEx made of the client rectangle (0, 0, 0, 0).
func insetsFromAdjusted(adj image.Rectangle) ptypes.Insets {
	return ptypes.Insets{Left: max(0, -adj.Min.X), Top: max(0, -adj.Min.Y), Right: max(0, adj.Max.X), Bottom: max(0, adj.Max.Y)}
}

// clientToFrame and frameToClient convert between the client rectangle
// and the outer frame.
func clientToFrame(c image.Rectangle, in ptypes.Insets) image.Rectangle {
	return image.Rect(c.Min.X-in.Left, c.Min.Y-in.Top, c.Max.X+in.Right, c.Max.Y+in.Bottom)
}

func frameToClient(f image.Rectangle, in ptypes.Insets) image.Rectangle {
	// (image.Rect would swap the corners of a frame smaller than its
	// extents)
	c := image.Rectangle{Min: image.Pt(f.Min.X+in.Left, f.Min.Y+in.Top), Max: image.Pt(f.Max.X-in.Right, f.Max.Y-in.Bottom)}
	if c.Dx() <= 0 || c.Dy() <= 0 {
		return image.Rectangle{Min: c.Min, Max: c.Min}
	}
	return c
}

// workspaceOffset is what turns workspace coordinates into screen
// coordinates: the top left of the primary monitor's work area relative
// to the monitor.
func workspaceOffset(primaryMon, primaryWork image.Rectangle) image.Point {
	if primaryWork.Empty() || primaryMon.Empty() {
		return image.Point{}
	}
	return primaryWork.Min.Sub(primaryMon.Min)
}

// fitClient fits a restored window's client rectangle into a monitor's
// work area. Only the top frame extent counts (the title bar must stay
// reachable): Windows 10 and 11 draw the side and bottom borders as
// invisible resize handles, and counting them would move a window the
// user put against a screen edge a few pixels at every start.
func fitClient(c, hint image.Rectangle, mons []ptypes.Monitor, in ptypes.Insets) image.Rectangle {
	return ptypes.FitRect(c, hint, mons, ptypes.Insets{Top: in.Top})
}

// placementFrom builds a Placement from a WINDOWPLACEMENT (show command,
// flags, rcNormalPosition in workspace coordinates), the workspace
// offset, the frame insets, whether the window is minimized and its
// monitor.
func placementFrom(showCmd, flags uint32, normalWS image.Rectangle, off image.Point, in ptypes.Insets, iconic bool, display image.Rectangle) ptypes.Placement {
	p := ptypes.Placement{Display: display}
	switch showCmd {
	case swShowMinimized, swMinimize, swShowMinNoActive, swForceMinimize:
		iconic = true
	}
	p.Minimized = iconic
	p.Maximized = showCmd == swShowMaximized || (iconic && flags&wpfRestoreToMaximized != 0)
	c := frameToClient(normalWS.Canon().Add(off), in)
	if c.Dx() > 0 && c.Dy() > 0 {
		p.W, p.H = c.Dx(), c.Dy()
		p.X, p.Y, p.HasPos = c.Min.X, c.Min.Y, true
	}
	return p
}
