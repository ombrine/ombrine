package engine

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
	"browser/internal/geom"
)

// findRec records OnFind results.
type findRec struct {
	mu sync.Mutex
	rs []FindResult
}

func (r *findRec) add(x FindResult) { r.mu.Lock(); r.rs = append(r.rs, x); r.mu.Unlock() }

func (r *findRec) snapshot() []FindResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]FindResult(nil), r.rs...)
}

func newFindPage(t *testing.T, page string, mod ...func(*Config)) (*testPage, *findRec) {
	t.Helper()
	rec := &findRec{}
	s := newServer(t, map[string]string{"/p": page, "/q": "<!doctype html><p>other page</p>"})
	tp := newTestPage(t, false, append([]func(*Config){func(c *Config) { c.OnFind = rec.add }}, mod...)...)
	tp.load(s.URL + "/p")
	return tp, rec
}

// find runs Page.Find and waits for its final result.
func (tp *testPage) find(rec *findRec, q string, o FindOptions) FindResult {
	tp.t.Helper()
	n := len(rec.snapshot())
	tp.Find(q, o)
	var last FindResult
	tp.waitFor("find result", func(d *Doc) bool {
		rs := rec.snapshot()
		if len(rs) > n && rs[len(rs)-1].Final {
			last = rs[len(rs)-1]
			return true
		}
		return false
	})
	return last
}

func wantFind(t *testing.T, what string, got FindResult, active, total int) {
	t.Helper()
	if got.Active != active || got.Total != total || !got.Final {
		t.Errorf("%s: %+v, want active %d of %d (final)", what, got, active, total)
	}
}

func TestFindNextBackwardWrap(t *testing.T) {
	tp, rec := newFindPage(t, `<!doctype html><body style="margin:0;font:16px sans-serif">
<p>one needle</p><p>two Nee<b>dle</b></p><div>NEEDLE</div><div>nee</div><div>dle (no match across blocks)</div>
<p>n&eacute;&eacute;dle <span style="display:none">needle</span><span style="visibility:hidden">needle</span></p>
<script>var needle</script></body>`)
	r := tp.find(rec, "needle", FindOptions{})
	wantFind(t, "new search", r, 1, 4)
	r = tp.find(rec, "needle", FindOptions{FindNext: true})
	wantFind(t, "next", r, 2, 4)
	r = tp.find(rec, "needle", FindOptions{FindNext: true})
	r = tp.find(rec, "needle", FindOptions{FindNext: true})
	wantFind(t, "next x3", r, 4, 4)
	r = tp.find(rec, "needle", FindOptions{FindNext: true})
	wantFind(t, "wrap forward", r, 1, 4)
	r = tp.find(rec, "needle", FindOptions{FindNext: true, Backward: true})
	wantFind(t, "wrap backward", r, 4, 4)
	r = tp.find(rec, "needle", FindOptions{FindNext: true, Backward: true})
	wantFind(t, "backward", r, 3, 4)
	r = tp.find(rec, "NEEDLE", FindOptions{CaseSensitive: true})
	wantFind(t, "case-sensitive", r, 1, 1)
	// typing more keeps the place: "nee" active on match 3 (NEEDLE)...
	tp.find(rec, "", FindOptions{})
	r = tp.find(rec, "nee", FindOptions{})
	r = tp.find(rec, "nee", FindOptions{FindNext: true})
	r = tp.find(rec, "nee", FindOptions{FindNext: true})
	wantFind(t, "nee x3", r, 3, 5)
	r = tp.find(rec, "need", FindOptions{})
	wantFind(t, "need after nee#3 (NEEDLE)", r, 3, 4)
	r = tp.find(rec, "zzz", FindOptions{})
	wantFind(t, "no match", r, 0, 0)
	r = tp.find(rec, "", FindOptions{})
	wantFind(t, "empty query", r, 0, 0)
	// stop with selectActive: the active match becomes the selection
	tp.find(rec, "", FindOptions{})
	tp.find(rec, "dle", FindOptions{})
	r = tp.find(rec, "dle", FindOptions{FindNext: true})
	wantFind(t, "dle next", r, 2, 5)
	tp.StopFind(true)
	tp.do(func(d *Doc) {
		if s := d.Document().Selection().String(); s != "dle" {
			t.Errorf("selection after StopFind(true) = %q", s)
		}
		if n := strings.TrimSpace(d.Document().Selection().Range().StartContainer().Data); n != "dle" {
			t.Errorf("selection in %q, want the <b> text", n)
		}
		if tr := d.Layout(); tr != nil {
			d.ds.syncSelection(tr)
			if len(tr.Highlights) != 0 {
				t.Errorf("%d highlights after StopFind", len(tr.Highlights))
			}
		}
	})
}

