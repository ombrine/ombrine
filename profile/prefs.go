package profile

// User preferences (settings): one typed Prefs value for the browser-wide
// settings plus per-site overrides, kept in <dir>/prefs.json.
//
// API summary (shared by the settings, theme, content-blocking,
// bookmarks/find and downloads features):
//
//	ps := prof.Prefs()                  // *PrefStore, never nil
//	p := ps.Get()                       // copy of the current Prefs
//	ps.Update(func(p *Prefs) { p.GPC = true })  // validate, save, notify
//	ss, ok := ps.Site(site)             // per-site overrides (SiteSettings)
//	ps.SetSite(site, ss)                // zero SiteSettings removes the entry
//	ps.RemoveSite(site); ps.Sites()     // list sorted by site
//	eff := ps.For(u)                    // effective settings for a URL
//	cancel := ps.Subscribe(func(c PrefsChange) { ... })
//	SiteKey(u)                          // "example.com" (canonical eTLD+1, any http(s) scheme)
//	SearchURL(p, query)                 // search engine URL for the omnibox
//
// Format: {"version":1, <Prefs fields>, "sites":{site: SiteSettings}}.
// Unknown top-level fields (from newer versions, or sections written by
// features that store their own data with SetExtra) are kept on save.
// Each known field is decoded on its own, so a field with a bad value
// falls back to its default without losing the others; a file that is not
// JSON at all is copied to prefs.json.bad and the defaults are used. The
// file is bounded (maxPrefsFile) and written atomically on every change.
// Private profiles keep prefs in memory only.
//
// Subscribers are called synchronously, outside the store's lock, on the
// goroutine that made the change; they must not block (the UI posts the
// change to its own loop) and may call Get/For but should not call Update
// recursively.

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/url"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"

	"browser/internal/whatwgurl"

	"golang.org/x/net/publicsuffix"
)

// Limits.
const (
	// maxPrefsFile bounds the file read back: above the largest file the
	// store writes (MaxSiteOverrides sites and maxExtraSections
	// sections of maxExtraBytes, pretty-printed)
	maxPrefsFile     = 8 << 20
	maxExtraSections = 32
	MaxSiteOverrides = 5000
	maxPrefString    = 2048
	maxBlockLists    = 64
	maxExtraBytes    = 64 << 10
	prefsVersion     = 1
	prefsFileName    = "prefs.json"
)

// Theme values.
const (
	ThemeSystem = "system"
	ThemeLight  = "light"
	ThemeDark   = "dark"
)

// ThirdPartyCookies values (privacy.go: netload cookie partitioning).
const (
	CookiesAllow     = "allow"
	CookiesPartition = "partition" // the default: a separate jar per top-level site
	CookiesBlock     = "block"
)

// StartupMode values.
const (
	StartupHome    = "home"    // open Prefs.HomePage
	StartupRestore = "restore" // reopen the tabs of the previous session
	StartupBlank   = "blank"   // open a blank new tab
)

// Zoom bounds (DefaultZoom and SiteSettings.Zoom are factors relative to
// the window's default zoom: 1 = 100%).
const (
	MinZoom = 0.25
	MaxZoom = 5
)

