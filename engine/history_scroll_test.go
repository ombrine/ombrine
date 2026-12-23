package engine

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"browser/platform"
)

// History traversal restores persisted scroll positions (HTML "restore
// persisted state", scrollRestoration auto) also for entries with a
// fragment; the fragment is scrolled to only without a persisted position.
// Dogfood: Wikipedia TOC link, footnote, Back stayed at the footnotes.

const histScrollPage = `<!doctype html><html><head><style>body{margin:0;font:14px sans-serif}div{height:100px}</style>
<script>window.L=[];addEventListener('popstate',function(){L.push('pop'+location.hash+'@'+Math.round(scrollY))});
addEventListener('hashchange',function(){L.push('hash'+location.hash+'@'+Math.round(scrollY))});</script></head><body>
<a id=l1 href="#sec1">sec1</a>` + "%s" + `<h2 id=sec1 style="margin:0;height:30px">S1</h2><a id=l2 href="#note1">[1]</a>` + "%s" +
	`<p id=note1 style="margin:0;height:30px">note</p>` + "%s" + `<a id=other href="/other">other</a></body></html>`

func histScrollServer(t *testing.T) *server {
	filler := func(n int) string { return strings.Repeat("<div>x</div>", n) }
	return newServer(t, map[string]string{
		"/p":     fmt.Sprintf(histScrollPage, filler(40), filler(80), filler(10)),
		"/other": `<!doctype html><title>other</title><p>other</p>`,
	})
}

func scrollYOf(tp *testPage) float64 {
	var y float64
	tp.do(func(d *Doc) { _, y = d.Scroll() })
	return y
}

func TestHistoryFragmentScrollRestore(t *testing.T) {
	s := histScrollServer(t)
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.Eval(`location.hash = 'sec1'`)
	tp.waitFor("#sec1", func(d *Doc) bool { _, y := d.Scroll(); return strings.HasSuffix(d.URL(), "#sec1") && y > 3000 })
	tp.Eval(`scrollBy(0, 150)`) // the reader moves on: the persisted position is not the fragment's
	tp.idle()
	ySec := scrollYOf(tp)
	tp.Eval(`location.hash = 'note1'`)
	tp.waitFor("#note1", func(d *Doc) bool { _, y := d.Scroll(); return strings.HasSuffix(d.URL(), "#note1") && y > ySec+1000 })
	yNote := scrollYOf(tp)
	tp.Eval(`L.length = 0`)

	tp.Back()
	tp.waitFor("back to #sec1", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "#sec1") })
	tp.idle()
	if y := scrollYOf(tp); y != ySec {
		t.Errorf("Back to #sec1: scrollY %v, want the persisted %v", y, ySec)
	}
	if got := evalJS(tp, `document.querySelector(':target') && document.querySelector(':target').id`); got != `"sec1"` {
		t.Errorf(":target after Back = %s, want sec1", got)
	}
	// popstate first, then the scroll is restored, then hashchange
	if got, want := evalJS(tp, `L.join(' ')`), fmt.Sprintf(`"pop#sec1@%d hash#sec1@%d"`, int(yNote), int(ySec)); got != want {
		t.Errorf("events %s, want %s", got, want)
	}

	tp.Forward()
	tp.waitFor("forward to #note1", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "#note1") })
	tp.idle()
	if y := scrollYOf(tp); y != yNote {
		t.Errorf("Forward to #note1: scrollY %v, want %v", y, yNote)
	}

	// scrollRestoration manual: nothing is restored, the fragment is
	// scrolled to (it changed) instead
	tp.Eval(`history.scrollRestoration = 'manual'`)
	tp.Back()
	tp.waitFor("back to #sec1 (manual)", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "#sec1") })
	tp.idle()
	if y := scrollYOf(tp); y == ySec || y == yNote {
		t.Errorf("manual scrollRestoration: scrollY %v restored a persisted position", y)
	}
	tp.Eval(`history.scrollRestoration = 'auto'`)
	tp.idle()
}

