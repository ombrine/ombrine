//go:build linux

package printoracle

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Options configure Run.
type Options struct {
	Dir    string         // cases (testdata/print)
	Filter *regexp.Regexp // case names; nil = all
	Out    string         // output directory for PDFs/PNGs ("" = none)
	Update bool           // record Chromium summaries as expectations
	Ours   bool           // run our engine (else Chromium only)
	Chrome bool           // run Chromium (else compare ours with the expectations)
	YTol   float64        // baseline tolerance in px (0 = not compared)
	Log    io.Writer
}

// Result is the outcome of one case.
type Result struct {
	Case   *Case
	Status string // PASS FAIL XFAIL XPASS ERROR CHROME (chromium-only run)
	Diffs  []string
	Want   Summary
	Got    Summary
	Err    error
}

// Run runs the cases and returns their results.
func Run(ctx context.Context, o Options) ([]Result, error) {
	cases, err := LoadCases(o.Dir)
	if err != nil {
		return nil, err
	}
	srv, err := NewServer(o.Dir)
	if err != nil {
		return nil, err
	}
	defer srv.Close()
	var ch *Chrome
	if o.Chrome {
		ch, err = LaunchChrome("")
		if err != nil {
			return nil, err
		}
		defer ch.Close()
		fmt.Fprintf(o.Log, "chromium %s\n", ch.Version())
	}
	var out []Result
	for _, c := range cases {
		if o.Filter != nil && !o.Filter.MatchString(c.Name) {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		r := runCase(ctx, o, srv, ch, c)
		out = append(out, r)
		fmt.Fprintf(o.Log, "%-6s %s\n", r.Status, c.Name)
		if r.Err != nil {
			fmt.Fprintf(o.Log, "       error: %v\n", r.Err)
		}
		for _, d := range r.Diffs {
			fmt.Fprintf(o.Log, "       %s\n", d)
		}
	}
	return out, nil
}

func runCase(ctx context.Context, o Options, srv *Server, ch *Chrome, c *Case) (r Result) {
	r.Case = c
	defer func() {
		if p := recover(); p != nil {
			r.Status, r.Err = "ERROR", fmt.Errorf("panic: %v", p)
		}
	}()
	var dir string
	if o.Out != "" {
		dir = filepath.Join(o.Out, c.Name)
		os.MkdirAll(dir, 0o755)
	}
	if ch != nil {
		pdf, err := ch.PrintPDF(ctx, srv, c)
		if err != nil {
			r.Status, r.Err = "ERROR", fmt.Errorf("chromium: %v", err)
			return
		}
		if dir != "" {
			os.WriteFile(filepath.Join(dir, "chromium.pdf"), pdf, 0o644)
		}
		r.Want, _, err = Summarize(pdf)
		if err != nil {
			r.Status, r.Err = "ERROR", fmt.Errorf("reading chromium pdf: %v", err)
			return
		}
		if o.Update {
			if err := SaveExpect(o.Dir, c.Name, r.Want); err != nil {
				r.Status, r.Err = "ERROR", err
				return
			}
		}
	} else {
		var err error
		r.Want, err = LoadExpect(o.Dir, c.Name)
		if err != nil {
			r.Status, r.Err = "ERROR", fmt.Errorf("no expectation: %v", err)
			return
		}
	}
	if !o.Ours {
		r.Status = "CHROME"
		return
	}
	pdf, err := RunOurs(ctx, srv, c)
	if err != nil {
		r.Status, r.Err = "ERROR", fmt.Errorf("ours: %v", err)
		return
	}
	if dir != "" {
		os.WriteFile(filepath.Join(dir, "ours.pdf"), pdf, 0o644)
	}
	r.Got, _, err = Summarize(pdf)
	if err != nil {
		r.Status, r.Err = "ERROR", fmt.Errorf("reading our pdf: %v", err)
		return
	}
	r.Diffs = Compare(r.Want, r.Got, c.Spec.Compare, o.YTol)
	switch {
	case len(r.Diffs) == 0 && c.Spec.KnownFailure != "":
		r.Status = "XPASS"
	case len(r.Diffs) == 0:
		r.Status = "PASS"
	case c.Spec.KnownFailure != "":
		r.Status = "XFAIL"
	default:
		r.Status = "FAIL"
	}
	if dir != "" && r.Status != "PASS" {
		Rasterize(filepath.Join(dir, "chromium.pdf"), filepath.Join(dir, "chromium"))
		Rasterize(filepath.Join(dir, "ours.pdf"), filepath.Join(dir, "ours"))
	}
	return
}

// Rasterize renders a PDF to PNGs (prefix-N.png) with poppler's pdftoppm
// at 48 dpi, if installed.
func Rasterize(pdf, prefix string) error {
	if _, err := os.Stat(pdf); err != nil {
		return err
	}
	exe, err := exec.LookPath("pdftoppm")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, exe, "-r", "48", "-png", pdf, prefix).Run()
}

