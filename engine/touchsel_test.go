package engine

import (
	"math"
	"strconv"
	"sync"
	"testing"
	"time"

	"browser/platform"
)

// touchRec records the touch callbacks of a test page.
type touchRec struct {
	mu     sync.Mutex
	sel    []TouchSelection
	ind    []ScrollIndicator
	sheets []SelectSheet
	picks  []PickerSheet
	menus  int
}

func (r *touchRec) lastSel() (TouchSelection, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sel) == 0 {
		return TouchSelection{}, 0
	}
	return r.sel[len(r.sel)-1], len(r.sel)
}

func loadTouchSelPage(t *testing.T, body string, mod ...func(*Config)) (*testPage, *touchRec) {
	t.Helper()
	rec := &touchRec{}
	s := newServer(t, map[string]string{"/p": `<!doctype html><html><head><style>html,body{margin:0}body{font:16px/20px sans-serif}</style>
<script>window.L=[];function log(s){L.push(String(s))}</script></head><body>` + body + `</body></html>`})
	tp := newWebPage(t, append([]func(*Config){func(c *Config) {
		c.MaxTouchPoints = 5
		c.OnTouchSelection = func(s TouchSelection) { rec.mu.Lock(); rec.sel = append(rec.sel, s); rec.mu.Unlock() }
		c.OnScrollIndicator = func(s ScrollIndicator) { rec.mu.Lock(); rec.ind = append(rec.ind, s); rec.mu.Unlock() }
		c.OnSelectSheet = func(s SelectSheet) { rec.mu.Lock(); rec.sheets = append(rec.sheets, s); rec.mu.Unlock() }
		c.OnPickerSheet = func(s PickerSheet) { rec.mu.Lock(); rec.picks = append(rec.picks, s); rec.mu.Unlock() }
		c.OnContextMenu = func(ContextMenu) { rec.mu.Lock(); rec.menus++; rec.mu.Unlock() }
	}}, mod...)...)
	tp.load(s.URL + "/p")
	tp.SendInput(platform.FocusEvent{Focused: true})
	return tp, rec
}

func (tp *testPage) longPress(x, y int) TouchPress {
	tp.t.Helper()
	select {
	case r := <-tp.TouchLongPress(x, y, 0):
		tp.idle()
		return r
	case <-time.After(testTimeout):
		tp.t.Fatal("no long press answer")
	}
	return TouchPressNone
}

// waitSel waits for a touch selection report satisfying cond.
func waitSel(t *testing.T, tp *testPage, rec *touchRec, what string, cond func(TouchSelection) bool) TouchSelection {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		tp.do(func(d *Doc) { d.ds.p.dirty = true })
		if s, n := rec.lastSel(); n > 0 && cond(s) {
			return s
		}
		time.Sleep(10 * time.Millisecond)
	}
	s, _ := rec.lastSel()
	t.Fatalf("no touch selection report: %s (last %+v)", what, s)
	return s
}

func TestTouchLongPressSelectsWord(t *testing.T) {
	tp, rec := loadTouchSelPage(t, `<p id=p style="margin:0">hello world again</p>`)
	if r := tp.longPress(60, 10); r != TouchPressSelection {
		t.Fatalf("long press = %v, want selection", r)
	}
	wantJS(t, tp, "getSelection().toString()", `"world"`)
	s := waitSel(t, tp, rec, "active", func(s TouchSelection) bool { return s.Active })
	if s.Editable || s.Text != "world" || s.Start.Min.X >= s.End.Min.X || s.Start.Min.Y < 0 || s.Start.Max.Y > 30 {
		t.Errorf("report %+v", s)
	}
	// drag the end handle to the end of "again"
	tp.TouchSelectionMove(1, 140, 10, true)
	tp.idle()
	wantJS(t, tp, "getSelection().toString()", `"world again"`)
	// and the start handle back to "hello"
	tp.TouchSelectionMove(0, 1, 10, true)
	tp.idle()
	wantJS(t, tp, "getSelection().toString()", `"hello world again"`)
	// a tap elsewhere ends it
	tp.TouchSelectionClear(true)
	tp.idle()
	wantJS(t, tp, "getSelection().toString()", `""`)
	waitSel(t, tp, rec, "inactive", func(s TouchSelection) bool { return !s.Active })
}

