package engine

import (
	"encoding/json"
	htmltemplate "html/template"
	"net/url"
	"strings"

	"browser/internal/i18n"
)

// The "Language" section of about:settings (Appearance): the language of
// Ombrine's own interface (internal/i18n): Automatic (the OS's UI
// language) or one of i18n.Languages by its native name; the machine
// translated ones (all but English, French and Spanish) say so. Saved in the profile's
// i18n.PrefKey section; cmd/browser applies it at start. Changing it
// switches the language at once (the chrome repaints, internal pages
// rebuild); text built earlier (open dialogs, some menus) follows after a
// restart. Web pages, Accept-Language and navigator.languages are not
// affected.

var langSettingsT = htmltemplate.Must(htmltemplate.New("lang").Funcs(i18n.Funcs()).Parse(`
{{define "s-language"}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}
<div class="opt"><span class="lab">{{T "settings.lang.label" "Language of Ombrine"}}<div class="desc">{{T "settings.lang.desc" "Menus, settings and messages. Web pages keep their own language."}} {{T "settings.lang.machine_note" "Languages marked as machine translated have not been reviewed by a native speaker yet."}}</div></span><select name="uilang" aria-label="{{T "settings.lang.label" "Language of Ombrine"}}">
<option value="auto"{{if eq .Setting "auto"}} selected{{end}}>{{T "settings.lang.auto" "Automatic ({lang})" "lang" .AutoName}}</option>
{{range .Langs}}<option value="{{.V}}" lang="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>
{{end}}</select></div>
</form>{{end}}`))

type langOpt struct {
	V, L string
	Sel  bool
}

func renderLanguageSettings(c *SettingsContext) htmltemplate.HTML {
	setting := i18n.Auto
	if c.Prefs != nil {
		setting = i18n.SettingOf(c.Prefs.Extra(i18n.PrefKey))
	}
	var opts []langOpt
	for _, l := range i18n.Languages {
		name := l.NativeName()
		if l.MachineTranslated() {
			name = i18n.T("settings.lang.option_machine", "{lang} (machine translated)", "lang", name)
		}
		opts = append(opts, langOpt{V: string(l), L: name, Sel: setting == string(l)})
	}
	if setting == string(i18n.Pseudo) {
		opts = append(opts, langOpt{V: string(i18n.Pseudo), L: i18n.Pseudo.NativeName(), Sel: true})
	}
	d := map[string]any{"C": c, "Setting": setting, "Langs": opts,
		"AutoName": i18n.Resolve(i18n.Auto, i18n.OSLanguages()).NativeName()}
	var b strings.Builder
	if err := langSettingsT.ExecuteTemplate(&b, "s-language", d); err != nil {
		return ""
	}
	return htmltemplate.HTML(b.String())
}

func languageSettingsAction(c *SettingsContext, f url.Values) string {
	if c.Prefs == nil {
		return ""
	}
	v := f.Get("uilang")
	if v != i18n.Auto && !i18n.Lang(v).Known() {
		return ""
	}
	old := i18n.Current()
	raw, _ := json.Marshal(v)
	if v == i18n.Auto {
		raw = nil
	}
	if err := c.Prefs.SetExtra(i18n.PrefKey, raw); err != nil {
		return i18n.T("settings.lang.save_failed", "The language could not be saved.")
	}
	if i18n.Apply(v) == old {
		return ""
	}
	return i18n.T("settings.lang.restart", "Language changed. Restart Ombrine to show it everywhere.")
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "language", Title: "Language", TitleMsg: i18n.M("settings.section.language", "Language"), Group: SettingsGroupAppearance, Order: 102,
		Keywords: "language langue idioma sprache lingua idioma язык 言語 언어 语言 locale translation interface",
		Render:   renderLanguageSettings, Action: languageSettingsAction})
}
