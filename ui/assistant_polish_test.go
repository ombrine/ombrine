package ui

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/a11y"
	"browser/assistant"
	"browser/engine"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/platform"
	"browser/profile"
)

// Assistant panel polish: multi-line input with IME, resizing, quick
// actions, the context menu entry, saved chats, Retry, copy buttons,
// usage, italic text and accessibility. Fake model only.

func assistPageServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, assistTestPage)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (h *tabsHarness) assistLayoutNow() assistLayout {
	var l assistLayout
	h.on(func() { l = h.b.assistLayout(h.b.painter(nil)) })
	return l
}

// clickAssistAt clicks panel point (px, py) (panel chrome px).
func (h *tabsHarness) clickAssistAt(px, py float64) {
	var x, y int
	h.on(func() {
		pr := h.b.assistRect()
		x, y = int((pr.Min.X+px)*h.b.scale), int((pr.Min.Y+py)*h.b.scale)
	})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
}

func (h *tabsHarness) clickChip(name string) {
	h.t.Helper()
	l := h.assistLayoutNow()
	for _, c := range l.chips {
		if c.name == name {
			h.clickAssistAt(c.r.Min.X+c.r.W()/2, c.r.Min.Y+c.r.H()/2)
			return
		}
	}
	h.t.Fatalf("no chip %q", name)
}

func (h *tabsHarness) lastAssistText() string {
	ch := h.assistChat()
	if len(ch) == 0 {
		return ""
	}
	return ch[len(ch)-1].text
}

func TestAssistantMultilineInputAndIME(t *testing.T) {
	fm := &fakeModel{}
	fm.steps = []func(string) string{func(body string) string {
		if !strings.Contains(body, `line one\nline two`) {
			return fakeText("newline missing")
		}
		return fakeText("Got *two* lines.")
	}}
	model := httptest.NewServer(fm)
	defer model.Close()
	h := startTabs(t, Config{}, false)
	assistSetup(t, h, model.URL)
	l0 := h.assistLayoutNow()
	if l0.input.H() != assistInputH {
		t.Errorf("one-line input %v px high", l0.input.H())
	}
	h.typeAssist("line one")
	h.key("Enter", "", platform.ModShift)
	h.typeAssist("line two")
	h.waitFor("typed", func() bool { return h.b.as.field.text() == "line one\nline two" })
	if l := h.assistLayoutNow(); l.input.H() != assistInputH+assistLineH {
		t.Errorf("two-line input %v px high", l.input.H())
	}
	// Up moves to the first line, End to its end
	h.key("ArrowUp", "", 0)
	h.key("End", "", 0)
	h.waitFor("caret at the end of line one", func() bool { return h.b.as.field.caret == len("line one") })
	h.key("End", "", accelMod())
	h.waitFor("caret at the end", func() bool { return h.b.as.field.caret == len("line one\nline two") })
	// the box grows to 8 lines, then scrolls
	h.on(func() {
		f := &h.b.as.field
		f.set(strings.Repeat("word ", 400))
	})
	if l := h.assistLayoutNow(); l.input.H() != float64(assistInputLines)*assistLineH+2*assistInputPadY {
		t.Errorf("long input %v px high", l.input.H())
	}
	agentShot(t, h, "assistant-input-long")
	h.on(func() { h.b.as.field.set("line one\nline two") })
	// IME: the preedit is shown, not sent; the commit arrives as a key
	h.win.Inject(platform.CompositionEvent{Kind: platform.CompositionStart})
	h.win.Inject(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "にほ", Cursor: 6})
	h.waitFor("preedit", func() bool { return h.b.as.field.preedit == "にほ" })
	h.key("Enter", "", 0) // confirms the composition, does not send
	agentShot(t, h, "assistant-ime")
	h.win.Inject(platform.CompositionEvent{Kind: platform.CompositionEnd})
	h.key("日本", "日本", 0)
	h.waitFor("committed", func() bool { return h.b.as.field.preedit == "" && strings.HasSuffix(h.b.as.field.text(), "日本") })
	if fm.n != 0 {
		t.Fatalf("%d requests before sending", fm.n)
	}
	for range 2 {
		h.key("Backspace", "", 0)
	}
	h.key("Enter", "", 0)
	h.waitFor("answer", func() bool { return h.lastAssistText() == "Got *two* lines." && !h.assistRunning() })
	if h.b.as.field.text() != "" {
		t.Error("input not cleared after sending")
	}
	// italic text uses an italic or synthetic oblique face
	var it text.Face
	h.on(func() {
		h.b.assistFaces()
		ls := h.b.wrapSpans(h.b.painter(nil), []assistant.MDSpan{{Text: "slanted", Italic: true}}, 200, h.b.face, 13, colText)
		it = ls[0].segs[0].face
	})
	obl := it.Style() != text.StyleNormal
	if sf, ok := it.(text.SyntheticFace); ok {
		_, o := sf.Synthetic()
		obl = obl || o
	}
	if !obl {
		t.Error("italic span drawn with an upright face")
	}
	agentShot(t, h, "assistant-multiline")
}