// Prefs are the browser-wide settings. The zero value is not the default:
// use DefaultPrefs.
type Prefs struct {
	// Appearance
	Theme            string  `json:"theme"`      // ThemeSystem, ThemeLight, ThemeDark
	ForcedDark       bool    `json:"forcedDark"` // dark reading mode for every page
	DefaultZoom      float64 `json:"defaultZoom"`
	ShowBookmarksBar bool    `json:"showBookmarksBar"`
	SmoothScroll     bool    `json:"smoothScroll"` // animate mouse-wheel scrolling (off by default)

	// Privacy and security
	//
	// JavaScript is the global default for sites without an override.
	// JavaScriptSet records that the user chose it (about:settings); until
	// then JavaScript is the store's default for an unset choice
	// (PrefStore.SetJavaScriptDefault: allowed, for the GUI as for agents
	// and tools since the owner's decision of 2026-12-23), so a deliberate
	// choice is never overwritten when that default changes. Update marks
	// the choice as set whenever JavaScript changes.
	JavaScript    bool `json:"javaScript"`
	JavaScriptSet bool `json:"javaScriptSet"`

	// JavaScriptFirstParty, while JavaScript is false, lets the page's
	// own site's scripts run (the "first-party only" tier, jstier.go:
	// Prefs.JSTier / SetJSTier). Changing it marks the choice as set.
	JavaScriptFirstParty bool `json:"javaScriptFirstParty,omitempty"`

	Images            bool   `json:"images"`
	ThirdPartyCookies string `json:"thirdPartyCookies"` // CookiesAllow, CookiesPartition, CookiesBlock
	GPC               bool   `json:"gpc"`               // Sec-GPC header, navigator.globalPrivacyControl
	// HTTPSOnly upgrades http navigations to https and shows an
	// interstitial when that fails (engine/httpsonly.go); ClearOnExit
	// deletes cookies and site data when the profile closes (privacy.go).
	// PrivacyDefaults is the version of the privacy defaults the file
	// was migrated to (privacy.go).
	HTTPSOnly       bool     `json:"httpsOnly"`
	ClearOnExit     bool     `json:"clearOnExit"`
	PrivacyDefaults int      `json:"privacyDefaults"`
	ContentBlocking bool     `json:"contentBlocking"`
	BlockLists      []string `json:"blockLists"` // enabled filter list IDs

	// Search and startup
	SearchEngine    string `json:"searchEngine"`    // SearchEngines[i].ID or "custom"
	CustomSearchURL string `json:"customSearchURL"` // template with %s, for "custom"
	HomePage        string `json:"homePage"`        // "" = the built-in start page
	StartupMode     string `json:"startupMode"`     // StartupHome, StartupRestore, StartupBlank

	// Downloads
	DownloadDir    string `json:"downloadDir"` // "" = the user's Downloads folder
	AskWhereToSave bool   `json:"askWhereToSave"`

	// Performance (ui/discard.go): Memory Saver discards background tabs
	// unused for MemorySaverMinutes (or under memory pressure); pinned
	// tabs are kept when MemorySaverKeepPinned.
	MemorySaver           bool `json:"memorySaver"`
	MemorySaverMinutes    int  `json:"memorySaverMinutes"`
	MemorySaverKeepPinned bool `json:"memorySaverKeepPinned"`

	// Autofill (profile/vault, engine/autofill.go): offer to save
	// passwords; suggest saved addresses in forms.
	OfferSavePasswords bool `json:"offerSavePasswords"`
	AutofillAddresses  bool `json:"autofillAddresses"`

	// AlwaysPrivate ("Always open private windows", ui/alwaysprivate.go,
	// off by default, like Firefox's "Always use private browsing
	// mode"): the GUI starts in a private window and Ctrl+N opens private
	// windows; text mode runs as with -private. Read from the regular
	// profile at each start and new window.
	AlwaysPrivate bool `json:"alwaysPrivate,omitempty"`

	// Keyboard (ui/copilot.go): command ID bound to the Copilot key
	// (Shift+Meta+F23); "" is the default (open the AI assistant).
	CopilotKey string `json:"copilotKey,omitempty"`
}

// MemorySaverMinutes bounds.
const (
	MinMemorySaverMinutes = 5
	MaxMemorySaverMinutes = 24 * 60
)

// DefaultPrefs returns the settings of a new profile.
func DefaultPrefs() Prefs {
	return Prefs{
		Theme:              ThemeSystem,
		DefaultZoom:        1,
		JavaScript:         true,
		Images:             true,
		ThirdPartyCookies:  CookiesPartition,
		GPC:                true,
		PrivacyDefaults:    privacyDefaultsVersion,
		ContentBlocking:    true,
		SearchEngine:       "internal",
		OfferSavePasswords: true,
		AutofillAddresses:  true,
		StartupMode:        StartupHome,
		MemorySaver:        true,
		MemorySaverMinutes: 60,
	}
}

// Toggle is a tri-state per-site setting.
type Toggle string

const (
	ToggleDefault Toggle = ""      // use the global setting
	ToggleAllow   Toggle = "allow" // always on for the site
	ToggleBlock   Toggle = "block" // always off for the site
)

// Resolve returns the effective value for a global default.
func (t Toggle) Resolve(global bool) bool {
	switch t {
	case ToggleAllow:
		return true
	case ToggleBlock:
		return false
	case ToggleFirstParty: // JavaScript only (jstier.go): some scripts run
		return true
	}
	return global
}

func (t Toggle) valid() Toggle {
	if t == ToggleAllow || t == ToggleBlock {
		return t
	}
	return ToggleDefault
}

