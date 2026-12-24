package textgrid_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"browser/layout"
	"browser/textgrid"
)

// elGrid renders testdata/name at 60 columns.
func elGrid(t *testing.T, name string) *textgrid.Grid {
	t.Helper()
	old := layout.ScrollbarSize
	layout.ScrollbarSize = 0
	t.Cleanup(func() { layout.ScrollbarSize = old })
	srv := httptest.NewServer(http.FileServer(http.Dir("testdata")))
	t.Cleanup(srv.Close)
	return render(t, srv.URL+"/"+name, 60)
}

func elemsDesc(g *textgrid.Grid) string {
	var b strings.Builder
	for i, e := range g.Elems {
		fmt.Fprintf(&b, "%d kind=%d text=%q label=%q url=%q rects=%v\n", i, e.Kind, e.Text, e.Label, e.URL, e.Rects)
	}
	return b.String()
}

// find returns the first element whose text or label is s.
func find(g *textgrid.Grid, s string) *textgrid.Elem {
	for i := range g.Elems {
		if e := &g.Elems[i]; e.Text == s || e.Label == s {
			return e
		}
	}
	return nil
}

func TestElemsShadow(t *testing.T) {
	g := elGrid(t, "el-shadow.html")
	for _, s := range []string{"Accept all", "Close dialog", "Policy", "Statistics", "Slotted link"} {
		if e := find(g, s); e == nil || len(e.Rects) == 0 {
			t.Errorf("no visible element %q in the shadow tree:\n%s", s, elemsDesc(g))
		}
	}
	if e := find(g, "Statistics"); e != nil && e.Kind != textgrid.ElemCheckbox {
		t.Errorf("label-for in a shadow tree: %+v", e)
	}
}

func TestElemsOverlay(t *testing.T) {
	g := elGrid(t, "el-overlay.html")
	for _, s := range []string{"Add to basket", "Buy now"} {
		if e := find(g, s); e == nil || e.Kind != textgrid.ElemButton || len(e.Rects) == 0 {
			t.Errorf("transparent submit %q over its label not listed:\n%s", s, elemsDesc(g))
		}
	}
	if e := find(g, "24 languages"); e == nil || e.Kind != textgrid.ElemCheckbox || len(e.Rects) == 0 {
		t.Errorf("menu toggle (transparent checkbox) not reachable through its label:\n%s", elemsDesc(g))
	}
	sel := false
	for _, e := range g.Elems {
		if e.Kind == textgrid.ElemSelect && len(e.Rects) > 0 && len(e.Options) == 2 {
			sel = true
		}
		if strings.Contains(e.Text+e.Label+e.URL, "Closed") || strings.Contains(e.Text+e.Label, "Decoy") {
			t.Errorf("hidden control resurrected: %+v", e)
		}
	}
	if !sel {
		t.Errorf("transparent select over its styled value not listed:\n%s", elemsDesc(g))
	}
	if d := g.Dump(textgrid.DumpOptions{}); strings.Contains(d, "Closed") || strings.Contains(d, "Decoy") {
		t.Errorf("hidden content shown:\n%s", d)
	}
}

func TestElemsOcclusion(t *testing.T) {
	g := elGrid(t, "el-occlusion.html")
	for _, e := range g.Elems {
		if strings.Contains(e.URL, "under") && len(e.Rects) > 0 {
			t.Errorf("link under the dialog keeps cells: %+v", e)
		}
	}
	if e := find(g, "after link"); e == nil || len(e.Rects) == 0 {
		t.Errorf("visible link lost:\n%s", elemsDesc(g))
	}
	d := g.Dump(textgrid.DumpOptions{})
	for _, bad := range []string{"Hidden picture", "Team photoBeside", "[3]", "[4]", "[5]"} {
		if strings.Contains(d, bad) {
			t.Errorf("%q in the dump:\n%s", bad, d)
		}
	}
	if strings.Count(d, "Team photo") != 1 {
		t.Errorf("image alt text not shown exactly once:\n%s", d)
	}
	if !strings.Contains(d, "Read the latest news[1]") {
		t.Errorf("stretched link took the card link's marker:\n%s", d)
	}
}

