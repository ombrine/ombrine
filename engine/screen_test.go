package engine

import (
	"image"
	"sync"
	"testing"

	"browser/platform"
	"browser/webapi"
)

func TestScreenToCSS(t *testing.T) {
	si := platform.ScreenInfo{Monitor: image.Rect(0, 0, 1920, 1080), Work: image.Rect(0, 0, 1920, 1008),
		Frame: image.Rect(-11, -11, 1931, 1019)} // maximized at 150%: invisible borders outside
	got, ok := screenToCSS(si, 1.5)
	want := webapi.ScreenInfo{Width: 1280, Height: 720, AvailWidth: 1280, AvailHeight: 672,
		HasFrame: true, OuterWidth: 1295, OuterHeight: 687, ScreenX: -7, ScreenY: -7}
	if !ok || got != want {
		t.Fatalf("got %+v %v, want %+v", got, ok, want)
	}
	// second monitor left of the primary, left taskbar, no frame, odd zoom
	got, ok = screenToCSS(platform.ScreenInfo{Monitor: image.Rect(-2560, 0, 0, 1440), Work: image.Rect(-2500, 0, 0, 1440)}, 2)
	want = webapi.ScreenInfo{Width: 1280, Height: 720, AvailLeft: -1250, AvailWidth: 1250, AvailHeight: 720}
	if !ok || got != want {
		t.Fatalf("got %+v %v, want %+v", got, ok, want)
	}
	// work area outside the monitor: the monitor; bad dpr: 1
	got, ok = screenToCSS(platform.ScreenInfo{Monitor: image.Rect(0, 0, 1366, 768), Work: image.Rect(5000, 0, 5100, 10)}, 0)
	if !ok || got.AvailWidth != 1366 || got.AvailHeight != 768 || got.Width != 1366 {
		t.Fatalf("got %+v", got)
	}
	if _, ok := screenToCSS(platform.ScreenInfo{}, 1); ok {
		t.Fatal("empty monitor reported")
	}
}

func TestPageScreen(t *testing.T) {
	var mu sync.Mutex
	si := platform.ScreenInfo{Monitor: image.Rect(0, 0, 1920, 1080), Work: image.Rect(0, 0, 1920, 1008),
		Frame: image.Rect(312, 132, 1608, 948)}
	tp := newWebPage(t, func(c *Config) {
		c.DPR = 1.5
		c.Screen = func() (platform.ScreenInfo, bool) { mu.Lock(); defer mu.Unlock(); return si, true }
	})
	s := newServer(t, map[string]string{"/p": `<!doctype html><style>#b{width:10px;height:10px}
@media (device-width: 1280px) { #b { width: 50px } }
@media (min-device-width: 1300px) { #b { width: 70px } }</style><div id=b></div>
<script>window.changes = 0; screen.onchange = function(){ changes++ }</script>`})
	tp.load(s.URL + "/p")
	wantJS(t, tp, `[screen.width, screen.height, screen.availWidth, screen.availHeight].join()`, `"1280,720,1280,672"`)
	wantJS(t, tp, `[outerWidth, outerHeight, screenX, screenY].join()`, `"864,544,208,88"`)
	wantJS(t, tp, `document.getElementById('b').offsetWidth`, `50`)
	// a window move needs no notification
	mu.Lock()
	si.Frame = si.Frame.Add(image.Pt(150, 0))
	mu.Unlock()
	wantJS(t, tp, `screenX`, `308`)
	// moved to a 2560x1440 monitor at the right
	mu.Lock()
	si = platform.ScreenInfo{Monitor: image.Rect(1920, 0, 4480, 1440), Work: image.Rect(1920, 0, 4480, 1440), Frame: image.Rect(2000, 100, 3296, 916)}
	mu.Unlock()
	tp.ScreenChanged()
	tp.idle()
	wantJS(t, tp, `[screen.width, screen.availLeft, changes].join()`, `"1707,1280,1"`)
	wantJS(t, tp, `document.getElementById('b').offsetWidth`, `70`)
}
