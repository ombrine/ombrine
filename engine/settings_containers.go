package engine

import (
	htmltemplate "html/template"
	"net/url"
	"strings"
	"time"

	"browser/internal/i18n"
	"browser/netload"
	"browser/profile"
)

// about:settings "Containers" (profile/containers.go): create, rename,
// recolour, clear and remove containers, and manage the sites that
// always open in one. The UI (ui/containers.go) opens container tabs.

// containerSwatch is the CSS colour of each profile.ContainerColors name
// (the tab group palette of the UI, light theme).
var containerSwatch = map[string]string{
	"grey": "#5f6368", "blue": "#1a73e8", "red": "#d93025", "yellow": "#f9ab00", "green": "#1e8e3e",
	"pink": "#d01884", "purple": "#9334e6", "cyan": "#007b83", "orange": "#fa903e",
}

const containerSettingsTmpl = `
{{define "s-containers"}}
{{if not .On}}<p class="note">{{T "settings.containers.private" "Containers are not available in private windows."}}</p>{{else}}
<p class="note">{{T "settings.containers.intro" "Container tabs keep cookies, site data, cached files, permissions and logins to sites apart: a site cannot tell that a Work tab and a Shopping tab belong to the same person. History and bookmarks are shared. Open one from the new tab button's right-click menu or a link's context menu."}}</p>
{{range .Rows}}<form action="about:settings" method="get" class="ctr ctrrow" id="ctr-{{.ID}}" style="display:flex;gap:8px;align-items:center;padding:5px 0">{{$.C.Hidden}}<input type="hidden" name="op" value="ctr"><input type="hidden" name="id" value="{{.ID}}">
<span style="width:14px;height:14px;border-radius:7px;flex:none;background:{{.Swatch}}"></span>
<input name="name" value="{{.Name}}" maxlength="40" aria-label="{{T "settings.containers.name" "Name"}}" style="flex:1;min-width:0">
<select name="color" aria-label="{{T "settings.containers.color" "Color"}}">{{range .Colors}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select>
<button name="do2" value="save" type="submit">{{T "common.save" "Save"}}</button>
<button name="do2" value="clear" type="submit" title="{{T "settings.containers.clear_title" "Delete this container's cookies, site data, cache and permissions"}}">{{T "settings.containers.clear" "Clear data"}}</button>
<button name="do2" value="remove" type="submit">{{T "common.remove" "Remove"}}</button></form>
{{end}}
<form action="about:settings" method="get" id="ctr-add" class="ctrrow" style="display:flex;gap:8px;align-items:center;padding:8px 0">{{.C.Hidden}}<input type="hidden" name="op" value="add">
<span class="ctrnew" aria-hidden="true"></span>
<input name="name" placeholder="{{T "settings.containers.new_name" "New container name"}}" maxlength="40" aria-label="{{T "settings.containers.new_name" "New container name"}}" style="flex:1;min-width:0">
<select name="color" aria-label="{{T "settings.containers.color" "Color"}}">{{range .NewColors}}<option value="{{.V}}">{{.L}}</option>{{end}}</select>
<button type="submit"{{if .Full}} disabled{{end}}>{{T "settings.containers.add" "Add container"}}</button></form>
<h3 class="sub">{{T "settings.containers.sites" "Sites that always open in a container"}}</h3>
{{if not .Sites}}<p class="note">{{T "settings.containers.sites_none" "None. Use “Always open this site in” in the menu of a container tab."}}</p>{{end}}
{{range .Sites}}<form action="about:settings" method="get" id="ctr-site-{{.N}}" style="display:flex;gap:8px;align-items:center;padding:4px 0">{{$.C.Hidden}}<input type="hidden" name="op" value="site-del"><input type="hidden" name="site" value="{{.Site}}">
<span style="flex:1">{{.Site}}</span><span style="width:10px;height:10px;border-radius:5px;background:{{.Swatch}}"></span><span>{{.Name}}</span><button type="submit">{{T "common.remove" "Remove"}}</button></form>
{{end}}
<form action="about:settings" method="get" id="ctr-site-add" style="display:flex;gap:8px;align-items:center;padding:8px 0">{{.C.Hidden}}<input type="hidden" name="op" value="site-add">
<input name="site" placeholder="example.com" aria-label="{{T "settings.containers.site" "Site"}}" style="flex:1;min-width:0">
<select name="id" aria-label="{{T "settings.containers.container" "Container"}}">{{range .Rows}}<option value="{{.ID}}">{{.Name}}</option>{{end}}</select>
<button type="submit">{{T "common.add" "Add"}}</button></form>
{{end}}{{end}}`

