package tui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/textgrid"
	"browser/tui/vt"
)

func TestSpacePagingDoesNotToggleScrollFocusedCheckbox(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		var b strings.Builder
		b.WriteString(`<!doctype html><title>LongForm</title><p><a href="#top">TopLink</a></p>`)
		for i := 0; i < 24; i++ {
			b.WriteString("<div>Filler line.</div>")
		}
		b.WriteString(`<p><input type="checkbox" id="cb" checked onchange="document.getElementById('st').textContent='TOGGLED:'+this.checked"> Keep enabled</p><p id="st">UNCHANGED</p>`)
		for i := 0; i < 35; i++ {
			b.WriteString("<div>More filler line.</div>")
		}
		b.WriteString(`<p>BOTTOM_SENTINEL</p>`)
		io.WriteString(w, b.String())
	}))
	t.Cleanup(srv.Close)
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("TopLink")
	// Page down with Space onto the section containing the checkbox, then
	// keep paging down with Space until BOTTOM_SENTINEL appears.
	for i := 0; i < 5; i++ {
		r.ft.send(" ")
		time.Sleep(150 * time.Millisecond)
		if strings.Contains(r.ft.emu.screen(), "BOTTOM_SENTINEL") {
			break
		}
	}
	sc := r.ft.emu.screen()
	if !strings.Contains(sc, "BOTTOM_SENTINEL") {
		t.Fatalf("Space paging trapped before reaching bottom:\n%s", sc)
	}
	if strings.Contains(sc, "TOGGLED:") {
		t.Fatalf("Space paging toggled a scroll-focused checkbox:\n%s", sc)
	}
}

func TestCurrentPageLinkNotLinkColored(t *testing.T) {
	g := &textgrid.Grid{
		Cols: 20, Rows: 2,
		Cells: make([]textgrid.Cell, 40),
		Elems: []textgrid.Elem{
			{Kind: textgrid.ElemLink, Current: true, Text: "Help", Rects: []textgrid.Rect{{C0: 0, R0: 0, C1: 4, R1: 1}}},
			{Kind: textgrid.ElemLink, Current: false, Text: "History", Rects: []textgrid.Rect{{C0: 6, R0: 0, C1: 13, R1: 1}}},
		},
	}
	for i, ch := range "Help" {
		g.Cells[i] = textgrid.Cell{R: ch, W: 1, Attr: textgrid.Bold, Elem: 1}
	}
	for i, ch := range "History" {
		g.Cells[6+i] = textgrid.Cell{R: ch, W: 1, Elem: 2}
	}
	a := &app{tabState: &tabState{grid: g, cur: 1}, cols: 20, rows: 5}
	helpCell := a.cellAt(g, 0, 0, true)
	histCell := a.cellAt(g, 6, 0, false)
	if helpCell.FG != vt.Default {
		t.Errorf("aria-current link got link foreground %v, want default", helpCell.FG)
	}
	if histCell.FG != colLink {
		t.Errorf("ordinary link got foreground %v, want %v", histCell.FG, colLink)
	}
}

func TestSearchHighlightDoesNotLeakAfterEscOrNav(t *testing.T) {
	makeGrid := func(doc *dom.Document, word string) *textgrid.Grid {
		g := &textgrid.Grid{Cols: 30, Rows: 2, Cells: make([]textgrid.Cell, 60)}
		for i, ch := range word {
			g.Cells[i] = textgrid.Cell{R: ch, W: 1}
		}
		return g
	}
	doc1 := &dom.Document{URL: "https://example.com/1"}
	doc2 := &dom.Document{URL: "https://example.com/2"}
	g1 := makeGrid(doc1, "hello domain world")
	g2 := makeGrid(doc2, "another domain page")

	a := &app{tabState: newTabState(), cols: 30, rows: 10}
	a.setGrid(gridResult{g: g1, doc: doc1})
	a.startSearch("domain", 1)
	if len(a.search.matches) == 0 {
		t.Fatal("expected initial search match")
	}
	// Esc clears highlights and subsequent redraws of the same document
	// must not bring them back.
	a.normalKey(vt.Event{Kind: vt.EvKey, Key: vt.KeyEscape})
	a.setGrid(gridResult{g: g1, doc: doc1})
	if len(a.search.matches) != 0 {
		t.Fatalf("search matches resurrected after Esc + redraw: %v", a.search.matches)
	}

	// Navigating to a new document must not resurrect search highlights
	// when a second grid arrives for the new document.
	a.startSearch("domain", 1)
	if len(a.search.matches) == 0 {
		t.Fatal("expected match before navigation")
	}
	a.setGrid(gridResult{g: g2, doc: doc2})
	a.setGrid(gridResult{g: g2, doc: doc2})
	if len(a.search.matches) != 0 {
		t.Fatalf("search matches leaked across navigation onto new doc: %v", a.search.matches)
	}
}

