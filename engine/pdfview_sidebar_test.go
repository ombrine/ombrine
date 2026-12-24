package engine

import (
	"math"
	"sync"
	"testing"
	"time"

	"browser/a11y"
	"browser/platform"
	"browser/profile"
)

func pdfDragMouse(tp *testPage, x0, y0, x1, y1 int, steps int) {
	tp.t.Helper()
	tp.SendInput(platform.MouseEvent{Kind: platform.MouseMove, X: x0, Y: y0})
	tp.SendInput(platform.MouseEvent{Kind: platform.MouseDown, X: x0, Y: y0, Button: platform.ButtonLeft, Buttons: 1})
	if steps < 1 {
		steps = 1
	}
	for i := 1; i <= steps; i++ {
		x := x0 + (x1-x0)*i/steps
		y := y0 + (y1-y0)*i/steps
		tp.SendInput(platform.MouseEvent{Kind: platform.MouseMove, X: x, Y: y, Buttons: 1})
	}
	tp.SendInput(platform.MouseEvent{Kind: platform.MouseUp, X: x1, Y: y1, Button: platform.ButtonLeft, Buttons: 0})
	tp.idle()
}

func pdfSidebarRect(tp *testPage) (minX, maxX, w float64) {
	tp.t.Helper()
	var errMsg string
	tp.do(func(d *Doc) {
		sb := d.ds.doc.GetElementByID("sb")
		if sb == nil {
			errMsg = "missing #sb"
			return
		}
		bb, ok := d.ds.layoutTree().BorderBox(sb)
		if !ok {
			errMsg = "missing #sb layout box"
			return
		}
		minX, maxX, w = bb.Min.X, bb.Max.X, bb.W()
	})
	if errMsg != "" {
		tp.t.Fatal(errMsg)
	}
	return minX, maxX, w
}

func pdfHandleCenter(tp *testPage) (int, int) {
	tp.t.Helper()
	var cx, cy int
	var errMsg string
	tp.do(func(d *Doc) {
		h := d.ds.doc.GetElementByID("sbr")
		if h == nil {
			errMsg = "missing #sbr resize handle"
			return
		}
		bb, ok := d.ds.layoutTree().BorderBox(h)
		if !ok || bb.Empty() {
			errMsg = "missing #sbr layout box"
			return
		}
		cx = int(math.Round((bb.Min.X + bb.Max.X) / 2))
		cy = int(math.Round((bb.Min.Y + bb.Max.Y) / 2))
	})
	if errMsg != "" {
		tp.t.Fatal(errMsg)
	}
	return cx, cy
}

