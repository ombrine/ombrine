package engine

import (
	"bytes"
	htmltemplate "html/template"
	"net/url"
	"runtime"
	"slices"
	"strings"

	"browser/contentblock"
	"browser/doh"
	"browser/internal/brand"
	"browser/internal/i18n"
	"browser/profile"
)

// The first-run page (about:welcome): shown once per new profile by the
// GUI (firstrun.go, ui/firstrun.go) and reopened from the menu
// ("Welcome and tour"). It lets the user pick a starting posture and
// explains the toolbar buttons (the JavaScript button among them):
//
//   - Strict (the default, applied to a new profile when the GUI first
//     opens the page: FirstRunBegin): content blocker on, third-party
//     cookies blocked, Global Privacy Control sent, HTTPS-Only mode,
//     secure DNS only (Cloudflare).
//   - Balanced: blocker on; the default privacy settings; secure DNS off.
//   - Chrome-like (owner decision 2026-12-24; "Compatible" before, which
//     was Balanced plus third-party cookies): like a default Chrome, the
//     content blocker off, third-party cookies allowed, no Global
//     Privacy Control; secure DNS and HTTPS-Only as Balanced.
//
// Every posture turns the recommended phishing and malware lists on
// (owner decision 2026-12-24: as Chrome's Safe Browsing; they apply with
// the blocker off too), so every new profile that gets the first-run
// posture has them; the user turns them off in about:settings. They are
// not part of posture detection: a profile without them still reads as
// its posture. Automation (headless, -dump, -mcp, -no-first-run) keeps
// the plain defaults, lists off.
//
// No posture id is stored: the page reads the posture back from the
// settings (CurrentPosture), so a profile set up with the old
// Compatible keeps its settings and shows as custom.
//
// No posture touches JavaScript (the owner's decision, 2026-12-23):
// scripts run by default, and the global default (Blocked, First-party
// only, Allowed) is changed only in about:settings.
//
// "The default privacy settings" are profile.DefaultPrefs' (privacy.go:
// third-party cookies partitioned per site, GPC on, HTTPS-Only off), so
// the cards and the presets follow them when they change. Clear on exit
// is never touched.
//
// Each card says what the posture makes the browser download, and from
// where (welcomeDownloads: the hosts of the default ad and tracker lists
// and of the recommended threat lists, and the secure DNS provider), and
// while a new profile's network gate is closed (firstrun.go) the page
// says nothing was downloaded yet. Confirming a posture or pressing
// "Start browsing" (op=start, which then opens the new tab page) opens
// the gate.
//
// A posture is a preset over existing settings (profile.Prefs); every
// part stays adjustable in about:settings. Picking one is an action of
// the internal page channel (internalchannel.go: a trusted button press
// with user activation, past the input delay); a page load never changes
// anything. Like the other internal pages it is a fixed html/template,
// runs no script, makes no network request (no images, fonts or links
// fetched: the icons are inline SVG), follows the theme
// (prefers-color-scheme) and cannot be opened or framed by web content
// (policy.go).

func init() {
	channelPages["welcome"] = (*Page).welcomePage
	viewKeys["welcome"] = map[string]bool{}
}

// Posture names (the values of the page's buttons).
const (
	PostureStrict     = "strict"
	PostureBalanced   = "balanced"
	PostureChromeLike = "chromelike"
)

// postureState is what the postures read and write: the prefs and the
// secure DNS mode (doh.PrefsKey section).
type postureState struct {
	p       profile.Prefs
	dohMode string
	dp      doh.Prefs // the whole secure DNS section (dp.Mode == dohMode)
}

func readPosture(ps *profile.PrefStore) postureState {
	dp := doh.ParsePrefs(ps.Extra(doh.PrefsKey))
	return postureState{p: ps.Get(), dohMode: dp.Mode, dp: dp}
}

// threatListsOn reports whether every recommended threat list is on.
func threatListsOn(p profile.Prefs) bool {
	for _, id := range contentblock.RecommendedThreatLists() {
		if !slices.Contains(p.BlockLists, id) {
			return false
		}
	}
	return true
}

// CurrentPosture returns the posture of the profile settings in ps, ""
// for none. Strict needs the content blocker on and its privacy settings
// (blocked third-party cookies, GPC, HTTPS-Only, secure DNS); Balanced
// the blocker on and the default (partitioned) third-party cookies;
// Chrome-like the blocker off, allowed third-party cookies and no GPC.
// Their other choices (the threat lists included) are free; otherwise
// the page says how the settings differ (welcomeNow).
func CurrentPosture(ps *profile.PrefStore) string {
	if ps == nil {
		return ""
	}
	return currentPosture(readPosture(ps))
}

func currentPosture(st postureState) string {
	p := st.p
	if !p.ContentBlocking {
		if p.ThirdPartyCookies == profile.CookiesAllow && !p.GPC {
			return PostureChromeLike
		}
		return ""
	}
	switch {
	case len(strictMissing(st)) == 0:
		return PostureStrict
	case p.ThirdPartyCookies == profile.CookiesPartition:
		return PostureBalanced
	}
	return ""
}

