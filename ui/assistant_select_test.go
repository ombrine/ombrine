package ui

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/a11y"
	"browser/platform"
)

// Text selection in the assistant panel's chat (assistant_select.go):
// drag, double and triple click, Shift+click, copy as displayed text,
// the context menu, PRIMARY, auto-scroll, streaming and hidpi.

const selTestAnswer = "# Title\n\nSome **bold** text and a [link](http://127.0.0.1:9/x) and `code`.\n\n" +
	"- first\n- second\n\n1. one\n2. two\n\n```go\nfmt.Println(\"hi\")\n\nx := 1\n```\n\nDone."

const selTestText = "Title\n\nSome bold text and a link and code.\n\n• first\n• second\n\n1. one\n2. two\n\n" +
	"fmt.Println(\"hi\")\n\nx := 1\n\nDone."

// startTabsOn is startTabs on a given window (fancyWindow: scale, PRIMARY).
func startTabsOn(t *testing.T, fw *fancyWindow) *tabsHarness {
	t.Helper()
	h := &tabsHarness{t: t, win: fw.Window, done: make(chan error, 1)}
	w, hh := fw.Size()
	cfg := Config{Window: fw, Width: w, Height: hh - 70, Scripting: true, Quiet: true}
	started := make(chan *Browser, 1)
	go func() { h.done <- run(cfg, func(b *Browser) { started <- b }) }()
	h.b = <-started
	t.Cleanup(h.stop)
	return h
}

// selChat sets up the fake model, sends "hello there" and waits for the
// answer to be painted.
func selChat(t *testing.T, h *tabsHarness, answers ...string) {
	t.Helper()
	fm := &fakeModel{}
	for _, a := range answers {
		fm.steps = append(fm.steps, func(string) string { return fakeText(a) })
	}
	model := httptest.NewServer(fm)
	t.Cleanup(model.Close)
	assistSetup(t, h, model.URL)
	h.typeAssist("hello there")
	h.key("Enter", "", 0)
	h.waitSelItems(2)
}

// waitSelItems waits until n chat items are painted and no run is going.
func (h *tabsHarness) waitSelItems(n int) {
	h.t.Helper()
	h.waitFor(fmt.Sprintf("%d painted items", n), func() bool {
		h.b.as.mu.Lock()
		running, ver, items := h.b.as.running, h.b.as.ver, len(h.b.as.chat)
		h.b.as.mu.Unlock()
		return !running && items == n && len(h.b.as.sel.items) == n && h.b.as.painted == ver && !h.b.as.dirty
	})
}

// selItemText is item i's display text.
func (h *tabsHarness) selItemText(i int) string {
	var s string
	h.on(func() { s = selTextOf(h.b.as.sel.items[i].lay).s })
	return s
}

// selPoint is the window device point of offset off in item i.
func (h *tabsHarness) selPoint(i, off int) (int, int) {
	h.t.Helper()
	x, y := -1, -1
	scrolled := false
	h.on(func() {
		b := h.b
		s := &b.as.sel
		l := b.assistLayout(b.painter(nil))
		si := s.items[i]
		x0, dy := b.itemTextOrigin(si.it, si.lay, s.width)
		st := selTextOf(si.lay)
		// scroll the line into view first (the caller waits for the paint)
		cy := si.y + dy
		for k, ln := range si.lay.lines {
			if st.line[k] >= 0 && off >= st.line[k] && off <= st.lineEnd[k] {
				if cy < b.as.scroll || cy+ln.h > b.as.scroll+l.content.H() {
					b.as.scroll = math.Max(0, cy-l.content.H()/2)
					b.as.stick = false
					b.as.dirty = true
					scrolled = true
				}
				break
			}
			cy += ln.h
		}
		ly := l.content.Min.Y - b.as.scroll + si.y + dy
		pr := b.assistRect()
		for k, ln := range si.lay.lines {
			if st.line[k] >= 0 && off >= st.line[k] && off <= st.lineEnd[k] {
				px := x0 + ln.indent + segX(si.lay, st, k, off)
				x, y = int((pr.Min.X+px)*b.scale+0.5), int((pr.Min.Y+ly+ln.h/2)*b.scale)
				return
			}
			ly += ln.h
		}
	})
	if x < 0 {
		h.t.Fatalf("no point for item %d offset %d", i, off)
	}
	if scrolled {
		h.waitFor("repaint", func() bool { return !h.b.as.dirty })
	}
	return x, y
}

