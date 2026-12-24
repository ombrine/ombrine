package tui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/textgrid"
	"browser/tui/vt"
)

const (
	keyRight     = "\x1b[C"
	keyAltLeft   = "\x1b[1;3D"
	keyAltRight  = "\x1b[1;3C"
	keyBackspace = "\x7f"
)

// makeSyntheticGrid builds a Grid with the given dimensions and elements.
func makeSyntheticGrid(cols, rows int, elems []textgrid.Elem) *textgrid.Grid {
	g := &textgrid.Grid{
		Cols:  cols,
		Rows:  rows,
		Cells: make([]textgrid.Cell, cols*rows),
		Elems: elems,
		Focus: -1,
	}
	for i, e := range elems {
		for _, r := range e.Rects {
			for row := max(0, r.R0); row < min(rows, r.R1); row++ {
				for col := max(0, r.C0); col < min(cols, r.C1); col++ {
					g.Cells[row*cols+col].Elem = int32(i + 1)
				}
			}
		}
	}
	return g
}

func newSyntheticApp(g *textgrid.Grid, cols, rows, cur int) *app {
	ts := newTabState()
	ts.grid = g
	ts.order = visualOrder(g)
	a := &app{tabState: ts, cols: cols, rows: rows}
	a.setCur(cur)
	return a
}

func TestSpatialNavHorizontalRow(t *testing.T) {
	elems := []textgrid.Elem{
		{Kind: textgrid.ElemLink, Text: "Help", Rects: []textgrid.Rect{{C0: 1, R0: 1, C1: 5, R1: 2}}},
		{Kind: textgrid.ElemLink, Text: "History", Rects: []textgrid.Rect{{C0: 7, R0: 1, C1: 14, R1: 2}}},
		{Kind: textgrid.ElemLink, Text: "Bookmarks", Rects: []textgrid.Rect{{C0: 16, R0: 1, C1: 25, R1: 2}}},
		{Kind: textgrid.ElemLink, Text: "Downloads", Rects: []textgrid.Rect{{C0: 27, R0: 1, C1: 36, R1: 2}}},
		{Kind: textgrid.ElemLink, Text: "Settings", Rects: []textgrid.Rect{{C0: 38, R0: 1, C1: 46, R1: 2}}},
		{Kind: textgrid.ElemLink, Text: "BodyLink", Rects: []textgrid.Rect{{C0: 16, R0: 4, C1: 24, R1: 5}}},
	}
	g := makeSyntheticGrid(80, 20, elems)
	a := newSyntheticApp(g, 80, 24, 0) // starts on Help

	// Left at the start of the row does nothing (stays on Help, never calls back).
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyLeft})
	if a.cur != 0 {
		t.Fatalf("Left at first link: cur = %d, want 0 (Help)", a.cur)
	}

	// Right walks across the entire nav row without activating any link.
	for want := 1; want <= 4; want++ {
		a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyRight})
		if a.cur != want {
			t.Fatalf("Right step %d: cur = %d, want %d (%s)", want, a.cur, want, elems[want].Text)
		}
	}

	// Right at the end of the row does nothing (does not wrap to BodyLink).
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyRight})
	if a.cur != 4 {
		t.Fatalf("Right at end of row: cur = %d, want 4 (Settings)", a.cur)
	}

	// Left walks back across the nav row.
	for want := 3; want >= 0; want-- {
		a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyLeft})
		if a.cur != want {
			t.Fatalf("Left step to %d: cur = %d, want %d (%s)", want, a.cur, want, elems[want].Text)
		}
	}

	// Down from Bookmarks jumps straight to BodyLink on row 4 (skips Downloads/Settings on row 1).
	a.setCur(2) // Bookmarks
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyDown})
	if a.cur != 5 {
		t.Fatalf("Down from Bookmarks: cur = %d, want 5 (BodyLink)", a.cur)
	}
	// Up from BodyLink returns to Bookmarks (nearest by column on row 1).
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyUp})
	if a.cur != 2 {
		t.Fatalf("Up from BodyLink: cur = %d, want 2 (Bookmarks)", a.cur)
	}
}