// SiteSettings are the overrides of one site.
type SiteSettings struct {
	JavaScript      Toggle  `json:"javaScript,omitempty"`
	Images          Toggle  `json:"images,omitempty"`
	Popups          Toggle  `json:"popups,omitempty"`
	ContentBlocking Toggle  `json:"contentBlocking,omitempty"`
	Zoom            float64 `json:"zoom,omitempty"` // 0 = default zoom
	// ThirdPartyCookies is the exception for third-party cookies while
	// the site is the top-level site (allow: unpartitioned, for single
	// sign-on; block: none); InsecureHTTP allow: the site loads over
	// plain http in HTTPS-Only mode (privacy.go).
	ThirdPartyCookies Toggle `json:"thirdPartyCookies,omitempty"`
	InsecureHTTP      Toggle `json:"insecureHTTP,omitempty"`
}

// IsZero reports whether s overrides nothing.
func (s SiteSettings) IsZero() bool { return s == SiteSettings{} }

func (s SiteSettings) normalized() SiteSettings {
	s.JavaScript, s.Images, s.Popups, s.ContentBlocking = s.JavaScript.validJS(), s.Images.valid(), s.Popups.valid(), s.ContentBlocking.valid()
	s.ThirdPartyCookies, s.InsecureHTTP = s.ThirdPartyCookies.valid(), s.InsecureHTTP.valid()
	if s.InsecureHTTP == ToggleBlock {
		s.InsecureHTTP = ToggleDefault
	}
	if s.Zoom != 0 {
		s.Zoom = clampZoom(s.Zoom)
	}
	return s
}

// SiteEntry is one row of Sites.
type SiteEntry struct {
	Site string
	SiteSettings
}

// Effective is the resolved setting set for one document URL.
type Effective struct {
	Site            string // SiteKey of the URL ("" for non-http(s) URLs)
	JavaScript      bool   // some scripts run: JSTier is not JSBlocked
	JSTier          JSTier // the JavaScript trust tier (jstier.go)
	Images          bool
	ContentBlocking bool
	Popups          bool    // true: popups allowed without a user gesture
	Zoom            float64 // factor relative to the window default
}

// PrefsChange describes one change, passed to subscribers.
type PrefsChange struct {
	Old, New Prefs
	// Site is set when a site override changed (Old == New then).
	Site string
	// Extra is set when an extra section (SetExtra) changed.
	Extra string
}

// PrefStore holds the preferences of a profile. Goroutine-safe.
type PrefStore struct {
	path string // "" in memory

	mu     sync.Mutex
	p      Prefs
	jsDef  bool // Prefs.JavaScript while !Prefs.JavaScriptSet (SetJavaScriptDefault)
	sites  map[string]SiteSettings
	raw    map[string]json.RawMessage // unknown fields and extras, kept on save
	closed bool

	saveMu sync.Mutex

	subMu  sync.Mutex
	subs   map[int]func(PrefsChange)
	nextID int

	xgen   uint64              // bumped (under mu) whenever raw changes; privacy.go
	saOnce sync.Once           // privacy.go
	sa     *storageAccessStore // privacy.go: Storage Access grants
}

// NewMemoryPrefs returns an in-memory store starting from p (sanitized).
// While p.JavaScriptSet is false, p.JavaScript is also the store's
// default for the unset choice (a private window's copy of the GUI's
// settings keeps its default).
func NewMemoryPrefs(p Prefs) *PrefStore {
	s := &PrefStore{p: p, sites: map[string]SiteSettings{}, raw: map[string]json.RawMessage{}}
	s.p.sanitize()
	s.jsDef = DefaultPrefs().JavaScript
	if !s.p.JavaScriptSet {
		s.jsDef = s.p.JavaScript
	}
	return s
}

// SetJavaScriptDefault sets the global JavaScript setting used while the
// user has not chosen one (Prefs.JavaScriptSet false). Every caller now
// keeps the default true (the GUI blocked scripts by default until
// 2026-12-23); tests use false for the blocked case. A choice the user
// made is not changed. Not saved: each run states its own default.
func (s *PrefStore) SetJavaScriptDefault(on bool) {
	s.mu.Lock()
	s.jsDef = on
	if s.p.JavaScriptSet || s.p.JavaScript == on {
		s.mu.Unlock()
		return
	}
	old := s.p.clone()
	s.p.JavaScript = on
	np := s.p.clone()
	s.mu.Unlock()
	s.notify(PrefsChange{Old: old, New: np})
}

// JavaScriptDefault returns the default of an unset JavaScript choice
// (SetJavaScriptDefault).
func (s *PrefStore) JavaScriptDefault() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.jsDef
}

// prefKeys maps JSON names to Prefs field indexes.
var prefKeys = func() map[string]int {
	m := map[string]int{}
	t := reflect.TypeOf(Prefs{})
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		m[name] = i
	}
	return m
}()

