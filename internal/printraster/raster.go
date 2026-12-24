// Package printraster turns the PDF of a print job into page bitmaps for
// printer paths that cannot take PDF: PWG Raster / Apple URF for
// driverless printers (internal/ipp) and GDI on Windows
// (internal/winprint). Pages are rendered one at a time with pdfrender
// at the printer's resolution, so memory stays at one page bitmap.
package printraster

import (
	"context"
	"errors"
	"image"
	"math"

	"browser/pdfread"
	"browser/pdfrender"
)

// Limits for hostile or huge jobs.
const (
	MaxPages = 2000
	MinDPI   = 72
	MaxDPI   = 1200
)

// ErrTooManyPages is returned for documents above MaxPages.
var ErrTooManyPages = errors.New("printraster: too many pages")

// Page is one rendered page.
type Page struct {
	Index  int         // 0-based
	Img    *image.RGBA // opaque, white background
	DPI    float64     // the resolution actually used (lowered for huge pages)
	WPt    float64     // page size in points (after /Rotate)
	HPt    float64
	NPages int // pages in the document
}

// maxSide is the largest bitmap side (PWG Raster and the renderer).
const maxSide = 1 << 15

// FitDPI returns dpi, lowered as needed so a wPt x hPt page fits the
// renderer's bitmap limits (MaxRenderPixels, maxSide per side). Huge
// pages get a DPI below MinDPI rather than a bitmap above the limits.
func FitDPI(wPt, hPt float64, dpi float64) float64 {
	if !(dpi >= MinDPI) {
		dpi = MinDPI
	}
	dpi = math.Min(dpi, MaxDPI)
	if !(wPt > 0) || !(hPt > 0) || math.IsInf(wPt, 0) || math.IsInf(hPt, 0) {
		return dpi
	}
	fits := func(d float64) bool {
		w, h := math.Ceil(wPt*d/72), math.Ceil(hPt*d/72)
		return w*h <= pdfrender.MaxRenderPixels && w <= maxSide && h <= maxSide
	}
	if fits(dpi) {
		return dpi
	}
	// the analytic bound, then a few steps down for the rounding up
	d := math.Min(dpi, 72*maxSide/math.Max(wPt, hPt))
	d = math.Min(d, 72*math.Sqrt(pdfrender.MaxRenderPixels/(wPt*hPt)))
	if d >= 1 {
		d = math.Floor(d)
	}
	for i := 0; i < 64 && !fits(d); i++ {
		d *= 0.98
	}
	return d
}

// Render renders every page of pdf at dpi (clamped to [MinDPI, MaxDPI]
// and lowered for pages that would exceed the bitmap limits) and calls
// fn with each in order. fn must not keep the bitmap after it returns
// unless it owns it (a new one is allocated per page).
func Render(ctx context.Context, pdf []byte, dpi float64, fn func(Page) error) error {
	return RenderOpts(ctx, pdf, Options{DPI: dpi}, fn)
}

// Options are the options of RenderOpts.
type Options struct {
	DPI float64
	// Portrait turns landscape pages (wider than tall) 90 degrees
	// counterclockwise onto portrait media, as printers that take a
	// raster of the sheet in feed orientation (PWG Raster) want; the
	// Page sizes are then the rotated ones.
	Portrait bool
}

// RenderOpts is Render with options.
func RenderOpts(ctx context.Context, pdf []byte, o Options, fn func(Page) error) error {
	dpi := o.DPI
	doc, err := pdfread.Open(pdf, pdfread.Options{})
	if err != nil {
		return err
	}
	n := doc.NumPages()
	if n <= 0 {
		return errors.New("printraster: no pages")
	}
	if n > MaxPages {
		return ErrTooManyPages
	}
	r := pdfrender.New(doc, pdfrender.Options{})
	// cancelling ctx (or its deadline) stops a page mid-render; the
	// budget's default caps bound each page's work
	interrupt := func() bool { return ctx.Err() != nil }
	deadline, _ := ctx.Deadline()
	for i := 0; i < n; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		g, err := r.Geometry(i, 0)
		if err != nil {
			return err
		}
		rot := 0
		if o.Portrait && g.W > g.H {
			rot = 270 // clockwise degrees: the page's top faces the sheet's left edge
			g.W, g.H = g.H, g.W
		}
		d := FitDPI(g.W, g.H, dpi)
		b := &pdfread.Budget{Interrupt: interrupt, Deadline: deadline}
		img, err := r.RenderPage(i, pdfrender.RenderOptions{Scale: d / 72, Print: true, Rotate: rot, Budget: b})
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			return err
		}
		if err := fn(Page{Index: i, Img: img, DPI: d, WPt: g.W, HPt: g.H, NPages: n}); err != nil {
			return err
		}
	}
	return nil
}