// The first match at or after the top of the viewport is active, and the
// active match is scrolled into view, inside a nested scroller below the
// fold too.
func TestFindScrollIntoView(t *testing.T) {
	tp, rec := newFindPage(t, `<!doctype html><body style="margin:0;font:16px/20px sans-serif">
<p>needle at the top</p><div style="height:2000px"></div><p id=mid>needle in the middle</p><div style="height:2000px"></div>
<div id=sc style="height:200px;overflow:auto;border:5px solid #000"><div style="height:1500px"></div><p>deep needle</p><div style="height:500px"></div></div>
<div style="height:3000px"></div></body>`)
	tp.do(func(d *Doc) { d.ds.scrollTo(0, 1000) })
	r := tp.find(rec, "needle", FindOptions{})
	wantFind(t, "from the viewport top", r, 2, 3)
	check := func(what string, i int) {
		tp.do(func(d *Doc) {
			ds := d.ds
			tr := ds.layoutTree()
			ds.syncSelection(tr)
			rs, has := matchRects(tr, 3)
			if !has[i] {
				t.Fatalf("%s: no rect", what)
			}
			view := geom.RectXYWH(ds.scrollX, ds.scrollY, 800, 600)
			if !rectIn(rs[i], view) {
				t.Errorf("%s: match %v not in the viewport %v", what, rs[i], view)
			}
			if i == 2 {
				sc := d.Document().GetElementByID("sc")
				bb, _ := tr.BorderBox(sc)
				if !rectIn(rs[i], bb) {
					t.Errorf("%s: match %v not in its scroller %v", what, rs[i], bb)
				}
				if _, y := tr.ScrollPosition(sc); y < 1000 {
					t.Errorf("%s: scroller scrollTop %v", what, y)
				}
			}
		})
	}
	check("middle", 1)
	r = tp.find(rec, "needle", FindOptions{FindNext: true})
	wantFind(t, "next", r, 3, 3)
	check("nested scroller", 2)
	r = tp.find(rec, "needle", FindOptions{FindNext: true})
	wantFind(t, "wrap", r, 1, 3)
	check("top", 0)
}

