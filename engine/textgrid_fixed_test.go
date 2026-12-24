package engine

import (
	"fmt"
	"strings"
	"testing"

	"browser/layout"
	"browser/textgrid"
)

// newTextPage loads html in a text-mode page cols x rows cells; tui
// makes it an interactive page (OnTextFrame set, as package tui).
func newTextPage(t *testing.T, html string, cols, rows int, tui bool) *testPage {
	t.Helper()
	old := layout.ScrollbarSize
	layout.ScrollbarSize = 0
	t.Cleanup(func() { layout.ScrollbarSize = old })
	s := newServer(t, map[string]string{"/p": html})
	tp := newWebPage(t, func(c *Config) {
		c.Width, c.Height = int(float64(cols)*textgrid.CellW), int(float64(rows)*textgrid.CellH)
		c.Fonts = TextFonts()
		c.TextMode = true
		if tui {
			c.OnTextFrame = func() {}
		}
	})
	tp.load(s.URL + "/p")
	return tp
}

func (tp *testPage) textGrid() *textgrid.Grid {
	var g *textgrid.Grid
	tp.do(func(d *Doc) { g = d.TextGridWith(textgrid.Options{}) })
	return g
}

// rowOf returns the first row holding s, or -1.
func rowOf(g *textgrid.Grid, s string) int {
	for r := 0; r < g.Rows; r++ {
		if strings.Contains(g.RowText(r), s) {
			return r
		}
	}
	return -1
}

func gridText(g *textgrid.Grid) string {
	var b strings.Builder
	for r := 0; r < g.Rows; r++ {
		fmt.Fprintf(&b, "%3d|%s\n", r, g.RowText(r))
	}
	return b.String()
}

// reachable scrolls so that row r is at the top of the screen and
// reports whether s is then on the screen (rows rows).
func (tp *testPage) reachable(t *testing.T, s string, rows int) {
	t.Helper()
	g := tp.textGrid()
	r := rowOf(g, s)
	if r < 0 {
		t.Fatalf("%q not in the grid:\n%s", s, gridText(g))
	}
	top := max(0, r-rows/2)
	tp.do(func(d *Doc) { d.TextScrollTo(float64(top) * textgrid.CellH) })
	tp.idle()
	g = tp.textGrid()
	if r2 := rowOf(g, s); r2 < top || r2 >= top+rows {
		t.Fatalf("%q at row %d after scrolling to row %d (screen of %d rows):\n%s", s, r2, top, rows, gridText(g))
	}
}

var textFixedModal = `<!doctype html><style>body{margin:0}.page{height:2400px}
.modal{position:fixed;top:50%;left:50%;transform:translate(-50%,-50%);width:400px;max-height:90vh;overflow-y:auto;
background:#fff;border:2px solid #000;padding:16px}</style>
<div class=page><h1>Main page</h1><p><a href="#s">Story</a></p></div>
<div class=modal role=dialog><h2>Privacy heading</h2>` + textLongText + `<button>I ACCEPT</button></div>`

var textLongText = strings.Repeat("<p>Some long consent text that wraps over a few lines of the dialog.</p>", 12)

// A fixed dialog taller than the screen (its scroll box shown whole)
// can be scrolled through: its heading and its buttons are reachable.
func TestTextTallFixedModal(t *testing.T) {
	tp := newTextPage(t, textFixedModal, 60, 24, true)
	tp.reachable(t, "Privacy heading", 24)
	tp.reachable(t, "I ACCEPT", 24)
}

// The same with an overlay stretched over the screen (inset: 0) that
// scrolls, and a bottom banner taller than the screen.
func TestTextTallFixedOverlay(t *testing.T) {
	tp := newTextPage(t, `<!doctype html><style>body{margin:0}.page p{margin:32px 16px}
.wrap{position:fixed;inset:0;overflow-y:auto;display:flex;justify-content:center;align-items:flex-start;background:rgba(0,0,0,.5)}
.modal{background:#fff;width:400px;padding:24px;border:1px solid #333;margin:16px 0}</style>
<div class=page>`+strings.Repeat("<p>Underlying paragraph.</p>", 20)+`</div>
<div class=wrap><div class=modal><h2>Before you continue</h2>`+textLongText+`<button>Reject all</button></div></div>`, 60, 24, true)
	tp.reachable(t, "Before you continue", 24)
	tp.reachable(t, "Reject all", 24)

	tp = newTextPage(t, `<!doctype html><style>body{margin:0}.page{height:3000px}
.bar{position:fixed;bottom:0;left:0;right:0;background:#fff;border-top:1px solid}</style>
<div class=page><h1>Page</h1></div><div class=bar><h2>Cookie banner top</h2>`+textLongText+`<button>Decline</button></div>`, 60, 20, true)
	tp.reachable(t, "Cookie banner top", 20)
	tp.reachable(t, "Decline", 20)
}

