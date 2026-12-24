package engine

import (
	"bytes"
	htmltemplate "html/template"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"browser/contentblock"
	"browser/internal/i18n"
	"browser/profile"
)

// The "Content blocking" section of about:settings: the global switch,
// the filter list subscriptions with their status (rules, last update,
// next update, errors) and "Update now".

var cbSettingsTemplates = htmltemplate.Must(htmltemplate.Must(settingsTemplates.Clone()).Funcs(i18n.Funcs()).Parse(`
{{define "s-contentblock"}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}
<div class="opt" data-keywords="ads adblock trackers tracking"><span class="lab">{{T "settings.content_blocking.on" "Block ads and trackers"}}<div class="desc">{{T "settings.content_blocking.on_desc" "Requests to ad and tracking servers are not made and ad placeholders are hidden. Turn it off for one site with the shield button in the toolbar or in Site settings."}}</div></span><input type="checkbox" name="on"{{if .P.ContentBlocking}} checked{{end}}></div>
<h3 class="sub" id="cb-lists-h">{{T "settings.content_blocking.lists" "Filter lists"}}</h3>
{{with .Progress}}<div class="cbprog" id="cb-progress" role="status"><div class="desc">{{.Text}}</div>{{if .Total}}<div class="bar" role="progressbar" aria-labelledby="cb-lists-h" aria-valuemin="0" aria-valuemax="{{.Total}}" aria-valuenow="{{.Done}}" aria-valuetext="{{T "settings.content_blocking.progress_value" "{done} of {total} lists ready" "done" .Done "total" .Total}}"><div style="width:{{.Pct}}%"></div></div>{{end}}</div>{{end}}
<div class="lists" role="group" aria-labelledby="cb-lists-h">
<div class="opt" data-keywords="starter built-in"><input type="checkbox" checked disabled aria-label="{{T "settings.content_blocking.builtin_label" "Built-in starter list, always on"}}"><span class="lab">{{T "settings.content_blocking.builtin" "Built-in starter list"}}<div class="desc">{{T "settings.content_blocking.builtin_desc" "{n, plural, one {# rule} other {# rules}} · included in the browser" "n" .Builtin}}</div></span><span class="st-ok">{{T "settings.content_blocking.always_on" "Always on"}}</span></div>
{{range .Lists}}<div class="opt" id="cbl-{{.ID}}" data-keywords="filter list subscription"><input type="checkbox" name="list" value="{{.ID}}" id="cbl-in-{{.ID}}"{{if .Enabled}} checked{{end}}><span class="lab"><label for="cbl-in-{{.ID}}" style="display:inline;margin:0">{{.Name}}</label>{{if .Default}} <span class="desc">{{T "settings.content_blocking.default" "(default)"}}</span>{{end}}{{if .Home}} · <a href="{{.Home}}" aria-label="{{T "settings.lists.website_label" "{name} website" "name" .Name}}">{{T "settings.lists.website" "website"}}</a>{{end}}<div class="desc">{{.Detail}}</div>{{if .Err}}<div class="desc st-err">{{.Err}}</div>{{end}}</span><span class="{{if .Err}}st-err{{else if .OK}}st-ok{{end}}">{{.Status}}</span></div>
{{end}}</div>
<p class="desc">{{.Summary}}</p></form>
<form action="about:settings" method="get">{{.C.Hidden}}<input type="hidden" name="op" value="update"><div class="btns"><button type="submit"{{if .Busy}} disabled{{end}}>{{if .Busy}}{{T "settings.content_blocking.updating" "Updating…"}}{{else}}{{T "settings.content_blocking.update_now" "Update now"}}{{end}}</button> <span class="desc">{{.LastUpdate}}</span></div></form>{{end}}
`))

type cbListView struct {
	ID, Name, Detail, Status, Err string
	Home                          htmltemplate.URL
	Enabled, Default, OK          bool
}

// cbProgress is the download progress of the enabled lists.
type cbProgress struct {
	Text             string
	Done, Total, Pct int
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "content-blocking", Title: "Content blocking", TitleMsg: i18n.M("settings.section.content_blocking", "Content blocking"), Group: "Privacy and security", Order: 250,
		Render: renderContentBlocking, Action: contentBlockingAction})
}

