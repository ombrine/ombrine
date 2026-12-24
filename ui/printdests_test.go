package ui

import (
	"bytes"
	"context"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/internal/dnssd"
	"browser/internal/geom"
	"browser/internal/ipp"
	"browser/internal/ipp/ipptest"
	"browser/platform/headless"
)

func TestMergeDestinations(t *testing.T) {
	send := func(context.Context, []byte, PrintJob) error { return nil }
	got := mergeDestinations([][]PrintDestination{
		{{ID: "ipp:a", UUID: "u1", Send: send}, {ID: "ipp:b", Send: send}},
		{{ID: "net:u1", UUID: "u1", Send: send}, {ID: "ipp:b", Send: send}, {ID: "net:c", UUID: "u3", Send: send}, {ID: "", Send: send}},
	})
	var ids []string
	for _, d := range got {
		ids = append(ids, d.ID)
	}
	if strings.Join(ids, ",") != "ipp:a,ipp:b,net:c" {
		t.Fatal(ids)
	}
}

func TestSanitizeDest(t *testing.T) {
	d := sanitizeDest(PrintDestination{Name: "Evil\x1b[31m\u202eprinter", Papers: []PrinterPaper{
		{Name: "A4", W: engine.PaperA4W, H: engine.PaperA4H},
		{Name: "A4", W: 100, H: 100},       // duplicate name
		{Name: "Huge", W: 1e6, H: 1e6},     // absurd size
		{Name: "Wide", W: 500, H: 300},     // landscape: turned portrait
		{Name: "", W: 300, H: 300},         // no name
		{Name: "NaN", W: 0 / zero(), H: 1}, // NaN
	}, DefaultPaper: "Huge", NumberUp: []int{1, 2, 99, 4}, Qualities: []string{"high", "bogus"}, Sources: []string{"tray-1", "a\nb", ""}})
	if strings.ContainsAny(d.Name, "\x1b\u202e") {
		t.Errorf("name %q", d.Name)
	}
	if len(d.Papers) != 2 || d.Papers[1].W != 300 || d.Papers[1].H != 500 || d.DefaultPaper != "" {
		t.Errorf("papers %+v default %q", d.Papers, d.DefaultPaper)
	}
	if fmt.Sprint(d.NumberUp) != "[2 4]" || d.Qualities != nil || fmt.Sprint(d.Sources) != "[tray-1]" {
		t.Errorf("caps %v %v %v", d.NumberUp, d.Qualities, d.Sources)
	}
}

func zero() float64 { return 0 }

func TestIPPPapersAndJobOptions(t *testing.T) {
	ps, def := ippPapers([]string{ipp.MediaA4, "na_letter_8.5x11in", "custom_min_10x10mm", "om_small-photo_100x150mm",
		"na_index-4x6_4x6in", "oe_odd_3.5x5.25in", "iso_a4_210x297mm", "roll_max_36x66.6667in", "junk"}, "na_letter_8.5x11in")
	var names []string
	for _, p := range ps {
		names = append(names, p.Name)
	}
	if strings.Join(names, "|") != "A4|Letter|100 x 150 mm|4 x 6 in|3.5 x 5.25 in" || def != "Letter" {
		t.Fatalf("%q default %q", names, def)
	}
	p := ipp.Printer{Duplex: true, Color: true}
	o := ippJobOptions(p, PrintJob{Title: "T", Copies: 2, TwoSided: true, ShortEdge: true, Color: false, PaperID: "na_index-4x6_4x6in",
		Uncollate: true, NumberUp: 2, Quality: "draft", Source: "tray-2"})
	if o.Media != "na_index-4x6_4x6in" || o.Sides != ipp.SidesShortEdge || o.ColorMode != "monochrome" || !o.Uncollated ||
		o.NumberUp != 2 || o.Quality != "draft" || o.Source != "tray-2" || o.Copies != 2 {
		t.Fatalf("%+v", o)
	}
	o = ippJobOptions(ipp.Printer{}, PrintJob{Settings: engine.PrintSettings{PaperWidth: engine.PaperA4W, PaperHeight: engine.PaperA4H}})
	if o.Media != ipp.MediaA4 || o.Sides != "" || o.ColorMode != "" {
		t.Fatalf("%+v", o)
	}
}

