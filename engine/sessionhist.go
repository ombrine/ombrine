package engine

// Session history list for the browser UI's back/forward button menus
// (long press or right click shows the tab's history, as in Chrome).

// SessionEntry is one entry of a tab's session history.
type SessionEntry struct {
	URL   string
	Title string
}

// maxSessionMenu bounds the entries SessionHistory reports.
const maxSessionMenu = 200

// SessionHistory calls fn on the page's event loop with the session
// history entries (oldest first) and the index of the current one. Titles
// are the current document's title, else the title the profile's history
// knows for the URL. fn must not block (post to the UI loop).
func (p *Page) SessionHistory(fn func(entries []SessionEntry, current int)) {
	p.post("navigation", func() {
		var out []SessionEntry
		for i, e := range p.hist {
			if len(out) >= maxSessionMenu {
				break
			}
			se := SessionEntry{}
			if e.url != nil {
				se.URL = e.url.String()
			}
			se.Title = e.title
			if i == p.histIdx && p.title != "" {
				se.Title = p.title
			}
			if se.Title == "" && p.cfg.Profile != nil && se.URL != "" {
				se.Title = p.cfg.Profile.History().TitleOf(se.URL)
			}
			out = append(out, se)
		}
		fn(out, min(p.histIdx, len(out)-1))
	})
}

// GoToOffset traverses the session history by delta entries (the user
// picked an entry of the back/forward menu).
func (p *Page) GoToOffset(delta int) {
	if delta == 0 {
		return
	}
	p.post("navigation", func() { p.historyGo(delta) })
}
