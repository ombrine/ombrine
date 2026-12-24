package engine

// about:serviceworkers: the service worker registrations of the profile
// (scope, script, state, partition, controlled pages) with an
// Unregister button, like Chromium's chrome://serviceworker-internals.
// An internal page of the action channel (internalchannel.go): a fixed
// html/template, no script, opaque origin; unregistering needs a
// trusted press past the input delay.

import (
	"bytes"
	htmltemplate "html/template"
	"net/url"
	"strings"
	"time"

	"browser/internal/i18n"
	"browser/webapi"
)

func init() {
	channelPages["serviceworkers"] = (*Page).serviceWorkersPage
	viewKeys["serviceworkers"] = map[string]bool{"q": true}
}

const maxSWRows = 1000

type swPageRow struct {
	Origin, TopSite, Scope, Script, State, LastUpdate string
	Running                                           bool
	Clients                                           int
	Partitioned                                       bool // registered under another top-level site
	Waiting                                           bool
}

type swPage struct {
	Q, Msg, Err string
	Private     bool
	Disabled    bool
	Rows        []swPageRow
	Total       int
	Truncated   bool
	NoMatch     htmltemplate.HTML
}

var serviceWorkersTemplate = htmltemplate.Must(htmltemplate.New("serviceworkers").Funcs(i18n.Funcs()).Parse(`<!DOCTYPE html>
<html lang="{{Lang}}"><head><meta charset="utf-8"><title>{{T "internalpages_serviceworkers.title" "Service workers"}}</title><style>` + internalCSS + `
.sw{display:flex;gap:14px;align-items:baseline;padding:10px 0;border-bottom:1px solid #eee}
.sw .bd{flex:1;min-width:0}
.sw .nm{font-size:15px;word-break:break-all}
.sw .dt{color:#555;font-size:13px;margin-top:2px;word-break:break-all}
.sw .tag{display:inline-block;font-size:11px;color:#8a5a00;border:1px solid #e0b060;border-radius:3px;padding:0 4px;margin-left:6px}
.sw form{margin:0}
.tools{display:flex;gap:16px;align-items:center;margin:10px 0;color:#555;font-size:13px}
input.q{width:320px;max-width:60%}
</style></head><body>
<header><h1>{{T "internalpages_serviceworkers.title" "Service workers"}}</h1><nav><a href="about:settings">{{T "common.settings" "Settings"}}</a><a href="about:history">{{T "internalpages.nav_history" "History"}}</a></nav></header>
<main>
<form class="tools" action="about:serviceworkers" method="get"><input type="text" name="q" value="{{.Q}}" maxlength="256" placeholder="{{T "internalpages_serviceworkers.search_ph" "Search by site or scope"}}" class="q"><input type="submit" value="{{T "common.search" "Search"}}"></form>
<p class="note">{{T "internalpages_serviceworkers.intro" "Sites can install a service worker: a script that runs in the background to make the site work offline and load faster. It only runs for the site that installed it, never while JavaScript is blocked for that site, and it is removed with the site's data (Settings, Clear browsing data)."}}{{if .Private}} {{T "internalpages_serviceworkers.private" "In a private window service workers are kept in memory and removed when the window closes."}}{{end}}</p>
{{if .Disabled}}<p class="note">{{T "internalpages_serviceworkers.js_off" "JavaScript is turned off: service workers do not run."}}</p>{{end}}
{{if not .Rows}}<p class="note">{{if .Q}}{{.NoMatch}}{{else}}{{T "internalpages_serviceworkers.none" "No service workers are installed."}}{{end}}</p>{{end}}
{{range .Rows}}<div class="sw"><div class="bd">
<div class="nm">{{.Scope}}{{if .Partitioned}}<span class="tag">{{T "internalpages_serviceworkers.embedded" "Embedded on {site}" "site" .TopSite}}</span>{{end}}{{if .Running}}<span class="tag">{{T "internalpages_serviceworkers.running" "Running"}}</span>{{end}}</div>
<div class="dt">{{T "internalpages_serviceworkers.script" "Script {url}" "url" .Script}} · {{.State}}{{if .Waiting}} {{T "internalpages_serviceworkers.update_waiting" "(an update is waiting)"}}{{end}}{{if .Clients}} · {{T "internalpages_serviceworkers.controls" "controls {n, plural, one {# page} other {# pages}}" "n" .Clients}}{{end}}{{if .LastUpdate}} · {{T "internalpages_serviceworkers.checked" "checked for updates {date}" "date" .LastUpdate}}{{end}}</div></div>
<form action="about:serviceworkers" method="post"><input type="hidden" name="top" value="{{.TopSite}}"><input type="hidden" name="origin" value="{{.Origin}}"><input type="hidden" name="scope" value="{{.Scope}}"><button type="submit" class="link danger" name="do" value="unregister">{{T "internalpages_serviceworkers.unregister" "Unregister"}}</button></form></div>
{{end}}
{{if .Truncated}}<p class="note">{{T "internalpages_serviceworkers.truncated" "Showing {shown} of {total} service workers." "shown" (len .Rows) "total" .Total}}</p>{{end}}
</main>
{{if .Err}}<div id="toast" class="toast" role="status">{{.Err}}</div>{{else if .Msg}}<div id="toast" class="toast" role="status">{{.Msg}}</div>{{end}}
</body></html>`))