func TestElemsIcons(t *testing.T) {
	g := elGrid(t, "el-icons.html")
	for _, s := range []string{"Search the site", "My account", "Open menu", "shopping cart"} {
		e := find(g, s)
		if e == nil {
			t.Errorf("no element labelled %q:\n%s", s, elemsDesc(g))
			continue
		}
		if e.Text != "" {
			t.Errorf("%q: icon glyph or ligature taken for text %q", s, e.Text)
		}
	}
	d := g.Dump(textgrid.DumpOptions{})
	for _, bad := range []string{"gift_card", "shopping_cart", "menu "} {
		if strings.Contains(d, bad) {
			t.Errorf("ligature %q shown:\n%s", bad, d)
		}
	}
	for _, want := range []string{"[Open menu]", "[My account]", "[shopping cart]"} {
		if !strings.Contains(d, want) {
			t.Errorf("missing %q:\n%s", want, d)
		}
	}
}

func TestElemsButtons(t *testing.T) {
	g := elGrid(t, "el-buttons.html")
	d := g.Dump(textgrid.DumpOptions{})
	for _, want := range []string{"[Open the main menu]", "€25 ]", "€50 ]", "[Compute]", "[Back to the home page", "[    Explore    ]",
		"[Search the site_", "[Search]", "( ) Undergraduate"} {
		if !strings.Contains(d, want) {
			t.Errorf("missing %q:\n%s", want, d)
		}
	}
	for _, bad := range []string{"[[", "[ €2]", "Explore]\n"} {
		if strings.Contains(d, bad) {
			t.Errorf("%q in the dump:\n%s", bad, d)
		}
	}
	for _, s := range []string{"Explore", "Reject all except the strictly necessary ones", "€25", "Compute", "Back to the home page"} {
		if e := find(g, s); e == nil || e.Kind != textgrid.ElemButton {
			t.Errorf("no button with text %q:\n%s", s, elemsDesc(g))
		}
	}
	if e := find(g, "Search"); e == nil || e.Kind != textgrid.ElemButton || e.Text != "" {
		t.Errorf("search button over the field: %+v", e)
	}
	n := 0
	for _, e := range g.Elems {
		if e.Kind == textgrid.ElemRadio {
			n++
			if e.Label != "Undergraduate" && e.Label != "Graduate" {
				t.Errorf("radio labelled %q, want its <label for>", e.Label)
			}
		}
	}
	if n != 2 {
		t.Errorf("%d radios", n)
	}
	// the CJK label fits by cells, not runes
	if !strings.Contains(d, "[「新着」のメニューを開く]") {
		t.Errorf("CJK label cut:\n%s", d)
	}
}

func TestElemsMarkers(t *testing.T) {
	g := elGrid(t, "el-markers.html")
	d := g.Dump(textgrid.DumpOptions{})
	for _, want := range []string{"videos[1] below", "terms of use[2]", "first[3] and"} {
		if !strings.Contains(d, want) {
			t.Errorf("missing %q:\n%s", want, d)
		}
	}
}

func TestFitLabel(t *testing.T) {
	for _, c := range []struct {
		in   string
		room int
		want string
	}{
		{"Ouvrir le menu principal", 7, "Ouvrir…"},
		{"Ouvrir le menu principal", 12, "Ouvrir le…"},
		{"Natural Language", 15, "Natural Langua…"},
		{"「新着」のメニュー", 4, "新…"},
		{"Search", 1, "S"},
		{"Search", 6, "Search"},
		{"", 5, ""},
	} {
		if got := textgrid.FitLabel(c.in, c.room); got != c.want {
			t.Errorf("FitLabel(%q, %d) = %q, want %q", c.in, c.room, got, c.want)
		}
	}
}

func TestElemsSVGLink(t *testing.T) {
	g := elGrid(t, "el-svglink.html")
	for _, s := range []string{"North office", "South office"} {
		if e := find(g, s); e == nil || e.Kind != textgrid.ElemLink || len(e.Rects) == 0 {
			t.Errorf("SVG link %q without cells:\n%s", s, elemsDesc(g))
		}
	}
}

func TestElemsSplitPrice(t *testing.T) {
	g := elGrid(t, "en-splitprice.html")
	d := g.Dump(textgrid.DumpOptions{NoNumbers: true})
	for _, want := range []string{"$19.40", "$1,299.99", "12 34 items"} {
		if !strings.Contains(d, want) {
			t.Errorf("missing %q:\n%s", want, d)
		}
	}
}