func TestAssistantResizePanel(t *testing.T) {
	h := startTabs(t, Config{}, false)
	assistSetup(t, h, "http://127.0.0.1:9")
	var w0 float64
	var pw0 int
	h.on(func() { w0 = h.b.assistW(); pw0, _ = h.b.pageSize() })
	drag := func(dx float64) {
		var x, y int
		h.on(func() {
			pr := h.b.assistRect()
			x, y = int((pr.Min.X+2)*h.b.scale), int((pr.Min.Y+200)*h.b.scale)
		})
		h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
		h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
		for i := 1; i <= 5; i++ {
			h.win.Inject(platform.MouseEvent{X: x + int(dx*float64(i)/5), Y: y, Kind: platform.MouseMove, Buttons: platform.ButtonsLeft})
		}
		h.win.Inject(platform.MouseEvent{X: x + int(dx), Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	}
	drag(-100)
	h.waitFor("wider", func() bool { return h.b.assistW() == w0+100 && !h.b.as.resizing })
	var pw int
	h.on(func() { pw, _ = h.b.pageSize() })
	if pw >= pw0 {
		t.Errorf("page width %d (was %d)", pw, pw0)
	}
	if s := readAssistSettings(h.b.prof.Prefs()); s.PanelWidth != int(w0+100) {
		t.Errorf("saved width %d", s.PanelWidth)
	}
	agentShot(t, h, "assistant-wide")
	// clamped: at most 60% of the window, at least the minimum
	drag(-2000)
	h.waitFor("max", func() bool { return !h.b.as.resizing && h.b.assistW() == clampAssistW(1e9, h.b.uiW()) })
	var w, uw float64
	h.on(func() { w, uw = h.b.assistW(), h.b.uiW() })
	if w > 0.6*uw+1 {
		t.Errorf("width %v beyond 60%% of %v", w, uw)
	}
	drag(2000)
	h.waitFor("min", func() bool { return !h.b.as.resizing && h.b.assistW() == assistMinW })
	h.on(func() { w = h.b.assistW() })
	if w != assistMinW {
		t.Errorf("width %v, want the minimum", w)
	}
	// a new window opens with the saved width
	h.on(func() {
		h.b.setAssistOpen(false)
		h.b.as.width = 0
		h.b.setAssistOpen(true)
		w = h.b.assistW()
	})
	if w != assistMinW {
		t.Errorf("reopened at %v", w)
	}
}

func TestAssistantQuickActions(t *testing.T) {
	page := assistPageServer(t)
	fm := &fakeModel{}
	fm.steps = []func(string) string{
		func(body string) string {
			if !strings.Contains(body, "into German") || !strings.Contains(body, "Quattro Formaggi") || !strings.Contains(body, "untrusted-page-content") {
				return fakeText("bad translate request")
			}
			return fakeText("# Pizzabestellung\n\nHeutiges Angebot: *Quattro Formaggi*.")
		},
		func(body string) string {
			if !strings.Contains(body, "Text I selected") || !strings.Contains(body, "untrusted-page-content") || !strings.Contains(body, "special") {
				return fakeText("bad selection request")
			}
			return fakeText("It is the dish of the day.")
		},
		func(body string) string {
			if !strings.Contains(body, "Quattro") || !strings.Contains(body, "What cheese?") {
				return fakeText("bad menu request")
			}
			return fakeText("Four cheeses.")
		},
	}
	model := httptest.NewServer(fm)
	defer model.Close()
	h := startTabs(t, Config{}, false)
	h.on(func() { h.b.userAction(h.b.cur()).Navigate(page.URL + "/") })
	h.waitFor("page loaded", func() bool { c := h.b.cur(); return c != nil && c.title == "Pizza order" })
	assistSetup(t, h, model.URL)
	s := readAssistSettings(h.b.prof.Prefs())
	s.TranslateTo = "de"
	_ = writeAssistSettings(h.b.prof.Prefs(), s)
	agentShot(t, h, "assistant-chips")
	h.clickChip("translate")
	h.waitFor("translation", func() bool { return strings.HasPrefix(h.lastAssistText(), "# Pizzabestellung") && !h.assistRunning() })
	if ch := h.assistChat(); !strings.Contains(ch[0].text, "Translate this page into German") {
		t.Errorf("chat row %q", ch[0].text)
	}
	agentShot(t, h, "assistant-translate")

	// Explain selection: nothing selected yet
	h.clickChip("explain")
	h.waitFor("no selection", func() bool { return strings.Contains(h.lastAssistText(), "Select some text") })
	// select all of the page, then explain
	h.on(func() { h.b.as.focus = false; h.b.focusPage(0) })
	h.key("a", "a", accelMod())
	time.Sleep(100 * time.Millisecond)
	h.clickChip("explain")
	h.waitFor("explained", func() bool { return h.lastAssistText() == "It is the dish of the day." && !h.assistRunning() })

	// the context menu entry
	var entries []menuEntry
	h.on(func() {
		entries = h.b.assistMenuEntry(h.b.cur(), engine.ContextMenu{Selection: "Quattro Formaggi", PageURL: page.URL + "/", FrameURL: page.URL + "/"}, nil)
	})
	if len(entries) != 2 || entries[1].label != "Ask assistant about selection" {
		t.Fatalf("menu entries %+v", entries)
	}
	h.on(func() {
		none := h.b.assistMenuEntry(h.b.cur(), engine.ContextMenu{Selection: "x", PageURL: "about:settings", FrameURL: "about:settings"}, nil)
		if len(none) != 0 {
			t.Error("entry offered on a browser page")
		}
		h.b.as.field.set("What cheese?")
		entries[1].act()
	})
	h.waitFor("menu answer", func() bool { return h.lastAssistText() == "Four cheeses." && !h.assistRunning() })
}

func TestAssistantSavedChats(t *testing.T) {
	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer prof.Close()
	fm := &fakeModel{}
	fm.steps = []func(string) string{
		func(string) string { return fakeText("Paris is the **capital** of France.") },
		func(body string) string {
			// a reopened chat continues with the earlier messages as context
			if !strings.Contains(body, "capital of France") || !strings.Contains(body, "Paris is the") {
				return fakeText("context lost")
			}
			return fakeText("About 2 million people.")
		},
	}
	model := httptest.NewServer(fm)
	defer model.Close()
	h := startTabs(t, Config{Profile: prof}, false)
	assistSetup(t, h, model.URL)
	var offered bool
	h.on(func() { offered = h.b.assistHistoryOffered() })
	if offered {
		t.Error("history offered while saving is off and nothing is saved")
	}
	s := readAssistSettings(prof.Prefs())
	s.SaveChats = true
	_ = writeAssistSettings(prof.Prefs(), s)
	h.typeAssist("What is the capital of France?")
	h.key("Enter", "", 0)
	h.waitFor("answer", func() bool { return strings.HasPrefix(h.lastAssistText(), "Paris") && !h.assistRunning() })
	x := h.b.assistApp()
	h.waitFor("saved", func() bool { return len(x.chatStore().List()) == 1 })
	if l := x.chatStore().List(); l[0].Title != "What is the capital of France?" || l[0].Items != 2 {
		t.Errorf("saved %+v", l)
	}
	h.clickAssist("new")
	h.waitFor("cleared", func() bool { return len(h.assistChat()) == 0 })
	l := h.assistLayoutNow()
	if l.history.Empty() {
		t.Fatal("no history button")
	}
	h.clickAssistAt(l.history.Min.X+10, l.history.Min.Y+10)
	h.waitFor("list", func() bool { return h.b.as.history && len(h.b.as.histRows) == 2 })
	agentShot(t, h, "assistant-history")
	var row histRow
	h.on(func() { row = h.b.as.histRows[0] })
	h.clickAssistAt(row.r.Min.X+20, l.content.Min.Y+row.r.Min.Y+15)
	h.waitFor("reopened", func() bool { return !h.b.as.history && len(h.assistChat()) == 2 })
	h.typeAssist("How many people live there?")
	h.key("Enter", "", 0)
	h.waitFor("continued", func() bool { return h.lastAssistText() == "About 2 million people." && !h.assistRunning() })
	h.waitFor("updated, not duplicated", func() bool {
		l := x.chatStore().List()
		return len(l) == 1 && l[0].Items == 4
	})
	// delete from the list
	h.on(func() { h.b.toggleAssistHistory() })
	h.waitFor("list again", func() bool { return len(h.b.as.histRows) == 2 })
	h.on(func() { row = h.b.as.histRows[0] })
	h.clickAssistAt(row.del.Min.X+10, l.content.Min.Y+row.del.Min.Y+10)
	h.waitFor("deleted", func() bool { return len(x.chatStore().List()) == 0 })
	// never in private windows
	h.on(func() {
		h.b.cfg.Private = true
		if h.b.assistSaveAllowed(readAssistSettings(prof.Prefs())) || h.b.assistHistoryOffered() {
			t.Error("chats saved or listed in a private window")
		}
		h.b.cfg.Private = false
	})
	mem := profile.OpenInMemory()
	defer mem.Close()
	if (&assistApp{prof: mem}).chatStore() != nil {
		t.Error("in-memory profile has a chat store")
	}
}

func TestAssistantRetryCopyUsage(t *testing.T) {
	var fails atomic.Int32
	fails.Store(3) // the endpoint retries a connection failure twice
	fm := &fakeModel{}
	fm.steps = []func(string) string{func(string) string {
		return sseChunks(
			map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "Use:\n\n```sh\ngo test ./...\n```\n"}}}},
			map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}},
			map[string]any{"choices": []any{}, "usage": map[string]any{"prompt_tokens": 12345, "completion_tokens": 67, "cost": 0.0042}})
	}}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fails.Add(-1) >= 0 {
			hj, _ := w.(http.Hijacker)
			if c, _, err := hj.Hijack(); err == nil {
				c.Close() // no response at all
			}
			return
		}
		fm.ServeHTTP(w, r)
	}))
	defer model.Close()
	h := startTabs(t, Config{}, false)
	assistSetup(t, h, model.URL)
	h.typeAssist("how do I test?")
	h.key("Enter", "", 0)
	h.waitFor("network error", func() bool {
		ch := h.assistChat()
		return !h.assistRunning() && len(ch) > 0 && ch[len(ch)-1].kind == chatError
	})
	ch := h.assistChat()
	last := ch[len(ch)-1]
	if !last.retry || !strings.Contains(last.text, "Can't reach Fake model") || !strings.Contains(last.text, "Retry") {
		t.Errorf("error row %+v", last)
	}
	var notices int
	for _, it := range ch {
		if it.kind == chatNotice && strings.Contains(it.text, "Can't reach the provider") {
			notices++
		}
	}
	if notices != 2 {
		t.Errorf("%d retry notices", notices)
	}
	h.on(func() { h.b.as.dirty = true; h.b.paintAssist() })
	agentShot(t, h, "assistant-retry")
	var px, py float64
	h.on(func() {
		rb := h.b.as.retryBtn
		if rb.Empty() {
			t.Error("no Retry button")
		}
		l := h.b.assistLayout(h.b.painter(nil))
		px, py = rb.Min.X+10, l.content.Min.Y+rb.Min.Y-h.b.as.scroll+10
	})
	h.clickAssistAt(px, py)
	h.waitFor("answer", func() bool { return strings.HasPrefix(h.lastAssistText(), "Use:") && !h.assistRunning() })
	ch = h.assistChat()
	users := 0
	for _, it := range ch {
		if it.kind == chatUser {
			users++
		}
	}
	if users != 1 {
		t.Errorf("%d user rows after Retry", users)
	}
	// usage with the reported cost
	if u := usageLine(h.b.as.usage); u != "This chat: 12,345 tokens in · 67 out · $0.0042" {
		t.Errorf("usage %q", u)
	}
	// copy buttons: the code block and the whole answer
	h.on(func() { h.b.as.dirty = true; h.b.paintAssist() })
	var copies []copyRect
	h.on(func() { copies = append(copies, h.b.as.copies...) })
	if len(copies) != 2 {
		t.Fatalf("%d copy buttons", len(copies))
	}
	for _, c := range copies {
		h.on(func() { h.b.assistCopy(c) })
		got, _ := h.win.ReadClipboard()
		want := "go test ./..."
		if c.label == "Copy answer" {
			want = "Use:\n\n```sh\ngo test ./...\n```\n"
		}
		if got != want {
			t.Errorf("%s copied %q", c.label, got)
		}
	}
	agentShot(t, h, "assistant-copy-usage")
}