// Highlights are painted (yellow, the active match orange) and the tile
// cache, the damage-tracked direct path and stationary frames never show
// stale highlights.
func TestFindHighlightPaint(t *testing.T) {
	page := `<!doctype html><body style="margin:0;font:20px/30px sans-serif;background:#fff"><p id=x>The needle and another needle, <b>nee</b>dle.</p>` +
		tileFiller(40, "") + `</body>`
	tp, rec := newFindPage(t, page)
	r := tp.find(rec, "needle", FindOptions{})
	wantFind(t, "find", r, 1, 3)
	img, err := tp.Screenshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("BROWSERGO_FIND_PNG"); dir != "" {
		if f, err := os.Create(filepath.Join(dir, "find-highlights.png")); err == nil {
			_ = png.Encode(f, img)
			f.Close()
		}
	}
	yellow, orange := countRGB(img, 255, 255, 0), countRGB(img, 255, 150, 50)
	if yellow < 200 || orange < 100 {
		t.Errorf("highlight pixels: %d yellow, %d orange", yellow, orange)
	}
	// the active (first) match is left of the others on the first line
	if ox, yx := firstX(img, 255, 150, 50), firstX(img, 255, 255, 0); ox < 0 || yx < 0 || ox > yx {
		t.Errorf("active highlight at x=%d, other at x=%d", ox, yx)
	}
	for _, direct := range []bool{false, true} {
		t.Run(fmt.Sprintf("direct=%v", direct), func(t *testing.T) {
			forceDirectPaint = direct
			defer func() { forceDirectPaint = false }()
			tp.do(func(d *Doc) { tileStep(t, d, "initial", !direct) })
			tp.find(rec, "paragraph", FindOptions{})
			tp.do(func(d *Doc) { tileStep(t, d, "new query", !direct) })
			for i := 0; i < 3; i++ {
				tp.find(rec, "paragraph", FindOptions{FindNext: true})
				tp.do(func(d *Doc) { tileStep(t, d, fmt.Sprintf("next %d", i), !direct) })
			}
			tp.find(rec, "paragraph", FindOptions{FindNext: true, Backward: true})
			tp.do(func(d *Doc) {
				tileStep(t, d, "backward", !direct)
				d.ds.scrollTo(0, 0)
				tileStep(t, d, "scroll to top", !direct)
			})
			tp.find(rec, "a link", FindOptions{})
			tp.do(func(d *Doc) { tileStep(t, d, "another query", !direct) })
			tp.StopFind(false)
			tp.do(func(d *Doc) {
				tileStep(t, d, "stopped", !direct)
				if n := countRGB(d.ds.p.frame, 255, 255, 0) + countRGB(d.ds.p.frame, 255, 150, 50); n != 0 {
					t.Errorf("%d highlight pixels after StopFind", n)
				}
			})
			tp.find(rec, "needle", FindOptions{})
			tp.do(func(d *Doc) {
				d.ds.scrollTo(0, 0)
				tileStep(t, d, "needle again", !direct)
			})
		})
	}
}

func countRGB(img *image.RGBA, r, g, b uint8) int {
	n := 0
	for i := 0; i+3 < len(img.Pix); i += 4 {
		if img.Pix[i] == r && img.Pix[i+1] == g && img.Pix[i+2] == b {
			n++
		}
	}
	return n
}

func firstX(img *image.RGBA, r, g, b uint8) int {
	for x := 0; x < img.Rect.Dx(); x++ {
		for y := 0; y < 40 && y < img.Rect.Dy(); y++ {
			if c := img.RGBAAt(x, y); c.R == r && c.G == g && c.B == b {
				return x
			}
		}
	}
	return -1
}

// A large page is searched in steps (intermediate results are not
// final) and the match cap stops the search.
func TestFindIncrementalAndCap(t *testing.T) {
	old := findStepBudget
	findStepBudget = 500 * time.Microsecond
	defer func() { findStepBudget = old }()
	var b strings.Builder
	b.WriteString("<!doctype html><body>")
	for i := 0; i < 3000; i++ {
		fmt.Fprintf(&b, "<p>row %d: a needle in <i>a</i> haystack%s</p>", i, map[bool]string{true: " plus a second needle", false: ""}[i%2 == 0])
	}
	tp, rec := newFindPage(t, b.String())
	start := time.Now()
	r := tp.find(rec, "haystack", FindOptions{})
	wantFind(t, "3000 rows", r, 1, 1000)
	if !r.Capped {
		t.Errorf("not capped: %+v", r)
	}
	n0 := len(rec.snapshot())
	r = tp.find(rec, "second needle", FindOptions{})
	wantFind(t, "1500 matches", r, 1, 1000)
	r = tp.find(rec, "row 2999:", FindOptions{})
	wantFind(t, "last row", r, 1, 1)
	if r.Capped {
		t.Errorf("capped: %+v", r)
	}
	inter := 0
	for _, x := range rec.snapshot()[n0:] {
		if !x.Final {
			inter++
		}
	}
	if inter == 0 {
		t.Errorf("no intermediate results with a 0.5ms step budget")
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("searches took %v", d)
	}
}