func (p *Page) serviceWorkersPage(q url.Values, ic *ipCtx) string {
	d := swPage{Q: clipUTF8(strings.TrimSpace(q.Get("q")), 256)}
	d.Private = p.cfg.Profile != nil && p.cfg.Profile.InMemory()
	r := p.swRegistry()
	if r == nil {
		d.Disabled = true
		return renderServiceWorkers(d)
	}
	if q.Get("do") == "unregister" && ic.Action {
		key := webapi.SWKey{TopSite: q.Get("top"), Origin: q.Get("origin")}
		scope := q.Get("scope")
		done := make(chan bool, 1)
		r.Unregister(key, scope, func(ok bool) { done <- ok })
		select {
		case ok := <-done:
			if ok {
				d.Msg = i18n.T("internalpages_serviceworkers.unregistered", "Service worker for {scope} unregistered.", "scope", clipUTF8(scope, 200))
			} else {
				d.Err = i18n.T("internalpages_serviceworkers.gone", "That service worker is no longer registered.")
			}
		case <-time.After(2 * time.Second):
			d.Msg = i18n.T("internalpages_serviceworkers.later", "The service worker will be unregistered when its pages close.")
		}
	}
	q0 := strings.ToLower(d.Q)
	for _, info := range r.List() {
		if q0 != "" && !strings.Contains(strings.ToLower(info.Scope+" "+info.Key.TopSite), q0) {
			continue
		}
		d.Total++
		if len(d.Rows) >= maxSWRows {
			d.Truncated = true
			continue
		}
		row := swPageRow{Origin: info.Key.Origin, TopSite: info.Key.TopSite, Scope: info.Scope, Script: info.ScriptURL,
			State: swStateLabel(info.State), Running: info.Running, Clients: info.Clients, Waiting: info.Waiting}
		if !info.LastUpdate.IsZero() {
			row.LastUpdate = i18n.Format(i18n.DateTime(info.LastUpdate.Local()))
		}
		if k, ok := swTopKey(mustParseURL(info.Key.Origin)); ok && k.TopSite != info.Key.TopSite {
			row.Partitioned = true
		}
		d.Rows = append(d.Rows, row)
	}
	return renderServiceWorkers(d)
}

func mustParseURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		return nil
	}
	return u
}

// swStateLabel is a worker state ("activated") in the UI language.
func swStateLabel(s string) string {
	switch s {
	case "parsed":
		return i18n.T("internalpages_serviceworkers.st_parsed", "parsed")
	case "installing":
		return i18n.T("internalpages_serviceworkers.st_installing", "installing")
	case "installed":
		return i18n.T("internalpages_serviceworkers.st_installed", "installed")
	case "activating":
		return i18n.T("internalpages_serviceworkers.st_activating", "activating")
	case "activated":
		return i18n.T("internalpages_serviceworkers.st_activated", "activated")
	case "redundant":
		return i18n.T("internalpages_serviceworkers.st_redundant", "redundant")
	}
	return s
}

func renderServiceWorkers(d swPage) string {
	if d.Q != "" {
		d.NoMatch = markupHTML(i18n.T("internalpages_serviceworkers.no_match", "No service workers match {q}.", "q", emph(d.Q)))
	}
	var buf bytes.Buffer
	if err := serviceWorkersTemplate.Execute(&buf, d); err != nil {
		return errorPageHTML("about:serviceworkers", err)
	}
	return buf.String()
}