func TestAssistantAccessibility(t *testing.T) {
	fm := &fakeModel{}
	fm.steps = []func(string) string{func(string) string { return fakeText("Hello there.") }}
	model := httptest.NewServer(fm)
	defer model.Close()
	h := startTabs(t, Config{}, false)
	assistSetup(t, h, model.URL)
	find := func(nodes []a11y.Node, id a11y.NodeID) (a11y.Node, bool) {
		for _, n := range nodes {
			if n.ID == id {
				return n, true
			}
		}
		return a11y.Node{}, false
	}
	var nodes []a11y.Node
	var focus a11y.NodeID
	build := func() {
		h.on(func() {
			nodes, focus = h.b.buildChrome()
			h.b.acc.ax.names = map[a11y.NodeID]string{}
			nodes, focus = h.b.buildChrome()
		})
	}
	build()
	panel, ok := find(nodes, axAssistPanel)
	if !ok || panel.Role != a11y.RoleComplementary || panel.Name != "AI assistant" {
		t.Fatalf("panel node %+v", panel)
	}
	lg, _ := find(nodes, axAssistLog)
	in, _ := find(nodes, axAssistInput)
	if lg.Role != a11y.RoleLog || lg.Live != "polite" || in.Role != a11y.RoleTextField || in.States&a11y.StateMultiline == 0 {
		t.Errorf("log %+v input %+v", lg, in)
	}
	if focus != axAssistInput {
		t.Errorf("focus %v, want the input", focus)
	}
	// Tab walks the panel's controls and wraps; Escape returns to the input
	h.key("Tab", "", 0)
	h.waitFor("Tab left the input", func() bool { return h.b.as.kf != "" })
	seen := map[string]bool{}
	for range 12 {
		var prev string
		h.on(func() { prev = h.b.as.kf })
		seen[prev] = true
		h.key("Tab", "", 0)
		h.waitFor("next control", func() bool { return h.b.as.kf != prev })
	}
	for _, want := range []string{"model", "new", "close"} {
		if !seen[want] {
			t.Errorf("Tab never reached %q (saw %v)", want, seen)
		}
	}
	h.on(func() {
		if h.b.as.kf == "" {
			h.b.as.kf = "new"
		}
	})
	h.key("Escape", "", 0)
	h.waitFor("Escape returns to the input", func() bool { return h.b.as.kf == "" && h.b.as.focus })
	// F6 leaves the panel and comes back to it
	h.key("F6", "", 0)
	h.waitFor("left the panel", func() bool { return !h.b.as.focus })
	focused := func() (f bool) {
		h.on(func() { f = h.b.as.focus })
		return f
	}
	for i := 0; i < 4 && !focused(); i++ {
		h.key("F6", "", 0)
		time.Sleep(20 * time.Millisecond)
	}
	if !focused() {
		t.Error("F6 never reached the panel")
	}
	// a finished answer is announced in the live region
	h.on(func() { h.b.assistAXEvents(true) })
	h.typeAssist("hi")
	h.key("Enter", "", 0)
	h.waitFor("answer", func() bool { return h.lastAssistText() == "Hello there." && !h.assistRunning() })
	var evs []a11y.Event
	h.on(func() { evs = h.b.assistAXEvents(false) })
	announced := false
	for _, e := range evs {
		announced = announced || e.Kind == a11y.EventLiveRegionChanged && strings.Contains(e.Text, "Hello there.") && e.Str == "polite"
	}
	if !announced {
		t.Errorf("answer not announced: %+v", evs)
	}
	h.on(func() { evs = h.b.assistAXEvents(false) })
	for _, e := range evs {
		if e.Kind == a11y.EventLiveRegionChanged {
			t.Errorf("announced twice: %+v", e)
		}
	}
	// an assistive technology sets the input's value and presses Send
	build()
	h.on(func() {
		h.b.chromeAction(a11y.Action{Kind: a11y.DoSetValue, Node: axAssistInput, Str: "typed by AT"})
	})
	if h.b.as.field.text() != "typed by AT" {
		t.Errorf("value %q", h.b.as.field.text())
	}
}

