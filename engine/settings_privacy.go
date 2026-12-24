package engine

import (
	"bytes"
	htmltemplate "html/template"
	"net/url"
	"strings"
	"time"

	"browser/internal/i18n"
	"browser/profile"
)

// about:settings sections of the privacy defaults (profile/privacy.go):
// "Cookies and site data" (third-party cookie exceptions, Storage Access
// decisions, clear on exit, the per-site data list with per-site
// clearing) and "HTTPS-Only mode" (the switch and the sites allowed over
// http). The third-party cookie mode itself is the radio group of the
// "privacy" section.

const maxSiteDataRows = 500

var privacySettingsTmpl = htmltemplate.Must(htmltemplate.New("privacy").Funcs(i18n.Funcs()).Parse(`
{{define "s-site-data"}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="prefs">
<div class="opt"><span class="lab">{{T "settings.site_data.clear_exit" "Delete cookies and site data when the browser closes"}}<div class="desc">{{T "settings.site_data.clear_exit_desc" "Every site starts fresh at the next start. History, bookmarks and passwords are kept."}}</div></span><input type="checkbox" name="clearexit"{{if .P.ClearOnExit}} checked{{end}}></div></form>
<h4>{{T "settings.site_data.exceptions" "Third-party cookie exceptions"}}</h4>
<p class="note">{{if eq .P.ThirdPartyCookies "partition"}}{{T "settings.site_data.mode_partition" "Sites embedded in a page get a separate cookie jar for each site you visit, so they cannot follow you from site to site."}}{{else if eq .P.ThirdPartyCookies "block"}}{{T "settings.site_data.mode_block" "Sites embedded in a page get no cookies."}}{{else}}{{T "settings.site_data.mode_allow" "Sites embedded in a page use their usual cookies."}}{{end}} {{T "settings.site_data.exceptions_desc" "While you are on a site listed here, embedded sites get their usual cookies (Allow: fixes single sign-on and embedded logins) or none (Block)."}}</p>
{{range .Exceptions}}<form action="about:settings" method="get" data-apply="change" class="opt" id="tpc-{{.Site}}">{{$.C.Hidden}}<input type="hidden" name="site" value="{{.Site}}"><input type="hidden" name="op" value="tpcset"><span class="lab">{{.Site}}</span>
<select name="tpc" aria-label="{{T "settings.site_data.tpc_on" "Third-party cookies on {site}" "site" .Site}}"><option value="allow"{{if eq .Mode "allow"}} selected{{end}}>{{T "common.allow" "Allow"}}</option><option value="block"{{if eq .Mode "block"}} selected{{end}}>{{T "common.block" "Block"}}</option></select>
<button type="submit" class="link danger" name="op" value="tpcforget" aria-label="{{T "settings.site_data.remove_exception" "Remove the exception for {site}" "site" .Site}}">{{T "common.remove" "Remove"}}</button></form>
{{end}}<form action="about:settings" method="get" id="tpc-add">{{.C.Hidden}}<input type="hidden" name="op" value="tpcset">
<div class="opt"><span class="lab">{{T "settings.sites.add" "Add a site"}}<input type="text" class="wide" name="site" placeholder="example.com"></span><select name="tpc"><option value="allow">{{T "common.allow" "Allow"}}</option><option value="block">{{T "common.block" "Block"}}</option></select><input type="submit" value="{{T "common.add" "Add"}}"></div></form>
<h4>{{T "settings.site_data.storage_access" "Storage access"}}</h4>
{{if not .Grants}}<p class="note">{{T "settings.site_data.storage_access_none" "No embedded site asked for its cookies. When one does (document.requestStorageAccess), your answer is remembered for 30 days."}}</p>{{end}}
{{range .Grants}}<form action="about:settings" method="get" class="opt">{{$.C.Hidden}}<input type="hidden" name="top" value="{{.Top}}"><input type="hidden" name="site" value="{{.Site}}"><span class="lab">{{T "settings.site_data.grant" "{site} on {top}" "site" .SiteLabel "top" .TopLabel}}<div class="desc">{{if .Allow}}{{T "settings.site_data.allowed_until" "Allowed until {date}" "date" .Until}}{{else}}{{T "settings.site_data.blocked_until" "Blocked until {date}" "date" .Until}}{{end}}</div></span><button type="submit" class="link danger" name="op" value="sarevoke">{{T "common.remove" "Remove"}}</button></form>
{{end}}
<h4>{{T "settings.site_data.data" "Site data"}}</h4>
{{if not .Data}}<p class="note">{{T "settings.site_data.data_none" "No site keeps cookies or data."}}</p>{{else}}<p class="note">{{.Total}}</p>{{end}}
{{range .Data}}<form action="about:settings" method="get" class="opt" id="data-{{.Site}}">{{$.C.Hidden}}<input type="hidden" name="site" value="{{.Site}}"><span class="lab">{{.Site}}<div class="desc">{{.Desc}}</div></span><button type="submit" class="link danger" name="op" value="dataclear" aria-label="{{T "settings.site_data.delete_label" "Delete the cookies and data of {site}" "site" .Site}}">{{T "common.delete" "Delete"}}</button></form>
{{end}}{{if .More}}<p class="note">{{T "settings.site_data.more" "{n, plural, one {# more site not shown.} other {# more sites not shown.}}" "n" .More}}</p>{{end}}
{{if .Data}}<form action="about:settings" method="get">{{.C.Hidden}}<div class="opt"><span class="lab">{{T "settings.site_data.delete_all_label" "Delete all cookies and site data"}}</span><button type="submit" class="danger" name="op" value="dataclearall">{{T "settings.site_data.delete_all" "Delete all"}}</button></div></form>{{end}}{{end}}

{{define "s-https-only"}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="mode">
<div class="opt"><span class="lab">{{T "settings.https_only.use" "Use HTTPS-Only mode"}}<div class="desc">{{T "settings.https_only.desc" "Load every site over a secure connection. When a site does not support HTTPS, ask before using plain HTTP. Local addresses (localhost, your network, .local and .internal names) are not affected."}}</div></span><input type="checkbox" name="httpsonly"{{if .P.HTTPSOnly}} checked{{end}}></div></form>
{{if .Sites}}<h4>{{T "settings.https_only.sites" "Sites allowed over HTTP"}}</h4>{{end}}
{{range .Sites}}<form action="about:settings" method="get" class="opt" id="http-{{.}}">{{$.C.Hidden}}<input type="hidden" name="site" value="{{.}}"><span class="lab">{{.}}</span><button type="submit" class="link danger" name="op" value="httpforget" aria-label="{{T "settings.https_only.remove_label" "Stop allowing {site} over HTTP" "site" .}}">{{T "common.remove" "Remove"}}</button></form>
{{end}}{{end}}
`))

