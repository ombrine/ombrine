package layout

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"math/rand"
	"strings"
	"testing"

	"browser/css"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

// paged lays out src for print at page area w x h and paginates it.
func paged(t *testing.T, src string, w, h float64) (*page, *Pagination) {
	t.Helper()
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	r.SetMedia(css.MediaEnv{Width: w, Height: h, DPR: 1, Print: true})
	tr := Layout(doc, r, resource.Null{}, Viewport{W: w, H: h, DPR: 1, NoScrollbars: true})
	if tr.err != nil {
		t.Fatalf("%v", tr.err)
	}
	pg := tr.Paginate(PageOptions{PageHeight: func(int) float64 { return h }})
	return &page{t: t, doc: doc, tr: tr}, pg
}

// pageOf returns the page index of a y and the offset in it.
func pageOf(pg *Pagination, y float64) (int, float64) {
	for i, p := range pg.Pages {
		if y >= p.Top-pageEps && y < p.Top+p.H-pageEps {
			return i, y - p.Top
		}
	}
	return -1, 0
}

// noLineStraddles checks that no line box crosses a page boundary.
func noLineStraddles(t *testing.T, p *page, pg *Pagination) {
	t.Helper()
	walkBoxes(p.tr.Root, func(b *Box) bool {
		for _, ln := range b.lines {
			top := b.ay + ln.y
			bot := top + ln.h
			i, _ := pageOf(pg, top)
			j, _ := pageOf(pg, bot-0.5)
			if i != j {
				t.Errorf("line at %.1f-%.1f straddles pages %d/%d", top, bot, i, j)
			}
		}
		return true
	})
}

