package profile

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"browser/netload"
)

// Privacy defaults and their per-site exceptions.
//
//   - Third-party cookies are partitioned by top-level site by default
//     (Prefs.ThirdPartyCookies = CookiesPartition; netload
//     cookiepartition.go). A site's SiteSettings.ThirdPartyCookies
//     overrides the global choice while that site is the top-level site
//     (allow: embedded sites get their unpartitioned cookies, for single
//     sign-on breakage; block: no third-party cookies). A Storage Access
//     API grant (document.requestStorageAccess, accepted by the user)
//     gives one embedded site its unpartitioned cookies under one
//     top-level site for storageAccessTTL.
//   - Global Privacy Control is on by default (Sec-GPC: 1,
//     navigator.globalPrivacyControl).
//   - HTTPS-Only mode (Prefs.HTTPSOnly, off in DefaultPrefs; the strict
//     first-run posture turns it on) upgrades http navigations; a site
//     the user continued to over http has SiteSettings.InsecureHTTP
//     allow (engine/httpsonly.go).
//   - ClearOnExit deletes cookies, site data, the HTTP cache and Storage
//     Access grants when the profile closes, and again when it opens
//     (a crash skipped the close).

// privacyDefaultsVersion is the version of the privacy defaults: files
// written before it (no "privacyDefaults" key) get partitioned
// third-party cookies (allow was the old default; block is kept) and
// GPC on.
const privacyDefaultsVersion = 1

// migratePrivacyDefaults upgrades the privacy settings of a decoded
// prefs file; m is the file's object.
func migratePrivacyDefaults(p *Prefs, m map[string]json.RawMessage) {
	if _, ok := m["privacyDefaults"]; !ok {
		p.PrivacyDefaults = 0
	}
	if p.PrivacyDefaults >= privacyDefaultsVersion {
		return
	}
	if p.ThirdPartyCookies != CookiesBlock {
		p.ThirdPartyCookies = CookiesPartition
	}
	p.GPC = true
	p.PrivacyDefaults = privacyDefaultsVersion
}

// ThirdPartyCookieMode returns the third-party cookie mode while site
// (a SiteKey, "" for an opaque top-level site) is the top-level site:
// its exception, else the global setting. Cheap: asked per cookie
// operation.
func (s *PrefStore) ThirdPartyCookieMode(site string) netload.ThirdPartyCookieMode {
	s.mu.Lock()
	g := s.p.ThirdPartyCookies
	var ov Toggle
	if site != "" {
		ov = s.sites[site].ThirdPartyCookies
	}
	s.mu.Unlock()
	switch ov {
	case ToggleAllow:
		return netload.ThirdPartyCookiesAllow
	case ToggleBlock:
		return netload.ThirdPartyCookiesBlock
	}
	switch g {
	case CookiesAllow:
		return netload.ThirdPartyCookiesAllow
	case CookiesBlock:
		return netload.ThirdPartyCookiesBlock
	}
	return netload.ThirdPartyCookiesPartition
}

// HTTPSOnlyFor reports whether an http navigation to u is upgraded to
// https: HTTPS-Only mode is on and the user has not allowed plain http
// for u's site. The caller exempts local hosts (netload.HTTPSOnlyExempt).
func (s *PrefStore) HTTPSOnlyFor(u *url.URL) bool {
	key := SiteKey(u)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.p.HTTPSOnly && (key == "" || s.sites[key].InsecureHTTP != ToggleAllow)
}

// AllowInsecureHTTP remembers that the user chose to load site over
// plain http in HTTPS-Only mode ("Continue to HTTP site").
func (s *PrefStore) AllowInsecureHTTP(site string) error {
	return s.UpdateSite(site, func(ss *SiteSettings) { ss.InsecureHTTP = ToggleAllow })
}

