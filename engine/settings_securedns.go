package engine

import (
	htmltemplate "html/template"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"browser/doh"
	"browser/internal/i18n"
)

// about:settings: "Secure DNS" (DNS over HTTPS, package doh). The
// settings live in the profile's doh.PrefsKey section; the profile
// installs the resolver (profile/securedns.go).

const secureDNSTmpl = `
{{define "s-secure-dns"}}
<form action="about:settings" method="get" data-apply="change" id="sdns-form">{{.C.Hidden}}<input type="hidden" name="op" value="save">
<div class="opt"><span class="lab">{{T "settings.secure_dns.use" "Use secure DNS"}}<div class="desc">{{T "settings.secure_dns.use_desc" "Look up sites through an encrypted connection to the provider below, so your network can't see or change the lookups."}}</div></span>
<select name="mode" aria-label="{{T "settings.secure_dns.mode" "Secure DNS mode"}}">{{range .Modes}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
<div class="opt"><span class="lab">{{T "settings.secure_dns.provider" "Provider"}}<div class="desc">{{.ProviderInfo}}</div></span>
<select name="provider" aria-label="{{T "settings.secure_dns.provider_label" "Secure DNS provider"}}">{{range .Providers}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
{{if eq .P.Provider "nextdns"}}<div class="opt"><span class="lab">{{T "settings.secure_dns.nextdns" "NextDNS configuration ID"}}<div class="desc">{{T "settings.secure_dns.nextdns_desc" "The ID shown on my.nextdns.io (letters and digits)."}}</div><input type="text" class="wide" name="nextdns" value="{{.P.NextDNSID}}" placeholder="abc123" maxlength="32"></span></div>{{end}}
{{if eq .P.Provider "custom"}}<div class="opt"><span class="lab">{{T "settings.secure_dns.server" "Server address"}}<div class="desc">{{T "settings.secure_dns.server_desc" "An https:// address (RFC 8484), e.g. https://dns.example/dns-query; add {dns} at the end to send queries with GET." "dns" "{?dns}"}}</div><input type="text" class="wide" name="template" value="{{.P.Template}}" placeholder="https://dns.example/dns-query" maxlength="2048"></span></div>
<div class="opt"><span class="lab">{{T "settings.secure_dns.bootstrap" "Server IP addresses (optional)"}}<div class="desc">{{T "settings.secure_dns.bootstrap_desc" "Comma-separated. Without them the server's own name is looked up with your network's DNS."}}</div><input type="text" class="wide" name="bootstrap" value="{{.Bootstrap}}" placeholder="192.0.2.53, 2001:db8::53"></span></div>{{end}}
<div class="opt"><span class="lab">Encrypted Client Hello<div class="desc">{{T "settings.secure_dns.ech_desc" "Hide the name of sites that support it from the network (needs secure DNS)."}}</div></span><input type="checkbox" name="ech" aria-label="Encrypted Client Hello"{{if not .P.NoECH}} checked{{end}}></div>
<div class="opt"><span class="lab">{{T "settings.secure_dns.system_domains" "Always use your network's DNS for"}}<div class="desc">{{T "settings.secure_dns.system_domains_desc" "Comma-separated domains (with their subdomains), for company or home network names. Single-label names, .local, .lan, .home.arpa and .internal always are, and with fallback your system's search domains."}}</div><input type="text" class="wide" name="domains" value="{{.Domains}}" placeholder="corp.example.com, nas.example"></span></div>
</form>
<div class="opt" id="sdns-status"><span class="lab">{{T "settings.secure_dns.status" "Status"}}<div class="desc">{{.Status}}</div></span></div>
{{if .ShowBypass}}<form action="about:settings" method="get" class="opt" id="sdns-bypass">{{.C.Hidden}}
{{if .Bypassing}}<span class="lab">{{T "settings.secure_dns.bypassing" "Using your network's DNS until {time}" "time" .BypassUntil}}<div class="desc">{{T "settings.secure_dns.bypassing_desc" "To sign in to this network. Secure DNS resumes afterwards."}}</div></span><button type="submit" name="op" value="resume">{{T "settings.secure_dns.resume" "Resume secure DNS now"}}</button>
{{else}}<span class="lab">{{T "settings.secure_dns.sign_in" "Sign in to a network"}}<div class="desc">{{T "settings.secure_dns.sign_in_desc" "Hotel, airport or train Wi-Fi sign-in pages can't be found with secure DNS only. This uses your network's DNS for 5 minutes."}}</div></span><button type="submit" name="op" value="bypass">{{T "settings.secure_dns.bypass" "Use network DNS for 5 minutes"}}</button>{{end}}
</form>{{end}}
{{end}}`

