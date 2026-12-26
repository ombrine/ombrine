package engine

import (
	"image"
	"math"
	"runtime"
	"strconv"
	"sync"
	"testing"

	"browser/netload"
	"browser/platform"
)

func TestParseViewportMeta(t *testing.T) {
	for _, c := range []struct {
		in   string
		want viewportMeta
	}{
		{"", viewportMeta{}},
		{"width=device-width, initial-scale=1", viewportMeta{Width: vpDeviceWidth, InitialScale: 1}},
		{"WIDTH = DEVICE-WIDTH ; Initial-Scale = 1.0", viewportMeta{Width: vpDeviceWidth, InitialScale: 1}},
		{"width=600px,height=device-height", viewportMeta{Width: 600, Height: vpDeviceHeight}},
		{"width=0", viewportMeta{}},
		{"width=-5", viewportMeta{}},
		{"width=99999", viewportMeta{Width: maxLayoutWidth}},
		{"width=0.5", viewportMeta{Width: 1}},
		{"width=abc", viewportMeta{}},
		{"initial-scale=20,minimum-scale=0.01,maximum-scale=yes", viewportMeta{InitialScale: 10, MinScale: 0.1, MaxScale: 1}},
		{"maximum-scale=device-width", viewportMeta{MaxScale: 10}},
		{"initial-scale=-1", viewportMeta{}},
		{"initial-scale=.5", viewportMeta{InitialScale: 0.5}},
		{"initial-scale=1.", viewportMeta{InitialScale: 1}},
		{"user-scalable=no", viewportMeta{UserScalable: true}},
		{"user-scalable=0", viewportMeta{UserScalable: true}},
		{"user-scalable=yes", viewportMeta{UserScalable: true, Scalable: true}},
		{"user-scalable=2", viewportMeta{UserScalable: true, Scalable: true}},
		{"user-scalable=-1", viewportMeta{UserScalable: true, Scalable: true}},
		{"interactive-widget=resizes-content", viewportMeta{Widget: widgetResizesContent}},
		{"interactive-widget=bogus", viewportMeta{}},
		{"viewport-fit=cover", viewportMeta{ViewportFitCover: true}},
		{"a==b,,;; width==320", viewportMeta{}},
		{"width=1e3", viewportMeta{Width: 1}},
		{"width", viewportMeta{}},
		{"=,=,=", viewportMeta{}},
		{"width=device-width initial-scale=2", viewportMeta{Width: vpDeviceWidth, InitialScale: 2}},
	} {
		if got := parseViewportMeta(c.in); got != c.want {
			t.Errorf("%q: got %+v, want %+v", c.in, got, c.want)
		}
	}
}

func TestResolveViewport(t *testing.T) {
	const dw, dh = 400.0, 800.0
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
	for _, c := range []struct {
		meta                  string
		has                   bool
		layoutW, init, mn, mx float64
		scalable              bool
	}{
		{"", false, 980, dw / 980, dw / 980, 5, true},
		{"width=device-width, initial-scale=1", true, 400, 1, 1, 5, true},
		{"width=device-width", true, 400, 1, 1, 5, true},
		{"initial-scale=1", true, 400, 1, 1, 5, true},
		{"initial-scale=2", true, 200, 2, 2, 5, true}, // extend-to-zoom: 400 / 2
		{"initial-scale=0.5", true, 800, 0.5, 0.5, 5, true},
		{"width=320, initial-scale=1", true, 400, 1, 1, 5, true}, // grows to fill the screen
		{"width=1200", true, 1200, dw / 1200, dw / 1200, 5, true},
		{"width=200", true, 200, 2, 2, 5, true},
		{"width=device-width, user-scalable=no", true, 400, 1, 1, 1, false},
		{"width=device-width, maximum-scale=1", true, 400, 1, 1, 1, false},
		{"width=device-width, minimum-scale=2, maximum-scale=3", true, 400, 2, 2, 3, true},
		{"width=device-width, maximum-scale=0.5", true, 400, 1, 1, 1, false},
		{"height=device-height", true, 400, 1, 1, 5, true},
		{"user-scalable=yes", true, 980, dw / 980, dw / 980, 5, true},
		{"width=device-height", true, 800, 0.5, 0.5, 5, true},
	} {
		sp := resolveViewport(parseViewportMeta(c.meta), c.has, dw, dh)
		if !near(sp.LayoutW, c.layoutW) || !near(sp.Initial, c.init) || !near(sp.Min, c.mn) || !near(sp.Max, c.mx) || sp.Scalable != c.scalable {
			t.Errorf("%q: got %+v, want w=%v init=%v min=%v max=%v scalable=%v", c.meta, sp, c.layoutW, c.init, c.mn, c.mx, c.scalable)
		}
	}
	// a screen wider than 980 px lays a page without a meta out at its width
	if sp := resolveViewport(viewportMeta{}, false, 1280, 800); sp.LayoutW != 1280 || sp.Initial != 1 {
		t.Errorf("wide screen: %+v", sp)
	}
}