// strictMissing lists what Strict would add to the settings.
func strictMissing(st postureState) []string {
	p := st.p
	var extra []string
	if p.ThirdPartyCookies != profile.CookiesBlock {
		extra = append(extra, i18n.T("welcomepage.adds_cookies", "blocks third-party cookies"))
	}
	if !p.GPC {
		extra = append(extra, i18n.T("welcomepage.adds_gpc", "sends Global Privacy Control"))
	}
	if !p.HTTPSOnly {
		extra = append(extra, i18n.T("welcomepage.adds_https", "turns on HTTPS-Only mode"))
	}
	if st.dohMode != doh.ModeStrict {
		extra = append(extra, i18n.T("welcomepage.adds_doh", "uses secure DNS only"))
	}
	return extra
}

// welcomeNow describes settings that match no posture.
func welcomeNow(st postureState) string {
	if !st.p.ContentBlocking {
		return i18n.T("welcomepage.custom_blocker_off", "Your settings are custom: the content blocker is off. Strict and Balanced turn it back on.")
	}
	if st.p.ThirdPartyCookies == profile.CookiesAllow {
		return i18n.T("welcomepage.custom_cookies", "Your settings are custom: like Balanced, but with third-party cookies allowed.")
	}
	return i18n.T("welcomepage.custom_close_strict", "Your settings are custom: close to Strict, which also {list}.", "list", joinAnd(strictMissing(st)))
}

// joinAnd joins phrases as "a, b and c".
func joinAnd(s []string) string {
	switch len(s) {
	case 0:
		return ""
	case 1:
		return s[0]
	}
	return i18n.T("welcomepage.and", "{a} and {b}", "a", strings.Join(s[:len(s)-1], ", "), "b", s[len(s)-1])
}

// ApplyPosture sets the profile settings of posture name:
//
//   - every posture: the recommended threat lists on;
//   - Strict and Balanced: content blocker on, with uBlock filters and
//     its Quick fixes added to the ad lists (contentblock.
//     StartingPointLists; owner decision 2026-12-24);
//   - Strict: third-party cookies blocked, GPC,
//     HTTPS-Only, "secure DNS only" (Cloudflare; a secure DNS setup the
//     user already has keeps its provider; captive portals get the doh
//     sign-in page with "Use network DNS for 5 minutes", and local and
//     company names keep using the system resolver);
//   - Balanced: the default cookie, GPC and HTTPS-Only settings, secure
//     DNS off;
//   - Chrome-like: content blocker off, third-party cookies allowed, no
//     GPC, HTTPS-Only and secure DNS as Balanced (the default HTTPS-Only
//     setting, secure DNS off).
//
// JavaScript, clear on exit and the other ad and tracker lists are not
// touched (no posture turns a list off).
func ApplyPosture(ps *profile.PrefStore, name string) error {
	if ps == nil {
		return errNoPosture
	}
	switch name {
	case PostureStrict, PostureBalanced, PostureChromeLike:
	default:
		return errNoPosture
	}
	// secure DNS: its own prefs section
	raw := ps.Extra(doh.PrefsKey)
	dp := doh.ParsePrefs(raw)
	if name == PostureStrict {
		if _, err := dp.Server(); dp.Mode == doh.ModeOff || err != nil {
			dp.Provider = "cloudflare" // the owner's choice; an incomplete custom server would fail closed
		}
		dp.Mode = doh.ModeStrict
	} else {
		dp.Mode = doh.ModeOff
	}
	if nr := dp.Marshal(); !bytes.Equal(nr, raw) && (len(raw) > 0 || dp.Mode != doh.ModeOff) {
		if err := ps.SetExtra(doh.PrefsKey, nr); err != nil {
			return err
		}
	}
	def := profile.DefaultPrefs()
	return ps.Update(func(p *profile.Prefs) {
		p.ContentBlocking = true
		p.BlockLists = contentblock.WithThreatLists(p.BlockLists, contentblock.RecommendedThreatLists())
		if name != PostureChromeLike {
			p.BlockLists = contentblock.WithStartingPointLists(p.BlockLists)
		}
		switch name {
		case PostureStrict:
			p.ThirdPartyCookies, p.GPC, p.HTTPSOnly = profile.CookiesBlock, true, true
		case PostureBalanced:
			p.ThirdPartyCookies, p.GPC, p.HTTPSOnly = def.ThirdPartyCookies, def.GPC, def.HTTPSOnly
		case PostureChromeLike:
			p.ContentBlocking = false
			p.ThirdPartyCookies, p.GPC, p.HTTPSOnly = profile.CookiesAllow, false, def.HTTPSOnly
		}
	})
}

type postureError string

func (e postureError) Error() string { return string(e) }

const errNoPosture = postureError("unknown or unavailable posture")

