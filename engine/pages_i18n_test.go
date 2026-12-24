package engine

import (
	"errors"
	"net"
	"strings"
	"testing"

	"browser/internal/i18n"
	"browser/profile"
)

// setTestLanguage switches the UI language for one test (not parallel:
// the language is process-wide).
func setTestLanguage(t *testing.T, l i18n.Lang) {
	old := i18n.Current()
	i18n.SetLanguage(l)
	t.Cleanup(func() { i18n.SetLanguage(old) })
}

// TestPagesI18nNetError renders a network error page in French and
// Spanish.
func TestPagesI18nNetError(t *testing.T) {
	dnsErr := &net.DNSError{Err: "no such host", Name: "nope.example", IsNotFound: true}
	for _, c := range []struct {
		lang  i18n.Lang
		wants []string
	}{
		{i18n.French, []string{`<html lang="fr">`, "Serveur introuvable", "Vérifiez que l’adresse"}},
		{i18n.Spanish, []string{`<html lang="es">`, "No se ha encontrado el servidor", "Comprueba que la dirección"}},
		{i18n.English, []string{`<html lang="en">`, "Server not found", "Check the address"}},
	} {
		setTestLanguage(t, c.lang)
		h := errorPageHTML("https://nope.example/", dnsErr)
		for _, w := range c.wants {
			if !strings.Contains(h, w) {
				t.Errorf("%s: error page lacks %q:\n%s", c.lang, w, h)
			}
		}
	}
	setTestLanguage(t, i18n.French)
	if h := errorPageHTML("https://x.example/", ErrOutOfMemory); !strings.Contains(h, "trop de mémoire") {
		t.Errorf("memory page not translated:\n%s", h)
	}
	if h := errorPageHTML("https://x.example/", errors.New("boom")); !strings.Contains(h, "Impossible de charger la page") {
		t.Errorf("generic error page not translated:\n%s", h)
	}
}

// TestPagesI18nHistory loads about:history in French and Spanish.
func TestPagesI18nHistory(t *testing.T) {
	prof := profile.OpenInMemory()
	historyFixture(prof.History())
	tp := newTestPage(t, false, withProfile(prof))
	for _, c := range []struct {
		lang  i18n.Lang
		wants []string
	}{
		{i18n.French, []string{"Historique", "Aujourd’hui – ", "Hier – ", "Supprimer cette journée", "Plus de ce site", "Marque-pages"}},
		{i18n.Spanish, []string{"Historial", "Hoy – ", "Ayer – ", "Eliminar este día", "Más de este sitio", "Marcadores"}},
	} {
		setTestLanguage(t, c.lang)
		tp.load("about:history")
		txt := docText(tp)
		for _, w := range c.wants {
			if !strings.Contains(txt, w) {
				t.Errorf("%s: about:history lacks %q: %q", c.lang, w, txt)
			}
		}
		lang, title := "", ""
		tp.do(func(d *Doc) {
			lang, _ = d.Document().DocumentElement().GetAttribute("lang")
			title = d.Document().Title()
		})
		if lang != string(c.lang) {
			t.Errorf("%s: lang attribute %q", c.lang, lang)
		}
		if title != c.wants[0] {
			t.Errorf("%s: title %q", c.lang, title)
		}
	}
}