func renderContentBlocking(c *SettingsContext) htmltemplate.HTML {
	svc := c.ContentBlocker
	if svc == nil {
		return execSettings("s-placeholder", cbUnavailableMsg())
	}
	st := svc.Status()
	now := time.Now()
	var lists []cbListView
	var last time.Time
	total, done, busy := 0, 0, st.Building
	held := FirstRunNetworkHeld(c.Profile) || FirstRunHeldNow()
	for _, l := range st.Lists {
		if l.Threat != contentblock.ThreatNone {
			continue // phishing and malware lists: their own section (settings_threats.go)
		}
		v := cbListView{ID: l.ID, Name: ContentListName(l.ID), Enabled: l.Enabled, Default: l.Default}
		if l.Homepage != "" {
			v.Home = safeLink(l.Homepage)
		}
		v.Detail, v.Status, v.Err, v.OK = cbListStateHeld(st, l, now, held)
		if l.Enabled {
			total++
			if l.Stored && !l.Downloading {
				done++
			}
			if l.Updated.After(last) {
				last = l.Updated
			}
		}
		busy = busy || l.Downloading
		lists = append(lists, v)
	}
	es := st.Engine
	sum := i18n.T("settings.content_blocking.summary", "{net, plural, one {# network rule} other {# network rules}} and {cos, plural, one {# cosmetic rule} other {# cosmetic rules}} in use (about {mem} of memory); {blocked, plural, one {# request} other {# requests}} blocked since the browser started.",
		"net", es.Network, "cos", es.Cosmetic, "mem", approxMem(es.ApproxMemBytes), "blocked", st.BlockedTotal)
	if es.Scriptlets > 0 {
		sum += " " + i18n.T("settings.content_blocking.scriptlets", "Also {n, plural, one {# scriptlet rule} other {# scriptlet rules}}, applied on pages where JavaScript is on.", "n", es.Scriptlets)
	}
	switch st.Storage {
	case "read-only":
		sum += " " + i18n.T("settings.content_blocking.read_only", "Private window: the lists of your regular profile are used; nothing is written to disk.")
	case "memory":
		sum += " " + i18n.T("settings.content_blocking.memory", "Lists are kept in memory only.")
	}
	var prog *cbProgress
	pending := false
	for _, l := range st.Lists {
		pending = pending || l.Enabled && (l.Downloading || !l.Stored && l.Error == "")
	}
	switch {
	case st.Enabled && st.Storage != "read-only" && !held && pending && total > 0:
		prog = &cbProgress{Text: i18n.T("settings.content_blocking.progress", "Downloading filter lists: {done} of {total} ready.", "done", done, "total", total),
			Done: done, Total: total, Pct: done * 100 / total}
		if st.Building {
			prog.Text += " " + i18n.T("settings.content_blocking.compiling_rules", "Compiling the rules…")
		}
	case st.Building:
		prog = &cbProgress{Text: i18n.T("settings.content_blocking.compiling", "Compiling the filter lists…")}
	}
	lastText := ""
	if !last.IsZero() {
		lastText = i18n.T("settings.content_blocking.last_updated", "Last updated {when}.", "when", ago(now, last))
	}
	return executeCB("s-contentblock", map[string]any{"C": c, "P": c.Prefs.Get(), "Lists": lists,
		"Builtin": contentblock.StarterRules(), "Summary": sum, "Progress": prog, "Busy": busy, "LastUpdate": lastText})
}

// cbListState describes list l for its row: the detail line (rules,
// last and next update), the status word, an error line and whether the
// list is in use.
func cbListState(st contentblock.Status, l contentblock.ListStatus, now time.Time) (detail, status, errText string, ok bool) {
	return cbListStateHeld(st, l, now, false)
}

func cbListStateHeld(st contentblock.Status, l contentblock.ListStatus, now time.Time, held bool) (detail, status, errText string, ok bool) {
	var parts []string
	if n := l.Network + l.Cosmetic + l.Scriptlets; n > 0 {
		parts = append(parts, i18n.T("settings.lists.rules", "{n, plural, one {# rule} other {# rules}}", "n", n))
	}
	if !l.Updated.IsZero() {
		parts = append(parts, i18n.T("settings.content_blocking.updated_at", "updated {when} ({date})", "when", ago(now, l.Updated), "date", i18n.DateTime(l.Updated.Local())))
	}
	if l.Enabled && l.Stored && !l.NextUpdate.IsZero() && l.Error == "" && !l.Downloading {
		parts = append(parts, i18n.T("settings.content_blocking.next_update", "next update {when}", "when", until(now, l.NextUpdate)))
	}
	if l.Error != "" && l.Enabled {
		errText = listFailedText(l)
		if !l.NextUpdate.IsZero() {
			errText += " " + i18n.T("settings.content_blocking.next_attempt", "Next attempt {when}.", "when", until(now, l.NextUpdate))
		}
	}
	switch {
	case !l.Enabled:
		status = i18n.T("common.off", "Off")
	case l.Downloading:
		status = listStatusDownloading()
	case l.Error != "":
		status = listStatusFailed()
	case l.Stored:
		status, ok = i18n.T("settings.content_blocking.up_to_date", "Up to date"), true
	case !st.Enabled:
		status = listStatusNotDownloaded()
		parts = append(parts, i18n.T("settings.content_blocking.when_on", "downloaded when content blocking is on"))
	case st.Storage == "read-only":
		status = listStatusNotDownloaded()
		parts = append(parts, listRegularWindows())
	case held:
		status = listStatusNotDownloaded()
	case !l.NextUpdate.IsZero() && l.NextUpdate.After(now):
		status = listStatusQueued()
		parts = append(parts, i18n.T("settings.content_blocking.starts", "download starts {when}", "when", until(now, l.NextUpdate)))
	default:
		status = listStatusQueued()
		parts = append(parts, i18n.T("settings.content_blocking.starts_soon", "download starts in a moment"))
	}
	if len(parts) == 0 {
		parts = append(parts, i18n.T("settings.content_blocking.not_yet", "not downloaded yet"))
	}
	return upperFirst(strings.Join(parts, " · ")), status, errText, ok
}