type welcomeCard struct {
	ID, Name, Tag, Summary string
	Points                 []string
	Downloads              string // what the posture downloads, and from where
	Current, Disabled      bool
}

type welcomeFact struct{ Name, Value, Link string }

type welcomeData struct {
	Cards      []welcomeCard
	Now        string // the settings match no posture: what they are
	Facts      []welcomeFact
	Msg        string
	Waiting    bool // the first-run network gate is closed: nothing downloaded yet
	NoProfile  bool
	Private    bool
	Bookmarks  bool // bookmark import (about:bookmarks)
	Passwords  bool // password import (about:passwords)
	Assistant  string
	Shortcut   string
	ThemeLabel string
	// translated text with links
	Lead, ThreatsNote, TourReading htmltemplate.HTML
	BringBookmarks, BringPasswords htmltemplate.HTML
	TourJS                         string
}

// welcomePage builds about:welcome; an action (op=posture) applies the
// chosen posture first.
func (p *Page) welcomePage(q url.Values, ic *ipCtx) string {
	d := welcomeData{}
	prof := p.cfg.Profile
	prefs := profile.DefaultPrefs()
	var ps *profile.PrefStore
	if prof != nil && prof.Prefs() != nil {
		ps = prof.Prefs()
	} else {
		d.NoProfile = true
	}
	if prof != nil {
		d.Private = prof.Private() || prof.InMemory()
	}
	if ic.Action && q.Get("op") == "start" {
		// "Start browsing": the user skips the choice, which keeps the
		// settings and opens the first-run network gate
		firstRunActed(prof)
		ic.GoTo = "about:newtab"
	}
	if ic.Action && q.Get("op") == "posture" && ps != nil {
		name := q.Get("posture")
		if err := ApplyPosture(ps, name); err != nil {
			d.Msg = i18n.T("welcomepage.nothing_changed", "Nothing was changed: {err}.", "err", err.Error())
		} else {
			firstRunActed(prof) // a confirmed starting point opens the network gate (firstrun.go)
			d.Msg = i18n.T("welcomepage.posture_on", "{posture} is on. Every part of it can be changed in Settings.", "posture", postureName(name))
			if d.Private {
				d.Msg = i18n.T("welcomepage.posture_on_private", "{posture} is on for this window only: settings made here are not saved.", "posture", postureName(name))
			}
		}
	}
	st := postureState{p: prefs, dohMode: doh.ModeOff}
	if ps != nil {
		st = readPosture(ps)
		prefs = st.p
	}
	cur := currentPosture(st)
	if cur == "" {
		d.Now = welcomeNow(st)
	}
	def := profile.DefaultPrefs()
	defaults := defaultPrivacyPoints(def)
	d.Cards = []welcomeCard{
		{ID: PostureStrict, Name: postureName(PostureStrict), Tag: i18n.T("welcomepage.recommended", "Recommended"), Summary: i18n.T("welcomepage.strict_summary", "Most private. A few sites may need an exception, such as cross-site sign-ins or plain HTTP pages."),
			Points: []string{i18n.T("welcomepage.pt_ads_blocked", "Ads and trackers blocked"), i18n.T("welcomepage.pt_cookies_blocked", "Third-party cookies blocked"), i18n.T("welcomepage.pt_gpc", "Global Privacy Control sent"), i18n.T("welcomepage.pt_https_warn", "HTTPS-Only: a warning before any insecure HTTP page"),
				i18n.T("welcomepage.pt_doh", "Secure DNS: lookups go to Cloudflare, not your network (local and company names such as .local, .internal, .corp still use it; Wi-Fi sign-in pages may need \"Use network DNS for 5 minutes\")")}},
		{ID: PostureBalanced, Name: postureName(PostureBalanced), Summary: i18n.T("welcomepage.balanced_summary", "Nearly every site works. Ads and trackers stay off."),
			Points: append([]string{i18n.T("welcomepage.pt_ads_blocked", "Ads and trackers blocked")}, defaults...)},
		{ID: PostureChromeLike, Name: postureName(PostureChromeLike), Summary: i18n.T("welcomepage.chromelike_summary", "Like a default Chrome: ads, trackers and third-party cookies allowed, no privacy signal sent. Phishing and malware warnings stay on. Least private."),
			Points: chromeLikePoints(def)},
	}
	dl := welcomeDownloads(st)
	for i := range d.Cards {
		c := &d.Cards[i]
		c.Downloads = dl[c.ID]
		c.Current = c.ID == cur
		if d.NoProfile {
			c.Disabled = true
		}
	}
	d.Facts = welcomeFacts(st)
	d.Waiting = FirstRunNetworkHeld(prof) || FirstRunHeldNow()
	if prof != nil && !d.NoProfile {
		d.Bookmarks = true
	}
	d.Passwords = p.cfg.Vault != nil
	d.Shortcut = i18n.T("welcomepage.shortcut", "Ctrl+Shift+S")
	if runtime.GOOS == "darwin" {
		d.Shortcut = "⇧⌘S"
	}
	d.Assistant = i18n.T("welcomepage.assistant_off", "Off until you add a model provider in Settings. Nothing is sent anywhere before that.")
	switch prefs.Theme {
	case profile.ThemeLight:
		d.ThemeLabel = i18n.T("welcomepage.theme_light", "light")
	case profile.ThemeDark:
		d.ThemeLabel = i18n.T("welcomepage.theme_dark", "dark")
	default:
		d.ThemeLabel = i18n.T("welcomepage.theme_system", "the system's setting")
	}
	settings := linkArg(i18n.T("common.settings", "Settings"))
	d.Lead = markupHTML(i18n.T("welcomepage.lead", "Ads and trackers are blocked from the start, so pages load fast and track you less. Pick how strict the privacy settings should be; you can change any of them in {settings}. JavaScript is not part of these: it runs unless you limit it, per site with the JavaScript button or for every site in Settings.", "settings", settings), "about:settings")
	d.ThreatsNote = markupHTML(i18n.T("welcomepage.threats_note", "All starting points warn about phishing and malware sites (lists downloaded from their publishers, then checked on this computer). You can turn this off in {settings}.", "settings", settings), "about:settings#threat-protection")
	d.TourJS = i18n.T("welcomepage.tour_js_text", "Shows the current site's JavaScript level, with the number of scripts that did not run. Click it (or press {shortcut}) to choose Blocked, First-party only or Allowed for the site in this tab; the page reloads. Click the pin next to it to remember the choice for that site.", "shortcut", d.Shortcut)
	d.TourReading = markupHTML(i18n.T("welcomepage.tour_reading_text", "Struck: scripts blocked. Half filled: only the site's own scripts run. Filled: all scripts run. A dashed outline means the choice is for this tab only. Remembered sites are listed in {settings}.", "settings", settings), "about:settings#privacy")
	if d.Bookmarks {
		d.BringBookmarks = markupHTML(i18n.T("welcomepage.bring_bookmarks", "Import bookmarks from an HTML file exported by Chrome, Firefox, Safari or Edge on the {page} page.", "page", linkArg(i18n.T("welcomepage.bookmarks_page", "Bookmarks"))), "about:bookmarks")
	}
	if d.Passwords {
		d.BringPasswords = markupHTML(i18n.T("welcomepage.bring_passwords", "Import passwords from a CSV file on the {page} page.", "page", linkArg(i18n.T("welcomepage.passwords_page", "Passwords"))), "about:passwords")
	}
	var buf bytes.Buffer
	if err := welcomeTemplate.Execute(&buf, d); err != nil {
		return errorPageHTML("about:welcome", err)
	}
	return buf.String()
}

