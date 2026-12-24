package engine

import (
	"strings"
	"testing"
)

// TestAboutHelp: about:help shows the embedder's key table by group, the
// quick links and the -help pointer, with no profile; without a table it
// points to the manual. Its links to the other internal pages may be
// followed (an internal page may open internal pages).
func TestAboutHelp(t *testing.T) {
	keys := []HelpGroup{{Name: "Tabs", Keys: []HelpKey{{Keys: "t T", What: "new tab <b>"}}}, {Name: "Quitting", Keys: []HelpKey{{Keys: "q", What: "quit"}}}}
	tp := newTestPage(t, false, func(c *Config) { c.HelpKeys = keys })
	tp.load("about:help")
	txt := docText(tp)
	for _, want := range []string{"Press g to open an address", "Tabs", "t T", "new tab <b>", "Quitting", "Bookmarks", "History", "Downloads", "ombrine -help"} {
		if !strings.Contains(txt, want) {
			t.Errorf("about:help lacks %q:\n%s", want, txt)
		}
	}
	// ("new tab <b>" above: key text is escaped, not markup)
	tp2 := newTestPage(t, false)
	tp2.load("about:help")
	if txt := docText(tp2); !strings.Contains(txt, "Keyboard shortcuts chapter") || strings.Contains(txt, "Press g") {
		t.Errorf("about:help without a table:\n%s", txt)
	}
	if err := navigationAllowed(mustURL(t, "about:help"), mustURL(t, "about:bookmarks"), true); err != nil {
		t.Errorf("about:help -> about:bookmarks: %v", err)
	}
}