func TestPaginateParagraphs(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<style>body{margin:0;font:16px/20px sans-serif} p{margin:0 0 10px}</style>`)
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&sb, "<p id=p%d>Paragraph %d with some words that wrap onto several lines in a narrow page column for testing purposes.</p>", i, i)
	}
	p, pg := paged(t, sb.String(), 300, 200)
	if len(pg.Pages) < 10 {
		t.Fatalf("pages = %d, want many", len(pg.Pages))
	}
	noLineStraddles(t, p, pg)
	// every page starts at its top: Page tops are contiguous
	for i := 1; i < len(pg.Pages); i++ {
		if math.Abs(pg.Pages[i].Top-(pg.Pages[i-1].Top+pg.Pages[i-1].H)) > 0.01 {
			t.Fatalf("page %d top %.2f not contiguous", i, pg.Pages[i].Top)
		}
	}
}

func TestPaginateForcedBreaks(t *testing.T) {
	src := `<style>body{margin:0} div{height:50px}</style>
<div id=a>a</div><div id=b style="break-before:page">b</div><div id=c style="page-break-before:always">c</div>
<div id=d style="break-after:page">d</div><div id=e>e</div>`
	p, pg := paged(t, src, 300, 400)
	if len(pg.Pages) != 4 {
		t.Fatalf("pages = %d, want 4", len(pg.Pages))
	}
	for id, want := range map[string]int{"a": 0, "b": 1, "c": 2, "d": 2, "e": 3} {
		i, off := pageOf(pg, p.box(id).Min.Y)
		if i != want {
			t.Errorf("#%s on page %d, want %d", id, i, want)
		}
		if id != "d" && off > 0.5 {
			t.Errorf("#%s at %.1f in its page, want the top", id, off)
		}
	}
}

func TestPaginateNoTrailingBlankPage(t *testing.T) {
	_, pg := paged(t, `<style>body{margin:0}</style><div style="height:50px;break-after:page">x</div>`, 300, 400)
	if len(pg.Pages) != 1 {
		t.Fatalf("pages = %d, want 1", len(pg.Pages))
	}
}

func TestPaginateLeftRight(t *testing.T) {
	src := `<style>body{margin:0} div{height:50px}</style>
<div id=a>a</div><div id=b style="break-before:right">b</div>`
	p, pg := paged(t, src, 300, 400)
	// as Chromium: a page break, no blank page (blankPages)
	want := 1
	if blankPages {
		want = 2 // page 0 is a right page: page 1 is blank
	}
	if i, _ := pageOf(pg, p.box("b").Min.Y); i != want {
		t.Fatalf("#b on page %d, want %d", i, want)
	}
	if blankPages && !pg.Pages[1].Blank {
		t.Errorf("page 1 not blank")
	}
}

func TestPaginateMonolithic(t *testing.T) {
	src := `<style>body{margin:0}</style>
<div style="height:150px"></div>
<img id=i width=100 height=100 style="display:block">
<div id=av style="break-inside:avoid;margin-top:100px"><div style="height:60px"></div><div style="height:60px"></div></div>`
	p, pg := paged(t, src, 300, 200)
	if i, off := pageOf(pg, p.box("i").Min.Y); i != 1 || off > 0.5 {
		t.Errorf("img on page %d at %.1f, want top of page 1", i, off)
	}
	if i, off := pageOf(pg, p.box("av").Min.Y); i != 2 || off > 0.5 {
		t.Errorf("avoid block on page %d at %.1f, want top of page 2", i, off)
	}
}

func TestPaginateWidowsOrphans(t *testing.T) {
	// 10 lines of 20px; page of 170px holds 8.5 lines, with 4 lines of
	// spacer before: orphans/widows 3 decide where the paragraph breaks
	var words strings.Builder
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&words, "<span style='display:inline-block;width:250px'>line%d</span> ", i)
	}
	src := `<style>body{margin:0;font:16px/20px sans-serif} p{margin:0;orphans:3;widows:3}</style>
<div style="height:130px"></div><p id=p>` + words.String() + `</p>`
	p, pg := paged(t, src, 300, 170)
	b := p.tr.boxOf[p.doc.GetElementByID("p")]
	if b == nil || len(b.lines) != 10 {
		t.Fatalf("lines: %v", b)
	}
	// 2 lines would fit at the bottom of page 0 (130..170): fewer than
	// orphans=3, so the paragraph starts on page 1
	if i, _ := pageOf(pg, b.ay+b.lines[0].y); i != 1 {
		t.Errorf("first line on page %d, want 1 (orphans)", i)
	}
	noLineStraddles(t, p, pg)
	// widows: 10 lines from the top of page 1 (8 fit): 2 widows < 3,
	// so the break moves up to leave 3 lines on page 2
	cnt := map[int]int{}
	for _, ln := range b.lines {
		i, _ := pageOf(pg, b.ay+ln.y)
		cnt[i]++
	}
	if cnt[2] < 3 {
		t.Errorf("lines per page %v, want at least 3 widows on page 2", cnt)
	}
}

func TestPaginateTableRepeatsHeader(t *testing.T) {
	var rows strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&rows, "<tr><td style='height:30px'>r%d</td></tr>", i)
	}
	src := `<style>body{margin:0} table{border-spacing:0} td,th{padding:0}</style>
<table><thead><tr><th style="height:20px">H</th></tr></thead><tbody>` + rows.String() + `</tbody></table>`
	p, pg := paged(t, src, 300, 200)
	if len(pg.Pages) < 6 {
		t.Fatalf("pages = %d", len(pg.Pages))
	}
	heads := 0
	for _, r := range pg.repeats {
		if r.box.Style.Display.Inner == css.DisplayTableHeaderGroup {
			heads++
			if math.Abs(r.y-pg.Pages[r.page].Top) > 0.5 {
				t.Errorf("header repeat at %.1f, page top %.1f", r.y, pg.Pages[r.page].Top)
			}
		}
	}
	if heads != len(pg.Pages)-1 {
		t.Errorf("header repeated %d times on %d pages", heads, len(pg.Pages))
	}
	// rows are never split and start below the repeated header
	walkBoxes(p.tr.Root, func(b *Box) bool {
		if b.kind == kindRow {
			i, off := pageOf(pg, b.ay)
			j, _ := pageOf(pg, b.ay+b.H-0.5)
			if i != j {
				t.Errorf("row at %.1f split across pages", b.ay)
			}
			if i > 0 && off < 20-0.5 && b.Parent.Style.Display.Inner != css.DisplayTableHeaderGroup {
				t.Errorf("row at %.1f overlaps the repeated header (offset %.1f)", b.ay, off)
			}
		}
		return true
	})
	// painting a page works and paints the header copy
	img := image.NewRGBA(image.Rect(0, 0, 300, 200))
	c := gfx.NewCanvas(img)
	p.tr.PaintPage(c, pg, 2, 300)
}

func TestPaginateFixedRepeated(t *testing.T) {
	src := `<style>body{margin:0}</style><div id=f style="position:fixed;top:0;height:10px;width:10px;background:red"></div>
<div style="height:1000px"></div>`
	p, pg := paged(t, src+`<style>#f{print-color-adjust:exact}</style>`, 300, 200)
	if len(pg.Pages) != 5 {
		t.Fatalf("pages = %d", len(pg.Pages))
	}
	b := p.tr.boxOf[p.doc.GetElementByID("f")]
	if b == nil || math.Abs(b.ay) > 0.5 {
		t.Fatalf("fixed box moved: %v", b)
	}
	for i := range pg.Pages {
		img := image.NewRGBA(image.Rect(0, 0, 300, 200))
		c := gfx.NewCanvas(img)
		p.tr.PaintPage(c, pg, i, 300)
		if px := img.RGBAAt(5, 5); px.R < 200 {
			t.Errorf("page %d: fixed box not painted (%v)", i, px)
		}
	}
}

