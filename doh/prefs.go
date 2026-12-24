package doh

import (
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"strings"
)

// Settings: the "secureDNS" section of the profile's prefs
// (profile.PrefStore.Extra), and the built-in providers.

// PrefsKey is the prefs section holding Prefs.
const PrefsKey = "secureDNS"

// Modes.
const (
	ModeOff      = "off"      // the system resolver (default)
	ModeFallback = "fallback" // DNS over HTTPS; the system resolver when it fails
	ModeStrict   = "strict"   // DNS over HTTPS only; failures are errors
)

// Provider is a DNS over HTTPS service.
type Provider struct {
	ID, Name string
	// Template is the RFC 8484 URI template ({?dns} selects GET; none
	// POST). NextDNS's contains "{id}", the user's configuration ID.
	Template string
	// Bootstrap are the server's addresses, so its own name never needs
	// a lookup.
	Bootstrap []string
	// Info is a short description for the settings page.
	Info string
}

// Providers are the built-in choices (Prefs.Provider), plus "custom".
var Providers = []Provider{
	{ID: "cloudflare", Name: "Cloudflare", Template: "https://cloudflare-dns.com/dns-query",
		Bootstrap: []string{"1.1.1.1", "1.0.0.1", "2606:4700:4700::1111", "2606:4700:4700::1001"},
		Info:      "No filtering."},
	{ID: "quad9", Name: "Quad9", Template: "https://dns.quad9.net/dns-query",
		Bootstrap: []string{"9.9.9.9", "149.112.112.112", "2620:fe::fe", "2620:fe::9"},
		Info:      "Non-profit (Switzerland); blocks known malicious domains."},
	{ID: "mullvad", Name: "Mullvad", Template: "https://dns.mullvad.net/dns-query",
		Bootstrap: []string{"194.242.2.2", "2a07:e340::2"},
		Info:      "No filtering; no logs (Sweden)."},
	{ID: "nextdns", Name: "NextDNS", Template: "https://dns.nextdns.io/{id}",
		Bootstrap: []string{"45.90.28.0", "45.90.30.0", "2a07:a8c0::", "2a07:a8c1::"},
		Info:      "Uses your NextDNS configuration (its filtering and logging settings)."},
}

// ProviderByID returns a built-in provider.
func ProviderByID(id string) (Provider, bool) {
	for _, p := range Providers {
		if p.ID == id {
			return p, true
		}
	}
	return Provider{}, false
}

// Prefs are the secure DNS settings.
type Prefs struct {
	Mode     string `json:"mode"`     // ModeOff, ModeFallback, ModeStrict
	Provider string `json:"provider"` // Providers[i].ID or "custom"
	// NextDNSID is the NextDNS configuration ID (provider "nextdns").
	NextDNSID string `json:"nextdnsID,omitempty"`
	// Template is the custom server's URI template (provider "custom").
	Template string `json:"template,omitempty"`
	// Bootstrap are optional addresses of the custom server; without
	// them its name is looked up with the system resolver.
	Bootstrap []string `json:"bootstrap,omitempty"`
	// NoECH turns Encrypted Client Hello off (it is used whenever a site
	// publishes a configuration in its HTTPS record).
	NoECH bool `json:"noECH,omitempty"`
	// SystemDomains are extra domains (and their subdomains) always
	// resolved by the system resolver: company or home network names.
	SystemDomains []string `json:"systemDomains,omitempty"`
}

// DefaultPrefs: off, Cloudflare preselected (reachable from every
// network we tried; Quad9 refuses some countries by court order).
func DefaultPrefs() Prefs { return Prefs{Mode: ModeOff, Provider: "cloudflare"} }

const (
	maxTemplateLen   = 2048
	maxBootstrap     = 8
	maxSystemDomains = 64
)