// The status words and lines shared by the filter lists and the threat
// lists (settings_threats.go).
func listStatusDownloading() string { return i18n.T("settings.lists.downloading", "Downloading…") }
func listStatusFailed() string      { return i18n.T("settings.lists.failed", "Update failed") }
func listStatusQueued() string      { return i18n.T("settings.lists.queued", "Queued") }
func listStatusNotDownloaded() string {
	return i18n.T("settings.lists.not_downloaded", "Not downloaded")
}
func listRegularWindows() string {
	return i18n.T("settings.lists.regular_windows", "lists are downloaded by your regular windows")
}

// listFailedText describes the failed download of list l.
func listFailedText(l contentblock.ListStatus) string {
	s := i18n.T("settings.lists.download_failed", "Last download failed: {err}.", "err", l.Error)
	if l.Stored {
		s += " " + i18n.T("settings.lists.stored_copy", "The stored copy is still used.")
	}
	return s
}

// cbUnavailableMsg says that the window has no content blocker.
func cbUnavailableMsg() string {
	return i18n.T("settings.content_blocking.unavailable", "Content blocking is not available in this window.")
}

// approxMem formats an approximate memory size (whole MB or KB).
func approxMem(n int) string {
	if n < 1<<20 {
		return i18n.T("settings.lists.kb", "{n} KB", "n", (n+512)>>10)
	}
	return i18n.T("settings.lists.mb", "{n} MB", "n", (n+(1<<19))>>20)
}

// upperFirst capitalizes the first letter of s.
func upperFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 || r == utf8.RuneError {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// groupDigits formats n with the UI language's thousands separators
// (12,345; French 12 345).
func groupDigits(n int) string { return groupDigits64(int64(n)) }

func groupDigits64(n int64) string { return i18n.Int(i18n.Current(), n) }

func executeCB(name string, data any) htmltemplate.HTML {
	var buf bytes.Buffer
	if err := cbSettingsTemplates.ExecuteTemplate(&buf, name, data); err != nil {
		return htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(err.Error()) + `</p>`)
	}
	return htmltemplate.HTML(buf.String())
}

func contentBlockingAction(c *SettingsContext, f url.Values) string {
	if f.Get("op") == "update" {
		if c.ContentBlocker == nil {
			return cbUnavailableMsg()
		}
		// Asking to update lists is explicit consent to connect (firstrun.go).
		firstRunActed(c.Profile)
		c.ContentBlocker.UpdateNow()
		return i18n.T("settings.content_blocking.updating_msg", "Updating the filter lists.")
	}
	var lists []string
	for _, id := range f["list"] {
		if _, ok := contentblock.LookupList(id); ok && !contentblock.IsThreatList(id) {
			lists = append(lists, id)
		}
		if len(lists) >= 32 {
			break
		}
	}
	if len(lists) == 0 {
		lists = []string{contentblock.BuiltinID} // no subscription: the starter list only
	}
	return savedMsg(c.Prefs.Update(func(p *profile.Prefs) {
		p.ContentBlocking = f.Get("on") == "on"
		// the threat lists are set in their own section: keep them
		p.BlockLists = contentblock.WithThreatLists(lists, contentblock.EnabledThreatLists(p.BlockLists))
	}))
}

// ago formats a past time for the list table.
func ago(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < 2*time.Minute:
		return i18n.T("settings.lists.just_now", "just now")
	case d < 2*time.Hour:
		return i18n.T("settings.lists.minutes_ago", "{n, plural, one {# minute ago} other {# minutes ago}}", "n", int(d.Minutes()))
	case d < 48*time.Hour:
		return i18n.T("settings.lists.hours_ago", "{n, plural, one {# hour ago} other {# hours ago}}", "n", int(d.Hours()))
	}
	return i18n.T("settings.lists.days_ago", "{n, plural, one {# day ago} other {# days ago}}", "n", int(d.Hours()/24))
}

func until(now, t time.Time) string {
	d := t.Sub(now)
	switch {
	case d <= time.Minute:
		return i18n.T("settings.lists.soon", "soon")
	case d < 2*time.Hour:
		return i18n.T("settings.lists.in_minutes", "{n, plural, one {in # minute} other {in # minutes}}", "n", int(d.Minutes()))
	case d < 48*time.Hour:
		return i18n.T("settings.lists.in_hours", "{n, plural, one {in # hour} other {in # hours}}", "n", int(d.Hours()))
	}
	return i18n.T("settings.lists.in_days", "{n, plural, one {in # day} other {in # days}}", "n", int(d.Hours()/24))
}