func FuzzParseViewportMeta(f *testing.F) {
	for _, s := range []string{"width=device-width, initial-scale=1", "width=600px;user-scalable=no", "initial-scale=.5 maximum-scale=device-height",
		"a==b", "minimum-scale=10,maximum-scale=0.1", "width=1e308", "interactive-widget=resizes-content,viewport-fit=cover"} {
		f.Add(s, 412.0, 915.0)
	}
	f.Fuzz(func(t *testing.T, s string, dw, dh float64) {
		m := parseViewportMeta(s)
		for _, has := range []bool{false, true} {
			sp := resolveViewport(m, has, dw, dh)
			for _, v := range []float64{sp.LayoutW, sp.Initial, sp.Min, sp.Max} {
				if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
					t.Fatalf("%q %v %v: bad value in %+v", s, dw, dh, sp)
				}
			}
			if sp.LayoutW < minLayoutWidth || sp.LayoutW > maxLayoutWidth+1e5 {
				t.Fatalf("%q: layout width %v", s, sp.LayoutW)
			}
			if !(sp.Min <= sp.Initial+1e-9 && sp.Initial <= sp.Max+1e-9) {
				t.Fatalf("%q %v %v: scales out of order %+v", s, dw, dh, sp)
			}
		}
	})
}

// mobilePage is a page on a 1080×2000 device px phone screen at DPR 2.5
// (432×800 CSS px).
func mobilePage(t *testing.T, mobile bool, frames *vvFrameLog) *testPage {
	return newWebPage(t, func(c *Config) {
		c.Width, c.Height, c.DPR = 1080, 2000, 2.5
		c.MobileViewport = mobile
		if frames != nil {
			c.OnFrame = frames.add
		}
	})
}

type vvFrameLog struct {
	mu   sync.Mutex
	last image.Rectangle
	n    int
}

func (f *vvFrameLog) add(img *image.RGBA, dirty image.Rectangle) {
	f.mu.Lock()
	f.last = img.Rect
	f.n++
	f.mu.Unlock()
}

func (f *vvFrameLog) rect() image.Rectangle {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last
}

const vpProbe = `<style>body{margin:0} #b{height:10px} @media (max-width: 500px) { #b { height: 20px } }</style><div id=b></div>`

func TestMobileViewportDefault980(t *testing.T) {
	tp := mobilePage(t, true, nil)
	s := newServer(t, map[string]string{"/p": `<!doctype html>` + vpProbe + `<p style="width:100%" id=w>x</p>`})
	tp.load(s.URL + "/p")
	wantJS(t, tp, `innerWidth`, `980`)
	wantJS(t, tp, `document.getElementById('w').offsetWidth`, `980`)
	wantJS(t, tp, `document.getElementById('b').offsetHeight`, `10`)
	wantJS(t, tp, `devicePixelRatio`, `2.5`)
	wantJS(t, tp, `Math.round(visualViewport.scale*1000)`, strconv.Itoa(int(math.Round(432.0/980*1000))))
	wantJS(t, tp, `matchMedia('(min-width: 979.9px) and (max-width: 980.1px)').matches`, `true`)
	if sc, mn, mx := tp.PageScale(); math.Abs(sc-432.0/980) > 1e-3 || math.Abs(mn-sc) > 1e-9 || mx <= sc {
		t.Errorf("PageScale = %v %v %v", sc, mn, mx)
	}
}

