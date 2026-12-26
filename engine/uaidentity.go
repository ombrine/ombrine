package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	htmltemplate "html/template"
	"net/url"
	"sort"
	"strings"
	"sync"
	"weak"

	"browser/internal/brand"
	"browser/internal/i18n"
	"browser/netload"
	"browser/profile"
)

// Browser identity (netload/uaidentity.go): the browser and system the
// browser presents itself as, for sites that break with the default.
// A global default (about:settings "Site compatibility") and per-site
// overrides (the site information popup, ui/uaidentity.go) are kept in
// the profile's prefs (extra section "uaIdentity"; pages without a
// profile keep them in memory). The identity of a page is the one of its
// top-level document's site (profile.SiteKey), for all its frames and
// requests, its workers and the site's service workers:
//   - navigations ask netload per hop (WithUserAgentFunc), so a redirect
//     to another site gets that site's identity;
//   - a top-level document's own fetches (subresources, frames) and its
//     window's fetch/XHR/WebSocket/workers carry the document's UA
//     (WithUserAgent), the same string navigator.userAgent shows;
//   - service workers get the identity of their partition's top-level
//     site (webapi.SWConfig.UserAgent).
// A Config.UserAgent (the -ua command-line flag, embedders) wins over
// the stored identities. Desktop site (mobile viewports) turns a mobile
// identity into its desktop form. A change applies to pages loaded
// afterwards; the ui reloads the tab whose site changed.

const (
	uaIdentityKey      = "uaIdentity"
	maxUAIdentitySites = 2000
)

type uaIdentityData struct {
	Default string                   `json:"default,omitempty"`
	Sites   map[string]uaIdentityRec `json:"sites,omitempty"`
}

type uaIdentityRec struct {
	ID string `json:"id"`
	At int64  `json:"at,omitempty"` // last change (Unix seconds), for eviction
}

// uaIDMem holds the identities of pages without a profile.
var uaIDMem struct {
	mu   sync.Mutex
	data uaIdentityData
}

// uaIDCache keeps the parsed section of recent stores (keyed by the raw
// JSON, so any change is seen).
var uaIDCache struct {
	mu sync.Mutex
	m  map[*profile.PrefStore]uaIDCached
}

type uaIDCached struct {
	raw  []byte
	data uaIdentityData
}

// uaIDMu serializes read-modify-write of the stored identities.
var uaIDMu sync.Mutex

func parseUAIdentityData(raw []byte) uaIdentityData {
	var d uaIdentityData
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &d)
	}
	out := uaIdentityData{}
	if id, ok := netload.ParseUAIdentity(d.Default); ok && !id.IsAuto() {
		out.Default = id.String()
	}
	for k, v := range d.Sites {
		id, ok := netload.ParseUAIdentity(v.ID)
		if !ok || canonGPUSite(k) != k || len(out.Sites) >= maxUAIdentitySites {
			continue
		}
		if out.Sites == nil {
			out.Sites = map[string]uaIdentityRec{}
		}
		out.Sites[k] = uaIdentityRec{ID: id.String(), At: v.At}
	}
	return out
}

// loadUAIdentity returns the stored identities of ps (nil: in memory).
func loadUAIdentity(ps *profile.PrefStore) uaIdentityData {
	if ps == nil {
		uaIDMem.mu.Lock()
		defer uaIDMem.mu.Unlock()
		return uaIDMem.data
	}
	raw := ps.Extra(uaIdentityKey)
	uaIDCache.mu.Lock()
	defer uaIDCache.mu.Unlock()
	if c, ok := uaIDCache.m[ps]; ok && bytes.Equal(c.raw, raw) {
		return c.data
	}
	d := parseUAIdentityData(raw)
	if uaIDCache.m == nil || len(uaIDCache.m) >= 32 {
		uaIDCache.m = map[*profile.PrefStore]uaIDCached{}
	}
	uaIDCache.m[ps] = uaIDCached{raw: raw, data: d}
	return d
}

