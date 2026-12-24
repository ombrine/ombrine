package engine

import (
	"bytes"
	htmltemplate "html/template"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/contentblock"
	"browser/download"
	"browser/internal/i18n"
	"browser/netload"
	"browser/profile"
	"browser/profile/vault"
)

// about:settings: built from sections. Each section renders its own HTML
// (html/template, everything escaped) and handles its own form
// submissions. Features add or replace sections with
// RegisterSettingsSection. Section forms have action="about:settings"
// and carry the hidden inputs of SettingsContext.Hidden (the action
// marker and the section ID). Their submissions never navigate: the
// internal page channel (internalchannel.go) runs the section's Action in
// the document and updates the page in place, and only for the page's
// own forms with a user gesture, so web content, typed, bookmarked or
// reloaded URLs can never change settings. A form with
// data-apply="change" applies whenever one of its controls changes
// (checkboxes, radio buttons, selects; text fields on Enter or when they
// lose focus), as in Chromium: such forms have no Save button.

// SettingsSection is one section of about:settings.
type SettingsSection struct {
	// ID is the section's anchor and form identifier ([a-z0-9-], at most
	// 40 bytes). Registering an ID again replaces the section.
	ID string
	// Title is the section's English title: kept for search and for
	// registrations without TitleMsg.
	Title string
	// TitleMsg, if set, is the title shown (sidebar, heading, search) in
	// the UI language: i18n.M("settings.section.<id>", "Title"); {name}
	// in it stands for the browser's name.
	TitleMsg i18n.Msg
	// Group is the sidebar group the section belongs to: one of the
	// SettingsGroup* constants (settings_groups.go). Empty or unknown:
	// Advanced.
	Group string
	// Keywords are extra search words (space separated): the search box
	// shows the whole section when they or the title contain every term.
	// Single rows can carry a data-keywords attribute (settings_search.go).
	Keywords string
	// KeywordsMsg, if set, holds more search words in the UI language
	// (searched with Keywords and the English title).
	KeywordsMsg i18n.Msg
	// Order positions the section (ascending). Built-in: appearance 100,
	// privacy 200, content-blocking 250 (placeholder), clear-data 260,
	// search 300, startup 400, downloads 500 (placeholder), sites 600,
	// reset 900.
	Order int
	// Render returns the section body. Build it with html/template.
	Render func(c *SettingsContext) htmltemplate.HTML
	// Action handles a verified submission of the section's form (all
	// query values) and returns a message for the top of the page ("" for
	// none). Nil: the section has no forms.
	Action func(c *SettingsContext, form url.Values) string
	// Live, if set, summarizes state the section shows that changes on
	// its own (connected agents, ...): an open about:settings checks it
	// every second and updates itself in place when the value changes.
	// Called on the page loop; must be cheap and goroutine-safe.
	Live func(prof *profile.Profile) uint64
}

// SettingsContext is passed to section callbacks. They run on the page's
// event loop goroutine.
type SettingsContext struct {
	Profile *profile.Profile
	Prefs   *profile.PrefStore
	// Query holds the page's query values (e.g. ?site= from the site
	// information popup).
	Query url.Values
	// ContentBlocker is the page loader's content blocker (nil if none;
	// settings_contentblock.go).
	ContentBlocker *contentblock.Service
	// Vault is the window's password store (nil if none;
	// settings_backup.go).
	Vault *vault.Vault

	section string
	ic      *ipCtx            // the page build (internalchannel.go)
	dm      *download.Manager // download history (clear browsing data)
	// PrivateWindow: the page is in a private window; Profile and Prefs
	// are the regular profile's (settings_private.go), and privProf and
	// privDM are the private session's, cleared along with it.
	PrivateWindow bool
	privProf      *profile.Profile
	privDM        *download.Manager
	clear         *clearDialog // the clear browsing data dialog to show
	closed        bool         // a dialog was closed by this action
}

// Hidden returns the hidden form inputs every section form must contain.
func (c *SettingsContext) Hidden() htmltemplate.HTML {
	return htmltemplate.HTML(`<input type="hidden" name="do" value="save"><input type="hidden" name="section" value="` +
		htmltemplate.HTMLEscapeString(c.section) + `">`)
}

var settingsReg struct {
	mu       sync.Mutex
	sections map[string]SettingsSection
}

// RegisterSettingsSection adds s to about:settings (or replaces the
// section with the same ID). Goroutine-safe; usually called from init.
func RegisterSettingsSection(s SettingsSection) {
	if !validSectionID(s.ID) || s.Render == nil {
		return
	}
	settingsReg.mu.Lock()
	defer settingsReg.mu.Unlock()
	if settingsReg.sections == nil {
		settingsReg.sections = map[string]SettingsSection{}
	}
	settingsReg.sections[s.ID] = s
}

func validSectionID(id string) bool {
	if id == "" || len(id) > 40 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func settingsSections() []SettingsSection {
	settingsReg.mu.Lock()
	out := make([]SettingsSection, 0, len(settingsReg.sections))
	for _, s := range settingsReg.sections {
		out = append(out, s)
	}
	settingsReg.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].ID < out[j].ID
	})
	return out
}

const settingsCSS = settingsLayoutCSS // settings_layout.go