// Matches follow DOM changes; a navigation ends find.
func TestFindDocumentChanges(t *testing.T) {
	tp, rec := newFindPage(t, `<!doctype html><body><p id=a>needle one</p><p id=b>needle two</p><p id=c>needle three</p></body>`)
	r := tp.find(rec, "needle", FindOptions{})
	wantFind(t, "find", r, 1, 3)
	tp.find(rec, "needle", FindOptions{FindNext: true})
	tp.do(func(d *Doc) {
		doc := d.Document()
		doc.GetElementByID("a").Remove()
		p := doc.CreateElement("p")
		p.AppendChild(doc.CreateTextNode("needle four, needle five"))
		doc.Body().AppendChild(p)
	})
	tp.waitFor("rerun", func(d *Doc) bool {
		rs := rec.snapshot()
		return rs[len(rs)-1].Total == 4 && rs[len(rs)-1].Final
	})
	rs := rec.snapshot()
	wantFind(t, "after the mutation", rs[len(rs)-1], 1, 4) // "needle two" stays active
	tp.do(func(d *Doc) {
		f := &d.ds.p.findSt
		if m := f.matches[f.active]; strings.TrimSpace(m.StartNode.Data) != "needle two" {
			t.Errorf("active match in %q", m.StartNode.Data)
		}
	})
	n := len(rec.snapshot())
	tp.load(strings.TrimSuffix(tp.url(), "/p") + "/q")
	tp.do(func(d *Doc) { d.ds.p.dirty = true; d.ds.p.renderStep() })
	tp.waitFor("navigation report", func(d *Doc) bool { return len(rec.snapshot()) > n })
	rs = rec.snapshot()
	if l := rs[len(rs)-1]; l.Total != 0 || !l.Final {
		t.Errorf("after navigation: %+v", l)
	}
	r = tp.find(rec, "page", FindOptions{})
	wantFind(t, "new document", r, 1, 1)
}

func TestFindHostileQueries(t *testing.T) {
	tp, rec := newFindPage(t, `<!doctype html><body><p>a&#x301;&#x301; &#x1F600; שלום `+strings.Repeat("ab", 2000)+`</p></body>`)
	for _, q := range []string{strings.Repeat("ab", 100000), "\xff\xfe\xfd", "\u0301", "\U0001F600", strings.Repeat("\u0301", 3000), "\x00", " "} {
		r := tp.find(rec, q, FindOptions{})
		if !r.Final || len(r.Query) > 4*1000 {
			t.Errorf("query %q...: %+v", q[:min(len(q), 8)], FindResult{Active: r.Active, Total: r.Total, Final: r.Final})
		}
	}
	// a 4000-rune query is truncated to 1000 runes: 4 matches in "ab"x2000
	if r := tp.find(rec, strings.Repeat("ab", 2000), FindOptions{}); r.Total != 4 {
		t.Errorf("truncated query: %d matches, want 4", r.Total)
	}
}

func rectIn(r, outer geom.Rect) bool {
	return r.Min.X >= outer.Min.X && r.Min.Y >= outer.Min.Y && r.Max.X <= outer.Max.X && r.Max.Y <= outer.Max.Y
}