func TestMobileViewportDeviceWidth(t *testing.T) {
	frames := &vvFrameLog{}
	tp := mobilePage(t, true, frames)
	s := newServer(t, map[string]string{"/p": `<!doctype html><meta name=viewport content="width=device-width, initial-scale=1">` + vpProbe})
	tp.load(s.URL + "/p")
	wantJS(t, tp, `innerWidth`, `432`)
	wantJS(t, tp, `document.getElementById('b').offsetHeight`, `20`)
	wantJS(t, tp, `visualViewport.scale`, `1`)
	if r := frames.rect(); r != image.Rect(0, 0, 1080, 2000) {
		t.Errorf("frame %v", r)
	}
	// rotation: the device width follows
	tp.SendInput(platform.ResizeEvent{W: 2000, H: 1080})
	tp.idle()
	wantJS(t, tp, `innerWidth`, `800`)
	wantJS(t, tp, `document.getElementById('b').offsetHeight`, `10`)
	// navigating to a page without a meta viewport: 980 again
	s2 := newServer(t, map[string]string{"/q": `<!doctype html>` + vpProbe})
	tp.load(s2.URL + "/q")
	wantJS(t, tp, `innerWidth`, `980`)
}

func TestMobileViewportOffOnDesktop(t *testing.T) {
	tp := mobilePage(t, false, nil)
	s := newServer(t, map[string]string{"/p": `<!doctype html><meta name=viewport content="width=device-width">` + vpProbe})
	tp.load(s.URL + "/p")
	wantJS(t, tp, `innerWidth`, `432`) // 1080 / 2.5 with or without the meta
	wantJS(t, tp, `visualViewport.scale`, `1`)
	s2 := newServer(t, map[string]string{"/q": `<!doctype html>` + vpProbe})
	tp.load(s2.URL + "/q")
	wantJS(t, tp, `innerWidth`, `432`)
	tp.PinchZoom(2, 0, 0) // no effect
	tp.PinchEnd()
	tp.idle()
	wantJS(t, tp, `innerWidth`, `432`)
}

func TestMobileViewportPinch(t *testing.T) {
	frames := &vvFrameLog{}
	tp := mobilePage(t, true, frames)
	s := newServer(t, map[string]string{"/p": `<!doctype html>` + vpProbe + `<div style="height:5000px"></div>
<script>var vvr = 0, vvs = 0; visualViewport.onresize = function(){ vvr++ }; visualViewport.onscroll = function(){ vvs++ }</script>`})
	tp.load(s.URL + "/p")
	tp.PinchZoom(1.5, 540, 1000)
	tp.PinchZoom(4.0/3, 540, 1000) // 2× in all
	tp.PinchEnd()
	tp.idle()
	wantJS(t, tp, `innerWidth`, `490`)
	wantJS(t, tp, `matchMedia('(min-width: 979.9px) and (max-width: 980.1px)').matches`, `true`) // the layout viewport did not change
	wantJS(t, tp, `Math.round(visualViewport.scale*1000)`, strconv.Itoa(int(math.Round(864.0/980*1000))))
	wantJSSoon(t, tp, `vvr > 0`, `true`)
	// zoomed around the centre: the visual viewport is in the middle
	wantJS(t, tp, `Math.round(visualViewport.offsetLeft)`, `245`)
	if r := frames.rect(); r != image.Rect(0, 0, 1080, 2000) {
		t.Errorf("frame %v, want the window size", r)
	}
	// a horizontal wheel pans the visual viewport, not the document
	tp.SendInput(platform.WheelEvent{X: 10, Y: 10, DX: 270, DeltaMode: platform.DeltaPixel})
	tp.idle()
	wantJS(t, tp, `visualViewport.offsetLeft > 360 && visualViewport.offsetLeft < 375`, `true`) // 245 + 270 device px / 2.2
	wantJS(t, tp, `scrollX`, `0`)
	wantJSSoon(t, tp, `vvs > 0`, `true`)
	// clamped to the maximum scale (5)
	tp.PinchZoom(100, 0, 0)
	tp.PinchEnd()
	tp.idle()
	if sc, _, mx := tp.PageScale(); math.Abs(sc-mx) > 1e-6 {
		t.Errorf("scale %v, want the maximum %v", sc, mx)
	}
	// and back to the minimum
	tp.PinchZoom(0.001, 0, 0)
	tp.PinchEnd()
	tp.idle()
	wantJS(t, tp, `innerWidth`, `980`)
	wantJS(t, tp, `visualViewport.offsetLeft`, `0`)
}

