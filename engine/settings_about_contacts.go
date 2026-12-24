package engine

import (
	"strings"

	"browser/contentblock"
	"browser/doh"
	"browser/internal/brand"
	"browser/internal/i18n"
	"browser/profile"
)

// The "No telemetry" row of Settings › About lists the services the
// browser itself contacts with the current settings (docs/privacy.md has
// the full account), so that turning on secure DNS or the threat lists
// (the Strict posture does both) is reflected there.

// selfContacts lists, in words, what the browser contacts on its own
// (besides the sites the user opens) with the settings of ps.
func selfContacts(ps *profile.PrefStore) []string {
	var out []string
	if ps != nil {
		p := ps.Get()
		dp := doh.ParsePrefs(ps.Extra(doh.PrefsKey))
		if dp.Mode != doh.ModeOff {
			if srv, err := dp.Server(); err == nil && srv.Name != "" {
				out = append(out, i18n.T("settings.about.contact_dns_named", "your secure DNS provider ({name})", "name", srv.Name))
			} else {
				out = append(out, i18n.T("settings.about.contact_dns", "your secure DNS provider"))
			}
		}
		if p.ContentBlocking && adListsDownload(p.BlockLists) {
			out = append(out, i18n.T("settings.about.contact_lists", "the publishers of your content blocker filter lists"))
		}
		if len(contentblock.EnabledThreatLists(p.BlockLists)) > 0 {
			out = append(out, i18n.T("settings.about.contact_threats", "the publishers of your phishing and malware lists"))
		}
	}
	return out
}

// adListsDownload reports whether the content blocker subscribes to
// downloaded ad and tracker lists (not only the built-in starter list).
func adListsDownload(ids []string) bool {
	builtin, ads := false, false
	for _, id := range ids {
		switch {
		case contentblock.IsThreatList(id):
		case id == contentblock.BuiltinID:
			builtin = true
		default:
			if _, ok := contentblock.LookupList(id); ok {
				ads = true
			}
		}
	}
	return ads || !builtin && len(contentblock.DefaultLists()) > 0
}

// selfContactsText is the description of the "No telemetry" row.
func selfContactsText(ps *profile.PrefStore) string {
	tail := " " + i18n.T("settings.about.contacts_tail", "Spelling dictionaries and the AI assistant connect only when you use them.")
	c := selfContacts(ps)
	if len(c) == 0 {
		return i18n.T("settings.about.contacts_none", "No telemetry, crash reports or usage statistics. With your settings, {name} connects only to the sites you open.", "name", brand.Name) + tail
	}
	list := c[0]
	if len(c) > 1 {
		list = i18n.T("settings.about.list_and", "{list} and {last}", "list", strings.Join(c[:len(c)-1], ", "), "last", c[len(c)-1])
	}
	return i18n.T("settings.about.contacts", "No telemetry, crash reports or usage statistics. Besides the sites you open, {name} itself contacts {list}.", "name", brand.Name, "list", list) + tail
}