func saveUAIdentity(ps *profile.PrefStore, d uaIdentityData) error {
	if len(d.Sites) > maxUAIdentitySites { // evict the oldest
		keys := make([]string, 0, len(d.Sites))
		for k := range d.Sites {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if a, b := d.Sites[keys[i]].At, d.Sites[keys[j]].At; a != b {
				return a < b
			}
			return keys[i] < keys[j]
		})
		for _, k := range keys[:len(keys)-maxUAIdentitySites] {
			delete(d.Sites, k)
		}
	}
	if ps == nil {
		uaIDMem.mu.Lock()
		uaIDMem.data = d
		uaIDMem.mu.Unlock()
		return nil
	}
	var raw json.RawMessage
	if d.Default != "" || len(d.Sites) > 0 {
		var err error
		if raw, err = json.Marshal(d); err != nil {
			return err
		}
	}
	return ps.SetExtra(uaIdentityKey, raw)
}

// copySites returns d with its own Sites map (the loaded one is shared
// with the cache).
func (d uaIdentityData) copySites() uaIdentityData {
	m := make(map[string]uaIdentityRec, len(d.Sites)+1)
	for k, v := range d.Sites {
		m[k] = v
	}
	d.Sites = m
	return d
}

func mustUAIdentity(s string) netload.UAIdentity {
	id, _ := netload.ParseUAIdentity(s)
	return id
}

// UAIdentityDefault is the global identity of ps (nil: pages without a
// profile); Automatic unless the user chose another. An identity that
// does not exist on this device reads as Automatic.
func UAIdentityDefault(ps *profile.PrefStore) netload.UAIdentity {
	id := mustUAIdentity(loadUAIdentity(ps).Default)
	if !id.Valid(netload.DeviceUAOS()) {
		return netload.UAIdentity{}
	}
	return id
}

// SetUAIdentityDefault stores the global identity.
func SetUAIdentityDefault(ps *profile.PrefStore, id netload.UAIdentity) error {
	if !id.Valid(netload.DeviceUAOS()) {
		return errors.New("engine: invalid browser identity")
	}
	uaIDMu.Lock()
	defer uaIDMu.Unlock()
	d := loadUAIdentity(ps).copySites()
	d.Default = ""
	if !id.IsAuto() {
		d.Default = id.String()
	}
	return saveUAIdentity(ps, d)
}

// UAIdentitySite returns the identity stored for a site (a
// profile.SiteKey); ok false when the site has none.
func UAIdentitySite(ps *profile.PrefStore, site string) (netload.UAIdentity, bool) {
	s := canonGPUSite(site)
	if s == "" {
		return netload.UAIdentity{}, false
	}
	r, ok := loadUAIdentity(ps).Sites[s]
	if !ok {
		return netload.UAIdentity{}, false
	}
	id := mustUAIdentity(r.ID)
	if !id.Valid(netload.DeviceUAOS()) {
		return netload.UAIdentity{}, false
	}
	return id, true
}

// SetUAIdentitySite stores a site's identity (an explicit Automatic too:
// it then ignores the global default).
func SetUAIdentitySite(ps *profile.PrefStore, site string, id netload.UAIdentity) error {
	s := canonGPUSite(site)
	if s == "" {
		return errors.New("engine: invalid site")
	}
	if !id.Valid(netload.DeviceUAOS()) {
		return errors.New("engine: invalid browser identity")
	}
	uaIDMu.Lock()
	defer uaIDMu.Unlock()
	d := loadUAIdentity(ps).copySites()
	d.Sites[s] = uaIdentityRec{ID: id.String(), At: permNow().Unix()}
	return saveUAIdentity(ps, d)
}

// ClearUAIdentitySite forgets a site's identity ("" = every site's).
func ClearUAIdentitySite(ps *profile.PrefStore, site string) error {
	uaIDMu.Lock()
	defer uaIDMu.Unlock()
	d := loadUAIdentity(ps).copySites()
	if site == "" {
		d.Sites = nil
	} else {
		s := canonGPUSite(site)
		if _, ok := d.Sites[s]; !ok {
			return nil
		}
		delete(d.Sites, s)
	}
	return saveUAIdentity(ps, d)
}

// UAIdentitySiteEntry is one stored site identity.
type UAIdentitySiteEntry struct {
	Site     string
	Identity netload.UAIdentity
}

// UAIdentitySites lists the stored site identities, sorted by site.
func UAIdentitySites(ps *profile.PrefStore) []UAIdentitySiteEntry {
	d := loadUAIdentity(ps)
	out := make([]UAIdentitySiteEntry, 0, len(d.Sites))
	dev := netload.DeviceUAOS()
	for k, v := range d.Sites {
		if id := mustUAIdentity(v.ID); id.Valid(dev) {
			out = append(out, UAIdentitySiteEntry{Site: k, Identity: id})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Site < out[j].Site })
	return out
}

