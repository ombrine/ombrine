package ui

import (
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/engine"
	"browser/profile"
)

// The Performance section of about:settings holds the "Back/forward
// cache" row (engine/settings_bfcache.go) in its form: choosing Smaller
// or Off saves the choice and leaves the Memory Saver settings alone,
// and a Memory Saver change keeps the choice.
func TestPerformanceSettingsBFCache(t *testing.T) {
	prof := profile.OpenInMemory()
	defer prof.Close()
	ps := prof.Prefs()
	h := startTabs(t, Config{Profile: prof}, false)
	h.on(func() { h.b.openSettings("about:settings") })
	h.waitFor("settings", func() bool {
		c := h.b.cur()
		return c != nil && strings.HasPrefix(c.url, "about:settings") && !c.loading
	})
	// choose picks option opt of the select named name in the Performance
	// form, as a user would (the page ignores input that comes right
	// after it was shown or updated: wait that out first)
	choose := func(name string, opt int) {
		t.Helper()
		time.Sleep(700 * time.Millisecond)
		ok, labels := false, ""
		h.on(func() {
			h.b.cur().page.Do(t.Context(), func(d *engine.Doc) {
				d.Document().Walk(func(n *dom.Node) bool {
					if !n.IsHTMLElement("select") || n.GetAttr("name") != name {
						return true
					}
					perf := false
					if f := n.FormOwner(); f != nil {
						for _, el := range f.FormElements() {
							perf = perf || el.GetAttr("name") == "section" && el.GetAttr("value") == "performance"
						}
					}
					if perf {
						for _, o := range n.Options() {
							labels += strings.TrimSpace(o.TextContent()) + "|"
						}
						ok = d.TextSelectOption(n, opt)
					}
					return true
				})
			})
		})
		if !ok {
			t.Fatalf("no select %q in the Performance form (options %q)", name, labels)
		}
		if name == "bfcache" && labels != "Automatic|Smaller|Off|" {
			t.Errorf("back/forward cache options %q", labels)
		}
	}
	// chooseSaved chooses until saved holds: the page drops a choice
	// that comes within its input delay of being shown or updated (the
	// delay runs from when the page was presented, which a loaded machine
	// delays by an amount the test cannot see); a dropped choice changes
	// nothing, and the user chooses again
	chooseSaved := func(name string, opt int, what string, saved func() bool) {
		t.Helper()
		deadline := time.Now().Add(uiWait)
		for {
			choose(name, opt)
			for wait := time.Now().Add(3 * time.Second); time.Now().Before(wait); time.Sleep(20 * time.Millisecond) {
				if saved() {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("timeout waiting for %s", what)
			}
		}
	}
	if m := engine.BFCacheModeOf(ps); m != engine.BFCacheAuto {
		t.Fatalf("default mode %q", m)
	}
	before := ps.Get()
	chooseSaved("bfcache", 1, "Smaller saved", func() bool { return engine.BFCacheModeOf(ps) == engine.BFCacheSmaller })
	if p := ps.Get(); p.MemorySaver != before.MemorySaver || p.MemorySaverMinutes != before.MemorySaverMinutes || p.MemorySaverKeepPinned != before.MemorySaverKeepPinned {
		t.Errorf("choosing Smaller changed the Memory Saver: %v %d %v, was %v %d %v", p.MemorySaver, p.MemorySaverMinutes, p.MemorySaverKeepPinned,
			before.MemorySaver, before.MemorySaverMinutes, before.MemorySaverKeepPinned)
	}
	chooseSaved("minutes", 0, "minutes saved", func() bool { return ps.Get().MemorySaverMinutes == 5 }) // 5 minutes
	if m := engine.BFCacheModeOf(ps); m != engine.BFCacheSmaller {
		t.Errorf("a Memory Saver change set the back/forward cache to %q", m)
	}
	chooseSaved("bfcache", 2, "Off saved", func() bool { return engine.BFCacheModeOf(ps) == engine.BFCacheOff })
	if got := ps.Get().MemorySaverMinutes; got != 5 {
		t.Errorf("choosing Off changed the Memory Saver minutes to %d", got)
	}
}