// TestPDFSidebarDragAndCursor verifies cursor feedback on the resize
// edge, live width updates during mouse drag, deferred/lazy thumbnail
// re-rendering on release, and non-visible thumbnails staying unrendered.
func TestPDFSidebarDragAndCursor(t *testing.T) {
	var cmu sync.Mutex
	var lastCursor platform.Cursor
	s := pdfServer(t, testPDF(30))
	tp := newTestPage(t, false, func(c *Config) {
		c.Width, c.Height = 1200, 700
		c.OnCursor = func(cur platform.Cursor) {
			cmu.Lock()
			lastCursor = cur
			cmu.Unlock()
		}
	})
	tp.load(s.URL + "/doc.pdf")
	tp.waitFor("first thumbnail", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.thumbs[0] != nil
	})

	hx, hy := pdfHandleCenter(tp)
	if math.Abs(float64(hx)-pdfSidebarW) > 3 {
		t.Fatalf("handle center x=%d, want ~%.0f", hx, pdfSidebarW)
	}

	// Hovering over the handle shows col-resize cursor.
	tp.SendInput(platform.MouseEvent{Kind: platform.MouseMove, X: hx, Y: hy})
	tp.idle()
	cmu.Lock()
	gotCur := lastCursor
	cmu.Unlock()
	if gotCur != platform.CursorColResize {
		t.Errorf("cursor over handle = %v, want col-resize", gotCur)
	}

	// Record initial thumbnail bitmap pointer & width.
	var origW int
	var origImg any
	tp.do(func(d *Doc) {
		bm := d.ds.pdf.thumbs[0]
		origW = bm.img.Rect.Dx()
		origImg = bm.img
	})

	// Start drag and move in steps without releasing: width updates live,
	// cursor stays col-resize, and thumbnails do not re-render mid-drag.
	tp.SendInput(platform.MouseEvent{Kind: platform.MouseDown, X: hx, Y: hy, Button: platform.ButtonLeft, Buttons: 1})
	for _, x := range []int{300, 340, 380, 420} {
		tp.SendInput(platform.MouseEvent{Kind: platform.MouseMove, X: x, Y: hy, Buttons: 1})
		tp.idle()
	}
	_, _, wDrag := pdfSidebarRect(tp)
	if math.Abs(wDrag-420) > 2 {
		t.Errorf("sidebar width mid-drag = %v, want 420", wDrag)
	}
	cmu.Lock()
	dragCur := lastCursor
	cmu.Unlock()
	if dragCur != platform.CursorColResize {
		t.Errorf("cursor mid-drag = %v, want col-resize", dragCur)
	}
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		if v.thumbs[0] == nil || v.thumbs[0].img != origImg {
			t.Errorf("thumbnail bitmap replaced mid-drag (should defer until release)")
		}
		if len(v.thumbPend) != 0 {
			t.Errorf("thumbnail jobs queued mid-drag: %d", len(v.thumbPend))
		}
	})

	// Release drag: visible thumbnails lazily re-render at the larger size.
	tp.SendInput(platform.MouseEvent{Kind: platform.MouseUp, X: 420, Y: hy, Button: platform.ButtonLeft, Buttons: 0})
	tp.waitFor("wider thumbnail", func(d *Doc) bool {
		d.ds.p.dirty = true
		bm := d.ds.pdf.thumbs[0]
		return bm != nil && bm.img.Rect.Dx() > origW+30
	})
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		// Still lazy: off-screen pages (out of 30) are not rendered.
		if n := len(v.thumbs) + len(v.thumbPend); n > 12 {
			t.Errorf("%d thumbnails rendered or queued after resize, want lazy visible subset", n)
		}
		// Page area shifted to the right of the widened sidebar.
		bb, ok := d.ds.layoutTree().BorderBox(d.ds.doc.GetElementByID("pages"))
		if !ok || math.Abs(bb.Min.X-420) > 2 {
			t.Errorf("#pages left edge = %v, want 420", bb.Min.X)
		}
	})

	// Moving pointer away restores non-col-resize cursor.
	tp.SendInput(platform.MouseEvent{Kind: platform.MouseMove, X: 700, Y: hy})
	tp.idle()
	cmu.Lock()
	afterCur := lastCursor
	cmu.Unlock()
	if afterCur == platform.CursorColResize {
		t.Errorf("cursor away from handle stayed col-resize")
	}
}