func (h *tabsHarness) mouseEv(kind platform.MouseKind, x, y, btn, buttons int, m platform.Mods) {
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: kind, Button: btn, Buttons: buttons, Mods: m})
}

func (h *tabsHarness) clickAtDev(x, y int, m platform.Mods) {
	h.mouseEv(platform.MouseDown, x, y, platform.ButtonLeft, platform.ButtonsLeft, m)
	h.mouseEv(platform.MouseUp, x, y, platform.ButtonLeft, 0, m)
}

func (h *tabsHarness) dragDev(x0, y0, x1, y1 int) {
	h.mouseEv(platform.MouseMove, x0, y0, 0, 0, 0)
	h.mouseEv(platform.MouseDown, x0, y0, platform.ButtonLeft, platform.ButtonsLeft, 0)
	for i := 1; i <= 4; i++ {
		h.mouseEv(platform.MouseMove, x0+(x1-x0)*i/4, y0+(y1-y0)*i/4, 0, platform.ButtonsLeft, 0)
	}
	h.mouseEv(platform.MouseUp, x1, y1, platform.ButtonLeft, 0, 0)
}

// selected is the panel's selected text (after pending events).
func (h *tabsHarness) selected() string {
	var s string
	h.on(func() { s = h.b.assistSelText() })
	return s
}

func (h *tabsHarness) waitSelected(want string) {
	h.t.Helper()
	got := ""
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if got = h.selected(); got == want {
			return
		}
	}
	var a, f int
	var unit, clicks int
	h.on(func() {
		a, f, unit, clicks = h.b.as.sel.anchor.off, h.b.as.sel.focus.off, h.b.as.sel.unit, h.b.as.sel.clicks
	})
	h.t.Fatalf("selection %q, want %q (anchor %d focus %d unit %d clicks %d)", got, want, a, f, unit, clicks)
}

func (h *tabsHarness) waitClip(want string) {
	h.t.Helper()
	got := ""
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if got, _ = h.win.ReadClipboard(); got == want {
			return
		}
	}
	h.t.Fatalf("clipboard %q, want %q", got, want)
}

func TestAssistantSelectDragAndCopy(t *testing.T) {
	h := startTabs(t, Config{}, false)
	selChat(t, h, selTestAnswer)
	if got := h.selItemText(1); got != selTestText {
		t.Fatalf("display text\n%q\nwant\n%q", got, selTestText)
	}
	if got := h.selItemText(0); got != "hello there" {
		t.Fatalf("user text %q", got)
	}
	// the I-beam over text
	x, y := h.selPoint(1, strings.Index(selTestText, "bold")+1)
	h.mouseEv(platform.MouseMove, x, y, 0, 0, 0)
	h.waitFor("I-beam", func() bool { return h.win.Cursor() == platform.CursorText })
	// drag from "there" in the user message to the end of the answer
	h.win.WriteClipboard("")
	x0, y0 := h.selPoint(0, len("hello "))
	x1, y1 := h.selPoint(1, len(selTestText))
	h.dragDev(x0, y0, x1, y1)
	want := "there\n\n" + selTestText
	h.waitSelected(want)
	agentShot(t, h, "assistant-select-drag")
	h.key("c", "c", accelMod())
	h.waitClip(want)
	// Ctrl+Insert copies too; typing still goes to the input
	h.typeAssist("ok")
	h.waitFor("typed", func() bool { return h.b.as.field.text() == "ok" })
	if got := h.selected(); got != want {
		t.Fatalf("typing changed the selection: %q", got)
	}
	// a drag inside the code block
	c0 := strings.Index(selTestText, "Println")
	x0, y0 = h.selPoint(1, c0)
	x1, y1 = h.selPoint(1, strings.Index(selTestText, ":= 1")+4)
	h.dragDev(x0, y0, x1, y1)
	h.waitSelected("Println(\"hi\")\n\nx := 1")
	// a backwards drag
	x0, y0 = h.selPoint(1, strings.Index(selTestText, "second")+3)
	x1, y1 = h.selPoint(1, strings.Index(selTestText, "first"))
	h.dragDev(x0, y0, x1, y1)
	h.waitSelected("first\n• sec")
	// Escape clears, then leaves the panel as before
	h.key("Escape", "", 0)
	h.waitSelected("")
	h.waitFor("panel keeps focus", func() bool { return h.b.as.focus })
	// a click in the input clears the chat selection
	h.dragDev(x0, y0, x1, y1)
	h.waitSelected("first\n• sec")
	l := h.assistLayoutNow()
	h.clickAssistAt(l.input.Min.X+20, l.input.Min.Y+l.input.H()/2)
	h.waitSelected("")
}