// UAIdentityFor is the identity in force for a top-level URL: the site's,
// else the global default.
func UAIdentityFor(ps *profile.PrefStore, top *url.URL) netload.UAIdentity {
	if top != nil {
		if id, ok := UAIdentitySite(ps, profile.SiteKey(top)); ok {
			return id
		}
	}
	return UAIdentityDefault(ps)
}

// NormalizeUAIdentity turns a combination that does not exist on this
// device into the nearest one that does: the tools have no system,
// Safari moves to macOS, another browser to this device's system.
func NormalizeUAIdentity(id netload.UAIdentity) netload.UAIdentity {
	dev := netload.DeviceUAOS()
	if id.Browser.IsTool() {
		return netload.UAIdentity{Browser: id.Browser}
	}
	if id.Valid(dev) {
		return id
	}
	if id.Browser == netload.UABrowserSafari {
		return netload.UAIdentity{Browser: id.Browser, OS: netload.UAOSMacOS}
	}
	return netload.UAIdentity{Browser: id.Browser}
}

// identityPrefs is the store of the page's identities (nil without a
// profile: the in-memory one).
func (p *Page) identityPrefs() *profile.PrefStore {
	if p.cfg.Profile == nil {
		return nil
	}
	return p.cfg.Profile.Prefs()
}

// uaForTop is the User-Agent of the page's documents and requests whose
// top-level URL is top ("" = the loader's). Any goroutine.
func (p *Page) uaForTop(top *url.URL) string {
	desk := p.desktopSite()
	fixed := p.cfg.UserAgent
	if fixed == "" {
		id := UAIdentityFor(p.identityPrefs(), top)
		if !id.IsAuto() {
			return id.Resolve(desk).UA
		}
		if !desk {
			return ""
		}
		fixed = p.loader.UserAgent
		if fixed == "" {
			return netload.UAIdentity{}.Resolve(true).UA
		}
	}
	if !desk {
		return fixed
	}
	if pr := netload.UAProfileOf(fixed); pr.Exact {
		return pr.Identity.Resolve(true).UA
	}
	return netload.DesktopSiteUA()
}

// docUA is the User-Agent of ds's page for its top-level document ("" =
// the loader's).
func (ds *docState) docUA() string {
	top := ds.topDoc()
	if top == nil {
		return ds.p.uaForTop(nil)
	}
	return ds.p.uaForTop(top.url)
}

// uaContext gives the page's navigations the identity of each hop's
// site (and Desktop site's desktop UA). The page is held weakly.
func (p *Page) uaContext(ctx context.Context) context.Context {
	wp := weak.Make(p)
	return netload.WithUserAgentFunc(ctx, func(top *url.URL) string {
		if p := wp.Value(); p != nil {
			return p.uaForTop(top)
		}
		return ""
	})
}

// docUAContext fixes the UA of a top-level document's fetches at u.
func (p *Page) docUAContext(ctx context.Context, u *url.URL) context.Context {
	return netload.WithUserAgent(ctx, p.uaForTop(u))
}

// defaultIdentityUA is the User-Agent of sites without their own
// identity (about:settings, About).
func defaultIdentityUA(ps *profile.PrefStore) string {
	if id := UAIdentityDefault(ps); !id.IsAuto() {
		return id.Resolve(false).UA
	}
	return netload.DefaultUserAgent
}

// swUserAgent is the User-Agent of service workers of a partition whose
// top-level site is topSite ("" = the loader's): Config.UserAgent, else
// the site's stored identity (never Desktop site: a registry serves
// every tab).
func swUserAgent(ps *profile.PrefStore, fixed, topSite string) string {
	if fixed != "" {
		return fixed
	}
	var top *url.URL
	if topSite != "" {
		top, _ = netload.ParseURL(topSite + "/")
	}
	id := UAIdentityFor(ps, top)
	if id.IsAuto() {
		return ""
	}
	return id.Resolve(false).UA
}

// ---------------------------------------------------------------------------
// Labels (about:settings, the site information popup)

// UABrowserLabel is a browser choice's label.
func UABrowserLabel(b netload.UABrowser) string {
	switch b {
	case netload.UABrowserAuto:
		return i18n.T("uaid.browser_auto", "Automatic ({name})", "name", brand.Name)
	case netload.UABrowserChrome:
		return "Chrome"
	case netload.UABrowserEdge:
		return "Edge"
	case netload.UABrowserFirefox:
		return "Firefox"
	case netload.UABrowserSafari:
		return "Safari"
	case netload.UABrowserCurl, netload.UABrowserWget:
		return i18n.T("uaid.tool", "Command-line tool: {tool}", "tool", string(b))
	}
	return string(b)
}

