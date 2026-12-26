package engine

import (
	"strings"
	"testing"
	"time"

	"browser/internal/gctune"
	"browser/platform"
)

// TestShowOutOfMemoryRecountAfterForceGC verifies that showOutOfMemory
// schedules its last Recount(true) retry strictly after gctune.ForceGCDelay()
// so it is not skipped by the process-wide forced-GC rate limiter when a
// collection just ran.
func TestShowOutOfMemoryRecountAfterForceGC(t *testing.T) {
	oldInt := gctune.ForceGCInterval()
	gctune.SetForceGCInterval(5500 * time.Millisecond)
	t.Cleanup(func() {
		gctune.SetForceGCInterval(oldInt)
		gctune.ResetForceGC()
	})
	gctune.ResetForceGC()
	gctune.ForceGC()
	ran0, _ := gctune.ForceGCStats()

	tp := newWebPage(t)
	tp.load("data:text/html,<p>oom-recount</p>")
	tp.do(func(d *Doc) {
		d.ds.p.showOutOfMemory()
	})
	deadline := time.Now().Add(6500 * time.Millisecond)
	for time.Now().Before(deadline) {
		ran, _ := gctune.ForceGCStats()
		if ran > ran0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	ran, skipped := gctune.ForceGCStats()
	t.Fatalf("Recount(true) GC did not run after ForceGCDelay(): ran=%d (was %d), skipped=%d", ran, ran0, skipped)
}

// TestAbandonInterruptsLayout verifies that Page.Abandon causes the
// document's InterruptHook (polled by layout) to report true while the
// abandoned task is still running.
func TestAbandonInterruptsLayout(t *testing.T) {
	tp := loadPage(t, `<div id=a>hello</div>`)
	var before, after bool
	tp.do(func(d *Doc) {
		ds := d.ds
		before = ds.doc.Interrupted()
		ds.p.Abandon()
		after = ds.doc.Interrupted()
	})
	if before {
		t.Fatal("document reported Interrupted before Abandon")
	}
	if !after {
		t.Fatal("document did not report Interrupted after Abandon (layout would not abort)")
	}
}

// TestReferrerCSSImportUsesSheetURLAndPolicy verifies WPT
// referrer-policy/css-integration/child-css behavior: @import fetches
// from an external stylesheet use the importing sheet's URL and its
// response's Referrer-Policy header rather than the document's.
func TestReferrerCSSImportUsesSheetURLAndPolicy(t *testing.T) {
	s := newRefServer(t, map[string]refPage{
		"/p1": {body: `<!doctype html><head><meta name="referrer" content="origin"><link rel=stylesheet href="/ext.css?k=ext"></head><body>x</body>`},
		"/ext.css": {
			hdr:  map[string]string{"Referrer-Policy": "no-referrer"},
			body: `@import url("/c1.css?k=c1");`,
		},
		"/c1.css": {body: `body{color:red}`},

		"/p2": {body: `<!doctype html><head><meta name="referrer" content="no-referrer"><style>@import url("/mid.css?k=mid");</style></head><body>x</body>`},
		"/mid.css": {
			body: `@import url("/c2.css?k=c2");`,
		},
		"/c2.css": {body: `body{color:blue}`},
	})

	tp1 := newWebPage(t)
	tp1.load(s.URL + "/p1?q=1")
	tp1.waitRef(s, "ext", "c1")
	s.expect(t, map[string]string{
		"ext": "SELF/",
		"c1":  "-",
	})

	tp2 := newWebPage(t)
	tp2.load(s.URL + "/p2?q=1")
	tp2.waitRef(s, "mid", "c2")
	s.expect(t, map[string]string{
		"mid": "-",
		"c2":  "SELF/mid.css?k=mid",
	})
}

// TestReferrerModuleImportAndSrcdoc verifies that static module imports
// send the importing module's URL as Referer (not the document URL), and
// that module/script/worker fetches from about:srcdoc use the container
// document's URL as referrer source.
func TestReferrerModuleImportAndSrcdoc(t *testing.T) {
	var s *refServer
	s = newRefServer(t, map[string]refPage{
		"/dir/a.js": {body: `import "/dir/b.js?k=b";`},
		"/dir/b.js": {body: `export const b = 1;`},
		"/dir/c.js": {body: `export const c = 2;`},
	})
	s.pages["/p"] = refPage{body: `<!doctype html><body>
<script type="module" src="/dir/a.js?k=a"></script>
<iframe srcdoc="<script type='module'>import '` + s.URL + `/dir/c.js?k=c';</script>"></iframe>
</body>`}
	tp := newWebPage(t)
	tp.load(s.URL + "/p?q=1")
	tp.waitRef(s, "a", "b", "c")
	s.expect(t, map[string]string{
		"a": "SELF/p?q=1",
		"b": "SELF/dir/a.js?k=a",
		"c": "SELF/p?q=1",
	})
}

// TestMiddleClickPasteRespectsPreventDefault verifies that calling
// preventDefault() on a middle-button mousedown suppresses PRIMARY paste.
func TestMiddleClickPasteRespectsPreventDefault(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!doctype html><body style="margin:0;font-size:20px">
<input id=blocked value="ab" style="font-size:20px">
<input id=allowed value="cd" style="font-size:20px">
<script>
document.getElementById("blocked").addEventListener("mousedown", function(e) {
  if (e.button === 1) e.preventDefault();
});
</script></body>`,
	})
	ps := &fakePrimary{read: "PASTE"}
	tp := newWebPage(t, func(c *Config) { c.Primary = ps })
	tp.load(s.URL + "/p")

	x, y := tp.center("blocked")
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonMiddle, Buttons: 4})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonMiddle})
	tp.idle()
	// Also test unblocked field right after to confirm PRIMARY paste works and gives the goroutine time.
	x2, y2 := tp.center("allowed")
	tp.SendInput(platform.MouseEvent{X: x2, Y: y2, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: x2, Y: y2, Kind: platform.MouseDown, Button: platform.ButtonMiddle, Buttons: 4})
	tp.SendInput(platform.MouseEvent{X: x2, Y: y2, Kind: platform.MouseUp, Button: platform.ButtonMiddle})
	tp.waitFor("allowed paste", func(d *Doc) bool { return d.Document().GetElementByID("allowed").Value() == "cdPASTE" })
	var blockedVal string
	tp.do(func(d *Doc) { blockedVal = d.Document().GetElementByID("blocked").Value() })
	if blockedVal != "ab" {
		t.Fatalf("blocked input value = %q, want %q (preventDefault ignored)", blockedVal, "ab")
	}
}

// TestTripleClickUsesComputedDisplay verifies that triple-click selects
// the nearest block-level ancestor by computed display, not by tag name.
func TestTripleClickUsesComputedDisplay(t *testing.T) {
	tp := loadPage(t, `<div id=outer style="font-size:20px;line-height:24px"><span id=blk style="display:block">first block</span><div id=inl style="display:inline">inline div</div> tail</div>`)
	tripleClick := func(id string) string {
		x, y := tp.center(id)
		tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
		for i := 0; i < 3; i++ {
			tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
			tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
		}
		tp.idle()
		var got string
		tp.do(func(d *Doc) { got = d.ds.selectedText() })
		return got
	}
	if got := tripleClick("blk"); got != "first block" {
		t.Errorf("triple-click on display:block span selected %q, want %q", got, "first block")
	}
	// Wait past dblClickTime (500ms) so the next click starts at clickCount=1.
	time.Sleep(550 * time.Millisecond)
	if got := tripleClick("inl"); !strings.Contains(got, "inline div") || !strings.Contains(got, "tail") {
		t.Errorf("triple-click on display:inline div selected %q, want it to include both 'inline div' and 'tail'", got)
	}
}

// TestSelectAltArrowF4AndScrollbarDrag verifies Alt+ArrowDown/F4 popup
// toggling and dragging the open select popup's scrollbar thumb.
func TestSelectAltArrowF4AndScrollbarDrag(t *testing.T) {
	tp := loadPage(t, selectKeysPage)
	evalJS(tp, "s.focus()")
	tp.key("ArrowDown", platform.ModAlt)
	tp.idle()
	if open, _, _ := tp.popupState(); !open {
		t.Fatal("Alt+ArrowDown did not open select popup")
	}
	tp.key("ArrowUp", platform.ModAlt)
	tp.idle()
	if open, _, _ := tp.popupState(); open {
		t.Fatal("Alt+ArrowUp did not close select popup")
	}
	tp.key("F4", 0)
	tp.idle()
	if open, _, _ := tp.popupState(); !open {
		t.Fatal("F4 did not open select popup")
	}
	// Drag the scrollbar thumb downward: popup should scroll and stay open without picking.
	var sx, sy0, sy1 int
	tp.do(func(d *Doc) {
		pp := d.ds.in.popup
		r := pp.rect
		dpr := d.ds.p.dpr
		sx = int((r.Max.X - 4) * dpr)
		sy0 = int((r.Min.Y + 12) * dpr)
		sy1 = int((r.Max.Y - 12) * dpr)
	})
	tp.mouseAt(platform.MouseMove, sx, sy0, 0)
	tp.mouseAt(platform.MouseDown, sx, sy0, 1)
	tp.moveSync(sx, sy1, 1)
	tp.mouseAt(platform.MouseUp, sx, sy1, 0)
	tp.idle()
	open, _, first := tp.popupState()
	if !open {
		t.Fatal("dragging popup scrollbar closed the popup")
	}
	if first <= 0 {
		t.Fatalf("dragging popup scrollbar did not scroll: first=%d, want > 0", first)
	}
	wantJS(t, tp, "L.length", `0`)
	tp.key("F4", 0)
	tp.idle()
	if open, _, _ := tp.popupState(); open {
		t.Fatal("F4 did not close select popup")
	}
}

// TestContentEditablePlaintextOnlyAndEmptyListItem verifies that
// contenteditable=plaintext-only inserts "\n" when white-space preserves
// newlines, and that Enter in an empty <li> exits the list.
func TestContentEditablePlaintextOnlyAndEmptyListItem(t *testing.T) {
	tp := loadPage(t, `<div id=pt contenteditable="plaintext-only" style="white-space:pre-wrap">AB</div>
<div id=ed contenteditable="true"><ul id=ul><li>one</li><li id=empty><br></li></ul></div>
<div id=ed2 contenteditable="true"><ul id=ul2><li>one</li><li id=mid><br></li><li>two</li></ul></div>`)

	// plaintext-only with pre-wrap: Enter between A and B inserts "\n", not <br>.
	tp.Eval(`var pt=document.getElementById("pt"); pt.focus(); var r=document.createRange(); r.setStart(pt.firstChild,1); r.collapse(true); var s=getSelection(); s.removeAllRanges(); s.addRange(r);`)
	tp.idle()
	tp.key("Enter", 0)
	tp.idle()
	wantJS(t, tp, `document.getElementById("pt").innerHTML`, `"A\nB"`)

	// Enter in empty trailing <li> exits the list.
	tp.Eval(`var ed=document.getElementById("ed"), li=document.getElementById("empty"); ed.focus(); var r=document.createRange(); r.setStart(li,0); r.collapse(true); var s=getSelection(); s.removeAllRanges(); s.addRange(r);`)
	tp.idle()
	tp.key("Enter", 0)
	tp.idle()
	wantJS(t, tp, `document.getElementById("ul").children.length`, `1`)
	wantJS(t, tp, `document.getElementById("ed").children.length`, `2`)

	// Enter in empty middle <li> splits the list and inserts a block between the two lists.
	tp.Eval(`var ed2=document.getElementById("ed2"), mid=document.getElementById("mid"); ed2.focus(); var r=document.createRange(); r.setStart(mid,0); r.collapse(true); var s=getSelection(); s.removeAllRanges(); s.addRange(r);`)
	tp.idle()
	tp.key("Enter", 0)
	tp.idle()
	wantJS(t, tp, `document.getElementById("ed2").querySelectorAll("ul").length`, `2`)
	wantJS(t, tp, `document.getElementById("ed2").querySelectorAll("li").length`, `2`)
}

// TestRTLFieldMixedBidiCaret verifies visual caret positioning and hit
// testing for mixed-direction (LTR + RTL) text in an RTL input field.
func TestRTLFieldMixedBidiCaret(t *testing.T) {
	tp := loadPage(t, `<input id=i dir="rtl" value="abc &#x05d0;&#x05d1;&#x05d2;" style="width:300px;font-size:20px">`)
	var x0, x1, x2, x3, x4, x5, x6 float64
	var hit1, hit5 int
	tp.do(func(d *Doc) {
		ds := d.ds
		el := ds.doc.GetElementByID("i")
		ds.focus(el, false)
		g, ok := ds.fieldGeometry(el)
		if !ok {
			t.Fatal("no field geometry")
		}
		r := ds.syncEdit(el)
		x0 = ds.caretRect(el, g, r, 0).Min.X
		x1 = ds.caretRect(el, g, r, 1).Min.X
		x2 = ds.caretRect(el, g, r, 2).Min.X
		x3 = ds.caretRect(el, g, r, 3).Min.X
		x4 = ds.caretRect(el, g, r, 4).Min.X
		x5 = ds.caretRect(el, g, r, 5).Min.X
		x6 = ds.caretRect(el, g, r, 6).Min.X
		cy := (g.content.Min.Y + g.content.Max.Y) / 2
		ds.in.mx, ds.in.my = x1-ds.scrollX, cy-ds.scrollY
		hit1, _ = ds.caretFromPoint(el)
		ds.in.mx, ds.in.my = x5-ds.scrollX, cy-ds.scrollY
		hit5, _ = ds.caretFromPoint(el)
	})
	// In "abc אבג" with dir=rtl, "abc" is an LTR run so indices 0..2 increase left-to-right,
	// while "אבג" is an RTL run so indices 4..6 move right-to-left.
	if !(x0 < x1 && x1 < x2) {
		t.Errorf("LTR run inside RTL input did not increase L->R: x0=%.1f x1=%.1f x2=%.1f", x0, x1, x2)
	}
	if !(x4 > x5 && x5 > x6) {
		t.Errorf("RTL run inside RTL input did not decrease R->L: x4=%.1f x5=%.1f x6=%.1f", x4, x5, x6)
	}
	_ = x3
	if hit1 != 1 {
		t.Errorf("caretFromPoint at x1 returned %d, want 1", hit1)
	}
	if hit5 != 5 {
		t.Errorf("caretFromPoint at x5 returned %d, want 5", hit5)
	}
}
