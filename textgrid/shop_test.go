package textgrid_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"browser/layout"
	"browser/textgrid"
)

// TestShopPatterns checks testdata/shop.html (patterns of a shop's
// result and product pages, also a golden page) for what a reader of the
// text must get: prices in one piece, nothing a clip hides, short cards
// when pictures are not shown.
func TestShopPatterns(t *testing.T) {
	old := layout.ScrollbarSize
	layout.ScrollbarSize = 0
	defer func() { layout.ScrollbarSize = old }()
	srv := httptest.NewServer(http.FileServer(http.Dir("testdata")))
	defer srv.Close()
	g := render(t, srv.URL+"/shop.html", 60)
	dump := g.Dump(textgrid.DumpOptions{})
	text := g.Dump(textgrid.DumpOptions{NoNumbers: true})
	row := func(s string) int {
		for r := 0; r < g.Rows; r++ {
			if strings.Contains(g.RowText(r), s) {
				return r
			}
		}
		t.Errorf("no row with %q:\n%s", s, text)
		return -1
	}
	for _, want := range []string{"8,74 €", "58,27 € / l", "-33 % 7,90 €", "Sans texte : 12,49€", "[4,3 sur", "Fin",
		"Prix : 29,99 €", "Angebot: 49,90 €", "Price: $19.95", "Environ 1023 atomes"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q:\n%s", want, text)
		}
	}
	for _, bad := range []string{"874", "€58,27", "790", "1249", "[link]", "Bébé", "Prévoyez", "Troisième", "aspect positif", "╭", "10,23", "2999", "4990"} {
		if strings.Contains(dump, bad) {
			t.Errorf("%q shown:\n%s", bad, dump)
		}
	}
	// prices on one line: nothing of them in the line above
	if r := row("7,90 €"); r > 0 && strings.Contains(g.RowText(r-1), "90") {
		t.Errorf("price fraction raised into the line above:\n%s", text)
	}
	// the picture's alt text takes one row of the card, not a square
	if img, title := row("[Publicité sponsorisée"), row("Dentifrice Menthe"); img < 0 || title-img > 2 {
		t.Errorf("picture row %d, title row %d:\n%s", img, title, text)
	}
	// the tick icon does not squeeze the text beside it
	if r := row("Réduit les"); r >= 0 && !strings.Contains(g.RowText(r), "Réduit les saignements") {
		t.Errorf("text beside an icon squeezed:\n%s", text)
	}
}

func TestDecimalSeparator(t *testing.T) {
	for lang, want := range map[string]rune{"fr": ',', "fr-FR": ',', "de_DE": ',', "de-CH": '.', "es": ',', "it": ',',
		"en": '.', "en-GB": '.', "ja": '.', "": '.', "PT-br": ','} {
		if got := textgrid.DecimalSeparator(lang); got != want {
			t.Errorf("%q: %q, want %q", lang, got, want)
		}
	}
}