var settingsTemplates = htmltemplate.Must(htmltemplate.Must(internalTemplates.Clone()).Funcs(i18n.Funcs()).Parse(`
` + settingsPageTemplate + `

{{define "s-appearance"}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}
<div class="opt"><span class="lab">{{T "settings.appearance.theme" "Theme"}}</span><select name="theme">{{range .Themes}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
<div class="opt"><span class="lab">{{T "settings.appearance.forced_dark" "Force dark on pages"}}<div class="desc">{{T "settings.appearance.forced_dark_desc" "Forces a dark color scheme on web pages. Also in the toolbar's theme menu and on Ctrl+Shift+D; the choice is kept after a restart."}}</div></span><input type="checkbox" name="forceddark"{{if .P.ForcedDark}} checked{{end}}></div>
<div class="opt"><span class="lab">{{T "settings.appearance.zoom" "Page zoom"}}</span><select name="zoom">{{range .Zooms}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
<div class="opt"><span class="lab">{{T "settings.appearance.bookmarks_bar" "Show bookmarks bar"}}</span><input type="checkbox" name="bookmarksbar"{{if .P.ShowBookmarksBar}} checked{{end}}></div>
<div class="opt" data-keywords="wheel motion animation scroll"><span class="lab">{{T "settings.appearance.smooth_scroll" "Smooth scrolling"}}<div class="desc">{{T "settings.appearance.smooth_scroll_desc" "Animate mouse-wheel scrolling. Off by default for instant scrolling; also turned off when your system prefers reduced motion."}}</div></span><input type="checkbox" name="smoothscroll"{{if .P.SmoothScroll}} checked{{end}}></div>
</form>{{end}}

{{define "s-privacy"}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}
<div class="opt"><span class="lab">JavaScript<div class="desc">{{T "settings.privacy.js_desc" "Choose per site with the JS button right of the address bar; pin it to remember. First-party only runs the site's own scripts and blocks those from other sites, and all scripts of embedded frames from other sites. The choice covers the page's frames too."}}</div></span><select name="js">{{$t := .P.JSTier.String}}<option value="allow"{{if eq $t "allow"}} selected{{end}}>{{T "settings.privacy.js_allow" "Allowed on all sites (default)"}}</option><option value="firstParty"{{if eq $t "firstParty"}} selected{{end}}>{{T "settings.privacy.js_first_party" "First-party only on all sites"}}</option><option value="block"{{if eq $t "block"}} selected{{end}}>{{T "settings.privacy.js_block" "Blocked on all sites (allow per site)"}}</option></select></div>
<div class="opt"><span class="lab">{{T "settings.privacy.images" "Images"}}</span><span class="radio"><label><input type="radio" name="images" value="allow"{{if .P.Images}} checked{{end}}> {{T "settings.privacy.images_show" "Show all"}}</label><label><input type="radio" name="images" value="block"{{if not .P.Images}} checked{{end}}> {{T "settings.privacy.images_hide" "Don't show"}}</label></span></div>
<div class="opt"><span class="lab">{{T "settings.privacy.cookies3p" "Third-party cookies"}}<div class="desc">{{T "settings.privacy.cookies3p_desc" "Cookies of other sites embedded in the page you visit. Kept separate per site, they cannot follow you across sites (exceptions: Cookies and site data)."}}</div></span><span class="radio"><label><input type="radio" name="cookies3p" value="partition"{{if eq .P.ThirdPartyCookies "partition"}} checked{{end}}> {{T "settings.privacy.cookies3p_partition" "Keep separate per site"}}</label><label><input type="radio" name="cookies3p" value="allow"{{if eq .P.ThirdPartyCookies "allow"}} checked{{end}}> {{T "common.allow" "Allow"}}</label><label><input type="radio" name="cookies3p" value="block"{{if eq .P.ThirdPartyCookies "block"}} checked{{end}}> {{T "common.block" "Block"}}</label></span></div>
<div class="opt"><span class="lab">{{T "settings.privacy.gpc" "Send a Global Privacy Control signal"}}<div class="desc">{{T "settings.privacy.gpc_desc" "Tells sites not to sell or share your data (Sec-GPC header, navigator.globalPrivacyControl)."}}</div></span><input type="checkbox" name="gpc"{{if .P.GPC}} checked{{end}}></div>
</form>
<div class="opt" id="js-sites"><span class="lab">{{T "settings.privacy.js_sites" "Remembered JavaScript choices"}}<div class="desc">{{if .JSSites}}{{T "settings.privacy.js_sites_desc" "Sites pinned with the JavaScript button (or set in Site settings below)."}}{{else}}{{T "settings.privacy.js_sites_none" "None yet: allow a site with the JavaScript button, then pin it."}}{{end}}</div></span></div>
{{range .JSSites}}<form action="about:settings" method="get" class="opt" id="js-site-{{.Site}}">{{$.C.Hidden}}<input type="hidden" name="site" value="{{.Site}}"><span class="lab">{{.Site}}<div class="desc">{{.Tier}}</div></span><button type="submit" class="link danger" name="op" value="jsforget">{{T "settings.privacy.js_forget" "Forget"}}</button></form>
{{end}}{{end}}

{{define "s-clear"}}<form action="about:settings" method="get">{{.C.Hidden}}<div class="opt"><span class="lab">{{T "settings.clear_data.label" "Clear history, cookies, cache and more"}}<div class="desc">{{T "settings.clear_data.summary" "{visits}, {n, plural, one {# bookmark} other {# bookmarks}} (bookmarks are never cleared)." "visits" .Visits "n" .Bookmarks}}{{if .C.PrivateWindow}} {{T "settings.clear_data.private_summary" "In a private window this clears your regular profile and this private session."}}{{end}}</div></span><button type="submit" name="step" value="dialog">{{T "settings.clear_data.open" "Clear browsing data…"}}</button></div></form>
{{with .Dialog}}<div class="modal"><div class="dlg" role="dialog" aria-modal="true" aria-labelledby="cbd-title"><h2 id="cbd-title">{{T "settings.clear_data.title" "Clear browsing data"}}</h2>
{{if $.C.PrivateWindow}}<p class="note" id="cbd-private">{{T "settings.clear_data.private_note" "Clears the data of your regular profile, and the same data of this private session."}}</p>{{end}}
<form action="about:settings" method="get" data-apply="change">{{$.C.Hidden}}<input type="hidden" name="dlg" value="1">
<div class="row2"><label for="cbd-range" style="padding:0">{{T "settings.clear_data.range" "Time range"}}</label><select id="cbd-range" name="range" autofocus>{{range .Ranges}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
{{range .Kinds}}<label><input type="checkbox" name="{{.Key}}"{{if .On}} checked{{end}}><span><span class="t">{{.Label}}</span><span class="d">{{.Desc}}</span></span></label>
{{end}}<div class="acts2"><button type="submit" name="step" value="cancel" data-cancel>{{T "common.cancel" "Cancel"}}</button><button type="submit" class="primary" name="step" value="clear" data-guard{{if not .Any}} disabled{{end}}>{{T "settings.clear_data.clear" "Clear data"}}</button></div></form></div></div>{{end}}{{end}}

{{define "s-search"}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}
<div class="opt"><span class="lab">{{T "settings.search.engine" "Search engine used in the address bar"}}</span><select name="engine">{{range .Engines}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
<div class="opt"><span class="lab">{{T "settings.search.custom" "Custom search URL"}}<div class="desc">{{T "settings.search.custom_desc" "Used with “Custom”: an HTTP(S) URL where %s stands for the search terms, e.g. https://search.example/?q=%s"}}</div><input type="text" class="wide" name="custom" value="{{.P.CustomSearchURL}}" placeholder="https://…?q=%s"></span></div>
</form>{{end}}

{{define "s-startup"}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}
<label><input type="radio" name="startup" value="home"{{if eq .P.StartupMode "home"}} checked{{end}}> {{T "settings.startup.home" "Open the home page"}}</label>
<label><input type="radio" name="startup" value="restore"{{if eq .P.StartupMode "restore"}} checked{{end}}> {{T "settings.startup.restore" "Continue where you left off (reopen the previous tabs)"}}</label>
<label><input type="radio" name="startup" value="blank"{{if eq .P.StartupMode "blank"}} checked{{end}}> {{T "settings.startup.blank" "Open a blank page"}}</label>
<div class="opt"><span class="lab">{{T "settings.startup.home_page" "Home page"}}<div class="desc">{{T "settings.startup.home_page_desc" "Empty: the built-in start page."}}</div><input type="text" class="wide" name="home" value="{{.P.HomePage}}" placeholder="https://…"></span></div>
</form>{{end}}

{{define "s-sites"}}{{if not .Sites}}<p class="note">{{T "settings.sites.none" "No site has its own settings. Use the site information button (left of the address) or add a site below."}}</p>{{else}}
<div class="sgrid shead"><span>{{T "settings.sites.site" "Site"}}</span><span>JavaScript</span><span>{{T "settings.sites.images" "Images"}}</span><span>{{T "settings.sites.popups" "Pop-ups"}}</span><span>{{T "settings.sites.cb" "Content blocking"}}</span><span>{{T "settings.sites.zoom" "Zoom"}}</span><span></span></div>
{{range .Sites}}<form action="about:settings" method="get" data-apply="change" class="sgrid{{if .HL}} hl{{end}}" id="site-{{.Site}}">{{$.C.Hidden}}<input type="hidden" name="site" value="{{.Site}}"><span class="sname">{{.Site}}</span>
<label><span class="cl">JavaScript</span>{{template "tri" .JS}}</label><label><span class="cl">{{T "settings.sites.images" "Images"}}</span>{{template "tri" .Images}}</label><label><span class="cl">{{T "settings.sites.popups" "Pop-ups"}}</span>{{template "tri" .Popups}}</label><label><span class="cl">{{T "settings.sites.cb" "Content blocking"}}</span>{{template "tri" .CB}}</label>
<label><span class="cl">{{T "settings.sites.zoom" "Zoom"}}</span><select name="zoom">{{range .Zooms}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></label>
<button type="submit" class="link danger" name="op" value="remove" aria-label="{{T "settings.sites.remove_label" "Remove the settings of {site}" "site" .Site}}">{{T "common.remove" "Remove"}}</button></form>
{{end}}{{end}}
<form action="about:settings" method="get" style="margin-top:12px" id="site-add">{{.C.Hidden}}<input type="hidden" name="op" value="add">
<div class="opt"><span class="lab">{{T "settings.sites.add" "Add a site"}}<input type="text" class="wide" name="site" value="{{.AddSite}}" placeholder="example.com"></span>
<span class="addctl"><span>JavaScript <select name="js"><option value="">{{T "common.default" "Default"}}</option><option value="allow">{{T "common.allow" "Allow"}}</option><option value="firstParty">{{T "settings.sites.first_party" "First-party only"}}</option><option value="block">{{T "common.block" "Block"}}</option></select></span>
<span>{{T "settings.sites.images" "Images"}} <select name="images"><option value="">{{T "common.default" "Default"}}</option><option value="allow">{{T "common.allow" "Allow"}}</option><option value="block">{{T "common.block" "Block"}}</option></select></span>
<input type="submit" value="{{T "common.add" "Add"}}"></span></div></form>{{end}}

{{define "tri"}}<select name="{{index . 1}}"><option value=""{{if eq (index . 0) ""}} selected{{end}}>{{T "common.default" "Default"}}</option><option value="allow"{{if eq (index . 0) "allow"}} selected{{end}}>{{if eq (index . 1) "cb"}}{{T "common.on" "On"}}{{else}}{{T "common.allow" "Allow"}}{{end}}</option>{{if eq (index . 1) "js"}}<option value="firstParty"{{if eq (index . 0) "firstParty"}} selected{{end}}>{{T "settings.sites.first_party" "First-party only"}}</option>{{end}}<option value="block"{{if eq (index . 0) "block"}} selected{{end}}>{{if eq (index . 1) "cb"}}{{T "settings.sites.cb_off" "Off (ads allowed)"}}{{else}}{{T "common.block" "Block"}}{{end}}</option></select>{{end}}

{{define "s-reset"}}<form action="about:settings" method="get">{{.C.Hidden}}<div class="opt"><span class="lab">{{T "settings.reset.label" "Restore settings to their original defaults"}}<div class="desc">{{T "settings.reset.desc" "Site settings, bookmarks, history and cookies are kept."}}</div></span><button type="submit" name="op" value="reset">{{T "settings.reset.button" "Reset settings"}}</button></div></form>{{end}}

{{define "s-placeholder"}}<p class="placeholder">{{.}}</p>{{end}}
`))