// UAOSLabel is a system choice's label.
func UAOSLabel(o netload.UAOS) string {
	switch o {
	case netload.UAOSAuto:
		return i18n.T("uaid.os_auto", "Automatic (this device: {os})", "os", uaOSName(netload.DeviceUAOS()))
	}
	return uaOSName(o)
}

func uaOSName(o netload.UAOS) string {
	switch o {
	case netload.UAOSWindows:
		return "Windows"
	case netload.UAOSMacOS:
		return "macOS"
	case netload.UAOSLinux:
		return "Linux"
	case netload.UAOSAndroid:
		return "Android"
	case netload.UAOSIOS:
		return "iOS"
	}
	return string(o)
}

// UAIdentityLabel is an identity's label: "Automatic (recommended)",
// "Firefox on Linux", "Command-line tool: curl".
func UAIdentityLabel(id netload.UAIdentity) string {
	switch {
	case id.IsAuto():
		return i18n.T("uaid.auto", "Automatic (recommended)")
	case id.Browser.IsTool():
		return UABrowserLabel(id.Browser)
	}
	b := UABrowserLabel(id.Browser)
	if id.Browser == netload.UABrowserAuto {
		b = brand.Name
	}
	o := id.OS
	if o == netload.UAOSAuto {
		o = netload.DeviceUAOS()
	}
	return i18n.T("uaid.on", "{browser} on {os}", "browser", b, "os", uaOSName(o))
}

// UAIdentityHelp is the help text shown with the choice.
func UAIdentityHelp() string {
	return i18n.T("uaid.help", "By default, {name} sends a Firefox-compatible user agent with its own name at the end. If a site doesn't work, it may work when {name} presents itself as another browser or system. This only changes how {name} identifies itself to sites (its user agent): pages are still shown by {name}'s own engine, so a feature it lacks stays missing. A rare identity can make you easier to recognize across sites. The command-line tools (curl, wget) make sites send text-only or very different pages, if anything.", "name", brand.Name)
}

// ---------------------------------------------------------------------------
// about:settings "Site compatibility" (Site settings)

var uaIDSettingsT = htmltemplate.Must(htmltemplate.New("uaid").Funcs(i18n.Funcs()).Parse(`
{{define "uaid-select"}}<select name="b" aria-label="{{T "uaid.browser" "Browser"}}">{{range .Browsers}}<option value="{{.V}}"{{if .On}} selected{{end}}>{{.L}}</option>{{end}}</select>
<select name="o" aria-label="{{T "uaid.os" "Operating system"}}"{{if .Tool}} disabled{{end}}>{{range .OSes}}<option value="{{.V}}"{{if .On}} selected{{end}}{{if .Off}} disabled{{end}}>{{.L}}</option>{{end}}</select>{{end}}
{{define "s-uaid"}}<p class="desc">{{.Help}}</p>
<form action="about:settings" method="get" data-apply="change" class="opt" id="uaid-default">{{.C.Hidden}}<input type="hidden" name="op" value="default">
<span class="lab">{{T "uaid.default_label" "Browser identity for all sites"}}<div class="desc">{{.DefaultLabel}}</div></span>
{{template "uaid-select" .Default}}</form>
<h3 class="sub">{{T "uaid.sites" "Sites with their own identity"}}</h3>
{{if not .Sites}}<p class="note">{{T "uaid.none" "No site has its own identity. Choose one with the site information button (left of the address) or here."}}</p>{{else}}
{{range .Sites}}<form action="about:settings" method="get" data-apply="change" class="opt" id="uaid-{{.ID}}">{{$.C.Hidden}}<input type="hidden" name="op" value="site"><input type="hidden" name="site" value="{{.Site}}">
<span class="lab sname">{{.Site}}</span>{{template "uaid-select" .Sel}}
<button name="do2" value="reset" type="submit" aria-label="{{T "uaid.reset_label" "Reset the browser identity of {site}" "site" .Site}}">{{T "common.reset" "Reset"}}</button></form>
{{end}}{{end}}
<form action="about:settings" method="get" class="opt" id="uaid-add">{{.C.Hidden}}<input type="hidden" name="op" value="add">
<label>{{T "uaid.add_label" "Add a site"}} <input type="text" name="site" placeholder="example.com" maxlength="253" autocomplete="off"></label>
{{template "uaid-select" .Add}}
<button type="submit">{{T "common.add" "Add"}}</button></form>{{end}}`))