func TestTouchLongPressBlankAndCancelled(t *testing.T) {
	tp, rec := loadTouchSelPage(t, `<p style="margin:0">hello</p><div id=x style="height:300px" oncontextmenu="event.preventDefault()">no menu here</div>`)
	if r := tp.longPress(400, 200); r != TouchPressNone {
		t.Errorf("long press on blank space = %v", r)
	}
	if r := tp.longPress(20, 30); r != TouchPressNone {
		t.Errorf("long press with contextmenu cancelled = %v", r)
	}
	wantJS(t, tp, "getSelection().toString()", `""`)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.menus != 0 {
		t.Errorf("%d context menus", rec.menus)
	}
}

func TestTouchLongPressLinkMenu(t *testing.T) {
	tp, rec := loadTouchSelPage(t, `<a href="/x" style="font-size:30px">link text</a>`)
	if r := tp.longPress(20, 15); r != TouchPressMenu {
		t.Errorf("long press on a link = %v, want menu", r)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.menus != 1 {
		t.Errorf("%d context menus", rec.menus)
	}
}

func TestTouchLongPressField(t *testing.T) {
	clip := &memClipboard{}
	tp, rec := loadTouchSelPage(t, `<input id=f value="alpha bravo charlie" style="margin:0;width:300px;font:16px sans-serif;padding:2px;border:1px solid">`)
	tp.do(func(d *Doc) { d.ds.p.cfg.Clipboard = clip })
	x0 := 0
	tp.do(func(d *Doc) {
		f := d.ds.doc.GetElementByID("f")
		g, _ := d.ds.fieldGeometry(f)
		x0 = int(g.content.Min.X + g.measure("alpha br"))
	})
	if r := tp.longPress(x0, 12); r != TouchPressEditable {
		t.Fatalf("long press in a field = %v", r)
	}
	wantJS(t, tp, "document.activeElement.id+':'+f.selectionStart+'-'+f.selectionEnd", `"f:6-11"`)
	s := waitSel(t, tp, rec, "editable", func(s TouchSelection) bool { return s.Active && s.Editable })
	if s.Text != "bravo" || !s.CanPaste {
		t.Errorf("report %+v", s)
	}
	tp.TouchSelectionCommand(CmdCut)
	tp.idle()
	wantJS(t, tp, "f.value", `"alpha  charlie"`)
	if clipOf(tp, clip) != "bravo" {
		t.Errorf("clipboard %q", clipOf(tp, clip))
	}
}

func TestTouchSelectionCopyPageText(t *testing.T) {
	clip := &memClipboard{}
	tp, rec := loadTouchSelPage(t, `<p style="margin:0">one two three</p>`)
	tp.do(func(d *Doc) { d.ds.p.cfg.Clipboard = clip })
	if r := tp.longPress(45, 10); r != TouchPressSelection {
		t.Fatalf("long press = %v", r)
	}
	waitSel(t, tp, rec, "active", func(s TouchSelection) bool { return s.Active })
	tp.TouchSelectionCommand(CmdSelectAll)
	tp.idle()
	waitSel(t, tp, rec, "select all", func(s TouchSelection) bool { return s.Active && s.Text == "one two three" })
	tp.TouchSelectionCommand(CmdCopy)
	tp.idle()
	if clipOf(tp, clip) != "one two three" {
		t.Errorf("clipboard %q", clipOf(tp, clip))
	}
	waitSel(t, tp, rec, "ended after copy", func(s TouchSelection) bool { return !s.Active })
}

func TestTouchRangeDrag(t *testing.T) {
	tp, _ := loadTouchSelPage(t, `<input type=range id=r min=0 max=100 value=20 style="margin:0;padding:0;border:0;width:216px;height:20px">
<script>r.addEventListener("input",function(){log("input:"+r.value)});r.addEventListener("change",function(){log("change:"+r.value)})</script>`)
	// the thumb travels from x=8 to x=208
	if a := tp.touch(tev(platform.TouchStart, 0, tpt(0, 108, 10)), false); a.Allow&(TouchPanX|TouchPanY) != 0 {
		t.Errorf("touchstart on a slider allows panning: %+v", a)
	}
	tp.touch(tev(platform.TouchMove, -1, tpt(0, 168, 12)), false)
	tp.touch(tev(platform.TouchEnd, 0, tpt(0, 168, 12)), false)
	tp.Tap(168, 12, 0) // the tap after it changes nothing more
	tp.idle()
	wantJS(t, tp, "L.join()", `"input:50,input:80,change:80"`)
	// the mouse: press on the track, drag, release
	evalJS(tp, "L.length=0")
	tp.mouseAt(platform.MouseMove, 28, 10, 0)
	tp.mouseAt(platform.MouseDown, 28, 10, 1)
	tp.mouseAt(platform.MouseMove, 300, 10, 1)
	tp.mouseAt(platform.MouseUp, 300, 10, 0)
	tp.idle()
	wantJS(t, tp, "L.join()", `"input:10,input:100,change:100"`)
}

func TestTouchSelectSheet(t *testing.T) {
	tp, rec := loadTouchSelPage(t, `<select id=s style="margin:0;width:200px;height:30px"><option>a</option><optgroup label=G><option>b</option><option disabled>c</option></optgroup><option>d</option></select>
<select id=m multiple style="position:absolute;left:0;top:50px;width:200px;height:80px"><option>x</option><option selected>y</option><option>z</option></select>
<script>document.addEventListener("change",function(e){log("change:"+e.target.id+":"+[].map.call(e.target.selectedOptions,function(o){return o.text}).join("+"))})</script>`)
	tp.Tap(50, 15, 0)
	tp.idle()
	rec.mu.Lock()
	if len(rec.sheets) != 1 {
		rec.mu.Unlock()
		t.Fatalf("%d sheets after a tap on the select", len(rec.sheets))
	}
	sh := rec.sheets[0]
	rec.mu.Unlock()
	if sh.Multiple || len(sh.Rows) != 5 || sh.Rows[1].Option != -1 || sh.Rows[1].Label != "G" || !sh.Rows[2].Indent || !sh.Rows[3].Disabled || !sh.Rows[0].Selected || sh.Rows[4].Option != 3 {
		t.Errorf("sheet %+v", sh)
	}
	var open bool
	tp.do(func(d *Doc) { open = d.ds.in.popup != nil })
	if open {
		t.Error("the engine popup opened too")
	}
	tp.SelectSheetDone(sh.ID+1, []int{3}) // not the open sheet: ignored
	tp.idle()
	wantJS(t, tp, "s.selectedIndex", `0`)
	tp.SelectSheetDone(sh.ID, []int{3})
	tp.idle()
	wantJS(t, tp, "s.selectedIndex+':'+L.join()", `"3:change:s:d"`)
	// a multiple select
	tp.Tap(50, 70, 0)
	tp.idle()
	rec.mu.Lock()
	if len(rec.sheets) != 2 || !rec.sheets[1].Multiple {
		rec.mu.Unlock()
		t.Fatalf("multiple select sheet: %+v", rec.sheets)
	}
	sh = rec.sheets[1]
	rec.mu.Unlock()
	tp.SelectSheetDone(sh.ID, []int{0, 2})
	tp.idle()
	wantJS(t, tp, "L[1]", `"change:m:x+z"`)
}

func TestTouchPickerSheet(t *testing.T) {
	tp, rec := loadTouchSelPage(t, `<input type=date id=d value="2026-12-24" min="2026-01-01" style="margin:0;width:200px;height:30px">
<script>d.addEventListener("change",function(){log("change:"+d.value)})</script>`)
	tp.Tap(50, 15, 0)
	tp.idle()
	rec.mu.Lock()
	if len(rec.picks) != 1 {
		rec.mu.Unlock()
		t.Fatalf("%d pickers", len(rec.picks))
	}
	pk := rec.picks[0]
	rec.mu.Unlock()
	if pk.Kind != "date" || pk.Value != "2026-12-24" || pk.Min != "2026-01-01" {
		t.Errorf("picker %+v", pk)
	}
	tp.PickerSheetDone(pk.ID, "2027-01-02")
	tp.idle()
	wantJS(t, tp, "d.value+'|'+L.join()", `"2027-01-02|change:2027-01-02"`)
	tp.PickerSheetDone(pk.ID, "2027-01-03") // answered already
	tp.idle()
	wantJS(t, tp, "d.value", `"2027-01-02"`)
}

func TestOverlayScrollbarsAndIndicator(t *testing.T) {
	tp, rec := loadTouchSelPage(t, `<meta name=viewport content="width=device-width"><div id=b style="overflow:scroll;width:200px;height:100px;border:0"><div style="height:1000px">x</div></div><div style="height:3000px"></div>`,
		func(c *Config) { c.MobileViewport = true })
	wantJS(t, tp, "b.clientWidth+','+b.offsetWidth", `"200,200"`)
	// (the page may be zoomed out: a meta viewport in the body is
	// ignored, so it is 980 CSS px wide; positions scale with it)
	tp.TouchScroll(50, 50, 0, 100)
	tp.idle()
	top, _ := strconv.ParseFloat(evalJS(tp, "b.scrollTop"), 64)
	if top < 50 || top > 200 {
		t.Fatalf("scrollTop %v after a 100 px drag", top)
	}
	deadline := time.Now().Add(testTimeout)
	for {
		tp.do(func(d *Doc) { d.ds.p.dirty = true })
		rec.mu.Lock()
		n := len(rec.ind)
		var last ScrollIndicator
		if n > 0 {
			last = rec.ind[n-1]
		}
		rec.mu.Unlock()
		if n > 0 {
			w, h := last.Rect.Dx(), last.Rect.Dy()
			if w < 100 || w > 200 || h < w/2-1 || h > w/2+1 || math.Abs(last.V[0]-top/1000) > 0.005 || math.Abs(last.V[1]-last.V[0]-0.1) > 0.005 || last.H != [2]float64{} {
				t.Errorf("indicator %+v", last)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no scroll indicator")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestTouchLongPressFieldComposing: a long press in a field whose soft
// keyboard is composing still selects the word under the finger (the
// composition is committed first, as a tap does).
func TestTouchLongPressFieldComposing(t *testing.T) {
	tp, rec := loadTouchSelPage(t, `<input id=f value="alpha bravo" style="margin:0;width:300px;font:16px sans-serif;padding:2px;border:1px solid">`)
	x0 := 0
	tp.do(func(d *Doc) {
		f := d.ds.doc.GetElementByID("f")
		g, _ := d.ds.fieldGeometry(f)
		x0 = int(g.content.Min.X + g.measure("al"))
	})
	tp.do(func(d *Doc) { d.ds.focus(d.ds.doc.GetElementByID("f"), false) })
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionStart})
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "em", Cursor: 2})
	tp.idle()
	if r := tp.longPress(x0, 12); r != TouchPressEditable {
		t.Fatalf("long press in a composing field = %v", r)
	}
	wantJS(t, tp, "f.value+':'+f.selectionStart+'-'+f.selectionEnd", `"alpha bravoem:0-5"`)
	waitSel(t, tp, rec, "editable", func(s TouchSelection) bool { return s.Active && s.Editable && s.Text == "alpha" })
	tp.do(func(d *Doc) {
		if im := &d.ds.p.plat.ime; im.active {
			t.Errorf("the composition is still active after the long press: %+v", *im)
		}
	})
	// the keyboard's own late end and commit of the kept text are dropped
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionEnd})
	tp.SendInput(platform.KeyEvent{Key: "em", Text: "em", Down: true})
	tp.SendInput(platform.KeyEvent{Key: "em"})
	tp.idle()
	wantJS(t, tp, "f.value", `"alpha bravoem"`)
}

// TestSelectedTextSpaces: copied text keeps the collapsible white space
// between inline elements (a text node's trailing space, a space-only
// node) and puts line breaks, not spaces, between blocks.
func TestSelectedTextSpaces(t *testing.T) {
	for body, want := range map[string]string{
		`<p>one semi-aquatic <a href="/x">sea birds</a> which live</p>`: "one semi-aquatic sea birds which live",
		`<p><b>bold</b> <i>italic</i>  end</p>`:                         "bold italic end",
		`<p>a<b>b</b>c</p>`:                                             "abc",
		"<p>first </p>\n <p> second</p>":                                "first\nsecond",
		`<p>x <span> </span> y</p>`:                                     "x y",
	} {
		tp, _ := loadTouchSelPage(t, body)
		tp.do(func(d *Doc) {
			d.ds.selectAll()
			if got := d.ds.selectedText(); got != want {
				t.Errorf("%s: copied %q, want %q", body, got, want)
			}
		})
	}
}