func TestMobileViewportUserScalableNo(t *testing.T) {
	tp := mobilePage(t, true, nil)
	s := newServer(t, map[string]string{"/p": `<!doctype html><meta name=viewport content="width=device-width,user-scalable=no">` + vpProbe})
	tp.load(s.URL + "/p")
	tp.PinchZoom(3, 100, 100)
	tp.PinchEnd()
	tp.idle()
	wantJS(t, tp, `innerWidth`, `432`)
	wantJS(t, tp, `visualViewport.scale`, `1`)
}

func TestScaleFrame(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for i := range src.Pix {
		src.Pix[i] = byte(i)
	}
	dst := image.NewRGBA(image.Rect(0, 0, 8, 8))
	scaleFrame(dst, src, 2, 0, 0)
	if dst.RGBAAt(3, 3) != src.RGBAAt(1, 1) || dst.RGBAAt(7, 0) != src.RGBAAt(3, 0) {
		t.Fatal("2× scale")
	}
	scaleFrame(dst, src, 1, 6, 0) // shifted right: the left part is outside the frame
	if c := dst.RGBAAt(0, 0); c.R != 0xee || dst.RGBAAt(6, 0) != src.RGBAAt(0, 0) {
		t.Fatalf("shifted: %v", c)
	}
}

func TestMobileUserAgentScript(t *testing.T) {
	// Default Android UA is Firefox for Android + Ombrine token: no userAgentData,
	// Linux aarch64 platform/oscpu, empty vendor.
	tp := newWebPage(t, func(c *Config) { c.UserAgent = netload.AndroidUA() })
	s := newServer(t, map[string]string{"/p": `<!doctype html><title>ua</title>`})
	tp.load(s.URL + "/p")
	wantJS(t, tp, `navigator.userAgent`, strconv.Quote(netload.AndroidUA()))
	wantJS(t, tp, `typeof navigator.userAgentData`, `"undefined"`)
	wantJS(t, tp, `navigator.platform`, `"Linux aarch64"`)
	wantJS(t, tp, `navigator.oscpu`, `"Linux aarch64"`)
	wantJS(t, tp, `navigator.vendor`, `""`)

	// Explicit Chrome on Android keeps userAgentData and Chrome's platform.
	tpc := newWebPage(t, func(c *Config) { c.UserAgent = netload.AndroidChromeUA() })
	tpc.load(s.URL + "/p")
	wantJS(t, tpc, `navigator.userAgent`, strconv.Quote(netload.AndroidChromeUA()))
	wantJS(t, tpc, `navigator.userAgentData.mobile`, `true`)
	wantJS(t, tpc, `navigator.userAgentData.platform`, `"Android"`)
	wantJS(t, tpc, `navigator.platform`, strconv.Quote(netload.NavigatorPlatformOf(netload.AndroidChromeUA(), runtime.GOARCH)))
}