var secureDNST = htmltemplate.Must(htmltemplate.New("sdns").Funcs(i18n.Funcs()).Parse(secureDNSTmpl))

func renderSecureDNSSettings(c *SettingsContext) htmltemplate.HTML {
	if c.Prefs == nil {
		return ""
	}
	p := doh.ParsePrefs(c.Prefs.Extra(doh.PrefsKey))
	modes := []optLV{
		{doh.ModeOff, i18n.T("settings.secure_dns.mode_off", "Off: use your network's DNS"), false},
		{doh.ModeFallback, i18n.T("settings.secure_dns.mode_fallback", "On, with your network's DNS when it fails"), false},
		{doh.ModeStrict, i18n.T("settings.secure_dns.mode_strict", "On, secure DNS only"), false},
	}
	for i := range modes {
		modes[i].Sel = modes[i].V == p.Mode
	}
	var provs []optLV
	info := ""
	for _, pr := range doh.Providers {
		provs = append(provs, optLV{pr.ID, pr.Name, pr.ID == p.Provider})
		if pr.ID == p.Provider {
			info = DoHProviderInfo(pr)
		}
	}
	provs = append(provs, optLV{"custom", i18n.T("settings.secure_dns.custom", "Custom"), p.Provider == "custom"})
	if p.Provider == "custom" {
		info = i18n.T("settings.secure_dns.custom_info", "A DNS over HTTPS server of your choice.")
	}
	status, showBypass, bypassing, untilStr := secureDNSStatus(c, p)
	var b strings.Builder
	if err := secureDNST.ExecuteTemplate(&b, "s-secure-dns", map[string]any{"C": c, "P": p, "Modes": modes,
		"Providers": provs, "ProviderInfo": info, "Bootstrap": strings.Join(p.Bootstrap, ", "),
		"Domains": strings.Join(p.SystemDomains, ", "), "Status": status, "ShowBypass": showBypass,
		"Bypassing": bypassing, "BypassUntil": untilStr}); err != nil {
		return ""
	}
	return htmltemplate.HTML(b.String())
}

// secureDNSStatus describes the resolver's state.
func secureDNSStatus(c *SettingsContext, p doh.Prefs) (status string, showBypass, bypassing bool, untilStr string) {
	if p.Mode == doh.ModeOff {
		return i18n.T("settings.secure_dns.st_off", "Off. Your network's DNS server sees the names of the sites you visit."), false, false, ""
	}
	if c.Profile == nil {
		return "", false, false, ""
	}
	r, err := c.Profile.SecureDNS()
	if r == nil {
		if err != nil {
			s := i18n.T("settings.secure_dns.st_unused", "Not in use: {err}.", "err", err.Error())
			if p.Mode == doh.ModeStrict {
				s += " " + i18n.T("settings.secure_dns.st_unused_strict", "Sites can't be loaded until this is fixed.")
			}
			return s, false, false, ""
		}
		return i18n.T("settings.secure_dns.st_next_load", "Starts with the next page load."), false, false, ""
	}
	st := r.Status()
	showBypass = st.Mode == doh.ModeStrict
	if !st.BypassUntil.IsZero() {
		bypassing, untilStr = true, i18n.Format(i18n.Time(st.BypassUntil.Local()))
	}
	switch {
	case !st.LastErrAt.IsZero() && st.LastErrAt.After(st.LastOK):
		status = i18n.T("settings.secure_dns.st_failing", "Not working ({when}): {err}", "when", sdnsAgo(st.LastErrAt), "err", st.LastErr)
		if st.Captive {
			status += ". " + i18n.T("settings.secure_dns.st_captive", "The network may require you to sign in.")
		}
		if st.Mode == doh.ModeFallback {
			status += " " + i18n.T("settings.secure_dns.st_fallback", "Your network's DNS is used meanwhile.")
		}
	case !st.LastOK.IsZero():
		status = i18n.T("settings.secure_dns.st_working", "Working: last answer from {server} {when}.", "server", st.Server, "when", sdnsAgo(st.LastOK))
	default:
		status = i18n.T("settings.secure_dns.st_idle", "On ({server}); no lookup yet.", "server", st.Server)
	}
	if st.Fallbacks > 0 {
		status += " " + i18n.T("settings.secure_dns.st_fallbacks", "{n, plural, one {# lookup} other {# lookups}} used your network's DNS after a failure.", "n", int(st.Fallbacks))
	}
	return status, showBypass, bypassing, untilStr
}

