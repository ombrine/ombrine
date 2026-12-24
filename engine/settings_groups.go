package engine

import (
	"strings"

	"browser/internal/brand"
	"browser/internal/i18n"
)

// about:settings groups. The page is laid out in a fixed list of groups
// (the sidebar entries, in this order); every section belongs to one.
// A section names its group with SettingsSection.Group (use one of the
// SettingsGroup* constants); the section's Order sorts it inside the
// group. Sections of the built-in features are placed by
// settingsSectionGroups (the page's layout decision wins over their Group
// field, so the order stays coherent while features are added). An
// unknown or empty Group puts a section under Advanced.

// The about:settings groups (SettingsSection.Group values).
const (
	SettingsGroupYou        = "You and your data"
	SettingsGroupPrivacy    = "Privacy and security"
	SettingsGroupSites      = "Site settings"
	SettingsGroupAppearance = "Appearance"
	SettingsGroupSearch     = "Search"
	SettingsGroupDownloads  = "Downloads"
	SettingsGroupBlocker    = "Content blocking"
	SettingsGroupAssistant  = "AI assistant"
	SettingsGroupAutomation = "Automation (MCP)"
	SettingsGroupAdvanced   = "Advanced"
	SettingsGroupAbout      = "About"
)

// settingsGroups is the sidebar: anchor ID (g-<id>) and title, in order.
var settingsGroups = []struct{ id, title string }{
	{"you", SettingsGroupYou},
	{"privacy", SettingsGroupPrivacy},
	{"sites", SettingsGroupSites},
	{"appearance", SettingsGroupAppearance},
	{"search", SettingsGroupSearch},
	{"downloads", SettingsGroupDownloads},
	{"blocker", SettingsGroupBlocker},
	{"assistant", SettingsGroupAssistant},
	{"automation", SettingsGroupAutomation},
	{"advanced", SettingsGroupAdvanced},
	{"about", SettingsGroupAbout},
}

// settingsSectionGroups places the sections of the built-in features
// (by section ID), whatever their Group field says.
var settingsSectionGroups = map[string]string{
	"profile":          SettingsGroupYou,
	"startup":          SettingsGroupYou,
	"autofill":         SettingsGroupYou,
	"profile-transfer": SettingsGroupYou,
	"privacy":          SettingsGroupPrivacy,
	"clear-data":       SettingsGroupPrivacy,
	"clear-on-exit":    SettingsGroupPrivacy,
	"site-data":        SettingsGroupPrivacy,
	"sites":            SettingsGroupSites,
	"media":            SettingsGroupSites,
	"appearance":       SettingsGroupAppearance,
	"search":           SettingsGroupSearch,
	"downloads":        SettingsGroupDownloads,
	"content-blocking": SettingsGroupBlocker,
	"my-filters":       SettingsGroupBlocker,
	"assistant":        SettingsGroupAssistant,
	"agent-control":    SettingsGroupAutomation,
	"performance":      SettingsGroupAdvanced,
	"spellcheck":       SettingsGroupAdvanced,
	"reset":            SettingsGroupAdvanced,
	"about":            SettingsGroupAbout,
}

// settingsGroupAliases maps other group names sections may use.
var settingsGroupAliases = map[string]string{
	"privacy":          SettingsGroupPrivacy,
	"security":         SettingsGroupPrivacy,
	"you":              SettingsGroupYou,
	"your data":        SettingsGroupYou,
	"profile":          SettingsGroupYou,
	"autofill":         SettingsGroupYou,
	"on startup":       SettingsGroupYou,
	"sites":            SettingsGroupSites,
	"permissions":      SettingsGroupSites,
	"search engine":    SettingsGroupSearch,
	"content blocking": SettingsGroupBlocker,
	"content blocker":  SettingsGroupBlocker,
	"ad blocking":      SettingsGroupBlocker,
	"assistant":        SettingsGroupAssistant,
	"automation":       SettingsGroupAutomation,
	"mcp":              SettingsGroupAutomation,
	"languages":        SettingsGroupAdvanced,
	"system":           SettingsGroupAdvanced,
	"updates":          SettingsGroupAbout,
}

// settingsGroupIndex returns the position of section s's group in
// settingsGroups.
func settingsGroupIndex(s SettingsSection) int {
	g, ok := settingsSectionGroups[s.ID]
	if !ok {
		g = strings.TrimSpace(s.Group)
	}
	for i, sg := range settingsGroups {
		if strings.EqualFold(g, sg.title) {
			return i
		}
	}
	if a, ok := settingsGroupAliases[strings.ToLower(g)]; ok {
		for i, sg := range settingsGroups {
			if sg.title == a {
				return i
			}
		}
	}
	return settingsGroupAdvanced
}

// settingsGroupAdvanced is the index of the Advanced group.
var settingsGroupAdvanced = func() int {
	for i, g := range settingsGroups {
		if g.title == SettingsGroupAdvanced {
			return i
		}
	}
	return len(settingsGroups) - 1
}()

// settingsGroupTitle returns group (a SettingsGroup* constant) in the UI
// language; other names as they are.
func settingsGroupTitle(group string) string {
	switch group {
	case SettingsGroupYou:
		return i18n.T("settings.group.you", "You and your data")
	case SettingsGroupPrivacy:
		return i18n.T("settings.group.privacy", "Privacy and security")
	case SettingsGroupSites:
		return i18n.T("settings.group.sites", "Site settings")
	case SettingsGroupAppearance:
		return i18n.T("settings.group.appearance", "Appearance")
	case SettingsGroupSearch:
		return i18n.T("settings.group.search", "Search")
	case SettingsGroupDownloads:
		return i18n.T("settings.group.downloads", "Downloads")
	case SettingsGroupBlocker:
		return i18n.T("settings.group.blocker", "Content blocking")
	case SettingsGroupAssistant:
		return i18n.T("settings.group.assistant", "AI assistant")
	case SettingsGroupAutomation:
		return i18n.T("settings.group.automation", "Automation (MCP)")
	case SettingsGroupAdvanced:
		return i18n.T("settings.group.advanced", "Advanced")
	case SettingsGroupAbout:
		return i18n.T("settings.group.about", "About")
	}
	return group
}

// displayTitle is the section's title in the UI language: TitleMsg
// (where {name} stands for the browser's name), else the catalog's
// translation of the English title, else Title.
func (s SettingsSection) displayTitle() string {
	if !s.TitleMsg.IsZero() {
		return s.TitleMsg.T("name", brand.Name)
	}
	return i18n.Source(s.Title)
}

// searchContext is what a search matches a whole section against: the
// English and the shown title and keywords, lower case.
func (s SettingsSection) searchContext() string {
	ctx := s.Title + " " + s.Keywords
	if t := s.displayTitle(); t != s.Title {
		ctx += " " + t
	}
	if !s.KeywordsMsg.IsZero() {
		ctx += " " + s.KeywordsMsg.String()
	}
	return strings.ToLower(ctx)
}