func TestPaginateBackgroundsOff(t *testing.T) {
	src := `<style>body{margin:0}</style><div style="height:50px;background:rgb(0,0,255)"></div>
<div style="height:50px;background:rgb(0,0,255);print-color-adjust:exact"></div>`
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	r.SetMedia(css.MediaEnv{Width: 100, Height: 200, DPR: 1, Print: true})
	tr := Layout(doc, r, resource.Null{}, Viewport{W: 100, H: 200, DPR: 1, NoScrollbars: true})
	pg := tr.Paginate(PageOptions{})
	img := image.NewRGBA(image.Rect(0, 0, 100, 200))
	c := gfx.NewCanvas(img)
	c.FillRect(geom.RectXYWH(0, 0, 100, 200), gfx.Solid{R: 255, G: 255, B: 255, A: 255})
	tr.PaintPage(c, pg, 0, 100)
	if px := img.RGBAAt(5, 25); px.B != 255 || px.R != 255 {
		t.Errorf("economy background painted: %v", px)
	}
	if px := img.RGBAAt(5, 75); px.B != 255 || px.R != 0 {
		t.Errorf("print-color-adjust:exact background not painted: %v", px)
	}
}

// Printed without backgrounds, a box with a background color (any alpha)
// or image still hides what it covers: Chromium paints it opaque white
// (a fixed cookie banner over the article text of every page).
func TestPaginateBackgroundsOffCovers(t *testing.T) {
	src := `<style>body{margin:0}.u{position:absolute;left:0;width:100px;height:20px}</style>
<div style="height:200px;background:#000;print-color-adjust:exact"></div>
<div class=u style="top:0;background:rgba(0,0,255,.3)"></div>
<div class=u style="top:40px;background-image:linear-gradient(red,blue)"></div>
<div class=u style="top:80px"></div>
<div class=u style="position:fixed;top:120px;background:#c00"></div>`
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	r.SetMedia(css.MediaEnv{Width: 100, Height: 200, DPR: 1, Print: true})
	tr := Layout(doc, r, resource.Null{}, Viewport{W: 100, H: 200, DPR: 1, NoScrollbars: true})
	pg := tr.Paginate(PageOptions{})
	img := image.NewRGBA(image.Rect(0, 0, 100, 200))
	c := gfx.NewCanvas(img)
	tr.PaintPage(c, pg, 0, 100)
	for _, y := range []int{10, 50, 130} {
		if px := img.RGBAAt(5, y); px != (color.RGBA{255, 255, 255, 255}) {
			t.Errorf("y=%d: %v, want opaque white", y, px)
		}
	}
	if px := img.RGBAAt(5, 90); px != (color.RGBA{0, 0, 0, 255}) {
		t.Errorf("box without background painted: %v", px)
	}
}

// An empty block (an ad slot, a spacer) is fragmented where the page
// ends, as in Chromium, instead of moving whole to the next page.
func TestPaginateEmptyBlockFragments(t *testing.T) {
	for _, slot := range []string{`<div id=e style="height:100px"></div>`,
		`<div id=e style="height:100px;overflow:hidden;position:relative"><span style="position:absolute;top:50%">x</span></div>`,
		`<div id=e><div style="height:100px"></div></div>`} {
		p, pg := paged(t, `<style>body{margin:0}</style><div style="height:150px"></div>`+slot+`<div id=a style="height:20px"></div>`, 300, 200)
		if k, off := pageOf(pg, p.box("e").Min.Y); k != 0 || math.Abs(off-150) > 0.01 {
			t.Errorf("%s: slot on page %d at %v, want 0 at 150", slot, k, off)
		}
		if k, off := pageOf(pg, p.box("a").Min.Y); k != 1 || math.Abs(off-50) > 0.01 {
			t.Errorf("%s: next block on page %d at %v, want 1 at 50", slot, k, off)
		}
	}
}

// A position: sticky header is printed once, in place (the viewport is
// not scrolled to every page, unlike for position: fixed), as in Chromium.
func TestPaginateStickyOnce(t *testing.T) {
	p, pg := paged(t, `<style>body{margin:0}</style><div style="position:sticky;top:0;height:20px;background:rgb(0,0,255);print-color-adjust:exact"></div>
<div style="height:500px"></div>`, 100, 200)
	if len(pg.Pages) < 3 {
		t.Fatalf("pages = %d", len(pg.Pages))
	}
	for i := range pg.Pages {
		img := image.NewRGBA(image.Rect(0, 0, 100, 200))
		p.tr.PaintPage(gfx.NewCanvas(img), pg, i, 100)
		if blue := img.RGBAAt(5, 5).B == 255; blue != (i == 0) {
			t.Errorf("page %d: sticky header painted = %v", i, blue)
		}
	}
}

