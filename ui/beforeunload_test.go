package ui

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"browser/engine"
	"browser/platform"
	"browser/platform/headless"
)

// TestBeforeUnloadCloseTab: Ctrl+W on a page with a beforeunload handler
// and sticky activation shows the browser's "Leave site?" prompt; Stay
// keeps the tab, Leave closes it. A page without activation closes at
// once.
func TestBeforeUnloadCloseTab(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Draft</title><body><textarea autofocus>unsaved</textarea>
<script>addEventListener("beforeunload", function(e){ e.preventDefault(); e.returnValue = "page text is never shown" })</script>`))
	}))
	t.Cleanup(srv.Close)
	h := &kbdHarness{t: t, win: headless.New(900, 600), done: make(chan error, 1)}
	got := make(chan *Browser, 1)
	go func() {
		h.done <- run(Config{Window: h.win, Home: srv.URL + "/a", Width: 900, Height: 530, Quiet: true, Scripting: true}, func(b *Browser) { got <- b })
	}()
	select {
	case h.b = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("browser did not start")
	}
	t.Cleanup(h.close)
	h.waitFor("page", func(b *Browser) bool { return b.cur() != nil && b.cur().title == "Draft" && !b.cur().loading })
	var draft *tab
	h.onUI(func(b *Browser) {
		draft = b.cur()
		b.newTab(srv.URL + "/b") // a second tab keeps the window open
		b.switchTab(0)
		b.setChromeFocus("")
	})
	// no user activation yet: no prompt
	h.onUI(func(b *Browser) { b.newTab(srv.URL + "/c") })
	h.waitFor("third tab", func(b *Browser) bool { return b.cur().title == "Draft" && !b.cur().loading })
	var third *tab
	h.onUI(func(b *Browser) { third = b.cur() })
	h.key("w", accelMod())
	h.waitFor("unactivated tab closed", func(b *Browser) bool { return b.tabIndex(third) < 0 })

	h.onUI(func(b *Browser) { b.switchTab(b.tabIndex(draft)); b.setChromeFocus("") })
	h.key("x", 0) // typing gives the page sticky activation
	time.Sleep(200 * time.Millisecond)
	h.key("w", accelMod())
	isPrompt := func(b *Browser) bool {
		return draft.dialog != nil && draft.dialog.req.Kind == "beforeunload"
	}
	h.waitFor("Leave site? prompt", isPrompt)
	h.onUI(func(b *Browser) {
		d := draft.dialog
		if d.title != "Leave site?" || d.okText != "Leave" || d.req.Message != unloadMessage || d.req.OfferSuppress {
			t.Errorf("prompt = %q %q %q suppress=%v", d.title, d.okText, d.req.Message, d.req.OfferSuppress)
		}
	})
	h.shot("beforeunload-prompt.png")
	h.key("Escape", 0) // Stay
	h.waitFor("prompt gone", func(b *Browser) bool { return draft.dialog == nil && draft.unload == nil })
	h.onUI(func(b *Browser) {
		if b.tabIndex(draft) < 0 {
			t.Fatal("Stay closed the tab")
		}
	})
	h.key("w", accelMod())
	h.waitFor("second prompt", isPrompt)
	h.key("Enter", 0) // Leave
	h.waitFor("tab closed", func(b *Browser) bool { return b.tabIndex(draft) < 0 })
}

// TestClipboardReadPromptBubble: navigator.clipboard.readText() after a
// key press shows the permission bubble with the clipboard row; Allow
// resolves the read.
func TestClipboardReadPromptBubble(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Paste</title><button autofocus onclick="navigator.clipboard.readText().then(function(s){document.title='got:'+s},function(e){document.title=e.name})">Paste</button>`))
	}))
	t.Cleanup(srv.Close)
	h := &kbdHarness{t: t, win: headless.New(900, 600), done: make(chan error, 1)}
	got := make(chan *Browser, 1)
	go func() {
		h.done <- run(Config{Window: h.win, Home: srv.URL + "/p", Width: 900, Height: 530, Quiet: true, Scripting: true}, func(b *Browser) { got <- b })
	}()
	select {
	case h.b = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("browser did not start")
	}
	t.Cleanup(h.close)
	h.waitFor("page", func(b *Browser) bool { return b.cur() != nil && b.cur().title == "Paste" && !b.cur().loading })
	var clip platform.Clipboard
	h.onUI(func(b *Browser) { clip = b.clip; b.setChromeFocus("") })
	if clip == nil {
		t.Skip("no clipboard on the headless window")
	}
	clip.WriteClipboard("hello")
	h.key("Enter", 0) // activates the focused button
	var bb *permBubble
	h.waitFor("bubble", func(b *Browser) bool { bb = b.perm.bubble; return bb != nil })
	h.onUI(func(b *Browser) {
		if !bb.pp.req.ClipboardRead || permOnceLabel(bb.pp.req) != "Allow" {
			t.Errorf("bubble request %+v", bb.pp.req)
		}
	})
	h.shot("clipboard-read-prompt.png")
	h.onUI(func(b *Browser) { b.permDecide(bb, engine.PermissionDecision{Allow: true}) })
	h.waitFor("read resolved", func(b *Browser) bool { return b.cur().title == "got:hello" })
}