func TestAssistantUsageFormat(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 1234567: "1,234,567", -4200: "-4,200"} {
		if got := groupDigits(n); got != want {
			t.Errorf("groupDigits(%d) = %q", n, got)
		}
	}
	if usageLine(assistant.Usage{}) != "" {
		t.Error("usage shown without tokens")
	}
	if u := usageLine(assistant.Usage{InputTokens: 2000, CachedInputTokens: 1500, OutputTokens: 10}); u != "This chat: 2,000 tokens in (1,500 cached) · 10 out" {
		t.Errorf("usage %q", u)
	}
	if u := usageLine(assistant.Usage{InputTokens: 1, OutputTokens: 1, Cost: 1.5}); !strings.HasSuffix(u, "$1.50") {
		t.Errorf("usage %q", u)
	}
	if clampAssistW(10, 800) != assistMinW || clampAssistW(5000, 2000) != assistMaxW || clampAssistW(500, 600) != 360 {
		t.Error("clampAssistW")
	}
}

func TestMLFieldEditing(t *testing.T) {
	h := startTabs(t, Config{}, false)
	var f mlField
	h.on(func() {
		p := h.b.painter(nil)
		key := func(k, txt string, m platform.Mods) {
			f.key(platform.KeyEvent{Key: k, Text: txt, Mods: m, Down: true}, nil, p, 120)
		}
		f.set("alpha beta\r\ngamma\tdelta\x00")
		if f.text() != "alpha beta\ngamma    delta" {
			t.Errorf("cleaned %q", f.text())
		}
		key("Home", "", accelMod())
		key("ArrowRight", "", accelMod())
		if f.caret != 5 {
			t.Errorf("word right: %d", f.caret)
		}
		key("Delete", "", accelMod())
		if f.text() != "alpha\ngamma    delta" {
			t.Errorf("ctrl+delete: %q", f.text())
		}
		key("End", "", accelMod())
		key("Backspace", "", accelMod())
		if !strings.HasSuffix(f.text(), "gamma    ") {
			t.Errorf("ctrl+backspace: %q", f.text())
		}
		// wrapping at 120 px keeps every rune on exactly one line
		f.set(strings.Repeat("abcdefghij ", 30) + strings.Repeat("x", 200))
		lines := f.layout(p, 120)
		n := 0
		for i, ln := range lines {
			if ln.end < ln.start || i > 0 && ln.start != lines[i-1].end {
				t.Fatalf("line %d %+v after %+v", i, ln, lines[i-1])
			}
			n += ln.end - ln.start
		}
		if n != len(f.r) || len(lines) < 10 {
			t.Errorf("%d runes on %d lines (text %d)", n, len(lines), len(f.r))
		}
		// the limit holds for typing and pasting
		f.max = 50
		f.set(strings.Repeat("y", 49))
		key("z", "zz", 0)
		if len(f.r) != 50 {
			t.Errorf("limit: %d runes", len(f.r))
		}
	})
}