func TestMobileViewportDesktopSite(t *testing.T) {
	tp := mobilePage(t, true, nil)
	s := newServer(t, map[string]string{"/p": `<!doctype html><meta name=viewport content="width=device-width">` + vpProbe})
	tp.load(s.URL + "/p")
	wantJS(t, tp, `innerWidth`, `432`)
	tp.SetDesktopSite(true)
	if !tp.DesktopSite() {
		t.Fatal("DesktopSite false")
	}
	tp.Reload()
	tp.idle()
	wantJS(t, tp, `innerWidth`, `980`)
	wantJS(t, tp, `navigator.userAgent`, strconv.Quote(netload.DesktopSiteUA()))
	wantJS(t, tp, `document.getElementById('b').offsetHeight`, `10`)
	tp.SetDesktopSite(false)
	tp.Reload()
	tp.idle()
	wantJS(t, tp, `innerWidth`, `432`)
}

// TestMobileViewportMetaAtParse: a <meta name="viewport"> applies as soon
// as it is parsed, as in Chromium: parser-blocking scripts after it (and
// DOMContentLoaded handlers) see the layout viewport it asks for, not the
// 980 px default until the first rendering step. Off-canvas menus size
// and position themselves from innerWidth or matchMedia at startup.
func TestMobileViewportMetaAtParse(t *testing.T) {
	tp := mobilePage(t, true, nil)
	s := newServer(t, map[string]string{"/p": `<!doctype html><meta name=viewport content="width=device-width, initial-scale=1">` + vpProbe +
		`<script>
window.atParse = [innerWidth, document.documentElement.clientWidth, matchMedia('(max-width: 500px)').matches, document.getElementById('b').offsetHeight].join();
document.addEventListener('DOMContentLoaded', () => { window.atDCL = innerWidth; });
</script>`})
	tp.load(s.URL + "/p")
	wantJS(t, tp, `atParse`, `"432,432,true,20"`)
	wantJS(t, tp, `atDCL`, `432`)
	// no meta: the 980 px default from the start
	s2 := newServer(t, map[string]string{"/q": `<!doctype html>` + vpProbe + `<script>window.atParse = innerWidth</script>`})
	tp.load(s2.URL + "/q")
	wantJS(t, tp, `atParse`, `980`)
}

// TestMobileViewportRotateFixedTable: GitHub's repository file table
// (table-layout: fixed, width: 100%, a colspan=2 width:100% name header
// shown below 544px next to a 136px date column) stays inside the phone
// screen before and after rotations, with a rendering step between the
// resizes or not. It used to be 136px too wide in portrait, so the page
// panned sideways (the percentage columns did not shrink for the px one).
func TestMobileViewportRotateFixedTable(t *testing.T) {
	tp := mobilePage(t, true, nil)
	s := newServer(t, map[string]string{"/p": `<!doctype html><meta name=viewport content="width=device-width, initial-scale=1">
<style>body{margin:0}#box{margin:0 16px}table{table-layout:fixed;width:100%;border:1px solid;border-spacing:0}td,th{padding:0 0 0 16px;height:40px}
.s{display:none}@media (width<=544px){.s{display:table-cell}.l{display:none}}</style>
<div id=box><table id=t><thead><tr><th class=s colspan=2 style="width:100%">Name</th><th class=l style="width:40%">Name</th><th class=l>Message</th><th style="width:136px">Date</th></tr></thead>
<tbody><tr><td class=s colspan=2>.github</td><td class=l>.github</td><td class=l>msg</td><td>2 weeks ago</td></tr></tbody></table></div>`})
	tp.load(s.URL + "/p")
	const fit = `[innerWidth, document.documentElement.scrollWidth, Math.round(t.getBoundingClientRect().width)].join()`
	wantJS(t, tp, fit, `"432,432,400"`)
	for _, between := range []bool{true, false} {
		tp.SendInput(platform.ResizeEvent{W: 2000, H: 1080})
		if between {
			tp.idle()
			wantJS(t, tp, fit, `"800,800,768"`)
		}
		tp.SendInput(platform.ResizeEvent{W: 1080, H: 2000})
		tp.idle()
		wantJS(t, tp, fit, `"432,432,400"`)
	}
}