type settingsSectionView struct {
	ID, Title, Group string
	TitleHTML        htmltemplate.HTML // the title with search matches marked
	SameAsGroup      bool              // the title repeats the group's heading
	Body             htmltemplate.HTML
}

type optView struct {
	V, L string
	Sel  bool
}

type settingsPageData struct {
	internalData
	Groups     []settingsGroupView
	Search     string // the search box (?search=)
	Count      int    // search matches
	PrivateWin bool   // a private window showing the regular settings (settings_private.go)
	// Sub is the sub-page shown instead of the sections, and SideBase
	// the sidebar links' base URL then (settings_subpage.go).
	Sub      *settingsSubView
	SideBase htmltemplate.URL
}

func execSettings(name string, data any) htmltemplate.HTML {
	var buf bytes.Buffer
	if err := settingsTemplates.ExecuteTemplate(&buf, name, data); err != nil {
		return htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(err.Error()) + `</p>`)
	}
	return htmltemplate.HTML(buf.String())
}

// markupArg returns the placeholder value that markupMsg replaces with
// its i-th part (0-8).
func markupArg(i int) string { return "\x01" + string(rune('0'+i)) + "\x02" }

// markupMsg escapes msg, a translated message whose placeholders were
// given markupArg values, and puts parts (links, code, bold text) in
// their place, so that translators can move them around in a sentence.
func markupMsg(msg string, parts ...htmltemplate.HTML) htmltemplate.HTML {
	out := htmltemplate.HTMLEscapeString(msg)
	for i, p := range parts {
		if i > 8 {
			break
		}
		out = strings.Replace(out, markupArg(i), string(p), 1)
	}
	return htmltemplate.HTML(strings.NewReplacer("\x01", "", "\x02", "").Replace(out))
}

