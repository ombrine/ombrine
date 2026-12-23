package windows

import "image"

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
