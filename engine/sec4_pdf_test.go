package engine

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"browser/dom"
)

// PDF-C7: closing a PDF viewer whose textWorker never received queueText must not leak goroutines.
func TestSec4PDFTextWorkerNoGoroutineLeak(t *testing.T) {
	body := testPDFPages(1, "0 0 200 200")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/p.pdf":
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(body)
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Cache-Control", "no-store")
			w.Write([]byte(`<!DOCTYPE html><body><iframe style="display:none" src="/p.pdf"></iframe></body>`))
		}
	}))
	defer srv.Close()

	tp := newWebPage(t)
	// Warm up past the BFCache capacity so steady-state goroutines are settled.
	for i := 0; i < 8; i++ {
		tp.load(srv.URL + "/")
		tp.load("about:blank")
	}
	time.Sleep(150 * time.Millisecond)
	runtime.GC()
	base := runtime.NumGoroutine()

	const rounds = 10
	for i := 0; i < rounds; i++ {
		tp.load(srv.URL + "/")
		tp.load("about:blank")
	}
	time.Sleep(250 * time.Millisecond)
	runtime.GC()
	after := runtime.NumGoroutine()
	t.Logf("goroutines: before=%d after=%d (delta=%d across %d hidden PDF iframe loads)", base, after, after-base, rounds)
	if after-base >= rounds/2 {
		t.Errorf("leaked %d goroutines across %d hidden PDF iframe loads", after-base, rounds)
	}
}

// buildPDFPushButton builds a 1-page PDF with a push button executing actionDict.
func buildPDFPushButton(actionDict string) []byte {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /AcroForm 4 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Annots [5 0 R] >>",
		"<< /Fields [5 0 R] >>",
		fmt.Sprintf("<< /FT /Btn /T (go) /Ff 65536 /Subtype /Widget /Rect [10 10 100 50] /P 3 0 R /A << %s >> >>", actionDict),
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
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

// PDF-C9: PDF form push-button Print inside a sandboxed iframe without allow-modals must not invoke OnPrint.
func TestSec4PDFPushPrintRespectsSandbox(t *testing.T) {
	pdfBody := buildPDFPushButton("/S /Named /N /Print")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/p.pdf" {
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(pdfBody)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html><body><iframe sandbox src="/p.pdf" width=300 height=300></iframe></body>`))
	}))
	defer srv.Close()

	var printed atomic.Int32
	tp := newWebPage(t)
	tp.do(func(d *Doc) {
		d.ds.p.cfg.OnPrint = func() { printed.Add(1) }
	})
	tp.load(srv.URL + "/")

	// Trigger the push button directly via the viewer's trusted action handler.
	var found bool
	tp.do(func(d *Doc) {
		for _, child := range d.ds.frames {
			if child.pdf != nil && child.pdf.fm != nil {
				for el := range child.pdf.fm.byEl {
					found = true
					child.pdf.fm.push(el)
				}
			}
		}
	})
	if !found {
		t.Fatal("PDF push button control not found in sandboxed iframe")
	}
	if printed.Load() != 0 {
		t.Errorf("OnPrint called %d times from sandboxed iframe without allow-modals", printed.Load())
	}
}

// PDF-C10: rotating a PDF must release the dropped bitmap bytes from the page image budget.
func TestSec4PDFRotationReleasesBitmapBudget(t *testing.T) {
	body := testPDFPages(2, "0 0 600 800")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(body)
	}))
	defer srv.Close()

	tp := newWebPage(t)
	tp.load(srv.URL + "/p.pdf")
	// Wait until at least one bitmap is cached.
	deadline := time.Now().Add(10 * time.Second)
	var ready bool
	for time.Now().Before(deadline) {
		tp.do(func(d *Doc) {
			if d.ds.pdf != nil && d.ds.pdf.cacheUse > 0 {
				ready = true
			}
		})
		if ready {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !ready {
		t.Fatal("no bitmap cached before rotation")
	}

	var beforeCache int
	var beforeBudget, afterBudget int64
	tp.do(func(d *Doc) {
		beforeCache = d.ds.pdf.cacheUse
		beforeBudget = d.ds.p.mem.imgBytes.Load()
		d.ds.pdf.setRotation(270)
		afterBudget = d.ds.p.mem.imgBytes.Load()
	})
	if beforeCache == 0 {
		t.Fatal("no bitmap cached right before rotation")
	}
	if afterBudget > beforeBudget-int64(beforeCache) {
		t.Errorf("setRotation leaked bitmap budget: before=%d cacheUse=%d after=%d", beforeBudget, beforeCache, afterBudget)
	}
}

// Review finding #11: the PDF viewer toolbar "print" button inside a sandboxed
// iframe without allow-modals must not invoke OnPrint.
func TestSec4PDFToolbarPrintRespectsSandbox(t *testing.T) {
	pdfBody := testPDFPages(1, "0 0 200 200")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/p.pdf" {
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(pdfBody)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html><body><iframe sandbox src="/p.pdf" width=300 height=300></iframe></body>`))
	}))
	defer srv.Close()

	var printed atomic.Int32
	tp := newWebPage(t)
	tp.do(func(d *Doc) {
		d.ds.p.cfg.OnPrint = func() { printed.Add(1) }
	})
	tp.load(srv.URL + "/")

	var found bool
	tp.do(func(d *Doc) {
		for _, child := range d.ds.frames {
			if child.pdf != nil && child.doc != nil {
				var walk func(n *dom.Node)
				walk = func(n *dom.Node) {
					if n.Type == dom.ElementNode && n.GetAttr("data-pdfv") == "print" {
						found = true
						child.pdf.onClick(n)
						return
					}
					for c := n.FirstChild; c != nil; c = c.NextSibling {
						walk(c)
					}
				}
				walk(child.doc.Body())
			}
		}
	})
	if !found {
		t.Fatal("PDF viewer not found in sandboxed iframe")
	}
	if printed.Load() != 0 {
		t.Errorf("OnPrint called %d times from PDF toolbar print button inside sandboxed iframe", printed.Load())
	}
}
