package profile

// JavaScript trust tiers. Between scripts blocked and scripts allowed
// there is "first-party only": the page's own scripts run (inline ones,
// event handler attributes, javascript: URLs, and scripts loaded from the
// top-level page's own site, see SiteKey), while scripts from other sites
// and every script of a third-party frame do not. The engine enforces the
// tier (engine/sitesettings.go); this file only stores it.
//
// Storage stays compatible with files written before the tier existed:
// the global setting is Prefs.JavaScript (true: allowed) plus
// Prefs.JavaScriptFirstParty (meaningful while JavaScript is false), and
// a site override is SiteSettings.JavaScript with the extra Toggle value
// ToggleFirstParty. An older build reading a newer file sees a
// first-party global as "blocked" and a first-party site override as no
// override, both on the safe side.

// JSTier is a JavaScript trust level, ordered from the most restrictive.
type JSTier uint8

const (
	JSBlocked    JSTier = iota // no script runs
	JSFirstParty               // only the page's own site's scripts run
	JSAllowed                  // every script runs
)

// ToggleFirstParty is the site override "first-party scripts only"
// (SiteSettings.JavaScript only; other fields treat it as unset).
const ToggleFirstParty Toggle = "firstParty"

// String returns the tier's stable name: "block", "firstParty" or
// "allow" (the values of about:settings forms and of Toggle).
func (t JSTier) String() string { return string(t.Toggle()) }

// Label is the tier's short English label for menus.
func (t JSTier) Label() string {
	switch t {
	case JSFirstParty:
		return "First-party only"
	case JSAllowed:
		return "Allowed"
	}
	return "Blocked"
}

// Toggle returns the site override that pins the tier.
func (t JSTier) Toggle() Toggle {
	switch t {
	case JSFirstParty:
		return ToggleFirstParty
	case JSAllowed:
		return ToggleAllow
	}
	return ToggleBlock
}

// Next returns the following tier in the cycle Blocked, First-party
// only, Allowed, Blocked (text mode's J key).
func (t JSTier) Next() JSTier {
	switch t {
	case JSBlocked:
		return JSFirstParty
	case JSFirstParty:
		return JSAllowed
	}
	return JSBlocked
}

// ParseJSTier parses a tier name (String's values; "firstparty" and
// "first-party" are accepted too).
func ParseJSTier(s string) (JSTier, bool) {
	switch s {
	case "block", "blocked":
		return JSBlocked, true
	case "firstParty", "firstparty", "first-party":
		return JSFirstParty, true
	case "allow", "allowed":
		return JSAllowed, true
	}
	return JSBlocked, false
}

// JSTier resolves a JavaScript site override against the global tier.
func (t Toggle) JSTier(global JSTier) JSTier {
	switch t {
	case ToggleAllow:
		return JSAllowed
	case ToggleBlock:
		return JSBlocked
	case ToggleFirstParty:
		return JSFirstParty
	}
	return global
}

// validJS is valid for SiteSettings.JavaScript, which also takes
// ToggleFirstParty.
func (t Toggle) validJS() Toggle {
	if t == ToggleFirstParty {
		return t
	}
	return t.valid()
}

// jsRank orders JavaScript overrides by restriction (mergeSiteSettings).
func jsRank(t Toggle) int {
	switch t {
	case ToggleBlock:
		return 3
	case ToggleFirstParty:
		return 2
	case ToggleAllow:
		return 1
	}
	return 0
}

// JSTier returns the global JavaScript tier.
func (p Prefs) JSTier() JSTier {
	switch {
	case p.JavaScript:
		return JSAllowed
	case p.JavaScriptFirstParty:
		return JSFirstParty
	}
	return JSBlocked
}

// SetJSTier sets the global JavaScript tier as the user's deliberate
// choice (JavaScriptSet): use it inside PrefStore.Update.
func (p *Prefs) SetJSTier(t JSTier) {
	p.JavaScript = t == JSAllowed
	p.JavaScriptFirstParty = t == JSFirstParty
	p.JavaScriptSet = true
}

// SetJSTier stores the global JavaScript tier (about:settings, the
// first-run page's postures).
func (s *PrefStore) SetJSTier(t JSTier) error {
	return s.Update(func(p *Prefs) { p.SetJSTier(t) })
}

// SetSiteJSTier remembers a tier for a site (a SiteKey, URL or host
// name), the toolbar pin's write.
func (s *PrefStore) SetSiteJSTier(site string, t JSTier) error {
	return s.UpdateSite(site, func(ss *SiteSettings) { ss.JavaScript = t.Toggle() })
}
