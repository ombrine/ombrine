package layout

import (
	"fmt"
	"image"
	"strings"
	"testing"

	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

// sbPage lays src out with classic (space-reserving) scrollbars, with the
// resolver fed by the document's observers (targeted restyles).
func sbPage(t *testing.T, src string) (*dom.Document, *style.Resolver, *Tree, Viewport) {
	t.Helper()
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	doc.AddObserver(r.NoteMutation)
	doc.AddStateObserver(r.NoteState)
	vp := Viewport{W: 800, H: 600, DPR: 1, ClassicScrollbars: true}
	tr := Layout(doc, r, resource.Null{}, vp)
	if tr.err != nil {
		t.Fatal(tr.err)
	}
	return doc, r, tr, vp
}

func sbPaint(tr *Tree, w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	tr.Paint(gfx.NewCanvas(img), geom.RectXYWH(0, 0, float64(w), float64(h)))
	return img
}

// TestWebkitScrollbarGutters checks the client sizes of 72x60 overflow:
// scroll boxes against Chromium 156 (Linux, classic 15px scrollbars).
func TestWebkitScrollbarGutters(t *testing.T) {
	cases := []struct {
		class  string
		cw, ch float64
	}{
		{"w8", 64, 52},
		{"wonly", 64, 45}, // height auto: the default thickness
		{"honly", 57, 54},
		{"none", 72, 60},
		{"zero", 72, 60},
		{"w0", 72, 45},
		{"big", 0, 0},
		{"em", 52, 45}, // 1em of the pseudo-element's own font-size
		{"pct", 72, 45},
		{"w8 sbc", 57, 45}, // scrollbar-color: standard scrollbars
		{"w8 sbwauto", 64, 52},
		{"hov", 57, 45},
		{"thumbonly", 57, 45}, // no ::-webkit-scrollbar rule: standard
		{"vis", 64, 45},
		{"neg", 57, 45},
		{"calc", 64, 45},
		{"pad", 64, 45},
		{"minw", 60, 45},
		{"maxw", 60, 45},
		{"auto16", 56, 44},
		{"dispnone2", 72, 60},
		{"imp", 64, 45},
		{"wnone", 72, 60},
		{"", 57, 45},
		{"inh", 57, 45}, // inherits scrollbar-color from its parent: standard
		{"w8 ovy", 64, 60},
	}
	var b strings.Builder
	b.WriteString(`<!doctype html><style>
body{margin:0}
.box{width:72px;height:60px;overflow:scroll}
.box>i{display:block;width:200px;height:200px}
.w8::-webkit-scrollbar{width:8px;height:8px}
.wonly::-webkit-scrollbar{width:8px}
.honly::-webkit-scrollbar{height:6px}
.none::-webkit-scrollbar{display:none}
.zero::-webkit-scrollbar{width:0;height:0}
.w0::-webkit-scrollbar{width:0}
.big::-webkit-scrollbar{width:100px;height:100px}
.em::-webkit-scrollbar{width:1em;font-size:20px}
.pct::-webkit-scrollbar{width:10%}
.sbc{scrollbar-color:red blue}
.sbwauto{scrollbar-width:auto}
.hov:hover::-webkit-scrollbar{width:20px}
.thumbonly::-webkit-scrollbar-thumb{background:red}
.vis::-webkit-scrollbar{visibility:hidden;width:8px}
.neg::-webkit-scrollbar{width:-5px}
.calc::-webkit-scrollbar{width:calc(4px + 4px)}
.pad::-webkit-scrollbar{width:8px;padding:2px;border:3px solid red;margin:4px}
.minw::-webkit-scrollbar{width:4px;min-width:12px}
.maxw::-webkit-scrollbar{width:40px;max-width:12px}
.ovy{overflow:hidden scroll}
.imp::-webkit-scrollbar{width:8px !important}
.imp::-webkit-scrollbar{width:20px}
.auto16::-webkit-scrollbar{width:16px;height:16px}
.dispnone2::-webkit-scrollbar{display:none;width:8px}
.wnone{scrollbar-width:none}
.par{scrollbar-color:red blue}
.inh::-webkit-scrollbar{width:8px;height:15px}
</style>`)
	for i, c := range cases {
		if c.class == "inh" {
			fmt.Fprintf(&b, `<div class=par><div id=b%d class="box inh"><i></i></div></div>`, i)
			continue
		}
		fmt.Fprintf(&b, `<div id=b%d class="box %s"><i></i></div>`, i, c.class)
	}
	doc, _, tr, _ := sbPage(t, b.String())
	for i, c := range cases {
		n := doc.GetElementByID(fmt.Sprintf("b%d", i))
		_, _, cw, ch := tr.ScrollInfo(n)
		if cw != c.cw || ch != c.ch {
			t.Errorf("%q: client %vx%v, want %vx%v", c.class, cw, ch, c.cw, c.ch)
		}
	}
}

// TestWebkitScrollbarViewport: the viewport takes the root element's
// ::-webkit-scrollbar style, else the body's; scrollbar-color on the root
// selects the standard scrollbar.
func TestWebkitScrollbarViewport(t *testing.T) {
	cases := []struct {
		css  string
		want float64
	}{
		{`::-webkit-scrollbar{width:8px;height:8px}`, 8},
		{`html::-webkit-scrollbar{width:8px}`, 8},
		{`body::-webkit-scrollbar{width:8px}`, 8},
		{`::-webkit-scrollbar{width:8px} html{scrollbar-color:red blue}`, 15},
		{`:root::-webkit-scrollbar{display:none}`, 0},
		{`html::-webkit-scrollbar{width:0}`, 0},
		{`div::-webkit-scrollbar{width:8px}`, 15},
	}
	for _, c := range cases {
		_, _, tr, _ := sbPage(t, `<!doctype html><style>body{margin:0}`+c.css+`</style><div style="height:3000px"></div>`)
		if tr.vsb != c.want {
			t.Errorf("%s: viewport scrollbar %v, want %v", c.css, tr.vsb, c.want)
		}
	}
}

const discordSB = `<!doctype html><style>
body{margin:0;background:rgb(49,51,56)}
:root{--thumb:rgb(255,0,0);--track:rgb(0,0,255)}
.s{position:absolute;top:0;width:72px;height:200px;overflow:hidden scroll;background:rgb(0,255,0)}
.s>i{display:block;height:600px;width:10px;background:rgb(255,255,255)}
.thin::-webkit-scrollbar{height:8px;width:8px}
.thin::-webkit-scrollbar-track{background-color:var(--track);border:2px solid var(--track)}
.thin::-webkit-scrollbar-thumb{background-clip:padding-box;background-color:var(--thumb);border:2px solid transparent;border-radius:4px;min-height:40px}
.fade::-webkit-scrollbar-thumb,.fade::-webkit-scrollbar-track{visibility:hidden}
.fade:hover::-webkit-scrollbar-thumb,.fade:hover::-webkit-scrollbar-track{visibility:visible}
.bare::-webkit-scrollbar{width:8px}
.grow:hover::-webkit-scrollbar{width:20px}
</style>
<div id=a class="s thin" style="left:0"><i></i></div>
<div id=b class="s thin fade" style="left:100px"><i></i></div>
<div id=c class="s bare" style="left:200px"><i></i></div>
<div id=d class="s thin grow" style="left:300px"><i></i></div>
<div id=e class=s style="left:400px;scrollbar-color:rgb(255,0,255) rgb(255,255,0)"><i></i></div>`

// TestWebkitScrollbarPaint: custom scrollbars paint the styled parts only,
// in an 8px gutter; :hover on the scroller reveals faded parts.
func TestWebkitScrollbarPaint(t *testing.T) {
	doc, r, tr, vp := sbPage(t, discordSB)
	img := sbPaint(tr, 800, 600)
	green, red, blue := [3]uint8{0, 255, 0}, [3]uint8{255, 0, 0}, [3]uint8{0, 0, 255}
	// #a: track (blue) over the 8px gutter x 64..72, thumb (red, 4px
	// wide inside its transparent border) from the top, 2px down
	if got := rgbAt(img, 64, 150); got != blue {
		t.Errorf("#a track at the gutter's left edge: %v", got)
	}
	if got := rgbAt(img, 68, 20); got != red {
		t.Errorf("#a thumb: %v", got)
	}
	if got := rgbAt(img, 64, 20); got != blue {
		t.Errorf("#a thumb border (transparent, background-clip: padding-box): %v", got)
	}
	if got := rgbAt(img, 68, 75); got != blue {
		t.Errorf("#a below the 67px thumb: %v", got)
	}
	// #b: faded: the gutter shows the scroller's own background
	for _, y := range []int{5, 20, 150, 195} {
		if got := rgbAt(img, 168, y); got != green {
			t.Errorf("#b faded gutter at y=%d: %v", y, got)
		}
	}
	// #c: no part styles: nothing painted (no arrows, no default track)
	for _, y := range []int{3, 20, 100, 196} {
		if got := rgbAt(img, 268, y); got != green {
			t.Errorf("#c bare gutter at y=%d: %v", y, got)
		}
	}
	// #e: scrollbar-color: a classic 15px bar in those colours
	if got := rgbAt(img, 458, 150); got != [3]uint8{255, 255, 0} {
		t.Errorf("#e track: %v", got)
	}
	if got := rgbAt(img, 464, 30); got != [3]uint8{255, 0, 255} {
		t.Errorf("#e thumb: %v", got)
	}

	// hover #b: its thumb and track show
	doc.SetHover(doc.GetElementByID("b"))
	r.Settle()
	tr = Relayout(tr, doc, r, resource.Null{}, vp)
	img = sbPaint(tr, 800, 600)
	if got := rgbAt(img, 168, 20); got != red {
		t.Errorf("#b thumb on hover: %v", got)
	}
	if got := rgbAt(img, 164, 150); got != blue {
		t.Errorf("#b track on hover: %v", got)
	}

	// hover #d: its gutter grows to 20px (a layout change)
	d := doc.GetElementByID("d")
	if _, _, cw, _ := tr.ScrollInfo(d); cw != 64 {
		t.Errorf("#d client width %v before hover", cw)
	}
	doc.SetHover(d)
	r.Settle()
	tr = Relayout(tr, doc, r, resource.Null{}, vp)
	if _, _, cw, _ := tr.ScrollInfo(d); cw != 52 {
		t.Errorf("#d client width %v on hover, want 52", cw)
	}
	oracle := Layout(doc, style.NewResolver(doc), resource.Null{}, vp)
	if diff := treeDiff(tr, oracle); diff != "" {
		t.Errorf("incremental layout differs from a fresh one:\n%s", diff)
	}
}

// TestWebkitScrollbarOverlay: with overlay scrollbars (ScrollbarSize 0)
// custom scrollbars take no space; hidden ones paint no overlay bar.
func TestWebkitScrollbarOverlay(t *testing.T) {
	doc := html.ParseString(`<!doctype html><style>body{margin:0}
.s{width:72px;height:60px;overflow:scroll;background:rgb(0,255,0)}
.s>i{display:block;height:200px}
.t::-webkit-scrollbar{width:8px}
.h::-webkit-scrollbar{display:none}</style>
<div id=a class="s t"><i></i></div><div id=b class="s h"><i></i></div>`, html.ParseOptions{})
	saved, savedThin := ScrollbarSize, ThinScrollbarSize
	ScrollbarSize, ThinScrollbarSize = 0, 0
	defer func() { ScrollbarSize, ThinScrollbarSize = saved, savedThin }()
	tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 800, H: 600, DPR: 1})
	for _, id := range []string{"a", "b"} {
		if _, _, cw, ch := tr.ScrollInfo(doc.GetElementByID(id)); cw != 72 || ch != 60 {
			t.Errorf("#%s client %vx%v, want 72x60", id, cw, ch)
		}
	}
	img := sbPaint(tr, 800, 600)
	if got := rgbAt(img, 68, 10); got == [3]uint8{0, 255, 0} {
		t.Errorf("#a: no overlay bar")
	}
	for x := 60; x < 72; x++ {
		if got := rgbAt(img, x, 90); got != [3]uint8{0, 255, 0} {
			t.Errorf("#b (hidden) at x=%d: %v", x, got)
			break
		}
	}
}
