package engine

import (
	"strings"
	"testing"
	"time"

	"browser/platform"
)

// Regression tests built from the news-site dogfood repros.

// TestAsyncCSSMediaIdiomLoadsOnce: <link media=print onload="this.media='all'">
// (loadCSS idiom, lefigaro.fr) must fire load exactly once and apply the
// sheet; a media change used to refetch, reparse and refire load forever.
func TestAsyncCSSMediaIdiomLoadsOnce(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><html><head><script>var loads = 0;</script>
<link id=l rel=stylesheet href="/a.css" media="print" onload="loads++; this.media='all'">
</head><body><div id=b>box</div>
<script>setTimeout(function () { console.log('loads=' + loads + ' media=' + document.getElementById('l').media + ' w=' + getComputedStyle(document.getElementById('b')).width) }, 300)</script>
</body></html>`,
		"/a.css": "#b { width: 123px }",
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitFor("loads log", func(d *Doc) bool { return len(tp.logs.get("log loads=")) > 0 })
	if got := tp.logs.get("log "); !tp.logs.has("log loads=1 media=all w=123px") {
		t.Fatalf("logs %v", got)
	}
	n := 0
	for _, r := range s.requests() {
		if strings.HasSuffix(r, "/a.css") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("a.css fetched %d times: %v", n, s.requests())
	}
}

// TestLinkMediaRemovedApplies: removing a <link>'s media attribute makes
// the sheet apply to all media (francetvinfo.fr idiom).
func TestLinkMediaRemovedApplies(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><html><head><script>var loads = 0;</script>
<link rel=stylesheet href="/a.css" media="print" onload="loads++; this.onload=null; this.removeAttribute('media')">
</head><body><div id=b>box</div>
<script>setTimeout(function () { var b = document.getElementById('b'); console.log('loads=' + loads + ' w=' + getComputedStyle(b).width + ' bg=' + getComputedStyle(b).backgroundColor) }, 300)</script>
</body></html>`,
		"/a.css": "#b { width: 300px; background: rgb(0, 160, 0) }",
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitFor("loads log", func(d *Doc) bool { return len(tp.logs.get("log loads=")) > 0 })
	if !tp.logs.has("log loads=1 w=300px bg=rgb(0, 160, 0)") {
		t.Fatalf("logs %v", tp.logs.get("log "))
	}
	tp.do(func(d *Doc) {
		bb, _ := d.Layout().BorderBox(d.Document().GetElementByID("b"))
		if bb.W() != 300 {
			t.Errorf("box %v", bb)
		}
	})
	// setting it back to print un-applies the sheet without a reload
	tp.do(func(d *Doc) {
		link, _ := d.Document().QuerySelector("link")
		link.SetAttribute("media", "print")
	})
	tp.waitFor("sheet unapplied", func(d *Doc) bool {
		bb, _ := d.Layout().BorderBox(d.Document().GetElementByID("b"))
		return bb.W() != 300
	})
	time.Sleep(50 * time.Millisecond)
	if n := len(tp.logs.get("event load:link")); n > 1 {
		t.Errorf("load fired %d times", n)
	}
}

