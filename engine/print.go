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
}

// PrintInfo describes a rendered print job.
type PrintInfo struct {
	Pages      int     // pages in the document before PageRanges
	Selected   []int   // 0-based indices of the pages printed (PageRanges)
	PageWidth  float64 // first page size, CSS px (after orientation, @page size)
	PageHeight float64
	Title, URL string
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
	p.prepareForPrint(ctx)
	if !p.do(ctx, "rendering", func(d *Doc) { out, info, err = p.printPDF(d.ds, s) }) {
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
	if !p.do(ctx, "rendering", func(d *Doc) { out, info, err = p.printImages(d.ds, s, scale, maxPages) }) {
		return nil, info, context.Canceled
	}
	return out, info, err
}

// prepareForPrint starts loading the deferred lazy images (as Chromium
// does before printing: every page shows them) and waits a bounded time
// for them.
func (p *Page) prepareForPrint(ctx context.Context) {
	started := 0
	p.do(ctx, "rendering", func(d *Doc) {
		if d.ds != nil {
			started = d.ds.startAllLazyImages()
		}
	})
	if started > 0 {
		c, cancel := context.WithTimeout(ctx, lazyPrintWait)
		defer cancel()
		_ = p.WaitIdle(c)
	}
}
