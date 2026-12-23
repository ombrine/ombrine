// Package printoracle compares our print output (engine.Page.PrintToPDF)
// with Chromium's print-to-PDF (DevTools Page.printToPDF) on small HTML
// cases (testdata/print), at the level of fragmentation: the number of
// pages and the first and last text line of every page, read back from
// both PDFs with our own minimal PDF text extractor (pdfobj.go,
// pdffile.go, pdftext.go).
//
// The reader and the comparison (this file, ours.go) build everywhere;
// the Chromium side and the runner (chrome.go, run.go) are linux-only
// developer tools that launch Chromium and poppler (os/exec), like
// internal/oracle, and are never linked into the browser.
//
// Expectations recorded from Chromium (testdata/print/expect/<case>.json,
// written by `go run ./cmd/printoracle -update`) let `go test
// ./internal/printoracle` check our side without Chromium.
package printoracle

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"browser/engine"
)

// Spec holds a case's print settings (testdata/print/<case>.json, all
// optional).
type Spec struct {
	Title string `json:"title"`
	// Paper: letter (default), legal, a3, a4, a5, or "<w>x<h>in".
	Paper     string `json:"paper"`
	Landscape bool   `json:"landscape"`
	// Margins in inches: top, right, bottom, left (default 0.4 each).
	Margins           *[4]float64 `json:"margins"`
	Background        bool        `json:"background"`
	PreferCSSPageSize bool        `json:"prefer_css_page_size"`
	Scale             float64     `json:"scale"`
	PageRanges        string      `json:"page_ranges"`
	// CSSMargins: the case sets every margin with @page rules, which
	// win over printToPDF's margins in Chromium; our side then uses
	// engine.MarginsDefault (where @page margins win) instead of
	// MarginsCustom (where the settings win).
	CSSMargins bool `json:"css_margins"`
	// Compare: "lines" (default: page count + first/last line of each
	// page) or "pages" (page count only).
	Compare string `json:"compare"`
	// KnownFailure: why our side differs (the case is then XFAIL; a
	// pass is XPASS and should drop the annotation).
	KnownFailure string `json:"known_failure"`
	Notes        string `json:"notes"`
}

// Case is one HTML file with its spec.
type Case struct {
	Name string // file name without .html
	Path string
	Spec Spec
}

