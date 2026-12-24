package darwin

// Window placement (platform.OpenWith, platform.Placer): pure-Go state and
// coordinate helpers (no build tag, tested on every OS).
//
// Coordinates are points with the origin at the top left of the primary
// screen (Cocoa's are bottom-left, y up); X, Y are the top left of the
// window's content rect. Placement.W and H are points too, the units of
// the w, h of Open (Window.Size is device pixels: points times the
// backing scale).

import (
	"image"
	"math"
	"time"

	"browser/platform/internal/ptypes"
)

// placeSettle is how long after a zoom or full-screen transition starts
// (or ends) frame changes are not taken as the normal frame: AppKit
// animates them, and isZoomed is false until the animation ends.
const placeSettle = 1500 * time.Millisecond

// burstGap separates bursts of frame changes: an animation (or a drag)
// changes the frame more often than this.
const burstGap = 250 * time.Millisecond

// screenRects is an NSScreen's frame and visibleFrame (Cocoa coordinates).
type screenRects struct{ frame, visible Rect }

// rectOK reports whether a Cocoa rectangle is usable (finite, positive,
// within the window server's range).
func rectOK(r Rect) bool {
	for _, v := range []float64{r.X, r.Y, r.W, r.H} {
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) >= 1<<20 {
			return false
		}
	}
	return r.W > 0 && r.H > 0
}

// cocoaToTop converts a Cocoa rectangle to top-left points (rounded);
// primaryH is the primary screen's height.
func cocoaToTop(primaryH float64, r Rect) image.Rectangle {
	if !rectOK(r) || !(primaryH > 0 && primaryH < 1<<20) {
		return image.Rectangle{}
	}
	top := primaryH - (r.Y + r.H)
	x0, y0 := int(math.Round(r.X)), int(math.Round(top))
	return image.Rect(x0, y0, x0+int(math.Round(r.W)), y0+int(math.Round(r.H)))
}

// topToCocoa is the inverse of cocoaToTop.
func topToCocoa(primaryH float64, r image.Rectangle) Rect {
	return Rect{X: float64(r.Min.X), Y: primaryH - float64(r.Max.Y), W: float64(r.Dx()), H: float64(r.Dy())}
}

// placeMonitors converts the screens (the primary first, as
// [NSScreen screens] lists them) to FitRect monitors.
func placeMonitors(primaryH float64, scrs []screenRects) []ptypes.Monitor {
	var out []ptypes.Monitor
	for i, s := range scrs {
		b := cocoaToTop(primaryH, s.frame)
		if b.Empty() {
			continue
		}
		wk := cocoaToTop(primaryH, s.visible).Intersect(b)
		if wk.Empty() {
			wk = b
		}
		out = append(out, ptypes.Monitor{Bounds: b, Work: wk, Primary: i == 0})
	}
	return out
}

// openContentRect returns the Cocoa content rect of a window opened with
// o and a content size of cw×ch points, and whether it has a position
// (false: center the window). titleH is the frame's height above the
// content (the title bar).
func openContentRect(primaryH float64, scrs []screenRects, cw, ch int, o ptypes.OpenOptions, titleH float64) (Rect, bool) {
	if !o.HasPos || !(primaryH > 0 && primaryH < 1<<20) {
		return Rect{W: float64(cw), H: float64(ch)}, false
	}
	in := ptypes.Insets{}
	if titleH > 0 && titleH < 1024 {
		in.Top = int(math.Ceil(titleH))
	}
	mons := placeMonitors(primaryH, scrs)
	r := ptypes.FitRect(image.Rect(o.X, o.Y, o.X+cw, o.Y+ch), o.Display, mons, in)
	if len(mons) == 0 {
		return Rect{W: float64(cw), H: float64(ch)}, false
	}
	return topToCocoa(primaryH, r), true
}

