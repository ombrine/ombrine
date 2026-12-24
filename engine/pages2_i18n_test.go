package engine

import (
	"math"
	"strings"
	"testing"

	"browser/internal/i18n"
)

// TestPages2I18nPDFViewer: the PDF viewer's chrome is in the UI language
// and its zoom box text parses back.
func TestPages2I18nPDFViewer(t *testing.T) {
	setTestLanguage(t, i18n.French)
	s := pdfServer(t, testPDF(3))
	tp := newTestPage(t, false)
	tp.load(s.URL + "/doc.pdf")
	tp.do(func(d *Doc) {
		ds := d.ds
		if ds.pdf == nil || ds.pdf.doc == nil {
			t.Fatalf("no PDF viewer")
		}
		if got := ds.doc.DocumentElement().GetAttr("lang"); got != "fr" {
			t.Errorf("lang %q", got)
		}
		if got := ds.doc.GetElementByID("pdfv-count").GetAttr("data-t"); got != "sur 3" {
			t.Errorf("page count %q", got)
		}
		if got := ds.doc.GetElementByID("pdfv-page").GetAttr("aria-label"); got != "Numéro de page" {
			t.Errorf("page box label %q", got)
		}
		z := ds.pdf.zoomBox.Value()
		if !strings.HasSuffix(z, "\u202f%") {
			t.Errorf("zoom box %q is not a French percentage", z)
		}
		if f, ok := parsePDFZoom(z); !ok || f != math.Round(ds.pdf.zoom*100) {
			t.Errorf("zoom box %q parses as %v %v", z, f, ok)
		}
	})
}

func TestPages2ParsePDFZoom(t *testing.T) {
	for in, want := range map[string]float64{
		"125%": 125, "125 %": 125, "125\u202f%": 125, "125\u00a0%": 125, " 80 ": 80,
		"12,5": 12.5, "12.5%": 12.5, "１２５％": 125,
		"": 0, "%": 0, "0": 0, "-5": 0, "abc": 0, "1e9": 0, "NaN": 0, "Inf": 0,
	} {
		got, ok := parsePDFZoom(in)
		if ok != (want > 0) || got != want && ok {
			t.Errorf("parsePDFZoom(%q) = %v, %v; want %v", in, got, ok, want)
		}
	}
}

// TestPages2I18nSearch renders the about:search page in French and
// Spanish.
func TestPages2I18nSearch(t *testing.T) {
	setTestLanguage(t, i18n.French)
	h := searchPageHTML("chats", nil, "", "")
	for _, w := range []string{`<html lang="fr">`, "Aucun résultat pour <b>chats</b>.", `value="Rechercher"`, "Ouvrir sur duckduckgo.com"} {
		if !strings.Contains(h, w) {
			t.Errorf("fr search page lacks %q:\n%s", w, h)
		}
	}
	setTestLanguage(t, i18n.Spanish)
	h = searchPageHTML("gatos", nil, "", "boom")
	for _, w := range []string{`<html lang="es">`, "Error en la búsqueda: boom", "gatos - Búsqueda"} {
		if !strings.Contains(h, w) {
			t.Errorf("es search page lacks %q:\n%s", w, h)
		}
	}
}

// TestPages2I18nCredits loads about:credits in Spanish: the chrome is
// translated, the notices stay as they are.
func TestPages2I18nCredits(t *testing.T) {
	setTestLanguage(t, i18n.Spanish)
	tp := newTestPage(t, false)
	tp.load("about:credits")
	txt := docText(tp)
	for _, w := range []string{"Créditos de código abierto", "Contenido", "Acerca de esta versión", "Apache License"} {
		if !strings.Contains(txt, w) {
			t.Errorf("es about:credits lacks %q", w)
		}
	}
}
