package host

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"browser/netload"
	"browser/tabproc/broker"
	"browser/tabproc/proto"
	"browser/tabproc/wire"
)

// maxVisited is broker.maxVisited: the restored URLs a history step may
// go to without the page's authority (the nearest to the current one).
const maxVisited = 64

// RestoreHistory restores a session history in the tab (session restore,
// reopening a closed tab): entries oldest first, current loaded as the
// browser's navigation (a token for its URL, as Navigate), the others
// offered by back and forward. Only web pages (http, https): the caller
// navigates to anything else itself.
func (t *Tab) RestoreHistory(entries []proto.RestoreEntry, current int, scrollX, scrollY float64) error {
	if t.o.Widget != "" || current < 0 || current >= len(entries) {
		return broker.ErrDenied
	}
	es := make([]proto.RestoreEntry, 0, len(entries))
	var us []*url.URL
	cur := -1
	for i, e := range entries {
		u, err := netload.ParseURL(e.URL)
		if err != nil || u == nil || u.User != nil || !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
			if i == current {
				return broker.ErrDenied
			}
			continue
		}
		if i == current {
			cur = len(es)
		}
		es = append(es, proto.RestoreEntry{URL: u.String(), Title: e.Title})
		us = append(us, u)
	}
	cu, _ := netload.ParseURL(es[cur].URL)
	tok := t.net.IssueRestoreToken(cu)
	if tok == 0 {
		return broker.ErrDenied
	}
	b := proto.Restore{Entries: es, Current: cur, Token: tok, ScrollX: scrollX, ScrollY: scrollY}.Encode()
	if b == nil {
		return broker.ErrDenied
	}
	lo := 0
	if len(us) > maxVisited {
		lo = min(max(0, cur-maxVisited/2), len(us)-maxVisited)
		us = us[lo : lo+maxVisited]
	}
	t.net.Restored(us, cur-lo)
	return t.mux.Notify(proto.KRestore, b)
}

// SessionHistory asks the tab for its session history (for the session
// file and the back/forward menu): oldest first, and the current entry.
// The tab's word, so only web entries of origins the tab committed a
// document of are kept (tabproc/broker VisitedOrigin): restoring the
// list later loads them as the browser's navigations. ok is false when
// the tab did not answer or kept nothing.
func (t *Tab) SessionHistory(ctx context.Context) (entries []proto.RestoreEntry, current int, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	m, err := t.mux.Call(ctx, proto.KSessionHistory, nil)
	if err != nil {
		return nil, 0, false
	}
	rs, err := proto.DecodeRestore(m.Payload)
	if err != nil {
		return nil, 0, false
	}
	entries, cur := t.filterRestore(rs)
	if len(entries) == 0 {
		return nil, 0, false
	}
	return entries, cur, true
}

// filterRestore keeps only web entries of origins the tab committed a
// document of: the tab's word, never taken on trust alone.
func (t *Tab) filterRestore(rs proto.Restore) (entries []proto.RestoreEntry, cur int) {
	cur = -1
	for i, e := range rs.Entries {
		u, err := netload.ParseURL(e.URL)
		if err != nil || u == nil || u.User != nil || !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") || !t.net.VisitedOrigin(u) {
			continue
		}
		if i <= rs.Current {
			cur = len(entries) // the current entry, or the nearest kept before it
		}
		entries = append(entries, proto.RestoreEntry{URL: u.String(), Title: e.Title, Post: e.Post})
	}
	if cur < 0 {
		cur = 0
	}
	return entries, cur
}

// historyMessage handles the tab's KHistory notify: a pushed session
// history (Restore with Token 0), filtered the same way as a reply.
func (t *Tab) historyMessage(m wire.Msg) {
	if m.ID != 0 {
		t.fail(errors.New("host: bad history message"))
		return
	}
	rs, err := proto.DecodeRestore(m.Payload)
	if err != nil {
		t.fail(errors.New("host: bad history"))
		return
	}
	entries, cur := t.filterRestore(rs)
	if t.o.OnSessionHistory != nil {
		t.o.OnSessionHistory(entries, cur)
	}
}