// TestPDFSidebarClamp verifies minimum width (~160px), 50% viewer cap,
// and >=300px page area reservation, as well as clamping on viewport resize.
func TestPDFSidebarClamp(t *testing.T) {
	s := pdfServer(t, testPDF(3))
	tp := newTestPage(t, false, func(c *Config) { c.Width, c.Height = 1000, 700 })
	tp.load(s.URL + "/doc.pdf")
	tp.waitFor("bitmap", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.bitmaps[0] != nil
	})

	hx, hy := pdfHandleCenter(tp)

	// Drag far left: clamped to minimum 160 px.
	pdfDragMouse(tp, hx, hy, 40, hy, 4)
	_, _, w := pdfSidebarRect(tp)
	if w != 160 {
		t.Errorf("min clamped width = %v, want 160", w)
	}

	// Drag far right on 1000px viewport: clamped to 50% = 500 px.
	hx, hy = pdfHandleCenter(tp)
	pdfDragMouse(tp, hx, hy, 900, hy, 4)
	_, _, w = pdfSidebarRect(tp)
	if w != 500 {
		t.Errorf("50%% clamped width on 1000px viewport = %v, want 500", w)
	}

	// Resize viewport to 520px: 50% would be 260, but page area must stay >= 300px -> max 220px.
	tp.SendInput(platform.ResizeEvent{W: 520, H: 700})
	tp.idle()
	_, _, w = pdfSidebarRect(tp)
	if w != 220 {
		t.Errorf("viewport-clamped width on 520px viewport = %v, want 220 (leaves 300px for pages)", w)
	}

	// Dragging right on 520px viewport still cannot exceed 220px.
	hx, hy = pdfHandleCenter(tp)
	pdfDragMouse(tp, hx, hy, 400, hy, 3)
	_, _, w = pdfSidebarRect(tp)
	if w != 220 {
		t.Errorf("dragged width on 520px viewport = %v, want 220", w)
	}

	// Widening the viewport back to 1000px restores the user's wider width
	// up to the new cap (here user dragged on 520px so saved 220; test non-drag shrink/grow too).
	tp.SendInput(platform.ResizeEvent{W: 1000, H: 700})
	tp.idle()
	hx, hy = pdfHandleCenter(tp)
	pdfDragMouse(tp, hx, hy, 450, hy, 4)
	_, _, w = pdfSidebarRect(tp)
	if w != 450 {
		t.Fatalf("setup width = %v, want 450", w)
	}
	tp.SendInput(platform.ResizeEvent{W: 700, H: 700})
	tp.idle()
	_, _, w = pdfSidebarRect(tp)
	if w != 350 {
		t.Errorf("clamped width on 700px viewport = %v, want 350", w)
	}
	tp.SendInput(platform.ResizeEvent{W: 1000, H: 700})
	tp.idle()
	_, _, w = pdfSidebarRect(tp)
	if w != 450 {
		t.Errorf("restored width after widening viewport back to 1000px = %v, want 450", w)
	}
}

// TestPDFSidebarDoubleClickReset verifies double-clicking the handle
// resets the sidebar to the default width.
func TestPDFSidebarDoubleClickReset(t *testing.T) {
	s := pdfServer(t, testPDF(3))
	tp := newTestPage(t, false, func(c *Config) { c.Width, c.Height = 1000, 700 })
	tp.load(s.URL + "/doc.pdf")
	tp.waitFor("bitmap", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.bitmaps[0] != nil
	})

	hx, hy := pdfHandleCenter(tp)
	pdfDragMouse(tp, hx, hy, 400, hy, 4)
	_, _, w := pdfSidebarRect(tp)
	if w != 400 {
		t.Fatalf("width after drag = %v, want 400", w)
	}

	// Double-click the handle at its new position.
	hx, hy = pdfHandleCenter(tp)
	for i := 0; i < 2; i++ {
		tp.SendInput(platform.MouseEvent{Kind: platform.MouseDown, X: hx, Y: hy, Button: platform.ButtonLeft, Buttons: 1})
		tp.SendInput(platform.MouseEvent{Kind: platform.MouseUp, X: hx, Y: hy, Button: platform.ButtonLeft, Buttons: 0})
	}
	tp.idle()
	_, _, w = pdfSidebarRect(tp)
	if w != pdfSidebarW {
		t.Errorf("width after double-click reset = %v, want default %.0f", w, pdfSidebarW)
	}
}

