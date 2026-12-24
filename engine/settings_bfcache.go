package engine

import (
	htmltemplate "html/template"
	"net/url"
	"strings"

	"browser/internal/i18n"
)

// about:settings "Back/forward cache" (Advanced, Performance): how much
// memory the pages kept for Back and Forward may use: Automatic,
// Smaller or Off (bfbudget.go). The row belongs to the Performance
// section, which the window registers with the Memory Saver
// (ui/discard.go): that section puts BFCacheSettingsRow in its form and
// calls BFCacheSettingsSave from its Action. The choice is saved in the
// profile's prefs (extra section "bfCache"; a private window shows and
// changes the regular profile's, like other settings) and applies to
// the open pages at once.

var bfSettingsT = htmltemplate.Must(htmltemplate.New("bfcache").Funcs(i18n.Funcs()).Parse(`<div class="opt" data-keywords="bfcache history memory"><span class="lab">{{T "settings.bfcache.label" "Back/forward cache"}}<div class="desc">{{T "settings.bfcache.desc" "Pages you leave stay in memory for a while, so that Back and Forward show them at once. Automatic sizes it to your device's memory, and keeps less for a while when memory runs short. Smaller keeps at most two pages per tab, in a quarter of that memory. Off keeps none: Back and Forward load the page again."}}</div></span><select name="bfcache">
<option value="auto"{{if eq .Mode "auto"}} selected{{end}}>{{T "settings.bfcache.auto" "Automatic"}}</option>
<option value="smaller"{{if eq .Mode "smaller"}} selected{{end}}>{{T "settings.bfcache.smaller" "Smaller"}}</option>
<option value="off"{{if eq .Mode "off"}} selected{{end}}>{{T "common.off" "Off"}}</option>
</select></div>`))

// BFCacheSettingsRow returns the "Back/forward cache" row of
// about:settings: a select named "bfcache", to put inside the form of
// the section that shows it.
func BFCacheSettingsRow(c *SettingsContext) htmltemplate.HTML {
	var b strings.Builder
	if err := bfSettingsT.Execute(&b, map[string]any{"Mode": string(BFCacheModeOf(c.Prefs))}); err != nil {
		return ""
	}
	return htmltemplate.HTML(b.String())
}

// BFCacheSettingsSave stores the choice of a submitted form that holds
// BFCacheSettingsRow. A form without the control, or with a value that
// is not one of its options, changes nothing.
func BFCacheSettingsSave(c *SettingsContext, f url.Values) error {
	m := BFCacheMode(f.Get("bfcache"))
	if !validBFCacheMode(m) {
		return nil
	}
	return SetBFCacheMode(c.Prefs, m)
}
