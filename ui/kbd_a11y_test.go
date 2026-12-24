package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/download"
	"browser/engine"
	"browser/platform"
	"browser/profile"
)

func TestPermBubbleF6KeyboardReachable(t *testing.T) {
	h := startBrowse(t, Config{Home: "about:blank"})
	var rec decisionRec
	h.call(func() { h.b.permGotRequest(h.b.cur(), camMicRequest(nil), rec.decide) })
	if h.permBubble() == nil {
		t.Fatal("permission bubble not shown")
	}
	h.agePerm()

	// Cycle panes with F6 until the permission bubble receives keyboard focus.
	reached := false
	for range 6 {
		h.key("F6", "", 0)
		h.call(func() {
			if h.b.perm.bubble != nil && h.b.perm.bubble.focused {
				reached = true
			}
		})
		if reached {
			break
		}
	}
	if !reached {
		t.Fatal("permission bubble was not reachable via F6")
	}

	// Pressing F6 again must leave the bubble (no keyboard trap).
	h.key("F6", "", 0)
	var stillFocused bool
	h.call(func() { stillFocused = h.b.perm.bubble != nil && h.b.perm.bubble.focused })
	if stillFocused {
		t.Fatal("F6 trapped inside permission bubble")
	}

	// Shift+F6 returns to the bubble; Enter presses the default (Block), never Allow.
	h.key("F6", "", platform.ModShift)
	h.call(func() { stillFocused = h.b.perm.bubble != nil && h.b.perm.bubble.focused })
	if !stillFocused {
		t.Fatal("Shift+F6 did not return focus to permission bubble")
	}
	h.key("Enter", "", 0)
	d := rec.get()
	if len(d) != 1 || d[0].Allow || d[0].Dismissed || !d[0].Remember {
		t.Fatalf("Enter on F6-focused permission bubble: %+v, want Block", d)
	}
}

