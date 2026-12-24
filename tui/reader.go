package tui

import (
	"strings"

	"browser/internal/i18n"
)

// Reader view (package reader, engine/reader.go): v shows the article of
// the page without navigation, ads or comments, as a new history entry
// (v, Backspace or Alt+Left goes back to the page). -text -reader starts
// the first page in it.

func (a *app) toggleReader() {
	st := a.reader
	if !st.Active && !st.Available {
		// the engine still tries: pages built late by script, or not
		// recognised as an article
		a.page.SetReader(true)
		a.setStatus(i18n.T("tui.reader.on_maybe", "reader view (if the page has an article; v: leave)"), false)
		return
	}
	a.userNav = true
	a.page.ToggleReader()
	if st.Active {
		a.setStatus(i18n.T("tui.reader.off", "page view"), false)
	} else {
		a.setStatus(i18n.T("tui.reader.on", "reader view (v or Backspace: back to the page)"), false)
	}
}

// readerAutostart puts the first tab's first page in reader view
// (Config.Reader) once it has loaded.
func (a *app) readerAutostart(t *tabState) {
	if !a.cfg.Reader || a.readerStarted || a.tabIndex(t) != 0 || t.loading || t.grid == nil ||
		!(strings.HasPrefix(t.grid.URL, "http") || strings.HasPrefix(t.grid.URL, "file:")) {
		return // (the page's own document, loaded: not the initial blank one)
	}
	a.readerStarted = true
	t.page.SetReader(true)
}