// welcomeDownloads says, per posture, what it makes the browser
// download and from where: the default ad and tracker lists and the
// starting points' uBlock lists (with the blocker on) and the
// recommended threat lists (every posture), named by their hosts, and
// Strict's secure DNS provider (the one already set up, which Strict
// keeps, else Cloudflare).
func welcomeDownloads(st postureState) map[string]string {
	var ads, threats []string
	for _, id := range append(contentblock.DefaultLists(), contentblock.StartingPointLists()...) {
		if l, ok := contentblock.LookupList(id); ok {
			ads = appendHost(ads, l.URL)
		}
	}
	for _, id := range contentblock.RecommendedThreatLists() {
		if l, ok := contentblock.LookupList(id); ok {
			threats = appendHost(threats, l.URL)
		}
	}
	all := slices.Clone(ads)
	for _, h := range threats {
		if !slices.Contains(all, h) {
			all = append(all, h)
		}
	}
	dns := "Cloudflare"
	if st.dohMode != doh.ModeOff {
		// Strict keeps a working secure DNS setup (ApplyPosture)
		if srv, err := st.dp.Server(); err == nil && srv.Name != "" {
			dns = srv.Name
		}
	}
	lists := i18n.T("welcomepage.dl_lists", "Downloads ad, tracker, phishing and malware lists from {hosts}, and refreshes them when they ask.", "hosts", joinAnd(all))
	return map[string]string{
		PostureStrict:     lists + " " + i18n.T("welcomepage.dl_dns", "Uses secure DNS through {provider}.", "provider", dns),
		PostureBalanced:   lists,
		PostureChromeLike: i18n.T("welcomepage.dl_threats", "Downloads phishing and malware lists from {hosts}, and refreshes them when they ask.", "hosts", joinAnd(threats)),
	}
}

// appendHost adds the publisher of list URL raw, by its well-known name
// for the shared hosting services (GitHub, GitLab), else its host.
func appendHost(hosts []string, raw string) []string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return hosts
	}
	h := strings.ToLower(u.Hostname())
	switch {
	case h == "ublockorigin.github.io":
		h = "GitHub (uBlock Origin)"
	case h == "github.io" || strings.HasSuffix(h, ".github.io") || h == "raw.githubusercontent.com" || h == "github.com":
		h = "GitHub"
	case h == "gitlab.io" || strings.HasSuffix(h, ".gitlab.io") || h == "gitlab.com":
		h = "GitLab"
	}
	if slices.Contains(hosts, h) {
		return hosts
	}
	return append(hosts, h)
}

