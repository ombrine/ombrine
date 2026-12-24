package windows

import (
	"image"

	"browser/platform/internal/ptypes"
)

// fitToWork returns the outer window rectangle r shrunk to at most the
// monitor work area work (the screen minus the taskbar) and moved inside
// it, so a window opened larger than a small or highly scaled screen
// never hides its bottom edge behind the taskbar. An empty work area
// leaves r unchanged.
func fitToWork(r, work image.Rectangle) image.Rectangle {
	if work.Empty() || r.Empty() {
		return r
	}
	w := min(r.Dx(), work.Dx())
	h := min(r.Dy(), work.Dy())
	x := max(work.Min.X, min(r.Min.X, work.Max.X-w))
	y := max(work.Min.Y, min(r.Min.Y, work.Max.Y-h))
	return image.Rect(x, y, x+w, y+h)
}

// minimizedPos is where Windows parks a minimized window's rectangle.
const minimizedPos = -32000

// screenInfoFrom assembles a ScreenInfo from a monitor rectangle, its
// work area and the window's outer rectangle (physical pixels). An empty
// monitor reports nothing; an empty or out-of-monitor work area becomes
// the monitor; a minimized window's parked rectangle is no frame.
func screenInfoFrom(mon, work, frame image.Rectangle) (ptypes.ScreenInfo, bool) {
	if mon.Empty() {
		return ptypes.ScreenInfo{}, false
	}
	work = work.Intersect(mon)
	if work.Empty() {
		work = mon
	}
	if frame.Min.X <= minimizedPos || frame.Min.Y <= minimizedPos {
		frame = image.Rectangle{}
	}
	return ptypes.ScreenInfo{Monitor: mon, Work: work, Frame: frame.Canon()}, true
}