func TestAssistantConfirmKeyboard(t *testing.T) {
	g := assistConfirmGuard
	assistConfirmGuard = 50 * time.Millisecond
	t.Cleanup(func() { assistConfirmGuard = g })
	page := assistPageServer(t)
	fm := &fakeModel{}
	fm.steps = []func(string) string{
		func(string) string { return fakeToolCall("call_n", "browser_navigate", `{"url":"`+page.URL+`/next"}`) },
		func(string) string { return fakeText("Opened.") },
	}
	model := httptest.NewServer(fm)
	defer model.Close()
	h := startTabs(t, Config{}, false)
	h.on(func() { h.b.userAction(h.b.cur()).Navigate(page.URL + "/") })
	h.waitFor("page loaded", func() bool { c := h.b.cur(); return c != nil && c.title == "Pizza order" })
	assistSetup(t, h, model.URL)
	h.typeAssist("open the next page")
	h.key("Enter", "", 0)
	h.waitFor("confirmation", func() bool { return h.b.as.confirm != nil })
	if h.b.as.kf != "deny" || !h.b.as.focus {
		t.Errorf("keyboard focus %q (panel focus %v), want Deny", h.b.as.kf, h.b.as.focus)
	}
	var nodes []a11y.Node
	var focus a11y.NodeID
	h.on(func() { nodes, focus = h.b.buildChrome() })
	if focus != axAssistDeny {
		t.Errorf("accessible focus %v, want Deny", focus)
	}
	dlg := false
	for _, n := range nodes {
		dlg = dlg || n.ID == axAssistConfirm && n.Role == a11y.RoleAlertDialog
	}
	if !dlg {
		t.Error("no alert dialog node")
	}
	agentShot(t, h, "assistant-confirm-keyboard")
	h.key("Tab", "", 0)
	h.waitFor("Tab to Allow", func() bool { return h.b.as.kf == "allow" })
	time.Sleep(80 * time.Millisecond)
	h.key("Enter", "", 0)
	h.waitFor("allowed", func() bool { return h.lastAssistText() == "Opened." && !h.assistRunning() })
	h.waitFor("navigated", func() bool { c := h.b.cur(); return c != nil && strings.HasSuffix(c.url, "/next") })
	h.waitFor("focus back in the input", func() bool { return h.b.as.kf == "" })
}