func TestAssistantSelectWordParagraphShift(t *testing.T) {
	h := startTabs(t, Config{}, false)
	selChat(t, h, selTestAnswer)
	// double click: a word
	x, y := h.selPoint(1, strings.Index(selTestText, "bold")+2)
	h.clickAtDev(x, y, 0)
	h.clickAtDev(x, y, 0)
	h.waitSelected("bold")
	// triple click: the paragraph (list item with its bullet)
	time.Sleep(600 * time.Millisecond)
	x, y = h.selPoint(1, strings.Index(selTestText, "first")+2)
	h.clickAtDev(x, y, 0)
	h.clickAtDev(x, y, 0)
	h.clickAtDev(x, y, 0)
	h.waitSelected("• first")
	time.Sleep(600 * time.Millisecond)
	x, y = h.selPoint(1, strings.Index(selTestText, "Some")+1)
	h.clickAtDev(x, y, 0)
	h.clickAtDev(x, y, 0)
	h.clickAtDev(x, y, 0)
	h.waitSelected("Some bold text and a link and code.")
	// Shift+click extends from the anchor
	time.Sleep(600 * time.Millisecond)
	x, y = h.selPoint(1, strings.Index(selTestText, "Title"))
	h.clickAtDev(x, y, 0)
	x, y = h.selPoint(1, strings.Index(selTestText, "text"))
	h.clickAtDev(x, y, platform.ModShift)
	h.waitSelected("Title\n\nSome bold ")
	// a double click on a link selects its word without opening it twice
	n := 0
	h.on(func() { n = len(h.b.tabs) })
	time.Sleep(600 * time.Millisecond)
	x, y = h.selPoint(1, strings.Index(selTestText, "link")+1)
	h.mouseEv(platform.MouseMove, x, y, 0, 0, 0)
	h.clickAtDev(x, y, 0)
	h.clickAtDev(x, y, 0)
	h.waitSelected("link")
	h.waitFor("one tab for the link", func() bool { return len(h.b.tabs) == n+1 })
	// a drag from a link selects and opens nothing
	time.Sleep(600 * time.Millisecond)
	x1, y1 := h.selPoint(1, strings.Index(selTestText, " and code"))
	h.dragDev(x, y, x1, y1)
	h.waitSelected("ink")
	time.Sleep(100 * time.Millisecond)
	h.on(func() {
		if len(h.b.tabs) != n+1 {
			t.Errorf("a drag from a link opened it (%d tabs)", len(h.b.tabs))
		}
	})
}

// menuRowCenter is the device centre of row i of the open list menu.
func (h *tabsHarness) menuRowCenter(i int) (int, int, []string) {
	var x, y int
	var labels []string
	h.waitFor("menu", func() bool { return h.b.fx.menu != nil })
	h.on(func() {
		m := h.b.fx.menu
		for _, e := range m.entries {
			labels = append(labels, e.label)
		}
		r := m.rows()[i]
		x, y = int((r.Min.X+r.W()/2)*h.b.scale), int((r.Min.Y+r.H()/2)*h.b.scale)
	})
	return x, y, labels
}

