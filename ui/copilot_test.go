package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/platform"
	"browser/profile"
)

func sendCopilotKey(h *tabsHarness, key, code string, extraMods platform.Mods) {
	mods := platform.ModShift | platform.ModMeta | extraMods
	h.win.Inject(platform.KeyEvent{Key: key, Code: code, Mods: mods, Down: true})
	h.win.Inject(platform.KeyEvent{Key: key, Code: code, Mods: mods, Down: false})
}

func TestCopilotKeyOpensAssistantSetup(t *testing.T) {
	prof, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { prof.Close() })
	h := startTabs(t, Config{Profile: prof}, false)
	h.waitFor("tab", func() bool { return len(h.b.tabs) == 1 })

	// Default with no model provider configured: opens the panel's setup state.
	sendCopilotKey(h, "F23", "F23", 0)
	h.waitFor("assistant setup open", func() bool {
		if h.b.as == nil || !h.b.as.open || !h.b.as.focus {
			return false
		}
		ok, _, inSettings := h.b.assistStatus()
		return !ok && inSettings
	})

	// Auto-repeat while held does not close or flicker the panel.
	h.win.Inject(platform.KeyEvent{Key: "F23", Code: "F23", Mods: platform.ModShift | platform.ModMeta, Down: true, Repeat: true})
	h.on(func() {
		if !h.b.as.open {
			t.Fatal("auto-repeat toggled assistant panel closed")
		}
	})

	// Pressing again closes it, even when Key is "Unidentified" and Code is
	// "F23" (Linux xkeyboard-config inet maps <FK23> to XF86TouchpadOff) and
	// with NumLock active.
	sendCopilotKey(h, "Unidentified", "F23", platform.ModNumLock)
	h.waitFor("assistant closed", func() bool { return !h.b.as.open })

	// Opens again via Code=="F23" alone (Linux inet keymap) with CapsLock on.
	sendCopilotKey(h, "Unidentified", "F23", platform.ModCapsLock)
	h.waitFor("assistant reopened via Code=F23", func() bool { return h.b.as.open && h.b.as.focus })

	// Pressing while a button inside the panel has keyboard focus still closes it.
	h.on(func() { h.b.as.kf = "settings" })
	sendCopilotKey(h, "F23", "F23", 0)
	h.waitFor("assistant closed from button focus", func() bool { return !h.b.as.open })
}

func TestCopilotKeyWrongModifiersIgnored(t *testing.T) {
	prof, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { prof.Close() })
	h := startTabs(t, Config{Profile: prof}, false)
	h.waitFor("tab", func() bool { return len(h.b.tabs) == 1 })

	for _, mods := range []platform.Mods{
		0,
		platform.ModShift,
		platform.ModMeta,
		platform.ModCtrl | platform.ModShift | platform.ModMeta,
		platform.ModAlt | platform.ModShift | platform.ModMeta,
		platform.ModAltGraph | platform.ModShift | platform.ModMeta,
	} {
		h.win.Inject(platform.KeyEvent{Key: "F23", Code: "F23", Mods: mods, Down: true})
		h.win.Inject(platform.KeyEvent{Key: "F23", Code: "F23", Mods: mods, Down: false})
	}
	h.on(func() {
		if h.b.as.open {
			t.Fatal("wrong modifier combination opened assistant panel")
		}
	})
}

