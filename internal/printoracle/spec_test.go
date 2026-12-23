package printoracle

import (
	"math"
	"os"
	"testing"

	"browser/engine"
)

// TestChromiumFixture reads a checked-in Chromium print-to-PDF output and
// checks it against the summary recorded for its case.
func TestChromiumFixture(t *testing.T) {
	const dir = "../../testdata/print"
	b, err := os.ReadFile(dir + "/pdf/chromium-flow-paragraphs.pdf")
	if err != nil {
		t.Fatal(err)
	}
	got, pages, err := Summarize(b)
	if err != nil {
		t.Fatal(err)
	}
	want, err := LoadExpect(dir, "flow-paragraphs")
	if err != nil {
		t.Fatal(err)
	}
	if d := Compare(want, got, "", 0.05); len(d) > 0 {
		t.Errorf("differences: %v", d)
	}
	if len(pages) == 0 || len(pages[0].Words()) < 100 {
		t.Errorf("too few words")
	}
}

func TestSpecSettings(t *testing.T) {
	s := Spec{Paper: "a5", Landscape: true, Margins: &[4]float64{1, 0.5, 0.25, 0}, Scale: 0.5}
	es, err := s.EngineSettings()
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(es.PaperWidth-148/25.4*96) > 1e-9 || es.Margins != engine.MarginsCustom || es.MarginTop != 96 || es.MarginRight != 48 || math.Abs(es.MarginBottom-18*96/72.0) > 1e-9 || !es.Landscape || es.Scale != 0.5 {
		t.Errorf("engine settings %+v", es)
	}
	p, err := s.CDPParams()
	if err != nil || p["marginBottom"] != 0.25 || p["landscape"] != true {
		t.Errorf("cdp params %v %v", p, err)
	}
	if w, h, err := (Spec{Paper: "5x7in"}).PaperInches(); err != nil || w != 5 || h != 7 {
		t.Errorf("custom paper %v %v %v", w, h, err)
	}
	if _, _, err := (Spec{Paper: "huge"}).PaperInches(); err == nil {
		t.Errorf("bad paper accepted")
	}
}

func TestCompare(t *testing.T) {
	a := Summary{Pages: []PageSummary{{W: 816, H: 1056, First: "a", Last: "b"}, {W: 816, H: 1056, First: "c", Last: "d"}}}
	b := Summary{Pages: []PageSummary{{W: 816, H: 1056, First: "a", Last: "x"}}}
	d := Compare(a, b, "", 0)
	if len(d) != 2 {
		t.Errorf("diffs %q", d)
	}
	if d := Compare(a, a, "", 1); len(d) != 0 {
		t.Errorf("self diffs %q", d)
	}
	if d := Compare(a, b, "pages", 0); len(d) != 1 {
		t.Errorf("pages mode %q", d)
	}
}
