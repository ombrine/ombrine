package engine

import (
	"bytes"
	htmltemplate "html/template"
	"net/url"
	"strconv"
	"time"

	"browser/contentblock"
	"browser/profile"
)

// The "Content blocking" section of about:settings: the global switch,
// the filter list subscriptions with their status (rules, last update,
// next update, errors) and "Update now".

var cbSettingsTemplates = htmltemplate.Must(htmltemplate.Must(settingsTemplates.Clone()).Parse(`
{{define "s-contentblock"}}<form action="about:settings" method="get">{{.C.Hidden}}
<div class="opt"><span class="lab">Block ads and trackers<div class="desc">Requests to ad and tracking servers are not made and ad placeholders are hidden. Turn it off for one site with the shield button in the toolbar or in Site settings below.</div></span><input type="checkbox" name="on"{{if .P.ContentBlocking}} checked{{end}}></div>
<table class="sites" style="margin-top:8px"><tr><th></th><th>Filter list</th><th>Rules</th><th>Updated</th><th>Status</th></tr>
<tr><td><input type="checkbox" checked disabled title="always on"></td><td>Built-in starter list</td><td>{{.Builtin}}</td><td>—</td><td>Always on</td></tr>
{{range .Lists}}<tr><td><input type="checkbox" name="list" value="{{.ID}}"{{if .Enabled}} checked{{end}}></td>
<td>{{if .Home}}<a href="{{.Home}}">{{.Name}}</a>{{else}}{{.Name}}{{end}}{{if .Default}} <span class="desc">(default)</span>{{end}}</td>
<td>{{.Rules}}</td><td>{{.Updated}}</td><td>{{.Status}}</td></tr>
{{end}}</table>
<p class="desc">{{.Summary}}</p>
<div class="btns"><input type="submit" value="Save"></div></form>
<form action="about:settings" method="get">{{.C.Hidden}}<input type="hidden" name="op" value="update"><div class="btns"><input type="submit" value="Update lists now"></div></form>{{end}}
`))

type cbListView struct {
	ID, Name, Rules, Updated, Status string
	Home                             htmltemplate.URL
	Enabled, Default                 bool
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "content-blocking", Title: "Content blocking", Group: "Privacy and security", Order: 250,
		Render: renderContentBlocking, Action: contentBlockingAction})
}

func renderContentBlocking(c *SettingsContext) htmltemplate.HTML {
	svc := c.ContentBlocker
	if svc == nil {
		return execSettings("s-placeholder", "Content blocking is not available in this window.")
	}
	st := svc.Status()
	now := time.Now()
	var lists []cbListView
	for _, l := range st.Lists {
		v := cbListView{ID: l.ID, Name: l.Name, Enabled: l.Enabled, Default: l.Default, Rules: "—", Updated: "never"}
		if l.Homepage != "" {
			v.Home = safeLink(l.Homepage)
		}
		if l.Network+l.Cosmetic > 0 {
			v.Rules = strconv.Itoa(l.Network + l.Cosmetic)
		}
		if !l.Updated.IsZero() {
			v.Updated = ago(now, l.Updated)
		}
		switch {
		case l.Downloading:
			v.Status = "Downloading…"
		case l.Error != "" && l.Enabled:
			v.Status = "Update failed: " + l.Error
		case l.Enabled && !l.Stored:
			v.Status = "Waiting for download"
		case l.Enabled && !l.NextUpdate.IsZero():
			v.Status = "Next update " + until(now, l.NextUpdate)
		case l.Enabled:
			v.Status = "On"
		default:
			v.Status = "Off"
		}
		lists = append(lists, v)
	}
	es := st.Engine
	mem := strconv.Itoa((es.ApproxMemBytes+(1<<19))>>20) + " MB"
	if es.ApproxMemBytes < 1<<20 {
		mem = strconv.Itoa((es.ApproxMemBytes+512)>>10) + " KB"
	}
	sum := strconv.Itoa(es.Network) + " network rules and " + strconv.Itoa(es.Cosmetic) + " cosmetic rules in use (about " +
		mem + " of memory); " + strconv.FormatInt(st.BlockedTotal, 10) + " requests blocked since the browser started."
	switch st.Storage {
	case "read-only":
		sum += " Private window: the lists of your regular profile are used; nothing is written to disk."
	case "memory":
		sum += " Lists are kept in memory only."
	}
	if st.Building {
		sum += " Compiling the lists…"
	}
	return executeCB("s-contentblock", map[string]any{"C": c, "P": c.Prefs.Get(), "Lists": lists,
		"Builtin": strconv.Itoa(contentblock.StarterRules()), "Summary": sum})
}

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
			return "Content blocking is not available in this window."
		}
		c.ContentBlocker.UpdateNow()
		return "Updating the filter lists."
	}
	var lists []string
	for _, id := range f["list"] {
		if _, ok := contentblock.LookupList(id); ok {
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
		p.BlockLists = lists
	}))
}

// ago formats a past time for the list table.
func ago(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < 2*time.Minute:
		return "just now"
	case d < 2*time.Hour:
		return strconv.Itoa(int(d.Minutes())) + " minutes ago"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d.Hours())) + " hours ago"
	}
	return strconv.Itoa(int(d.Hours()/24)) + " days ago"
}

func until(now, t time.Time) string {
	d := t.Sub(now)
	switch {
	case d <= time.Minute:
		return "soon"
	case d < 2*time.Hour:
		return "in " + strconv.Itoa(int(d.Minutes())) + " minutes"
	case d < 48*time.Hour:
		return "in " + strconv.Itoa(int(d.Hours())) + " hours"
	}
	return "in " + strconv.Itoa(int(d.Hours()/24)) + " days"
}
