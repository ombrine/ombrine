package engine

import (
	"bytes"
	htmltemplate "html/template"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"browser/contentblock"
)

// Content-blocking internal pages: about:blocked (a tab's request log,
// with the rule and list that decided each request) and the "My
// filters" section of about:settings (the user's own rules, checked line
// by line, applied live). Both act only through the internal page
// channel (internalchannel.go).

func init() {
	channelPages["blocked"] = (*Page).blockedPage
	viewKeys["blocked"] = map[string]bool{"page": true, "show": true}
	RegisterSettingsSection(SettingsSection{ID: "my-filters", Title: "My filters", Group: "Privacy and security", Order: 255,
		Render: renderMyFilters, Action: myFiltersAction})
}

// ContentBlockLogID returns the request log ID of the current document
// (about:blocked?page=ID), 0 if it has none. Goroutine-safe.
func (p *Page) ContentBlockLogID() uint64 {
	ds := p.running.Load()
	if ds == nil || ds.cb.page == nil {
		return 0
	}
	return ds.cb.page.ID()
}

// cbSafeText makes list- or page-chosen text safe to show: control and
// bidi formatting characters go, the length is bounded. (HTML escaping
// is html/template's.)
func cbSafeText(s string, max int) string {
	if len(s) > max {
		s = truncateUTF8(s, max)
	}
	clean := true
	for _, r := range s {
		if cbUnsafeRune(r) {
			clean = false
			break
		}
	}
	if clean && utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if r == utf8.RuneError {
			r = '\uFFFD'
		}
		if !cbUnsafeRune(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func cbUnsafeRune(r rune) bool {
	switch {
	case unicode.IsControl(r):
		return true
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069, r == 0x200E, r == 0x200F, r == 0x061C:
		return true // bidi embeddings, overrides, isolates, marks
	}
	return unicode.Is(unicode.Cf, r) && r != 0x200D // zero-width formatting (ZWJ kept for emoji)
}

const maxBlockedRows = 500

type blockedRow struct {
	Time, URL, Type, Action, Class, Rule, List, Detail, Frame string
}

var blockedTemplate = htmltemplate.Must(htmltemplate.New("blocked").Parse(`<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>Request log</title><style>` + internalCSS + `
table.log{border-collapse:collapse;width:100%;font-size:13px;table-layout:fixed}
table.log th{text-align:left;color:#555;font-weight:normal;border-bottom:1px solid #ccc;padding:4px 6px}
table.log td{border-bottom:1px solid #eee;padding:4px 6px;vertical-align:top;word-break:break-all}
table.log .t{width:64px}
table.log .k{width:70px}
table.log .a{width:150px}
table.log td.t{color:#777}
table.log td.k{color:#555}
table.log td.a{font-weight:bold}
table.log tr.blocked td.a,table.log tr.redirected td.a{color:#c5221f}
table.log tr.exception td.a{color:#137333}
table.log tr.params td.a{color:#b06000}
table.log tr.off td.a{color:#777;font-weight:normal}
table.log code{font-size:12px;background:#f1f3f4;padding:0 3px}
table.log .d{color:#555;font-size:12px}
.tools{display:flex;gap:16px;align-items:center;margin:10px 0;color:#555;font-size:13px}
@media (prefers-color-scheme: dark){:root table.log code{background:#3c4043}}
</style></head><body>
<header><h1>Request log</h1><nav><a href="about:settings#content-blocking">Content blocking settings</a></nav></header>
<main>
{{if .None}}<p class="note">{{.None}}</p>{{else}}
<p>Requests of <b>{{.Host}}</b>{{if .Off}} (content blocking is off for this site){{end}}: {{.Total}} logged, {{.Blocked}} blocked.</p>
<div class="tools"><form action="about:blocked" method="get" data-apply="change" class="inl"><input type="hidden" name="op" value="view"><input type="hidden" name="page" value="{{.ID}}">
Show <select name="show"><option value="all"{{if eq .Show "all"}} selected{{end}}>all requests</option><option value="blocked"{{if eq .Show "blocked"}} selected{{end}}>blocked and modified</option><option value="allowed"{{if eq .Show "allowed"}} selected{{end}}>allowed</option></select></form>
<form action="about:blocked" method="get" class="inl"><input type="hidden" name="op" value="refresh"><input type="hidden" name="page" value="{{.ID}}"><input type="hidden" name="show" value="{{.Show}}"><button type="submit" class="link">Refresh</button></form>
{{if .Truncated}}<span>(latest {{len .Rows}} shown)</span>{{end}}</div>
<table class="log"><tr><th class="t">Time</th><th class="k">Type</th><th class="a">Result</th><th>Request</th></tr>
{{range .Rows}}<tr class="{{.Class}}"><td class="t">{{.Time}}</td><td class="k">{{.Type}}</td><td class="a">{{.Action}}</td><td>{{.URL}}{{if .Rule}}<div class="d">Rule <code>{{.Rule}}</code>{{if .List}} from {{.List}}{{end}}</div>{{end}}{{if .Detail}}<div class="d">{{.Detail}}</div>{{end}}{{if .Frame}}<div class="d">from a frame of {{.Frame}}</div>{{end}}</td></tr>
{{else}}<tr><td colspan="4" class="note">No requests.</td></tr>{{end}}
</table>{{end}}
</main></body></html>`))

// blockedPage builds about:blocked?page=ID[&show=all|blocked|allowed].
func (p *Page) blockedPage(q url.Values, ic *ipCtx) string {
	d := map[string]any{"Show": "all"}
	switch s := q.Get("show"); s {
	case "blocked", "allowed":
		d["Show"] = s
	}
	if ic.Action && (q.Get("op") == "view" || q.Get("op") == "refresh") {
		ic.NewURL = "about:blocked?page=" + url.QueryEscape(q.Get("page")) + "&show=" + d["Show"].(string)
	}
	svc := p.contentBlocker()
	id, _ := strconv.ParseUint(q.Get("page"), 10, 64)
	var pg *contentblock.Page
	if svc != nil && id != 0 {
		pg = svc.PageByID(id)
	}
	switch {
	case svc == nil:
		d["None"] = "Content blocking is not available in this window."
	case pg == nil:
		d["None"] = "This page's requests are no longer logged. Open the request log from the shield button of the tab."
	}
	if pg != nil {
		show := d["Show"].(string)
		entries, total := pg.Log()
		d["ID"], d["Host"], d["Off"], d["Total"], d["Blocked"] = id, cbSafeText(pg.Host(), 256), !pg.Enabled(), total, pg.Blocked()
		var rows []blockedRow
		for i := len(entries) - 1; i >= 0; i-- { // newest first
			e := entries[i]
			blocked := e.Action == contentblock.ActionBlocked || e.Action == contentblock.ActionRedirected || e.Action == contentblock.ActionParamsRemoved
			if show == "blocked" && !blocked || show == "allowed" && blocked {
				continue
			}
			if len(rows) >= maxBlockedRows {
				d["Truncated"] = true
				break
			}
			r := blockedRow{Time: e.Time.Format("15:04:05"), URL: cbSafeText(e.URL, 2048), Type: e.Type.String(),
				Action: e.Action.String(), Rule: cbSafeText(e.Rule, 512), List: cbSafeText(contentblock.ListName(e.List), 128)}
			switch e.Action {
			case contentblock.ActionBlocked:
				r.Class = "blocked"
			case contentblock.ActionRedirected:
				r.Class, r.Detail = "redirected", "answered with the built-in "+e.Redirect
			case contentblock.ActionException:
				r.Class = "exception"
			case contentblock.ActionParamsRemoved:
				r.Class, r.Detail = "params", "requested as "+cbSafeText(e.NewURL, 2048)
			case contentblock.ActionNotFiltered:
				r.Class = "off"
			}
			if e.Frame != "" && e.Frame != pg.Host() {
				r.Frame = cbSafeText(e.Frame, 256)
			}
			rows = append(rows, r)
		}
		d["Rows"] = rows
	}
	var buf bytes.Buffer
	if err := blockedTemplate.Execute(&buf, d); err != nil {
		return errorPageHTML("about:blocked", err)
	}
	return buf.String()
}

// The "My filters" section.

var myFiltersTemplates = htmltemplate.Must(htmltemplate.Must(settingsTemplates.Clone()).Parse(`
{{define "s-myfilters"}}<form action="about:settings" method="get">{{.C.Hidden}}<input type="hidden" name="op" value="save">
<p class="desc">Your own rules, one per line, in the filter list syntax: <code>||ads.example^</code> blocks a server, <code>example.com##.banner</code> hides elements, <code>@@||example.com^</code> allows a site, <code>! text</code> is a comment. They apply at once, after the lists, in every window.</p>
<textarea name="rules" rows="12" spellcheck="false" style="width:100%;box-sizing:border-box;font-family:monospace;font-size:13px">{{.Text}}</textarea>
<div class="btns"><input type="submit" value="Apply changes"></div></form>
{{if .Issues}}<style>table.myf tr.err td{color:#c5221f}table.myf tr.err td code{background:#fce8e6}table.myf tr.uns td{color:#b06000}table.myf tr.uns td code{background:#fef7e0}
@media (prefers-color-scheme: dark){:root table.myf tr.err td{color:#f28b82}:root table.myf tr.err td code{background:#5c2b29}:root table.myf tr.uns td{color:#fdd663}:root table.myf tr.uns td code{background:#594a19}}</style>
<table class="sites myf" style="margin-top:8px;font-size:13px"><tr><th>Line</th><th>Rule</th><th>Status</th></tr>
{{range .Issues}}<tr class="{{.Class}}"><td>{{.Line}}</td><td><code>{{.Text}}</code></td><td>{{.Msg}}</td></tr>{{end}}</table>
{{if .More}}<p class="desc">{{.More}}</p>{{end}}{{end}}
<p class="desc">{{.Summary}}</p>{{end}}
`))

type myFilterLine struct {
	Line             int
	Text, Msg, Class string
}

const maxMyFilterRows = 300

func renderMyFilters(c *SettingsContext) htmltemplate.HTML {
	svc := c.ContentBlocker
	if svc == nil {
		return execSettings("s-placeholder", "Content blocking is not available in this window.")
	}
	text := svc.UserRules()
	issues := contentblock.CheckRules(text)
	var rows []myFilterLine
	nOK, nBad, nUns, more := 0, 0, 0, 0
	for _, is := range issues {
		var cls, msg string
		switch is.Status {
		case contentblock.RuleOK:
			nOK++
			continue
		case contentblock.RuleComment:
			continue
		case contentblock.RuleUnsupported:
			nUns++
			cls, msg = "uns", "Not supported: "+is.Message
		default:
			nBad++
			cls, msg = "err", "Error: "+is.Message
		}
		if len(rows) >= maxMyFilterRows {
			more++
			continue
		}
		rows = append(rows, myFilterLine{Line: is.Line, Text: cbSafeText(is.Text, 300), Msg: msg, Class: cls})
	}
	sum := strconv.Itoa(nOK) + " rules in use"
	if nBad > 0 {
		sum += ", " + strconv.Itoa(nBad) + " with errors (skipped)"
	}
	if nUns > 0 {
		sum += ", " + strconv.Itoa(nUns) + " unsupported (skipped)"
	}
	sum += "."
	if c.Prefs != nil && !c.Prefs.Get().ContentBlocking {
		sum += " Content blocking is off: the rules apply when it is turned on."
	}
	if svc.Status().Storage == "read-only" {
		sum += " Private window: your filters are used read-only; changes cannot be saved here."
	}
	moreText := ""
	if more > 0 {
		moreText = strconv.Itoa(more) + " more lines with problems are not listed."
	}
	var buf bytes.Buffer
	if err := myFiltersTemplates.ExecuteTemplate(&buf, "s-myfilters", map[string]any{"C": c, "Text": text, "Issues": rows,
		"More": moreText, "Summary": sum}); err != nil {
		return htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(err.Error()) + `</p>`)
	}
	return htmltemplate.HTML(buf.String())
}

func myFiltersAction(c *SettingsContext, f url.Values) string {
	svc := c.ContentBlocker
	if svc == nil || f.Get("op") != "save" {
		return ""
	}
	if err := svc.SetUserRules(f.Get("rules")); err != nil {
		return "Your filters were not saved: " + err.Error()
	}
	bad := 0
	for _, is := range contentblock.CheckRules(svc.UserRules()) {
		if is.Status == contentblock.RuleError {
			bad++
		}
	}
	if bad > 0 {
		return "Saved. " + strconv.Itoa(bad) + " lines have errors and are skipped (marked below)."
	}
	return "Saved. Your filters apply to pages from now on."
}