func TestHistoryCrossDocumentFragmentScrollRestore(t *testing.T) {
	s := histScrollServer(t)
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.Eval(`location.hash = 'sec1'`)
	tp.waitFor("#sec1", func(d *Doc) bool { _, y := d.Scroll(); return strings.HasSuffix(d.URL(), "#sec1") && y > 3000 })
	tp.Eval(`scrollBy(0, 150)`)
	tp.idle()
	ySec := scrollYOf(tp)
	tp.Eval(`location.href = '/other'`)
	tp.waitFor("/other", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/other") && d.Loaded() })
	tp.Back()
	tp.waitFor("back to /p#sec1", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/p#sec1") && d.Loaded() })
	tp.idle()
	if y := scrollYOf(tp); y != ySec {
		t.Errorf("cross-document Back to #sec1: scrollY %v, want the persisted %v", y, ySec)
	}
	if got := evalJS(tp, `document.querySelector(':target') && document.querySelector(':target').id`); got != `"sec1"` {
		t.Errorf(":target after cross-document Back = %s, want sec1", got)
	}
	tp.Forward()
	tp.waitFor("forward to /other", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/other") && d.Loaded() })
}

// <a href="#"> is a same-document fragment navigation (an empty, non-null
// fragment): no reload, the top of the document, the URL keeps its "#",
// popstate then hashchange. Dogfood: go.dev menus reloaded the page.
func TestHrefHashNoReload(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<!doctype html><script>window.loads=(window.loads||0)+1;var L=[];
addEventListener('hashchange',function(e){L.push('hash:'+e.oldURL.slice(-2)+'>'+e.newURL.slice(-2))});
addEventListener('popstate',function(){L.push('pop')});</script>
<a id=a href="#" style="position:fixed;top:0;left:0;display:block;height:30px">top</a><div style="height:3000px"></div>`})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	x, y := tp.center("a")
	tp.Eval(`window.marker = 1; scrollTo(0, 500)`)
	tp.idle()
	nreq := len(s.requests())
	tp.clickAt(x, y)
	tp.waitFor("#", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/p#") })
	tp.idle()
	if len(s.requests()) != nreq {
		t.Errorf("href=# reloaded the page")
	}
	if y := scrollYOf(tp); y != 0 {
		t.Errorf("href=#: scrollY %v, want 0", y)
	}
	if got := evalJS(tp, `[window.marker, location.href.slice(-2), location.hash, document.URL.slice(-2), L.join(' ')].join(' ')`); got != `"1 p#  p# pop hash:/p>p#"` {
		t.Errorf("after href=#: %s", got)
	}
	// from a scrolled position, "#" again scrolls to the top (no hashchange)
	tp.Eval(`scrollTo(0, 800); location.href = '#'`)
	tp.idle()
	if y := scrollYOf(tp); y != 0 {
		t.Errorf("location.href='#': scrollY %v, want 0", y)
	}
	if n, idx := histLen(tp); n != 3 || idx != 2 {
		t.Errorf("history %d/%d, want 3 entries at 2", n, idx)
	}
	t.Logf("before Back: %v", s.requests())
	tp.Back()
	tp.waitFor("back to /p", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/p#") || strings.HasSuffix(d.URL(), "/p") })
	tp.idle()
	if len(s.requests()) != nreq {
		t.Errorf("Back reloaded the page: %v", s.requests())
	}
}

func histLen(tp *testPage) (n, idx int) {
	tp.do(func(d *Doc) { n, idx = d.HistoryLen() })
	return
}

// A re-fetched page restores its persisted scroll position on Back as soon
// as it is tall enough, not at the load event (which a slow image delays).
// Dogfood: amazon results showed their top for ~40 s after Back.
func TestBackScrollRestoreBeforeLoad(t *testing.T) {
	s := newServer(t, map[string]string{
		"/list": `<!doctype html><style>body{margin:0}.row{height:100px}</style>` + strings.Repeat(`<div class=row>row</div>`, 80) +
			`<img src="/slow.gif" width=1 height=1>` +
			`<script>addEventListener("unload", function() {})</script>`, // reloaded on Back, not restored from the bfcache
		"/slow.gif": "delay:3s\nGIF89a",
		"/item":     `<!doctype html><title>item</title>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/list")
	tp.Eval(`scrollTo(0, 2917)`)
	tp.idle()
	if y := scrollYOf(tp); y != 2917 {
		t.Fatalf("scrollY %v", y)
	}
	tp.Eval(`location.href = '/item'`)
	tp.waitFor("/item", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/item") && d.Loaded() })
	t0 := time.Now()
	tp.Back()
	tp.waitFor("restored before load", func(d *Doc) bool {
		_, y := d.Scroll()
		return strings.HasSuffix(d.URL(), "/list") && y == 2917
	})
	if d := time.Since(t0); d > 2*time.Second {
		t.Errorf("scroll restored after %v (the load event)", d)
	}
	var loaded bool
	tp.do(func(d *Doc) { loaded = d.Loaded() })
	if loaded {
		t.Errorf("the slow image did not delay the load event: test is void")
	}
	// the user scrolls before load: the load event does not jump back
	tp.Eval(`location.href = '/item'`)
	tp.waitFor("/item", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/item") && d.Loaded() })
	tp.Back()
	tp.waitFor("restored", func(d *Doc) bool { _, y := d.Scroll(); return strings.HasSuffix(d.URL(), "/list") && y == 2917 })
	tp.SendInput(platform.WheelEvent{X: 100, Y: 100, DY: -500})
	tp.waitFor("loaded", func(d *Doc) bool { return d.Loaded() })
	tp.idle()
	if y := scrollYOf(tp); y == 2917 {
		t.Errorf("the user's scroll before load was undone (scrollY %v)", y)
	}
}