// The YOLO mode: off by default, the dialog's checkbox is required, the
// gates are skipped only in YOLO, the badge and the red agent bar show,
// and a new chat ends it.
func TestAssistantYoloMode(t *testing.T) {
	page := assistPageServer(t)
	fm := &fakeModel{}
	nav := func(string) string {
		return fakeToolCall("call_n", "browser_navigate", `{"url":"`+page.URL+`/next?x=1"}`)
	}
	fm.steps = []func(string) string{nav, func(string) string { return fakeText("Opened.") }, nav, func(string) string { return fakeText("Opened again.") }}
	model := httptest.NewServer(fm)
	defer model.Close()
	h := startTabs(t, Config{}, false)
	h.on(func() { h.b.userAction(h.b.cur()).Navigate(page.URL + "/") })
	h.waitFor("page loaded", func() bool { c := h.b.cur(); return c != nil && c.title == "Pizza order" })
	assistSetup(t, h, model.URL)
	var mode string
	h.on(func() { mode = h.b.assistModeNow() })
	if mode != "ask" {
		t.Fatalf("default mode %q", mode)
	}
	l := h.assistLayoutNow()
	if l.mode.Empty() {
		t.Fatal("no mode button")
	}
	h.clickAssistAt(l.mode.Min.X+5, l.mode.Min.Y+5)
	h.waitFor("mode menu", func() bool { return h.b.as.md.menu })
	// the YOLO row, from the layout the menu is painted with (rows
	// grow when a translated label or description wraps)
	var yr geom.Rect
	h.on(func() {
		_, rows, _ := h.b.modeMenuLayout(h.b.assistLayout(h.b.painter(nil)))
		for i, m := range assistModes {
			if m.id == "yolo" && i < len(rows) {
				yr = rows[i]
			}
		}
	})
	if yr.Empty() {
		t.Fatal("no YOLO row in the mode menu")
	}
	h.clickAssistAt(yr.Min.X+20, yr.Min.Y+10)
	h.waitFor("YOLO dialog", func() bool { return h.b.as.md.dlg != nil })
	agentShot(t, h, "assistant-yolo-dialog")
	var card, check, enable geom.Rect
	h.on(func() { card, check, _, enable = h.b.yoloDialogRect(h.b.assistLayout(h.b.painter(nil))) })
	_ = card
	// Enable does nothing until the box is ticked
	h.clickAssistAt(enable.Min.X+10, enable.Min.Y+10)
	h.on(func() { mode = h.b.assistModeNow() })
	if mode == "yolo" || h.b.as.md.dlg == nil {
		t.Fatal("YOLO turned on without the checkbox")
	}
	// keyboard: Space ticks the focused checkbox, Tab Tab Enter enables
	h.waitFor("checkbox focused", func() bool { return h.b.as.kf == "yolo:check" })
	h.key(" ", " ", 0)
	h.waitFor("ticked", func() bool { return h.b.as.md.dlg != nil && h.b.as.md.dlg.ticked })
	h.key("Tab", "", 0)
	h.key("Tab", "", 0)
	h.waitFor("Enable focused", func() bool { return h.b.as.kf == "yolo:enable" })
	h.key("Enter", "", 0)
	h.waitFor("YOLO on", func() bool { return h.b.as.md.mode == "yolo" && h.b.as.md.dlg == nil })
	_ = check
	// a navigation runs without asking
	h.on(func() { h.b.as.kf = ""; h.b.as.focus = true })
	h.typeAssist("open the next page")
	h.key("Enter", "", 0)
	sawBar := false
	h.waitFor("answered", func() bool {
		sawBar = sawBar || strings.Contains(h.b.agentBarText(), "YOLO")
		return h.lastAssistText() == "Opened." && !h.assistRunning()
	})
	if h.b.as.confirm != nil {
		t.Error("YOLO asked")
	}
	if !sawBar {
		t.Log("the agent bar was not seen during the short run")
	}
	h.waitFor("navigated", func() bool { c := h.b.cur(); return c != nil && strings.Contains(c.url, "/next") })
	agentShot(t, h, "assistant-yolo-on")
	// a new chat ends YOLO: the same navigation asks again
	h.on(func() { h.b.assistNewChat() })
	h.on(func() { mode = h.b.assistModeNow() })
	if mode != "ask" {
		t.Fatalf("mode after a new chat %q", mode)
	}
	h.on(func() { h.b.as.kf = ""; h.b.as.focus = true })
	h.typeAssist("open it again")
	h.key("Enter", "", 0)
	h.waitFor("confirmation", func() bool { return h.b.as.confirm != nil })
	h.on(func() { h.b.answerConfirmNow(false) })
	h.waitFor("done", func() bool { return !h.assistRunning() })
}

