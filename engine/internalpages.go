package engine

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	htmltemplate "html/template"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/netload"
)

// Internal profile pages: about:history, about:bookmarks and
// about:settings (clear browsing data). Like about:search they are built
// from fixed html/template templates (every value escaped, link targets
// filtered), run without scripts in an opaque origin, and can only be
// opened from the address bar or from another internal page
// (policy.go). Actions that change the profile (delete a history entry,
// remove a bookmark, clear browsing data) additionally require
//   - an internal page as the initiator of the navigation, and
//   - a single-use random token that was embedded in the page offering
//     the action,
// so neither web content nor a replayed/bookmarked/typed URL can trigger
// them.

// internalPageNames are the about: pages generated here.
var internalPageNames = map[string]bool{"history": true, "bookmarks": true, "settings": true}

const (
	maxHistoryRows  = 1000
	maxActionTokens = 64
)

// actionTokens is the process-wide set of unused action tokens (shared
// by all pages: an internal page in one tab may be reloaded in another).
var actionTokens struct {
	mu    sync.Mutex
	order []string
	set   map[string]bool
}

func newActionToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	t := hex.EncodeToString(b[:])
	actionTokens.mu.Lock()
	defer actionTokens.mu.Unlock()
	if actionTokens.set == nil {
		actionTokens.set = map[string]bool{}
	}
	actionTokens.set[t] = true
	actionTokens.order = append(actionTokens.order, t)
	for len(actionTokens.order) > maxActionTokens {
		delete(actionTokens.set, actionTokens.order[0])
		actionTokens.order = actionTokens.order[1:]
	}
	return t
}

// consumeActionToken reports whether t is a valid unused token and
// invalidates it.
func consumeActionToken(t string) bool {
	if len(t) != 32 {
		return false
	}
	actionTokens.mu.Lock()
	defer actionTokens.mu.Unlock()
	if !actionTokens.set[t] {
		return false
	}
	delete(actionTokens.set, t)
	for i, x := range actionTokens.order {
		if x == t {
			actionTokens.order = append(actionTokens.order[:i], actionTokens.order[i+1:]...)
			break
		}
	}
	return true
}

// aboutQuery returns the query parameters of an about: URL.
func aboutQuery(u *url.URL) url.Values {
	raw := u.RawQuery
	if raw == "" {
		if i := strings.IndexByte(u.Opaque, '?'); i >= 0 {
			raw = u.Opaque[i+1:]
		}
	}
	if len(raw) > 16<<10 {
		raw = raw[:16<<10]
	}
	v, _ := url.ParseQuery(raw)
	return v
}

// safeLink returns s as a link target for internal pages if it is an
// http(s) or file URL without credentials, else "".
func safeLink(s string) htmltemplate.URL {
	u, err := netload.ParseURL(s)
	if err != nil || u == nil || u.User != nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "file":
		return htmltemplate.URL(u.String())
	}
	return ""
}

// internalPageHTML builds the page for an internal about: URL; ok is false
// for about: URLs that are not generated here. trusted reports that the
// navigation was started by an internal page (actions are allowed).
func (p *Page) internalPageHTML(u *url.URL, trusted bool) (string, bool) {
	name := aboutName(u)
	if !internalPageNames[name] {
		return "", false
	}
	q := aboutQuery(u)
	action := func() bool { return trusted && consumeActionToken(q.Get("token")) }
	switch name {
	case "history":
		return p.historyPage(q, action), true
	case "bookmarks":
		return p.bookmarksPage(q, action), true
	case "settings":
		return p.settingsPage(q, action), true
	}
	return "", false
}

const internalCSS = `
body{font-family:sans-serif;margin:0;background:#fff;color:#222}
header{padding:16px 24px;border-bottom:1px solid #ddd;background:#fafafa;display:flex;align-items:center;gap:24px}
header h1{font-size:20px;margin:0}
header nav a{margin-right:14px;color:#1a0dab}
header form{display:flex;gap:8px;flex:1;max-width:420px}
header input[type=text]{flex:1;font-size:15px;padding:5px 8px}
main{max-width:860px;padding:8px 24px 32px}
.row{display:flex;gap:12px;align-items:baseline;padding:6px 0;border-bottom:1px solid #eee}
.row .time{color:#777;font-size:13px;width:120px;flex:none}
.row .main{flex:1;min-width:0}
.row a.t{color:#1a0dab;text-decoration:none;font-size:15px}
.row a.t:hover{text-decoration:underline}
.row .u{color:#006621;font-size:12px;word-break:break-all}
.row a.x{color:#a00;font-size:12px;flex:none}
.day{margin:18px 0 4px;font-weight:bold;color:#444}
.note{color:#555}
.msg{background:#eef6ee;border:1px solid #9c9;padding:8px 12px;margin:12px 0}
.warn{background:#fff4e5;border:1px solid #e0b060;padding:8px 12px;margin:12px 0}
fieldset{border:1px solid #ccc;padding:10px 16px;margin:12px 0}
label{display:block;margin:6px 0}
dt{font-weight:bold;margin-top:8px}
`

