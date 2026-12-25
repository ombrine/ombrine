package engine

// Printing: paged layout of the top-level document with the print media
// type, rendered to PDF (gfx/pdf) or to page images (print preview).
//
// The UI drives a print session: BeginPrint when the print dialog opens
// (fires beforeprint), any number of PrintPreview / PrintToPDF calls while
// the user changes settings, then EndPrint when it closes (fires
// afterprint). PrintToPDF and PrintPreview outside a session run a
// session of their own. window.print() asks the UI to open the dialog
// through Config.OnPrint (it does not block the script).

import (
	"context"
	"errors"
	"image"
	"time"
)

// Paper sizes in CSS px (96 per inch).
const (
	PaperLetterW = 8.5 * 96
	PaperLetterH = 11 * 96
	PaperA4W     = 210 / 25.4 * 96
	PaperA4H     = 297 / 25.4 * 96
	PaperLegalW  = 8.5 * 96
	PaperLegalH  = 14 * 96
	PaperA3W     = 297 / 25.4 * 96
	PaperA3H     = 420 / 25.4 * 96
	PaperA5W     = 148 / 25.4 * 96
	PaperA5H     = 210 / 25.4 * 96
)

// MarginsType selects the page margins, as in Chromium's print dialog.
type MarginsType int

const (
	MarginsDefault MarginsType = iota // 0.4in (1cm) on every side; @page margins win
	MarginsNone                       // no margins (headers/footers off)
	MarginsMinimum                    // printer minimum (we use 0.25in)
	MarginsCustom                     // Margin* fields
)

// PrintSettings are the user's print options. Lengths are CSS px.
type PrintSettings struct {
	// Paper size (portrait). Zero means Letter (Chromium's default
	// for printToPDF); the UI picks from the locale.
	PaperWidth, PaperHeight float64
	Landscape               bool

	Margins                                          MarginsType
	MarginTop, MarginRight, MarginBottom, MarginLeft float64 // MarginsCustom

	// Scale of the content (1 = 100%, clamped to [0.1, 2]). 0 means 1.
	Scale float64
	// Background prints background colors and images (Chromium's
	// "Background graphics"). Elements with print-color-adjust: exact
	// keep theirs anyway.
	Background bool
	// HeaderFooter draws the date and title at the top and the URL and
	// page number at the bottom of every page, in the margins (as in
	// Chromium). Ignored when the margins are too small.
	HeaderFooter bool
	// PageRanges selects pages, 1-based ("1-3, 5, 8-"); empty = all.
	PageRanges string
	// PreferCSSPageSize lets an @page size override the paper size.
	PreferCSSPageSize bool
	// PreviewJob, when non-zero, is the PrintInfo.PreviewJob of the
	// preview the user saw: PrintToPDF then prints that laid-out job
	// rather than the document as it is now (as Chromium prints its
	// preview), and fails with ErrPrintPreviewStale if it is not the
	// session's last preview or the other settings differ.
	PreviewJob uint64
}

// PrintInfo describes a rendered print job.
type PrintInfo struct {
	Pages      int     // pages in the document before PageRanges
	Selected   []int   // 0-based indices of the pages printed (PageRanges)
	PageWidth  float64 // first page size, CSS px (after orientation, @page size)
	PageHeight float64
	Title, URL string
	// PreviewJob identifies the laid-out job of a PrintPreview inside a
	// print session (0 outside one); see PrintSettings.PreviewJob.
	PreviewJob uint64
	// Truncated: PrintPreview returned fewer pages than asked because
	// of its bitmap budget.
	Truncated bool
}

// ErrNoDocument is returned when there is nothing to print.
var ErrNoDocument = errors.New("engine: no document to print")

// BeginPrint starts a print session: fires beforeprint on the top-level
// document (so pages can adjust themselves) and keeps the session open
// until EndPrint. Nested calls are counted.
func (p *Page) BeginPrint() {
	p.post("rendering", func() { p.beginPrintSession() })
}

// EndPrint ends the print session started by BeginPrint: fires
// afterprint.
func (p *Page) EndPrint() {
	p.post("rendering", func() { p.endPrintSession() })
}

// PrintToPDF lays out the document for print with s and returns the PDF.
func (p *Page) PrintToPDF(ctx context.Context, s PrintSettings) ([]byte, PrintInfo, error) {
	var (
		out  []byte
		info PrintInfo
		err  = ErrNoDocument
	)
	if s.PreviewJob != 0 {
		// print the previewed job: no new layout, no waiting
		if !p.do(ctx, "rendering", func(d *Doc) { out, info, err = p.printPreviewedPDF(ctx, d.ds, s) }) {
			return nil, info, context.Canceled
		}
		return out, info, err
	}
	p.prepareForPrint(ctx)
	if !p.do(ctx, "rendering", func(d *Doc) {
		if p.printDoc != nil && d.ds != p.printDoc {
			err = ErrPrintDocumentChanged
			return
		}
		out, info, err = p.printPDF(ctx, d.ds, s)
	}) {
		return nil, info, context.Canceled
	}
	return out, info, err
}

// PrintPreview lays out the document for print with s and returns the
// selected pages as images, scale device pixels per CSS px (thumbnails:
// e.g. 0.25), at most maxPages of them (0: all).
func (p *Page) PrintPreview(ctx context.Context, s PrintSettings, scale float64, maxPages int) ([]*image.RGBA, PrintInfo, error) {
	var (
		out  []*image.RGBA
		info PrintInfo
		err  = ErrNoDocument
	)
	p.prepareForPrint(ctx)
	if !p.do(ctx, "rendering", func(d *Doc) {
		if p.printDoc != nil && d.ds != p.printDoc {
			err = ErrPrintDocumentChanged
			return
		}
		out, info, err = p.printImages(ctx, d.ds, s, scale, maxPages)
	}) {
		return nil, info, context.Canceled
	}
	return out, info, err
}

// prepareForPrint starts loading the deferred lazy images (as Chromium
// does before printing: every page shows them) and waits a bounded time
// for the images of the document's <img> elements still loading (lazy
// ones started here or by BeginPrint, or any other), not for the whole
// page to go idle.
func (p *Page) prepareForPrint(ctx context.Context) {
	p.do(ctx, "rendering", func(d *Doc) {
		if d.ds != nil {
			d.ds.startAllLazyImages()
		}
	})
	deadline := time.Now().Add(lazyPrintWait)
	for time.Now().Before(deadline) {
		loading := false
		if !p.do(ctx, "rendering", func(d *Doc) { loading = d.ds != nil && d.ds.imagesLoading() }) || !loading {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// imagesLoading reports whether the current image of a connected <img>
// element is still loading.
func (ds *docState) imagesLoading() bool {
	if ds.unloaded {
		return false
	}
	for _, u := range ds.imgNodes {
		if e := ds.images[u]; e != nil && e.state == imgLoading {
			return true
		}
	}
	return false
}