func execPrivacySettings(name string, data any) htmltemplate.HTML {
	var buf bytes.Buffer
	if err := privacySettingsTmpl.ExecuteTemplate(&buf, name, data); err != nil {
		return htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(err.Error()) + `</p>`)
	}
	return htmltemplate.HTML(buf.String())
}

type tpcRow struct{ Site, Mode string }

type grantRow struct {
	Top, Site, Until    string // Top and Site: schemeful sites (the revoke form's values)
	TopLabel, SiteLabel string // shown: hosts, the scheme only when it is not https
	Allow               bool
}

// grantLabel shows a schemeful site as Chromium's settings do: the host,
// with "http://" kept (a grant for http is not one for https).
func grantLabel(site string) string {
	return strings.TrimPrefix(site, "https://")
}

type dataRow struct{ Site, Desc string }

func siteDataDesc(e profile.SiteDataEntry) string {
	var s string
	if e.Cookies > 0 {
		s = i18n.T("settings.site_data.cookies", "{n, plural, one {# cookie} other {# cookies}}", "n", e.Cookies)
		if e.PartitionedCookie > 0 {
			s += " " + i18n.T("settings.site_data.partitioned", "({n} kept per site)", "n", e.PartitionedCookie)
		}
		s += ", " + i18n.Format(i18n.Bytes(e.CookieBytes))
	}
	if e.StorageBytes > 0 {
		if s != "" {
			s += "; "
		}
		s += i18n.T("settings.site_data.storage", "storage {size}", "size", i18n.Bytes(e.StorageBytes))
	}
	return s
}

func renderSiteData(c *SettingsContext) htmltemplate.HTML {
	d := map[string]any{"C": c, "P": c.Prefs.Get()}
	var ex []tpcRow
	for _, e := range c.Prefs.Sites() {
		if e.ThirdPartyCookies != profile.ToggleDefault && len(ex) < maxSiteRows {
			ex = append(ex, tpcRow{e.Site, string(e.ThirdPartyCookies)})
		}
	}
	d["Exceptions"] = ex
	if prof := c.Profile; prof != nil {
		var gs []grantRow
		for _, g := range prof.StorageAccessGrants() {
			if len(gs) >= maxSiteRows {
				break
			}
			gs = append(gs, grantRow{Top: g.Top, Site: g.Site, TopLabel: grantLabel(g.Top), SiteLabel: grantLabel(g.Site), Allow: g.Allow, Until: i18n.Format(i18n.Date(g.Expires.Local()))})
		}
		d["Grants"] = gs
		all := prof.SiteData()
		var rows []dataRow
		var cookies int
		var bytes int64
		for _, e := range all {
			cookies += e.Cookies
			bytes += int64(e.CookieBytes) + e.StorageBytes
			if len(rows) < maxSiteDataRows {
				rows = append(rows, dataRow{e.Site, siteDataDesc(e)})
			}
		}
		d["Data"] = rows
		if len(all) > len(rows) {
			d["More"] = len(all) - len(rows)
		}
		d["Total"] = i18n.T("settings.site_data.total", "{sites, plural, one {# site} other {# sites}}, {n, plural, one {# cookie} other {# cookies}}, {size} in all.",
			"sites", len(all), "n", cookies, "size", i18n.Bytes(bytes))
	}
	return execPrivacySettings("s-site-data", d)
}