func TestSpatialNavColumnsAndDesiredCol(t *testing.T) {
	// Three-column layout with a middle row containing only a left-column link.
	elems := []textgrid.Elem{
		{Kind: textgrid.ElemLink, Text: "C1Top", Rects: []textgrid.Rect{{C0: 2, R0: 1, C1: 10, R1: 2}}},
		{Kind: textgrid.ElemLink, Text: "C2Top", Rects: []textgrid.Rect{{C0: 25, R0: 1, C1: 35, R1: 2}}},
		{Kind: textgrid.ElemLink, Text: "C3Top", Rects: []textgrid.Rect{{C0: 55, R0: 1, C1: 65, R1: 2}}},
		{Kind: textgrid.ElemLink, Text: "OnlyLeft", Rects: []textgrid.Rect{{C0: 2, R0: 3, C1: 10, R1: 4}}},
		{Kind: textgrid.ElemLink, Text: "C1Bot", Rects: []textgrid.Rect{{C0: 2, R0: 5, C1: 10, R1: 6}}},
		{Kind: textgrid.ElemLink, Text: "C2Bot", Rects: []textgrid.Rect{{C0: 25, R0: 5, C1: 35, R1: 6}}},
		{Kind: textgrid.ElemLink, Text: "C3Bot", Rects: []textgrid.Rect{{C0: 55, R0: 5, C1: 65, R1: 6}}},
	}
	g := makeSyntheticGrid(80, 20, elems)
	a := newSyntheticApp(g, 80, 24, 2) // start on C3Top

	// Down -> OnlyLeft (only choice on row 3), then Down -> C3Bot (desired col preserved!).
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyDown})
	if a.cur != 3 {
		t.Fatalf("Down from C3Top: cur = %d, want 3 (OnlyLeft)", a.cur)
	}
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyDown})
	if a.cur != 6 {
		t.Fatalf("Down from OnlyLeft preserving desired col: cur = %d, want 6 (C3Bot)", a.cur)
	}

	// Up -> OnlyLeft -> Up -> C3Top (still preserving desired col).
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyUp})
	if a.cur != 3 {
		t.Fatalf("Up from C3Bot: cur = %d, want 3 (OnlyLeft)", a.cur)
	}
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyUp})
	if a.cur != 2 {
		t.Fatalf("Up from OnlyLeft preserving desired col: cur = %d, want 2 (C3Top)", a.cur)
	}

	// Moving horizontally resets the desired column to the new element.
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyLeft}) // C2Top
	if a.cur != 1 {
		t.Fatalf("Left from C3Top: cur = %d, want 1 (C2Top)", a.cur)
	}
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyDown}) // OnlyLeft
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyDown}) // C2Bot
	if a.cur != 5 {
		t.Fatalf("Down after horizontal move to C2Top: cur = %d, want 5 (C2Bot)", a.cur)
	}
}