// markupTag returns <tag>text</tag> with text escaped (tag: a, b, code;
// href for a).
func markupTag(tag, href, text string) htmltemplate.HTML {
	open := "<" + tag + ">"
	if href != "" {
		open = `<a href="` + htmltemplate.HTMLEscapeString(href) + `">`
	}
	return htmltemplate.HTML(open + htmltemplate.HTMLEscapeString(text) + "</" + tag + ">")
}

// zoomSteps are the zoom choices (percent), as in Chromium.
var zoomSteps = []int{25, 33, 50, 67, 75, 80, 90, 100, 110, 125, 150, 175, 200, 250, 300, 400, 500}

func zoomOptions(cur float64, withDefault bool) []optView {
	var out []optView
	if withDefault {
		out = append(out, optView{V: "", L: i18n.T("common.default", "Default"), Sel: cur == 0})
	}
	best := -1
	if cur != 0 {
		for i, z := range zoomSteps {
			if best < 0 || abs(float64(z)/100-cur) < abs(float64(zoomSteps[best])/100-cur) {
				best = i
			}
		}
	}
	for i, z := range zoomSteps {
		out = append(out, optView{V: strconv.Itoa(z), L: i18n.Format(i18n.Percent(z)), Sel: i == best})
	}
	return out
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

// parseZoom reads a zoom percentage field (0, false if empty/invalid).
func parseZoom(s string) (float64, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 25 || n > 500 {
		return 0, false
	}
	return float64(n) / 100, true
}

func parseToggle(s string) profile.Toggle {
	switch s {
	case "allow":
		return profile.ToggleAllow
	case "block":
		return profile.ToggleBlock
	case "firstParty": // JavaScript only: other fields drop it (profile.SiteSettings)
		return profile.ToggleFirstParty
	}
	return profile.ToggleDefault
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "appearance", Title: "Appearance", TitleMsg: i18n.M("settings.section.appearance", "Appearance"), Order: 100,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			p := c.Prefs.Get()
			var themes []optView
			for _, t := range [][2]string{{profile.ThemeSystem, i18n.T("settings.appearance.theme_system", "Use system setting")},
				{profile.ThemeLight, i18n.T("settings.appearance.theme_light", "Light")}, {profile.ThemeDark, i18n.T("settings.appearance.theme_dark", "Dark")}} {
				themes = append(themes, optView{V: t[0], L: t[1], Sel: p.Theme == t[0]})
			}
			return execSettings("s-appearance", map[string]any{"C": c, "P": p, "Themes": themes, "Zooms": zoomOptions(p.DefaultZoom, false)})
		},
		Action: func(c *SettingsContext, f url.Values) string {
			err := c.Prefs.Update(func(p *profile.Prefs) {
				p.Theme = f.Get("theme")
				p.ForcedDark = f.Get("forceddark") == "on"
				p.ShowBookmarksBar = f.Get("bookmarksbar") == "on"
				p.SmoothScroll = f.Get("smoothscroll") == "on"
				if z, ok := parseZoom(f.Get("zoom")); ok {
					p.DefaultZoom = z
				}
			})
			return savedMsg(err)
		}})
	RegisterSettingsSection(SettingsSection{ID: "privacy", Title: "JavaScript, images and cookies", TitleMsg: i18n.M("settings.section.privacy", "JavaScript, images and cookies"), Group: "Privacy and security", Order: 200,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			type jsSite struct {
				Site string
				Tier string // the remembered tier's label
			}
			var js []jsSite
			for _, e := range c.Prefs.Sites() {
				if e.JavaScript != profile.ToggleDefault && len(js) < maxSiteRows {
					js = append(js, jsSite{e.Site, jsTierLabel(e.JavaScript.JSTier(profile.JSBlocked))})
				}
			}
			return execSettings("s-privacy", map[string]any{"C": c, "P": c.Prefs.Get(), "JSSites": js})
		},
		Action: func(c *SettingsContext, f url.Values) string {
			if f.Get("op") == "jsforget" {
				// a remembered JavaScript choice (the toolbar's pin)
				site := profile.NormalizeSite(f.Get("site"))
				if site == "" {
					return invalidSiteEntryMsg()
				}
				err := c.Prefs.UpdateSite(site, func(s *profile.SiteSettings) { s.JavaScript = profile.ToggleDefault })
				if err != nil {
					return saveFailedMsg(err)
				}
				return i18n.T("settings.privacy.js_forgot", "Forgot the JavaScript choice for {site}.", "site", site)
			}
			err := c.Prefs.Update(func(p *profile.Prefs) {
				if t, ok := profile.ParseJSTier(f.Get("js")); ok {
					// (not SetJSTier: Update marks the choice as set
					// only when it changed)
					p.JavaScript, p.JavaScriptFirstParty = t == profile.JSAllowed, t == profile.JSFirstParty
				}
				if v := f.Get("images"); v != "" {
					p.Images = v == "allow"
				}
				if v := f.Get("cookies3p"); v != "" {
					p.ThirdPartyCookies = v
				}
				p.GPC = f.Get("gpc") == "on"
			})
			return savedMsg(err)
		}})
	// content-blocking (250): settings_contentblock.go
	RegisterSettingsSection(SettingsSection{ID: "clear-data", Title: "Clear browsing data", TitleMsg: i18n.M("settings.section.clear_data", "Clear browsing data"), Order: 260,
		Render: renderClearData, Action: clearDataAction})
	RegisterSettingsSection(SettingsSection{ID: "search", Title: "Search engine", TitleMsg: i18n.M("settings.section.search", "Search engine"), Order: 300,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			p := c.Prefs.Get()
			var engines []optView
			for _, e := range profile.SearchEngines {
				engines = append(engines, optView{V: e.ID, L: e.Name, Sel: p.SearchEngine == e.ID})
			}
			engines = append(engines, optView{V: "custom", L: i18n.T("settings.search.custom_engine", "Custom"), Sel: p.SearchEngine == "custom"})
			return execSettings("s-search", map[string]any{"C": c, "P": p, "Engines": engines})
		},
		Action: func(c *SettingsContext, f url.Values) string {
			eng, custom := f.Get("engine"), strings.TrimSpace(f.Get("custom"))
			if custom != "" && !profile.ValidSearchTemplate(custom) {
				return i18n.T("settings.search.bad_custom", "The custom search URL must be an HTTP(S) URL containing %s; nothing was changed.")
			}
			if eng == "custom" && custom == "" {
				return i18n.T("settings.search.need_custom", "Enter a custom search URL to use the custom search engine.")
			}
			return savedMsg(c.Prefs.Update(func(p *profile.Prefs) {
				p.SearchEngine, p.CustomSearchURL = eng, custom
			}))
		}})
	RegisterSettingsSection(SettingsSection{ID: "startup", Title: "On startup", TitleMsg: i18n.M("settings.section.startup", "On startup"), Order: 400,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			return execSettings("s-startup", map[string]any{"C": c, "P": c.Prefs.Get()})
		},
		Action: func(c *SettingsContext, f url.Values) string {
			home := strings.TrimSpace(f.Get("home"))
			if home != "" && safeLink(home) == "" {
				if safeLink("https://"+home) == "" {
					return i18n.T("settings.startup.bad_home", "The home page must be an http(s) or file URL; nothing was changed.")
				}
				home = "https://" + home
			}
			return savedMsg(c.Prefs.Update(func(p *profile.Prefs) {
				if m := f.Get("startup"); m != "" {
					p.StartupMode = m
				}
				p.HomePage = home
			}))
		}})
	RegisterSettingsSection(SettingsSection{ID: "downloads", Title: "Downloads", TitleMsg: i18n.M("settings.section.downloads", "Downloads"), Order: 500,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			return execSettings("s-placeholder", i18n.T("settings.downloads.placeholder", "Download settings are not available yet."))
		}})
	RegisterSettingsSection(SettingsSection{ID: "sites", Title: "Site settings", TitleMsg: i18n.M("settings.section.sites", "Site settings"), Order: 600,
		Render: renderSites, Action: sitesAction})
	RegisterSettingsSection(SettingsSection{ID: "reset", Title: "Reset settings", TitleMsg: i18n.M("settings.section.reset", "Reset settings"), Order: 900,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			return execSettings("s-reset", map[string]any{"C": c})
		},
		Action: func(c *SettingsContext, f url.Values) string {
			if err := c.Prefs.Reset(); err != nil {
				return saveFailedMsg(err)
			}
			return i18n.T("settings.reset.done", "Settings were reset to their defaults.")
		}})
}