// thirdPartyCookiePolicy is the cookie jar's netload.ThirdPartyCookiePolicy
// (top and site are schemeful sites): the top-level site's exception or
// the global setting, unless the user granted the embedded site storage
// access there. A per-site Block exception wins over a grant.
func (p *Profile) thirdPartyCookiePolicy(top, site string) netload.ThirdPartyCookieMode {
	if p.prefs == nil {
		return netload.ThirdPartyCookiesPartition
	}
	key := netload.PartitionKeySite(top)
	m := p.prefs.ThirdPartyCookieMode(key)
	if m == netload.ThirdPartyCookiesAllow || top == "" {
		return m
	}
	if m == netload.ThirdPartyCookiesBlock {
		if ss, ok := p.prefs.Site(key); ok && ss.ThirdPartyCookies == ToggleBlock {
			return m // the user's explicit exception for this top-level site
		}
	}
	if p.storageAccess().allowed(top, site) {
		return netload.ThirdPartyCookiesAllow
	}
	return m
}

// --- Storage Access API grants ---

// Storage Access grants, kept in the permission prefs' "storageAccess"
// section (memory only in private profiles): Firefox and Chromium keep
// a grant for 30 days.
const (
	storageAccessKey       = "storageAccess"
	storageAccessTTL       = 30 * 24 * time.Hour
	maxStorageAccessGrants = 400 // the prefs section is at most 64 KiB
)

// StorageAccessGrant is one remembered Storage Access decision.
type StorageAccessGrant struct {
	Top, Site string // schemeful sites ("https://example.com"): the top-level site and the embedded one
	Allow     bool   // false: the user refused (no prompt until it expires)
	Expires   time.Time
}

type saEntry struct {
	Allow   bool  `json:"a"`
	Expires int64 `json:"e"` // Unix seconds
}

// storageAccessStore caches the grants of a profile's permission prefs.
// It lives on the PrefStore (nothing outlives a closed profile) and
// reloads when the "storageAccess" section changed behind its back
// (a container's Clear data, settings import or reset).
type storageAccessStore struct {
	mu     sync.Mutex
	loaded bool
	gen    uint64 // PrefStore.xgen of the section read or written last
	ps     *PrefStore
	m      map[string]saEntry // top + " " + site
	now    func() time.Time   // tests
}

// storageAccess returns the grant store of the profile's permission
// decisions (a container's own).
func (p *Profile) storageAccess() *storageAccessStore {
	ps := p.PermissionPrefs()
	ps.saOnce.Do(func() { ps.sa = &storageAccessStore{ps: ps} })
	return ps.sa
}

// normalizeSchemefulSite returns the schemeful site of a URL or site
// ("https://example.com"); a bare host counts as https, so a decision
// can never apply to plain http by accident. "" if invalid.
func normalizeSchemefulSite(s string) string {
	if len(s) > 2048 {
		return ""
	}
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.User != nil {
		return ""
	}
	return netload.CookiePartitionKey(u)
}

