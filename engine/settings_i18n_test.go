package engine

import (
	"net/url"
	"strings"
	"testing"

	"browser/dom"
	"browser/internal/i18n"
	"browser/profile"
)

// about:settings follows the UI language: group and section titles,
// labels, the search box and Action messages are translated, and the
// search matches the translated and the English titles. (Not parallel:
// the language is process-wide.)
func TestSettingsFrench(t *testing.T) {
	prev := i18n.Current()
	i18n.SetLanguage(i18n.French)
	t.Cleanup(func() { i18n.SetLanguage(prev) })

	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	txt := docText(tp)
	for _, want := range []string{"Confidentialité et sécurité", "Paramètres des sites", "Moteur de recherche",
		"Effacer les données de navigation", "Thème", "Défilement doux", "Cookies et données de sites", "Mode HTTPS uniquement"} {
		if !strings.Contains(txt, want) {
			t.Errorf("French settings page lacks %q", want)
		}
	}
	for _, unwanted := range []string{"Privacy and security", "Search engine used in the address bar"} {
		if strings.Contains(txt, unwanted) {
			t.Errorf("French settings page still shows %q", unwanted)
		}
	}
	var lang, placeholder string
	tp.do(func(d *Doc) {
		if root := d.Document().DocumentElement(); root != nil {
			lang = root.GetAttr("lang")
		}
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("input") && n.GetAttr("id") == "ssearch" {
				placeholder = n.GetAttr("placeholder")
			}
			return true
		})
	})
	if lang != "" && lang != "fr" {
		t.Errorf("lang = %q, want fr", lang)
	}
	if placeholder != "Rechercher dans les paramètres" {
		t.Errorf("search placeholder %q", placeholder)
	}

	// the translated title and the English one both find the section
	for _, q := range []string{"moteur", "engine"} {
		tp.load("about:settings?search=" + q)
		txt := docText(tp)
		if !strings.Contains(txt, "Moteur de recherche") || !strings.Contains(txt, "résultat") {
			t.Errorf("search %q: %q", q, txt)
		}
	}

	c := &SettingsContext{Profile: prof, Prefs: prof.Prefs(), Query: url.Values{}, section: "sites"}
	if msg := sitesAction(c, url.Values{"site": {"not a site"}}); msg != "Saisissez un site http(s) valide, par exemple example.com." {
		t.Errorf("sites action message %q", msg)
	}
	if !isSavedMsg(SettingsSavedMessage()) || SettingsSavedMessage() == "Settings saved." {
		t.Errorf("saved message %q", SettingsSavedMessage())
	}
}
