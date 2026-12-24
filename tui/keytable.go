package tui

import (
	"strings"

	"browser/engine"
	"browser/internal/i18n"
)

// keyGroups is the one list of text-mode keys: the ? overlay (helpText)
// and the about:help start page (engine.Config.HelpKeys) are both made
// from it, so they cannot disagree. Rows fit the overlay: keys at most
// helpKeyCol-2 columns, the description at most 48.
var keyGroups = []keyGroup{
	{Name: i18n.M("tui.keytable.navigation", "Navigation"), Keys: []keyRow{
		{Keys: "Alt-Left/Right", What: i18n.M("tui.keytable.navigation_1", "back, forward (also Backspace, H, L)")},
		{Keys: "r x", What: i18n.M("tui.keytable.navigation_reload", "reload / stop loading")},
		{Keys: "Space - PgDn PgUp", What: i18n.M("tui.keytable.navigation_2", "page down / page up")},
		{Keys: "j k  Home End", What: i18n.M("tui.keytable.navigation_3", "line down/up / top, bottom")},
		{Keys: "< >", What: i18n.M("tui.keytable.navigation_4", "scroll sideways (wide tables, pre)")},
		{Keys: "g o  G O", What: i18n.M("tui.keytable.navigation_5", "go to an address / edit the current one")},
		{Keys: "a b B", What: i18n.M("tui.keytable.navigation_6", "bookmark the page / bookmarks / history")},
	}},
	{Name: i18n.M("tui.keytable.links", "Links and forms"), Keys: []keyRow{
		{Keys: "Arrow keys", What: i18n.M("tui.keytable.links_1", "move between links/fields (Tab: page order)")},
		{Keys: "Enter", What: i18n.M("tui.keytable.links_2", "follow link, press button, edit field")},
		{Keys: "i", What: i18n.M("tui.keytable.links_3", "edit the selected text field")},
		{Keys: "f F", What: i18n.M("tui.keytable.links_4", "hints: type a label to follow / open in a tab")},
		{Keys: "d D", What: i18n.M("tui.keytable.links_5", "download the link / downloads")},
		{Keys: "Mouse", What: i18n.M("tui.keytable.links_6", "click follows, middle click: tab, wheel scrolls")},
	}},
	{Name: i18n.M("tui.keytable.tabs", "Tabs"), Keys: []keyRow{
		{Keys: "t T", What: i18n.M("tui.keytable.tabs_1", "new tab / open the link in a new tab")},
		{Keys: "{ }  W  Alt-t", What: i18n.M("tui.keytable.tabs_2", "previous, next tab / close it / list of tabs")},
	}},
	{Name: i18n.M("tui.keytable.reading", "Reading"), Keys: []keyRow{
		{Keys: "v  c  I", What: i18n.M("tui.keytable.reading_1", "reader view / page colours / images on, off")},
		{Keys: "/ n N  =", What: i18n.M("tui.keytable.reading_2", "find, next/previous match / page information")},
	}},
	{Name: i18n.M("tui.keytable.js", "JavaScript and site settings"), Keys: []keyRow{
		{Keys: "J", What: i18n.M("tui.keytable.js_1", "JavaScript for this site: off, first-party, on")},
	}},
	{Name: i18n.M("tui.keytable.quitting", "Quitting"), Keys: []keyRow{
		{Keys: "Ctrl-Z Ctrl-L", What: i18n.M("tui.keytable.quitting_1", "suspend (fg resumes) / redraw the screen")},
		{Keys: "q Q  ? F1", What: i18n.M("tui.keytable.quitting_2", "quit (asks) / quit now / this help")},
	}},
}

// keyGroup and keyRow hold the key table with lazily translated texts.
type keyGroup struct {
	Name i18n.Msg
	Keys []keyRow
}

type keyRow struct {
	Keys string // key names: not translated
	What i18n.Msg
}

// keyTableIn returns the key table with its texts in the current
// language (English for tr == false).
func keyTableIn(tr bool) []engine.HelpGroup {
	out := make([]engine.HelpGroup, len(keyGroups))
	for i, g := range keyGroups {
		name := g.Name.Src
		if tr {
			name = g.Name.String()
		}
		rows := make([]engine.HelpKey, len(g.Keys))
		for j, k := range g.Keys {
			what := k.What.Src
			if tr {
				what = k.What.String()
			}
			rows[j] = engine.HelpKey{Keys: k.Keys, What: what}
		}
		out[i] = engine.HelpGroup{Name: name, Keys: rows}
	}
	return out
}

// keyTable is the table in English (the tests check its layout).
var keyTable = keyTableIn(false)

// helpKeyCol is the width of the keys column of the overlay.
const helpKeyCol = 18

// helpPage is the start page and the page of new empty tabs.
const helpPage = "about:help"

// helpText is the ? overlay in English (the tests check it against
// keyTable); helpTextOf builds it for a table.
var helpText = helpTextOf(keyTable)

func helpTextOf(table []engine.HelpGroup) string {
	var b strings.Builder
	for _, g := range table {
		for _, k := range g.Keys {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(k.Keys)
			b.WriteString(strings.Repeat(" ", max(1, helpKeyCol-len(k.Keys))))
			b.WriteString(k.What)
		}
	}
	return b.String()
}