// The trailing margin of the last block is truncated at the end of the
// content: no page for it alone (Chromium); padding still counts.
func TestPaginateTrailingMargin(t *testing.T) {
	for _, tc := range []struct {
		src   string
		pages int
	}{
		{`<style>body{margin:0}p{margin:0 0 30px}</style><p style="height:190px"></p><p style="height:200px"></p>`, 2},
		{`<style>body{margin:0 0 30px}</style><div><div style="height:400px;margin-bottom:50px"></div></div>`, 2},
		{`<style>body{margin:0;padding-bottom:30px}</style><div style="height:400px"></div>`, 3},
		{`<style>body{margin:0}</style><div style="height:400px"></div><div style="height:30px"></div>`, 3},
	} {
		_, pg := paged(t, tc.src, 300, 200)
		if len(pg.Pages) != tc.pages {
			t.Errorf("%s: pages = %d, want %d", tc.src, len(pg.Pages), tc.pages)
		}
	}
}

func TestPaginateHostile(t *testing.T) {
	// huge heights and deep nesting must stay bounded
	src := `<div style="height:1e9px"></div>` + strings.Repeat("<div style='break-before:page'>", 300) + "x"
	_, pg := paged(t, src, 100, 100)
	if len(pg.Pages) > maxPages {
		t.Fatalf("pages = %d", len(pg.Pages))
	}
}

func TestPaginateTallUnbreakableFragments(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&sb, "<p>Paragraph %d of a wrapper with overflow hidden, which must still break between lines.</p>", i)
	}
	src := `<style>body{margin:0;font:16px/20px sans-serif}</style><div style="overflow:hidden">` + sb.String() + `</div>
<table><tr><td>` + sb.String() + `</td><td>short</td></tr></table>
<div style="display:flex"><div>` + sb.String() + `</div></div>`
	p, pg := paged(t, src, 300, 250)
	if len(pg.Pages) < 10 {
		t.Fatalf("pages = %d", len(pg.Pages))
	}
	noLineStraddles(t, p, pg)
}

func TestPaginateRandom(t *testing.T) {
	n := 150
	if testing.Short() {
		n = 30
	}
	rng := rand.New(rand.NewSource(7))
	for i := 0; i < n; i++ {
		src := randomDoc(rng)
		doc := html.ParseString(src, html.ParseOptions{})
		r := style.NewResolver(doc)
		w := float64(50 + rng.Intn(700))
		h := float64(20 + rng.Intn(400))
		r.SetMedia(css.MediaEnv{Width: w, Height: h, DPR: 1, Print: true})
		tr := Layout(doc, r, resource.Null{}, Viewport{W: w, H: h, DPR: 1, NoScrollbars: true})
		pg := tr.Paginate(PageOptions{PageHeight: func(k int) float64 { return h + float64(k%3)*7 }, Backgrounds: rng.Intn(2) == 0})
		if tr.err != nil {
			t.Fatalf("doc %d: %v\n%s", i, tr.err, src)
		}
		if len(pg.Pages) == 0 || len(pg.Pages) > maxPages {
			t.Fatalf("doc %d: %d pages", i, len(pg.Pages))
		}
		img := image.NewRGBA(image.Rect(0, 0, 100, 100))
		for k := range pg.Pages {
			if k > 20 {
				break
			}
			c := gfx.NewCanvas(img)
			c.SetTransform(geom.Scale(0.25, 0.25))
			tr.PaintPage(c, pg, k, w)
		}
		if tr.err != nil {
			t.Fatalf("doc %d paint: %v\n%s", i, tr.err, src)
		}
	}
}

func TestPaginateMarginTruncation(t *testing.T) {
	// the break falls in the 60px margin between the blocks: the second
	// starts at the top of page 2 (margins adjoining an unforced break
	// are truncated); the blocks avoid breaks inside (empty blocks
	// fragment)
	p, pg := paged(t, `<style>body{margin:0}div{height:180px;break-inside:avoid}#b{margin-top:60px}</style><div id=a></div><div id=b></div><div id=c></div>`, 300, 200)
	b, c := p.box("b"), p.box("c")
	if k, off := pageOf(pg, b.Min.Y); k != 1 || math.Abs(off) > 0.01 {
		t.Fatalf("b on page %d at %v", k, off)
	}
	if k, off := pageOf(pg, c.Min.Y); k != 2 || math.Abs(off) > 0.01 {
		t.Fatalf("c on page %d at %v", k, off)
	}
	if len(pg.Pages) != 3 {
		t.Fatalf("pages = %d", len(pg.Pages))
	}
}
