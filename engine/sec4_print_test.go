package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// PRT-3 [Medium]: printPreviewedPDF when ds == nil && p.printDoc == nil
// must return ErrPrintPreviewStale instead of panicking on ds.printPrev.
func TestSec4PrintPreviewedPDFNilDocNoPanic(t *testing.T) {
	p := NewPage(Config{Width: 400, Height: 300})
	defer p.Close()
	_, _, err := p.printPreviewedPDF(context.Background(), nil, PrintSettings{
		PaperWidth:  PaperA4W,
		PaperHeight: PaperA4H,
		PreviewJob:  1,
	})
	if !errors.Is(err, ErrPrintPreviewStale) {
		t.Errorf("printPreviewedPDF(nil, PreviewJob: 1): err=%v, want ErrPrintPreviewStale", err)
	}
}

// Review finding #11: mid-loop ctx cancellation in renderPDF and printImages
// (and PrintToPDF / PrintPreview) must stop and return context.Canceled.
func TestSec4PrintMidLoopCtxCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html><body>
			<div style="height:1200px">page 1</div>
			<div style="height:1200px">page 2</div>
			<div style="height:1200px">page 3</div>
		</body>`))
	}))
	defer srv.Close()

	tp := newWebPage(t)
	tp.load(srv.URL + "/")

	settings := PrintSettings{PaperWidth: PaperA4W, PaperHeight: PaperA4H}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	// Exercise the mid-loop ctx.Err() checks inside renderPDF and printImages directly.
	var pdfErr, imgErr error
	tp.do(func(d *Doc) {
		_, _, pdfErr = d.ds.p.printPDF(canceled, d.ds, settings)
		_, _, imgErr = d.ds.p.printImages(canceled, d.ds, settings, 0.25, 0)
	})
	if !errors.Is(pdfErr, context.Canceled) {
		t.Errorf("printPDF with canceled ctx: err=%v, want context.Canceled", pdfErr)
	}
	if !errors.Is(imgErr, context.Canceled) {
		t.Errorf("printImages with canceled ctx: err=%v, want context.Canceled", imgErr)
	}

	// Also verify top-level PrintToPDF and PrintPreview return context.Canceled.
	if _, _, err := tp.PrintToPDF(canceled, settings); !errors.Is(err, context.Canceled) {
		t.Errorf("PrintToPDF with canceled ctx: err=%v, want context.Canceled", err)
	}
	if _, _, err := tp.PrintPreview(canceled, settings, 0.25, 0); !errors.Is(err, context.Canceled) {
		t.Errorf("PrintPreview with canceled ctx: err=%v, want context.Canceled", err)
	}
}
