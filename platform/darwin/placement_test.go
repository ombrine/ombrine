package darwin

// Window placement logic (no build tag): runs on every OS.

import (
	"image"
	"math"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

func TestCocoaTopRoundTrip(t *testing.T) {
	// 1440x900 primary; a window content 800x600 whose top is 100 pt
	// below the screen top
	c := Rect{X: 50, Y: 900 - 100 - 600, W: 800, H: 600}
	r := cocoaToTop(900, c)
	if r != image.Rect(50, 100, 850, 700) {
		t.Fatalf("cocoaToTop = %v", r)
	}
	if back := topToCocoa(900, r); back != c {
		t.Fatalf("topToCocoa = %+v", back)
	}
	// a screen above the primary one has negative top coordinates
	if r := cocoaToTop(900, Rect{0, 900, 1920, 1080}); r != image.Rect(0, -1080, 1920, 0) {
		t.Fatalf("upper screen = %v", r)
	}
	for _, bad := range []Rect{{W: 0, H: 10}, {W: math.NaN(), H: 1}, {X: math.Inf(1), W: 1, H: 1}, {W: 1 << 21, H: 1}} {
		if r := cocoaToTop(900, bad); !r.Empty() {
			t.Fatalf("bad %+v gave %v", bad, r)
		}
	}
	if r := cocoaToTop(math.NaN(), c); !r.Empty() {
		t.Fatalf("NaN primary height gave %v", r)
	}
}

func TestOpenContentRect(t *testing.T) {
	scrs := []screenRects{
		{frame: Rect{0, 0, 1440, 900}, visible: Rect{0, 70, 1440, 805}},        // menu bar 25, Dock 70
		{frame: Rect{1440, 0, 1920, 1080}, visible: Rect{1440, 0, 1920, 1055}}, // right of it
	}
	// no position: centered, size kept
	if r, ok := openContentRect(900, scrs, 800, 600, ptypes.OpenOptions{}, 28); ok || r.W != 800 || r.H != 600 {
		t.Fatalf("no pos: %+v %v", r, ok)
	}
	// a position on the second screen is kept
	o := ptypes.OpenOptions{X: 1600, Y: 200, HasPos: true}
	r, ok := openContentRect(900, scrs, 800, 600, o, 28)
	if !ok || cocoaToTop(900, r) != image.Rect(1600, 200, 2400, 800) {
		t.Fatalf("second screen: %+v -> %v", r, cocoaToTop(900, r))
	}
	// under the menu bar: moved down so the title bar is visible
	o = ptypes.OpenOptions{X: 100, Y: 0, HasPos: true}
	r, _ = openContentRect(900, scrs, 800, 600, o, 28)
	if got := cocoaToTop(900, r); got.Min.Y != 25+28 || got.Min.X != 100 || got.Dx() != 800 {
		t.Fatalf("menu bar: %v", got)
	}
	// saved on a monitor that is gone: back on a current screen, shrunk
	// to its visible frame
	o = ptypes.OpenOptions{X: 5000, Y: 3000, HasPos: true, Display: image.Rect(4000, 2000, 7840, 4160)}
	r, _ = openContentRect(900, scrs[:1], 3000, 2000, o, 28)
	got := cocoaToTop(900, r)
	if work := image.Rect(0, 25, 1440, 830); !got.In(work) || got.Min.Y < 25+28 {
		t.Fatalf("gone monitor: %v", got)
	}
	// hostile values stay on screen
	o = ptypes.OpenOptions{X: -1 << 30, Y: 1 << 30, HasPos: true}
	r, _ = openContentRect(900, scrs, 1<<30, 1, o, 1e300)
	if got := cocoaToTop(900, r); got.Empty() || !got.In(image.Rect(0, 0, 3360, 1080)) {
		t.Fatalf("hostile: %v", got)
	}
	// no screens: centered
	if _, ok := openContentRect(900, nil, 800, 600, ptypes.OpenOptions{X: 1, Y: 1, HasPos: true}, 28); ok {
		t.Fatal("no screens gave a position")
	}
}

func TestPlaceState(t *testing.T) {
	var p placeState
	now := time.Unix(1000, 0)
	if _, ok := p.placement(); ok {
		t.Fatal("empty state known")
	}
	disp := image.Rect(0, 0, 1440, 900)
	normal := image.Rect(100, 100, 900, 700)
	p.observe(normal, disp, false, false, false, now)
	got, ok := p.placement()
	want := ptypes.Placement{W: 800, H: 600, X: 100, Y: 100, HasPos: true, Display: disp}
	if !ok || got != want {
		t.Fatalf("normal: %+v", got)
	}

	// a window placed filling the visible frame counts as zoomed but
	// its frame is the normal one
	var q placeState
	q.observe(image.Rect(0, 0, 3000, 2000), disp, false, false, false, now)
	q.observe(image.Rect(0, 25, 1440, 830), disp, true, false, false, now)
	q.setNormal(image.Rect(0, 25, 1440, 830))
	if g, _ := q.placement(); g.W != 1440 || g.Y != 25 || !g.Maximized {
		t.Fatalf("placed filling: %+v", g)
	}

	// Window › Fill: animated without windowShouldZoom:toFrame:, the
	// frames before isZoomed turns true are not normal
	var f placeState
	t0 := time.Unix(5000, 0)
	f.observe(normal, disp, false, false, false, t0)
	f.observe(image.Rect(120, 100, 920, 700), disp, false, false, false, t0.Add(10*time.Second)) // a move
	for i := 1; i <= 5; i++ {
		f.observe(image.Rect(120-20*i, 100-15*i, 920+100*i, 700+20*i), disp, false, false, false, t0.Add(20*time.Second+time.Duration(i)*16*time.Millisecond))
	}
	f.observe(image.Rect(0, 25, 1440, 830), disp, true, false, false, t0.Add(20*time.Second+100*time.Millisecond))
	if g, _ := f.placement(); !g.Maximized || g.X != 120 || g.W != 800 {
		t.Fatalf("fill: %+v", g)
	}
	// a resize long before zooming stays
	f.observe(image.Rect(120, 100, 920, 700), disp, false, false, false, t0.Add(30*time.Second))
	f.observe(image.Rect(120, 100, 1020, 760), disp, false, false, false, t0.Add(40*time.Second))
	f.observe(image.Rect(0, 25, 1440, 830), disp, true, false, false, t0.Add(45*time.Second))
	if g, _ := f.placement(); !g.Maximized || g.W != 900 || g.H != 660 {
		t.Fatalf("resize then zoom: %+v", g)
	}

	// zoom: the animation frames and the zoomed frame are not normal
	now = now.Add(time.Second)
	p.zoomStarting(normal, false, now)
	p.observe(image.Rect(50, 60, 1200, 800), disp, false, false, false, now.Add(100*time.Millisecond))
	p.observe(image.Rect(0, 25, 1440, 830), disp, true, false, false, now.Add(300*time.Millisecond))
	got, _ = p.placement()
	if !got.Maximized || got.W != 800 || got.X != 100 {
		t.Fatalf("zoomed: %+v", got)
	}
	// a move while zoomed, long after: still not normal
	p.observe(image.Rect(10, 25, 1450, 830), disp, true, false, false, now.Add(5*time.Second))
	if got, _ = p.placement(); got.X != 100 || !got.Maximized {
		t.Fatalf("zoomed move: %+v", got)
	}

	// full screen from zoomed: reports maximized and the normal frame
	now = now.Add(10 * time.Second)
	p.fullscreenStarting(true, true, now)
	p.observe(disp, disp, true, false, true, now.Add(time.Second))
	got, _ = p.placement()
	if !got.Fullscreen || !got.Maximized || got.W != 800 {
		t.Fatalf("fullscreen: %+v", got)
	}
	p.fullscreenEnded(now.Add(2 * time.Second))
	p.observe(image.Rect(0, 25, 1440, 830), disp, true, false, false, now.Add(2100*time.Millisecond))
	got, _ = p.placement()
	if got.Fullscreen || !got.Maximized || got.W != 800 {
		t.Fatalf("after fullscreen: %+v", got)
	}

	// unzoom, then resize: the new frame is normal once settled
	now = now.Add(10 * time.Second)
	p.zoomStarting(image.Rect(0, 25, 1440, 830), true, now)
	p.observe(normal, disp, false, false, false, now.Add(200*time.Millisecond))
	got, _ = p.placement()
	if got.Maximized || got.W != 800 {
		t.Fatalf("unzoomed: %+v", got)
	}
	p.observe(image.Rect(120, 130, 1120, 830), disp, false, false, false, now.Add(3*time.Second))
	got, _ = p.placement()
	if got.W != 1000 || got.H != 700 || got.X != 120 || got.Y != 130 {
		t.Fatalf("resized: %+v", got)
	}

	// minimized: reported, the normal frame kept
	p.observe(image.Rect(0, 0, 10, 10), disp, false, true, false, now.Add(4*time.Second))
	got, _ = p.placement()
	if !got.Minimized || got.W != 1000 {
		t.Fatalf("minimized: %+v", got)
	}

	// full screen from normal: comes back as normal
	now = now.Add(10 * time.Second)
	p.observe(image.Rect(120, 130, 1120, 830), disp, false, false, false, now)
	p.fullscreenStarting(true, false, now)
	p.observe(disp, disp, true, false, true, now.Add(time.Second))
	got, _ = p.placement()
	if !got.Fullscreen || got.Maximized || got.W != 1000 {
		t.Fatalf("fullscreen from normal: %+v", got)
	}
}