func savedMsg(err error) string {
	if err != nil {
		return saveFailedMsg(err)
	}
	return SettingsSavedMessage()
}

// saveFailedMsg is the Action message for a save that failed.
func saveFailedMsg(err error) string {
	return i18n.T("settings.save_failed", "Settings could not be saved: {err}", "err", err.Error())
}

// SettingsSavedMessage is the usual message of a settings Action that
// saved its changes ("Settings saved." in the UI language). The page
// does not announce it when the change applied as a control changed.
func SettingsSavedMessage() string {
	return i18n.T("settings.saved", "Settings saved.")
}

// isSavedMsg reports whether msg only says that settings were saved, in
// English or in the UI language.
func isSavedMsg(msg string) bool {
	switch msg {
	case "Settings saved.", "Saved.", SettingsSavedMessage(), i18n.T("common.saved", "Saved."):
		return true
	}
	return false
}

// clearKinds are the kinds of browsing data the "Clear browsing data"
// dialog clears (Chromium's dialog, without the password manager and
// autofill kinds, which live on about:passwords and about:addresses).
var clearKinds = []struct {
	key   string
	label i18n.Msg
	def   bool // checked when the dialog opens
}{
	{"history", i18n.M("settings.clear_data.kind_history", "Browsing history"), true},
	{"downloads", i18n.M("settings.clear_data.kind_downloads", "Download history"), true},
	{"cookies", i18n.M("settings.clear_data.kind_cookies", "Cookies and other site data"), true},
	{"cache", i18n.M("settings.clear_data.kind_cache", "Cached images and files"), true},
	{"hsts", i18n.M("settings.clear_data.kind_hsts", "Learned HTTPS-only (HSTS) sites"), false},
}