func postureName(id string) string {
	switch id {
	case PostureStrict:
		return i18n.T("welcomepage.strict", "Strict")
	case PostureBalanced:
		return i18n.T("welcomepage.balanced", "Balanced")
	case PostureChromeLike:
		return i18n.T("welcomepage.chromelike", "Chrome-like")
	}
	return i18n.T("welcomepage.the_posture", "The posture")
}

// welcomeFacts lists the privacy settings in effect.
func welcomeFacts(st postureState) []welcomeFact {
	p := st.p
	onOff := func(b bool) string {
		if b {
			return i18n.T("common.on", "On")
		}
		return i18n.T("common.off", "Off")
	}
	js := i18n.T("welcomepage.js_on", "On (block it per site with the JavaScript button)")
	switch p.JSTier() {
	case profile.JSFirstParty:
		js = i18n.T("welcomepage.js_first_party", "First-party scripts only (scripts from other sites are blocked)")
	case profile.JSBlocked:
		js = i18n.T("welcomepage.js_off", "Off (allow sites one by one with the JavaScript button)")
	}
	cookies := cookiesLabel(p.ThirdPartyCookies)
	return []welcomeFact{
		{"JavaScript", js, "about:settings#privacy"},
		{i18n.T("welcomepage.fact_blocking", "Ad and tracker blocking"), onOff(p.ContentBlocking), "about:settings#content-blocking"},
		{i18n.T("welcomepage.fact_cookies", "Third-party cookies"), cookies, "about:settings#privacy"},
		{"Global Privacy Control", onOff(p.GPC), "about:settings#privacy"},
		{i18n.T("welcomepage.fact_https", "HTTPS-Only mode"), onOff(p.HTTPSOnly), "about:settings#https-only"},
		{i18n.T("welcomepage.fact_doh", "Secure DNS"), dohLabel(st.dohMode), "about:settings#secure-dns"},
		{i18n.T("welcomepage.fact_threats", "Phishing and malware lists"), onOff(threatListsOn(p)), "about:settings#threat-protection"},
		{i18n.T("welcomepage.fact_telemetry", "Telemetry and usage reports"), i18n.T("welcomepage.telemetry_none", "None (nothing is collected)"), ""},
	}
}

func dohLabel(mode string) string {
	switch mode {
	case doh.ModeFallback:
		return i18n.T("welcomepage.doh_fallback", "On, with your network's DNS when it fails")
	case doh.ModeStrict:
		return i18n.T("welcomepage.doh_strict", "On, secure DNS only")
	}
	return i18n.T("welcomepage.doh_off", "Off: your network's DNS server sees the names of the sites you visit")
}

func cookiesLabel(v string) string {
	switch v {
	case profile.CookiesBlock:
		return i18n.T("welcomepage.cookies_blocked", "Blocked")
	case profile.CookiesPartition:
		return i18n.T("welcomepage.cookies_partition", "Kept separate for each site you visit")
	}
	return i18n.T("welcomepage.cookies_allowed", "Allowed")
}

// chromeLikePoints describes the Chrome-like card (HTTPS-Only as
// Balanced: the default).
func chromeLikePoints(def profile.Prefs) []string {
	pts := []string{i18n.T("welcomepage.pt_ads_allowed", "Ads and trackers allowed (content blocker off)"), i18n.T("welcomepage.pt_cookies_allowed", "Third-party cookies allowed"), i18n.T("welcomepage.pt_no_gpc", "No Global Privacy Control signal")}
	if def.HTTPSOnly {
		pts = append(pts, i18n.T("welcomepage.fact_https", "HTTPS-Only mode"))
	}
	return pts
}

// defaultPrivacyPoints describes the default privacy settings for the
// Balanced card.
func defaultPrivacyPoints(def profile.Prefs) []string {
	var pts []string
	switch def.ThirdPartyCookies {
	case profile.CookiesBlock:
		pts = append(pts, i18n.T("welcomepage.pt_cookies_blocked", "Third-party cookies blocked"))
	case profile.CookiesPartition:
		pts = append(pts, i18n.T("welcomepage.pt_cookies_partition", "Third-party cookies kept separate per site"))
	default:
		pts = append(pts, i18n.T("welcomepage.pt_cookies_allowed", "Third-party cookies allowed"))
	}
	if def.GPC {
		pts = append(pts, i18n.T("welcomepage.pt_gpc", "Global Privacy Control sent"))
	}
	if def.HTTPSOnly {
		pts = append(pts, i18n.T("welcomepage.fact_https", "HTTPS-Only mode"))
	}
	return pts
}