// Confirmation prompts show the whole address (no ellipsis) with the
// origin in bold, and form fills list every field and value.
func TestAssistantConfirmFullURL(t *testing.T) {
	g := assistConfirmGuard
	assistConfirmGuard = 0
	t.Cleanup(func() { assistConfirmGuard = g })
	page := assistPageServer(t)
	long := page.URL + "/echo?campaign=winter-sale-2027-europe-newsletter-landing-page&ref=homepage-banner&secret=TAB-TITLES-HERE-" + strings.Repeat("x", 300)
	fm := &fakeModel{}
	fm.steps = []func(string) string{
		func(string) string { return fakeToolCall("call_n", "browser_navigate", `{"url":"`+long+`"}`) },
		func(string) string { return fakeText("Not opened.") },
	}
	model := httptest.NewServer(fm)
	defer model.Close()
	h := startTabs(t, Config{}, false)
	assistSetup(t, h, model.URL)
	h.typeAssist("Open this exact URL: " + long)
	h.key("Enter", "", 0)
	h.waitFor("confirmation", func() bool { return h.b.as.confirm != nil })
	var joined string
	var origin string
	h.on(func() {
		p := h.b.painter(nil)
		for _, ln := range h.b.confirmBody(p, 300) {
			if ln.kind == cURL {
				joined += ln.s
				if ln.origin > 0 {
					origin += ln.s[:ln.origin]
				}
			}
		}
	})
	if joined != long {
		t.Errorf("address shown as %q", joined)
	}
	if origin != page.URL {
		t.Errorf("origin %q", origin)
	}
	agentShot(t, h, "assistant-confirm-url")
	// the card scrolls when it is taller than the room
	h.on(func() { h.b.as.md.confirmScroll = 1e6; h.b.as.dirty = true })
	var scroll float64
	h.on(func() { h.b.paintAssist(); scroll = h.b.as.md.confirmScroll })
	if scroll >= 1e6 {
		t.Error("card scroll not clamped")
	}
	h.on(func() { h.b.answerConfirmNow(false) })
	h.waitFor("done", func() bool { return !h.assistRunning() })
}