func sdnsAgo(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return i18n.T("settings.secure_dns.secs_ago", "{n} s ago", "n", int(d/time.Second))
	case d < time.Hour:
		return i18n.T("settings.secure_dns.mins_ago", "{n} min ago", "n", int(d/time.Minute))
	}
	return i18n.Format(i18n.DateTime(t.Local()))
}

func secureDNSSettingsAction(c *SettingsContext, f url.Values) string {
	ps := c.Prefs
	if ps == nil {
		return ""
	}
	switch f.Get("op") {
	case "bypass", "resume":
		if c.Profile == nil {
			return ""
		}
		r, _ := c.Profile.SecureDNS()
		if r == nil {
			return ""
		}
		if f.Get("op") == "resume" {
			r.Bypass(0)
			return i18n.T("settings.secure_dns.resumed", "Secure DNS resumed.")
		}
		r.Bypass(5 * time.Minute)
		return i18n.T("settings.secure_dns.bypassed", "Your network's DNS is used for 5 minutes: open any http:// page to reach the sign-in page.")
	case "save":
	default:
		return ""
	}
	p := doh.ParsePrefs(ps.Extra(doh.PrefsKey))
	switch m := f.Get("mode"); m {
	case doh.ModeOff, doh.ModeFallback, doh.ModeStrict:
		p.Mode = m
	}
	if v := f.Get("provider"); v != "" {
		if _, ok := doh.ProviderByID(v); ok || v == "custom" {
			p.Provider = v
		}
	}
	p.NoECH = f.Get("ech") != "on"
	msg := ""
	if f.Has("nextdns") {
		id := strings.TrimSpace(f.Get("nextdns"))
		if doh.ValidNextDNSID(id) {
			p.NextDNSID = id
		} else {
			msg = i18n.T("settings.secure_dns.bad_nextdns", "A NextDNS configuration ID has only letters and digits.")
		}
	}
	if f.Has("template") {
		t := strings.TrimSpace(f.Get("template"))
		if _, err := doh.ParseTemplate(t); err == nil || t == "" {
			p.Template = t
		} else {
			msg = err.Error() + "."
		}
	}
	if f.Has("bootstrap") {
		var addrs []string
		for _, s := range strings.Split(f.Get("bootstrap"), ",") {
			if s = strings.TrimSpace(s); s == "" {
				continue
			}
			a, err := netip.ParseAddr(s)
			if err != nil {
				msg = i18n.T("settings.secure_dns.bad_ip", "Not an IP address: {addr}.", "addr", sdnsTrunc(s, 60))
				continue
			}
			if len(addrs) < 8 {
				addrs = append(addrs, a.String())
			}
		}
		p.Bootstrap = addrs
	}
	if f.Has("domains") {
		p.SystemDomains = doh.CleanDomains(strings.Split(f.Get("domains"), ","))
	}
	if err := ps.SetExtra(doh.PrefsKey, p.Marshal()); err != nil {
		return savedMsg(err)
	}
	if msg != "" {
		return msg
	}
	if p.Mode != doh.ModeOff {
		if _, err := p.Server(); err != nil {
			return i18n.T("settings.secure_dns.saved_unused", "Saved, but secure DNS is not in use yet: {err}.", "err", err.Error())
		}
	}
	return SettingsSavedMessage()
}

func sdnsTrunc(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "secure-dns", Title: "Secure DNS", TitleMsg: i18n.M("settings.section.secure_dns", "Secure DNS"), Group: "Privacy and security", Order: 240,
		Render: renderSecureDNSSettings, Action: secureDNSSettingsAction})
}