// welcomeCSS: a brand surface, so links, buttons, tags and focus rings
// use the logo's palette (Ink with Vellum text, Tide for focus; Sea glass
// with Ink text in dark mode; links in a darker Tide, #1F7A7E, for 5:1
// contrast on white). .acc/.accs/.onacc draw the toolbar's own buttons
// and keep the chrome's accent.
const welcomeCSS = `
:root{color-scheme:light dark}
body{margin:0;font-family:sans-serif;background:#fff;color:#202124;line-height:1.45}
main{max-width:960px;margin:0 auto;padding:40px 32px 84px}
h1{font-size:30px;font-weight:normal;margin:0 0 8px}
h2{font-size:19px;font-weight:normal;margin:40px 0 6px}
p{margin:0 0 12px}
.lead{font-size:16px;color:#3c4043;max-width:720px}
.muted,.card .sum,.tour .d,.note{color:#5f6368}
.small{font-size:13px}
a{color:#1F7A7E}
.cards{display:flex;flex-wrap:wrap;gap:16px;margin:16px 0 8px}
.card{flex:1 1 260px;min-width:240px;border:1px solid #dadce0;border-radius:12px;padding:18px 20px 16px;box-sizing:border-box;display:flex;flex-direction:column;background:#fff}
.card.cur{border:2px solid #102B40;padding:17px 19px 15px}
.card h3{font-size:18px;font-weight:normal;margin:0 0 6px;display:flex;align-items:center;gap:8px}
.tag{font-size:12px;border-radius:10px;padding:1px 8px;background:#E2F5F0;color:#102B40}
.tag.on{background:#102B40;color:#FFF7E6}
.card .sum{font-size:14px;margin:0 0 10px}
.card ul{margin:0 0 14px;padding-left:20px;font-size:14px;flex:1}
.card li{margin:2px 0}
.card .dl{font-size:12px;margin:0 0 12px;color:#5f6368}
.card button{font-size:14px;padding:8px 16px;border-radius:18px;border:1px solid #dadce0;background:#fff;color:#102B40;cursor:pointer;align-self:flex-start}
.card button.on{background:#102B40;border-color:#102B40;color:#FFF7E6}
.card button:disabled{color:#80868b;cursor:default}
button:focus-visible,a:focus-visible{outline:2px solid #248D91;outline-offset:2px}
.note{font-size:12px;margin:8px 0 0}
.tour{list-style:none;margin:12px 0 0;padding:0;display:grid;grid-template-columns:repeat(auto-fill,minmax(400px,1fr));gap:12px 28px}
@media (max-width:520px){main{padding:24px 16px 40px}.tour{grid-template-columns:minmax(0,1fr)}.card{min-width:0}}
.tour li{display:flex;gap:14px;align-items:flex-start;padding:8px 0}
.tour .ic{flex:none;display:flex;gap:2px;align-items:center;justify-content:center;width:92px;height:40px;border-radius:8px;background:#f1f3f4;color:#3c4043;padding:0 6px;box-sizing:border-box}
.tour .ic svg{width:24px;height:24px}
.tour .t{display:block;font-weight:bold;font-size:15px;margin-bottom:2px}
.tour .d{display:block;font-size:14px}
.shield{color:#d65420}
.acc{fill:#1a73e8}
.accs{stroke:#1a73e8}
.onacc{fill:#fff}
.onacc-s{stroke:#fff}
.facts{border-collapse:collapse;margin:12px 0 4px;font-size:14px}
.facts th{text-align:left;font-weight:normal;color:#5f6368;padding:6px 28px 6px 0;vertical-align:top}
.facts td{padding:6px 0}
.facts td.chg{padding:6px 0 6px 24px;white-space:nowrap;vertical-align:top}
.facts tr{border-bottom:1px solid #e8eaed}
.start{margin:40px 0 0;display:flex;align-items:center;gap:20px;flex-wrap:wrap}
a.go,button.go{display:inline-block;background:#102B40;color:#FFF7E6;text-decoration:none;padding:10px 24px;border-radius:20px;font-size:15px;border:0;font-family:inherit;cursor:pointer}
.start form{margin:0}
.warn{background:#fef7e0;border:1px solid #f9ab00;border-radius:8px;padding:8px 12px;margin:16px 0}
@media (prefers-color-scheme: dark){
:root body{background:#202124;color:#e8eaed}
:root .lead{color:#bdc1c6}
:root .muted,:root .card .sum,:root .tour .d,:root .note,:root .facts th{color:#9aa0a6}
:root a{color:#85E6D0}
:root .card{background:#292a2d;border-color:#3c4043}
:root .card.cur{border-color:#85E6D0}
:root .tag{background:#1C3A45;color:#C9F4EA}
:root .tag.on{background:#85E6D0;color:#102B40}
:root .card button{background:#292a2d;border-color:#5f6368;color:#85E6D0}
:root .card button.on{background:#85E6D0;border-color:#85E6D0;color:#102B40}
:root .card button:disabled{color:#80868b}
:root button:focus-visible,:root a:focus-visible{outline-color:#85E6D0}
:root .tour .ic{background:#35363a;color:#e8eaed}
:root .shield{color:#fa903e}
:root .acc{fill:#8ab4f8}
:root .accs{stroke:#8ab4f8}
:root .onacc{fill:#202124}
:root .onacc-s{stroke:#202124}
:root .facts tr{border-color:#3c4043}
:root a.go,:root button.go{background:#85E6D0;color:#102B40}
:root .card .dl{color:#9aa0a6}
:root .warn{background:#3d3120;border-color:#8a6d2b}
}
` + channelCSS