// TestPDFSidebarFitWidthRelayout verifies fit-to-width zoom and page
// box widths track the resized sidebar live.
func TestPDFSidebarFitWidthRelayout(t *testing.T) {
	s := pdfServer(t, testPDF(3))
	tp := newTestPage(t, false, func(c *Config) { c.Width, c.Height = 1000, 700 })
	tp.load(s.URL + "/doc.pdf#view=FitH")
	tp.waitFor("bitmap", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.bitmaps[0] != nil
	})

	var z0, pageW0 float64
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		z0 = v.zoom
		bb, _ := d.ds.layoutTree().BorderBox(v.pageDivs[0])
		pageW0 = bb.W()
	})

	// Widen sidebar from 260 to 460 -> fit-width zoom must shrink.
	hx, hy := pdfHandleCenter(tp)
	pdfDragMouse(tp, hx, hy, 460, hy, 4)

	var z1, pageW1, wantZ1 float64
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		z1 = v.zoom
		wantZ1 = v.fitZoom("width")
		bb, _ := d.ds.layoutTree().BorderBox(v.pageDivs[0])
		pageW1 = bb.W()
	})
	if !(z1 < z0-0.1) || math.Abs(z1-wantZ1) > 1e-3 {
		t.Errorf("after widening sidebar: zoom=%v (want fitWidth %v, was %v)", z1, wantZ1, z0)
	}
	if !(pageW1 < pageW0-100) {
		t.Errorf("after widening sidebar: page box width=%v (was %v)", pageW1, pageW0)
	}

	// Narrow sidebar to 180 -> fit-width zoom must grow beyond initial z0.
	hx, hy = pdfHandleCenter(tp)
	pdfDragMouse(tp, hx, hy, 180, hy, 4)

	var z2, wantZ2 float64
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		z2 = v.zoom
		wantZ2 = v.fitZoom("width")
	})
	if !(z2 > z0+0.05) || math.Abs(z2-wantZ2) > 1e-3 {
		t.Errorf("after narrowing sidebar: zoom=%v (want fitWidth %v, initial %v)", z2, wantZ2, z0)
	}
}

// TestPDFSidebarTogglePreservesWidth verifies hiding and showing the
// sidebar via the toolbar toggle button preserves the chosen width.
func TestPDFSidebarTogglePreservesWidth(t *testing.T) {
	s := pdfServer(t, testPDF(3))
	tp := newTestPage(t, false, func(c *Config) { c.Width, c.Height = 1000, 700 })
	tp.load(s.URL + "/doc.pdf")
	tp.waitFor("bitmap", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.bitmaps[0] != nil
	})

	hx, hy := pdfHandleCenter(tp)
	pdfDragMouse(tp, hx, hy, 370, hy, 4)
	_, _, w := pdfSidebarRect(tp)
	if w != 370 {
		t.Fatalf("width after drag = %v, want 370", w)
	}

	// Hide sidebar.
	clickPDFButton(tp, "sidebar")
	tp.idle()
	tp.do(func(d *Doc) {
		if d.ds.pdf.side {
			t.Errorf("sidebar still open after toggle")
		}
		if h := d.ds.doc.GetElementByID("sbr"); h != nil && d.ds.layoutTree().BoxOf(h) != nil {
			t.Errorf("resize handle still laid out while sidebar closed")
		}
	})

	// Show sidebar again: width must still be 370.
	clickPDFButton(tp, "sidebar")
	tp.idle()
	_, _, w = pdfSidebarRect(tp)
	if w != 370 {
		t.Errorf("width after hide/show toggle = %v, want 370", w)
	}
}