func openPrefs(path string) *PrefStore {
	s := NewMemoryPrefs(DefaultPrefs())
	s.path = path
	data, err := readFileLimited(path, maxPrefsFile)
	if err != nil {
		if b, rerr := readFileLimited(path, maxPrefsFile*16); rerr == nil && b != nil && writeFileAtomic(path+".bad", b) == nil {
			return s // too large: kept as .bad, then replaced
		}
		// unreadable (or not kept): never saved over in this run
		Logf("%s could not be read (%v): settings changes will not be saved in this run", path, err)
		s.path = ""
		return s
	}
	if data == nil {
		return s
	}
	s.p, s.sites, s.raw, err = decodePrefs(data)
	if err != nil && writeFileAtomic(path+".bad", data) != nil { // keep the user's file for inspection
		Logf("%s could not be loaded nor kept as .bad: settings changes will not be saved in this run", path)
		s.path = ""
	}
	return s
}

// decodePrefs parses a prefs file tolerantly: bad fields fall back to
// their defaults. err is set only when the file is not a JSON object.
func decodePrefs(data []byte) (Prefs, map[string]SiteSettings, map[string]json.RawMessage, error) {
	p := DefaultPrefs()
	sites := map[string]SiteSettings{}
	raw := map[string]json.RawMessage{}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil || m == nil {
		if err == nil {
			err = errors.New("profile: prefs file is not an object")
		}
		return p, sites, raw, err
	}
	def := DefaultPrefs()
	pv := reflect.ValueOf(&p).Elem()
	dv := reflect.ValueOf(def)
	for k, v := range m {
		if i, ok := prefKeys[k]; ok {
			f := pv.Field(i)
			if json.Unmarshal(v, f.Addr().Interface()) != nil {
				f.Set(dv.Field(i))
			}
			continue
		}
		switch k {
		case "version":
		case "sites":
			var sm map[string]json.RawMessage
			if json.Unmarshal(v, &sm) != nil {
				continue
			}
			keys := make([]string, 0, len(sm))
			for site := range sm {
				keys = append(keys, site)
			}
			sort.Strings(keys)
			for _, site := range keys {
				if len(sites) >= MaxSiteOverrides {
					break
				}
				var ss SiteSettings
				if json.Unmarshal(sm[site], &ss) != nil {
					continue
				}
				if key := normalizeSiteKey(site); key != "" {
					if ss = ss.normalized(); !ss.IsZero() {
						// older files keyed http and https apart and
						// kept raw spellings: merge, restrictive wins
						if prev, ok := sites[key]; ok {
							ss = mergeSiteSettings(prev, ss)
						}
						sites[key] = ss
					}
				}
			}
		default:
			if obsoleteExtraSections[k] {
				continue // prefs_obsolete.go: dropped, gone on the next save
			}
			if len(v) <= maxExtraBytes && len(raw) < maxExtraSections {
				raw[k] = v
			}
		}
	}
	if _, ok := m["javaScriptSet"]; !ok {
		// files from before the marker: only a blocked global setting
		// differs from the old default (allowed), so only it was chosen
		p.JavaScriptSet = !p.JavaScript
	}
	if !p.JavaScriptSet {
		p.JavaScript = def.JavaScript // the store's default applies (SetJavaScriptDefault)
	}
	migratePrivacyDefaults(&p, m) // privacy.go
	p.sanitize()
	return p, sites, raw, nil
}

func clampZoom(z float64) float64 {
	if math.IsNaN(z) || math.IsInf(z, 0) || z <= 0 {
		return 1
	}
	return min(max(z, MinZoom), MaxZoom)
}

func truncPref(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 {
		s = s[:len(s)-1]
	}
	if len(s) > 0 && s[len(s)-1] >= 0xC0 {
		s = s[:len(s)-1]
	}
	return s
}