func TestSelectPrintDestPaper(t *testing.T) {
	b := &Browser{}
	pp := &printPreview{opts: printOptions{Paper: "A4"}}
	photo := PrintDestination{ID: "p", Send: func(context.Context, []byte, PrintJob) error { return nil },
		Papers:       []PrinterPaper{{Name: "4 x 6 in", ID: "na_index-4x6_4x6in", W: 384, H: 576}, {Name: "ISO A4", ID: ipp.MediaA4, W: engine.PaperA4W, H: engine.PaperA4H}},
		DefaultPaper: "4 x 6 in", NumberUp: []int{2}, Sources: []string{"main"}}
	only46 := photo
	only46.ID, only46.Papers = "q", photo.Papers[:1]
	pp.dests = []PrintDestination{{ID: printDestPDF}, photo, only46}
	tb := &tab{print: pp}
	b.selectPrintDest(tb, pp, 1)
	if pp.opts.Paper != "ISO A4" || pp.curPaper().id != ipp.MediaA4 {
		t.Fatalf("same size: %q", pp.opts.Paper)
	}
	pp.numberUp, pp.source = 2, "main"
	b.selectPrintDest(tb, pp, 2)
	if pp.opts.Paper != "4 x 6 in" || pp.numberUp != 2 {
		t.Fatalf("default paper: %q nup %d", pp.opts.Paper, pp.numberUp)
	}
	b.selectPrintDest(tb, pp, 0)
	if pp.curPaperIndex() < 0 || pp.numberUp != 0 || pp.source != "" {
		t.Fatalf("back to PDF: %q %d %q", pp.opts.Paper, pp.numberUp, pp.source)
	}
	var job PrintJob
	pp.printJobOptions(&job)
	if job.PaperID != "" {
		t.Fatal(job)
	}
}

func TestNetResourcePath(t *testing.T) {
	for in, want := range map[string]string{"ipp/print": "ipp/print", "/ipp/print": "ipp/print", "": "", "printers/x": "printers/x"} {
		if got, ok := netResourcePath(in, true); !ok || got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"../etc", "a b", "a?b", "a%2e", strings.Repeat("a", 200), "a\x00"} {
		if _, ok := netResourcePath(in, true); ok {
			t.Errorf("%q accepted", in)
		}
	}
	if got, _ := netResourcePath("", false); got != "ipp/print" {
		t.Error(got)
	}
}

// minimalPDF returns a valid one-page PDF of w x h points with a black
// rectangle in the top-left quarter.
func minimalPDF(w, h int) []byte {
	content := fmt.Sprintf("0 0 0 rg 0 %d %d %d re f", h/2, w/2, h/2)
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %d %d] /Contents 4 0 R >>", w, h),
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)
	return b.Bytes()
}