// ParsePrefs decodes a prefs section; anything invalid falls back to the
// defaults field by field.
func ParsePrefs(raw json.RawMessage) Prefs {
	p := DefaultPrefs()
	if len(raw) == 0 {
		return p
	}
	var in Prefs
	if json.Unmarshal(raw, &in) != nil {
		return p
	}
	switch in.Mode {
	case ModeOff, ModeFallback, ModeStrict:
		p.Mode = in.Mode
	}
	if _, ok := ProviderByID(in.Provider); ok || in.Provider == "custom" {
		p.Provider = in.Provider
	}
	if validNextDNSID(in.NextDNSID) {
		p.NextDNSID = in.NextDNSID
	}
	if _, err := ParseTemplate(in.Template); err == nil {
		p.Template = in.Template
	}
	for _, s := range in.Bootstrap {
		if a, err := netip.ParseAddr(s); err == nil && len(p.Bootstrap) < maxBootstrap {
			p.Bootstrap = append(p.Bootstrap, a.String())
		}
	}
	p.NoECH = in.NoECH
	p.SystemDomains = CleanDomains(in.SystemDomains)
	return p
}

// Marshal encodes p for PrefStore.SetExtra.
func (p Prefs) Marshal() json.RawMessage {
	b, _ := json.Marshal(p)
	return b
}

// Server returns the configured server, or an error explaining what is
// missing (custom template, NextDNS ID).
func (p Prefs) Server() (Server, error) {
	if p.Provider == "custom" {
		if p.Template == "" {
			return Server{}, errors.New("no custom DNS over HTTPS address set")
		}
		t, err := ParseTemplate(p.Template)
		if err != nil {
			return Server{}, err
		}
		s := Server{Name: t.u.Host, Template: p.Template}
		for _, b := range p.Bootstrap {
			if a, err := netip.ParseAddr(b); err == nil {
				s.Bootstrap = append(s.Bootstrap, a)
			}
		}
		return s, nil
	}
	pr, ok := ProviderByID(p.Provider)
	if !ok {
		pr = Providers[0]
	}
	tmpl := pr.Template
	if strings.Contains(tmpl, "{id}") {
		if !validNextDNSID(p.NextDNSID) || p.NextDNSID == "" {
			return Server{}, errors.New("no NextDNS configuration ID set")
		}
		tmpl = strings.ReplaceAll(tmpl, "{id}", p.NextDNSID)
	}
	s := Server{Name: pr.Name, Template: tmpl}
	for _, b := range pr.Bootstrap {
		s.Bootstrap = append(s.Bootstrap, netip.MustParseAddr(b))
	}
	return s, nil
}

// ValidNextDNSID reports whether id can be a NextDNS configuration ID.
func ValidNextDNSID(id string) bool { return validNextDNSID(id) }

// validNextDNSID: NextDNS configuration IDs are short hex strings; allow
// letters and digits only (it becomes a URL path segment).
func validNextDNSID(id string) bool {
	if len(id) > 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// CleanDomains normalizes a domain list: lower case, no leading or
// trailing dots, valid names only, no duplicates, at most 64.
func CleanDomains(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, d := range in {
		d = strings.Trim(strings.ToLower(strings.TrimSpace(d)), ".")
		if d == "" || seen[d] || !validQueryName(d) {
			continue
		}
		seen[d] = true
		out = append(out, d)
		if len(out) == maxSystemDomains {
			break
		}
	}
	return out
}

// Template is a parsed RFC 8484 URI template.
type Template struct {
	u   *url.URL
	get string // "?dns=" or "&dns=" when the template has {?dns}/{&dns}; "" for POST
}

// ParseTemplate validates a DoH URI template: an https URL without
// credentials or fragment, optionally ending in the {?dns} or {&dns}
// variable (GET); without it requests are POSTed.
func ParseTemplate(s string) (Template, error) {
	if s == "" || len(s) > maxTemplateLen {
		return Template{}, errors.New("invalid DNS over HTTPS address")
	}
	t := Template{}
	switch {
	case strings.HasSuffix(s, "{?dns}"):
		t.get, s = "?dns=", strings.TrimSuffix(s, "{?dns}")
	case strings.HasSuffix(s, "{&dns}"):
		t.get, s = "&dns=", strings.TrimSuffix(s, "{&dns}")
	}
	if strings.ContainsAny(s, "{} \t\r\n") {
		return Template{}, errors.New("unsupported URI template (only {?dns} is understood)")
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return Template{}, errors.New("the DNS over HTTPS address must be an https:// URL")
	}
	if (t.get == "?dns=") == (u.RawQuery != "") && t.get != "" {
		return Template{}, errors.New("use {?dns} without a query string, {&dns} after one")
	}
	if u.Path == "" {
		u.Path = "/"
	}
	t.u = u
	return t, nil
}