// sanitize replaces out-of-range values by defaults and bounds sizes.
func (p *Prefs) sanitize() {
	def := DefaultPrefs()
	switch p.Theme {
	case ThemeSystem, ThemeLight, ThemeDark:
	default:
		p.Theme = def.Theme
	}
	p.DefaultZoom = clampZoom(p.DefaultZoom)
	switch p.ThirdPartyCookies {
	case CookiesAllow, CookiesPartition, CookiesBlock:
	default:
		p.ThirdPartyCookies = def.ThirdPartyCookies
	}
	switch p.StartupMode {
	case StartupHome, StartupRestore, StartupBlank:
	default:
		p.StartupMode = def.StartupMode
	}
	if p.SearchEngine != "custom" && searchEngine(p.SearchEngine) == nil {
		p.SearchEngine = def.SearchEngine
	}
	p.CustomSearchURL = truncPref(p.CustomSearchURL, maxPrefString)
	p.HomePage = truncPref(p.HomePage, maxPrefString)
	p.DownloadDir = truncPref(p.DownloadDir, 2*maxPrefString)
	if p.MemorySaverMinutes < MinMemorySaverMinutes || p.MemorySaverMinutes > MaxMemorySaverMinutes {
		p.MemorySaverMinutes = def.MemorySaverMinutes
	}
	if len(p.BlockLists) > 0 {
		out := make([]string, 0, min(len(p.BlockLists), maxBlockLists))
		seen := map[string]bool{}
		for _, id := range p.BlockLists {
			if id == "" || len(id) > 256 || seen[id] || len(out) >= maxBlockLists {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
		p.BlockLists = out
	}
	if !validCopilotKeyID(p.CopilotKey) {
		p.CopilotKey = ""
	}
}

func validCopilotKeyID(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func (p Prefs) clone() Prefs {
	p.BlockLists = append([]string(nil), p.BlockLists...)
	return p
}

// Equal reports whether p and q hold the same settings.
func (p Prefs) Equal(q Prefs) bool { return reflect.DeepEqual(p.clone(), q.clone()) }

// Get returns a copy of the current settings.
func (s *PrefStore) Get() Prefs {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.p.clone()
}

// GPC reports Prefs.GPC without copying the settings (per request).
func (s *PrefStore) GPC() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.p.GPC
}

// BlockThirdPartyCookies reports whether Prefs.ThirdPartyCookies is
// CookiesBlock, without copying the settings (per cookie check).
func (s *PrefStore) BlockThirdPartyCookies() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.p.ThirdPartyCookies == CookiesBlock
}

// Update applies fn to a copy of the settings, sanitizes the result,
// saves it and notifies subscribers if anything changed.
func (s *PrefStore) Update(fn func(*Prefs)) error {
	s.mu.Lock()
	old := s.p.clone()
	np := s.p.clone()
	fn(&np)
	np.sanitize()
	if (np.JavaScript != old.JavaScript || np.JavaScriptFirstParty != old.JavaScriptFirstParty) && np.JavaScriptSet == old.JavaScriptSet {
		np.JavaScriptSet = true // a deliberate change of the global setting
	}
	if !np.JavaScriptSet {
		np.JavaScript = s.jsDef
	}
	if np.Equal(old) {
		s.mu.Unlock()
		return nil
	}
	s.p = np
	snap := s.snapshotLocked()
	s.mu.Unlock()
	err := s.save(snap)
	s.notify(PrefsChange{Old: old, New: np.clone()})
	return err
}

// Reset restores the default settings (site overrides are kept); the
// JavaScript choice becomes unset again (SetJavaScriptDefault).
func (s *PrefStore) Reset() error {
	return s.Update(func(p *Prefs) {
		*p = DefaultPrefs()
		p.JavaScript = s.jsDef // fn runs under s.mu
	})
}

// SiteKey returns the per-site settings key of a URL: the canonical
// registrable domain of its host ("example.com"), "" for URLs that are
// not http(s) (about:, file:, data: ... use the global settings).
//
// Like Chromium's content-setting patterns for site exceptions
// ("[*.]example.com"), a key covers every subdomain, port and both
// http and https, and the host is canonicalized first so that a site
// cannot step out of its own settings by respelling its address: IDNA
// to punycode, IPv4 numbers in dotted form, trailing dots dropped
// ("example.com." is the same host to DNS and to the server), and
// IPv4-mapped IPv6 literals ("[::ffff:127.0.0.1]" reaches 127.0.0.1)
// keyed as the IPv4 address. Userinfo is ignored.
func SiteKey(u *url.URL) string {
	if u == nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if u.Opaque != "" {
			return ""
		}
	case "blob": // a blob: document belongs to the origin that made it
		if in := u.Opaque; in != "" && len(in) <= 2048 && !strings.HasPrefix(strings.ToLower(in), "blob:") {
			if iu, err := url.Parse(in); err == nil {
				return SiteKey(iu)
			}
		}
		return ""
	default:
		return ""
	}
	if u.Host == "" || len(u.Host) > 1024 {
		return ""
	}
	return siteKeyHost(u.Hostname())
}