func siteDataAction(c *SettingsContext, f url.Values) string {
	prof := c.Profile
	op := f.Get("op")
	for _, v := range f["op"] {
		if v == "tpcforget" {
			op = v // the Remove button of an exception row (the row's form also says tpcset)
		}
	}
	switch op {
	case "prefs":
		return savedMsg(c.Prefs.Update(func(p *profile.Prefs) { p.ClearOnExit = f.Get("clearexit") == "on" }))
	case "tpcset", "tpcforget":
		site := profile.NormalizeSite(f.Get("site"))
		if site == "" {
			return invalidSiteEntryMsg()
		}
		tg := profile.ToggleDefault
		if op == "tpcset" {
			switch f.Get("tpc") {
			case "allow":
				tg = profile.ToggleAllow
			case "block":
				tg = profile.ToggleBlock
			default:
				return i18n.T("settings.site_data.choose", "Choose Allow or Block.")
			}
		}
		if err := c.Prefs.UpdateSite(site, func(s *profile.SiteSettings) { s.ThirdPartyCookies = tg }); err != nil {
			return saveFailedMsg(err)
		}
		if tg == profile.ToggleDefault {
			return i18n.T("settings.site_data.exception_removed", "Removed the third-party cookie exception for {site}.", "site", site)
		}
		return i18n.T("settings.site_data.exception_saved", "Saved the third-party cookie exception for {site}.", "site", site)
	case "sarevoke":
		if prof == nil {
			return ""
		}
		top, site := profile.NormalizeSite(f.Get("top")), profile.NormalizeSite(f.Get("site"))
		if top == "" || site == "" {
			return invalidSiteMsg()
		}
		prof.RevokeStorageAccess(top, site)
		return i18n.T("settings.site_data.grant_removed", "Removed the storage access decision for {site} on {top}.", "site", site, "top", top)
	case "dataclear":
		site := profile.NormalizeSite(f.Get("site"))
		if prof == nil || site == "" {
			return invalidSiteMsg()
		}
		prof.ClearSite(site)
		bfSiteDataCleared()
		_ = prof.Flush()
		return i18n.T("settings.site_data.deleted", "Deleted the cookies and data of {site}.", "site", site)
	case "dataclearall":
		if prof == nil {
			return ""
		}
		prof.Cookies().Clear()
		prof.ClearAllSiteData()
		clearPrivacyState(prof)                                                  // clearprivacy.go
		clearContainersData(prof, map[string]bool{"cookies": true}, time.Time{}) // and every container's
		bfSiteDataCleared()
		_ = prof.Flush()
		return i18n.T("settings.site_data.deleted_all", "Deleted all cookies and site data.")
	}
	return ""
}

func renderHTTPSOnly(c *SettingsContext) htmltemplate.HTML {
	var sites []string
	for _, e := range c.Prefs.Sites() {
		if e.InsecureHTTP == profile.ToggleAllow && len(sites) < maxSiteRows {
			sites = append(sites, e.Site)
		}
	}
	return execPrivacySettings("s-https-only", map[string]any{"C": c, "P": c.Prefs.Get(), "Sites": sites})
}

func httpsOnlyAction(c *SettingsContext, f url.Values) string {
	switch f.Get("op") {
	case "mode":
		return savedMsg(c.Prefs.Update(func(p *profile.Prefs) { p.HTTPSOnly = f.Get("httpsonly") == "on" }))
	case "httpforget":
		site := profile.NormalizeSite(f.Get("site"))
		if site == "" {
			return invalidSiteMsg()
		}
		if err := c.Prefs.UpdateSite(site, func(s *profile.SiteSettings) { s.InsecureHTTP = profile.ToggleDefault }); err != nil {
			return saveFailedMsg(err)
		}
		return i18n.T("settings.https_only.removed", "{site} is no longer allowed over HTTP.", "site", site)
	}
	return ""
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "site-data", Title: "Cookies and site data", TitleMsg: i18n.M("settings.section.site_data", "Cookies and site data"), Group: "Privacy and security", Order: 205,
		Render: renderSiteData, Action: siteDataAction})
	RegisterSettingsSection(SettingsSection{ID: "https-only", Title: "HTTPS-Only mode", TitleMsg: i18n.M("settings.section.https_only", "HTTPS-Only mode"), Group: "Privacy and security", Order: 215,
		Render: renderHTTPSOnly, Action: httpsOnlyAction})
}
