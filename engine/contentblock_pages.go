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
	"browser/internal/i18n"
)

// Content-blocking internal pages: about:blocked (a tab's request log,
// with the rule and list that decided each request) and the "My
// filters" section of about:settings (the user's own rules, checked line
// by line, applied live). Both act only through the internal page
// channel (internalchannel.go).

func init() {
	channelPages["blocked"] = (*Page).blockedPage
	viewKeys["blocked"] = map[string]bool{"page": true, "show": true}
	RegisterSettingsSection(SettingsSection{ID: "my-filters", Title: "My filters", TitleMsg: i18n.M("settings.section.my_filters", "My filters"), Group: "Privacy and security", Order: 255,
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
	// Allow and Disable are the My filters rules the row offers
	// (contentblock.AllowRuleFor, DisableRule; "": none)
	Allow, Disable string
}

var blockedTemplate = htmltemplate.Must(htmltemplate.New("blocked").Funcs(i18n.Funcs()).Parse(`<!DOCTYPE html>
<html lang="{{Lang}}"><head><meta charset="utf-8"><title>{{T "contentblock_pages.title" "Request log"}}</title><style>` + internalCSS + `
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
table.log .fix{display:flex;gap:14px;margin-top:2px}
table.log .fix button.link{font-size:12px}
p.msg{background:#e6f4ea;color:#137333;padding:6px 10px;border-radius:4px}
@media (prefers-color-scheme: dark){:root p.msg{background:#1e3a2a;color:#81c995}}
.tools{display:flex;gap:16px;align-items:center;margin:10px 0;color:#555;font-size:13px}
@media (prefers-color-scheme: dark){:root table.log code{background:#3c4043}}
</style></head><body>
<header><h1>{{T "contentblock_pages.title" "Request log"}}</h1><nav><a href="about:settings#content-blocking">{{T "contentblock_pages.settings_link" "Content blocking settings"}}</a></nav></header>
<main>
{{if .Msg}}<p class="msg" role="status">{{.Msg}}</p>{{end}}
{{if .None}}<p class="note">{{.None}}</p>{{else}}
<p>{{.Summary}}</p>
{{if .ScriptletSummary}}<p class="d">{{.ScriptletSummary}}</p>{{end}}
<div class="tools"><form action="about:blocked" method="get" data-apply="change" class="inl"><input type="hidden" name="op" value="view"><input type="hidden" name="page" value="{{.ID}}">
{{T "contentblock_pages.show" "Show"}} <select name="show"><option value="all"{{if eq .Show "all"}} selected{{end}}>{{T "contentblock_pages.show_all" "all requests"}}</option><option value="blocked"{{if eq .Show "blocked"}} selected{{end}}>{{T "contentblock_pages.show_blocked" "blocked and modified"}}</option><option value="allowed"{{if eq .Show "allowed"}} selected{{end}}>{{T "contentblock_pages.show_allowed" "allowed"}}</option></select></form>
<form action="about:blocked" method="get" class="inl"><input type="hidden" name="op" value="refresh"><input type="hidden" name="page" value="{{.ID}}"><input type="hidden" name="show" value="{{.Show}}"><button type="submit" class="link">{{T "contentblock_pages.refresh" "Refresh"}}</button></form>
{{if .Truncated}}<span>{{T "contentblock_pages.truncated" "(latest {n} shown)" "n" (len .Rows)}}</span>{{end}}</div>
<table class="log"><tr><th class="t">{{T "contentblock_pages.time" "Time"}}</th><th class="k">{{T "contentblock_pages.type" "Type"}}</th><th class="a">{{T "contentblock_pages.result" "Result"}}</th><th>{{T "contentblock_pages.request" "Request"}}</th></tr>
{{range .Rows}}<tr class="{{.Class}}"><td class="t">{{.Time}}</td><td class="k">{{.Type}}</td><td class="a">{{.Action}}</td><td>{{.URL}}{{if .Rule}}<div class="d">{{T "contentblock_pages.rule" "Rule"}} <code>{{.Rule}}</code>{{if .List}} {{T "contentblock_pages.rule_from" "from {list}" "list" .List}}{{end}}</div>{{end}}{{if .Detail}}<div class="d">{{.Detail}}</div>{{end}}{{if .Frame}}<div class="d">{{T "contentblock_pages.frame" "from a frame of {host}" "host" .Frame}}</div>{{end}}{{if or .Allow .Disable}}<div class="fix">{{if .Allow}}<form action="about:blocked" method="get" class="inl"><input type="hidden" name="op" value="fix"><input type="hidden" name="page" value="{{$.ID}}"><input type="hidden" name="show" value="{{$.Show}}"><input type="hidden" name="rule" value="{{.Allow}}"><button type="submit" class="link" title="{{T "contentblock_pages.adds" "Adds {rule} to My filters" "rule" .Allow}}">{{T "contentblock_pages.allow" "Allow this request on this site"}}</button></form>{{end}}{{if .Disable}}<form action="about:blocked" method="get" class="inl"><input type="hidden" name="op" value="fix"><input type="hidden" name="page" value="{{$.ID}}"><input type="hidden" name="show" value="{{$.Show}}"><input type="hidden" name="rule" value="{{.Disable}}"><button type="submit" class="link" title="{{T "contentblock_pages.adds" "Adds {rule} to My filters" "rule" .Disable}}">{{T "contentblock_pages.disable" "Disable this rule everywhere"}}</button></form>{{end}}</div>{{end}}</td></tr>
{{else}}<tr><td colspan="4" class="note">{{T "contentblock_pages.none" "No requests."}}</td></tr>{{end}}
</table>{{end}}
</main></body></html>`))

// cbLogFixes are the rules a blocked log entry offers: only for the ad
// engine's rules (not the threat lists' or the JavaScript tiers'), the
// exception scoped to the document that made the request (a frame's
// host: $domain= is matched against the initiator).
func cbLogFixes(e contentblock.LogEntry, top string) (allow, disable string) {
	disable = contentblock.DisableRule(e.Rule)
	if disable == "" {
		return "", ""
	}
	site := top
	if e.Frame != "" {
		site = e.Frame
	}
	return contentblock.AllowRuleFor(e.URL, site), disable
}

// blockedPage builds about:blocked?page=ID[&show=all|blocked|allowed].
func (p *Page) blockedPage(q url.Values, ic *ipCtx) string {
	d := map[string]any{"Show": "all"}
	switch s := q.Get("show"); s {
	case "blocked", "allowed":
		d["Show"] = s
	}
	op := q.Get("op")
	if ic.Action && (op == "view" || op == "refresh" || op == "fix") {
		ic.NewURL = "about:blocked?page=" + url.QueryEscape(q.Get("page")) + "&show=" + d["Show"].(string)
	}
	svc := p.contentBlocker()
	if ic.Action && op == "fix" && svc != nil {
		// only exceptions and $badfilter rules: the log can un-break a
		// site, never block more
		if rule := strings.TrimSpace(q.Get("rule")); contentblock.FixRule(rule) {
			if err := svc.AddUserRule(rule); err != nil {
				d["Msg"] = i18n.T("contentblock_pages.not_added", "Not added: {err}", "err", err.Error())
			} else if svc.Status().Storage == "read-only" {
				d["Msg"] = i18n.T("contentblock_pages.added_private", "Added {rule} to My filters for this private session. Reload the page to see the effect.", "rule", rule)
			} else {
				d["Msg"] = i18n.T("contentblock_pages.added", "Added {rule} to My filters. Reload the page to see the effect.", "rule", rule)
			}
		}
	}
	id, _ := strconv.ParseUint(q.Get("page"), 10, 64)
	var pg *contentblock.Page
	if svc != nil && id != 0 {
		pg = svc.PageByID(id)
	}
	switch {
	case svc == nil:
		d["None"] = cbUnavailableMsg()
	case pg == nil:
		d["None"] = i18n.T("contentblock_pages.gone", "This page's requests are no longer logged. Open the request log from the shield button of the tab.")
	}
	if pg != nil {
		show := d["Show"].(string)
		entries, total := pg.Log()
		d["ID"] = id
		off := ""
		if !pg.Enabled() {
			off = " " + i18n.T("contentblock_pages.off", "(content blocking is off for this site)")
		}
		d["Summary"] = markupMsg(i18n.T("contentblock_pages.summary", "Requests of {host}{off}: {total} logged, {blocked} blocked.",
			"host", markupArg(0), "off", off, "total", total, "blocked", pg.Blocked()), markupTag("b", "", cbSafeText(pg.Host(), 256)))
		if applied, unknown, skipped, disallowed := getCBScriptletStats(id); applied > 0 || unknown > 0 || skipped > 0 || disallowed > 0 {
			summary := i18n.T("contentblock_pages.scriptlets", "Scriptlets: {applied} applied, {unknown} skipped (not supported).",
				"applied", applied, "unknown", unknown)
			if skipped > 0 {
				summary += " " + i18n.T("contentblock_pages.scriptlets_exec", "{skipped} skipped (executable target).",
					"skipped", skipped)
			}
			if disallowed > 0 {
				summary += " " + i18n.T("contentblock_pages.scriptlets_disallowed", "{disallowed} skipped (disallowed value).",
					"disallowed", disallowed)
			}
			d["ScriptletSummary"] = summary
		}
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
				Action: cbActionLabel(e.Action), Rule: cbSafeText(e.Rule, 512), List: cbSafeText(ContentListName(e.List), 128)}
			switch e.Action {
			case contentblock.ActionBlocked:
				r.Class = "blocked"
				r.Allow, r.Disable = cbLogFixes(e, pg.Host())
			case contentblock.ActionRedirected:
				r.Class, r.Detail = "redirected", i18n.T("contentblock_pages.redirected", "answered with the built-in {name}", "name", e.Redirect)
				r.Allow, r.Disable = cbLogFixes(e, pg.Host())
			case contentblock.ActionException:
				r.Class = "exception"
			case contentblock.ActionParamsRemoved:
				r.Class, r.Detail = "params", i18n.T("contentblock_pages.params", "requested as {url}", "url", cbSafeText(e.NewURL, 2048))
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

// cbActionLabel names what the content blocker did with a request.
func cbActionLabel(a contentblock.Action) string {
	switch a {
	case contentblock.ActionBlocked:
		return i18n.T("contentblock_pages.blocked", "blocked")
	case contentblock.ActionRedirected:
		return i18n.T("contentblock_pages.act_redirected", "redirected")
	case contentblock.ActionException:
		return i18n.T("contentblock_pages.exception", "allowed by exception")
	case contentblock.ActionParamsRemoved:
		return i18n.T("contentblock_pages.params_removed", "parameters removed")
	case contentblock.ActionNotFiltered:
		return i18n.T("contentblock_pages.not_filtered", "not filtered")
	}
	return i18n.T("contentblock_pages.show_allowed", "allowed")
}

// The "My filters" section.

var myFiltersTemplates = htmltemplate.Must(htmltemplate.Must(settingsTemplates.Clone()).Funcs(i18n.Funcs()).Parse(`
{{define "s-myfilters"}}<form action="about:settings" method="get">{{.C.Hidden}}<input type="hidden" name="op" value="save">
<p class="desc">{{.Intro}}</p>
<textarea name="rules" rows="12" spellcheck="false" style="width:100%;box-sizing:border-box;font-family:monospace;font-size:13px">{{.Text}}</textarea>
<div class="btns"><input type="submit" value="{{T "settings.my_filters.apply" "Apply changes"}}"></div></form>
{{if .Issues}}<style>table.myf tr.err td{color:#c5221f}table.myf tr.err td code{background:#fce8e6}table.myf tr.uns td{color:#b06000}table.myf tr.uns td code{background:#fef7e0}
@media (prefers-color-scheme: dark){:root table.myf tr.err td{color:#f28b82}:root table.myf tr.err td code{background:#5c2b29}:root table.myf tr.uns td{color:#fdd663}:root table.myf tr.uns td code{background:#594a19}}</style>
<table class="sites myf" style="margin-top:8px;font-size:13px"><tr><th>{{T "settings.my_filters.line" "Line"}}</th><th>{{T "settings.my_filters.rule" "Rule"}}</th><th>{{T "settings.my_filters.status" "Status"}}</th></tr>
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
		return execSettings("s-placeholder", cbUnavailableMsg())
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
			cls, msg = "uns", i18n.T("settings.my_filters.unsupported", "Not supported: {msg}", "msg", is.Message)
		default:
			nBad++
			cls, msg = "err", i18n.T("settings.my_filters.error", "Error: {msg}", "msg", is.Message)
		}
		if len(rows) >= maxMyFilterRows {
			more++
			continue
		}
		rows = append(rows, myFilterLine{Line: is.Line, Text: cbSafeText(is.Text, 300), Msg: msg, Class: cls})
	}
	sum := i18n.T("settings.my_filters.in_use", "{n, plural, one {# rule in use} other {# rules in use}}", "n", nOK)
	if nBad > 0 {
		sum += ", " + i18n.T("settings.my_filters.with_errors", "{n} with errors (skipped)", "n", nBad)
	}
	if nUns > 0 {
		sum += ", " + i18n.T("settings.my_filters.unsupported_n", "{n} unsupported (skipped)", "n", nUns)
	}
	sum += "."
	if c.Prefs != nil && !c.Prefs.Get().ContentBlocking {
		sum += " " + i18n.T("settings.my_filters.blocker_off", "Content blocking is off: the rules apply when it is turned on.")
	}
	if svc.Status().Storage == "read-only" {
		sum += " " + i18n.T("settings.my_filters.read_only", "Private window: changes apply to this private session only and are not saved.")
	}
	moreText := ""
	if more > 0 {
		moreText = i18n.T("settings.my_filters.more", "{n, plural, one {# more line with problems is not listed.} other {# more lines with problems are not listed.}}", "n", more)
	}
	intro := markupMsg(i18n.T("settings.my_filters.intro", "Your own rules, one per line, in the filter list syntax: {block} blocks a server, {hide} hides elements, {allow} allows a site, {comment} is a comment. They apply at once, after the lists, in every window.",
		"block", markupArg(0), "hide", markupArg(1), "allow", markupArg(2), "comment", markupArg(3)),
		markupTag("code", "", "||ads.example^"), markupTag("code", "", "example.com##.banner"), markupTag("code", "", "@@||example.com^"), markupTag("code", "", "! text"))
	var buf bytes.Buffer
	if err := myFiltersTemplates.ExecuteTemplate(&buf, "s-myfilters", map[string]any{"C": c, "Text": text, "Issues": rows, "Intro": intro,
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
		return i18n.T("settings.my_filters.not_saved", "Your filters were not saved: {err}", "err", err.Error())
	}
	bad := 0
	for _, is := range contentblock.CheckRules(svc.UserRules()) {
		if is.Status == contentblock.RuleError {
			bad++
		}
	}
	done := i18n.T("common.saved", "Saved.")
	if svc.Status().Storage == "read-only" {
		done = i18n.T("settings.my_filters.applied_private", "Applied for this private session (not saved).")
	}
	if bad > 0 {
		return done + " " + i18n.T("settings.my_filters.bad_lines", "{n, plural, one {# line has errors and is skipped} other {# lines have errors and are skipped}} (marked below).", "n", bad)
	}
	if svc.Status().Storage == "read-only" {
		return done
	}
	return i18n.T("settings.my_filters.saved", "Saved. Your filters apply to pages from now on.")
}