// A one-row fixed header stays fixed: on the screen wherever it is
// scrolled to.
func TestTextFixedHeaderStays(t *testing.T) {
	tp := newTextPage(t, `<!doctype html><style>body{margin:0;padding-top:16px}header{position:fixed;top:0;left:0;right:0;background:#fff}</style>
<header>Site header</header>`+strings.Repeat("<p>Body paragraph.</p>", 60), 60, 20, true)
	tp.do(func(d *Doc) { d.TextScrollTo(40 * textgrid.CellH) })
	tp.idle()
	g := tp.textGrid()
	if r := rowOf(g, "Site header"); r != 40 {
		t.Fatalf("fixed header at row %d, want 40:\n%s", r, gridText(g))
	}
}

// An app shell of one screen that clips its content (height: 100vh;
// overflow: hidden around the list that scrolls) shows the whole list.
func TestTextViewportShell(t *testing.T) {
	var rows strings.Builder
	for i := 1; i <= 50; i++ {
		fmt.Fprintf(&rows, "<div class=row>Track %d</div>", i)
	}
	tp := newTextPage(t, `<!doctype html><style>html,body{margin:0;height:100%}
#app{height:100vh;overflow:hidden;display:flex;flex-direction:column}header{flex:0 0 auto}main{flex:1 1 auto;overflow-y:auto}</style>
<div id=app><header><h1>Playlist</h1></header><main>`+rows.String()+`</main></div>`, 60, 20, true)
	g := tp.textGrid()
	if rowOf(g, "Track 50") < 0 {
		t.Fatalf("list cut to one screen:\n%s", gridText(g))
	}
}

// -dump (no OnTextFrame): a bar fixed to the bottom of the screen is
// printed in the flow, not over the middle of the document.
func TestTextDumpFixedBottomBar(t *testing.T) {
	tp := newTextPage(t, `<!doctype html><style>body{margin:0}.bar{position:fixed;bottom:0;left:0;right:0;background:#fff}</style>
`+strings.Repeat("<p>Body paragraph.</p>", 30)+`<div class=bar>Tab bar here</div>`, 60, 20, false)
	g := tp.textGrid()
	if r, last := rowOf(g, "Tab bar here"), rowOf(g, "Body paragraph."); r < 0 || r < last+2*29 {
		t.Fatalf("bottom bar at row %d:\n%s", r, gridText(g))
	}
	if strings.Count(gridText(g), "Body paragraph.") != 30 {
		t.Fatalf("paragraphs covered:\n%s", gridText(g))
	}
}

// With images off, an empty ad slot of fixed height and an aspect-ratio
// hero do not push the headline off the first screen (the interactive
// grid keeps blank rows).
func TestTextPictureBoxRows(t *testing.T) {
	tp := newTextPage(t, `<!doctype html><style>body{margin:0}.slot{min-height:250px;background:#eee}
.hero{width:600px;aspect-ratio:16/9;position:relative}.hero img{position:absolute;inset:0;width:100%;height:100%}
.hero h2{position:absolute;bottom:0;left:0;margin:0}</style>
<nav><a href="#a">News</a></nav><div class=slot></div>
<div class=hero><img src="hero.jpg" alt=""><h2>Lead story headline</h2></div><p>After.</p>`, 60, 24, true)
	g := tp.textGrid()
	if r := rowOf(g, "Lead story headline"); r < 0 || r > 6 {
		t.Fatalf("headline at row %d:\n%s", r, gridText(g))
	}
}

// A tall fixed dialog closed (display: none) and opened again after
// scrolling comes back on the screen, not where it first was.
func TestTextTallFixedReopen(t *testing.T) {
	tp := newTextPage(t, textFixedModal, 60, 24, true)
	tp.textGrid()
	tp.Eval(`document.querySelector(".modal").style.display="none"`)
	tp.idle()
	if g := tp.textGrid(); rowOf(g, "Privacy heading") >= 0 {
		t.Fatalf("closed dialog shown:\n%s", gridText(g))
	}
	tp.do(func(d *Doc) { d.TextScrollTo(60 * textgrid.CellH) })
	tp.idle()
	tp.Eval(`document.querySelector(".modal").style.display=""`)
	tp.idle()
	g := tp.textGrid()
	if r := rowOf(g, "Privacy heading"); r < 60 || r >= 60+24 {
		t.Fatalf("reopened dialog heading at row %d, screen at 60:\n%s", r, gridText(g))
	}
}

// With images off, a box kept transparent until its picture loads is
// shown, also when its picture and text arrive after its style was
// computed (parsing, a script filling it in).
func TestTextImageGateLate(t *testing.T) {
	tp := newTextPage(t, `<!doctype html><style>article{opacity:0}.menu{opacity:0}</style>
<article id=a></article><ul class=menu><li>Hidden menu entry</li></ul><p>After.</p>`, 60, 20, true)
	if g := tp.textGrid(); rowOf(g, "After.") < 0 {
		t.Fatalf("page not rendered:\n%s", gridText(g))
	}
	tp.Eval(`a.innerHTML='<img src="hero.png" alt="Hero"><p>Spotlight text revealed late.</p>'`)
	tp.idle()
	g := tp.textGrid()
	if rowOf(g, "Spotlight text revealed late.") < 0 {
		t.Fatalf("gated box still hidden:\n%s", gridText(g))
	}
	if rowOf(g, "Hidden menu entry") >= 0 {
		t.Fatalf("transparent menu without a picture shown:\n%s", gridText(g))
	}
}