// LoadCases reads the cases in dir (sorted by name).
func LoadCases(dir string) ([]*Case, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.html"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []*Case
	for _, f := range files {
		c := &Case{Name: strings.TrimSuffix(filepath.Base(f), ".html"), Path: f}
		if b, err := os.ReadFile(strings.TrimSuffix(f, ".html") + ".json"); err == nil {
			if err := json.Unmarshal(b, &c.Spec); err != nil {
				return nil, fmt.Errorf("%s.json: %v", c.Name, err)
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// PaperInches returns the portrait paper size in inches.
func (s Spec) PaperInches() (w, h float64, err error) {
	switch strings.ToLower(s.Paper) {
	case "", "letter":
		return 8.5, 11, nil
	case "legal":
		return 8.5, 14, nil
	case "a3":
		return 297 / 25.4, 420 / 25.4, nil
	case "a4":
		return 210 / 25.4, 297 / 25.4, nil
	case "a5":
		return 148 / 25.4, 210 / 25.4, nil
	}
	p := strings.TrimSuffix(strings.ToLower(s.Paper), "in")
	a, b, ok := strings.Cut(p, "x")
	if ok {
		w, e1 := strconv.ParseFloat(a, 64)
		h, e2 := strconv.ParseFloat(b, 64)
		if e1 == nil && e2 == nil && w > 0 && h > 0 && w < 200 && h < 200 {
			return w, h, nil
		}
	}
	return 0, 0, fmt.Errorf("bad paper %q", s.Paper)
}

// MarginsInches returns top, right, bottom, left margins.
func (s Spec) MarginsInches() [4]float64 {
	if s.Margins != nil {
		return *s.Margins
	}
	return [4]float64{0.4, 0.4, 0.4, 0.4}
}

// CDPParams returns the Page.printToPDF parameters for the spec.
func (s Spec) CDPParams() (map[string]any, error) {
	w, h, err := s.PaperInches()
	if err != nil {
		return nil, err
	}
	m := s.MarginsInches()
	p := map[string]any{
		"landscape": s.Landscape, "printBackground": s.Background, "displayHeaderFooter": false,
		"paperWidth": w, "paperHeight": h,
		"marginTop": m[0], "marginRight": m[1], "marginBottom": m[2], "marginLeft": m[3],
		"preferCSSPageSize": s.PreferCSSPageSize, "generateTaggedPDF": false,
	}
	if s.Scale > 0 {
		p["scale"] = s.Scale
	}
	if s.PageRanges != "" {
		p["pageRanges"] = s.PageRanges
	}
	return p, nil
}

// EngineSettings returns our engine's print settings for the spec.
func (s Spec) EngineSettings() (engine.PrintSettings, error) {
	w, h, err := s.PaperInches()
	if err != nil {
		return engine.PrintSettings{}, err
	}
	m := s.MarginsInches()
	// Chromium's printToPDF truncates margins to whole points (0.4in =
	// 28.8pt prints as 28pt = 37.33px): match it, or every line width
	// differs by a pixel or two and lines wrap differently.
	px := func(in float64) float64 { return math.Floor(in*72+1e-9) * 96 / 72 }
	ps := engine.PrintSettings{
		PaperWidth: w * 96, PaperHeight: h * 96, Landscape: s.Landscape,
		Margins:   engine.MarginsCustom,
		MarginTop: px(m[0]), MarginRight: px(m[1]), MarginBottom: px(m[2]), MarginLeft: px(m[3]),
		Scale: s.Scale, Background: s.Background, PageRanges: s.PageRanges,
		PreferCSSPageSize: s.PreferCSSPageSize,
	}
	if s.CSSMargins {
		ps.Margins = engine.MarginsDefault
	}
	return ps, nil
}

// PageSummary is what the comparison looks at on one page.
type PageSummary struct {
	W      float64 `json:"w"`
	H      float64 `json:"h"`
	Lines  int     `json:"lines"`
	First  string  `json:"first"`
	Last   string  `json:"last"`
	FirstY float64 `json:"first_y"`
	LastY  float64 `json:"last_y"`
}

// Summary is the fragmentation summary of a PDF.
type Summary struct {
	Pages []PageSummary `json:"pages"`
}

// Summarize extracts the text of a PDF and summarizes each page.
func Summarize(pdf []byte) (Summary, []Page, error) {
	pages, err := ExtractText(pdf)
	if err != nil {
		return Summary{}, nil, err
	}
	var s Summary
	for i := range pages {
		ls := pages[i].Lines()
		ps := PageSummary{W: round1(pages[i].W), H: round1(pages[i].H), Lines: len(ls)}
		if len(ls) > 0 {
			ps.First, ps.FirstY = ls[0].Text, round1(ls[0].Y)
			ps.Last, ps.LastY = ls[len(ls)-1].Text, round1(ls[len(ls)-1].Y)
		}
		s.Pages = append(s.Pages, ps)
	}
	return s, pages, nil
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// Compare lists the differences of got against want (empty: match).
// yTol > 0 also compares the first/last baselines.
func Compare(want, got Summary, mode string, yTol float64) []string {
	var d []string
	if len(want.Pages) != len(got.Pages) {
		d = append(d, fmt.Sprintf("page count: want %d, got %d", len(want.Pages), len(got.Pages)))
	}
	if mode == "pages" {
		return d
	}
	n := min(len(want.Pages), len(got.Pages))
	for i := 0; i < n; i++ {
		w, g := want.Pages[i], got.Pages[i]
		if math.Abs(w.W-g.W) > 1.5 || math.Abs(w.H-g.H) > 1.5 {
			d = append(d, fmt.Sprintf("page %d size: want %.1fx%.1f, got %.1fx%.1f", i+1, w.W, w.H, g.W, g.H))
		}
		if w.First != g.First {
			d = append(d, fmt.Sprintf("page %d first line:\n    want %q\n    got  %q", i+1, w.First, g.First))
		}
		if w.Last != g.Last {
			d = append(d, fmt.Sprintf("page %d last line:\n    want %q\n    got  %q", i+1, w.Last, g.Last))
		}
		if yTol > 0 {
			if math.Abs(w.FirstY-g.FirstY) > yTol {
				d = append(d, fmt.Sprintf("page %d first baseline: want %.1f, got %.1f", i+1, w.FirstY, g.FirstY))
			}
			if math.Abs(w.LastY-g.LastY) > yTol {
				d = append(d, fmt.Sprintf("page %d last baseline: want %.1f, got %.1f", i+1, w.LastY, g.LastY))
			}
		}
	}
	return d
}

// ExpectPath is where a case's recorded Chromium summary lives.
func ExpectPath(dir, name string) string { return filepath.Join(dir, "expect", name+".json") }

// LoadExpect reads a recorded summary.
func LoadExpect(dir, name string) (Summary, error) {
	var s Summary
	b, err := os.ReadFile(ExpectPath(dir, name))
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(b, &s)
	return s, err
}

// SaveExpect writes a recorded summary.
func SaveExpect(dir, name string, s Summary) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, "expect"), 0o755); err != nil {
		return err
	}
	return os.WriteFile(ExpectPath(dir, name), append(b, '\n'), 0o644)
}
