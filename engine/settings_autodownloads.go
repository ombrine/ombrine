package engine

import (
	htmltemplate "html/template"
	"net/url"
	"strings"

	"browser/download"
	"browser/internal/i18n"
	"browser/profile"
)

// about:settings: "Automatic downloads" (Site settings): downloads a page
// starts without a click ask first (download.Manager); the sites with a
// remembered answer are listed, each with Ask/Allow/Block and Reset. The
// option at the top restores Chromium's one download per tab without
// asking (off by default); a site's own value wins over it.

const autoDLSettingsTmpl = `
{{define "s-autodownloads"}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="global">
<div class="opt" data-keywords="automatic download multiple files one"><span class="lab">{{T "settings.autodownloads.one_free" "Allow a site to start one download on its own"}}<div class="desc">{{T "settings.autodownloads.one_free_desc" "Off: a site asks before any download you did not start with a click. On: each tab may start one download without asking, then the site asks."}}</div></span><input type="checkbox" name="oneFree"{{if .OneFree}} checked{{end}}></div></form>
{{if not .Sites}}<p class="note">{{T "settings.autodownloads.none" "No site has a saved automatic downloads permission. Sites ask before downloading files you did not click; you can allow or block each one."}}</p>{{else}}
{{range .Sites}}<form action="about:settings" method="get" data-apply="change" class="sgrid" id="autodl-{{.ID}}">{{$.C.Hidden}}<input type="hidden" name="op" value="site"><input type="hidden" name="origin" value="{{.Origin}}">
<span class="sname">{{.Origin}}</span>
<label>{{T "settings.autodownloads.label" "Automatic downloads"}} <select name="v"><option value=""{{if eq .Value ""}} selected{{end}}>{{T "common.ask" "Ask"}}</option><option value="allow"{{if eq .Value "allow"}} selected{{end}}>{{T "common.allow" "Allow"}}</option><option value="block"{{if eq .Value "block"}} selected{{end}}>{{T "common.block" "Block"}}</option></select></label>
<button name="do2" value="reset" type="submit" aria-label="{{T "settings.autodownloads.reset_label" "Reset the automatic downloads permission of {site}" "site" .Origin}}">{{T "common.reset" "Reset"}}</button></form>
{{end}}{{end}}
{{end}}`

var autoDLSettingsT = htmltemplate.Must(htmltemplate.New("autodownloads").Funcs(i18n.Funcs()).Parse(autoDLSettingsTmpl))

type autoDLSiteRow struct {
	ID, Origin, Value string
}

func renderAutoDownloadSettings(c *SettingsContext) htmltemplate.HTML {
	var rows []autoDLSiteRow
	for i, s := range download.AutoDownloadSites(c.Prefs) {
		rows = append(rows, autoDLSiteRow{ID: itoa(i), Origin: s.Origin, Value: string(s.Value)})
		if len(rows) >= 200 {
			break
		}
	}
	var b strings.Builder
	data := map[string]any{"C": c, "Sites": rows, "OneFree": download.OneFreeDownload(c.Prefs)}
	if err := autoDLSettingsT.ExecuteTemplate(&b, "s-autodownloads", data); err != nil {
		return ""
	}
	return htmltemplate.HTML(b.String())
}

func autoDownloadSettingsAction(c *SettingsContext, f url.Values) string {
	if c.Prefs == nil {
		return ""
	}
	switch f.Get("op") {
	case "global":
		return savedMsg(download.SetOneFreeDownload(c.Prefs, f.Get("oneFree") == "on"))
	case "site":
	default:
		return ""
	}
	o := canonPermOrigin(f.Get("origin"))
	if o == "" {
		return invalidSiteMsg()
	}
	if f.Get("do2") == "reset" {
		if err := download.SetAutoDownloadDecision(c.Prefs, o, profile.ToggleDefault); err != nil {
			return savedMsg(err)
		}
		return i18n.T("settings.autodownloads.reset", "Reset the automatic downloads permission of {site}.", "site", o)
	}
	return savedMsg(download.SetAutoDownloadDecision(c.Prefs, o, validToggle(profile.Toggle(f.Get("v")))))
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "autodownloads", Title: "Automatic downloads", TitleMsg: i18n.M("settings.section.autodownloads", "Automatic downloads"), Group: SettingsGroupSites,
		Keywords: "automatic downloads multiple files permission", Order: 619,
		Render: renderAutoDownloadSettings, Action: autoDownloadSettingsAction})
}
