package engine

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"browser/netload"
)

// Session history list for the browser UI's back/forward button menus
// (long press or right click shows the tab's history, as in Chrome).

// SessionEntry is one entry of a tab's session history.
type SessionEntry struct {
	URL   string
	Title string
	Post  bool // the entry's document is the result of a POST
}

// maxSessionMenu bounds the entries SessionHistory reports.
const maxSessionMenu = 200

// SessionHistory calls fn on the page's event loop with the session
// history entries (oldest first) and the index of the current one, as
// they are once the task now running has finished. Titles are the
// current document's title, else the entry's, else the title the
// profile's history knows for the URL. fn must not block (post to the UI
// loop). The browser's back/forward menu uses SessionHistoryNow instead,
// which never waits for the loop.
func (p *Page) SessionHistory(fn func(entries []SessionEntry, current int)) {
	p.post("navigation", func() {
		p.publishHist()
		fn(p.SessionHistoryNow())
	})
}

// SessionHistoryNow returns the session history as the loop last
// published it (at the start of the current task at the latest), without
// waiting for the page's event loop: the browser's back/forward menu
// opens while a script runs.
func (p *Page) SessionHistoryNow() (entries []SessionEntry, current int) {
	sn := &p.histSnap
	sn.mu.Lock()
	out := append([]SessionEntry(nil), sn.entries...)
	cur := sn.cur
	sn.mu.Unlock()
	for i := range out {
		if out[i].Title == "" && p.cfg.Profile != nil && out[i].URL != "" {
			out[i].Title = p.cfg.Profile.History().TitleOf(out[i].URL)
		}
	}
	return out, min(cur, len(out)-1)
}

// histSnapshot is the copy of the session history that SessionHistoryNow
// reads from any goroutine. A change of the entries, the current index or
// the current title marks it dirty; the loop republishes it at its next
// iteration (publishHist), so a script calling history.replaceState in a
// loop costs one copy per task.
type histSnapshot struct {
	mu      sync.Mutex
	entries []SessionEntry
	cur     int
	dirty   atomic.Bool
	// loop-only: what the published copy was made from
	src   []*histEntry
	title string
}

// publishHist republishes p.histSnap if the history changed (loop
// goroutine).
func (p *Page) publishHist() {
	sn := &p.histSnap
	sn.dirty.Store(false)
	n := min(len(p.hist), maxSessionMenu)
	if sn.title == p.title && sn.cur == p.histIdx && slices.Equal(sn.src, p.hist[:n]) {
		return
	}
	out := make([]SessionEntry, 0, n)
	for i, e := range p.hist[:n] {
		se := SessionEntry{Title: e.title, Post: e.method == "POST"}
		if e.url != nil {
			se.URL = e.url.String()
		}
		if i == p.histIdx && p.title != "" {
			se.Title = p.title
		}
		out = append(out, se)
	}
	sn.src = append(sn.src[:0], p.hist[:n]...)
	sn.title = p.title
	sn.mu.Lock()
	sn.entries, sn.cur = out, p.histIdx
	sn.mu.Unlock()
}

// GoToOffset traverses the session history by delta entries (the user
// picked an entry of the back/forward menu).
func (p *Page) GoToOffset(delta int) {
	if delta == 0 {
		return
	}
	p.post("navigation", func() { p.historyGo(delta) })
}

// maxRestoreTitle bounds the title of a restored entry.
const maxRestoreTitle = 1 << 10

// RestoreHistory gives the page the session history entries (oldest
// first) of a restored tab and loads entry current as a history
// traversal (session restore, a tab discarded by the memory saver coming
// back): Back and Forward work as before, and, as for any traversal, the
// load is not recorded as a new visit in the profile's history. Entries
// whose URL a session may not restore (anything but http, https, file
// and internal about: pages) are dropped; POST entries are restored as
// their URL (never re-POSTed). Call it on a new page, before anything
// else navigated it.
func (p *Page) RestoreHistory(entries []SessionEntry, current int) {
	if len(entries) > maxHistEntries {
		lo := min(max(0, current-maxHistEntries/2), len(entries)-maxHistEntries)
		entries, current = entries[lo:lo+maxHistEntries], current-lo
	}
	es := append([]SessionEntry(nil), entries...)
	p.stopHungScript()
	p.post("navigation", func() {
		var hist []*histEntry
		cur := 0
		for i, e := range es {
			u, err := netload.ParseURL(e.URL)
			if err != nil || u == nil || !restorableURL(u.Scheme) {
				continue
			}
			he := &histEntry{url: u, title: clipUTF8(e.Title, maxRestoreTitle)}
			he.size = histEntrySize(he)
			if i <= current {
				cur = len(hist)
			}
			hist = append(hist, he)
		}
		if len(hist) == 0 {
			return
		}
		p.cancelNav()
		p.hist, p.histIdx = hist, cur
		p.trimHist()
		p.notifyHistory()
		e := p.hist[p.histIdx]
		p.navigate(navRequest{url: e.url.String(), histIdx: p.histIdx, traversal: true})
		p.notifyURL(true)
	})
}

// restorableURL reports whether a restored session may load a URL of
// this scheme (the schemes profile.Session keeps).
func restorableURL(scheme string) bool {
	switch strings.ToLower(scheme) {
	case "http", "https", "file", "about":
		return true
	}
	return false
}