var internalTemplates = htmltemplate.Must(htmltemplate.New("base").Parse(`{{define "head"}}<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>{{.Title}}</title><style>` + internalCSS + `</style></head><body>
<header><h1>{{.Title}}</h1><nav><a href="about:history">History</a><a href="about:bookmarks">Bookmarks</a><a href="about:settings">Settings</a></nav>{{end}}
{{define "history"}}{{template "head" .}}<form action="about:history" method="get"><input type="text" name="q" value="{{.Q}}" placeholder="Search history"><input type="submit" value="Search"></form></header>
<main>
{{if .Msg}}<p class="msg">{{.Msg}}</p>{{end}}
{{if .NoProfile}}<p class="note">History is not recorded in this window.</p>{{else}}
{{if not .Rows}}<p class="note">{{if .Q}}No history entries match <b>{{.Q}}</b>.{{else}}No history yet.{{end}}</p>{{end}}
{{range .Rows}}{{if .Day}}<div class="day">{{.Day}}</div>{{end}}<div class="row"><span class="time">{{.Time}}</span><div class="main"><a class="t" href="{{.Link}}">{{.Title}}</a><div class="u">{{.URL}}</div></div>{{if .Del}}<a class="x" href="{{.Del}}">Remove</a>{{end}}</div>
{{end}}
{{if .Truncated}}<p class="note">Showing the {{.Shown}} most recent entries.</p>{{end}}
<p><a href="about:settings">Clear browsing data…</a></p>{{end}}
</main></body></html>{{end}}
{{define "bookmarks"}}{{template "head" .}}</header>
<main>
{{if .Msg}}<p class="msg">{{.Msg}}</p>{{end}}
{{if .NoProfile}}<p class="note">Bookmarks are not available in this window.</p>{{else}}
{{if not .Rows}}<p class="note">No bookmarks yet. Press Ctrl+D to bookmark the current page.</p>{{end}}
{{range .Rows}}<div class="row"><span class="time">{{.Time}}</span><div class="main"><a class="t" href="{{.Link}}">{{.Title}}</a><div class="u">{{.URL}}</div></div>{{if .Del}}<a class="x" href="{{.Del}}">Remove</a>{{end}}</div>
{{end}}{{end}}
</main></body></html>{{end}}
{{define "settings"}}{{template "head" .}}</header>
<main>
{{if .Msg}}<p class="msg">{{.Msg}}</p>{{end}}
{{if .NoProfile}}<p class="note">No profile is attached to this window.</p>{{else}}
<dl><dt>Profile</dt><dd>{{if .Private}}Private (in memory; nothing is written to disk){{else}}{{.Dir}}{{end}}</dd>
<dt>History</dt><dd>{{.Visits}} visits</dd><dt>Bookmarks</dt><dd>{{.Bookmarks}}</dd></dl>
{{if .Confirm}}<div class="warn"><p><b>Clear the following browsing data now?</b> This cannot be undone.</p><ul>{{range .Confirm}}<li>{{.}}</li>{{end}}</ul>
<form action="about:settings" method="get"><input type="hidden" name="do" value="clear">{{range .Keys}}<input type="hidden" name="{{.}}" value="on">{{end}}<input type="hidden" name="token" value="{{.Token}}"><input type="submit" value="Clear data"> <a href="about:settings">Cancel</a></form></div>
{{else}}<form action="about:settings" method="get"><fieldset><legend>Clear browsing data</legend>
<label><input type="checkbox" name="history" checked> Browsing history</label>
<label><input type="checkbox" name="cookies" checked> Cookies</label>
<label><input type="checkbox" name="cache" checked> Cached files</label>
<label><input type="checkbox" name="hsts"> Learned HTTPS-only (HSTS) sites</label>
<label><input type="checkbox" name="sitedata"> Site data (localStorage, IndexedDB)</label>
<input type="hidden" name="do" value="confirm"><input type="hidden" name="token" value="{{.Token}}"><input type="submit" value="Clear…"></fieldset></form>{{end}}
{{end}}
</main></body></html>{{end}}`))

type internalRow struct {
	Day   string
	Time  string
	Title string
	URL   string
	Link  htmltemplate.URL
	Del   htmltemplate.URL
}

type internalData struct {
	Title     string
	Q         string
	Msg       string
	NoProfile bool
	Rows      []internalRow
	Truncated bool
	Shown     int
	// settings
	Private   bool
	Dir       string
	Visits    int
	Bookmarks int
	Confirm   []string
	Keys      []string
	Token     string
}

func renderInternal(name string, d internalData) string {
	var buf bytes.Buffer
	if err := internalTemplates.ExecuteTemplate(&buf, name, d); err != nil {
		return errorPageHTML("about:"+name, err)
	}
	return buf.String()
}

func displayTitle(title, u string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		title = u
	}
	if len(title) > 300 {
		title = title[:300]
		for len(title) > 0 && title[len(title)-1]&0xC0 == 0x80 {
			title = title[:len(title)-1]
		}
		if len(title) > 0 && title[len(title)-1] >= 0xC0 {
			title = title[:len(title)-1]
		}
		title += "…"
	}
	return title
}