func TestAssistantSelectContextMenu(t *testing.T) {
	h := startTabs(t, Config{}, false)
	selChat(t, h, selTestAnswer)
	h.win.WriteClipboard("")
	// nothing selected: Copy is disabled, Select all is not
	x, y := h.selPoint(1, 3)
	h.mouseEv(platform.MouseDown, x, y, platform.ButtonRight, platform.ButtonsRight, 0)
	h.mouseEv(platform.MouseUp, x, y, platform.ButtonRight, 0, 0)
	mx, my, labels := h.menuRowCenter(2)
	if strings.Join(labels, "|") != "Copy||Select all" {
		t.Fatalf("menu %q", labels)
	}
	h.on(func() {
		if !h.b.fx.menu.entries[0].disabled {
			t.Error("Copy enabled without a selection")
		}
	})
	agentShot(t, h, "assistant-select-menu")
	h.clickAtDev(mx, my, 0) // Select all
	want := "hello there\n\n" + selTestText
	h.waitSelected(want)
	// the input keeps its text and is not selected
	h.on(func() {
		if s0, s1 := h.b.as.field.sel(); s0 != s1 {
			t.Error("Select all selected the input")
		}
	})
	h.mouseEv(platform.MouseDown, x, y, platform.ButtonRight, platform.ButtonsRight, 0)
	h.mouseEv(platform.MouseUp, x, y, platform.ButtonRight, 0, 0)
	mx, my, _ = h.menuRowCenter(0)
	h.clickAtDev(mx, my, 0) // Copy
	h.waitClip(want)
	// the menu key opens it while there is a selection
	h.key("ContextMenu", "", 0)
	h.waitFor("keyboard menu", func() bool { return h.b.fx.menu != nil })
	h.key("Escape", "", 0)
	h.waitFor("menu closed", func() bool { return h.b.fx.menu == nil })
	// Ctrl+A selects the chat while it has a selection
	x, y = h.selPoint(1, 0)
	x1, y1 := h.selPoint(1, 5)
	h.dragDev(x, y, x1, y1)
	h.waitSelected("Title")
	h.key("a", "a", accelMod())
	h.waitSelected(want)
	// accessibility: the rows' text and the selection in it
	h.on(func() {
		nodes, _ := h.b.buildChrome()
		var txt *a11y.Node
		for i := range nodes {
			if nodes[i].ID == axAssistText+1 {
				txt = &nodes[i]
			}
		}
		if txt == nil || txt.Name != selTestText || txt.Parent != axAssistItem+1 {
			t.Errorf("answer text leaf %+v", txt)
		}
		a, f, ok := h.b.assistAXSel()
		if !ok || a != (a11y.Position{Node: axAssistText, Offset: 0}) || f != (a11y.Position{Node: axAssistText + 1, Offset: len([]rune(selTestText))}) {
			t.Errorf("a11y selection %v %v %v", a, f, ok)
		}
	})
	// New chat clears it
	h.clickAssist("new")
	h.waitSelected("")
	h.on(func() {
		if h.b.as.sel.has() {
			t.Error("selection kept after New chat")
		}
	})
}

// slowModel streams the second answer in two parts, the second when
// release is closed.
type slowModel struct {
	n       int
	release chan struct{}
}

func (m *slowModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, io.LimitReader(r.Body, 8<<20))
	m.n++
	w.Header().Set("Content-Type", "text/event-stream")
	if m.n == 1 {
		io.WriteString(w, fakeText("The first answer has several words."))
		return
	}
	full := fakeText("Streaming ", "more text below.")
	// write everything up to the second content chunk, then wait
	i := strings.Index(full, "more text")
	j := strings.LastIndex(full[:i], "data: ")
	io.WriteString(w, full[:j])
	w.(http.Flusher).Flush()
	select {
	case <-m.release:
	case <-r.Context().Done():
		return
	}
	io.WriteString(w, full[j:])
}

