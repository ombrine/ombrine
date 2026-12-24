package engine

import (
	htmltemplate "html/template"
	"net/url"
	"slices"
	"strings"

	"browser/internal/i18n"
	"browser/profile"
)

// about:settings "Hardware video" (Site settings; hwvpolicy.go): the
// global hardware video setting (Off, Allowed sites, All sites) and a
// summary of the site lists with a link to the sub-page
// about:settings?page=hwvideo (settings_subpage.go), which holds the
// built-in list (each entry can be removed and restored), the sites
// with a saved "Hardware video" decision, each changeable or reset, and
// a field to allow another site. Changes apply to new videos and calls;
// a tab whose video was refused reloads when it may now play.

var hwvSettingsT = htmltemplate.Must(htmltemplate.New("hwv").Funcs(i18n.Funcs()).Parse(`
{{define "s-hwvideo"}}<p class="desc">{{T "settings.hwvideo.desc" "Videos and calls can be decoded and encoded by your graphics hardware or by the operating system. That is fast and saves battery, but the hardware drivers and system codecs then read video sent by the site, which gives an attack more ways in. By default only the sites below, which need it most, use hardware video; other sites get the browser's own decoders (VP8, VP9, AV1). If a site's video only plays with hardware decoding, the browser asks once."}}</p>
{{if .Env}}<p class="note">{{.Env}}</p>{{end}}
<form action="about:settings" method="get" data-apply="change" id="hwv-mode">{{.C.Hidden}}<input type="hidden" name="op" value="mode">
<label><input type="radio" name="mode" value="off"{{if eq .Mode "off"}} checked{{end}}> {{T "settings.hwvideo.off" "Off: never use hardware video"}}</label>
<label><input type="radio" name="mode" value="sites"{{if eq .Mode "sites"}} checked{{end}}> {{T "settings.hwvideo.sites_mode" "Allowed sites: the list below and the sites you allow (recommended)"}}</label>
<label><input type="radio" name="mode" value="all"{{if eq .Mode "all"}} checked{{end}}> {{T "settings.hwvideo.all" "All sites"}}</label>
</form>
<div class="opt" id="hwv-summary"><span class="lab"><a href="{{.Manage}}">{{T "settings.hwvideo.manage" "Manage sites"}}</a><div class="desc">{{T "settings.hwvideo.summary" "{builtin, plural, one {# built-in site} other {# built-in sites}}, {allowed, plural, one {# you allowed} other {# you allowed}}, {blocked, plural, one {# you blocked} other {# you blocked}}." "builtin" .NBuiltin "allowed" .NAllowed "blocked" .NBlocked}}</div></span></div>{{end}}

{{define "p-hwvideo"}}<h3 class="sub">{{T "settings.hwvideo.builtin" "Built-in list"}}</h3>
<p class="note">{{T "settings.hwvideo.builtin_note" "Untick a site to remove it from the list. Each entry covers its subdomains."}}</p>
{{range .Builtins}}<form action="about:settings" method="get" data-apply="change" class="opt" id="hwvb-{{.ID}}">{{$.C.Hidden}}<input type="hidden" name="op" value="builtin"><input type="hidden" name="host" value="{{.Host}}">
<label><input type="checkbox" name="v" value="on"{{if .Active}} checked{{end}}> {{.Host}}</label></form>
{{end}}{{if .AnyRemoved}}<form action="about:settings" method="get" id="hwv-restore">{{.C.Hidden}}<input type="hidden" name="op" value="restore"><button type="submit">{{T "settings.hwvideo.restore" "Restore the built-in list"}}</button></form>{{end}}
<h3 class="sub">{{T "settings.hwvideo.sites" "Sites"}}</h3>
{{if not .Sites}}<p class="note">{{T "settings.hwvideo.none" "No site has a saved hardware video decision. Allow a site here, with the site information button (left of the address), or when the browser asks on a page whose video needs hardware decoding."}}</p>{{else}}
{{range .Sites}}<form action="about:settings" method="get" data-apply="change" class="opt" id="hwv-{{.ID}}">{{$.C.Hidden}}<input type="hidden" name="op" value="site"><input type="hidden" name="site" value="{{.Site}}">
<span class="lab sname">{{.Site}}</span>
<label>{{T "settings.hwvideo.use" "Hardware video"}} <select name="v"><option value="allow"{{if eq .Value "allow"}} selected{{end}}>{{T "common.allow" "Allow"}}</option><option value="block"{{if eq .Value "block"}} selected{{end}}>{{T "settings.hwvideo.block" "Block (don't ask again)"}}</option></select></label>
<button name="do2" value="reset" type="submit" aria-label="{{T "settings.hwvideo.reset_label" "Reset the hardware video decision of {site}" "site" .Site}}">{{T "common.reset" "Reset"}}</button></form>
{{end}}{{end}}
<form action="about:settings" method="get" class="opt" id="hwv-add">{{.C.Hidden}}<input type="hidden" name="op" value="add">
<label>{{T "settings.hwvideo.add_label" "Allow a site"}} <input type="text" name="site" placeholder="example.com" maxlength="253" autocomplete="off"></label>
<button type="submit">{{T "common.allow" "Allow"}}</button></form>{{end}}`))