// siteKeyHost canonicalizes a host name (no port; IPv6 with or without
// brackets) and returns its site key.
func siteKeyHost(h string) string {
	if h == "" || len(h) > 1024 {
		return ""
	}
	if strings.IndexByte(h, ':') >= 0 && !strings.HasPrefix(h, "[") {
		h = "[" + h + "]"
	}
	c, ok := whatwgurl.ParseHost(h, false)
	if !ok || c == "" {
		return ""
	}
	if c[0] == '[' {
		a, ok := whatwgurl.ParseIPv6(c[1 : len(c)-1])
		if !ok {
			return ""
		}
		if a[0]|a[1]|a[2]|a[3]|a[4] == 0 && a[5] == 0xffff { // ::ffff:a.b.c.d
			return whatwgurl.SerializeIPv4(uint32(a[6])<<16 | uint32(a[7]))
		}
		return c
	}
	if net.ParseIP(c) != nil { // dotted IPv4 (the host parser normalized other forms)
		return c
	}
	c = strings.TrimRight(c, ".")
	if c == "" || strings.HasPrefix(c, ".") {
		return ""
	}
	if d, err := publicsuffix.EffectiveTLDPlusOne(c); err == nil {
		return d
	}
	return c // a public suffix or single label is its own site
}

// normalizeSiteKey accepts a site key, a bare host (optionally with
// port, path or a "[*.]"/"*." pattern prefix) or an http(s) URL and
// returns its SiteKey ("" if invalid). Keys of older files
// ("https://example.com") normalize to the current form.
func normalizeSiteKey(site string) string {
	if len(site) > 2048 {
		return ""
	}
	site = strings.TrimSpace(site)
	if i := strings.Index(site, "://"); i >= 0 {
		switch strings.ToLower(site[:i]) {
		case "http", "https":
		default:
			return ""
		}
	} else {
		site = strings.TrimPrefix(site, "[*.]")
		site = strings.TrimPrefix(site, "*.") // the doc's "*." pattern prefix
		site = "https://" + site
	}
	u, err := url.Parse(site)
	if err != nil || u.User != nil { // "https://bank.example@evil.example": refuse, too easy to misread
		return ""
	}
	k := SiteKey(u)
	if strings.ContainsRune(k, '*') {
		return "" // a wildcard elsewhere: no host matches it
	}
	return k
}

// NormalizeSite returns the site key for user input (a site key, a URL
// or a bare host name). "" if invalid.
func NormalizeSite(s string) string { return normalizeSiteKey(s) }

// mergeSiteSettings combines two override sets for one key (older files
// could hold several spellings of a site): per field, the restrictive
// value wins (JavaScript, images and popups blocked, content blocking
// on), then any override over the default.
func mergeSiteSettings(a, b SiteSettings) SiteSettings {
	pick := func(x, y, strict Toggle) Toggle {
		switch {
		case x == strict || y == strict:
			return strict
		case x != ToggleDefault:
			return x
		}
		return y
	}
	if jsRank(b.JavaScript) > jsRank(a.JavaScript) { // block, then first-party only, then allow (jstier.go)
		a.JavaScript = b.JavaScript
	}
	a.Images = pick(a.Images, b.Images, ToggleBlock)
	a.Popups = pick(a.Popups, b.Popups, ToggleBlock)
	a.ContentBlocking = pick(a.ContentBlocking, b.ContentBlocking, ToggleAllow)
	a.ThirdPartyCookies = pick(a.ThirdPartyCookies, b.ThirdPartyCookies, ToggleBlock)
	a.InsecureHTTP = pick(a.InsecureHTTP, b.InsecureHTTP, ToggleDefault)
	if a.Zoom == 0 {
		a.Zoom = b.Zoom
	}
	return a
}