func (s *storageAccessStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// loadLocked reads the grants when the prefs section changed since the
// last read or write (s.mu held).
func (s *storageAccessStore) loadLocked() {
	data, gen := s.ps.extraGen(storageAccessKey)
	if s.loaded && gen == s.gen {
		return
	}
	s.loaded, s.gen = true, gen
	s.m = map[string]saEntry{}
	var raw map[string]saEntry
	if json.Unmarshal(data, &raw) != nil {
		return
	}
	now := s.clock().Unix()
	maxExp := now + int64(storageAccessTTL/time.Second)
	for k, e := range raw {
		top, site, ok := strings.Cut(k, " ")
		if !ok || normalizeSchemefulSite(top) != top || normalizeSchemefulSite(site) != site || e.Expires <= now || len(s.m) >= maxStorageAccessGrants {
			continue // also the schemeless keys of older builds
		}
		if e.Expires > maxExp {
			e.Expires = maxExp
		}
		s.m[k] = e
	}
}

func (s *storageAccessStore) saveLocked() {
	var b json.RawMessage
	if len(s.m) > 0 {
		var err error
		if b, err = json.Marshal(s.m); err != nil {
			return
		}
	}
	if gen, err := s.ps.setExtra(storageAccessKey, b); err == nil {
		s.gen = gen
	}
}

func (s *storageAccessStore) lookup(top, site string) (saEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	e, ok := s.m[top+" "+site]
	if ok && e.Expires <= s.clock().Unix() {
		return saEntry{}, false
	}
	return e, ok
}

func (s *storageAccessStore) allowed(top, site string) bool {
	e, ok := s.lookup(top, site)
	return ok && e.Allow
}

// StorageAccess returns the remembered Storage Access decision for the
// embedded site under the top-level site top (schemeful sites or URLs;
// a bare host means https): decided false when the user has not
// answered (or it expired).
func (p *Profile) StorageAccess(top, site string) (decided, allowed bool) {
	top, site = normalizeSchemefulSite(top), normalizeSchemefulSite(site)
	if top == "" || site == "" {
		return false, false
	}
	e, ok := p.storageAccess().lookup(top, site)
	return ok, ok && e.Allow
}

// SetStorageAccess remembers the user's Storage Access decision for the
// embedded site under top for storageAccessTTL. The oldest decision
// goes when maxStorageAccessGrants are kept.
func (p *Profile) SetStorageAccess(top, site string, allow bool) {
	top, site = normalizeSchemefulSite(top), normalizeSchemefulSite(site)
	if top == "" || site == "" || top == site {
		return
	}
	s := p.storageAccess()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	now := s.clock()
	for k, e := range s.m {
		if e.Expires <= now.Unix() {
			delete(s.m, k)
		}
	}
	k := top + " " + site
	if _, ok := s.m[k]; !ok && len(s.m) >= maxStorageAccessGrants {
		oldK, oldE := "", int64(0)
		for k2, e := range s.m {
			if oldK == "" || e.Expires < oldE || e.Expires == oldE && k2 < oldK {
				oldK, oldE = k2, e.Expires
			}
		}
		delete(s.m, oldK)
	}
	s.m[k] = saEntry{Allow: allow, Expires: now.Add(storageAccessTTL).Unix()}
	s.saveLocked()
}

// RevokeStorageAccess forgets the decision for site under top (schemeful
// sites or URLs); empty arguments match every site (top "" and site "":
// all decisions).
func (p *Profile) RevokeStorageAccess(top, site string) {
	if top != "" {
		if top = normalizeSchemefulSite(top); top == "" {
			return
		}
	}
	if site != "" {
		if site = normalizeSchemefulSite(site); site == "" {
			return
		}
	}
	p.revokeStorageAccessIf(func(t, si string) bool {
		return (top == "" || t == top) && (site == "" || si == site)
	})
}

// revokeStorageAccessIf forgets the decisions for which match(top, site)
// is true.
func (p *Profile) revokeStorageAccessIf(match func(top, site string) bool) {
	s := p.storageAccess()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	n := len(s.m)
	for k := range s.m {
		t, si, _ := strings.Cut(k, " ")
		if match(t, si) {
			delete(s.m, k)
		}
	}
	if len(s.m) != n {
		s.saveLocked()
	}
}

// StorageAccessGrants lists the unexpired Storage Access decisions,
// sorted by top-level site and embedded site.
func (p *Profile) StorageAccessGrants() []StorageAccessGrant {
	s := p.storageAccess()
	s.mu.Lock()
	s.loadLocked()
	now := s.clock().Unix()
	out := make([]StorageAccessGrant, 0, len(s.m))
	for k, e := range s.m {
		if e.Expires <= now {
			continue
		}
		top, site, _ := strings.Cut(k, " ")
		out = append(out, StorageAccessGrant{Top: top, Site: site, Allow: e.Allow, Expires: time.Unix(e.Expires, 0)})
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Top != out[j].Top {
			return out[i].Top < out[j].Top
		}
		return out[i].Site < out[j].Site
	})
	return out
}

// --- site data list and clear on exit ---

// SiteDataEntry is one row of the settings page's site data list.
type SiteDataEntry struct {
	Site              string // site key ("example.com")
	Cookies           int    // cookies of the site, partitioned ones included
	PartitionedCookie int    // of Cookies: kept in a top-level site's partition
	CookieBytes       int
	StorageBytes      int64 // IndexedDB and localStorage
}

