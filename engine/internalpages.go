package engine

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	htmltemplate "html/template"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/download"
	"browser/netload"
	"browser/profile"
)

// Internal profile pages: about:history, about:bookmarks and
// about:settings (settings_sections.go). Like about:search they are built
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
var internalPageNames = map[string]bool{"history": true, "bookmarks": true, "settings": true, "downloads": true}

const maxActionTokens = 64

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
	case "downloads":
		return p.downloadsPage(q, action), true // downloadspage.go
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
` + internalDarkCSS // internaldark.go

var internalTemplates = htmltemplate.Must(htmltemplate.New("base").Parse(`{{define "head"}}<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>{{.Title}}</title><style>` + internalCSS + `</style></head><body>
<header><h1>{{.Title}}</h1><nav><a href="about:history">History</a><a href="about:bookmarks">Bookmarks</a><a href="about:downloads">Downloads</a><a href="about:settings">Settings</a></nav>{{end}}

{{define "history"}}{{template "head" .}}<form action="about:history" method="get">{{if .Host}}<input type="hidden" name="host" value="{{.Host}}">{{end}}<input type="text" name="q" value="{{.Q}}" maxlength="512" placeholder="Search history"><input type="submit" value="Search"></form></header>
<style>` + browseCSS + `</style>
<main>
{{if .Msg}}<p class="msg">{{.Msg}}</p>{{end}}
{{if .NoProfile}}<p class="note">History is not recorded in this window.</p>{{else}}
{{if .ConfirmHost}}<div class="warn"><p><b>Remove all history from {{.ConfirmHost}}?</b> Every visit to pages on {{.ConfirmHost}} and its subdomains is deleted. This cannot be undone.</p>
<form action="about:history" method="get"><input type="hidden" name="op" value="delhost"><input type="hidden" name="host" value="{{.ConfirmHost}}"><input type="hidden" name="token" value="{{.Token}}"><input type="submit" value="Remove all"> <a href="{{.Cancel}}">Cancel</a></form></div>{{end}}
{{if .Host}}<div class="filter"><span>Showing history from <b>{{.Host}}</b> and its subdomains{{if .Q}} matching <b>{{.Q}}</b>{{end}}</span>{{if .HostRemove}}<a class="danger" href="{{.HostRemove}}">Remove all from {{.Host}}…</a>{{end}}<a href="about:history">Show all history</a></div>{{end}}
{{if not .Days}}<p class="note">{{if or .Q .Host}}No history entries match.{{else if .Paged}}No older history.{{else}}No history yet.{{end}}</p>{{else}}
<form action="about:history" method="get"><input type="hidden" name="op" value="delsel"><input type="hidden" name="token" value="{{.Token}}">{{if .Q}}<input type="hidden" name="q" value="{{.Q}}">{{end}}{{if .Host}}<input type="hidden" name="host" value="{{.Host}}">{{end}}{{if .Before}}<input type="hidden" name="before" value="{{.Before}}">{{end}}
<div class="tools"><input type="submit" value="Delete selected"><span class="note">Select entries with the checkboxes.</span></div>
{{range .Days}}<section class="card"><h2><span>{{.Label}}</span>{{if .Delete}}<a class="danger" href="{{.Delete}}">{{$.DayAction}}</a>{{end}}</h2>
{{range .Rows}}<div class="hrow"><input type="checkbox" name="sel" value="{{.Sel}}"><span class="time">{{.Time}}</span><div class="main">{{if .Link}}<a class="t" href="{{.Link}}">{{.Title}}</a>{{else}}<span class="t">{{.Title}}</span>{{end}}<div class="u">{{.URL}}</div></div><span class="acts">{{if .HostLink}}<a href="{{.HostLink}}">More from this site</a>{{end}}{{if .Remove}}<a class="danger" href="{{.Remove}}">Remove</a>{{end}}</span></div>
{{end}}</section>
{{end}}</form>
<div class="pager">{{if .Newer}}<a href="{{.Newer}}">‹ Newest</a>{{end}}{{if .Older}}<a href="{{.Older}}">Older ›</a>{{end}}</div>{{end}}
<p><a href="about:settings#clear-data">Clear browsing data…</a></p>{{end}}
</main></body></html>{{end}}