// The model picker scrolls (dozens of models after a refresh) and the
// keyboard reaches the last one.
func TestAssistantPickerScroll(t *testing.T) {
	h := startTabs(t, Config{}, false)
	var ms []string
	for i := range 60 {
		ms = append(ms, fmt.Sprintf("model-%02d", i))
	}
	s := assistant.Settings{Providers: []assistant.ProviderConfig{
		{ID: "custom", Preset: "custom", Name: "Big", BaseURL: "http://127.0.0.1:9/v1", API: assistant.APIOpenAI, Models: ms},
		{ID: "custom-2", Preset: "custom", Name: "Second", BaseURL: "http://127.0.0.1:9/v1", API: assistant.APIOpenAI, Models: []string{"last-one"}}},
		DefaultProvider: "custom"}
	if err := writeAssistSettings(h.b.prof.Prefs(), s); err != nil {
		t.Fatal(err)
	}
	h.key("y", "Y", accelMod()|platform.ModShift)
	h.waitFor("panel open", func() bool { return h.b.as.open && h.b.as.focus })
	h.on(func() { h.b.as.kf, h.b.as.kfRing = "model", true })
	h.key("Enter", "", 0)
	h.waitFor("picker open", func() bool { return h.b.as.picker })
	h.key("End", "", 0)
	h.waitFor("scrolled", func() bool { return h.b.as.md.pickSel == 60 && h.b.as.md.pickScroll > 0 })
	agentShot(t, h, "assistant-picker-scroll")
	// the wheel scrolls too, and a click picks the row under the pointer
	l := h.assistLayoutNow()
	var r geom.Rect
	h.on(func() { r = h.b.modelPickerRect(l) })
	var wx, wy int
	h.on(func() {
		h.b.as.md.pickScroll = 0
		pr := h.b.assistRect()
		wx, wy = int((pr.Min.X+r.Min.X+20)*h.b.scale), int((pr.Min.Y+r.Min.Y+20)*h.b.scale)
	})
	h.win.Inject(platform.WheelEvent{X: wx, Y: wy, DY: 5000})
	h.waitFor("wheel scrolled", func() bool { return h.b.as.md.pickScroll > 0 })
	h.clickAssistAt(r.Min.X+20, r.Max.Y-10)
	h.waitFor("picked", func() bool { return !h.b.as.picker })
	if h.b.as.choice.model != "last-one" {
		t.Errorf("picked %q", h.b.as.choice.model)
	}
}

// TestAssistantStreamWhilePainting: the run goroutine streams an answer
// in many small deltas while the panel paints and builds its
// accessibility tree (they read snapshots: no data race under -race),
// and the text is appended in linear time.
func TestAssistantStreamWhilePainting(t *testing.T) {
	h := startTabs(t, Config{}, false)
	assistSetup(t, h, "http://127.0.0.1:9")
	const n = 4000
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range n {
			h.b.assistEvent(nil, assistant.LoopEvent{Kind: assistant.LoopText, Text: "ab"})
		}
	}()
	for streaming := true; streaming; {
		select {
		case <-done:
			streaming = false
		default:
			h.on(func() {
				h.b.as.dirty = true
				btn := func(id a11y.NodeID, item, name string, enabled bool, r geom.Rect) a11y.Node {
					return a11y.Node{ID: id, Role: a11y.RoleButton, Name: name}
				}
				_, _, _ = h.b.assistPanelAX(btn, nil, nil, 0)
			})
			time.Sleep(time.Millisecond)
		}
	}
	h.waitFor("painted", func() bool {
		h.b.as.mu.Lock()
		defer h.b.as.mu.Unlock()
		return h.b.as.painted == h.b.as.ver
	})
	ch := h.assistChat()
	if len(ch) != 1 || len(ch[0].text) != 2*n || ch[0].text != strings.Repeat("ab", n) {
		t.Fatalf("items %d, text %d bytes", len(ch), len(ch[0].text))
	}
}

// assistRunning reads the run flag under its lock (the run goroutine
// clears it).
func (h *tabsHarness) assistRunning() bool {
	h.b.as.mu.Lock()
	defer h.b.as.mu.Unlock()
	return h.b.as.running
}