// SiteData lists the sites that keep cookies or storage in the profile,
// sorted by site.
func (p *Profile) SiteData() []SiteDataEntry {
	by := map[string]*SiteDataEntry{}
	get := func(site string) *SiteDataEntry {
		e := by[site]
		if e == nil {
			e = &SiteDataEntry{Site: site}
			by[site] = e
		}
		return e
	}
	for _, u := range p.jar.SiteUsage() {
		k := siteKeyHost(u.Site)
		if k == "" {
			continue
		}
		e := get(k)
		e.Cookies += u.Count
		e.PartitionedCookie += u.Partitioned
		e.CookieBytes += u.Bytes
	}
	for _, u := range p.SiteDataUsage() {
		su, err := url.Parse(u.Site)
		if err != nil {
			continue
		}
		if k := SiteKey(su); k != "" {
			get(k).StorageBytes += u.Bytes
		}
	}
	out := make([]SiteDataEntry, 0, len(by))
	for _, e := range by {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Site < out[j].Site })
	return out
}

// ClearSite deletes the cookies (every partition, and the cookies other
// sites kept in its partition), IndexedDB and localStorage of site (a
// site key, host or URL) over http and https, its HSTS entries and the
// Storage Access decisions it is part of (as top-level or embedded site).
func (p *Profile) ClearSite(site string) {
	k := normalizeSiteKey(site)
	if k == "" {
		return
	}
	p.jar.RemoveSite(k)
	p.ClearSiteData("https://" + k)
	p.ClearSiteData("http://" + k)
	if p.hsts != nil {
		p.hsts.RemoveSite(k)
	}
	p.revokeStorageAccessIf(func(top, s string) bool {
		return netload.PartitionKeySite(top) == k || netload.PartitionKeySite(s) == k
	})
}

// clearOnExit deletes cookies, site data, the HTTP cache, HSTS entries
// and the Storage Access decisions of the profile and of every container
// if Prefs.ClearOnExit is set (Close before the containers close, Open
// after a crash). Permission decisions are kept.
func (p *Profile) clearOnExit() {
	if p.prefs == nil || !p.prefs.Get().ClearOnExit {
		return
	}
	p.clearCookiesAndSiteData()
	if p.parent != nil {
		return
	}
	cs := p.Containers()
	if cs == nil {
		return
	}
	for _, c := range cs.List() {
		if cp, err := cs.Open(c.ID); err == nil {
			cp.clearCookiesAndSiteData()
			_ = cp.Flush()
		}
	}
}

// clearCookiesAndSiteData deletes the profile's (or container's) cookies,
// site storage, network state, HTTP cache, HSTS entries and Storage
// Access decisions.
func (p *Profile) clearCookiesAndSiteData() {
	p.jar.Clear()
	p.ClearAllSiteData() // also the network state
	if p.cache != nil {
		p.cache.Clear()
	}
	if p.hsts != nil {
		p.hsts.Clear()
	}
	p.RevokeStorageAccess("", "")
}

// detachRootPrefs ends a closed container's subscriptions to the root
// profile's prefs (secure DNS, added root certificates) and closes its
// DNS over HTTPS resolver, so a removed container is not kept alive.
func (p *Profile) detachRootPrefs() {
	p.sdns.mu.Lock()
	p.sdns.closed = true
	cancelDNS, res := p.sdns.cancel, p.sdns.res
	p.sdns.cancel, p.sdns.res = nil, nil
	p.sdns.mu.Unlock()
	if cancelDNS != nil {
		cancelDNS()
	}
	if res != nil {
		res.Close()
	}
	p.tcerts.mu.Lock()
	p.tcerts.closed = true
	c := p.tcerts.cancel
	p.tcerts.cancel = nil
	p.tcerts.mu.Unlock()
	if c != nil {
		c()
	}
}

// PrefsExist reports whether the profile directory dir ("" = the default
// one) has a settings file: a regular profile was set up there.
func PrefsExist(dir string) bool {
	if dir == "" {
		if dir = defaultDirForRead(); dir == "" {
			return false
		}
	}
	fi, err := os.Stat(filepath.Join(dir, prefsFileName))
	return err == nil && fi.Mode().IsRegular()
}