// Table formats results as a fixed-width table.
func Table(rs []Result) string {
	var b strings.Builder
	counts := map[string]int{}
	fmt.Fprintf(&b, "%-34s %-6s %6s %6s  %s\n", "case", "status", "chrome", "ours", "first difference")
	for _, r := range rs {
		counts[r.Status]++
		d := ""
		if r.Err != nil {
			d = r.Err.Error()
		} else if len(r.Diffs) > 0 {
			d = strings.ReplaceAll(r.Diffs[0], "\n", " ")
		}
		if len(d) > 110 {
			d = d[:110] + "..."
		}
		fmt.Fprintf(&b, "%-34s %-6s %6d %6d  %s\n", r.Case.Name, r.Status, len(r.Want.Pages), len(r.Got.Pages), d)
	}
	fmt.Fprintf(&b, "\n")
	for _, k := range []string{"PASS", "FAIL", "XFAIL", "XPASS", "ERROR", "CHROME"} {
		if counts[k] > 0 {
			fmt.Fprintf(&b, "%s %d  ", k, counts[k])
		}
	}
	b.WriteString("\n")
	return b.String()
}

// ---- reader validation against poppler ----

type popplerDoc struct {
	Pages []struct {
		Width  float64 `xml:"width,attr"`
		Height float64 `xml:"height,attr"`
		Words  []struct {
			XMin float64 `xml:"xMin,attr"`
			YMin float64 `xml:"yMin,attr"`
			XMax float64 `xml:"xMax,attr"`
			YMax float64 `xml:"yMax,attr"`
			Text string  `xml:",chardata"`
		} `xml:"word"`
	} `xml:"body>doc>page"`
}

// Validate compares our reader's words with poppler's `pdftotext -bbox`
// on a PDF: per page, every poppler word must exist in ours with the
// same text, its left edge within 1.5px and our baseline inside its box.
// It returns a report and the fraction of poppler words matched.
func Validate(pdfPath string) (string, float64, error) {
	data, err := os.ReadFile(pdfPath)
	if err != nil {
		return "", 0, err
	}
	pages, err := ExtractText(data)
	if err != nil {
		return "", 0, err
	}
	exe, err := exec.LookPath("pdftotext")
	if err != nil {
		return "", 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	xmlOut, err := exec.CommandContext(ctx, exe, "-bbox", pdfPath, "-").Output()
	if err != nil {
		return "", 0, err
	}
	// pdftotext emits XHTML with a doctype; strip entities the xml
	// package does not know
	xmlOut = bytes.ReplaceAll(xmlOut, []byte("&nbsp;"), []byte(" "))
	dec := xml.NewDecoder(bytes.NewReader(xmlOut))
	dec.Strict = false
	dec.Entity = xml.HTMLEntity
	var pd popplerDoc
	if err := dec.Decode(&pd); err != nil {
		return "", 0, fmt.Errorf("pdftotext output: %v", err)
	}
	var b strings.Builder
	total, matched := 0, 0
	if len(pd.Pages) != len(pages) {
		fmt.Fprintf(&b, "page count: poppler %d, ours %d\n", len(pd.Pages), len(pages))
	}
	for i := 0; i < min(len(pd.Pages), len(pages)); i++ {
		pp := pd.Pages[i]
		ws := pages[i].Words()
		used := make([]bool, len(ws))
		if math.Abs(pp.Width*ptToPx-pages[i].W) > 1 || math.Abs(pp.Height*ptToPx-pages[i].H) > 1 {
			fmt.Fprintf(&b, "page %d size: poppler %.1fx%.1f px, ours %.1fx%.1f\n", i+1, pp.Width*ptToPx, pp.Height*ptToPx, pages[i].W, pages[i].H)
		}
		miss := 0
		for _, pw := range pp.Words {
			t := normalize(pw.Text)
			if t == "" {
				continue
			}
			total++
			x0 := pw.XMin * ptToPx
			y0, y1 := pw.YMin*ptToPx, pw.YMax*ptToPx
			found := false
			for k, w := range ws {
				if used[k] || w.Text != t {
					continue
				}
				if math.Abs(w.X0-x0) <= 1.5 && w.Y >= y0-1 && w.Y <= y1+1 {
					used[k], found = true, true
					break
				}
			}
			if found {
				matched++
			} else if miss++; miss <= 5 {
				fmt.Fprintf(&b, "page %d: poppler word %q at (%.1f,%.1f-%.1f) not matched\n", i+1, t, x0, y0, y1)
			}
		}
	}
	frac := 1.0
	if total > 0 {
		frac = float64(matched) / float64(total)
	}
	fmt.Fprintf(&b, "%s: %d/%d poppler words matched (%.1f%%), %d pages\n", filepath.Base(pdfPath), matched, total, 100*frac, len(pages))
	return b.String(), frac, nil
}

// PDFInfoPages returns poppler's page count (pdfinfo), -1 if unavailable.
func PDFInfoPages(pdfPath string) int {
	exe, err := exec.LookPath("pdfinfo")
	if err != nil {
		return -1
	}
	out, err := exec.Command(exe, pdfPath).Output()
	if err != nil {
		return -1
	}
	m := regexp.MustCompile(`(?m)^Pages:\s+(\d+)`).FindSubmatch(out)
	if m == nil {
		return -1
	}
	n, _ := strconv.Atoi(string(m[1]))
	return n
}