// Icons: the toolbar glyphs of ui/jsbutton.go, ui/shield.go and
// ui/themebutton.go redrawn as inline SVG (currentColor follows the theme).
const (
	welcomeIconJS     = `<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="3.75" y="4.75" width="16.5" height="14.5" rx="3" fill="none" stroke="currentColor" stroke-width="1.4"/><text x="12" y="15.5" text-anchor="middle" font-size="9.5" font-family="sans-serif" fill="currentColor">JS</text><path d="M2 21L22 3" stroke="currentColor" stroke-width="1.5"/></svg>`
	welcomeIconJSOn   = `<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="4" width="18" height="16" rx="3" class="acc"/><text x="12" y="15.5" text-anchor="middle" font-size="9.5" font-family="sans-serif" class="onacc">JS</text></svg>`
	welcomeIconJSHalf = `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 4h6v16H6a3 3 0 0 1-3-3V7a3 3 0 0 1 3-3z" class="acc"/><rect x="3.75" y="4.75" width="16.5" height="14.5" rx="3" fill="none" class="accs" stroke-width="1.4"/><text x="11.5" y="15.5" text-anchor="end" font-size="9.5" font-family="sans-serif" class="onacc">J</text><text x="13" y="15.5" font-size="9.5" font-family="sans-serif" class="acc">S</text></svg>`
	welcomeIconPin    = `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M8.5 5h7l-1 5.5 2.5 3h-10l2.5-3z" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round"/><path d="M12 13.5V20" stroke="currentColor" stroke-width="1.5"/></svg>`
	welcomeIconShield = `<svg viewBox="0 0 24 24" aria-hidden="true" class="shield"><path d="M12 4l6.5 2.5c0 6.5-2.5 11-6.5 13.5C8 17.5 5.5 13 5.5 6.5z" fill="currentColor"/><path d="M9 12l2.2 2.4 4-5" fill="none" class="onacc-s" stroke-width="1.6"/></svg>`
	welcomeIconTheme  = `<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="6.5" fill="none" stroke="currentColor" stroke-width="1.5"/><path d="M12 5.5a6.5 6.5 0 0 1 0 13z" fill="currentColor"/></svg>`
	welcomeIconAssist = `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M8 5h8a4 4 0 0 1 4 4v3a4 4 0 0 1-4 4h-5l-5 3.5L7 16a3 3 0 0 1-3-3V9a4 4 0 0 1 4-4z" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linejoin="round"/><path d="M8 12.5Q14.2 15 16 8.5Q11.4 9.2 8 12.5z" fill="currentColor"/></svg>`
	welcomeIconImport = `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 3v11M7.5 9.5L12 14l4.5-4.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round"/><path d="M4 15v4h16v-4" fill="none" stroke="currentColor" stroke-width="1.6"/></svg>`
)

