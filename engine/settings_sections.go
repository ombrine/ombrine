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
	"browser/netload"
	"browser/profile"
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
	// Query holds the page's query values (e.g. ?site= from the site
	// information popup).
	Query url.Values
	// ContentBlocker is the page loader's content blocker (nil if none;
	// settings_contentblock.go).
	ContentBlocker *contentblock.Service

	section string
	ic      *ipCtx            // the page build (internalchannel.go)
	dm      *download.Manager // download history (clear browsing data)
	clear   *clearDialog      // the clear browsing data dialog to show
	closed  bool              // a dialog was closed by this action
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
{{if .NoProfile}}<p class="note">No profile is attached to this window.</p>{{else}}
<dl><dt>Profile</dt><dd>{{if .Private}}Private (in memory; nothing is written to disk){{else}}{{.Dir}}{{end}}</dd></dl>
{{range .Sections}}{{if .Group}}<h2 class="group">{{.Group}}</h2>{{end}}<section class="card" id="{{.ID}}"><h3>{{.Title}}</h3>{{.Body}}</section>
{{end}}{{end}}
</div></div>
{{if .Msg}}<div id="toast" class="toast" role="status">{{.Msg}}</div>{{end}}
</body></html>{{end}}

{{define "s-appearance"}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}
<div class="opt"><span class="lab">Theme</span><select name="theme">{{range .Themes}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
<div class="opt"><span class="lab">Dark reading mode for all pages<div class="desc">Forces a dark color scheme on web pages. Ctrl+Shift+D switches it on or off until the browser is closed.</div></span><input type="checkbox" name="forceddark"{{if .P.ForcedDark}} checked{{end}}></div>
<div class="opt"><span class="lab">Page zoom</span><select name="zoom">{{range .Zooms}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
<div class="opt"><span class="lab">Show bookmarks bar</span><input type="checkbox" name="bookmarksbar"{{if .P.ShowBookmarksBar}} checked{{end}}></div>
</form>{{end}}

{{define "s-privacy"}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}
<div class="opt"><span class="lab">JavaScript<div class="desc">Allow a site with the JS button right of the address bar; pin it to remember. Covers the page's frames too.</div></span><select name="js"><option value="block"{{if not .P.JavaScript}} selected{{end}}>Blocked by default (allow per site)</option><option value="allow"{{if .P.JavaScript}} selected{{end}}>Allowed by default</option></select></div>
<div class="opt"><span class="lab">Images</span><span class="radio"><label><input type="radio" name="images" value="allow"{{if .P.Images}} checked{{end}}> Show all</label><label><input type="radio" name="images" value="block"{{if not .P.Images}} checked{{end}}> Don't show</label></span></div>
<div class="opt"><span class="lab">Third-party cookies<div class="desc">Cookies of other sites embedded in the page you visit.</div></span><span class="radio"><label><input type="radio" name="cookies3p" value="allow"{{if eq .P.ThirdPartyCookies "allow"}} checked{{end}}> Allow</label><label><input type="radio" name="cookies3p" value="block"{{if eq .P.ThirdPartyCookies "block"}} checked{{end}}> Block</label></span></div>
<div class="opt"><span class="lab">Send a Global Privacy Control signal<div class="desc">Tells sites not to sell or share your data (Sec-GPC header, navigator.globalPrivacyControl).</div></span><input type="checkbox" name="gpc"{{if .P.GPC}} checked{{end}}></div>
</form>
<div class="opt" id="js-sites"><span class="lab">Remembered JavaScript choices<div class="desc">{{if .JSSites}}Sites pinned with the JavaScript button (or set in Site settings below).{{else}}None yet: allow a site with the JavaScript button, then pin it.{{end}}</div></span></div>
{{range .JSSites}}<form action="about:settings" method="get" class="opt" id="js-site-{{.Site}}">{{$.C.Hidden}}<input type="hidden" name="site" value="{{.Site}}"><span class="lab">{{.Site}}<div class="desc">{{if .Allow}}Allowed{{else}}Blocked{{end}}</div></span><button type="submit" class="link danger" name="op" value="jsforget">Forget</button></form>
{{end}}{{end}}

{{define "s-clear"}}<form action="about:settings" method="get">{{.C.Hidden}}<div class="opt"><span class="lab">Clear history, cookies, cache and more<div class="desc">{{.Visits}} history entries, {{.Bookmarks}} bookmarks (bookmarks are never cleared).</div></span><button type="submit" name="step" value="dialog">Clear browsing data…</button></div></form>
{{with .Dialog}}<div class="modal"><div class="dlg" role="dialog" aria-modal="true" aria-labelledby="cbd-title"><h2 id="cbd-title">Clear browsing data</h2>
<form action="about:settings" method="get" data-apply="change">{{$.C.Hidden}}<input type="hidden" name="dlg" value="1">
<div class="row2"><label for="cbd-range" style="padding:0">Time range</label><select id="cbd-range" name="range" autofocus>{{range .Ranges}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
{{range .Kinds}}<label><input type="checkbox" name="{{.Key}}"{{if .On}} checked{{end}}><span><span class="t">{{.Label}}</span><span class="d">{{.Desc}}</span></span></label>
{{end}}<div class="acts2"><button type="submit" name="step" value="cancel" data-cancel>Cancel</button><button type="submit" class="primary" name="step" value="clear" data-guard{{if not .Any}} disabled{{end}}>Clear data</button></div></form></div></div>{{end}}{{end}}

{{define "s-search"}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}
<div class="opt"><span class="lab">Search engine used in the address bar</span><select name="engine">{{range .Engines}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
<div class="opt"><span class="lab">Custom search URL<div class="desc">Used with "Custom": an http(s) URL where %s stands for the search terms, e.g. https://search.example/?q=%s</div><input type="text" class="wide" name="custom" value="{{.P.CustomSearchURL}}" placeholder="https://…?q=%s"></span></div>
</form>{{end}}

{{define "s-startup"}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}
<label><input type="radio" name="startup" value="home"{{if eq .P.StartupMode "home"}} checked{{end}}> Open the home page</label>
<label><input type="radio" name="startup" value="restore"{{if eq .P.StartupMode "restore"}} checked{{end}}> Continue where you left off (reopen the previous tabs)</label>
<label><input type="radio" name="startup" value="blank"{{if eq .P.StartupMode "blank"}} checked{{end}}> Open a blank page</label>
<div class="opt"><span class="lab">Home page<div class="desc">Empty: the built-in start page.</div><input type="text" class="wide" name="home" value="{{.P.HomePage}}" placeholder="https://…"></span></div>
</form>{{end}}

{{define "s-sites"}}{{if not .Sites}}<p class="note">No site has its own settings. Use the site information button (left of the address) or add a site below.</p>{{else}}
<div class="sgrid shead"><span>Site</span><span>JavaScript</span><span>Images</span><span>Pop-ups</span><span>Content blocking</span><span>Zoom</span><span></span><span></span></div>
{{range .Sites}}<form action="about:settings" method="get" data-apply="change" class="sgrid{{if .HL}} hl{{end}}" id="site-{{.Site}}">{{$.C.Hidden}}<input type="hidden" name="site" value="{{.Site}}"><span class="sname">{{.Site}}</span>
{{template "tri" .JS}}{{template "tri" .Images}}{{template "tri" .Popups}}{{template "tri" .CB}}
<select name="zoom">{{range .Zooms}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select>
<span></span><button type="submit" class="link danger" name="op" value="remove">Remove</button></form>
{{end}}{{end}}
<form action="about:settings" method="get" style="margin-top:12px" id="site-add">{{.C.Hidden}}<input type="hidden" name="op" value="add">
<div class="opt"><span class="lab">Add a site<input type="text" class="wide" name="site" value="{{.AddSite}}" placeholder="example.com"></span>
<span>JavaScript <select name="js"><option value="">Default</option><option value="allow">Allow</option><option value="block">Block</option></select></span>
<span>Images <select name="images"><option value="">Default</option><option value="allow">Allow</option><option value="block">Block</option></select></span>
<input type="submit" value="Add"></div></form>{{end}}

{{define "tri"}}<select name="{{index . 1}}" title="{{index . 1}}"><option value=""{{if eq (index . 0) ""}} selected{{end}}>Default</option><option value="allow"{{if eq (index . 0) "allow"}} selected{{end}}>Allow</option><option value="block"{{if eq (index . 0) "block"}} selected{{end}}>Block</option></select>{{end}}

{{define "s-reset"}}<form action="about:settings" method="get">{{.C.Hidden}}<div class="opt"><span class="lab">Restore settings to their original defaults<div class="desc">Site settings, bookmarks, history and cookies are kept.</div></span><button type="submit" name="op" value="reset">Reset settings</button></div></form>{{end}}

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
			type jsSite struct {
				Site  string
				Allow bool
			}
			var js []jsSite
			for _, e := range c.Prefs.Sites() {
				if e.JavaScript != profile.ToggleDefault && len(js) < maxSiteRows {
					js = append(js, jsSite{e.Site, e.JavaScript == profile.ToggleAllow})
				}
			}
			return execSettings("s-privacy", map[string]any{"C": c, "P": c.Prefs.Get(), "JSSites": js})
		},
		Action: func(c *SettingsContext, f url.Values) string {
			if f.Get("op") == "jsforget" {
				// a remembered JavaScript choice (the toolbar's pin)
				site := profile.NormalizeSite(f.Get("site"))
				if site == "" {
					return "Enter a valid http(s) site, e.g. example.com."
				}
				err := c.Prefs.UpdateSite(site, func(s *profile.SiteSettings) { s.JavaScript = profile.ToggleDefault })
				if err != nil {
					return "Settings could not be saved: " + err.Error()
				}
				return "Forgot the JavaScript choice for " + site + "."
			}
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

// clearKinds are the kinds of browsing data the "Clear browsing data"
// dialog clears (Chromium's dialog, without the password manager and
// autofill kinds, which live on about:passwords and about:addresses).
var clearKinds = []struct {
	key, label string
	def        bool // checked when the dialog opens
}{
	{"history", "Browsing history", true},
	{"downloads", "Download history", true},
	{"cookies", "Cookies and other site data", true},
	{"cache", "Cached images and files", true},
	{"hsts", "Learned HTTPS-only (HSTS) sites", false},
}

// clearRanges are the time ranges of the dialog (Chromium's).
var clearRanges = []struct {
	key, label string
	d          time.Duration // 0: all time
}{
	{"hour", "Last hour", time.Hour},
	{"day", "Last 24 hours", 24 * time.Hour},
	{"week", "Last 7 days", 7 * 24 * time.Hour},
	{"4weeks", "Last 4 weeks", 28 * 24 * time.Hour},
	{"all", "All time", 0},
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
	d := map[string]any{"C": c, "Visits": c.Profile.History().Len(), "Bookmarks": len(c.Profile.Bookmarks().List())}
	cd := c.clear
	if cd == nil && !c.closed && c.ic != nil && c.ic.Frag == "clear-data" {
		cd = defaultClearDialog() // about:settings#clear-data (Ctrl+Shift+Delete)
	}
	if cd != nil {
		since := clearSince(cd.rng, time.Now())
		var ranges []optView
		for _, r := range clearRanges {
			ranges = append(ranges, optView{V: r.key, L: r.label, Sel: r.key == cd.rng})
		}
		var kinds []clearKindView
		anyOn := false
		for _, k := range clearKinds {
			kinds = append(kinds, clearKindView{Key: k.key, Label: k.label, On: cd.kind[k.key], Desc: clearCounter(c, k.key, since)})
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
	plural := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return strconv.Itoa(n) + " " + many
	}
	switch key {
	case "history":
		n := 0
		if since.IsZero() {
			n = len(prof.History().Query("", time.Time{}, maxClearCount+1))
		} else {
			for _, v := range prof.History().Query("", time.Time{}, maxClearCount+1) {
				if !v.Time.Before(since) {
					n++
				}
			}
		}
		switch {
		case n == 0:
			return "None"
		case n > maxClearCount:
			return "More than " + strconv.Itoa(maxClearCount) + " entries"
		}
		return plural(n, "entry", "entries")
	case "downloads":
		if c.dm == nil {
			return "None"
		}
		n := 0
		for _, it := range c.dm.List() {
			if clearableDownload(it, since) {
				n++
			}
		}
		if n == 0 {
			return "None"
		}
		return plural(n, "download", "downloads") + " (the files are kept)"
	case "cookies":
		sites := map[string]bool{}
		for _, ck := range prof.Cookies().All() {
			if since.IsZero() || !ck.Created.Before(since) {
				sites[profile.SiteOf("https://"+ck.Domain)] = true
			}
		}
		if len(sites) == 0 {
			return "Signs you out of most sites"
		}
		return "From " + plural(len(sites), "site", "sites") + ". Signs you out of most sites."
	case "cache":
		size := prof.Cache().Size()
		if dc := prof.DiskCache(); dc != nil {
			size += dc.Size()
		}
		if size < 1<<20 {
			return "Frees up less than 1 MB"
		}
		return "Frees up " + FormatBytes(size)
	case "hsts":
		return "Sites that asked to be opened only over HTTPS; they are learned again on the next visit"
	}
	return ""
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
	labels := clearBrowsingData(c.Profile, c.dm, cd.kind, clearSince(cd.rng, time.Now()))
	c.closeDialog()
	if len(labels) == 0 {
		return "Nothing was selected."
	}
	return "Cleared " + strings.ToLower(strings.Join(labels, ", ")) + "."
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
			labels = append(labels, k.label)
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
		bfSiteDataCleared()
	}
	if kind["cache"] {
		prof.Cache().Clear()
	}
	if kind["hsts"] {
		prof.HSTS().Clear()
	}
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
// (ic.Action: do=save&section=ID plus the section form's values) first.
func (p *Page) settingsPage(q url.Values, ic *ipCtx) string {
	d := settingsPageData{internalData: internalData{Title: "Settings"}}
	prof := p.cfg.Profile
	if prof == nil {
		d.NoProfile = true
		return renderSettings(d)
	}
	sections := settingsSections()
	c := &SettingsContext{Profile: prof, Prefs: prof.Prefs(), Query: url.Values{}, ContentBlocker: p.contentBlocker(), ic: ic, dm: p.cfg.Downloads}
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
			d.Msg = "Unknown settings section; nothing was changed."
		} else {
			c.section = sec.ID
			d.Msg = safeSectionCall(func() string { return sec.Action(c, q) })
			if ic.Auto && (d.Msg == "Settings saved." || d.Msg == "Saved.") {
				d.Msg = "" // applied as the control changed: nothing to announce (Chromium)
			}
		}
	}
	d.Private = prof.InMemory()
	d.Dir = prof.Dir()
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