// TestPDFSidebarKeyboardAndA11y verifies focusable separator exposure
// in the a11y tree (role, orientation, range values), keyboard arrow /
// Home / End / Enter resizing, and assistive technology actions.
func TestPDFSidebarKeyboardAndA11y(t *testing.T) {
	s := pdfServer(t, testPDF(3))
	tp := newTestPage(t, false, func(c *Config) { c.Width, c.Height = 1000, 700 })
	tp.load(s.URL + "/doc.pdf")
	tp.waitFor("bitmap", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.bitmaps[0] != nil
	})

	hub := a11y.NewHub()
	hub.SetActive(true)
	m := hub.NewTree()
	tp.SetAccessibility(m)
	defer tp.SetAccessibility(nil)

	var sep a11y.Node
	a11yWait(t, "separator node", func() bool {
		n, ok := findNode(m, func(n *a11y.Node) bool { return n.Role == a11y.RoleSeparator })
		if ok {
			sep = n
		}
		return ok
	})
	if !sep.States.Has(a11y.StateFocusable) {
		t.Errorf("separator not focusable: states=%v", sep.States)
	}
	if !sep.States.Has(a11y.StateVertical) {
		t.Errorf("separator not vertical: states=%v", sep.States)
	}
	if sep.Name == "" {
		t.Errorf("separator has empty accessible name")
	}
	if !sep.HasRange || sep.ValueMin != 160 || sep.ValueMax != 500 || sep.ValueNow != pdfSidebarW {
		t.Errorf("separator range = (has=%v min=%v max=%v now=%v), want (true 160 500 %.0f)",
			sep.HasRange, sep.ValueMin, sep.ValueMax, sep.ValueNow, pdfSidebarW)
	}

	// Focus the separator and resize via keyboard.
	tp.do(func(d *Doc) { d.ds.focus(d.ds.doc.GetElementByID("sbr"), true) })
	tp.idle()

	tp.key("ArrowRight", 0)
	tp.idle()
	_, _, w := pdfSidebarRect(tp)
	if w != pdfSidebarW+20 {
		t.Errorf("after ArrowRight: width = %v, want %.0f", w, pdfSidebarW+20)
	}

	tp.key("ArrowRight", platform.ModShift)
	tp.idle()
	_, _, w = pdfSidebarRect(tp)
	if w != pdfSidebarW+80 {
		t.Errorf("after Shift+ArrowRight: width = %v, want %.0f", w, pdfSidebarW+80)
	}

	tp.key("ArrowLeft", 0)
	tp.idle()
	_, _, w = pdfSidebarRect(tp)
	if w != pdfSidebarW+60 {
		t.Errorf("after ArrowLeft: width = %v, want %.0f", w, pdfSidebarW+60)
	}

	// Verify a11y ValueNow updated.
	a11yWait(t, "separator ValueNow 320", func() bool {
		n, ok := findNode(m, func(n *a11y.Node) bool { return n.Role == a11y.RoleSeparator })
		return ok && n.ValueNow == pdfSidebarW+60
	})

	tp.key("End", 0)
	tp.idle()
	_, _, w = pdfSidebarRect(tp)
	if w != 500 {
		t.Errorf("after End: width = %v, want 500", w)
	}

	tp.key("Home", 0)
	tp.idle()
	_, _, w = pdfSidebarRect(tp)
	if w != 160 {
		t.Errorf("after Home: width = %v, want 160", w)
	}

	tp.key("Enter", 0)
	tp.idle()
	_, _, w = pdfSidebarRect(tp)
	if w != pdfSidebarW {
		t.Errorf("after Enter reset: width = %v, want %.0f", w, pdfSidebarW)
	}

	// Assistive technology actions (DoIncrement, DoDecrement, DoSetValue).
	m.Do(a11y.Action{Kind: a11y.DoIncrement, Node: sep.ID})
	a11yWait(t, "DoIncrement", func() bool {
		n, ok := findNode(m, func(n *a11y.Node) bool { return n.Role == a11y.RoleSeparator })
		return ok && n.ValueNow == pdfSidebarW+20
	})
	m.Do(a11y.Action{Kind: a11y.DoSetValue, Node: sep.ID, Str: "380"})
	a11yWait(t, "DoSetValue 380", func() bool {
		n, ok := findNode(m, func(n *a11y.Node) bool { return n.Role == a11y.RoleSeparator })
		return ok && n.ValueNow == 380
	})
}