type uaIDOpt struct {
	V, L    string
	On, Off bool
}

type uaIDSel struct {
	Browsers, OSes []uaIDOpt
	Tool           bool
}

func uaIDSelect(id netload.UAIdentity) uaIDSel {
	dev := netload.DeviceUAOS()
	var s uaIDSel
	for _, b := range netload.UABrowsers {
		v := string(b)
		if v == "" {
			v = "auto"
		}
		s.Browsers = append(s.Browsers, uaIDOpt{V: v, L: UABrowserLabel(b), On: b == id.Browser})
	}
	s.Tool = id.Browser.IsTool()
	for _, o := range netload.UAOSes {
		v := string(o)
		if v == "" {
			v = "auto"
		}
		ok := (netload.UAIdentity{Browser: id.Browser, OS: o}).Valid(dev)
		s.OSes = append(s.OSes, uaIDOpt{V: v, L: UAOSLabel(o), On: o == id.OS, Off: !ok && !s.Tool})
	}
	return s
}

type uaIDSiteRow struct {
	ID, Site string
	Sel      uaIDSel
}

func renderUAIdentitySettings(c *SettingsContext) htmltemplate.HTML {
	def := UAIdentityDefault(c.Prefs)
	var rows []uaIDSiteRow
	for i, e := range UAIdentitySites(c.Prefs) {
		rows = append(rows, uaIDSiteRow{ID: itoa(i), Site: e.Site, Sel: uaIDSelect(e.Identity)})
		if len(rows) >= 200 {
			break
		}
	}
	data := map[string]any{"C": c, "Help": UAIdentityHelp(), "Default": uaIDSelect(def), "DefaultLabel": UAIdentityLabel(def),
		"Sites": rows, "Add": uaIDSelect(def)}
	var b strings.Builder
	if err := uaIDSettingsT.ExecuteTemplate(&b, "s-uaid", data); err != nil {
		return ""
	}
	return htmltemplate.HTML(b.String())
}

// uaIDForm reads the browser and system selects of a form (normalized to
// a combination that exists here).
func uaIDForm(f url.Values) (netload.UAIdentity, bool) {
	var id netload.UAIdentity
	b := f.Get("b")
	if b != "auto" {
		id.Browser = netload.UABrowser(b)
	}
	known := false
	for _, x := range netload.UABrowsers {
		known = known || x == id.Browser
	}
	if !known || b == "" {
		return netload.UAIdentity{}, false
	}
	if o := f.Get("o"); o != "" && o != "auto" {
		for _, x := range netload.UAOSes {
			if string(x) == o {
				id.OS = x
			}
		}
	}
	return NormalizeUAIdentity(id), true
}

func uaIDSettingsAction(c *SettingsContext, f url.Values) string {
	switch f.Get("op") {
	case "default":
		id, ok := uaIDForm(f)
		if !ok {
			return ""
		}
		return savedMsg(SetUAIdentityDefault(c.Prefs, id))
	case "site":
		s := canonGPUSite(f.Get("site"))
		if s == "" {
			return ""
		}
		if f.Get("do2") == "reset" {
			return savedMsg(ClearUAIdentitySite(c.Prefs, s))
		}
		id, ok := uaIDForm(f)
		if !ok {
			return ""
		}
		return savedMsg(SetUAIdentitySite(c.Prefs, s, id))
	case "add":
		s := hwvSiteInput(f.Get("site"))
		if s == "" {
			return i18n.T("uaid.bad_site", "Enter a site such as example.com.")
		}
		id, ok := uaIDForm(f)
		if !ok {
			return ""
		}
		return savedMsg(SetUAIdentitySite(c.Prefs, s, id))
	}
	return ""
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "site-compat", Title: "Site compatibility", TitleMsg: i18n.M("settings.section.site_compat", "Site compatibility"),
		Group: SettingsGroupSites, Order: 618,
		Keywords:    "user agent useragent browser identity compatibility chrome edge firefox safari curl wget windows macos linux android ios broken site",
		KeywordsMsg: i18n.M("uaid.keywords", "browser identity compatibility broken site"),
		Render:      renderUAIdentitySettings, Action: uaIDSettingsAction})
}