// TestNetPrinters: a DNS-SD discovered IPP Everywhere printer becomes a
// destination with its capabilities; a PWG-only printer gets the job as
// PWG Raster at its resolution, a PDF printer gets the PDF.
func TestNetPrinters(t *testing.T) {
	pwgOnly := &ipptest.Printer{Name: "Raster", UUID: "11111111-2222-4333-8444-555555555555", PWG: true, Color: true, Duplex: true,
		Media: []string{ipp.MediaA4, ipp.MediaLetter}}
	pdfOne := &ipptest.Printer{Name: "Pdf", PDF: true}
	urfOnly := &ipptest.Printer{Name: "Urf"} // neither PDF nor PWG: skipped
	var svcs []dnssd.Service
	for _, p := range []*ipptest.Printer{pwgOnly, pdfOne, urfOnly} {
		srv, uri := ipptest.Start(p)
		t.Cleanup(srv.Close)
		ap := netip.MustParseAddrPort(strings.TrimSuffix(strings.TrimPrefix(uri, "ipp://"), "/ipp/print"))
		svcs = append(svcs, dnssd.Service{Instance: p.Name + " @ lab", Type: "_ipp._tcp", Port: ap.Port(),
			Addrs: []netip.Addr{ap.Addr()}, TXT: map[string]string{"rp": "ipp/print"}})
	}
	oldBrowse := netBrowse
	netBrowse = func(ctx context.Context, typ string, o dnssd.Options) ([]dnssd.Service, error) {
		if typ != "_ipp._tcp" {
			t.Errorf("type %q", typ)
		}
		return svcs, nil
	}
	t.Cleanup(func() { netBrowse = oldBrowse })
	ds, err := netPrinters(context.Background())
	if err != nil || len(ds) != 2 {
		t.Fatalf("%d destinations, %v", len(ds), err)
	}
	r := ds[0]
	if r.ID != "net:11111111-2222-4333-8444-555555555555" || r.Name != "Raster @ lab" || !r.Duplex || !r.Color || !r.Collate ||
		len(r.Papers) != 2 || r.Papers[0].Name != "A4" || len(r.Qualities) != 3 || len(r.Sources) != 3 {
		t.Fatalf("raster destination %+v", r)
	}
	pdf := minimalPDF(595, 842)
	job := PrintJob{Title: "Doc", Copies: 1, TwoSided: true, Color: false, PaperID: ipp.MediaA4}
	if err := r.Send(context.Background(), pdf, job); err != nil {
		t.Fatal(err)
	}
	jobs := pwgOnly.Jobs()
	if len(jobs) != 1 || jobs[0].Format != ipp.FormatPWGRaster {
		t.Fatalf("raster jobs %+v", jobs)
	}
	pages, err := ipptest.DecodePWG(jobs[0].Data)
	if err != nil || len(pages) != 1 {
		t.Fatal(len(pages), err)
	}
	pg := pages[0]
	if pg.DPI != 300 || pg.Width != 2480 || pg.Height != 3509 || pg.BPP != 1 { // 595 x 842 pt
		t.Fatalf("page %dx%d @%d bpp %d", pg.Width, pg.Height, pg.DPI, pg.BPP)
	}
	// top-left quarter black, bottom-right white
	if pg.Pix[100*pg.Width+100] > 10 || pg.Pix[3000*pg.Width+2000] < 245 {
		t.Fatalf("pixels %d %d", pg.Pix[100*pg.Width+100], pg.Pix[3000*pg.Width+2000])
	}
	if jg := jobs[0].Request.Group(ipp.TagJobGroup); jg.String("sides") != ipp.SidesLongEdge || jg.String("media") != ipp.MediaA4 {
		t.Fatal(jobs[0].Request.Dump())
	}
	// landscape pages are turned onto the portrait sheet
	if err := r.Send(context.Background(), minimalPDF(842, 595), PrintJob{Title: "L", Copies: 1}); err != nil {
		t.Fatal(err)
	}
	pages, _ = ipptest.DecodePWG(pwgOnly.Jobs()[1].Data)
	if len(pages) != 1 || pages[0].Width != 2480 || pages[0].Height != 3509 {
		t.Fatalf("landscape page %+v", pages)
	}
	// the black quarter (top-left of the landscape page) is now bottom-left
	if p := pages[0]; p.Pix[3400*p.Width+100] > 10 || p.Pix[100*p.Width+100] < 245 {
		t.Fatalf("rotation: %d %d", p.Pix[3400*p.Width+100], p.Pix[100*p.Width+100])
	}
	if err := ds[1].Send(context.Background(), pdf, PrintJob{Title: "P", Copies: 1}); err != nil {
		t.Fatal(err)
	}
	if j := pdfOne.Jobs(); len(j) != 1 || j[0].Format != "application/pdf" || !bytes.Equal(j[0].Data, pdf) {
		t.Fatalf("pdf jobs %d", len(j))
	}
}