func TestSpatialNavWrappedLink(t *testing.T) {
	// Wrapped link spans row 5 [50,80) and row 6 [0,20).
	elems := []textgrid.Elem{
		{Kind: textgrid.ElemLink, Text: "Above", Rects: []textgrid.Rect{{C0: 55, R0: 4, C1: 65, R1: 5}}},
		{Kind: textgrid.ElemLink, Text: "Before", Rects: []textgrid.Rect{{C0: 5, R0: 5, C1: 20, R1: 6}}},
		{Kind: textgrid.ElemLink, Text: "Wrapped", Rects: []textgrid.Rect{
			{C0: 50, R0: 5, C1: 80, R1: 6},
			{C0: 0, R0: 6, C1: 20, R1: 7},
		}},
		{Kind: textgrid.ElemLink, Text: "After", Rects: []textgrid.Rect{{C0: 30, R0: 6, C1: 45, R1: 7}}},
		{Kind: textgrid.ElemLink, Text: "Below", Rects: []textgrid.Rect{{C0: 5, R0: 7, C1: 15, R1: 8}}},
	}
	g := makeSyntheticGrid(80, 20, elems)
	a := newSyntheticApp(g, 80, 24, 0) // Above

	// Vertical traversal down from Above (col ~59): Above -> Wrapped -> Below.
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyDown})
	if a.cur != 2 {
		t.Fatalf("Down from Above: cur = %d, want 2 (Wrapped)", a.cur)
	}
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyDown})
	if a.cur != 4 {
		t.Fatalf("Down from Wrapped: cur = %d, want 4 (Below)", a.cur)
	}
	// Up from Below starting fresh (col ~9): Below -> Wrapped -> Above.
	a.setCur(4)
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyUp})
	if a.cur != 2 {
		t.Fatalf("Up from Below: cur = %d, want 2 (Wrapped)", a.cur)
	}
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyUp})
	if a.cur != 0 {
		t.Fatalf("Up from Wrapped: cur = %d, want 0 (Above)", a.cur)
	}

	// Horizontal traversal through the wrapped link: Before -> Wrapped -> After -> Wrapped -> Before.
	a.setCur(1) // Before
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyRight})
	if a.cur != 2 {
		t.Fatalf("Right from Before: cur = %d, want 2 (Wrapped)", a.cur)
	}
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyRight})
	if a.cur != 3 {
		t.Fatalf("Right from Wrapped: cur = %d, want 3 (After)", a.cur)
	}
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyLeft})
	if a.cur != 2 {
		t.Fatalf("Left from After: cur = %d, want 2 (Wrapped)", a.cur)
	}
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyLeft})
	if a.cur != 1 {
		t.Fatalf("Left from Wrapped: cur = %d, want 1 (Before)", a.cur)
	}
}

func TestSpatialNavEmptyRowsAndOffScreen(t *testing.T) {
	// Terminal rows = 12 -> pageRows = 10 (visible rows 0..9 at top=0).
	elems := []textgrid.Elem{
		{Kind: textgrid.ElemLink, Text: "TopL", Rects: []textgrid.Rect{{C0: 2, R0: 1, C1: 10, R1: 2}}},
		{Kind: textgrid.ElemLink, Text: "TopR", Rects: []textgrid.Rect{{C0: 40, R0: 1, C1: 50, R1: 2}}},
		// rows 2..4 empty
		{Kind: textgrid.ElemLink, Text: "MidL", Rects: []textgrid.Rect{{C0: 2, R0: 5, C1: 10, R1: 6}}},
		{Kind: textgrid.ElemLink, Text: "MidR", Rects: []textgrid.Rect{{C0: 40, R0: 5, C1: 50, R1: 6}}},
		// rows 6..9 empty; row 10 is 1 line off screen
		{Kind: textgrid.ElemLink, Text: "Off1L", Rects: []textgrid.Rect{{C0: 2, R0: 10, C1: 10, R1: 11}}},
		{Kind: textgrid.ElemLink, Text: "Off1R", Rects: []textgrid.Rect{{C0: 40, R0: 10, C1: 50, R1: 11}}},
		// rows 11..15 empty; row 16 is far off screen
		{Kind: textgrid.ElemLink, Text: "FarL", Rects: []textgrid.Rect{{C0: 2, R0: 16, C1: 10, R1: 17}}},
		{Kind: textgrid.ElemLink, Text: "FarR", Rects: []textgrid.Rect{{C0: 40, R0: 16, C1: 50, R1: 17}}},
	}
	g := makeSyntheticGrid(80, 25, elems)
	a := newSyntheticApp(g, 80, 12, 1) // TopR, pageRows = 10

	// Down jumps across empty rows 2..4 within the viewport to MidR without scrolling.
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyDown})
	if a.cur != 3 || a.top != 0 {
		t.Fatalf("Down over empty rows: cur=%d top=%d, want cur=3 (MidR) top=0", a.cur, a.top)
	}

	// No link below row 5 within viewport 0..9: Down scrolls 1 line (top=1, visible 1..10),
	// revealing row 10 and focusing Off1R.
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyDown})
	if a.cur != 5 || a.top != 1 {
		t.Fatalf("Down to 1-line-off-screen link: cur=%d top=%d, want cur=5 (Off1R) top=1", a.cur, a.top)
	}

	// Next 5 Downs: rows 11..15 are empty, so each Down scrolls by 1 line (top=2..6).
	for step := 1; step <= 5; step++ {
		a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyDown})
		if a.top != 1+step {
			t.Fatalf("Down empty-scroll step %d: top=%d, want %d", step, a.top, 1+step)
		}
		if a.cur == 6 || a.cur == 7 {
			t.Fatalf("Down step %d focused off-screen row 16 too early: cur=%d top=%d", step, a.cur, a.top)
		}
	}

	// Next Down sets top=7 (visible 7..16), revealing row 16 and focusing FarR (column preserved!).
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyDown})
	if a.top != 7 || a.cur != 7 {
		t.Fatalf("Down revealing FarR: cur=%d top=%d, want cur=7 (FarR) top=7", a.cur, a.top)
	}

	// Up from FarR: row 10 IS visible in 7..16, so Up jumps directly to Off1R without scrolling!
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyUp})
	if a.cur != 5 || a.top != 7 {
		t.Fatalf("Up from FarR to visible Off1R: cur=%d top=%d, want cur=5 (Off1R) top=7", a.cur, a.top)
	}

	// Up from Off1R: no link in 7..9 -> scrolls up 1 line (top=6, visible 6..15), then top=5 -> MidR!
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyUp})
	if a.top != 6 {
		t.Fatalf("Up 1st scroll: top=%d, want 6", a.top)
	}
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyUp})
	if a.top != 5 || a.cur != 3 {
		t.Fatalf("Up revealing MidR: cur=%d top=%d, want cur=3 (MidR) top=5", a.cur, a.top)
	}
}