// Site returns the overrides of site (a SiteKey, URL or host name).
func (s *PrefStore) Site(site string) (SiteSettings, bool) {
	if k := normalizeSiteKey(site); k != "" {
		site = k
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ss, ok := s.sites[site]
	return ss, ok
}

// ErrTooManySites is returned by SetSite beyond MaxSiteOverrides.
var ErrTooManySites = errors.New("profile: too many site settings")

// SetSite stores the overrides of site (a SiteKey, a URL or a host name);
// a zero SiteSettings removes the entry.
func (s *PrefStore) SetSite(site string, ss SiteSettings) error {
	return s.updateSite(site, func(cur *SiteSettings) { *cur = ss })
}

// updateSite is SetSite/UpdateSite: fn runs on the current overrides
// with s.mu held (an atomic read-modify-write).
func (s *PrefStore) updateSite(site string, fn func(*SiteSettings)) error {
	key := normalizeSiteKey(site)
	if key == "" {
		return errors.New("profile: invalid site")
	}
	s.mu.Lock()
	old, had := s.sites[key]
	ss := old
	fn(&ss)
	ss = ss.normalized()
	switch {
	case ss.IsZero() && !had, had && old == ss:
		s.mu.Unlock()
		return nil
	case ss.IsZero():
		delete(s.sites, key)
	default:
		if !had && len(s.sites) >= MaxSiteOverrides {
			s.mu.Unlock()
			return ErrTooManySites
		}
		s.sites[key] = ss
	}
	p := s.p.clone()
	snap := s.snapshotLocked()
	s.mu.Unlock()
	err := s.save(snap)
	s.notify(PrefsChange{Old: p, New: p.clone(), Site: key})
	return err
}

// UpdateSite applies fn to the overrides of site and stores the result,
// atomically (fn must not call back into the store).
func (s *PrefStore) UpdateSite(site string, fn func(*SiteSettings)) error {
	return s.updateSite(site, fn)
}

// RemoveSite drops all overrides of site.
func (s *PrefStore) RemoveSite(site string) error { return s.SetSite(site, SiteSettings{}) }

// Sites returns all sites with overrides, sorted by site.
func (s *PrefStore) Sites() []SiteEntry {
	s.mu.Lock()
	out := make([]SiteEntry, 0, len(s.sites))
	for k, v := range s.sites {
		out = append(out, SiteEntry{Site: k, SiteSettings: v})
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Site < out[j].Site })
	return out
}

// For returns the effective settings for a document at u: the site's
// overrides take precedence over the global settings.
func (s *PrefStore) For(u *url.URL) Effective {
	key := SiteKey(u)
	s.mu.Lock()
	p := s.p
	ss := s.sites[key]
	s.mu.Unlock()
	tier := ss.JavaScript.JSTier(p.JSTier())
	e := Effective{Site: key,
		JavaScript:      tier != JSBlocked,
		JSTier:          tier,
		Images:          ss.Images.Resolve(p.Images),
		ContentBlocking: ss.ContentBlocking.Resolve(p.ContentBlocking),
		Popups:          ss.Popups.Resolve(false),
		Zoom:            p.DefaultZoom,
	}
	if ss.Zoom != 0 {
		e.Zoom = ss.Zoom
	}
	return e
}

// Extra returns the raw JSON of a feature-owned top-level section (see
// SetExtra), nil if absent.
func (s *PrefStore) Extra(key string) json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append(json.RawMessage(nil), s.raw[key]...)
}

// SetExtra stores a feature's own JSON section under key (at most 64
// KiB; nil removes it). Keys of Prefs fields, "version" and "sites" are
// reserved.
func (s *PrefStore) SetExtra(key string, v json.RawMessage) error {
	_, err := s.setExtra(key, v)
	return err
}

// setExtra is SetExtra returning the generation of the extras after the
// change (privacy.go).
func (s *PrefStore) setExtra(key string, v json.RawMessage) (uint64, error) {
	if _, ok := prefKeys[key]; ok || key == "version" || key == "sites" || key == "" || len(key) > 128 {
		return 0, errors.New("profile: reserved prefs key")
	}
	if len(v) > maxExtraBytes || (v != nil && !json.Valid(v)) {
		return 0, errors.New("profile: invalid prefs section")
	}
	s.mu.Lock()
	if _, had := s.raw[key]; v != nil && !had && len(s.raw) >= maxExtraSections {
		s.mu.Unlock()
		return 0, errors.New("profile: too many prefs sections")
	}
	if v == nil {
		delete(s.raw, key)
	} else {
		s.raw[key] = append(json.RawMessage(nil), v...)
	}
	s.xgen++
	gen := s.xgen
	p := s.p.clone()
	snap := s.snapshotLocked()
	s.mu.Unlock()
	err := s.save(snap)
	s.notify(PrefsChange{Old: p, New: p.clone(), Extra: key})
	return gen, err
}

// extraGen returns a copy of the extra section key and the generation
// of the extras (privacy.go).
func (s *PrefStore) extraGen(key string) (json.RawMessage, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append(json.RawMessage(nil), s.raw[key]...), s.xgen
}

// Subscribe registers fn to be called after every change. The returned
// function unsubscribes.
func (s *PrefStore) Subscribe(fn func(PrefsChange)) (cancel func()) {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	if s.subs == nil {
		s.subs = map[int]func(PrefsChange){}
	}
	id := s.nextID
	s.nextID++
	s.subs[id] = fn
	return func() {
		s.subMu.Lock()
		delete(s.subs, id)
		s.subMu.Unlock()
	}
}