func (p *Page) historyPage(q url.Values, action func() bool) string {
	d := internalData{Title: "History", Q: strings.TrimSpace(q.Get("q"))}
	if len(d.Q) > 512 {
		d.Q = d.Q[:512]
	}
	prof := p.cfg.Profile
	if prof == nil {
		d.NoProfile = true
		return renderInternal("history", d)
	}
	h := prof.History()
	if del := q.Get("delete"); del != "" {
		if action() {
			h.Delete(del)
			d.Msg = "Removed " + displayTitle("", del) + " from history."
		} else {
			d.Msg = "This link has expired; nothing was removed."
		}
	}
	visits := h.Search(d.Q, maxHistoryRows+1)
	if len(visits) > maxHistoryRows {
		visits, d.Truncated = visits[:maxHistoryRows], true
	}
	d.Shown = len(visits)
	token := ""
	if len(visits) > 0 {
		token = newActionToken()
	}
	lastDay := ""
	for _, v := range visits {
		r := internalRow{Title: displayTitle(v.Title, v.URL), URL: v.URL, Link: safeLink(v.URL)}
		t := v.Time.Local()
		if day := t.Format("Monday, 2 January 2006"); day != lastDay {
			r.Day, lastDay = day, day
		}
		r.Time = t.Format("15:04")
		if token != "" {
			qs := url.Values{"delete": {v.URL}, "token": {token}}
			if d.Q != "" {
				qs.Set("q", d.Q)
			}
			r.Del = htmltemplate.URL("about:history?" + qs.Encode())
		}
		d.Rows = append(d.Rows, r)
	}
	return renderInternal("history", d)
}

func (p *Page) bookmarksPage(q url.Values, action func() bool) string {
	d := internalData{Title: "Bookmarks"}
	prof := p.cfg.Profile
	if prof == nil {
		d.NoProfile = true
		return renderInternal("bookmarks", d)
	}
	bm := prof.Bookmarks()
	if rm := q.Get("remove"); rm != "" {
		id, err := strconv.ParseInt(rm, 10, 64)
		if err == nil && action() && bm.Remove(id) {
			d.Msg = "Bookmark removed."
		} else {
			d.Msg = "This link has expired; nothing was removed."
		}
	}
	list := bm.List()
	token := ""
	if len(list) > 0 {
		token = newActionToken()
	}
	for _, b := range list {
		r := internalRow{Title: displayTitle(b.Title, b.URL), URL: b.URL, Link: safeLink(b.URL)}
		if !b.Added.IsZero() {
			r.Time = b.Added.Local().Format("2006-01-02")
		}
		if token != "" {
			r.Del = htmltemplate.URL("about:bookmarks?" + url.Values{"remove": {strconv.FormatInt(b.ID, 10)}, "token": {token}}.Encode())
		}
		d.Rows = append(d.Rows, r)
	}
	return renderInternal("bookmarks", d)
}

// clearKinds are the kinds of browsing data about:settings can clear.
var clearKinds = []struct{ key, label string }{
	{"history", "Browsing history"},
	{"cookies", "Cookies"},
	{"cache", "Cached files"},
	{"hsts", "Learned HTTPS-only (HSTS) sites"},
	{"sitedata", "Site data (localStorage, IndexedDB)"},
}

func (p *Page) settingsPage(q url.Values, action func() bool) string {
	d := internalData{Title: "Settings"}
	prof := p.cfg.Profile
	if prof == nil {
		d.NoProfile = true
		return renderInternal("settings", d)
	}
	var keys, labels []string
	for _, k := range clearKinds {
		if q.Get(k.key) == "on" {
			keys = append(keys, k.key)
			labels = append(labels, k.label)
		}
	}
	switch q.Get("do") {
	case "confirm":
		// step 1 → 2: the first form's token proves the request came from
		// the settings page; the confirmation page gets a fresh one
		if !action() {
			d.Msg = "This link has expired; please try again."
		} else if len(keys) == 0 {
			d.Msg = "Nothing selected."
		} else {
			d.Confirm, d.Keys = labels, keys
		}
	case "clear":
		if !action() {
			d.Msg = "This link has expired; nothing was cleared."
		} else if len(keys) > 0 {
			for _, k := range keys {
				switch k {
				case "history":
					prof.History().Clear()
				case "cookies":
					prof.Cookies().Clear()
					prof.ClearNetworkState() // DNS, TLS sessions, connections
					bfSiteDataCleared()
				case "cache":
					prof.Cache().Clear()
				case "hsts":
					prof.HSTS().Clear()
				case "sitedata":
					prof.ClearAllSiteData()
					bfSiteDataCleared()
				}
			}
			_ = prof.Flush()
			d.Msg = "Cleared: " + strings.Join(labels, ", ") + " (" + time.Now().Format("15:04:05") + ")."
		}
	}
	d.Private = prof.InMemory()
	d.Dir = prof.Dir()
	d.Visits = prof.History().Len()
	d.Bookmarks = len(prof.Bookmarks().List())
	d.Token = newActionToken()
	return renderInternal("settings", d)
}
