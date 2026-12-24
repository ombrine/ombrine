package ptypes

import "image"

// Window placement: the state the ui saves when a window closes and
// restores when it opens one again (Chromium's window placement): the
// window's normal (restored) bounds, whether it is maximized and the
// display it is on.
//
// Coordinates are the backend's screen coordinates, saved and given back
// as they are: device pixels with the origin at the top left of the
// primary monitor on X11 and Windows, points with that origin on macOS.
// Wayland has no global coordinates: HasPos is always false there.
// Sizes are in the units of the w, h given to Open (device pixels on X11
// and Windows, logical pixels on Wayland, points on macOS), which may
// differ from those of Window.Size.

// OpenOptions is the initial placement of a new top-level window
// (platform.OpenWith). The zero value is a plain Open.
type OpenOptions struct {
	// X, Y are the top left of the window's client area, when HasPos.
	X, Y   int
	HasPos bool
	// Maximized opens the window maximized; the w, h given to OpenWith
	// (and X, Y) are still its normal bounds, used when it is restored.
	Maximized bool
	// Display is the bounds of the monitor the window was on (from
	// Placement.Display; empty when unknown). It picks the monitor when
	// X, Y is on none of the current ones.
	Display image.Rectangle
}

// Placement is a top-level window's current placement (Placer).
type Placement struct {
	// W, H are the client size of the window's normal state, in the
	// units of the w, h of Open: its current size unless it is
	// maximized, minimized or fullscreen, else the size it had (or opened
	// at) before.
	W, H int
	// X, Y are the top left of the client area in the normal state, when
	// the window system reports it (HasPos).
	X, Y   int
	HasPos bool
	// Maximized: the window is maximized (when Fullscreen: it was
	// maximized before going fullscreen; when Minimized: it was maximized
	// before being minimized).
	Maximized bool
	// Minimized and Fullscreen report those states (they are not restored).
	Minimized, Fullscreen bool
	// Display is the bounds of the monitor the window is on (empty when
	// unknown).
	Display image.Rectangle
}

// Placer is optionally implemented by windows that report their
// placement. ok is false when nothing is known (the window is closed).
type Placer interface {
	Placement() (p Placement, ok bool)
}

// Monitor is a display for FitRect: its bounds and work area (the bounds
// minus taskbars, docks and panels; Work = Bounds when unknown).
type Monitor struct {
	Bounds, Work image.Rectangle
	Primary      bool
}

// Frame extents of a window around its client area (title bar and
// borders), for FitRect.
type Insets struct{ Left, Top, Right, Bottom int }

// Minimum size of a restored window's client area (clamped to the work
// area when that is smaller).
const (
	MinRestoreW = 200
	MinRestoreH = 150
)

// FitRect returns the client rectangle r moved and shrunk so that the
// window (r plus its frame in) lies inside the work area of one of mons,
// as Chromium does for a restored window: the monitor whose work area
// shares the largest area with the window, else the one whose bounds
// equal hint (the saved Display), else the primary, else the first. The
// size is at least MinRestoreW×MinRestoreH (unless the work area is
// smaller) and at most the work area minus the frame. Without monitors r
// only gets its size bounded. Hostile values (huge, negative, inverted)
// give a rectangle inside the chosen work area.
func FitRect(r image.Rectangle, hint image.Rectangle, mons []Monitor, in Insets) image.Rectangle {
	const lim = 1 << 20
	clampI := func(v, lo, hi int) int { return max(lo, min(v, hi)) }
	in.Left, in.Top = clampI(in.Left, 0, 1024), clampI(in.Top, 0, 1024)
	in.Right, in.Bottom = clampI(in.Right, 0, 1024), clampI(in.Bottom, 0, 1024)
	r = r.Canon()
	x, y := clampI(r.Min.X, -lim, lim), clampI(r.Min.Y, -lim, lim)
	w, h := clampI(r.Dx(), 1, lim), clampI(r.Dy(), 1, lim)
	frame := image.Rect(x-in.Left, y-in.Top, x+w+in.Right, y+h+in.Bottom)

	pick, best := -1, 0
	for i, m := range mons {
		wk := m.Work.Intersect(m.Bounds)
		if wk.Empty() {
			wk = m.Bounds
		}
		if wk.Empty() {
			continue
		}
		if is := wk.Intersect(frame); !is.Empty() && is.Dx()*is.Dy() > best {
			pick, best = i, is.Dx()*is.Dy()
		}
	}
	if pick < 0 && !hint.Empty() {
		for i, m := range mons {
			if m.Bounds == hint && !m.Bounds.Empty() {
				pick = i
				break
			}
		}
	}
	if pick < 0 {
		for i, m := range mons {
			if m.Primary && !m.Bounds.Empty() {
				pick = i
				break
			}
		}
	}
	if pick < 0 {
		for i, m := range mons {
			if !m.Bounds.Empty() {
				pick = i
				break
			}
		}
	}
	if pick < 0 {
		w, h = max(w, MinRestoreW), max(h, MinRestoreH)
		return image.Rect(x, y, x+w, y+h)
	}
	m := mons[pick]
	wk := m.Work.Intersect(m.Bounds)
	if wk.Empty() {
		wk = m.Bounds
	}
	if in.Left+in.Right+1 > wk.Dx() {
		in.Left, in.Right = 0, 0
	}
	if in.Top+in.Bottom+1 > wk.Dy() {
		in.Top, in.Bottom = 0, 0
	}
	maxW := max(1, wk.Dx()-in.Left-in.Right)
	maxH := max(1, wk.Dy()-in.Top-in.Bottom)
	w = min(max(w, MinRestoreW), maxW)
	h = min(max(h, MinRestoreH), maxH)
	if best == 0 && hint != m.Bounds && !hint.Empty() {
		// the saved display is gone: keep the offset within it when it
		// fits, as if the monitor had moved
		x, y = wk.Min.X+(x-hint.Min.X), wk.Min.Y+(y-hint.Min.Y)
	}
	x = clampI(x, wk.Min.X+in.Left, wk.Max.X-in.Right-w)
	y = clampI(y, wk.Min.Y+in.Top, wk.Max.Y-in.Bottom-h)
	return image.Rect(x, y, x+w, y+h)
}

// WindowStateEvent reports that the window became hidden (minimized,
// iconified, or fully covered where the window system says so: macOS
// occlusion, the Wayland "suspended" state) or visible again. The ui
// treats a hidden window's tab as a background tab (timer throttling).
type WindowStateEvent struct {
	Hidden bool
}

func (WindowStateEvent) isEvent() {}
