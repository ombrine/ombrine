package engine

import (
	"image/color"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/platform"
	"browser/svg"
)

// SMIL wiring: the document timeline drives inline SVG, TimeEvents are
// dispatched, event-based begin works, and SVG images animate.

func smilServer(t *testing.T, files map[string]string) string {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		ct := "text/html"
		if strings.HasSuffix(r.URL.Path, ".svg") {
			ct = "image/svg+xml"
		}
		w.Header().Set("Content-Type", ct)
		w.Write([]byte(b))
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func (tp *testPage) pixel(x, y int) color.RGBA {
	tp.t.Helper()
	img, err := tp.Snapshot(false)
	if err != nil {
		tp.t.Fatal(err)
	}
	return img.RGBAAt(x, y)
}

func (tp *testPage) waitPixel(what string, x, y int, want color.RGBA) {
	tp.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var got color.RGBA
	for time.Now().Before(deadline) {
		if got = tp.pixel(x, y); got == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	tp.t.Fatalf("%s: pixel (%d,%d) = %v, want %v", what, x, y, got, want)
}

var lime = color.RGBA{0, 255, 0, 255}

func TestSMILInlineSet(t *testing.T) {
	base := smilServer(t, map[string]string{"/": `<body style="margin:0">
<svg width="100" height="100" style="display:block"><rect width="100" height="100" fill="red">
<set attributeName="fill" to="lime" begin="0.3s" fill="freeze"/></rect></svg></body>`})
	tp := newTestPage(t, false)
	tp.load(base + "/")
	if c := tp.pixel(50, 50); c != red {
		t.Fatalf("before begin: %v, want red", c)
	}
	tp.waitPixel("after begin", 50, 50, lime)
	tp.do(func(d *Doc) {
		if tl := svg.TimelineFor(d.ds.res); tl == nil || tl != d.ds.smil.tl {
			t.Error("timeline not attached to the resolver")
		}
	})
}

func TestSMILNoAnimationsNoTimeline(t *testing.T) {
	base := smilServer(t, map[string]string{"/": `<svg width="10" height="10"><rect width="10" height="10"/></svg>`})
	tp := newTestPage(t, false)
	tp.load(base + "/")
	tp.do(func(d *Doc) {
		if d.ds.smil.tl != nil || d.ds.smil.seen {
			t.Error("timeline created for a document without animations")
		}
	})
}

func TestSMILClickBegin(t *testing.T) {
	base := smilServer(t, map[string]string{"/": `<body style="margin:0">
<svg width="100" height="100" style="display:block"><rect id="r" width="100" height="100" fill="red">
<set attributeName="fill" to="lime" begin="r.click" fill="freeze"/></rect></svg></body>`})
	tp := newTestPage(t, false)
	tp.load(base + "/")
	time.Sleep(100 * time.Millisecond)
	if c := tp.pixel(50, 50); c != red {
		t.Fatalf("before click: %v, want red", c)
	}
	tp.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	tp.waitPixel("after click", 50, 50, lime)
}

func TestSMILBeginEvent(t *testing.T) {
	base := smilServer(t, map[string]string{"/": `<body style="margin:0">
<svg width="100" height="100"><rect width="100" height="100" fill="red">
<animate id="a" attributeName="x" from="0" to="10" dur="0.2s" begin="0.1s"/></rect></svg>
<script>var a = document.getElementById('a'); var log = [];
a.addEventListener('beginEvent', function(e){ log.push('begin:' + e.isTrusted + ':' + e.bubbles); document.title = log.join(','); });
a.addEventListener('endEvent', function(){ log.push('end'); document.title = log.join(','); });
</script></body>`})
	tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
	tp.load(base + "/")
	tp.waitFor("begin and end events", func(d *Doc) bool {
		return d.ds.doc.Title() == "begin:true:false,end"
	})
}

func TestSMILAnimatedSVGImage(t *testing.T) {
	base := smilServer(t, map[string]string{
		"/": `<body style="margin:0"><img src="/a.svg" style="display:block;width:100px;height:100px"></body>`,
		"/a.svg": `<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100"><rect width="100" height="100" fill="red">
<set attributeName="fill" to="lime" begin="0.3s" fill="freeze"/></rect></svg>`,
	})
	tp := newTestPage(t, false)
	tp.load(base + "/")
	tp.waitPixel("animated image", 50, 50, lime)
}

func TestSVGForeignObjectWired(t *testing.T) {
	base := smilServer(t, map[string]string{"/": `<body style="margin:0">
<svg width="100" height="100" style="display:block"><foreignObject width="100" height="100">
<div xmlns="http://www.w3.org/1999/xhtml" style="width:100px;height:100px;background:lime"></div>
</foreignObject></svg></body>`})
	tp := newTestPage(t, false)
	tp.load(base + "/")
	if c := tp.pixel(50, 50); c != lime {
		t.Fatalf("foreignObject content: %v, want lime", c)
	}
}