func TestAssistantSelectSurvivesStreaming(t *testing.T) {
	sm := &slowModel{release: make(chan struct{})}
	model := httptest.NewServer(sm)
	defer model.Close()
	h := startTabs(t, Config{}, false)
	assistSetup(t, h, model.URL)
	h.typeAssist("one")
	h.key("Enter", "", 0)
	h.waitSelItems(2)
	txt := h.selItemText(1)
	x, y := h.selPoint(1, strings.Index(txt, "several")+2)
	h.clickAtDev(x, y, 0)
	h.clickAtDev(x, y, 0)
	h.waitSelected("several")
	// a second question: its answer streams in below the selection
	h.typeAssist("two")
	h.key("Enter", "", 0)
	h.waitFor("streaming", func() bool {
		ch := h.assistChat()
		return len(ch) == 4 && strings.HasPrefix(ch[3].text, "Streaming") && len(h.b.as.sel.items) == 4
	})
	if got := h.selected(); got != "several" {
		t.Fatalf("selection while streaming %q", got)
	}
	close(sm.release)
	h.waitSelItems(4)
	h.waitSelected("several")
	h.key("c", "c", accelMod())
	h.waitClip("several")
	// a selection inside the streamed answer, then more chat: kept
	txt = h.selItemText(3)
	x0, y0 := h.selPoint(3, 0)
	x1, y1 := h.selPoint(3, len("Streaming more"))
	h.dragDev(x0, y0, x1, y1)
	h.waitSelected("Streaming more")
	h.on(func() { h.b.as.addItem(&chatItem{kind: chatNotice, text: "A notice below"}) })
	h.waitSelItems(5)
	h.waitSelected("Streaming more")
	_ = txt
}

func TestAssistantSelectHiDPIAndPrimary(t *testing.T) {
	fw := newFancy(1600, 1200, 2)
	h := startTabsOn(t, fw)
	long := strings.Repeat("Line of the long answer.\n\n", 60) + "The end."
	selChat(t, h, selTestAnswer, long)
	h.on(func() {
		if h.b.scale != 2 {
			t.Errorf("scale %v", h.b.scale)
		}
	})
	// hit-testing at 2x: a word, then a drag
	x, y := h.selPoint(1, strings.Index(selTestText, "second")+1)
	h.clickAtDev(x, y, 0)
	h.clickAtDev(x, y, 0)
	h.waitSelected("second")
	select {
	case s := <-fw.primaryCh:
		if s != "second" {
			t.Errorf("PRIMARY %q", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PRIMARY not set")
	}
	time.Sleep(600 * time.Millisecond)
	x0, y0 := h.selPoint(1, strings.Index(selTestText, "one"))
	x1, y1 := h.selPoint(1, strings.Index(selTestText, "two")+3)
	h.dragDev(x0, y0, x1, y1)
	h.waitSelected("one\n2. two")
	select {
	case s := <-fw.primaryCh:
		if s != "one\n2. two" {
			t.Errorf("PRIMARY %q", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PRIMARY not set after the drag")
	}
	// auto-scroll: a long answer, drag from the bottom past the top edge
	h.typeAssist("more")
	h.key("Enter", "", 0)
	h.waitSelItems(4)
	txt := h.selItemText(3)
	x0, y0 = h.selPoint(3, strings.Index(txt, "The end.")+3)
	var top int
	var scroll0 float64
	h.on(func() {
		l := h.b.assistLayout(h.b.painter(nil))
		top = int((h.b.assistRect().Min.Y + l.content.Min.Y - 30) * h.b.scale)
		scroll0 = h.b.as.scroll
	})
	h.mouseEv(platform.MouseDown, x0, y0, platform.ButtonLeft, platform.ButtonsLeft, 0)
	h.mouseEv(platform.MouseMove, x0, y0-40, 0, platform.ButtonsLeft, 0)
	h.mouseEv(platform.MouseMove, x0, top, 0, platform.ButtonsLeft, 0)
	h.waitFor("auto-scroll", func() bool { return h.b.as.scroll < scroll0-300 })
	h.mouseEv(platform.MouseUp, x0, top, platform.ButtonLeft, 0, 0)
	got := h.selected()
	if !strings.HasSuffix(got, "\n\nThe") || strings.Count(got, "Line of the long answer.") < 10 {
		t.Fatalf("auto-scrolled selection %q", got)
	}
	agentShot(t, h, "assistant-select-hidpi")
}
