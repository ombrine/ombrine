package engine

import (
	"browser/contentblock"
	"browser/doh"
	"browser/internal/i18n"
	"browser/profile"
)

// Display names of things other packages store or offer in English:
// they are translated here, by their stable ID, when shown. The stored
// values (and what agents, MCP clients and AI models see) stay English.

// ContainerName is the name of container c as shown in the UI: a
// default container (profile.DefaultContainers) whose name the user has
// not changed is shown in the UI language; any other name as typed.
func ContainerName(c profile.Container) string {
	if !IsDefaultContainerName(c) {
		return c.Name
	}
	switch c.ID {
	case "personal":
		return i18n.T("i18n_names.container_personal", "Personal")
	case "work":
		return i18n.T("i18n_names.container_work", "Work")
	case "shopping":
		return i18n.T("i18n_names.container_shopping", "Shopping")
	case "banking":
		return i18n.T("i18n_names.container_banking", "Banking")
	}
	return c.Name
}

// IsDefaultContainerName reports whether c is a default container that
// still has its default (English) name.
func IsDefaultContainerName(c profile.Container) bool {
	for _, d := range profile.DefaultContainers {
		if d.ID == c.ID {
			return d.Name == c.Name
		}
	}
	return false
}

// ContentListName is the name of a content-blocking or threat list as
// shown in the UI (contentblock.ListName translated by list ID). Proper
// names (EasyList, uBlock filters, Phishing URL Blocklist) stay as they
// are; descriptive names are translated.
func ContentListName(id string) string {
	switch id {
	case contentblock.BuiltinID:
		return i18n.T("i18n_names.list_builtin", "Built-in starter list")
	case contentblock.UserListID:
		return i18n.T("i18n_names.list_user", "My filters")
	case "peterlowe":
		return i18n.T("i18n_names.list_peterlowe", "Peter Lowe's ad and tracking server list")
	case contentblock.QuickFixesID:
		return i18n.T("i18n_names.list_ublock_quick_fixes", "uBlock filters – Quick fixes")
	case "ublock-privacy":
		return i18n.T("i18n_names.list_ublock_privacy", "uBlock filters – Privacy")
	case "easylist-cookie":
		return i18n.T("i18n_names.list_easylist_cookie", "EasyList Cookie (hides cookie banners)")
	case "ublock-cookies":
		return i18n.T("i18n_names.list_ublock_cookies", "uBlock filters – Annoyances: cookie notices")
	case "ubo-badware":
		return i18n.T("i18n_names.list_ubo_badware", "uBlock Badware risks")
	case "urlhaus":
		return i18n.T("i18n_names.list_urlhaus", "URLhaus malicious hosts")
	case "phishing-database":
		return i18n.T("i18n_names.list_phishing_database", "Phishing.Database (large)")
	case "netapi-compromised":
		return i18n.T("i18n_names.list_netapi_compromised", "NetAPI compromised domains")
	}
	n := contentblock.ListName(id)
	if n == "Browser configuration" { // the browser's own rules (unexported ID)
		return i18n.T("i18n_names.list_browser_config", "Browser configuration")
	}
	return n
}

// DoHProviderInfo is the short description of a built-in DNS over HTTPS
// provider (doh.Provider.Info) in the UI language.
func DoHProviderInfo(p doh.Provider) string {
	switch p.ID {
	case "cloudflare":
		return i18n.T("i18n_names.doh_cloudflare", "No filtering.")
	case "quad9":
		return i18n.T("i18n_names.doh_quad9", "Non-profit (Switzerland); blocks known malicious domains.")
	case "mullvad":
		return i18n.T("i18n_names.doh_mullvad", "No filtering; no logs (Sweden).")
	case "nextdns":
		return i18n.T("i18n_names.doh_nextdns", "Uses your NextDNS configuration (its filtering and logging settings).")
	}
	return p.Info
}