// clearRanges are the time ranges of the dialog (Chromium's).
var clearRanges = []struct {
	key   string
	label i18n.Msg
	d     time.Duration // 0: all time
}{
	{"hour", i18n.M("settings.clear_data.range_hour", "Last hour"), time.Hour},
	{"day", i18n.M("settings.clear_data.range_day", "Last 24 hours"), 24 * time.Hour},
	{"week", i18n.M("settings.clear_data.range_week", "Last 7 days"), 7 * 24 * time.Hour},
	{"4weeks", i18n.M("settings.clear_data.range_4weeks", "Last 4 weeks"), 28 * 24 * time.Hour},
	{"all", i18n.M("settings.clear_data.range_all", "All time"), 0},
}

// clearDialog is the state of the open dialog.
type clearDialog struct {
	rng  string
	kind map[string]bool
}

type clearKindView struct {
	Key, Label, Desc string
	On               bool
}

// clearSince returns the start of time range key (zero: all time).
func clearSince(key string, now time.Time) time.Time {
	for _, r := range clearRanges {
		if r.key == key && r.d > 0 {
			return now.Add(-r.d)
		}
	}
	return time.Time{}
}

func validRange(key string) string {
	for _, r := range clearRanges {
		if r.key == key {
			return key
		}
	}
	return "hour" // Chromium's default
}

func defaultClearDialog() *clearDialog {
	d := &clearDialog{rng: "hour", kind: map[string]bool{}}
	for _, k := range clearKinds {
		d.kind[k.key] = k.def
	}
	return d
}

func renderClearData(c *SettingsContext) htmltemplate.HTML {
	// the history count is the dialog's ("All time"), entries as about:history lists them
	var visits string
	switch n := clearHistoryCount(c, time.Time{}); {
	case n == 0:
		visits = i18n.T("settings.clear_data.history_none", "No history entries")
	case n > maxClearCount:
		visits = i18n.T("settings.clear_data.history_many", "More than {n} entries in your history", "n", maxClearCount)
	default:
		visits = i18n.T("settings.clear_data.history_n", "{n, plural, one {# entry} other {# entries}} in your history", "n", n)
	}
	d := map[string]any{"C": c, "Visits": visits, "Bookmarks": len(c.Profile.Bookmarks().List())}
	cd := c.clear
	if cd == nil && !c.closed && c.ic != nil && c.ic.Frag == "clear-data" {
		cd = defaultClearDialog() // about:settings#clear-data (Ctrl+Shift+Delete)
	}
	if cd != nil {
		since := clearSince(cd.rng, time.Now())
		var ranges []optView
		for _, r := range clearRanges {
			ranges = append(ranges, optView{V: r.key, L: r.label.String(), Sel: r.key == cd.rng})
		}
		var kinds []clearKindView
		anyOn := false
		for _, k := range clearKinds {
			kinds = append(kinds, clearKindView{Key: k.key, Label: k.label.String(), On: cd.kind[k.key], Desc: clearCounter(c, k.key, since)})
			anyOn = anyOn || cd.kind[k.key]
		}
		d["Dialog"] = map[string]any{"Ranges": ranges, "Kinds": kinds, "Any": anyOn}
	}
	return execSettings("s-clear", d)
}

// maxClearCount bounds the counting of history entries in the dialog.
const maxClearCount = 10000

// clearCounter describes what clearing kind key removes since since.
func clearCounter(c *SettingsContext, key string, since time.Time) string {
	prof := c.Profile
	none := func() string { return i18n.T("settings.clear_data.none", "None") }
	switch key {
	case "history":
		n := clearHistoryCount(c, since)
		switch {
		case n == 0:
			return none()
		case n > maxClearCount:
			return i18n.T("settings.clear_data.entries_many", "More than {n} entries", "n", maxClearCount)
		}
		return i18n.T("settings.clear_data.entries", "{n, plural, one {# entry} other {# entries}}", "n", n)
	case "downloads":
		if c.dm == nil {
			return none()
		}
		n := 0
		for _, it := range c.dm.List() {
			if clearableDownload(it, since) {
				n++
			}
		}
		if n == 0 {
			return none()
		}
		return i18n.T("settings.clear_data.downloads", "{n, plural, one {# download} other {# downloads}} (the files are kept)", "n", n)
	case "cookies":
		sites := map[string]bool{}
		for _, ck := range prof.Cookies().All() {
			if since.IsZero() || !ck.Created.Before(since) {
				sites[profile.SiteOf("https://"+ck.Domain)] = true
			}
		}
		if len(sites) == 0 {
			return i18n.T("settings.clear_data.cookies_none", "Signs you out of most sites")
		}
		return i18n.T("settings.clear_data.cookies", "From {n, plural, one {# site} other {# sites}}. Signs you out of most sites.", "n", len(sites))
	case "cache":
		size := prof.Cache().Size()
		if dc := prof.DiskCache(); dc != nil {
			size += dc.Size()
		}
		if size < 1<<20 {
			return i18n.T("settings.clear_data.cache_small", "Frees up less than 1 MB")
		}
		return i18n.T("settings.clear_data.cache", "Frees up {size}", "size", FormatBytes(size))
	case "hsts":
		return i18n.T("settings.clear_data.hsts", "Sites that asked to be opened only over HTTPS; they are learned again on the next visit")
	}
	return ""
}