func TestSpatialNavHorizontalScrollReveal(t *testing.T) {
	elems := []textgrid.Elem{
		{Kind: textgrid.ElemLink, Text: "Left", Rects: []textgrid.Rect{{C0: 2, R0: 1, C1: 10, R1: 2}}},
		{Kind: textgrid.ElemLink, Text: "Mid", Rects: []textgrid.Rect{{C0: 50, R0: 1, C1: 60, R1: 2}}},
		{Kind: textgrid.ElemLink, Text: "FarRight", Rects: []textgrid.Rect{{C0: 100, R0: 1, C1: 115, R1: 2}}},
	}
	g := makeSyntheticGrid(140, 10, elems)
	a := newSyntheticApp(g, 80, 12, 1) // Mid

	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyRight})
	if a.cur != 2 {
		t.Fatalf("Right to off-screen col: cur=%d, want 2 (FarRight)", a.cur)
	}
	if a.left <= 0 || 115 > a.left+a.cols {
		t.Fatalf("horizontal scroll did not reveal FarRight [100,115): left=%d cols=%d", a.left, a.cols)
	}
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyLeft})
	if a.cur != 1 {
		t.Fatalf("Left back to Mid: cur=%d, want 1", a.cur)
	}
}

func TestLeftDoesNotGoBackAndAltArrowsHistory(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/":
			io.WriteString(w, `<!doctype html><title>One</title><nav><a href="/first">FirstLink</a> <a href="/two">SecondLink</a></nav><p>PAGE_ONE_BODY</p>`)
		case "/first":
			io.WriteString(w, `<!doctype html><title>First</title><p>WRONG_PAGE_FIRST</p>`)
		case "/two":
			io.WriteString(w, `<!doctype html><title>Two</title><nav><a href="/a">AlphaLink</a> <a href="/b">BetaLink</a></nav><p>PAGE_TWO_BODY</p>`)
		}
	}))
	t.Cleanup(srv.Close)

	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("PAGE_ONE_BODY")
	r.waitRev("FirstLink")

	// Right moves from FirstLink to SecondLink without opening FirstLink.
	r.ft.send(keyRight)
	r.waitRev("SecondLink")
	time.Sleep(150 * time.Millisecond)
	if sc := r.ft.emu.screen(); strings.Contains(sc, "WRONG_PAGE_FIRST") || !strings.Contains(sc, "PAGE_ONE_BODY") {
		t.Fatalf("Right navigated instead of moving focus horizontally:\n%s", sc)
	}

	// Enter activates SecondLink -> Page Two.
	r.ft.send(keyEnter)
	r.waitText("PAGE_TWO_BODY")
	r.waitRev("AlphaLink")

	// Left at the first link on Page Two must NOT go back to Page One.
	r.ft.send(keyLeft)
	time.Sleep(250 * time.Millisecond)
	if sc := r.ft.emu.screen(); !strings.Contains(sc, "PAGE_TWO_BODY") {
		t.Fatalf("Left at first link navigated back:\n%s", sc)
	}
	r.waitRev("AlphaLink")

	// Alt+Left goes back to Page One.
	r.ft.send(keyAltLeft)
	r.waitText("PAGE_ONE_BODY")

	// Alt+Right goes forward to Page Two.
	r.ft.send(keyAltRight)
	r.waitText("PAGE_TWO_BODY")

	// Backspace goes back to Page One.
	r.ft.send(keyBackspace)
	r.waitText("PAGE_ONE_BODY")
}