// TestDocumentWriteFromInjectedScriptAfterLoad: an ad tag inserted after
// load that calls document.write is ignored with Chrome's warning; the
// article stays (theguardian.com went blank).
func TestDocumentWriteFromInjectedScriptAfterLoad(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><html><head><title>T</title></head><body><h1 id=h>Headline</h1>
<script>
addEventListener('load', function () {
  var s = document.createElement('script');
  s.src = '/w.js';
  s.onload = function () { setTimeout(function () {
    console.log('wrote=' + !!window.wrote + ' h=' + !!document.getElementById('h') + ' title=' + document.title) }, 50) };
  document.head.appendChild(s);
});
</script></body></html>`,
		"/w.js": `document.write('<img src="pixel.gif" width="1" height="1">'); window.wrote = true;`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitFor("result", func(d *Doc) bool { return len(tp.logs.get("log wrote=")) > 0 })
	if !tp.logs.has("log wrote=true h=true title=T") {
		t.Fatalf("logs %v", tp.logs.get(""))
	}
	if !tp.logs.has("warn " + "Failed to execute 'write' on 'Document': It isn't possible to write into a document from an asynchronously-loaded external script unless it is explicitly opened.") {
		t.Errorf("no warning: %v", tp.logs.get(""))
	}
}

// TestWheelOverIframeChains: the wheel over a frame with nothing to scroll
// scrolls the page (bbc.com ad slot); a scrollable frame scrolls itself.
func TestWheelOverIframeChains(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><body style="margin:0">
<iframe id=ad src="/ad" style="display:block;width:400px;height:200px;border:0"></iframe>
<iframe id=hid src="/hidden" style="display:block;width:400px;height:200px;border:0"></iframe>
<iframe id=sno src="/long" scrolling=no style="display:block;width:400px;height:200px;border:0"></iframe>
<iframe id=long src="/long" style="display:block;width:400px;height:200px;border:0"></iframe>
<div style="height:4000px"></div></body>`,
		"/ad":     `<body style="margin:0;background:#fd8">AD fits</body>`,
		"/hidden": `<html style="overflow:hidden"><body style="margin:0"><div style="height:2000px">hidden overflow</div></body></html>`,
		"/long":   `<body style="margin:0"><div style="height:2000px">long</div></body>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	topY := func() float64 {
		var y float64
		tp.do(func(d *Doc) { _, y = d.Scroll() })
		return y
	}
	wheelAt := func(id string) {
		var x, y int
		tp.do(func(d *Doc) {
			bb, _ := d.Layout().BorderBox(d.Document().GetElementByID(id))
			sx, sy := d.Scroll()
			x, y = int(bb.Min.X+bb.W()/2-sx), int(bb.Min.Y+bb.H()/2-sy)
		})
		tp.SendInput(platform.WheelEvent{X: x, Y: y, DY: 50})
		tp.idle()
	}
	for _, id := range []string{"ad", "hid", "sno"} {
		before := topY()
		wheelAt(id)
		if after := topY(); after != before+50 {
			t.Errorf("wheel over #%s: page scrollY %v -> %v, want chained +50", id, before, after)
		}
	}
	before := topY()
	wheelAt("long")
	if after := topY(); after != before {
		t.Errorf("wheel over scrollable frame scrolled the page: %v -> %v", before, after)
	}
	var fy float64
	tp.do(func(d *Doc) {
		for el, child := range d.ds.frames {
			if el.ID() == "long" {
				fy = child.scrollY
			}
		}
	})
	if fy != 50 {
		t.Errorf("scrollable frame scrollY %v, want 50", fy)
	}
}

// TestRootClientWidthExcludesScrollbar: documentElement.clientWidth is the
// viewport minus the classic vertical scrollbar (785 in an 800 px window).
func TestRootClientWidthExcludesScrollbar(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><body style="margin:0"><div style="height:3000px"></div><script>
setTimeout(function () { var d = document.documentElement;
  console.log('res=' + [d.clientWidth, innerWidth, d.scrollWidth, document.body.getBoundingClientRect().width, d.clientHeight, innerHeight].join()) }, 50)</script></body>`,
		"/short": `<!DOCTYPE html><body style="margin:0"><script>
setTimeout(function () { var d = document.documentElement; console.log('short=' + [d.clientWidth, d.scrollWidth].join()) }, 50)</script></body>`,
		"/none": `<!DOCTYPE html><style>::-webkit-scrollbar{display:none}</style><body style="margin:0"><div style="height:3000px"></div><script>
setTimeout(function () { var d = document.documentElement; console.log('none=' + [d.clientWidth, d.scrollWidth].join()) }, 50)</script></body>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitFor("res", func(d *Doc) bool { return len(tp.logs.get("log res=")) > 0 })
	if !tp.logs.has("log res=785,800,785,785,600,600") {
		t.Errorf("logs %v", tp.logs.get("log "))
	}
	tp.load(s.URL + "/short")
	tp.waitFor("short", func(d *Doc) bool { return len(tp.logs.get("log short=")) > 0 })
	if !tp.logs.has("log short=800,800") {
		t.Errorf("logs %v", tp.logs.get("log "))
	}
	tp.load(s.URL + "/none")
	tp.waitFor("none", func(d *Doc) bool { return len(tp.logs.get("log none=")) > 0 })
	if !tp.logs.has("log none=800,800") {
		t.Errorf("::-webkit-scrollbar{display:none} on the viewport: logs %v", tp.logs.get("log "))
	}
}

// TestWebkitScrollbarDisplayNone: ::-webkit-scrollbar { display: none }
// (and scrollbar-width: none) hides an element's scrollbar and gives its
// gutter back (lemonde.fr header nav).
func TestWebkitScrollbarDisplayNone(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><style>
.p { overflow-x: scroll; width: 200px; height: 50px }
.p div { width: 400px; height: 10px }
#probe::-webkit-scrollbar { display: none }
#thin { scrollbar-width: none }
</style><body><div class=p id=probe><div></div></div><div class=p id=thin><div></div></div><div class=p id=plain><div></div></div>
<script>setTimeout(function () { console.log('ch=' + ['probe', 'thin', 'plain'].map(function (id) { return document.getElementById(id).clientHeight }).join()) }, 50)</script></body>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitFor("ch", func(d *Doc) bool { return len(tp.logs.get("log ch=")) > 0 })
	if !tp.logs.has("log ch=50,50,35") {
		t.Errorf("logs %v", tp.logs.get("log "))
	}
}

// TestLinkDragDoesNotNavigate: press-drag-release on a link selects text
// and neither clicks nor follows the link; a click with a little jitter
// still follows it (aljazeera.com headline).
func TestLinkDragDoesNotNavigate(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><style>body{margin:0;font:24px sans-serif} a{display:block;width:600px;margin:50px;padding:20px}</style>
<a id=l href="#navigated">Headline link: press here and drag to the right inside the link</a>
<script>var clicks = 0; document.getElementById('l').addEventListener('click', function () { clicks++; console.log('click') })</script>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.SendInput(platform.MouseEvent{X: 120, Y: 90, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: 120, Y: 90, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	for x := 130; x <= 300; x += 10 {
		tp.SendInput(platform.MouseEvent{X: x, Y: 90, Kind: platform.MouseMove, Buttons: 1})
	}
	tp.SendInput(platform.MouseEvent{X: 300, Y: 90, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	tp.idle()
	var sel string
	tp.do(func(d *Doc) { sel = d.Document().Selection().String() })
	if u := tp.url(); strings.Contains(u, "#navigated") || len(tp.logs.get("log click")) != 0 {
		t.Fatalf("drag followed the link: url %s logs %v", u, tp.logs.get(""))
	}
	if sel == "" {
		t.Errorf("drag did not select text")
	}
	// a click with 2 px of jitter is still a click
	tp.SendInput(platform.MouseEvent{X: 120, Y: 90, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: 122, Y: 91, Kind: platform.MouseMove, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: 122, Y: 91, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	tp.waitFor("navigation", func(d *Doc) bool { return strings.Contains(d.URL(), "#navigated") })
}

// TestAbandonRendersStuckPage: headless -timeout calls Abandon; a task
// stuck in script (time limit far away) is interrupted and a snapshot of
// what is there is taken promptly.
func TestAbandonRendersStuckPage(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><body style="background:rgb(0,128,0)"><h1>partial</h1>
<script>setTimeout(function () { console.log('spinning'); for (;;) {} }, 10); setInterval(function () { for (;;) {} }, 5)</script></body>`,
	})
	tp := newWebPage(t, func(c *Config) { c.ScriptTimeLimit = time.Minute })
	tp.Navigate(s.URL + "/p")
	tp.waitFor0("stuck loop", func() bool { return tp.Busy() > 200*time.Millisecond })
	start := time.Now()
	tp.Abandon()
	img, err := tp.Snapshot(false)
	if err != nil {
		t.Fatalf("snapshot after Abandon: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("snapshot took %v", d)
	}
	if c := img.RGBAAt(400, 500); c.G < 100 || c.R > 50 {
		t.Errorf("snapshot pixel %v, want the page's green background", c)
	}
}

// waitFor0 polls cond off the event loop (the loop may be busy).
func (tp *testPage) waitFor0(what string, cond func() bool) {
	tp.t.Helper()
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	tp.t.Fatalf("timeout waiting for %s; logs: %v", what, tp.logs.get(""))
}
