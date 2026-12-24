package engine

import (
	htmltemplate "html/template"
	"net/url"
	"strings"

	"browser/internal/i18n"
)

// about:settings "Autoplay" (Site settings; autoplay.go): the global
// setting and the sites with their own, each changeable or reset, plus a
// field to add a site. Changes apply from the next load of a page.

var autoplaySettingsT = htmltemplate.Must(htmltemplate.New("autoplay").Funcs(i18n.Funcs()).Parse(`
{{define "ap-select"}}<select name="v" aria-label="{{T "autoplay.label" "Autoplay"}}">{{range .}}<option value="{{.V}}"{{if .On}} selected{{end}}>{{.L}}</option>{{end}}</select>{{end}}
{{define "s-autoplay"}}<p class="desc">{{T "settings.autoplay.desc" "Choose whether sites may play video and sound by themselves. When autoplay is blocked, a video shows its first image with a play button: click it to play. Video calls keep working on sites that may use your camera or microphone. Changes apply when a page loads or reloads."}}</p>
<form action="about:settings" method="get" data-apply="change" id="ap-mode">{{.C.Hidden}}<input type="hidden" name="op" value="mode">
{{range .Modes}}<label><input type="radio" name="mode" value="{{.V}}"{{if .On}} checked{{end}}> {{.L}}</label>
{{end}}</form>
<p class="note">{{T "settings.autoplay.modes_note" "Limit sound: muted videos may play, sound only after you click or type on the page (most browsers' default). Block audio: muted videos may play, sound only when you start it. Block audio and video: nothing plays until you start it."}}</p>
<h3 class="sub">{{T "settings.autoplay.sites" "Sites with their own setting"}}</h3>
{{if not .Sites}}<p class="note">{{T "settings.autoplay.none" "No site has its own autoplay setting. Choose one with the site information button (left of the address) or here."}}</p>{{else}}
{{range .Sites}}<form action="about:settings" method="get" data-apply="change" class="opt" id="ap-{{.ID}}">{{$.C.Hidden}}<input type="hidden" name="op" value="site"><input type="hidden" name="site" value="{{.Site}}">
<span class="lab sname">{{.Site}}</span>{{template "ap-select" .Sel}}
<button name="do2" value="reset" type="submit" aria-label="{{T "settings.autoplay.reset_label" "Reset the autoplay setting of {site}" "site" .Site}}">{{T "common.reset" "Reset"}}</button></form>
{{end}}{{end}}
<form action="about:settings" method="get" class="opt" id="ap-add">{{.C.Hidden}}<input type="hidden" name="op" value="add">
<label>{{T "settings.autoplay.add_label" "Add a site"}} <input type="text" name="site" placeholder="example.com" maxlength="253" autocomplete="off"></label>
{{template "ap-select" .Add}}
<button type="submit">{{T "common.add" "Add"}}</button></form>{{end}}`))

type autoplayOpt struct {
	V, L string
	On   bool
}

func autoplayOpts(cur AutoplayMode) []autoplayOpt {
	out := make([]autoplayOpt, 0, len(AutoplayModes))
	for _, m := range AutoplayModes {
		out = append(out, autoplayOpt{V: string(m), L: AutoplayModeLabel(m), On: m == cur})
	}
	return out
}

type autoplaySiteRow struct {
	ID, Site string
	Sel      []autoplayOpt
}

func renderAutoplaySettings(c *SettingsContext) htmltemplate.HTML {
	if c.Prefs == nil {
		return ""
	}
	var rows []autoplaySiteRow
	for i, s := range AutoplaySites(c.Prefs) {
		rows = append(rows, autoplaySiteRow{ID: itoa(i), Site: s.Site, Sel: autoplayOpts(s.Mode)})
		if len(rows) >= 500 {
			break
		}
	}
	global := AutoplayGlobalMode(c.Prefs)
	var b strings.Builder
	data := map[string]any{"C": c, "Modes": autoplayOpts(global), "Sites": rows, "Add": autoplayOpts(AutoplayAllow)}
	if err := autoplaySettingsT.ExecuteTemplate(&b, "s-autoplay", data); err != nil {
		return ""
	}
	return htmltemplate.HTML(b.String())
}

func autoplaySettingsAction(c *SettingsContext, f url.Values) string {
	if c.Prefs == nil {
		return ""
	}
	switch f.Get("op") {
	case "mode":
		m := AutoplayMode(f.Get("mode"))
		if !validAutoplayMode(m) {
			return ""
		}
		return savedMsg(SetAutoplayGlobalMode(c.Prefs, m))
	case "add", "site":
		var s string
		if f.Get("op") == "add" {
			s = hwvSiteInput(f.Get("site"))
		} else {
			s = canonGPUSite(f.Get("site"))
		}
		if s == "" || s == "file:" {
			return invalidSiteMsg()
		}
		if f.Get("do2") == "reset" {
			if err := SetAutoplaySiteMode(c.Prefs, s, AutoplayUnset); err != nil {
				return savedMsg(err)
			}
			return i18n.T("settings.autoplay.reset", "Reset the autoplay setting of {site}.", "site", s)
		}
		m := AutoplayMode(f.Get("v"))
		if !validAutoplayMode(m) {
			return ""
		}
		return savedMsg(SetAutoplaySiteMode(c.Prefs, s, m))
	}
	return ""
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "autoplay", Title: "Autoplay", TitleMsg: i18n.M("settings.section.autoplay", "Autoplay"), Group: SettingsGroupSites, Order: 613,
		Keywords:    "autoplay video audio sound media play muted block allow permission",
		KeywordsMsg: i18n.M("settings.autoplay.keywords", "autoplay video sound play automatically"),
		Render:      renderAutoplaySettings, Action: autoplaySettingsAction})
}