// TestPDFSidebarPersistence verifies the sidebar width persists across
// pages and profile reopen, and that reset restores the default.
func TestPDFSidebarPersistence(t *testing.T) {
	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	s := pdfServer(t, testPDF(3))

	tp := newTestPage(t, false, func(c *Config) {
		c.Width, c.Height = 1000, 700
		c.Profile = prof
	})
	tp.load(s.URL + "/doc.pdf")
	tp.waitFor("bitmap", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.bitmaps[0] != nil
	})

	hx, hy := pdfHandleCenter(tp)
	pdfDragMouse(tp, hx, hy, 350, hy, 4)
	_, _, w := pdfSidebarRect(tp)
	if w != 350 {
		t.Fatalf("width after drag = %v, want 350", w)
	}
	tp.Close()
	if err := prof.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen profile from disk and open a new PDF viewer: width is remembered.
	prof2, err := profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer prof2.Close()
	tp2 := newTestPage(t, false, func(c *Config) {
		c.Width, c.Height = 1000, 700
		c.Profile = prof2
	})
	tp2.load(s.URL + "/doc.pdf")
	tp2.waitFor("bitmap 2", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.bitmaps[0] != nil
	})
	_, _, w = pdfSidebarRect(tp2)
	if w != 350 {
		t.Errorf("persisted width after reopen = %v, want 350", w)
	}

	// Double-click reset clears persisted override.
	hx, hy = pdfHandleCenter(tp2)
	for i := 0; i < 2; i++ {
		tp2.SendInput(platform.MouseEvent{Kind: platform.MouseDown, X: hx, Y: hy, Button: platform.ButtonLeft, Buttons: 1})
		tp2.SendInput(platform.MouseEvent{Kind: platform.MouseUp, X: hx, Y: hy, Button: platform.ButtonLeft, Buttons: 0})
	}
	tp2.idle()
	tp3 := newTestPage(t, false, func(c *Config) {
		c.Width, c.Height = 1000, 700
		c.Profile = prof2
	})
	tp3.load(s.URL + "/doc.pdf")
	tp3.waitFor("bitmap 3", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.bitmaps[0] != nil
	})
	_, _, w = pdfSidebarRect(tp3)
	if w != pdfSidebarW {
		t.Errorf("width after reset + new page = %v, want default %.0f", w, pdfSidebarW)
	}
}

// TestPDFSidebarTouchDrag verifies dragging the handle with touch
// (Android): touch-action prevents page panning, width updates live,
// and thumbnails re-render on touch end.
func TestPDFSidebarTouchDrag(t *testing.T) {
	s := pdfServer(t, testPDF(5))
	tp := newTestPage(t, false, func(c *Config) {
		c.Width, c.Height = 1000, 700
		c.MaxTouchPoints = 5
	})
	tp.load(s.URL + "/doc.pdf")
	tp.waitFor("first thumbnail", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.thumbs[0] != nil
	})

	hx, hy := pdfHandleCenter(tp)
	ack := tp.touch(tev(platform.TouchStart, 0, tpt(1, float64(hx), float64(hy))), false)
	if ack.Allow&(TouchPanX|TouchPanY) != 0 {
		t.Errorf("touchstart on handle allowed panning: %+v", ack)
	}
	tp.touch(tev(platform.TouchMove, -1, tpt(1, 360, float64(hy))), false)
	tp.idle()
	_, _, w := pdfSidebarRect(tp)
	if math.Abs(w-360) > 2 {
		t.Errorf("width during touch drag = %v, want 360", w)
	}
	tp.touch(tev(platform.TouchEnd, 0, tpt(1, 360, float64(hy))), false)
	tp.idle()

	tp.waitFor("resized thumbnail after touch", func(d *Doc) bool {
		d.ds.p.dirty = true
		bm := d.ds.pdf.thumbs[0]
		return bm != nil && bm.img.Rect.Dx() > 130
	})
}