var containerSettingsT = htmltemplate.Must(htmltemplate.New("containers").Funcs(i18n.Funcs()).Parse(containerSettingsTmpl))

type ctrRow struct {
	ID, Name string
	Swatch   htmltemplate.CSS
	Colors   []optLV
}

type ctrSiteRow struct {
	N          int
	Site, Name string
	Swatch     htmltemplate.CSS
}

func swatch(color string) htmltemplate.CSS {
	if s, ok := containerSwatch[color]; ok {
		return htmltemplate.CSS(s)
	}
	return htmltemplate.CSS(containerSwatch["blue"])
}

func colorOptions(sel string) []optLV {
	out := make([]optLV, len(profile.ContainerColors))
	for i, c := range profile.ContainerColors {
		out[i] = optLV{V: c, L: containerColorLabel(c), Sel: c == sel}
	}
	return out
}

// containerColorLabel names a profile.ContainerColors value.
func containerColorLabel(c string) string {
	switch c {
	case "grey":
		return i18n.T("settings.containers.grey", "Gray") // the stored value stays "grey"
	case "blue":
		return i18n.T("settings.containers.blue", "Blue")
	case "red":
		return i18n.T("settings.containers.red", "Red")
	case "yellow":
		return i18n.T("settings.containers.yellow", "Yellow")
	case "green":
		return i18n.T("settings.containers.green", "Green")
	case "pink":
		return i18n.T("settings.containers.pink", "Pink")
	case "purple":
		return i18n.T("settings.containers.purple", "Purple")
	case "cyan":
		return i18n.T("settings.containers.cyan", "Cyan")
	case "orange":
		return i18n.T("settings.containers.orange", "Orange")
	}
	if c == "" {
		return c
	}
	return strings.ToUpper(c[:1]) + c[1:]
}

// settingsContainers returns the containers of the settings page's
// profile (its root's when opened in a container tab), nil in private
// windows.
func settingsContainers(c *SettingsContext) *profile.ContainerSet {
	if c.Profile == nil {
		return nil
	}
	return c.Profile.Root().Containers()
}

func renderContainerSettings(c *SettingsContext) htmltemplate.HTML {
	cs := settingsContainers(c)
	d := map[string]any{"C": c, "On": cs != nil}
	if cs != nil {
		list := cs.List()
		names := map[string]ctrRow{}
		var rows []ctrRow
		for _, x := range list {
			r := ctrRow{ID: x.ID, Name: ContainerName(x), Swatch: swatch(x.Color), Colors: colorOptions(x.Color)}
			rows = append(rows, r)
			names[x.ID] = r
		}
		var sites []ctrSiteRow
		for i, s := range cs.Sites() {
			if i >= 500 {
				break
			}
			r := names[s.ID]
			sites = append(sites, ctrSiteRow{N: i, Site: s.Site, Name: r.Name, Swatch: r.Swatch})
		}
		d["Rows"], d["Sites"] = rows, sites
		d["NewColors"] = colorOptions("")
		d["Full"] = len(list) >= profile.MaxContainers
	}
	var b strings.Builder
	if err := containerSettingsT.ExecuteTemplate(&b, "s-containers", d); err != nil {
		return ""
	}
	return htmltemplate.HTML(b.String())
}