func TestEditPopupAndTabOrder(t *testing.T) {
	// Verify arrows keep editing/menu meaning in text fields and popups,
	// and Tab/Shift+Tab keep document order across rows.
	elems := []textgrid.Elem{
		{Kind: textgrid.ElemLink, Text: "Row1A", Rects: []textgrid.Rect{{C0: 1, R0: 1, C1: 8, R1: 2}}},
		{Kind: textgrid.ElemLink, Text: "Row1B", Rects: []textgrid.Rect{{C0: 20, R0: 1, C1: 28, R1: 2}}},
		{Kind: textgrid.ElemLink, Text: "Row2A", Rects: []textgrid.Rect{{C0: 1, R0: 3, C1: 8, R1: 4}}},
	}
	g := makeSyntheticGrid(80, 12, elems)
	a := newSyntheticApp(g, 80, 16, 0)
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyTab})
	if a.cur != 1 {
		t.Fatalf("Tab 1: cur=%d, want 1", a.cur)
	}
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyTab})
	if a.cur != 2 {
		t.Fatalf("Tab 2: cur=%d, want 2", a.cur)
	}
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyBacktab})
	if a.cur != 1 {
		t.Fatalf("Shift+Tab: cur=%d, want 1", a.cur)
	}

	// Text field editing: Left/Right move cursor inside the field without leaving or going back.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/go" {
			io.WriteString(w, `<!doctype html><title>Out</title><p>GOT:`+htmlEscape(r.URL.Query().Get("q"))+`</p>`)
			return
		}
		io.WriteString(w, `<!doctype html><title>Edit</title><form action="/go"><input name="q" value="ac"></form>`)
	}))
	t.Cleanup(srv.Close)
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("text field")
	r.ft.send(keyEnter)
	r.waitText("Editing:")
	r.ft.send(keyLeft + "b" + keyEnter)
	r.waitText("GOT:abc")

	// Select popup: Down moves menu selection, Left closes popup without navigating.
	a.popup = &selectPopup{
		idx:    0,
		sel:    0,
		opts:   []textgrid.Option{{Label: "One"}, {Label: "Two"}},
		chosen: []bool{false, false},
	}
	a.mode = modeSelect
	a.handle(vt.Event{Kind: vt.EvKey, Key: vt.KeyDown})
	if a.popup == nil || a.popup.sel != 1 {
		t.Fatalf("Down inside select popup did not move selection: %+v", a.popup)
	}
	a.handle(vt.Event{Kind: vt.EvKey, Key: vt.KeyLeft})
	if a.mode != modeNormal || a.popup != nil {
		t.Fatalf("Left inside select popup did not close it: mode=%v popup=%v", a.mode, a.popup)
	}
}
