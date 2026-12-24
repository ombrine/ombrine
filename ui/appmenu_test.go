package ui

import (
	"testing"
	"time"

	"browser/platform"
)

// TestMenuCommandAbout: the macOS menu bar's "About" (a CommandEvent)
// opens about:version.
func TestMenuCommandAbout(t *testing.T) {
	h := newKbdHarness(t, "about:blank")
	h.win.Inject(platform.CommandEvent{Name: platform.CommandAbout})
	deadline := time.Now().Add(10 * time.Second)
	for {
		url := ""
		h.onUI(func(b *Browser) {
			if x := b.cur(); x != nil {
				url = x.url
			}
		})
		if url == "about:version" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("current tab %q, want about:version", url)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The address bar and history shortcuts follow the platform: Ctrl+L,
// Alt+D and Ctrl+H elsewhere; ⌘L on macOS, where ⌥D types a character
// and ⌘H is the system's Hide (History is ⌘Y there, macShortcut).
func TestPlatformShortcutKeys(t *testing.T) {
	key := func(k string, m platform.Mods) platform.KeyEvent {
		return platform.KeyEvent{Key: k, Mods: m, Down: true}
	}
	for _, c := range []struct {
		goos          string
		e             platform.KeyEvent
		addr, history bool
	}{
		{"linux", key("l", platform.ModCtrl), true, false},
		{"linux", key("d", platform.ModAlt), true, false},
		{"linux", key("h", platform.ModCtrl), false, true},
		{"linux", key("H", platform.ModCtrl|platform.ModShift), false, false},
		{"linux", key("F6", 0), false, false},
		{"windows", key("d", platform.ModAlt), true, false},
		{"darwin", key("l", platform.ModMeta), true, false},
		{"darwin", key("d", platform.ModAlt), false, false},
		{"darwin", key("h", platform.ModMeta), false, false},
		{"darwin", key("h", platform.ModCtrl), false, false},
	} {
		if got := addressKey(c.goos, c.e); got != c.addr {
			t.Errorf("%s %q %v: address %v, want %v", c.goos, c.e.Key, c.e.Mods, got, c.addr)
		}
		if got := historyKey(c.goos, c.e); got != c.history {
			t.Errorf("%s %q %v: history %v, want %v", c.goos, c.e.Key, c.e.Mods, got, c.history)
		}
	}
}
