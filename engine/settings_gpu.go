package engine

import (
	htmltemplate "html/template"
	"net/url"
	"strings"

	"browser/internal/i18n"
	"browser/profile"
)

// about:settings "3D graphics (GPU)" (Site settings; gpupolicy.go): the
// global GPU WebGL setting (Off, Ask per site, All sites) and the sites
// with a remembered "Use GPU for 3D graphics" decision, each changeable
// or reset. Changes reload the affected tabs (gpuPolicyChanged).

var gpuSettingsT = htmltemplate.Must(htmltemplate.New("gpu").Funcs(i18n.Funcs()).Parse(`
{{define "s-gpu"}}<p class="desc">{{T "settings.gpu.desc" "3D graphics on web pages (WebGL) are drawn in software unless you let a site use the GPU. The GPU is faster, but it runs in a separate sandboxed process and lets a site learn more about your computer. Sites that may not use it only ever see the software renderer."}}</p>
{{if .Env}}<p class="note">{{.Env}}</p>{{end}}
<form action="about:settings" method="get" data-apply="change" id="gpu-mode">{{.C.Hidden}}<input type="hidden" name="op" value="mode">
<label><input type="radio" name="mode" value="off"{{if eq .Mode "off"}} checked{{end}}> {{T "settings.gpu.off" "Off: never use the GPU for 3D graphics"}}</label>
<label><input type="radio" name="mode" value="ask"{{if eq .Mode "ask"}} checked{{end}}> {{T "settings.gpu.ask" "Ask per site: only the sites you allow (recommended)"}}</label>
<label><input type="radio" name="mode" value="all"{{if eq .Mode "all"}} checked{{end}}> {{T "settings.gpu.all" "All sites"}}</label>
</form>
<h3 class="sub">{{T "settings.gpu.sites" "Sites"}}</h3>
{{if not .Sites}}<p class="note">{{T "settings.gpu.none" "No site has a saved GPU permission. Allow a site with the site information button (left of the address), or when the browser offers it on a page whose 3D graphics are slow."}}</p>{{else}}
{{range .Sites}}<form action="about:settings" method="get" data-apply="change" class="opt" id="gpu-{{.ID}}">{{$.C.Hidden}}<input type="hidden" name="op" value="site"><input type="hidden" name="site" value="{{.Site}}">
<span class="lab sname">{{.Site}}</span>
<label>{{T "settings.gpu.use" "Use GPU for 3D graphics"}} <select name="v"><option value="allow"{{if eq .Value "allow"}} selected{{end}}>{{T "common.allow" "Allow"}}</option><option value="block"{{if eq .Value "block"}} selected{{end}}>{{T "settings.gpu.dont_use" "Don't use (don't ask again)"}}</option></select></label>
<button name="do2" value="reset" type="submit" aria-label="{{T "settings.gpu.reset_label" "Reset the GPU permission of {site}" "site" .Site}}">{{T "common.reset" "Reset"}}</button></form>
{{end}}{{end}}{{end}}`))

type gpuSiteRow struct {
	ID, Site, Value string
}

// gpuEnvNote describes a BROWSER_GPU override ("" without one).
func gpuEnvNote() string {
	switch m, ok := GPUEnvOverride(); {
	case !ok:
		return ""
	case m == GPUModeOff:
		return i18n.T("settings.gpu.env_off", "BROWSER_GPU=0 is set: the GPU is never used, whatever is chosen here.")
	default:
		return i18n.T("settings.gpu.env_on", "BROWSER_GPU=1 is set (a developer and test switch): every site uses the GPU, whatever is chosen here.")
	}
}

func renderGPUSettings(c *SettingsContext) htmltemplate.HTML {
	var rows []gpuSiteRow
	for i, s := range GPUPermissionSites(c.Prefs) {
		rows = append(rows, gpuSiteRow{ID: itoa(i), Site: s.Site, Value: string(s.Value)})
		if len(rows) >= 200 {
			break
		}
	}
	var b strings.Builder
	data := map[string]any{"C": c, "Mode": string(GPUModeOf(c.Prefs)), "Env": gpuEnvNote(), "Sites": rows}
	if err := gpuSettingsT.ExecuteTemplate(&b, "s-gpu", data); err != nil {
		return ""
	}
	return htmltemplate.HTML(b.String())
}

func gpuSettingsAction(c *SettingsContext, f url.Values) string {
	if c.Prefs == nil {
		return ""
	}
	switch f.Get("op") {
	case "mode":
		m := GPUMode(f.Get("mode"))
		if !validGPUMode(m) {
			return ""
		}
		return savedMsg(SetGPUMode(c.Prefs, m))
	case "site":
		s := canonGPUSite(f.Get("site"))
		if s == "" {
			return invalidSiteMsg()
		}
		if f.Get("do2") == "reset" {
			if err := ClearGPUPermissions(c.Prefs, s); err != nil {
				return savedMsg(err)
			}
			return i18n.T("settings.gpu.reset", "Reset the GPU permission of {site}.", "site", s)
		}
		v := profile.Toggle(f.Get("v"))
		if v != profile.ToggleAllow && v != profile.ToggleBlock {
			return ""
		}
		return savedMsg(SetGPUPermission(c.Prefs, s, v))
	}
	return ""
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "gpu", Title: "3D graphics (GPU)", TitleMsg: i18n.M("settings.section.gpu", "3D graphics (GPU)"), Group: SettingsGroupSites, Order: 615,
		Keywords: "gpu webgl 3d graphics hardware acceleration permission",
		Render:   renderGPUSettings, Action: gpuSettingsAction})
}