type hwvBuiltinRow struct {
	ID, Host string
	Active   bool
}

// hwvEnvNote describes a BROWSER_HWCODEC override ("" without one).
func hwvEnvNote() string {
	switch v, ok := HWVideoEnvOverride(); {
	case !ok:
		return ""
	case v == "off":
		return i18n.T("settings.hwvideo.env_off", "BROWSER_HWCODEC=off is set: hardware and system video codecs are never used, whatever is chosen here.")
	case v == "hardware":
		return i18n.T("settings.hwvideo.env_hardware", "BROWSER_HWCODEC=hardware is set: every site may use the hardware video codecs (not the system's software ones), whatever is chosen here.")
	default:
		return i18n.T("settings.hwvideo.env_software", "BROWSER_HWCODEC=software is set: every site may use the system's software video codecs (never the hardware), whatever is chosen here.")
	}
}

func renderHWVideoSettings(c *SettingsContext) htmltemplate.HTML {
	nb, na, nk := 0, 0, 0
	for _, b := range HWVideoBuiltins(c.Prefs) {
		if b.Active {
			nb++
		}
	}
	for _, s := range HWVideoPermissionSites(c.Prefs) {
		switch s.Value {
		case profile.ToggleAllow:
			na++
		case profile.ToggleBlock:
			nk++
		}
	}
	data := map[string]any{"C": c, "Mode": string(HWVideoModeOf(c.Prefs)), "Env": hwvEnvNote(),
		"NBuiltin": nb, "NAllowed": na, "NBlocked": nk, "Manage": SettingsSubPageURL("hwvideo", nil)}
	return execHWVideo("s-hwvideo", data)
}

// renderHWVideoSitesPage is the sub-page about:settings?page=hwvideo.
func renderHWVideoSitesPage(c *SettingsContext) htmltemplate.HTML {
	var rows []gpuSiteRow
	for i, s := range HWVideoPermissionSites(c.Prefs) {
		rows = append(rows, gpuSiteRow{ID: itoa(i), Site: s.Site, Value: string(s.Value)})
		if len(rows) >= 200 {
			break
		}
	}
	var bl []hwvBuiltinRow
	anyRemoved := false
	for i, b := range HWVideoBuiltins(c.Prefs) {
		bl = append(bl, hwvBuiltinRow{ID: itoa(i), Host: b.Host, Active: b.Active})
		anyRemoved = anyRemoved || !b.Active
	}
	return execHWVideo("p-hwvideo", map[string]any{"C": c, "Sites": rows, "Builtins": bl, "AnyRemoved": anyRemoved})
}

func execHWVideo(name string, data any) htmltemplate.HTML {
	var b strings.Builder
	if err := hwvSettingsT.ExecuteTemplate(&b, name, data); err != nil {
		return ""
	}
	return htmltemplate.HTML(b.String())
}

// hwvSiteInput turns what the user typed ("www.example.com",
// "https://example.com/x") into a site key ("" if invalid).
func hwvSiteInput(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 1024 {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return canonGPUSite(profile.SiteKey(u))
}

func hwvSettingsAction(c *SettingsContext, f url.Values) string {
	if c.Prefs == nil {
		return ""
	}
	switch f.Get("op") {
	case "mode":
		m := HWVideoMode(f.Get("mode"))
		if !validHWVideoMode(m) {
			return ""
		}
		return savedMsg(SetHWVideoMode(c.Prefs, m))
	case "builtin":
		h := f.Get("host")
		if !slices.Contains(HWVideoBuiltinSites, h) {
			return ""
		}
		return savedMsg(SetHWVideoBuiltin(c.Prefs, h, f.Get("v") == "on"))
	case "restore":
		return savedMsg(RestoreHWVideoBuiltins(c.Prefs))
	case "add":
		s := hwvSiteInput(f.Get("site"))
		if s == "" || s == "file:" {
			return invalidSiteMsg()
		}
		return savedMsg(SetHWVideoPermission(c.Prefs, s, profile.ToggleAllow))
	case "site":
		s := canonGPUSite(f.Get("site"))
		if s == "" {
			return invalidSiteMsg()
		}
		if f.Get("do2") == "reset" {
			if err := ClearHWVideoPermissions(c.Prefs, s); err != nil {
				return savedMsg(err)
			}
			return i18n.T("settings.hwvideo.reset", "Reset the hardware video decision of {site}.", "site", s)
		}
		v := profile.Toggle(f.Get("v"))
		if v != profile.ToggleAllow && v != profile.ToggleBlock {
			return ""
		}
		return savedMsg(SetHWVideoPermission(c.Prefs, s, v))
	}
	return ""
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "hwvideo", Title: "Hardware video", TitleMsg: i18n.M("settings.section.hwvideo", "Hardware video"), Group: SettingsGroupSites, Order: 616,
		Keywords: "hardware video decoding encoding codec h264 vaapi gpu acceleration youtube calls permission",
		Render:   renderHWVideoSettings, Action: hwvSettingsAction})
	RegisterSettingsSubPage(SettingsSubPage{ID: "hwvideo", Section: "hwvideo",
		TitleMsg: i18n.M("settings.hwvideo.page_title", "Hardware video sites"), Render: renderHWVideoSitesPage})
}