func TestDownloadsBubbleKeyboardNav(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>DL</title><a href="/">link</a>`))
	}))
	defer srv.Close()
	prof := profile.OpenInMemory()
	win := newFancy(1000, 640, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Quiet: true})
	defer quitUI(t, win, done)
	waitUntil(t, "page loaded", func() bool { return strings.HasPrefix(win.Title(), "DL") })

	// Open the bubble with an automatic-download prompt (Block / Allow).
	answer := make(chan bool, 1)
	onUI(t, b, func() { b.addDownloadPrompt("https://files.example", func(ok bool) { answer <- ok }) })
	waitUntil(t, "bubble open", func() bool { _, open := dlItems(t, b); return open })

	// Initial keyboard focus lands on Block (the safe default). Tab moves to Allow;
	// Shift+Tab returns to Block; Enter activates Block (false) without any mouse click.
	pressKey(win, "Tab", 0)
	pressKey(win, "Tab", platform.ModShift)
	pressKey(win, "Enter", 0)
	select {
	case ok := <-answer:
		if ok {
			t.Fatal("expected Block (false), got Allow")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("keyboard Tab+Shift+Tab+Enter did not activate downloads bubble prompt")
	}

	// Auto-opened bubble with a warning download should be reachable via F6.
	onUI(t, b, func() {
		b.dl.items = []download.Item{{ID: 99, Name: "danger.sh", State: download.StateWarning, Warning: download.WarnDangerous}}
		b.openDownloadsBubble(true)
	})
	waitUntil(t, "auto bubble open", func() bool { _, open := dlItems(t, b); return open })
	// Cycle F6 into the downloads bubble and press Tab + Enter to reach "Show all downloads" or close.
	for range 6 {
		pressKey(win, "F6", 0)
		var open bool
		onUI(t, b, func() { open = b.dl.open })
		if !open {
			break
		}
		// Pressing Escape closes it; test reaching "all" via Tab from F6 focus.
	}
	pressKey(win, "Escape", 0)
	waitUntil(t, "bubble closed", func() bool { _, open := dlItems(t, b); return !open })
}

func TestDialogKeyboardTabAndCheckbox(t *testing.T) {
	srv := kbdPagesServer(t)
	h := newKbdHarness(t, srv.URL+"/one")
	h.waitFor("first page", func(b *Browser) bool { return b.cur() != nil && b.cur().title == "Page one" && !b.cur().loading })

	// F7 opens "Turn on caret browsing?" with "Don't ask again" checkbox, Cancel, Turn on.
	h.key("F7", 0)
	h.waitFor("caret dialog", func(b *Browser) bool { return b.cur().dialog != nil })

	// Tab from default button ("ok") -> "check", Space toggles suppress.
	h.key("Tab", 0)
	h.waitFor("checkbox focused", func(b *Browser) bool {
		return b.cur().dialog != nil && b.cur().dialog.curFocus() == "check"
	})
	h.key(" ", 0)
	h.waitFor("checkbox toggled", func(b *Browser) bool {
		return b.cur().dialog != nil && b.cur().dialog.suppress
	})
	// Tab again to Cancel and press Enter: dialog closes and caret browsing stays off.
	h.key("Tab", 0)
	h.waitFor("cancel focused", func(b *Browser) bool {
		return b.cur().dialog != nil && b.cur().dialog.curFocus() == "cancel"
	})
	h.key("Enter", 0)
	h.waitFor("caret dialog closed", func(b *Browser) bool { return b.cur().dialog == nil })
	var caretOn bool
	h.onUI(func(b *Browser) { caretOn = b.a11yp.caret })
	if caretOn {
		t.Fatal("Enter on Cancel turned on caret browsing")
	}

	// Confirm / beforeunload dialog: Tab to Cancel and Enter must return OK=false.
	reply := make(chan engine.DialogResult, 1)
	h.onUI(func(b *Browser) {
		d := &dialogState{
			req:   engine.DialogRequest{Kind: "beforeunload"},
			reply: reply,
		}
		unloadDialog(d)
		b.showDialog(b.cur(), d)
	})
	h.waitFor("beforeunload dialog", func(b *Browser) bool { return b.cur().dialog != nil })
	h.key("Tab", 0) // ok -> cancel
	h.key("Enter", 0)
	select {
	case r := <-reply:
		if r.OK {
			t.Fatal("Tab + Enter on Leave site? dialog accepted instead of cancelling")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("beforeunload dialog did not answer")
	}
}

func TestFindBarF6TabAndStaleFocus(t *testing.T) {
	srv := kbdPagesServer(t)
	h := newKbdHarness(t, srv.URL+"/one")
	h.waitFor("first page", func(b *Browser) bool { return b.cur() != nil && b.cur().title == "Page one" && !b.cur().loading })

	// Focus toolbar button, then open Find bar: stale toolbar focus ring must clear.
	h.key("T", platform.ModAlt|platform.ModShift)
	if f := h.expect("reload"); f != "reload" {
		t.Fatalf("focus %q, want reload", f)
	}
	h.key("f", accelMod())
	h.waitFor("find bar open", func(b *Browser) bool { return b.findShown() && b.fx.findFocus })
	var stale string
	h.onUI(func(b *Browser) { stale = b.acc.kfocus })
	if stale != "" {
		t.Fatalf("stale toolbar focus %q remained after opening find bar", stale)
	}

	// F6 must leave the find bar (no trap).
	h.key("F6", 0)
	h.waitFor("F6 left find bar", func(b *Browser) bool { return !b.fx.findFocus && b.addrFocus })

	// Re-focus find bar, Tab to Close button (no query -> field -> close), Enter closes it.
	h.key("f", accelMod())
	h.waitFor("find bar refocused", func(b *Browser) bool { return b.findShown() && b.fx.findFocus })
	h.key("Tab", 0)
	h.key("Enter", 0)
	h.waitFor("find bar closed via Tab+Enter", func(b *Browser) bool { return !b.findShown() })
}

func TestBookmarkEditorKeyboardTabAndRemove(t *testing.T) {
	srv := kbdPagesServer(t)
	h := newKbdHarness(t, srv.URL+"/one")
	h.waitFor("first page", func(b *Browser) bool { return b.cur() != nil && b.cur().title == "Page one" && !b.cur().loading })

	// Focus toolbar, then Ctrl+D opens Bookmark Added bubble and clears toolbar focus.
	h.key("T", platform.ModAlt|platform.ModShift)
	h.expect("reload")
	h.key("d", accelMod())
	h.waitFor("bookmark editor open", func(b *Browser) bool { return b.fx.edit != nil })
	var stale string
	h.onUI(func(b *Browser) { stale = b.acc.kfocus })
	if stale != "" {
		t.Fatalf("stale toolbar focus %q remained after opening bookmark editor", stale)
	}

	// Tab: Name -> Folder -> Remove, then Enter removes the bookmark.
	h.key("Tab", 0)
	h.key("Tab", 0)
	h.key("Enter", 0)
	h.waitFor("bookmark editor closed", func(b *Browser) bool { return b.fx.edit == nil })
	var stillBookmarked bool
	h.onUI(func(b *Browser) { stillBookmarked = b.isBookmarked(b.cur()) })
	if stillBookmarked {
		t.Fatal("Tab -> Remove + Enter did not remove the bookmark")
	}
}

func TestOverlayInfobarHiddenDuringPrintPreview(t *testing.T) {
	srv := kbdPagesServer(t)
	h := newKbdHarness(t, srv.URL+"/one")
	h.waitFor("first page", func(b *Browser) bool { return b.cur() != nil && b.cur().title == "Page one" && !b.cur().loading })

	h.onUI(func(b *Browser) {
		b.siteBarAdd(b.cur(), gpuBarReq{kind: barSpellDL, site: barNoteKey(b.cur().url), msg: []string{"Downloading dictionary"}})
	})
	var shown bool
	h.onUI(func(b *Browser) { _, shown = b.gpuBarRect() })
	if !shown {
		t.Fatal("spell download infobar not shown before print preview")
	}
	h.onUI(func(b *Browser) { b.openPrint(b.cur(), false) })
	h.waitFor("print preview open", func(b *Browser) bool { return b.cur().print != nil })
	h.onUI(func(b *Browser) { _, shown = b.gpuBarRect() })
	if shown {
		t.Fatal("overlay infobar still shown over print preview")
	}
}
