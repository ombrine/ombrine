package ui

import (
	"encoding/json"
	htmltemplate "html/template"
	"net/url"
	"strings"

	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
)

// Vertical tabs on about:settings (a "Tabs" section right after
// Appearance) and in the tab strip's context menus.

func init() {
	engine.RegisterSettingsSection(engine.SettingsSection{ID: "tab-layout", Title: "Tabs", TitleMsg: i18n.M("settings.section.tab_layout", "Tabs"), Group: engine.SettingsGroupAppearance, Order: 105, // i18n:ignore: English title (TitleMsg is shown)
		KeywordsMsg: i18n.M("settings.tab_layout.keywords", "vertical side tabs list collapse"),
		Render:      renderVTabsSettings, Action: vtabsSettingsAction})
}

var vtabsSettingsTmpl = htmltemplate.Must(htmltemplate.New("tab-layout").Funcs(i18n.Funcs()).Parse(`<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}
<div class="opt"><span class="lab">{{T "settings.tab_layout.side" "Show tabs on the side"}}<div class="desc">{{T "settings.tab_layout.side_desc" "A tab list left of the page instead of the tab strip. Also in the menu of a right click on the tab strip."}}</div></span><input type="checkbox" name="vertical" aria-label="{{T "settings.tab_layout.side" "Show tabs on the side"}}"{{if .P.On}} checked{{end}}></div>
<div class="opt"><span class="lab">{{T "settings.tab_layout.collapse" "Collapse the side tab list to icons"}}<div class="desc">{{T "settings.tab_layout.collapse_desc" "The list shows only icons and expands while the pointer rests on it."}}</div></span><input type="checkbox" name="collapsed" aria-label="{{T "settings.tab_layout.collapse" "Collapse the side tab list to icons"}}"{{if .P.Collapsed}} checked{{end}}{{if .P.On}}><input type="hidden" name="collapsible" value="1"{{else}} disabled{{end}}></div>
</form>`))

func renderVTabsSettings(c *engine.SettingsContext) htmltemplate.HTML {
	if c.Prefs == nil {
		return htmltemplate.HTML(`<p class="placeholder">` + htmltemplate.HTMLEscapeString(i18n.T("settings.tab_layout.unavailable", "Tab settings are not available in this window.")) + `</p>`)
	}
	var sb strings.Builder
	_ = vtabsSettingsTmpl.Execute(&sb, map[string]any{"C": c, "P": parseVTabsPrefs(c.Prefs.Extra(vtabsPrefsKey))})
	return htmltemplate.HTML(sb.String())
}

func vtabsSettingsAction(c *engine.SettingsContext, f url.Values) string {
	if c.Prefs == nil {
		return ""
	}
	p := parseVTabsPrefs(c.Prefs.Extra(vtabsPrefsKey))
	p.On = f.Get("vertical") == "on"
	if f.Get("collapsible") == "1" { // the box is disabled (and not submitted) while the list is off: keep the choice
		p.Collapsed = f.Get("collapsed") == "on"
	}
	raw, err := json.Marshal(p)
	if err == nil {
		err = c.Prefs.SetExtra(vtabsPrefsKey, raw)
	}
	if err != nil {
		return i18n.T("settings.tab_layout.save_failed", "Settings could not be saved: {err}", "err", err.Error())
	}
	return engine.SettingsSavedMessage()
}

// vtLayoutEntry is the menu entry that switches between the tab strip
// and the side list.
func (b *Browser) vtLayoutEntry() menuEntry {
	if b.vtabsOn() {
		return menuEntry{label: i18n.T("vtabs_settings.top", "Show tabs at the top"), act: func() { b.setVerticalTabs(false) }}
	}
	return menuEntry{label: i18n.T("vtabs_settings.side", "Show tabs on the side"), act: func() { b.setVerticalTabs(true) }}
}

// openStripMenu opens the context menu of the tab strip's (or the side
// list's) background at x, y (chrome px).
func (b *Browser) openStripMenu(x, y float64) {
	b.closeTabOverlays()
	b.tx.cardTab, b.tx.hoverTab = nil, nil
	es := []menuEntry{
		{label: i18n.T("vtabs_settings.new_tab", "New tab"), hint: accelLabel(false, "T"), disabled: len(b.tabs) >= maxTabs, act: func() { b.openNewTab() }},
		{label: i18n.T("vtabs_settings.reopen", "Reopen closed tab"), hint: accelLabel(true, "T"), disabled: len(b.fx.closed) == 0, act: b.reopenClosedTab},
		{sep: true},
	}
	if b.vtabsOn() {
		label := i18n.T("vtabs_settings.collapse", "Collapse tab list")
		if b.vt.prefs.Collapsed {
			label = i18n.T("vtabs_settings.expand", "Expand tab list")
		}
		es = append(es, menuEntry{label: label, act: b.vtToggleCollapsed})
	}
	es = append(es, b.vtLayoutEntry())
	b.openMenu(es, geom.RectXYWH(x, y-2, 0, 0), false, false)
}