func (s *PrefStore) notify(c PrefsChange) {
	s.subMu.Lock()
	ids := make([]int, 0, len(s.subs))
	for id := range s.subs {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	fns := make([]func(PrefsChange), 0, len(ids))
	for _, id := range ids {
		fns = append(fns, s.subs[id])
	}
	s.subMu.Unlock()
	for _, fn := range fns {
		fn(c)
	}
}

// snapshotLocked encodes the current state (nil for in-memory stores).
func (s *PrefStore) snapshotLocked() []byte {
	if s.path == "" || s.closed {
		return nil
	}
	m := make(map[string]any, len(s.raw)+len(prefKeys)+2)
	for k, v := range s.raw {
		m[k] = v
	}
	pv := reflect.ValueOf(s.p)
	for k, i := range prefKeys {
		m[k] = pv.Field(i).Interface()
	}
	m["version"] = prefsVersion
	sites := make(map[string]SiteSettings, len(s.sites))
	for k, v := range s.sites {
		sites[k] = v
	}
	m["sites"] = sites
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", " ")
	if enc.Encode(m) != nil {
		return nil
	}
	return buf.Bytes()
}

func (s *PrefStore) save(data []byte) error {
	if data == nil {
		return nil
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	// a later change may already have been written: re-snapshot so the
	// file always ends with the newest state
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	data = s.snapshotLocked()
	s.mu.Unlock()
	if data == nil {
		return nil
	}
	return writeFileAtomic(s.path, data)
}

func (s *PrefStore) close() error {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

// ReadPrefs reads the settings of the profile in dir without opening
// (locking) it, e.g. to start a private window with the user's search
// engine and appearance. Missing or bad files yield the defaults.
func ReadPrefs(dir string) (Prefs, []SiteEntry) {
	if dir == "" {
		if dir = defaultDirForRead(); dir == "" {
			return DefaultPrefs(), nil
		}
	}
	data, err := readFileLimited(filepath.Join(dir, prefsFileName), maxPrefsFile)
	if err != nil || data == nil {
		return DefaultPrefs(), nil
	}
	p, sites, _, _ := decodePrefs(data)
	out := make([]SiteEntry, 0, len(sites))
	for k, v := range sites {
		out = append(out, SiteEntry{Site: k, SiteSettings: v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Site < out[j].Site })
	return p, out
}

// --- search engines ---

// SearchEngine is a built-in omnibox search provider.
type SearchEngine struct {
	ID, Name string
	// Template is the search URL with %s for the query ("" for the
	// internal about:search page).
	Template string
}

// SearchEngines are the built-in choices for Prefs.SearchEngine (plus
// "custom", which uses Prefs.CustomSearchURL).
var SearchEngines = []SearchEngine{
	{ID: "internal", Name: "Built-in (about:search)"},
	{ID: "duckduckgo", Name: "DuckDuckGo", Template: "https://duckduckgo.com/?q=%s"},
	{ID: "startpage", Name: "Startpage", Template: "https://www.startpage.com/do/search?q=%s"},
	{ID: "google", Name: "Google", Template: "https://www.google.com/search?q=%s"},
	{ID: "bing", Name: "Bing", Template: "https://www.bing.com/search?q=%s"},
	{ID: "brave", Name: "Brave Search", Template: "https://search.brave.com/search?q=%s"},
	{ID: "qwant", Name: "Qwant", Template: "https://www.qwant.com/?q=%s"},
	{ID: "ecosia", Name: "Ecosia", Template: "https://www.ecosia.org/search?q=%s"},
	{ID: "mojeek", Name: "Mojeek", Template: "https://www.mojeek.com/search?q=%s"},
}

func searchEngine(id string) *SearchEngine {
	for i := range SearchEngines {
		if SearchEngines[i].ID == id {
			return &SearchEngines[i]
		}
	}
	return nil
}

// ValidSearchTemplate reports whether t is usable as a custom search URL:
// an http(s) URL containing %s.
func ValidSearchTemplate(t string) bool {
	if len(t) > maxPrefString || strings.Count(t, "%s") < 1 {
		return false
	}
	u, err := url.Parse(strings.ReplaceAll(t, "%s", "q"))
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	s := strings.ToLower(u.Scheme)
	return s == "http" || s == "https"
}

// SearchURL returns the URL searching for query with p's search engine,
// or "" for the internal search page (the caller builds about:search).
func SearchURL(p Prefs, query string) string {
	t := ""
	if p.SearchEngine == "custom" {
		if ValidSearchTemplate(p.CustomSearchURL) {
			t = p.CustomSearchURL
		}
	} else if e := searchEngine(p.SearchEngine); e != nil {
		t = e.Template
	}
	if t == "" {
		return ""
	}
	return strings.ReplaceAll(t, "%s", url.QueryEscape(query))
}
