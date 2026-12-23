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
	"browser/profile"
)

// about:settings: built from sections. Each section renders its own HTML
// (html/template, everything escaped) and handles its own form
// submissions. Features add or replace sections with
// RegisterSettingsSection. Forms submit with GET to about:settings and
// carry the hidden inputs of SettingsContext.Hidden: the section ID, the
// action marker and the page's single-use token. An Action runs only for
// navigations started by an internal page whose token is valid
// (internalpages.go), so web content, typed or bookmarked URLs can never
// change settings.

// SettingsSection is one section of about:settings.
type SettingsSection struct {
	// ID is the section's anchor and form identifier ([a-z0-9-], at most
	// 40 bytes). Registering an ID again replaces the section.
	ID    string
	Title string
	// Group is an optional heading shared by consecutive sections (e.g.
	// "Privacy and security").
	Group string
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
}

// SettingsContext is passed to section callbacks. They run on the page's
// event loop goroutine.
type SettingsContext struct {
	Profile *profile.Profile
	Prefs   *profile.PrefStore
	// Token is the page's single-use action token.
	Token string
	// Query holds the page's query values (e.g. ?site= from the site
	// information popup).
	Query url.Values
	// ContentBlocker is the page loader's content blocker (nil if none;
	// settings_contentblock.go).
	ContentBlocker *contentblock.Service

	section string
}