// clearHistoryCount counts the history entries since since (zero: all),
// at most maxClearCount+1.
func clearHistoryCount(c *SettingsContext, since time.Time) int {
	all := c.Profile.History().Query("", time.Time{}, maxClearCount+1)
	if since.IsZero() {
		return len(all)
	}
	n := 0
	for _, v := range all {
		if !v.Time.Before(since) {
			n++
		}
	}
	return n
}

// clearableDownload reports whether "Download history" removes it.
func clearableDownload(it download.Item, since time.Time) bool {
	if it.State.Active() || it.State == download.StatePaused || it.State == download.StateWarning {
		return false
	}
	return since.IsZero() || !it.Start.IsZero() && !it.Start.Before(since)
}

func clearDataAction(c *SettingsContext, f url.Values) string {
	step := f.Get("step")
	switch {
	case step == "dialog":
		c.clear = defaultClearDialog()
		return ""
	case step == "cancel":
		c.closeDialog()
		return ""
	case f.Get("dlg") != "1":
		return ""
	}
	cd := &clearDialog{rng: validRange(f.Get("range")), kind: map[string]bool{}}
	for _, k := range clearKinds {
		cd.kind[k.key] = f.Get(k.key) == "on"
	}
	if step != "clear" {
		c.clear = cd // a control changed: show the new counters
		return ""
	}
	since := clearSince(cd.rng, time.Now())
	labels := clearBrowsingData(c.Profile, c.dm, cd.kind, since)
	if c.privProf != nil {
		clearBrowsingData(c.privProf, c.privDM, cd.kind, since) // and this private session's (settings_private.go)
	}
	c.closeDialog()
	if len(labels) == 0 {
		return i18n.T("settings.clear_data.nothing", "Nothing was selected.")
	}
	return i18n.T("settings.clear_data.cleared", "Cleared {what}.", "what", strings.ToLower(strings.Join(labels, ", ")))
}

// closeDialog closes the dialog; about:settings#clear-data becomes
// about:settings.
func (c *SettingsContext) closeDialog() {
	c.clear, c.closed = nil, true
	if c.ic != nil && c.ic.Frag != "" {
		v := url.Values{}
		if s := c.ic.View.Get("site"); s != "" {
			v.Set("site", s)
		}
		c.ic.NewURL = string(aboutLink("settings", v))
	}
}

// maxClearSites bounds the sites whose storage one ranged clear deletes.
const maxClearSites = 5000

// clearBrowsingData clears the kinds in kind made since since (zero: all
// time) and returns their labels. History and download history are
// cleared by time; cookies by creation time, and the stored data
// (localStorage, IndexedDB) of every site that set one of them or was
// visited in the range (storage has no modification times); the cache and
// HSTS entries have no usable times and are cleared entirely.
func clearBrowsingData(prof *profile.Profile, dm *download.Manager, kind map[string]bool, since time.Time) []string {
	var labels []string
	for _, k := range clearKinds {
		if kind[k.key] {
			labels = append(labels, k.label.String())
		}
	}
	if len(labels) == 0 {
		return nil
	}
	// sites visited in the range, before history goes
	var visited []string
	if kind["cookies"] && !since.IsZero() {
		seen := map[string]bool{}
		for _, v := range prof.History().Query("", time.Time{}, profile.MaxVisitRanges*4) {
			if v.Time.Before(since) {
				continue
			}
			if s := profile.SiteOf(v.URL); s != "" && !seen[s] && len(visited) < maxClearSites {
				seen[s] = true
				visited = append(visited, s)
			}
		}
	}
	if kind["history"] {
		if since.IsZero() {
			prof.History().Clear()
			prof.Favicons().Clear() // they list the sites visited (clearprivacy.go)
		} else {
			prof.History().DeleteVisits("", since, time.Now().Add(24*time.Hour))
		}
	}
	if kind["downloads"] && dm != nil {
		if since.IsZero() {
			dm.ClearHistory()
		} else {
			for _, it := range dm.List() {
				if clearableDownload(it, since) {
					_ = dm.Remove(it.ID)
				}
			}
		}
	}
	if kind["cookies"] {
		jar := prof.Cookies()
		if since.IsZero() {
			jar.Clear()
			prof.ClearAllSiteData() // also the network state
		} else {
			var kept []netload.Cookie
			sites := map[string]bool{}
			for _, s := range visited {
				sites[s] = true
			}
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
					prof.ClearSiteData(s)
				}
			}
			prof.ClearNetworkState() // DNS, TLS sessions, connections
		}
		clearPrivacyState(prof) // Storage Access grants, device-id salt (clearprivacy.go)
		bfSiteDataCleared()
	}
	if kind["cache"] {
		prof.Cache().Clear()
		clearCodeCache()
	}
	if kind["hsts"] {
		prof.HSTS().Clear()
	}
	clearContainersData(prof, kind, since) // settings_containers.go: every container too
	_ = prof.Flush()
	return labels
}

type siteRowView struct {
	Site                   string
	JS, Images, Popups, CB []string // [value, field name] for the "tri" template
	Zooms                  []optView
	HL                     bool
}

const maxSiteRows = 1000

func renderSites(c *SettingsContext) htmltemplate.HTML {
	hl := profile.NormalizeSite(c.Query.Get("site"))
	var rows []siteRowView
	for _, e := range c.Prefs.Sites() {
		if len(rows) >= maxSiteRows {
			break
		}
		rows = append(rows, siteRowView{Site: e.Site,
			JS: []string{string(e.JavaScript), "js"}, Images: []string{string(e.Images), "images"},
			Popups: []string{string(e.Popups), "popups"}, CB: []string{string(e.ContentBlocking), "cb"},
			Zooms: zoomOptions(e.Zoom, true),
			HL:    e.Site == hl,
		})
	}
	add := ""
	if hl != "" {
		if _, ok := c.Prefs.Site(hl); !ok {
			add = hl
		}
	}
	return execSettings("s-sites", map[string]any{"C": c, "Sites": rows, "AddSite": add})
}