{{define "bookmarks"}}{{template "head" .}}<form action="about:bookmarks" method="get"><input type="text" name="q" value="{{.Q}}" maxlength="512" placeholder="Search bookmarks"><input type="submit" value="Search"></form></header>
<style>` + browseCSS + `</style>
{{if .NoProfile}}<main><p class="note">Bookmarks are not available in this window.</p></main>{{else}}
<div class="bmwrap"><nav class="tree">{{range .Tree}}<a href="{{.Link}}" style="padding-left:{{.Indent}}px"{{if .Cur}} class="cur"{{end}}><span class="ico fold"></span>{{.Title}}</a>{{end}}{{if .TreeTruncated}}<p class="note">More folders are not listed.</p>{{end}}</nav>
<div class="bmmain">
{{if .Msg}}<p class="msg">{{.Msg}}</p>{{end}}
{{if .Warn}}<p class="warn">{{.Warn}}</p>{{end}}
{{with .ConfirmDel}}<div class="warn"><p><b>Delete the folder “{{.Title}}” and everything in it ({{$.ConfirmCount}} items)?</b> This cannot be undone.</p>
<form action="about:bookmarks" method="get"><input type="hidden" name="op" value="delete"><input type="hidden" name="confirm" value="1"><input type="hidden" name="id" value="{{.ID}}">{{template "bmview" $}}<input type="hidden" name="token" value="{{$.Token}}"><input type="submit" value="Delete folder"> <a href="{{$.Self}}">Cancel</a></form></div>{{end}}
{{if .Searching}}<div class="crumbs"><span>Search results for <b>{{.Q}}</b></span><a class="clear" href="about:bookmarks">Clear search</a></div>
{{else}}<div class="crumbs">{{range $i, $c := .Crumbs}}{{if $i}}<span class="sep">›</span>{{end}}<a href="{{$c.Link}}">{{$c.Title}}</a>{{end}}</div>
<div class="tools"><form action="about:bookmarks" method="get"><input type="hidden" name="op" value="newfolder"><input type="hidden" name="folder" value="{{.Folder}}"><input type="hidden" name="token" value="{{.Token}}"><input type="text" name="title" maxlength="1024" placeholder="New folder name" required><input type="submit" value="New folder"></form>
<form action="about:bookmarks" method="get"><input type="hidden" name="op" value="add"><input type="hidden" name="folder" value="{{.Folder}}"><input type="hidden" name="token" value="{{.Token}}"><input type="text" name="url" maxlength="8192" placeholder="https://…" required><input type="text" name="title" maxlength="1024" placeholder="Name"><input type="submit" value="Add page"></form></div>{{end}}
<section class="card">
{{if not .Rows}}<p class="note pad">{{if .Searching}}No bookmarks match.{{else}}This folder is empty.{{end}}</p>{{end}}
{{range .Rows}}{{if .Editing}}<div class="brow editing" id="b{{.ID}}"><form action="about:bookmarks" method="get"><input type="hidden" name="op" value="save"><input type="hidden" name="id" value="{{.ID}}">{{template "bmview" $}}<input type="hidden" name="token" value="{{$.Token}}">
<label>Name <input type="text" name="title" value="{{.Title}}" maxlength="1024"></label>
{{if not .Folder}}<label>URL <input type="text" name="url" value="{{.URL}}" maxlength="8192"></label>{{end}}
<label>Folder <select name="parent">{{range .Options}}<option value="{{.ID}}"{{if .Sel}} selected{{end}}>{{.Label}}</option>{{end}}</select></label>
<span class="btns"><input type="submit" value="Save"> <a href="{{$.Self}}">Cancel</a></span></form></div>
{{else}}<div class="brow" id="b{{.ID}}"><span class="ico {{if .Folder}}fold{{else}}page{{end}}"></span><div class="main">{{if .Link}}<a class="t" href="{{.Link}}">{{.Title}}</a>{{else}}<span class="t">{{.Title}}</span>{{end}}
{{if .URL}}<div class="u">{{.URL}}</div>{{end}}{{if .Path}}<div class="path">in <a href="{{.PathLink}}">{{.Path}}</a></div>{{end}}</div>
<span class="acts">{{if .Up}}<a href="{{.Up}}" title="Move up">Up</a>{{end}}{{if .Down}}<a href="{{.Down}}" title="Move down">Down</a>{{end}}<a href="{{.Edit}}">Edit</a><a class="danger" href="{{.Del}}">Delete</a></span></div>
{{end}}{{end}}
</section>
{{if or .Prev .Next}}<div class="pager">{{if .Prev}}<a href="{{.Prev}}">‹ Previous</a>{{end}}<span class="note">{{.Range}}</span>{{if .Next}}<a href="{{.Next}}">Next ›</a>{{end}}</div>{{end}}
<section class="card io"><h2><span>Import and export</span></h2>
<form action="about:bookmarks" method="get"><input type="hidden" name="op" value="import">{{template "bmview" .}}<input type="hidden" name="token" value="{{.Token}}"><label>Import bookmarks from an HTML file (exported by Chrome, Firefox, Safari or Edge)<span class="line"><input type="text" name="path" value="{{.ImportPath}}" maxlength="4096" placeholder="Full path, e.g. ~/bookmarks.html"><input type="submit" value="Import"></span></label></form>
<form action="about:bookmarks" method="get"><input type="hidden" name="op" value="export">{{template "bmview" .}}<input type="hidden" name="token" value="{{.Token}}"><label>Export all bookmarks to an HTML file in {{if .ExportDir}}<b>{{.ExportDir}}</b>{{else}}your Downloads folder{{end}}<span class="line"><input type="submit" value="Export"></span></label></form>
{{if .Private}}<p class="note">This is a private profile: bookmarks are kept in memory only. Export writes a file only when you click Export.</p>{{end}}
</section>
</div></div>{{end}}
</body></html>{{end}}