// Hidden returns the hidden form inputs every section form must contain.
func (c *SettingsContext) Hidden() htmltemplate.HTML {
	return htmltemplate.HTML(`<input type="hidden" name="do" value="save"><input type="hidden" name="section" value="` +
		htmltemplate.HTMLEscapeString(c.section) + `"><input type="hidden" name="token" value="` +
		htmltemplate.HTMLEscapeString(c.Token) + `">`)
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

const settingsCSS = `
.layout{display:flex;align-items:flex-start}
.side{flex:none;width:190px;padding:16px 0 16px 16px;position:sticky;top:0}
.side a{display:block;padding:6px 12px;color:#333;text-decoration:none;border-radius:0 14px 14px 0}
.side a:hover{background:#e8eefb}
.content{flex:1;max-width:760px;padding:8px 24px 40px}
h2.group{font-size:15px;color:#555;margin:22px 0 6px;font-weight:normal}
section.card{border:1px solid #ddd;border-radius:8px;padding:6px 18px 14px;margin:12px 0;background:#fff}
section.card h3{font-size:16px;margin:10px 0 8px}
.opt{display:flex;align-items:center;gap:10px;padding:7px 0;border-top:1px solid #f0f0f0}
.opt:first-of-type{border-top:0}
.opt .lab{flex:1}
.opt .desc{color:#666;font-size:12px}
.radio label{display:inline;margin-right:14px}
input[type=text]{font-size:14px;padding:4px 6px}
.wide{width:100%;box-sizing:border-box}
.btns{margin-top:10px}
.sgrid{display:grid;grid-template-columns:minmax(0,1fr) 74px 74px 74px 74px 82px 52px 60px;gap:6px;align-items:center;font-size:13px;padding:4px;margin:0;border-bottom:1px solid #eee}
.shead{color:#555;font-size:12px;border-bottom:1px solid #ddd}
.sgrid.hl{background:#fff8d8}
.sname{word-break:break-all}
.placeholder{color:#777;font-style:italic}
`

var settingsTemplates = htmltemplate.Must(htmltemplate.Must(internalTemplates.Clone()).Parse(`
{{define "settings"}}{{template "head" .}}</header>
<style>` + settingsCSS + `</style>
<div class="layout"><nav class="side">{{range .Sections}}<a href="#{{.ID}}">{{.Title}}</a>{{end}}</nav>
<div class="content">
{{if .Msg}}<p class="msg">{{.Msg}}</p>{{end}}
{{if .NoProfile}}<p class="note">No profile is attached to this window.</p>{{else}}
<dl><dt>Profile</dt><dd>{{if .Private}}Private (in memory; nothing is written to disk){{else}}{{.Dir}}{{end}}</dd></dl>
{{range .Sections}}{{if .Group}}<h2 class="group">{{.Group}}</h2>{{end}}<section class="card" id="{{.ID}}"><h3>{{.Title}}</h3>{{.Body}}</section>
{{end}}{{end}}
</div></div></body></html>{{end}}

{{define "s-appearance"}}<form action="about:settings" method="get">{{.C.Hidden}}
<div class="opt"><span class="lab">Theme</span><select name="theme">{{range .Themes}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
<div class="opt"><span class="lab">Dark reading mode for all pages<div class="desc">Forces a dark color scheme on web pages. Ctrl+Shift+D switches it on or off until the browser is closed.</div></span><input type="checkbox" name="forceddark"{{if .P.ForcedDark}} checked{{end}}></div>
<div class="opt"><span class="lab">Page zoom</span><select name="zoom">{{range .Zooms}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
<div class="opt"><span class="lab">Show bookmarks bar</span><input type="checkbox" name="bookmarksbar"{{if .P.ShowBookmarksBar}} checked{{end}}></div>
<div class="btns"><input type="submit" value="Save"></div></form>{{end}}

{{define "s-privacy"}}<form action="about:settings" method="get">{{.C.Hidden}}
<div class="opt"><span class="lab">JavaScript<div class="desc">Sites can run scripts. Per-site exceptions: site information (lock icon) or Site settings below.</div></span><span class="radio"><label><input type="radio" name="js" value="allow"{{if .P.JavaScript}} checked{{end}}> Allowed</label><label><input type="radio" name="js" value="block"{{if not .P.JavaScript}} checked{{end}}> Blocked</label></span></div>
<div class="opt"><span class="lab">Images</span><span class="radio"><label><input type="radio" name="images" value="allow"{{if .P.Images}} checked{{end}}> Show all</label><label><input type="radio" name="images" value="block"{{if not .P.Images}} checked{{end}}> Don't show</label></span></div>
<div class="opt"><span class="lab">Third-party cookies<div class="desc">Cookies of other sites embedded in the page you visit.</div></span><span class="radio"><label><input type="radio" name="cookies3p" value="allow"{{if eq .P.ThirdPartyCookies "allow"}} checked{{end}}> Allow</label><label><input type="radio" name="cookies3p" value="block"{{if eq .P.ThirdPartyCookies "block"}} checked{{end}}> Block</label></span></div>
<div class="opt"><span class="lab">Send a Global Privacy Control signal<div class="desc">Tells sites not to sell or share your data (Sec-GPC header, navigator.globalPrivacyControl).</div></span><input type="checkbox" name="gpc"{{if .P.GPC}} checked{{end}}></div>
<div class="btns"><input type="submit" value="Save"></div></form>{{end}}

{{define "s-clear"}}{{if .Confirm}}<div class="warn"><p><b>Clear the following browsing data now?</b> This cannot be undone.</p><ul>{{range .Confirm}}<li>{{.}}</li>{{end}}</ul>
<form action="about:settings" method="get">{{.C.Hidden}}<input type="hidden" name="step" value="clear">{{range .Keys}}<input type="hidden" name="{{.}}" value="on">{{end}}<input type="submit" value="Clear data"> <a href="about:settings">Cancel</a></form></div>
{{else}}<p class="note">{{.Visits}} history entries, {{.Bookmarks}} bookmarks.</p><form action="about:settings" method="get">{{.C.Hidden}}<input type="hidden" name="step" value="confirm">
<label><input type="checkbox" name="history" checked> Browsing history</label>
<label><input type="checkbox" name="cookies" checked> Cookies</label>
<label><input type="checkbox" name="cache" checked> Cached files</label>
<label><input type="checkbox" name="hsts"> Learned HTTPS-only (HSTS) sites</label>
<label><input type="checkbox" name="sitedata"> Site data (localStorage, IndexedDB)</label>
<div class="btns"><input type="submit" value="Clear…"></div></form>{{end}}{{end}}

{{define "s-search"}}<form action="about:settings" method="get">{{.C.Hidden}}
<div class="opt"><span class="lab">Search engine used in the address bar</span><select name="engine">{{range .Engines}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
<div class="opt"><span class="lab">Custom search URL<div class="desc">Used with "Custom": an http(s) URL where %s stands for the search terms, e.g. https://search.example/?q=%s</div><input type="text" class="wide" name="custom" value="{{.P.CustomSearchURL}}" placeholder="https://…?q=%s"></span></div>
<div class="btns"><input type="submit" value="Save"></div></form>{{end}}

{{define "s-startup"}}<form action="about:settings" method="get">{{.C.Hidden}}
<label><input type="radio" name="startup" value="home"{{if eq .P.StartupMode "home"}} checked{{end}}> Open the home page</label>
<label><input type="radio" name="startup" value="restore"{{if eq .P.StartupMode "restore"}} checked{{end}}> Continue where you left off (reopen the previous tabs)</label>
<label><input type="radio" name="startup" value="blank"{{if eq .P.StartupMode "blank"}} checked{{end}}> Open a blank page</label>
<div class="opt"><span class="lab">Home page<div class="desc">Empty: the built-in start page.</div><input type="text" class="wide" name="home" value="{{.P.HomePage}}" placeholder="https://…"></span></div>
<div class="btns"><input type="submit" value="Save"></div></form>{{end}}

{{define "s-sites"}}{{if not .Sites}}<p class="note">No site has its own settings. Use the site information button (left of the address) or add a site below.</p>{{else}}
<div class="sgrid shead"><span>Site</span><span>JavaScript</span><span>Images</span><span>Pop-ups</span><span>Content blocking</span><span>Zoom</span><span></span><span></span></div>
{{range .Sites}}<form action="about:settings" method="get" class="sgrid{{if .HL}} hl{{end}}">{{$.C.Hidden}}<input type="hidden" name="site" value="{{.Site}}"><span class="sname">{{.Site}}</span>
{{template "tri" .JS}}{{template "tri" .Images}}{{template "tri" .Popups}}{{template "tri" .CB}}
<select name="zoom">{{range .Zooms}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select>
<input type="submit" value="Save"><a class="x" href="{{.Remove}}">Remove</a></form>
{{end}}{{end}}
<form action="about:settings" method="get" style="margin-top:12px">{{.C.Hidden}}<input type="hidden" name="op" value="add">
<div class="opt"><span class="lab">Add a site<input type="text" class="wide" name="site" value="{{.AddSite}}" placeholder="example.com"></span>
<span>JavaScript <select name="js"><option value="">Default</option><option value="allow">Allow</option><option value="block">Block</option></select></span>
<span>Images <select name="images"><option value="">Default</option><option value="allow">Allow</option><option value="block">Block</option></select></span>
<input type="submit" value="Add"></div></form>{{end}}

{{define "tri"}}<select name="{{index . 1}}" title="{{index . 1}}"><option value=""{{if eq (index . 0) ""}} selected{{end}}>Default</option><option value="allow"{{if eq (index . 0) "allow"}} selected{{end}}>Allow</option><option value="block"{{if eq (index . 0) "block"}} selected{{end}}>Block</option></select>{{end}}

{{define "s-reset"}}<form action="about:settings" method="get">{{.C.Hidden}}<div class="opt"><span class="lab">Restore settings to their original defaults<div class="desc">Site settings, bookmarks, history and cookies are kept.</div></span><input type="submit" value="Reset settings"></div></form>{{end}}

{{define "s-placeholder"}}<p class="placeholder">{{.}}</p>{{end}}
`))

type settingsSectionView struct {
	ID, Title, Group string
	Body             htmltemplate.HTML
}

type optView struct {
	V, L string
	Sel  bool
}

type settingsPageData struct {
	internalData
	Sections []settingsSectionView
}

func execSettings(name string, data any) htmltemplate.HTML {
	var buf bytes.Buffer
	if err := settingsTemplates.ExecuteTemplate(&buf, name, data); err != nil {
		return htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(err.Error()) + `</p>`)
	}
	return htmltemplate.HTML(buf.String())
}