func TestCopilotKeyNotSeenOrPreventedByPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><title>ready</title><script>
			var seen = [];
			window.addEventListener('keydown', function(e) {
				seen.push('down:' + e.key + ':' + e.code);
				e.preventDefault();
				document.title = seen.join(',');
			}, true);
			window.addEventListener('keyup', function(e) {
				seen.push('up:' + e.key + ':' + e.code);
				document.title = seen.join(',');
			}, true);
		</script><p>hello</p>`))
	}))
	defer srv.Close()

	prof, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { prof.Close() })
	h := startTabs(t, Config{Profile: prof, Home: srv.URL}, false)
	h.waitFor("page ready", func() bool { return len(h.b.tabs) == 1 && h.b.tabs[0].title == "ready" })

	// Focus the page (blur address bar if focused).
	h.on(func() { h.b.blurAddress() })

	// Press Copilot key: opens assistant despite page preventDefault, and
	// page sees neither keydown nor keyup for F23.
	sendCopilotKey(h, "F23", "F23", 0)
	h.waitFor("assistant opened over page", func() bool { return h.b.as.open && h.b.as.focus })
	sendCopilotKey(h, "F23", "F23", 0)
	h.waitFor("assistant closed over page", func() bool { return !h.b.as.open })

	// Send a normal key so we know page JS events are processed.
	h.win.Inject(platform.KeyEvent{Key: "x", Code: "KeyX", Text: "x", Down: true})
	h.win.Inject(platform.KeyEvent{Key: "x", Code: "KeyX", Down: false})
	h.waitFor("page received normal key", func() bool { return strings.Contains(h.b.tabs[0].title, "down:x:KeyX") })

	var title string
	h.on(func() { title = h.b.tabs[0].title })
	if strings.Contains(title, "F23") {
		t.Fatalf("web page saw bound Copilot key: title=%q", title)
	}
}

func TestCopilotKeyCustomActionsAndSettings(t *testing.T) {
	prof, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { prof.Close() })
	h := startTabs(t, Config{Profile: prof}, true)
	h.waitFor("tab", func() bool { return len(h.b.tabs) == 1 })

	setAction := func(act string) {
		t.Helper()
		if err := prof.Prefs().Update(func(p *profile.Prefs) { p.CopilotKey = act }); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Focus the address bar.
	setAction(copilotActionAddress)
	h.on(func() { h.b.blurAddress() })
	sendCopilotKey(h, "F23", "F23", 0)
	h.waitFor("address bar focused", func() bool { return h.b.addrFocus })

	// 2. New tab.
	setAction(copilotActionNewTab)
	sendCopilotKey(h, "F23", "F23", 0)
	h.waitFor("second tab opened", func() bool { return len(h.b.tabs) == 2 })

	// 3. Find in page (also verify Copilot key works while find bar has focus).
	setAction(copilotActionFind)
	h.on(func() { h.b.blurAddress() })
	sendCopilotKey(h, "F23", "F23", 0)
	h.waitFor("find bar opened", func() bool { return h.b.findShown() && h.b.fx.findFocus })

	// Switch to assistant while find bar has focus: Copilot key still works!
	setAction(copilotActionAssistant)
	sendCopilotKey(h, "F23", "F23", 0)
	h.waitFor("assistant opened from find bar", func() bool { return h.b.as.open && h.b.as.focus })

	// Switch to tab search while assistant panel has focus: moves focus cleanly.
	setAction(copilotActionTabSearch)
	sendCopilotKey(h, "F23", "F23", 0)
	h.waitFor("tab search opened", func() bool { return h.b.tx.search != nil && !h.b.as.focus })
	sendCopilotKey(h, "F23", "F23", 0)
	h.waitFor("tab search closed", func() bool { return h.b.tx.search == nil })
	h.on(func() { h.b.setAssistOpen(false) })

	// 4. New private window.
	setAction(copilotActionPrivateWindow)
	sendCopilotKey(h, "F23", "F23", 0)
	h.waitFor("private window opened", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.wins) >= 1
	})

	// 5. Do nothing.
	setAction(copilotActionNone)
	h.on(func() { h.b.blurAddress() })
	beforeTabs := 0
	h.on(func() { beforeTabs = len(h.b.tabs) })
	sendCopilotKey(h, "F23", "F23", 0)
	time.Sleep(100 * time.Millisecond)
	h.on(func() {
		if h.b.as.open || h.b.addrFocus || len(h.b.tabs) != beforeTabs {
			t.Fatalf("Do nothing triggered an action: open=%v addr=%v tabs=%d", h.b.as.open, h.b.addrFocus, len(h.b.tabs))
		}
	})

	// 6. Unknown stored ID falls back to default (AI assistant).
	setAction("future-unknown-command")
	sendCopilotKey(h, "F23", "F23", 0)
	h.waitFor("unknown action falls back to assistant", func() bool { return h.b.as.open })
	h.on(func() { h.b.setAssistOpen(false) })

	// 7. about:settings AI assistant section renders and updates CopilotKey.
	// Ensure assistApp is registered for prof.
	h.on(func() { _ = h.b.assistApp() })
	ctx := &engine.SettingsContext{Profile: prof, Prefs: prof.Prefs()}
	html := string(renderAssistSettings(ctx))
	if !strings.Contains(html, `name="op" value="copilot"`) || !strings.Contains(html, `value="private-window"`) || !strings.Contains(html, `value="none"`) {
		t.Fatalf("settings HTML missing Copilot key selector:\n%s", html)
	}
	if msg := assistSettingsAction(ctx, url.Values{"op": {"copilot"}, "action": {"find"}}); msg != "" {
		t.Fatalf("assistSettingsAction(find) = %q", msg)
	}
	if got := prof.Prefs().Get().CopilotKey; got != copilotActionFind {
		t.Fatalf("CopilotKey after settings = %q, want %q", got, copilotActionFind)
	}
	// Choosing default stores empty string.
	if msg := assistSettingsAction(ctx, url.Values{"op": {"copilot"}, "action": {"assistant"}}); msg != "" {
		t.Fatalf("assistSettingsAction(assistant) = %q", msg)
	}
	if got := prof.Prefs().Get().CopilotKey; got != "" {
		t.Fatalf("CopilotKey after default = %q, want empty", got)
	}
	// Unknown action in form submission is ignored.
	_ = assistSettingsAction(ctx, url.Values{"op": {"copilot"}, "action": {"bogus"}})
	if got := prof.Prefs().Get().CopilotKey; got != "" {
		t.Fatalf("CopilotKey after bogus = %q, want empty", got)
	}
}