// TestPrintMoreSettings: a printer with optional capabilities shows its
// paper list and, under More settings, pages per sheet, quality and
// paper source; the job carries them.
func TestPrintMoreSettings(t *testing.T) {
	fake := &fakePrint{pages: 3}
	h := startPrintHarness(t, headless.New(1000, 900), fake)
	defer h.quit()
	got := make(chan PrintJob, 1)
	Printers = func(ctx context.Context) ([]PrintDestination, error) {
		return []PrintDestination{{ID: "net:office", Name: "Office MFP", MaxCopies: 99, Duplex: true, Color: true, Collate: true,
			Papers:       []PrinterPaper{{Name: "Letter", ID: "na_letter_8.5x11in", W: engine.PaperLetterW, H: engine.PaperLetterH}, {Name: "A4", ID: ipp.MediaA4, W: engine.PaperA4W, H: engine.PaperA4H}, {Name: "4 x 6 in", ID: "na_index-4x6_4x6in", W: 384, H: 576}},
			DefaultPaper: "Letter", NumberUp: []int{2, 4}, Qualities: []string{"draft", "normal", "high"}, Sources: []string{"auto", "tray-1", "manual"},
			Send: func(ctx context.Context, pdf []byte, job PrintJob) error { got <- job; return nil }}}, nil
	}
	h.key("p", "p", accelMod())
	printWaitFor(t, "printer listed", func() bool {
		var n int
		printOnUI(h.b, func() {
			if p := h.b.cur().print; p != nil {
				n = len(p.dests)
			}
		})
		return n == 2
	})
	h.choose("dest", 1)
	printWaitFor(t, "printer selected", func() bool {
		var ok bool
		printOnUI(h.b, func() { p := h.b.cur().print; ok = p != nil && p.destIdx == 1 })
		return ok
	})
	h.choose("paper", 2) // 4 x 6 in
	printWaitFor(t, "paper selected", func() bool {
		var ok bool
		printOnUI(h.b, func() { p := h.b.cur().print; ok = p != nil && p.opts.Paper == "4 x 6 in" })
		return ok
	})
	h.click(printCenter(h.ctlRect("copies")))
	h.key("End", "", 0)
	h.key("Backspace", "", 0)
	h.key("2", "2", 0)
	r := h.ctlRect("duplex")
	h.click(geom.Pt(r.Min.X+7, r.Min.Y+12))
	printWaitFor(t, "collate shown", func() bool {
		var ok bool
		printOnUI(h.b, func() {
			if p := h.b.cur().print; p != nil {
				l := h.b.printLayout(p)
				ok = l.ctl("collate") != nil && l.ctl("more") != nil && p.twoSided
			}
		})
		return ok
	})
	r = h.ctlRect("collate")
	h.click(geom.Pt(r.Min.X+7, r.Min.Y+12))
	printWaitFor(t, "uncollated", func() bool {
		var ok bool
		printOnUI(h.b, func() { p := h.b.cur().print; ok = p != nil && p.uncollate })
		return ok
	})
	h.click(printCenter(h.ctlRect("more")))
	printWaitFor(t, "more settings", func() bool {
		var ok bool
		printOnUI(h.b, func() {
			if p := h.b.cur().print; p != nil {
				l := h.b.printLayout(p)
				ok = l.ctl("nup") != nil && l.ctl("quality") != nil && l.ctl("source") != nil && l.ctl("flip") != nil
			}
		})
		return ok
	})
	h.choose("flip", 1)
	h.choose("nup", 2)     // 4
	h.choose("quality", 3) // high
	h.choose("source", 2)  // tray-1
	time.Sleep(100 * time.Millisecond)
	printShot(t, h.img(), "print-more-settings.png")
	h.waitShown("settings previewed")
	h.key("Enter", "", 0)
	select {
	case job := <-got:
		if job.PaperID != "na_index-4x6_4x6in" || job.Copies != 2 || !job.Uncollate || !job.TwoSided || !job.ShortEdge ||
			job.NumberUp != 4 || job.Quality != "high" || job.Source != "tray-1" || job.Settings.PaperWidth != 384 {
			t.Errorf("job %+v", job)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("printer got no job")
	}
}