func TestSameDocFragmentNavDoesNotStickLoadingAndUpdatesFocus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		var b strings.Builder
		b.WriteString(`<!doctype html><title>Frag</title><p><a href="#sec">TopJump</a></p>`)
		for i := 0; i < 35; i++ {
			b.WriteString("<p>Spacer line.</p>")
		}
		b.WriteString(`<h2 id="sec">TargetSection</h2><p><a href="/other">SectionLink</a></p>`)
		for i := 0; i < 10; i++ {
			b.WriteString("<p>After line.</p>")
		}
		io.WriteString(w, b.String())
	}))
	t.Cleanup(srv.Close)
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("TopJump")
	r.ft.send("g" + srv.URL + "/#sec\r")
	r.waitText("TargetSection")
	time.Sleep(300 * time.Millisecond)
	first, _, _ := strings.Cut(r.ft.emu.screen(), "\n")
	if strings.Contains(first, "loading") {
		t.Fatalf("title bar stuck on loading after same-document fragment nav:\n%s", r.ft.emu.screen())
	}
	if rev := r.ft.emu.reversed(1, r.ft.rows-1); !strings.Contains(rev, "SectionLink") {
		t.Fatalf("focus not moved onto visible link after fragment scroll; reversed=%q\n%s", rev, r.ft.emu.screen())
	}
}

func TestMultiSelectPopupNoTruncationAndPadding(t *testing.T) {
	scr := vt.NewScreen(nil, 80, 24, vt.Colors16)
	a := &app{
		tabState: newTabState(),
		scr:      scr,
		cols:     80,
		rows:     24,
		mode:     modeSelect,
		popup: &selectPopup{
			idx:      -1,
			multiple: true,
			opts: []textgrid.Option{
				{Label: "Apple", Selected: true},
				{Label: "Banana"},
				{Label: "Cherry"},
			},
			chosen: []bool{true, false, false},
		},
	}
	a.drawPopup()
	var lines []string
	for y := 0; y < 24; y++ {
		var b strings.Builder
		for x := 0; x < 80; x++ {
			b.WriteRune(scr.Get(x, y).R)
		}
		if s := strings.TrimSpace(b.String()); s != "" {
			lines = append(lines, s)
		}
	}
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "…") {
		t.Fatalf("multi-select popup truncated short option labels:\n%s", joined)
	}
	for _, want := range []string{"[x] Apple ", "[ ] Banana ", "[ ] Cherry "} {
		if !strings.Contains(joined, want) {
			t.Errorf("multi-select popup missing %q:\n%s", want, joined)
		}
	}
}

func TestEditClearsStaleStatusHint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<!doctype html><title>EditStatus</title><form><input name="q" value="hi"></form>`)
	}))
	t.Cleanup(srv.Close)
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("text field")
	r.ft.send("a") // puts "bookmarked EditStatus" on the status line
	r.waitText("bookmarked EditStatus")
	r.ft.send(keyEnter) // enters modeEdit
	time.Sleep(250 * time.Millisecond)
	lines := strings.Split(strings.TrimRight(r.ft.emu.screen(), "\n"), "\n")
	status := lines[len(lines)-1]
	if !strings.Contains(status, "Editing:") {
		t.Fatalf("stale status hid editing instructions: %q", status)
	}
}

func TestPositionBotAtExtraGridRow(t *testing.T) {
	a := &app{
		tabState: &tabState{
			grid: &textgrid.Grid{Cols: 80, Rows: 56},
			top:  33, // engine max scroll (Rows-1-pageRows = 56-1-22 = 33)
		},
		cols: 80,
		rows: 24,
	}
	if got := a.position(); got != "Bot" {
		t.Fatalf("position() at bottom of document = %q, want \"Bot\"", got)
	}
}