func containerSettingsAction(c *SettingsContext, f url.Values) string {
	cs := settingsContainers(c)
	if cs == nil {
		return ""
	}
	id := f.Get("id")
	switch f.Get("op") {
	case "add":
		x, err := cs.Create(f.Get("name"), f.Get("color"))
		if err != nil {
			return containerErr(err)
		}
		return i18n.T("settings.containers.added", "Added the container {name}.", "name", ContainerName(x))
	case "ctr":
		x, ok := cs.Get(id)
		if !ok {
			return containerGoneMsg()
		}
		switch f.Get("do2") {
		case "clear":
			if err := cs.Clear(id); err != nil {
				return containerErr(err)
			}
			bfSiteDataCleared()
			return i18n.T("settings.containers.cleared", "Cleared the data of the container {name}.", "name", ContainerName(x))
		case "remove":
			if err := cs.Remove(id); err != nil {
				return containerErr(err)
			}
			bfSiteDataCleared()
			return i18n.T("settings.containers.removed", "Removed the container {name} and its data. Its tabs were closed.", "name", ContainerName(x))
		default:
			name := f.Get("name")
			if IsDefaultContainerName(x) && name == ContainerName(x) {
				name = x.Name // the translated default, unchanged: keep it a default
			}
			if err := cs.Update(id, name, f.Get("color")); err != nil {
				return containerErr(err)
			}
			return savedMsg(nil)
		}
	case "site-add":
		if err := cs.Assign(f.Get("site"), id); err != nil {
			return containerErr(err)
		}
		return savedMsg(nil)
	case "site-del":
		if err := cs.Assign(f.Get("site"), ""); err != nil {
			return containerErr(err)
		}
		return savedMsg(nil)
	}
	return ""
}

func containerErr(err error) string {
	switch err {
	case profile.ErrContainerName:
		return i18n.T("settings.containers.bad_name", "Enter a name of at most {n} characters.", "n", 40)
	case profile.ErrTooManyContainers:
		return i18n.T("settings.containers.too_many", "You have the maximum number of containers.")
	case profile.ErrNoContainer:
		return containerGoneMsg()
	case profile.ErrContainerSites:
		return i18n.T("settings.containers.too_many_sites", "Too many sites are assigned to containers.")
	}
	if strings.Contains(err.Error(), "invalid site") {
		return enterSiteMsg()
	}
	return savedMsg(err)
}

func containerGoneMsg() string {
	return i18n.T("settings.containers.gone", "That container no longer exists.")
}

// enterSiteMsg asks for a site in a field that holds none.
func enterSiteMsg() string {
	return i18n.T("settings.enter_site", "Enter a site such as example.com.")
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "containers", Title: "Containers", TitleMsg: i18n.M("settings.section.containers", "Containers"), Group: "Privacy and security", Order: 265,
		Render: renderContainerSettings, Action: containerSettingsAction})
}

// clearContainersData extends a "Clear browsing data" of prof to the
// other profiles of its root: the root profile (when prof is a
// container's) and every container (opened for that), for the kinds
// kept per container (cookies and site data, cache, HSTS). History and
// download history are shared and already cleared.
func clearContainersData(prof *profile.Profile, kind map[string]bool, since time.Time) {
	if prof == nil || !(kind["cookies"] || kind["cache"] || kind["hsts"]) {
		return
	}
	root := prof.Root()
	cs := root.Containers()
	if cs == nil {
		return
	}
	var targets []*profile.Profile
	if root != prof {
		targets = append(targets, root)
	}
	for _, c := range cs.List() {
		if cp, err := cs.Open(c.ID); err == nil && cp != prof {
			targets = append(targets, cp)
		}
	}
	for _, p := range targets {
		if kind["cookies"] {
			clearCookiesSince(p, since)
			clearPrivacyState(p) // clearprivacy.go
		}
		if kind["cache"] {
			p.Cache().Clear()
		}
		if kind["hsts"] {
			p.HSTS().Clear()
		}
		_ = p.Flush()
	}
}

// clearCookiesSince is the cookie and site-data part of
// clearBrowsingData for one profile: everything, or the cookies created
// since since and the stored data of their sites.
func clearCookiesSince(p *profile.Profile, since time.Time) {
	jar := p.Cookies()
	if since.IsZero() {
		jar.Clear()
		p.ClearAllSiteData()
		return
	}
	var kept []netload.Cookie
	sites := map[string]bool{}
	for _, ck := range jar.All() {
		if ck.Created.Before(since) {
			kept = append(kept, ck)
		} else if len(sites) < maxClearSites {
			sites[profile.SiteOf("https://"+ck.Domain)] = true
			sites[profile.SiteOf("http://"+ck.Domain)] = true
		}
	}
	jar.Clear()
	jar.Import(kept)
	for s := range sites {
		if s != "" {
			p.ClearSiteData(s)
		}
	}
	p.ClearNetworkState()
}