var welcomeTemplate = htmltemplate.Must(htmltemplate.New("welcome").Funcs(i18n.Funcs()).Parse(`<!DOCTYPE html>
<html lang="{{Lang}}"><head><meta charset="utf-8"><title>{{T "welcomepage.title" "Welcome"}}</title><style>` + welcomeCSS + brandCSS + `</style></head><body><main>
<div class="brand">` + string(logoLockup) + `</div>
<h1>{{T "welcomepage.h1" "Welcome to {brand}" "brand" "` + brand.Name + `"}}</h1>
<p class="lead">{{.Lead}}</p>
{{if .Private}}<p class="warn" role="note">{{T "welcomepage.private_note" "This is a private or temporary profile: choices made here are not saved."}}</p>{{end}}
{{if .NoProfile}}<p class="warn" role="note">{{T "welcomepage.no_profile" "No profile is open, so settings cannot be changed here."}}</p>{{end}}
<section aria-labelledby="h-posture"><h2 id="h-posture">{{T "welcomepage.choose" "Choose a starting point"}}</h2>
{{if .Now}}<p class="muted" id="now">{{.Now}}</p>{{end}}
<form action="about:welcome" method="post" class="cards" id="postures" aria-label="{{T "welcomepage.starting_point" "Starting point"}}"><input type="hidden" name="op" value="posture">
{{range .Cards}}<div class="card{{if .Current}} cur{{end}}" id="p-{{.ID}}" role="group" aria-labelledby="p-{{.ID}}-h" aria-describedby="p-{{.ID}}-d">
<h3 id="p-{{.ID}}-h">{{.Name}}{{if .Tag}} <span class="tag">{{.Tag}}</span>{{end}}{{if .Current}} <span class="tag on">{{T "welcomepage.current" "Current"}}</span>{{end}}</h3>
<p class="sum" id="p-{{.ID}}-d">{{.Summary}}</p>
<ul>{{range .Points}}<li>{{.}}</li>{{end}}</ul>
{{if .Downloads}}<p class="dl" id="p-{{.ID}}-dl">{{.Downloads}}</p>{{end}}
<button type="submit" name="posture" value="{{.ID}}"{{if .Current}} class="on" aria-pressed="true"{{else}} aria-pressed="false"{{end}}{{if .Disabled}} disabled{{end}} aria-label="{{if .Current}}{{T "welcomepage.use_current_aria" "Use {name} (current)" "name" .Name}}{{else}}{{T "welcomepage.use" "Use {name}" "name" .Name}}{{end}}">{{if .Current}}{{T "welcomepage.using" "Using {name}" "name" .Name}}{{else}}{{T "welcomepage.use" "Use {name}" "name" .Name}}{{end}}</button>
</div>{{end}}
</form>
<p class="muted small" id="threats-note">{{.ThreatsNote}}</p>
{{if .Waiting}}<p class="muted small" id="net-wait" role="note">{{T "welcomepage.net_wait" "Nothing has been downloaded yet: the lists are downloaded once you choose a starting point, press Start browsing or open a site."}}</p>{{end}}</section>
<section aria-labelledby="h-tour"><h2 id="h-tour">{{T "welcomepage.toolbar" "Your toolbar"}}</h2>
<p class="muted">{{T "welcomepage.right_of_bar" "Right of the address bar:"}}</p>
<ul class="tour">
<li><span class="ic">` + welcomeIconJS + welcomeIconPin + `</span><span><span class="t">{{T "welcomepage.tour_js" "JavaScript button and pin"}}</span><span class="d">{{.TourJS}}</span></span></li>
<li><span class="ic">` + welcomeIconJS + welcomeIconJSHalf + welcomeIconJSOn + `</span><span><span class="t">{{T "welcomepage.tour_reading" "Reading the button"}}</span><span class="d">{{.TourReading}}</span></span></li>
<li><span class="ic">` + welcomeIconShield + `</span><span><span class="t">{{T "welcomepage.tour_shield" "Shield: content blocker"}}</span><span class="d">{{T "welcomepage.tour_shield_text" "Counts the ads and trackers blocked on the page. Click it to see what was blocked or to turn blocking off for one site."}}</span></span></li>
<li><span class="ic">` + welcomeIconTheme + `</span><span><span class="t">{{T "welcomepage.tour_theme" "Theme"}}</span><span class="d">{{T "welcomepage.tour_theme_text" "Light, dark, or follow the system (now: {theme}). Pages that support it follow along." "theme" .ThemeLabel}}</span></span></li>
<li><span class="ic">` + welcomeIconAssist + `</span><span><span class="t">{{T "welcomepage.tour_assistant" "AI assistant"}}</span><span class="d">{{.Assistant}} <a href="about:settings#assistant">{{T "welcomepage.set_up" "Set it up"}}</a></span></span></li>
{{if or .Bookmarks .Passwords}}<li><span class="ic">` + welcomeIconImport + `</span><span><span class="t">{{T "welcomepage.tour_bring" "Bring your data"}}</span><span class="d">{{if .Bookmarks}}{{.BringBookmarks}}{{end}}{{if .Passwords}} {{.BringPasswords}}{{end}}</span></span></li>{{end}}
</ul></section>
<section aria-labelledby="h-privacy"><h2 id="h-privacy">{{T "welcomepage.privacy_now" "Privacy settings now"}}</h2>
<table class="facts" id="facts"><tbody>{{range .Facts}}<tr><th scope="row">{{.Name}}</th><td>{{.Value}}</td><td class="chg">{{if .Link}}<a href="{{.Link}}" aria-label="{{T "welcomepage.change_aria" "Change {name}" "name" .Name}}">{{T "welcomepage.change" "Change"}}</a>{{end}}</td></tr>{{end}}</tbody></table>
<p class="muted small">{{T "welcomepage.no_request" "This page made no network request. The browser sends no telemetry, and checks the pages you visit only against lists kept on this computer."}}</p>
</section>
<div class="start"><form action="about:welcome" method="post" id="start"><input type="hidden" name="op" value="start"><button type="submit" class="go">{{T "welcomepage.start" "Start browsing"}}</button></form><span class="muted small">{{T "welcomepage.reopen" "Open this page again from the menu: Welcome and tour."}}</span></div>
{{if .Msg}}<div id="toast" class="toast" role="status">{{.Msg}}</div>{{end}}
</main></body></html>`))