func sitesAction(c *SettingsContext, f url.Values) string {
	site := profile.NormalizeSite(f.Get("site"))
	if site == "" {
		return invalidSiteEntryMsg()
	}
	switch f.Get("op") {
	case "remove":
		if err := c.Prefs.RemoveSite(site); err != nil {
			return saveFailedMsg(err)
		}
		return i18n.T("settings.sites.removed", "Removed the settings of {site}.", "site", site)
	case "add":
		err := c.Prefs.UpdateSite(site, func(s *profile.SiteSettings) {
			s.JavaScript, s.Images = parseToggle(f.Get("js")), parseToggle(f.Get("images"))
		})
		if err != nil {
			return saveFailedMsg(err)
		}
		if _, ok := c.Prefs.Site(site); !ok {
			return i18n.T("settings.sites.choose", "Choose Allow or Block for {site}.", "site", site)
		}
		return sitesSavedMsg(site)
	}
	z, _ := parseZoom(f.Get("zoom"))
	err := c.Prefs.SetSite(site, profile.SiteSettings{JavaScript: parseToggle(f.Get("js")), Images: parseToggle(f.Get("images")),
		Popups: parseToggle(f.Get("popups")), ContentBlocking: parseToggle(f.Get("cb")), Zoom: z})
	if err != nil {
		return saveFailedMsg(err)
	}
	return sitesSavedMsg(site)
}

func sitesSavedMsg(site string) string {
	return i18n.T("settings.sites.saved", "Saved the settings of {site}.", "site", site)
}

// invalidSiteEntryMsg is the Action message for a site field that does
// not hold a site.
func invalidSiteEntryMsg() string {
	return i18n.T("settings.invalid_site_entry", "Enter a valid http(s) site, e.g. example.com.")
}

// invalidSiteMsg is the Action message for a form naming no valid site.
func invalidSiteMsg() string {
	return i18n.T("settings.invalid_site", "Invalid site.")
}

// jsTierLabel names a remembered JavaScript tier.
func jsTierLabel(t profile.JSTier) string {
	switch t {
	case profile.JSFirstParty:
		return i18n.T("settings.js_tier.first_party", "First-party only")
	case profile.JSAllowed:
		return i18n.T("settings.js_tier.allowed", "Allowed")
	}
	return i18n.T("settings.js_tier.blocked", "Blocked")
}

// settingsPage builds about:settings, running a verified section action
// (ic.Action: do=save&section=ID plus the section form's values) first.
func (p *Page) settingsPage(q url.Values, ic *ipCtx) string {
	d := settingsPageData{internalData: internalData{Title: i18n.T("common.settings", "Settings")}}
	prof := p.cfg.Profile
	if prof == nil {
		d.NoProfile = true
		return renderSettings(d)
	}
	sections := settingsSections()
	c := &SettingsContext{Profile: prof, Prefs: prof.Prefs(), Query: url.Values{}, ContentBlocker: p.contentBlocker(), Vault: p.cfg.Vault, ic: ic, dm: p.cfg.Downloads}
	if reg := settingsProfile(prof); reg != prof {
		// a private window shows and edits the regular profile's settings,
		// as Firefox's private windows do (settings_private.go)
		defer p.privateSettingsContext(c, reg)()
	}
	for k, v := range q {
		if !strings.HasPrefix(k, "\x00") {
			c.Query[k] = v
		}
	}
	if ic.Action && q.Get("do") == "save" {
		id := q.Get("section")
		var sec *SettingsSection
		for i := range sections {
			if sections[i].ID == id && sections[i].Action != nil {
				sec = &sections[i]
			}
		}
		if sec == nil {
			d.Msg = i18n.T("settings.unknown_section", "Unknown settings section; nothing was changed.")
		} else {
			c.section = sec.ID
			d.Msg = safeSectionCall(func() string { return sec.Action(c, q) })
			if ic.Auto && isSavedMsg(d.Msg) {
				d.Msg = "" // applied as the control changed: nothing to announce (Chromium)
			}
		}
	}
	d.Private = c.Profile.InMemory()
	d.Dir = c.Profile.Dir()
	d.PrivateWin = c.PrivateWindow
	// sections by group, filtered by the search box (settings_layout.go)
	d.Search = strings.TrimSpace(clipUTF8(c.Query.Get("search"), maxSettingsSearch))
	if sp, ok := lookupSettingsSubPage(c.Query.Get("page")); ok && d.Search == "" {
		for _, s := range sections {
			if s.ID == sp.Section {
				buildSettingsSubPage(&d, sections, s, sp, c) // settings_subpage.go
				return renderSettings(d)
			}
		}
	}
	d.Groups, d.Count = buildSettingsGroups(sections, c, d.Search)
	return renderSettings(d)
}

// safeSectionCall runs a feature's callback; a panic becomes a message.
func safeSectionCall(fn func() string) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = i18n.T("settings.section_failed", "This settings section failed; nothing may have been changed.")
		}
	}()
	return fn()
}

func safeSectionRender(s SettingsSection, c *SettingsContext) (h htmltemplate.HTML) {
	defer func() {
		if r := recover(); r != nil {
			h = htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(i18n.T("settings.section_render_failed", "This section could not be shown.")) + `</p>`)
		}
	}()
	return s.Render(c)
}

func renderSettings(d settingsPageData) string {
	var buf bytes.Buffer
	if err := settingsTemplates.ExecuteTemplate(&buf, "settings", d); err != nil {
		return errorPageHTML("about:settings", err)
	}
	return buf.String()
}

func cloneValues(v url.Values) url.Values {
	out := make(url.Values, len(v))
	for k, vs := range v {
		out[k] = append([]string(nil), vs...)
	}
	return out
}