{{define "bmview"}}{{if .Searching}}<input type="hidden" name="q" value="{{.Q}}">{{else}}<input type="hidden" name="folder" value="{{.Folder}}">{{if .Start}}<input type="hidden" name="start" value="{{.Start}}">{{end}}{{end}}{{end}}
`))

// browseCSS styles about:history and about:bookmarks (after internalCSS).
const browseCSS = `
body{background:#f8f9fa}
main{max-width:960px;margin:0 auto}
.card{background:#fff;border:1px solid #dadce0;border-radius:8px;margin:14px 0;overflow:hidden}
.card h2{font-size:14px;font-weight:bold;color:#202124;margin:0;padding:12px 16px;border-bottom:1px solid #e8eaed;display:flex;justify-content:space-between;align-items:center}
.card h2 a{font-weight:normal;font-size:13px}
a.danger{color:#c5221f}
.card h2 a,.filter a,.pager a,.crumbs a.clear,.brow.editing a{text-decoration:none;color:#1a73e8}
.card h2 a.danger,.filter a.danger{color:#c5221f}
.crumbs a.clear{margin-left:12px;font-size:14px}
.brow.editing input[name=url]{width:360px}
.hrow,.brow{display:flex;gap:12px;align-items:center;padding:6px 16px;border-bottom:1px solid #f1f3f4}
.hrow:hover,.brow:hover{background:#f1f3f4}
.hrow .time{color:#5f6368;font-size:13px;width:44px;flex:none}
.main{flex:1;min-width:0}
a.t{color:#1a0dab;text-decoration:none;font-size:14px}
a.t:hover{text-decoration:underline}
span.t{font-size:14px}
.u{color:#5f6368;font-size:12px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.path{color:#5f6368;font-size:12px}
.path a{color:#5f6368}
.acts{flex:none;font-size:12px}
.acts a{margin-left:12px;color:#1a73e8;text-decoration:none}
.acts a.danger{color:#c5221f}
.tools{display:flex;gap:16px;align-items:center;margin:12px 0;flex-wrap:wrap}
.tools form{display:flex;gap:6px;align-items:center}
.filter{display:flex;gap:18px;align-items:center;background:#e8f0fe;border:1px solid #c6dafc;border-radius:8px;padding:8px 14px;margin:12px 0}
.filter span{flex:1}
.pager{display:flex;gap:18px;justify-content:center;margin:12px 0}
.pad{padding:12px 16px;margin:0}
.bmwrap{display:flex;align-items:flex-start;max-width:1200px}
.tree{flex:none;width:240px;padding:12px 8px;overflow:hidden}
.tree a{display:block;padding:5px 8px;color:#202124;text-decoration:none;font-size:14px;border-radius:0 16px 16px 0;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.tree a:hover{background:#e8eaed}
.tree a.cur{background:#d3e3fd;color:#041e49;font-weight:bold}
.bmmain{flex:1;min-width:0;padding:4px 24px 32px}
.crumbs{font-size:16px;margin:14px 0 4px}
.crumbs a{color:#202124;text-decoration:none}
.crumbs .sep{color:#5f6368;margin:0 8px}
.ico{flex:none;display:inline-block;width:16px;height:16px;margin-right:8px;vertical-align:-3px}
.ico.fold{background:#5f6368;border-radius:2px 4px 3px 3px;height:12px;margin-top:2px}
.ico.page{border:2px solid #9aa0a6;border-radius:50%;width:12px;height:12px}
.brow .ico{margin-right:0}
.brow.editing{display:block;background:#f8fbff;padding:10px 16px}
.brow.editing form{display:flex;gap:10px;align-items:center;flex-wrap:wrap}
.brow.editing label{display:flex;gap:6px;align-items:center;margin:0}
.io form{padding:10px 16px}
.io label{display:block;margin:0}
.io .line{display:flex;gap:8px;margin-top:6px}
.io .line input[type=text]{flex:1;max-width:520px}
.io .note{padding:0 16px 8px}
`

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

func renderInternal(name string, d any) string {
	var buf bytes.Buffer
	if err := internalTemplates.ExecuteTemplate(&buf, name, d); err != nil {
		return errorPageHTML("about:"+name, err)
	}
	return buf.String()
}

// clipUTF8 cuts s to at most n bytes at a UTF-8 boundary.
func clipUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 {
		s = s[:len(s)-1]
	}
	if len(s) > 0 && s[len(s)-1] >= 0xC0 {
		s = s[:len(s)-1]
	}
	return s
}

func displayTitle(title, u string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		title = u
	}
	if len(title) > 300 {
		title = clipUTF8(title, 300) + "…"
	}
	return title
}

// displayURL shortens very long URLs for display.
func displayURL(u string) string {
	if len(u) > 500 {
		return clipUTF8(u, 500) + "…"
	}
	return u
}

func aboutLink(page string, v url.Values) htmltemplate.URL {
	if len(v) == 0 {
		return htmltemplate.URL("about:" + page)
	}
	return htmltemplate.URL("about:" + page + "?" + v.Encode())
}

// ---- about:history ----

// Bounds of the history page.
const (
	historyPageRows = 300   // rows per page
	maxHistoryScan  = 20000 // visits looked at for one page of a site view
	maxQueryLen     = 512
	maxHistorySels  = maxActionTokens // pages whose rows "Delete selected" remembers
)

// historySels maps the action token of a history page to the rows it
// showed, so that "Delete selected" submits row numbers instead of URLs
// (and can only delete rows the user saw).
var historySels struct {
	mu    sync.Mutex
	order []string
	m     map[string][]profile.VisitRange
}

func rememberHistorySel(token string, rs []profile.VisitRange) {
	if token == "" || len(rs) == 0 {
		return
	}
	historySels.mu.Lock()
	defer historySels.mu.Unlock()
	if historySels.m == nil {
		historySels.m = map[string][]profile.VisitRange{}
	}
	historySels.m[token] = rs
	historySels.order = append(historySels.order, token)
	for len(historySels.order) > maxHistorySels {
		delete(historySels.m, historySels.order[0])
		historySels.order = historySels.order[1:]
	}
}

func takeHistorySel(token string) []profile.VisitRange {
	historySels.mu.Lock()
	defer historySels.mu.Unlock()
	rs, ok := historySels.m[token]
	if !ok {
		return nil
	}
	delete(historySels.m, token)
	for i, x := range historySels.order {
		if x == token {
			historySels.order = append(historySels.order[:i], historySels.order[i+1:]...)
			break
		}
	}
	return rs
}

// normHost validates a host name of a ?host= filter ("" if invalid).
func normHost(s string) string {
	s = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
	if s == "" || len(s) > 255 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c == 0x7f || strings.IndexByte("/\\?#@%,;\"'<>", c) >= 0 {
			return ""
		}
	}
	return s
}

func hostMatch(h, host string) bool {
	return h == host || strings.HasSuffix(h, "."+host)
}

// dayBounds parses a "2006-01-02" local day.
func dayBounds(s string) (from, to time.Time, ok bool) {
	t, err := time.ParseInLocation("2006-01-02", s, time.Local)
	if err != nil {
		return time.Time{}, time.Time{}, false
	}
	return t, t.AddDate(0, 0, 1), true
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

// historyDayLabel is a day header: "Today – Wednesday, December 23,
// 2026", "Yesterday – …", else the date.
func historyDayLabel(t, now time.Time) string {
	full := t.Format("Monday, January 2, 2006")
	switch {
	case sameDay(t, now):
		return "Today – " + full
	case sameDay(t, now.AddDate(0, 0, -1)):
		return "Yesterday – " + full
	}
	return full
}

// historyKey identifies a row of the history page: a URL on a local day.
type historyKey struct {
	url string
	day string
}

// collectHistory returns up to n history rows (one per URL and local day,
// newest first) made before before (zero: no limit) and not before
// notBefore (zero: no limit) that match q and, if host is set, are on host
// or its subdomains. Rows in skip are left out (they were on an earlier
// page). At most maxHistoryScan visits are looked at.
func collectHistory(h *profile.History, q, host string, before, notBefore time.Time, n int, skip map[historyKey]bool) []profile.Visit {
	if host == "" && notBefore.IsZero() && len(skip) == 0 {
		return h.Query(q, before, n)
	}
	qq := q
	if qq == "" {
		qq = host // prefilter: the URL contains the host
	}
	chunk := max(n, 500)
	seen := map[historyKey]bool{}
	var out []profile.Visit
	cursor := before
	for scanned := 0; scanned < maxHistoryScan; {
		vs := h.Query(qq, cursor, chunk)
		for _, v := range vs {
			if !notBefore.IsZero() && v.Time.Before(notBefore) {
				return out
			}
			if host != "" && !hostMatch(profile.URLHost(v.URL), host) {
				continue
			}
			k := historyKey{v.URL, v.Time.Local().Format("2006-01-02")}
			if seen[k] || skip[k] {
				continue
			}
			seen[k] = true
			out = append(out, v)
			if len(out) >= n {
				return out
			}
		}
		scanned += len(vs)
		if len(vs) < chunk {
			break
		}
		cursor = vs[len(vs)-1].Time
	}
	return out
}

// shownBefore returns the rows of the local day of before that an earlier
// page showed: their latest visit that day is at or after before.
func shownBefore(h *profile.History, q, host string, before time.Time) map[historyKey]bool {
	if before.IsZero() {
		return nil
	}
	_, end, ok := dayBounds(before.Local().Format("2006-01-02"))
	if !ok {
		return nil
	}
	skip := map[historyKey]bool{}
	for _, v := range collectHistory(h, q, host, end, before, maxHistoryScan, nil) {
		skip[historyKey{v.URL, v.Time.Local().Format("2006-01-02")}] = true
	}
	return skip
}

type histRow struct {
	Time, Title, URL string
	Link, HostLink   htmltemplate.URL
	Remove           htmltemplate.URL
	Sel              int
}

type histDay struct {
	Label  string
	Delete htmltemplate.URL
	Rows   []histRow
}

type historyData struct {
	Title, Q, Host, Msg string
	NoProfile, Paged    bool
	Days                []histDay
	DayAction           string
	Token               string
	Before              string
	Older, Newer        htmltemplate.URL
	ConfirmHost         string
	Cancel, HostRemove  htmltemplate.URL
}

// historyPage builds about:history. Query parameters:
//
//	q       search terms (URL or title)
//	host    only pages on this host and its subdomains
//	before  paging cursor: rows older than this Unix time in ms
//	op      an action (needs token, from an internal page):
//	        remove&url=U&day=D   visits of U on local day D (2006-01-02)
//	        delday&day=D         day D (only the matching rows in a q/host view)
//	        delsel&sel=N…        rows N of the page that issued the token
//	        confirmhost&host=H   asks to confirm delhost
//	        delhost&host=H       every visit to H and its subdomains
//	delete=U  (older links) every visit of U; needs token
func (p *Page) historyPage(q url.Values, action func() bool) string {
	d := historyData{Title: "History", Q: clipUTF8(strings.TrimSpace(q.Get("q")), maxQueryLen), Host: normHost(q.Get("host"))}
	var before time.Time
	if ms, err := strconv.ParseInt(q.Get("before"), 10, 64); err == nil && ms > 0 && ms < 1<<50 {
		before = time.UnixMilli(ms)
		d.Before, d.Paged = strconv.FormatInt(ms, 10), true
	}
	prof := p.cfg.Profile
	if prof == nil {
		d.NoProfile = true
		return renderInternal("history", d)
	}
	h := prof.History()
	const expired = "This link has expired; nothing was removed."
	op := q.Get("op")
	if del := q.Get("delete"); del != "" && op == "" {
		op = "delete"
	}
	switch op {
	case "delete":
		if del := q.Get("delete"); action() {
			h.Delete(del)
			d.Msg = "Removed " + displayTitle("", displayURL(del)) + " from history."
		} else {
			d.Msg = expired
		}
	case "remove":
		u := q.Get("url")
		from, to, ok := dayBounds(q.Get("day"))
		switch {
		case !action():
			d.Msg = expired
		case !ok || u == "":
			d.Msg = "Nothing was removed."
		case h.DeleteVisits(u, from, to):
			d.Msg = "Removed " + displayURL(u) + " (" + from.Format("January 2, 2006") + ") from history."
		default:
			d.Msg = "That entry was already removed."
		}
	case "delday":
		from, to, ok := dayBounds(q.Get("day"))
		switch {
		case !action():
			d.Msg = expired
		case !ok:
			d.Msg = "Nothing was removed."
		case d.Q == "" && d.Host == "":
			if h.DeleteVisits("", from, to) {
				d.Msg = "Removed the history of " + from.Format("Monday, January 2, 2006") + "."
			} else {
				d.Msg = "Nothing was removed."
			}
		default:
			rows := collectHistory(h, d.Q, d.Host, to, from, profile.MaxVisitRanges, nil)
			rs := make([]profile.VisitRange, 0, len(rows))
			for _, v := range rows {
				rs = append(rs, profile.VisitRange{URL: v.URL, From: from, To: to})
			}
			n := h.DeleteVisitRanges(rs)
			d.Msg = fmt.Sprintf("Removed %d matching entries of %s.", len(rows), from.Format("Monday, January 2, 2006"))
			if n == 0 {
				d.Msg = "Nothing was removed."
			}
		}
	case "delsel":
		tok := q.Get("token")
		if !action() {
			d.Msg = expired
			break
		}
		rows := takeHistorySel(tok)
		var rs []profile.VisitRange
		for _, s := range q["sel"] {
			if i, err := strconv.Atoi(s); err == nil && i >= 0 && i < len(rows) && len(rs) < profile.MaxVisitRanges {
				rs = append(rs, rows[i])
			}
		}
		if len(rs) == 0 {
			d.Msg = "Nothing was selected."
		} else {
			h.DeleteVisitRanges(rs)
			d.Msg = fmt.Sprintf("Removed %d selected entries from history.", len(rs))
		}
	case "confirmhost":
		if host := normHost(q.Get("host")); action() && host != "" {
			d.ConfirmHost = host
		} else {
			d.Msg = expired
		}
	case "delhost":
		if host := normHost(q.Get("host")); action() && host != "" {
			n := h.DeleteHost(host)
			d.Msg = fmt.Sprintf("Removed %d visits to %s from history.", n, host)
		} else {
			d.Msg = expired
		}
	}

	visits := collectHistory(h, d.Q, d.Host, before, time.Time{}, historyPageRows+1, shownBefore(h, d.Q, d.Host, before))
	more := len(visits) > historyPageRows
	if more {
		visits = visits[:historyPageRows]
	}
	d.Token = newActionToken()
	view := url.Values{}
	if d.Q != "" {
		view.Set("q", d.Q)
	}
	if d.Host != "" {
		view.Set("host", d.Host)
	}
	d.Cancel = aboutLink("history", view)
	if d.Host != "" && d.ConfirmHost == "" {
		d.HostRemove = aboutLink("history", url.Values{"op": {"confirmhost"}, "host": {d.Host}, "token": {d.Token}})
	}
	if d.Before != "" {
		d.Newer = aboutLink("history", view)
	}
	if more {
		v := cloneValues(view)
		v.Set("before", strconv.FormatInt(visits[len(visits)-1].Time.UnixMilli(), 10))
		d.Older = aboutLink("history", v)
	}
	act := func(extra url.Values) htmltemplate.URL {
		v := cloneValues(view)
		if d.Before != "" {
			v.Set("before", d.Before)
		}
		for k, x := range extra {
			v[k] = x
		}
		v.Set("token", d.Token)
		return aboutLink("history", v)
	}
	d.DayAction = "Delete this day"
	if d.Q != "" || d.Host != "" {
		d.DayAction = "Delete these entries of this day"
	}
	now := time.Now()
	sels := make([]profile.VisitRange, 0, len(visits))
	for _, v := range visits {
		t := v.Time.Local()
		day := t.Format("2006-01-02")
		if len(d.Days) == 0 || d.Days[len(d.Days)-1].Label != historyDayLabel(t, now) {
			d.Days = append(d.Days, histDay{Label: historyDayLabel(t, now), Delete: act(url.Values{"op": {"delday"}, "day": {day}})})
		}
		r := histRow{Time: t.Format("15:04"), Title: displayTitle(v.Title, displayURL(v.URL)), URL: displayURL(v.URL),
			Link: safeLink(v.URL), Sel: len(sels)}
		if host := profile.URLHost(v.URL); host != "" && host != d.Host && normHost(host) == host {
			r.HostLink = aboutLink("history", url.Values{"host": {host}})
		}
		r.Remove = act(url.Values{"op": {"remove"}, "url": {v.URL}, "day": {day}})
		from, to, _ := dayBounds(day)
		sels = append(sels, profile.VisitRange{URL: v.URL, From: from, To: to})
		dd := &d.Days[len(d.Days)-1]
		dd.Rows = append(dd.Rows, r)
	}
	rememberHistorySel(d.Token, sels)
	return renderInternal("history", d)
}

// ---- about:bookmarks ----

// Bounds of the bookmarks page.
const (
	bookmarkPageRows   = 500  // rows of a folder per page
	maxBookmarkResults = 500  // search results
	maxFolderList      = 2000 // folders in the tree and the folder picker
	maxBookmarkInput   = 8 << 10
)

type bmTreeItem struct {
	Title  string
	Indent int
	Link   htmltemplate.URL
	Cur    bool
}

type bmCrumb struct {
	Title string
	Link  htmltemplate.URL
}

type bmOption struct {
	ID    int64
	Label string
	Sel   bool
}

type bmRow struct {
	ID                  int64
	Folder, Editing     bool
	Title, URL, Path    string
	Link, PathLink      htmltemplate.URL
	Edit, Del, Up, Down htmltemplate.URL
	Options             []bmOption
}

type bookmarksData struct {
	Title, Q, Msg, Warn string
	NoProfile, Private  bool
	Searching           bool
	Tree                []bmTreeItem
	TreeTruncated       bool
	Crumbs              []bmCrumb
	Folder              int64
	Start               int
	Rows                []bmRow
	Prev, Next, Self    htmltemplate.URL
	Range               string
	Token               string
	ConfirmDel          *bmRow
	ConfirmCount        int
	ImportPath          string
	ExportDir           string
}

// bookmarksPage builds about:bookmarks. Query parameters:
//
//	folder  folder ID to show (default: the bookmarks bar)
//	start   first row of the folder (paging)
//	q       search all bookmarks (results show their folder)
//	edit    ID of the row to show as an edit form
//	op      an action (needs token, from an internal page):
//	        save&id=&title=&url=&parent=  edit a bookmark or folder
//	        delete&id=[&confirm=1]        a non-empty folder asks first
//	        up&id= / down&id=             move within its folder
//	        newfolder&folder=&title=      create a folder
//	        add&folder=&url=&title=       bookmark a page
//	        import&path=                  import a Netscape bookmark file
//	        export                        write bookmarks_YYYY_MM_DD.html
//	                                      to the download folder
//	remove=ID  (older links) delete; needs token
func (p *Page) bookmarksPage(q url.Values, action func() bool) string {
	d := bookmarksData{Title: "Bookmarks", Q: clipUTF8(strings.TrimSpace(q.Get("q")), maxQueryLen)}
	prof := p.cfg.Profile
	if prof == nil {
		d.NoProfile = true
		return renderInternal("bookmarks", d)
	}
	bm := prof.Bookmarks()
	d.Private = prof.InMemory()
	d.Searching = d.Q != ""
	d.Folder = profile.BarFolderID
	if id, err := strconv.ParseInt(q.Get("folder"), 10, 64); err == nil {
		if f, ok := bm.Get(id); ok && f.Folder {
			d.Folder = id
		}
	}
	if s, err := strconv.Atoi(q.Get("start")); err == nil && s > 0 && s <= profile.MaxBookmarks {
		d.Start = s
	}
	formID := func() (profile.Bookmark, bool) {
		id, err := strconv.ParseInt(q.Get("id"), 10, 64)
		if err != nil {
			return profile.Bookmark{}, false
		}
		return bm.Get(id)
	}
	const expired = "This page has expired; nothing was changed. Please try again."
	op := q.Get("op")
	if rm := q.Get("remove"); rm != "" && op == "" {
		op = "delete"
		q = cloneValues(q)
		q.Set("id", rm)
		q.Set("confirm", "1")
	}
	if op != "" && !action() {
		d.Warn = expired
		op = ""
	}
	switch op {
	case "save":
		b, ok := formID()
		if !ok || b.Parent == 0 {
			d.Warn = "That bookmark no longer exists."
			break
		}
		title := clipUTF8(strings.TrimSpace(q.Get("title")), maxBookmarkInput)
		u := strings.TrimSpace(q.Get("url"))
		if !b.Folder && u != b.URL && (len(u) > maxBookmarkInput || safeLink(u) == "") {
			d.Warn = "Enter an http, https or file URL."
			break
		}
		if err := bm.Update(b.ID, u, title); err != nil {
			d.Warn = "Could not save: " + bookmarkErr(err)
			break
		}
		if par, err := strconv.ParseInt(q.Get("parent"), 10, 64); err == nil && par != b.Parent {
			if err := bm.Move(b.ID, par, -1); err != nil {
				d.Warn = "Saved, but could not move: " + bookmarkErr(err)
				break
			}
			d.Msg = "Saved and moved to " + bm.Path(par) + "."
			break
		}
		d.Msg = "Saved."
	case "delete":
		b, ok := formID()
		if !ok || b.Parent == 0 {
			d.Warn = "That bookmark no longer exists."
			break
		}
		if b.Folder && q.Get("confirm") != "1" {
			if n := countBookmarkTree(bm, b.ID); n > 0 {
				d.ConfirmDel = &bmRow{ID: b.ID, Title: displayTitle(b.Title, "")}
				d.ConfirmCount = n
				break
			}
		}
		if bm.Remove(b.ID) {
			if b.Folder {
				d.Msg = "Deleted the folder “" + displayTitle(b.Title, "") + "”."
			} else {
				d.Msg = "Deleted “" + displayTitle(b.Title, displayURL(b.URL)) + "”."
			}
			if _, ok := bm.Get(d.Folder); !ok {
				d.Folder = b.Parent
			}
		}
	case "up", "down":
		b, ok := formID()
		if !ok || b.Parent == 0 {
			break
		}
		kids := bm.Children(b.Parent)
		i := 0
		for i < len(kids) && kids[i].ID != b.ID {
			i++
		}
		if op == "up" && i > 0 {
			_ = bm.Move(b.ID, b.Parent, i-1)
		} else if op == "down" && i+1 < len(kids) {
			_ = bm.Move(b.ID, b.Parent, i+1)
		}
	case "newfolder":
		title := clipUTF8(strings.TrimSpace(q.Get("title")), maxBookmarkInput)
		if title == "" {
			d.Warn = "Enter a folder name."
		} else if _, err := bm.AddFolder(d.Folder, -1, title); err != nil {
			d.Warn = "Could not create the folder: " + bookmarkErr(err)
		} else {
			d.Msg = "Created the folder “" + displayTitle(title, "") + "”."
		}
	case "add":
		u := strings.TrimSpace(q.Get("url"))
		title := clipUTF8(strings.TrimSpace(q.Get("title")), maxBookmarkInput)
		if len(u) > maxBookmarkInput || safeLink(u) == "" {
			d.Warn = "Enter an http, https or file URL."
		} else if _, err := bm.AddIn(d.Folder, -1, u, title); err != nil {
			d.Warn = "Could not add the bookmark: " + bookmarkErr(err)
		} else {
			d.Msg = "Bookmarked " + displayTitle(title, displayURL(u)) + "."
		}
	case "import":
		path := strings.TrimSpace(q.Get("path"))
		st, err := importBookmarksFile(bm, path)
		if err != nil {
			d.Warn = "Could not import: " + err.Error()
			d.ImportPath = clipUTF8(path, 4096)
			break
		}
		d.Msg = fmt.Sprintf("Imported %d bookmarks and %d folders", st.Bookmarks, st.Folders)
		if st.Skipped > 0 {
			d.Msg += fmt.Sprintf(" (%d entries skipped)", st.Skipped)
		}
		d.Msg += "."
		if st.Folder != 0 {
			d.Folder, d.Start, d.Q, d.Searching = st.Folder, 0, "", false
		}
	case "export":
		path, err := exportBookmarksFile(prof, time.Now())
		if err != nil {
			d.Warn = "Could not export: " + err.Error()
		} else {
			d.Msg = "Exported all bookmarks to " + path + "."
		}
	}
	d.ExportDir, _ = bookmarkExportDir(prof, false)

	d.Token = newActionToken()
	view := url.Values{}
	if d.Searching {
		view.Set("q", d.Q)
	} else {
		view.Set("folder", strconv.FormatInt(d.Folder, 10))
		if d.Start > 0 {
			view.Set("start", strconv.Itoa(d.Start))
		}
	}
	d.Self = aboutLink("bookmarks", view)
	act := func(op string, id int64) htmltemplate.URL {
		v := cloneValues(view)
		v.Set("op", op)
		v.Set("id", strconv.FormatInt(id, 10))
		v.Set("token", d.Token)
		return aboutLink("bookmarks", v)
	}
	folderLink := func(id int64) htmltemplate.URL {
		return aboutLink("bookmarks", url.Values{"folder": {strconv.FormatInt(id, 10)}})
	}

	folders := bm.Folders()
	for _, f := range folders {
		if len(d.Tree) >= maxFolderList {
			d.TreeTruncated = true
			break
		}
		d.Tree = append(d.Tree, bmTreeItem{Title: displayTitle(f.Title, "Folder"), Indent: 8 + 14*min(f.Depth, profile.MaxBookmarkDepth),
			Link: folderLink(f.ID), Cur: !d.Searching && f.ID == d.Folder})
	}

	var items []profile.Bookmark
	total := 0 // rows of the folder
	if d.Searching {
		items = bm.Search(d.Q, maxBookmarkResults+1)
		if len(items) > maxBookmarkResults {
			items = items[:maxBookmarkResults]
			d.Range = fmt.Sprintf("Showing the first %d results.", maxBookmarkResults)
		}
	} else {
		for id, n := d.Folder, 0; id != 0 && n <= profile.MaxBookmarkDepth+1; n++ {
			f, ok := bm.Get(id)
			if !ok {
				break
			}
			d.Crumbs = append([]bmCrumb{{Title: displayTitle(f.Title, "Folder"), Link: folderLink(f.ID)}}, d.Crumbs...)
			id = f.Parent
		}
		all := bm.Children(d.Folder)
		if d.Start >= len(all) {
			d.Start = 0
		}
		end := min(len(all), d.Start+bookmarkPageRows)
		items = all[d.Start:end]
		if d.Start > 0 || end < len(all) {
			d.Range = fmt.Sprintf("%d–%d of %d", d.Start+1, end, len(all))
			fl := strconv.FormatInt(d.Folder, 10)
			if d.Start > 0 {
				d.Prev = aboutLink("bookmarks", url.Values{"folder": {fl}, "start": {strconv.Itoa(max(0, d.Start-bookmarkPageRows))}})
			}
			if end < len(all) {
				d.Next = aboutLink("bookmarks", url.Values{"folder": {fl}, "start": {strconv.Itoa(end)}})
			}
		}
		total = len(all)
	}
	editID, _ := strconv.ParseInt(q.Get("edit"), 10, 64)
	for i, b := range items {
		r := bmRow{ID: b.ID, Folder: b.Folder}
		if b.Folder {
			r.Title = displayTitle(b.Title, "Folder")
			r.Link = folderLink(b.ID)
		} else {
			r.Title = displayTitle(b.Title, displayURL(b.URL))
			r.URL = displayURL(b.URL)
			r.Link = safeLink(b.URL)
		}
		if d.Searching {
			r.Path = bm.Path(b.Parent)
			r.PathLink = folderLink(b.Parent)
		}
		ev := cloneValues(view)
		ev.Set("edit", strconv.FormatInt(b.ID, 10))
		r.Edit = htmltemplate.URL(string(aboutLink("bookmarks", ev)) + "#b" + strconv.FormatInt(b.ID, 10))
		r.Del = act("delete", b.ID)
		if !d.Searching {
			idx := d.Start + i
			if idx > 0 {
				r.Up = act("up", b.ID)
			}
			if idx+1 < total {
				r.Down = act("down", b.ID)
			}
		}
		if b.ID == editID && editID != 0 {
			r.Editing = true
			r.Title = clipUTF8(b.Title, maxBookmarkInput)
			if !b.Folder {
				r.URL = b.URL
			}
			r.Options = folderOptions(folders, b)
		}
		d.Rows = append(d.Rows, r)
	}
	return renderInternal("bookmarks", d)
}

// folderOptions lists the folders b can be moved to (not b itself or a
// folder inside it), its current folder selected.
func folderOptions(folders []profile.FolderInfo, b profile.Bookmark) []bmOption {
	var out []bmOption
	skipDepth := -1
	for _, f := range folders {
		if skipDepth >= 0 {
			if f.Depth > skipDepth {
				continue
			}
			skipDepth = -1
		}
		if b.Folder && f.ID == b.ID {
			skipDepth = f.Depth
			continue
		}
		if len(out) >= maxFolderList && f.ID != b.Parent {
			continue
		}
		label := strings.Repeat("\u00a0\u00a0\u00a0", min(f.Depth, profile.MaxBookmarkDepth)) + displayTitle(f.Title, "Folder")
		out = append(out, bmOption{ID: f.ID, Label: label, Sel: f.ID == b.Parent})
	}
	return out
}

// countBookmarkTree counts the bookmarks and folders inside folder id.
func countBookmarkTree(bm *profile.Bookmarks, id int64) int {
	in := map[int64]bool{id: true}
	n := 0
	// the list is in tree order only within siblings: repeat until stable
	// (bounded by the depth limit)
	all := bm.All()
	for changed, pass := true, 0; changed && pass <= profile.MaxBookmarkDepth+2; pass++ {
		changed = false
		for _, x := range all {
			if !in[x.ID] && in[x.Parent] {
				in[x.ID] = true
				n++
				changed = true
			}
		}
	}
	return n
}

func bookmarkErr(err error) string {
	return strings.TrimPrefix(err.Error(), "profile: ")
}

// expandUserPath expands a leading ~ to the home directory.
func expandUserPath(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~"+string(filepath.Separator)) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

// importBookmarksFile imports the Netscape bookmark file at path (a
// regular file, at most profile.MaxImportBytes).
func importBookmarksFile(bm *profile.Bookmarks, path string) (profile.ImportStats, error) {
	path = expandUserPath(path)
	if path == "" || len(path) > 4096 || strings.ContainsRune(path, 0) || !filepath.IsAbs(path) {
		return profile.ImportStats{}, errors.New("enter the full path of the bookmarks file, e.g. ~/bookmarks.html")
	}
	// check before opening: opening a FIFO or device could block or have
	// side effects
	st, err := os.Stat(path)
	if err != nil {
		return profile.ImportStats{}, err
	}
	if !st.Mode().IsRegular() {
		return profile.ImportStats{}, errors.New(path + " is not a regular file")
	}
	if st.Size() > profile.MaxImportBytes {
		return profile.ImportStats{}, errors.New("the file is too large")
	}
	f, err := os.Open(path)
	if err != nil {
		return profile.ImportStats{}, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return profile.ImportStats{}, errors.New(path + " is not a regular file")
	}
	stats, err := bm.ImportHTML(io.LimitReader(f, profile.MaxImportBytes+1))
	if errors.Is(err, profile.ErrImportTooLarge) {
		return stats, errors.New("the file is too large")
	}
	if err != nil {
		return stats, errors.New(bookmarkErr(err))
	}
	return stats, nil
}

// bookmarkExportDir is the download folder (the DownloadDir setting, else
// the OS Downloads folder); create makes it if it does not exist.
func bookmarkExportDir(prof *profile.Profile, create bool) (string, error) {
	dir := ""
	if ps := prof.Prefs(); ps != nil {
		dir = ps.Get().DownloadDir
	}
	if dir == "" {
		dir = download.DefaultDir()
	}
	if dir == "" || !filepath.IsAbs(dir) || strings.ContainsRune(dir, 0) {
		return "", errors.New("no download folder is set (Settings › Downloads)")
	}
	dir = filepath.Clean(dir)
	if create {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			return "", errors.New(dir + " is not a folder")
		}
	}
	return dir, nil
}

// exportBookmarksFile writes all bookmarks to bookmarks_YYYY_MM_DD.html in
// the download folder, never replacing an existing file (" (1)", " (2)"…
// are added), and returns its path.
func exportBookmarksFile(prof *profile.Profile, now time.Time) (string, error) {
	dir, err := bookmarkExportDir(prof, true)
	if err != nil {
		return "", err
	}
	base := "bookmarks_" + now.Format("2006_01_02")
	for i := 0; i < 1000; i++ {
		name := base + ".html"
		if i > 0 {
			name = fmt.Sprintf("%s (%d).html", base, i)
		}
		path := filepath.Join(dir, name)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		werr := prof.Bookmarks().ExportHTML(f)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			os.Remove(path) // our own partial file
			return "", werr
		}
		return path, nil
	}
	return "", errors.New("too many exported files in " + dir)
}

// settingsPage, the about:settings sections and clearKinds are in
// settings_sections.go.