// zoomSteps are the zoom choices (percent), as in Chromium.
var zoomSteps = []int{25, 33, 50, 67, 75, 80, 90, 100, 110, 125, 150, 175, 200, 250, 300, 400, 500}

func zoomOptions(cur float64, withDefault bool) []optView {
	var out []optView
	if withDefault {
		out = append(out, optView{V: "", L: "Default", Sel: cur == 0})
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
		out = append(out, optView{V: strconv.Itoa(z), L: strconv.Itoa(z) + "%", Sel: i == best})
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
	}
	return profile.ToggleDefault
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "appearance", Title: "Appearance", Order: 100,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			p := c.Prefs.Get()
			var themes []optView
			for _, t := range [][2]string{{profile.ThemeSystem, "Use system setting"}, {profile.ThemeLight, "Light"}, {profile.ThemeDark, "Dark"}} {
				themes = append(themes, optView{V: t[0], L: t[1], Sel: p.Theme == t[0]})
			}
			return execSettings("s-appearance", map[string]any{"C": c, "P": p, "Themes": themes, "Zooms": zoomOptions(p.DefaultZoom, false)})
		},
		Action: func(c *SettingsContext, f url.Values) string {
			err := c.Prefs.Update(func(p *profile.Prefs) {
				p.Theme = f.Get("theme")
				p.ForcedDark = f.Get("forceddark") == "on"
				p.ShowBookmarksBar = f.Get("bookmarksbar") == "on"
				if z, ok := parseZoom(f.Get("zoom")); ok {
					p.DefaultZoom = z
				}
			})
			return savedMsg(err)
		}})
	RegisterSettingsSection(SettingsSection{ID: "privacy", Title: "JavaScript, images and cookies", Group: "Privacy and security", Order: 200,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			return execSettings("s-privacy", map[string]any{"C": c, "P": c.Prefs.Get()})
		},
		Action: func(c *SettingsContext, f url.Values) string {
			err := c.Prefs.Update(func(p *profile.Prefs) {
				if v := f.Get("js"); v != "" {
					p.JavaScript = v == "allow"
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
	RegisterSettingsSection(SettingsSection{ID: "clear-data", Title: "Clear browsing data", Order: 260,
		Render: renderClearData, Action: clearDataAction})
	RegisterSettingsSection(SettingsSection{ID: "search", Title: "Search engine", Order: 300,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			p := c.Prefs.Get()
			var engines []optView
			for _, e := range profile.SearchEngines {
				engines = append(engines, optView{V: e.ID, L: e.Name, Sel: p.SearchEngine == e.ID})
			}
			engines = append(engines, optView{V: "custom", L: "Custom", Sel: p.SearchEngine == "custom"})
			return execSettings("s-search", map[string]any{"C": c, "P": p, "Engines": engines})
		},
		Action: func(c *SettingsContext, f url.Values) string {
			eng, custom := f.Get("engine"), strings.TrimSpace(f.Get("custom"))
			if custom != "" && !profile.ValidSearchTemplate(custom) {
				return "The custom search URL must be an http(s) URL containing %s; nothing was changed."
			}
			if eng == "custom" && custom == "" {
				return "Enter a custom search URL to use the custom search engine."
			}
			return savedMsg(c.Prefs.Update(func(p *profile.Prefs) {
				p.SearchEngine, p.CustomSearchURL = eng, custom
			}))
		}})
	RegisterSettingsSection(SettingsSection{ID: "startup", Title: "On startup", Order: 400,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			return execSettings("s-startup", map[string]any{"C": c, "P": c.Prefs.Get()})
		},
		Action: func(c *SettingsContext, f url.Values) string {
			home := strings.TrimSpace(f.Get("home"))
			if home != "" && safeLink(home) == "" {
				if safeLink("https://"+home) == "" {
					return "The home page must be an http(s) or file URL; nothing was changed."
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
	RegisterSettingsSection(SettingsSection{ID: "downloads", Title: "Downloads", Order: 500,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			return execSettings("s-placeholder", "Download settings are not available yet.")
		}})
	RegisterSettingsSection(SettingsSection{ID: "sites", Title: "Site settings", Order: 600,
		Render: renderSites, Action: sitesAction})
	RegisterSettingsSection(SettingsSection{ID: "reset", Title: "Reset settings", Order: 900,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			return execSettings("s-reset", map[string]any{"C": c})
		},
		Action: func(c *SettingsContext, f url.Values) string {
			if err := c.Prefs.Reset(); err != nil {
				return "Settings could not be saved: " + err.Error()
			}
			return "Settings were reset to their defaults."
		}})
}

func savedMsg(err error) string {
	if err != nil {
		return "Settings could not be saved: " + err.Error()
	}
	return "Settings saved."
}

// clearKinds are the kinds of browsing data about:settings can clear.
var clearKinds = []struct{ key, label string }{
	{"history", "Browsing history"},
	{"cookies", "Cookies"},
	{"cache", "Cached files"},
	{"hsts", "Learned HTTPS-only (HSTS) sites"},
	{"sitedata", "Site data (localStorage, IndexedDB)"},
}

// clearState carries the confirmation step from Action to Render (the
// same page build).
type clearState struct {
	confirm, keys []string
}

func renderClearData(c *SettingsContext) htmltemplate.HTML {
	d := map[string]any{"C": c, "Visits": c.Profile.History().Len(), "Bookmarks": len(c.Profile.Bookmarks().List())}
	if cs, ok := c.Query["\x00confirm"]; ok && len(cs) > 0 {
		var labels []string
		for _, k := range cs {
			for _, ck := range clearKinds {
				if ck.key == k {
					labels = append(labels, ck.label)
				}
			}
		}
		d["Confirm"], d["Keys"] = labels, cs
	}
	return execSettings("s-clear", d)
}

func clearDataAction(c *SettingsContext, f url.Values) string {
	var keys, labels []string
	for _, k := range clearKinds {
		if f.Get(k.key) == "on" {
			keys = append(keys, k.key)
			labels = append(labels, k.label)
		}
	}
	if len(keys) == 0 {
		return "Nothing selected."
	}
	switch f.Get("step") {
	case "confirm":
		// step 1 → 2: the confirmation form gets the page's fresh token
		c.Query["\x00confirm"] = keys
		return ""
	case "clear":
		prof := c.Profile
		for _, k := range keys {
			switch k {
			case "history":
				prof.History().Clear()
			case "cookies":
				prof.Cookies().Clear()
				prof.ClearNetworkState() // DNS, TLS sessions, connections
				bfSiteDataCleared()
			case "cache":
				prof.Cache().Clear()
			case "hsts":
				prof.HSTS().Clear()
			case "sitedata":
				prof.ClearAllSiteData()
				bfSiteDataCleared()
			}
		}
		_ = prof.Flush()
		return "Cleared: " + strings.Join(labels, ", ") + " (" + time.Now().Format("15:04:05") + ")."
	}
	return ""
}

type siteRowView struct {
	Site                   string
	JS, Images, Popups, CB []string // [value, field name] for the "tri" template
	Zooms                  []optView
	Remove                 htmltemplate.URL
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
			Zooms:  zoomOptions(e.Zoom, true),
			Remove: htmltemplate.URL("about:settings?" + url.Values{"do": {"save"}, "section": {"sites"}, "op": {"remove"}, "site": {e.Site}, "token": {c.Token}}.Encode() + "#sites"),
			HL:     e.Site == hl,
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
		return "Enter a valid http(s) site, e.g. example.com."
	}
	switch f.Get("op") {
	case "remove":
		if err := c.Prefs.RemoveSite(site); err != nil {
			return "Settings could not be saved: " + err.Error()
		}
		return "Removed the settings of " + site + "."
	case "add":
		err := c.Prefs.UpdateSite(site, func(s *profile.SiteSettings) {
			s.JavaScript, s.Images = parseToggle(f.Get("js")), parseToggle(f.Get("images"))
		})
		if err != nil {
			return "Settings could not be saved: " + err.Error()
		}
		if _, ok := c.Prefs.Site(site); !ok {
			return "Choose Allow or Block for " + site + "."
		}
		return "Saved the settings of " + site + "."
	}
	z, _ := parseZoom(f.Get("zoom"))
	err := c.Prefs.SetSite(site, profile.SiteSettings{JavaScript: parseToggle(f.Get("js")), Images: parseToggle(f.Get("images")),
		Popups: parseToggle(f.Get("popups")), ContentBlocking: parseToggle(f.Get("cb")), Zoom: z})
	if err != nil {
		return "Settings could not be saved: " + err.Error()
	}
	return "Saved the settings of " + site + "."
}

// settingsPage builds about:settings, running a verified section action
// first.
func (p *Page) settingsPage(q url.Values, action func() bool) string {
	d := settingsPageData{internalData: internalData{Title: "Settings"}}
	prof := p.cfg.Profile
	if prof == nil {
		d.NoProfile = true
		return renderSettings(d)
	}
	sections := settingsSections()
	c := &SettingsContext{Profile: prof, Prefs: prof.Prefs(), Query: url.Values{}, ContentBlocker: p.contentBlocker()}
	for k, v := range q {
		if k != "token" && !strings.HasPrefix(k, "\x00") {
			c.Query[k] = v
		}
	}
	if do := q.Get("do"); do == "confirm" || do == "clear" {
		// the clear-data form's older URL shape
		q = cloneValues(q)
		q.Set("do", "save")
		q.Set("section", "clear-data")
		q.Set("step", do)
	}
	if q.Get("do") == "save" {
		id := q.Get("section")
		var sec *SettingsSection
		for i := range sections {
			if sections[i].ID == id && sections[i].Action != nil {
				sec = &sections[i]
			}
		}
		switch {
		case !action():
			d.Msg = "This page has expired; nothing was changed. Please try again."
		case sec == nil:
			d.Msg = "Unknown settings section; nothing was changed."
		default:
			c.section = sec.ID
			d.Msg = safeSectionCall(func() string { return sec.Action(c, q) })
		}
	}
	d.Private = prof.InMemory()
	d.Dir = prof.Dir()
	c.Token = newActionToken()
	for _, s := range sections {
		c.section = s.ID
		body := safeSectionRender(s, c)
		d.Sections = append(d.Sections, settingsSectionView{ID: s.ID, Title: s.Title, Group: s.Group, Body: body})
	}
	// only the first section of a group shows its heading
	for i := range d.Sections {
		if i > 0 && d.Sections[i].Group == d.Sections[i-1].Group {
			d.Sections[i].Group = ""
		}
	}
	return renderSettings(d)
}

// safeSectionCall runs a feature's callback; a panic becomes a message.
func safeSectionCall(fn func() string) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = "This settings section failed; nothing may have been changed."
		}
	}()
	return fn()
}

func safeSectionRender(s SettingsSection, c *SettingsContext) (h htmltemplate.HTML) {
	defer func() {
		if r := recover(); r != nil {
			h = `<p class="warn">This section could not be shown.</p>`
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