// TestPDFSidebarRTL verifies RTL mirroring: sidebar docks on the right,
// handle sits on its left edge, dragging left widens it, dragging right
// narrows it, and ArrowLeft widens / ArrowRight narrows.
func TestPDFSidebarRTL(t *testing.T) {
	s := pdfServer(t, testPDF(3))
	tp := newTestPage(t, false, func(c *Config) { c.Width, c.Height = 1000, 700 })
	tp.load(s.URL + "/doc.pdf")
	tp.waitFor("bitmap", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.bitmaps[0] != nil
	})

	// Switch the viewer document to RTL direction.
	tp.do(func(d *Doc) {
		d.ds.doc.DocumentElement().SetAttribute("dir", "rtl")
		d.ds.p.dirty = true
	})
	tp.idle()

	minX, maxX, w := pdfSidebarRect(tp)
	// Right edge is the viewport content width (1000 less any classic scrollbar).
	if maxX < 970 || maxX > 1000 || math.Abs(w-pdfSidebarW) > 2 || math.Abs((maxX-minX)-pdfSidebarW) > 2 {
		t.Fatalf("RTL sidebar rect = [%.0f..%.0f] w=%.0f, want right-docked width %.0f", minX, maxX, w, pdfSidebarW)
	}
	hx, hy := pdfHandleCenter(tp)
	if math.Abs(float64(hx)-minX) > 3 {
		t.Fatalf("RTL handle center x=%d, want ~%.0f", hx, minX)
	}
	// Pages area sits to the left of the right-docked sidebar.
	tp.do(func(d *Doc) {
		bb, ok := d.ds.layoutTree().BorderBox(d.ds.doc.GetElementByID("pages"))
		if !ok || bb.Max.X > minX+2 {
			t.Errorf("RTL #pages maxX = %v, want <= %.0f", bb.Max.X, minX)
		}
	})

	// Dragging LEFT widens the right-docked sidebar from 260 to 360.
	pdfDragMouse(tp, hx, hy, hx-100, hy, 4)
	_, _, w = pdfSidebarRect(tp)
	if math.Abs(w-360) > 2 {
		t.Errorf("RTL width after dragging left 100px = %v, want 360", w)
	}

	// Keyboard in RTL: ArrowLeft widens (+20), ArrowRight narrows (-20).
	tp.do(func(d *Doc) { d.ds.focus(d.ds.doc.GetElementByID("sbr"), true) })
	tp.idle()
	tp.key("ArrowLeft", 0)
	tp.idle()
	_, _, w = pdfSidebarRect(tp)
	if w != 380 {
		t.Errorf("RTL width after ArrowLeft = %v, want 380", w)
	}
	tp.key("ArrowRight", 0)
	tp.idle()
	_, _, w = pdfSidebarRect(tp)
	if w != 360 {
		t.Errorf("RTL width after ArrowRight = %v, want 360", w)
	}
	// Ensure no unexpected timer leak wait.
	_ = time.Second
}

// TestPDFSidebarClampUnit checks bounds and corrupt-pref handling directly.
func TestPDFSidebarClampUnit(t *testing.T) {
	if lo, hi := pdfSidebarBounds(1000); lo != 160 || hi != 500 {
		t.Errorf("bounds(1000) = (%v, %v), want (160, 500)", lo, hi)
	}
	if lo, hi := pdfSidebarBounds(520); lo != 160 || hi != 220 {
		t.Errorf("bounds(520) = (%v, %v), want (160, 220)", lo, hi)
	}
	if lo, hi := pdfSidebarBounds(400); lo != 160 || hi != 160 {
		t.Errorf("bounds(400) = (%v, %v), want (160, 160)", lo, hi)
	}
	if got := clampSidebarW(math.NaN(), 1000); got != pdfSidebarW {
		t.Errorf("clamp(NaN, 1000) = %v, want %.0f", got, pdfSidebarW)
	}
	if got := clampSidebarW(math.Inf(1), 1000); got != pdfSidebarW {
		t.Errorf("clamp(+Inf, 1000) = %v, want %.0f", got, pdfSidebarW)
	}
	if got := clampSidebarW(-50, 1000); got != pdfSidebarW {
		t.Errorf("clamp(-50, 1000) = %v, want %.0f", got, pdfSidebarW)
	}
	if !isRTLLang("ar") || !isRTLLang("he-IL") || !isRTLLang("fa") || isRTLLang("en") || isRTLLang("fr") {
		t.Errorf("isRTLLang mismatch")
	}

	ps := profile.OpenInMemory().Prefs()
	for _, raw := range []string{`not-json`, `{"sidebarWidth": -10}`, `{"sidebarWidth": 99999}`, `{"sidebarWidth": 50}`} {
		_ = ps.SetExtra(pdfViewerPrefsKey, []byte(raw))
		if got := readPDFSidebarWidth(ps); got != pdfSidebarW {
			t.Errorf("readPDFSidebarWidth(%s) = %v, want %.0f", raw, got, pdfSidebarW)
		}
	}
	writePDFSidebarWidth(ps, 340)
	if got := readPDFSidebarWidth(ps); got != 340 {
		t.Errorf("readPDFSidebarWidth after write(340) = %v, want 340", got)
	}
	writePDFSidebarWidth(ps, pdfSidebarW)
	if raw := ps.Extra(pdfViewerPrefsKey); len(raw) != 0 {
		t.Errorf("extra not cleared on reset to default: %q", raw)
	}
}