// placeState tracks a window's placement (guarded by Window.mu).
type placeState struct {
	normal     image.Rectangle // content rect in the normal state, top-left points
	normalOK   bool
	hasPos     bool // normal has a real position (else only its size counts)
	zoomed     bool // isZoomed at the last update
	minimized  bool
	fullscreen bool // full screen, or a transition into or out of it
	fsZoomed   bool // zoomed before full screen
	display    image.Rectangle
	settleTo   time.Time // frame changes before this are animations
	// Zooming without windowShouldZoom:toFrame: (Window › Fill, tiling)
	// animates the frame through normal-looking sizes first: stable is
	// the normal frame before the last burst of changes, lastAt when
	// normal last changed, sawZoomed whether the last update was zoomed.
	stable    image.Rectangle
	stableOK  bool
	lastAt    time.Time
	sawZoomed bool
}

// observe records the window's state after a frame or state change:
// content is its content rect (top-left points), display its screen's
// frame. The content rect becomes the normal frame unless the window is
// zoomed, minimized, full screen or animating.
func (p *placeState) observe(content, display image.Rectangle, zoomed, minimized, fullscreen bool, now time.Time) {
	if !display.Empty() {
		p.display = display
	}
	p.minimized = minimized
	if !fullscreen && !p.fullscreen && !minimized {
		p.zoomed = zoomed // (kept while minimized: isZoomed may not tell)
	}
	p.fullscreen = fullscreen
	if zoomed && !p.sawZoomed && !fullscreen && !minimized && p.stableOK && now.Sub(p.lastAt) < burstGap {
		p.normal = p.stable // the burst just before was the zoom animation
	}
	if !minimized && !fullscreen {
		p.sawZoomed = zoomed
	}
	if zoomed || minimized || fullscreen || now.Before(p.settleTo) || content.Empty() {
		return
	}
	if p.normalOK && (p.lastAt.IsZero() || now.Sub(p.lastAt) >= burstGap) {
		p.stable, p.stableOK = p.normal, true
	}
	p.normal, p.normalOK, p.hasPos = content, true, true
	p.lastAt = now
}

// setNormal records content as the normal frame whatever the state (a
// window just placed at its normal frame: one filling the visible frame
// already counts as zoomed).
func (p *placeState) setNormal(content image.Rectangle) {
	if !content.Empty() {
		p.normal, p.normalOK, p.hasPos = content, true, true
		p.lastAt = time.Time{}
	}
}

// zoomStarting is windowShouldZoom:toFrame: (the window is about to zoom
// or unzoom): an unzoomed window's current frame is its normal frame;
// the animation that follows is ignored.
func (p *placeState) zoomStarting(content image.Rectangle, zoomedNow bool, now time.Time) {
	if !zoomedNow && !p.fullscreen && !p.minimized && !content.Empty() {
		p.normal, p.normalOK, p.hasPos = content, true, true
	}
	p.lastAt = time.Time{} // the normal frame is known: no burst to undo
	p.zoomed = !zoomedNow
	p.settleTo = now.Add(placeSettle)
}

// fullscreenStarting is windowWillEnterFullScreen: and
// windowWillExitFullScreen:.
func (p *placeState) fullscreenStarting(entering, zoomedNow bool, now time.Time) {
	if entering && !p.fullscreen {
		p.fsZoomed = zoomedNow || p.zoomed
	}
	p.fullscreen = true
	p.settleTo = now.Add(placeSettle)
}

// fullscreenEnded is windowDidExitFullScreen: (and a failed entry).
func (p *placeState) fullscreenEnded(now time.Time) {
	if p.fullscreen {
		p.zoomed = p.fsZoomed
	}
	p.fullscreen = false
	p.settleTo = now.Add(placeSettle)
}

// placement returns the platform placement; false when nothing is known.
func (p *placeState) placement() (ptypes.Placement, bool) {
	if !p.normalOK {
		return ptypes.Placement{}, false
	}
	out := ptypes.Placement{
		W: p.normal.Dx(), H: p.normal.Dy(),
		Maximized: p.zoomed, Minimized: p.minimized, Fullscreen: p.fullscreen, Display: p.display,
	}
	if p.fullscreen {
		out.Maximized = p.fsZoomed
	}
	if p.hasPos {
		out.X, out.Y, out.HasPos = p.normal.Min.X, p.normal.Min.Y, true
	}
	return out, true
}