// Matches in hidden=until-found content and in closed <details> count
// (Chromium: the Wikipedia "Web browser" undercount came from collapsed
// navbox rows); making one active runs the ancestor revealing algorithm
// (beforematch, hidden attribute removed, details opened) and scrolls it
// into view. Plain hidden content stays unsearchable.
func TestFindRevealHidden(t *testing.T) {
	rec := &findRec{}
	s := newServer(t, map[string]string{"/p": `<!doctype html><body style="margin:0;font:16px/20px sans-serif">
<p>needle one</p><div style="height:3000px"></div>
<div id=h hidden=until-found><p>needle two</p></div><div style="height:3000px"></div>
<details id=d><summary>s</summary><p>needle three</p></details><div style="height:3000px"></div>
<div hidden>needle never</div><table><tr hidden><td>needle never</td></tr></table></body>`})
	tp := newTestPage(t, true, func(c *Config) { c.OnFind = rec.add })
	tp.load(s.URL + "/p")
	var events []string
	tp.do(func(d *Doc) {
		d.Document().GetElementByID("h").AddEventListener("beforematch", &dom.Listener{Callback: func(e *dom.Event) {
			events = append(events, fmt.Sprintf("%s bubbles=%v hidden=%v", e.Type, e.Bubbles, e.Target.(*dom.Node).HasAttribute("hidden")))
		}})
	})
	r := tp.find(rec, "needle", FindOptions{})
	wantFind(t, "new search", r, 1, 3)
	inView := func(what string, i int) {
		t.Helper()
		tp.do(func(d *Doc) {
			ds := d.ds
			tr := ds.layoutTree()
			ds.syncSelection(tr)
			rs, has := matchRects(tr, 3)
			if !has[i] {
				t.Fatalf("%s: match %d has no rectangle (not revealed)", what, i+1)
			}
			if view := geom.RectXYWH(ds.scrollX, ds.scrollY, 800, 600); !rectIn(rs[i], view) {
				t.Errorf("%s: match %v not in the viewport %v", what, rs[i], view)
			}
		})
	}
	r = tp.find(rec, "needle", FindOptions{FindNext: true})
	wantFind(t, "next: until-found", r, 2, 3)
	tp.do(func(d *Doc) {
		if d.Document().GetElementByID("h").HasAttribute("hidden") {
			t.Error("hidden attribute not removed")
		}
	})
	if fmt.Sprint(events) != "[beforematch bubbles=true hidden=true]" {
		t.Errorf("events %q", events)
	}
	inView("until-found", 1)
	r = tp.find(rec, "needle", FindOptions{FindNext: true})
	wantFind(t, "next: details", r, 3, 3)
	tp.do(func(d *Doc) {
		if !d.Document().GetElementByID("d").HasAttribute("open") {
			t.Error("details not opened")
		}
	})
	inView("details", 2)
}

// Ending find with the active match selected (Escape) focuses the match's
// focusable ancestor, as Chromium does, so that Enter follows the link the
// match is in instead of re-activating the element focused before (gov.uk:
// Ctrl+F "Benefits", Escape, Enter re-opened the Menu button).
func TestFindEscapeFocusesLink(t *testing.T) {
	tp, rec := newFindPage(t, `<!doctype html><body style="font:16px sans-serif">
<button id=b>Menu</button><p>Some text. <a href="#dest" id=l>Benefits</a> and <span id=s>plain</span> text.</p>
<div style="height:2000px"></div><h2 id=dest>Destination reached</h2></body>`)
	tp.click("b")
	focused := func() string {
		id := ""
		tp.do(func(d *Doc) {
			if f := d.Document().Focused(); f != nil {
				id = f.ID()
			}
		})
		return id
	}
	if f := focused(); f != "b" {
		t.Fatalf("focus %q after clicking the button", f)
	}
	wantFind(t, "find", tp.find(rec, "benefits", FindOptions{}), 1, 1)
	tp.StopFind(true)
	tp.idle()
	if f := focused(); f != "l" {
		t.Fatalf("focus %q after StopFind(true), want the link", f)
	}
	tp.do(func(d *Doc) {
		if s := d.Document().Selection().String(); s != "Benefits" {
			t.Errorf("selection %q", s)
		}
	})
	tp.key("Enter", 0)
	tp.waitFor("link followed", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "#dest") })
	// a match in no focusable element clears the focus (Chromium)
	tp.click("b")
	wantFind(t, "find plain", tp.find(rec, "plain", FindOptions{}), 1, 1)
	tp.StopFind(true)
	tp.idle()
	if f := focused(); f != "" {
		t.Errorf("focus %q after a match outside focusable elements", f)
	}
	// StopFind(false) (the find bar closed by navigation etc.) leaves focus alone
	tp.click("b")
	tp.find(rec, "benefits", FindOptions{})
	tp.StopFind(false)
	tp.idle()
	if f := focused(); f != "b" {
		t.Errorf("focus %q after StopFind(false)", f)
	}
}
