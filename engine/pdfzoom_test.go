package engine

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"browser/platform"
)

// TestPDFZoomWheelAnchored verifies that Ctrl+wheel on a top-level PDF
// viewer cancels the browser zoom wheel, steps the viewer's zoom around
// the pointer, and leaves page zoom (p.dpr) and the viewer's chrome at 100%.
func TestPDFZoomWheelAnchored(t *testing.T) {
	s := pdfServer(t, testPDF(3))
	tp := newTestPage(t, false, func(c *Config) {
		c.Width, c.Height = 1000, 700
		c.NoThreadedScroll = true
	})
	tp.load(s.URL + "/doc.pdf")
	tp.waitFor("pdf viewer", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.bind() && d.ds.pdf.bitmaps[0] != nil
	})

	var z0, sbW0, tbH0 float64
	var anchorFracX, anchorFracY float64
	const ptrX, ptrY = 700, 400
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		z0 = v.zoom
		if math.Abs(d.ds.p.dpr-1) > 1e-6 {
			t.Fatalf("initial dpr = %v, want 1", d.ds.p.dpr)
		}
		lt := d.ds.layoutTree()
		sb, ok := lt.BorderBox(d.ds.doc.GetElementByID("sb"))
		if !ok {
			t.Fatal("no sidebar box")
		}
		tb, ok := lt.BorderBox(d.ds.doc.GetElementByID("tb"))
		if !ok {
			t.Fatal("no toolbar box")
		}
		sbW0 = sb.W() * d.ds.p.dpr
		tbH0 = tb.H() * d.ds.p.dpr
		// Scroll down into page 1 and start at a zoomed-in level so both
		// X and Y anchoring are exercised when stepping further in.
		v.setZoom(1.5, "", false)
		z0 = v.zoom
		d.ds.scrollTo(50, 200)
		lt = d.ds.layoutTree()
		bb, ok := lt.BorderBox(v.pageDivs[0])
		if !ok {
			t.Fatal("no page 0 box")
		}
		anchorFracX = (d.ds.scrollX + ptrX - bb.Min.X) / bb.W()
		anchorFracY = (d.ds.scrollY + ptrY - bb.Min.Y) / bb.H()
	})

	ch := make(chan bool, 1)
	tp.SendZoomWheel(platform.WheelEvent{X: ptrX, Y: ptrY, DY: -48, Mods: platform.ModCtrl}, func(c bool) { ch <- c })
	select {
	case canceled := <-ch:
		if !canceled {
			t.Fatal("Ctrl+wheel on top-level PDF viewer was not handled/canceled")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SendZoomWheel timed out")
	}

	tp.do(func(d *Doc) {
		v := d.ds.pdf
		if !(v.zoom > z0) {
			t.Fatalf("viewer zoom did not increase: %v -> %v", z0, v.zoom)
		}
		if math.Abs(v.zoom-1.75) > 1e-6 {
			t.Errorf("viewer zoom = %v, want 1.75 (next pdfZoomSteps after 1.5)", v.zoom)
		}
		if math.Abs(d.ds.p.dpr-1) > 1e-6 {
			t.Errorf("page dpr changed to %v, want 1", d.ds.p.dpr)
		}
		lt := d.ds.layoutTree()
		sb, _ := lt.BorderBox(d.ds.doc.GetElementByID("sb"))
		tb, _ := lt.BorderBox(d.ds.doc.GetElementByID("tb"))
		if got := sb.W() * d.ds.p.dpr; math.Abs(got-sbW0) > 0.5 {
			t.Errorf("sidebar device width = %v, want %v", got, sbW0)
		}
		if got := tb.H() * d.ds.p.dpr; math.Abs(got-tbH0) > 0.5 {
			t.Errorf("toolbar device height = %v, want %v", got, tbH0)
		}
		bb, _ := lt.BorderBox(v.pageDivs[0])
		gotX := bb.Min.X + anchorFracX*bb.W() - d.ds.scrollX
		gotY := bb.Min.Y + anchorFracY*bb.H() - d.ds.scrollY
		if math.Abs(gotX-ptrX) > 2 || math.Abs(gotY-ptrY) > 2 {
			t.Errorf("pointer anchor drifted: got (%.1f, %.1f), want (%d, %d)", gotX, gotY, ptrX, ptrY)
		}
	})

	// Small wheel deltas accumulate before stepping out.
	for i := 0; i < 4; i++ {
		ch = make(chan bool, 1)
		tp.SendZoomWheel(platform.WheelEvent{X: ptrX, Y: ptrY, DY: 5, Mods: platform.ModCtrl}, func(c bool) { ch <- c })
		if !<-ch {
			t.Fatal("small Ctrl+wheel delta was not handled")
		}
	}
	tp.do(func(d *Doc) {
		if math.Abs(d.ds.pdf.zoom-1.5) > 1e-6 {
			t.Errorf("after 4 small deltas out, zoom = %v, want 1.5", d.ds.pdf.zoom)
		}
	})
}

// TestPDFZoomSetZoomKeepsChromeAt100 verifies that browser page zoom
// (SetZoom) does not scale the PDF viewer's own page DPR, and that
// navigating away from the PDF restores the page zoom.
func TestPDFZoomSetZoomKeepsChromeAt100(t *testing.T) {
	pdf := testPDF(2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/doc.pdf" {
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(pdf)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><title>HTML</title><body style="margin:0"><div id="b" style="width:100px;height:100px">hi</div></body>`)
	}))
	defer srv.Close()

	tp := newTestPage(t, false, func(c *Config) { c.Width, c.Height = 1000, 700 })
	tp.load(srv.URL + "/a.html")
	tp.SetZoom(1.5)
	tp.do(func(d *Doc) {
		if math.Abs(d.ds.p.dpr-1.5) > 1e-6 {
			t.Fatalf("html dpr = %v, want 1.5", d.ds.p.dpr)
		}
	})

	// Navigating to a PDF keeps the viewer's own page zoom at 100% (dpr = 1).
	tp.load(srv.URL + "/doc.pdf")
	tp.waitFor("pdf viewer", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.bind()
	})
	tp.do(func(d *Doc) {
		if math.Abs(d.ds.p.dpr-1) > 1e-6 {
			t.Fatalf("PDF viewer dpr = %v, want 1", d.ds.p.dpr)
		}
		lt := d.ds.layoutTree()
		sb, ok := lt.BorderBox(d.ds.doc.GetElementByID("sb"))
		if !ok {
			t.Fatal("sidebar not visible at 1000px viewport")
		}
		if got := sb.W() * d.ds.p.dpr; math.Abs(got-pdfSidebarW) > 0.5 {
			t.Errorf("sidebar device width = %v, want %v", got, pdfSidebarW)
		}
	})

	// SetZoom while on the PDF leaves the viewer at 100%, but remembers it for normal pages.
	tp.SetZoom(2.0)
	tp.do(func(d *Doc) {
		if math.Abs(d.ds.p.dpr-1) > 1e-6 {
			t.Fatalf("PDF viewer dpr after SetZoom(2) = %v, want 1", d.ds.p.dpr)
		}
	})

	// Navigating away restores normal page zoom.
	tp.load(srv.URL + "/b.html")
	tp.do(func(d *Doc) {
		if math.Abs(d.ds.p.dpr-2.0) > 1e-6 {
			t.Fatalf("html dpr after leaving PDF = %v, want 2.0", d.ds.p.dpr)
		}
	})
}

// TestPDFZoomMobilePinch verifies that on a mobile viewport (Android),
// pinch zoom zooms the PDF pages without scaling the viewer UI, and
// leaving the PDF restores mobile visual-viewport pinch zoom.
func TestPDFZoomMobilePinch(t *testing.T) {
	pdf := testPDF(2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/doc.pdf" {
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(pdf)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><title>Desktop</title><body style="margin:0"><div style="width:1200px;height:2000px">wide</div></body>`)
	}))
	defer srv.Close()

	tp := newTestPage(t, false, func(c *Config) {
		c.Width, c.Height = 400, 700
		c.DPR = 1
		c.MobileViewport = true
	})
	tp.load(srv.URL + "/doc.pdf")
	tp.waitFor("pdf viewer", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.bind()
	})

	var z0 float64
	tp.do(func(d *Doc) {
		z0 = d.ds.pdf.zoom
		if math.Abs(d.ds.p.dpr-1) > 1e-6 {
			t.Fatalf("mobile PDF viewer dpr = %v, want 1", d.ds.p.dpr)
		}
	})
	if sc, _, _ := tp.PageScale(); math.Abs(sc-1) > 1e-6 {
		t.Fatalf("mobile PDF viewer PageScale = %v, want 1", sc)
	}

	tp.PinchZoom(1.5, 200, 350)
	tp.PinchEnd()
	tp.waitFor("pinch zooms pdf", func(d *Doc) bool {
		return d.ds.pdf != nil && d.ds.pdf.zoom > z0*1.2
	})
	tp.do(func(d *Doc) {
		if math.Abs(d.ds.p.dpr-1) > 1e-6 {
			t.Errorf("mobile PDF dpr after pinch = %v, want 1", d.ds.p.dpr)
		}
		lt := d.ds.layoutTree()
		tb, ok := lt.BorderBox(d.ds.doc.GetElementByID("tb"))
		if !ok {
			t.Fatal("no toolbar box")
		}
		if got := tb.H() * d.ds.p.dpr; math.Abs(got-pdfToolbarH) > 0.5 {
			t.Errorf("toolbar device height after pinch = %v, want %v", got, pdfToolbarH)
		}
	})
	if sc, _, _ := tp.PageScale(); math.Abs(sc-1) > 1e-6 {
		t.Errorf("mobile PDF PageScale after pinch = %v, want 1", sc)
	}

	// Navigating away restores mobile viewport pinch zoom.
	tp.load(srv.URL + "/desktop.html")
	tp.waitFor("desktop mobile viewport", func(d *Doc) bool {
		d.ds.p.dirty = true
		sc, _, hi := d.ds.p.PageScale()
		return hi > sc+0.5
	})
	sc0, _, _ := tp.PageScale()
	tp.PinchZoom(1.8, 200, 350)
	tp.PinchEnd()
	tp.waitFor("html pinch", func(d *Doc) bool {
		sc, _, _ := d.ds.p.PageScale()
		return sc > sc0*1.3
	})
}

// TestPDFZoomEmbeddedKeepsOuterZoom verifies that an embedded PDF
// (<embed>/<iframe>) does not hijack Ctrl+wheel or outer page zoom.
func TestPDFZoomEmbeddedKeepsOuterZoom(t *testing.T) {
	pdf := testPDF(1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/doc.pdf" {
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(pdf)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><title>Host</title><body style="margin:0"><iframe id="f" src="/doc.pdf" style="width:600px;height:400px;border:0"></iframe></body>`)
	}))
	defer srv.Close()

	tp := newTestPage(t, false, func(c *Config) { c.Width, c.Height = 800, 600 })
	tp.load(srv.URL + "/host.html")
	var childZoom0 float64
	tp.waitFor("embedded pdf", func(d *Doc) bool {
		d.ds.p.dirty = true
		for _, c := range d.ds.childFrames() {
			if c.pdf != nil && c.pdf.bind() {
				childZoom0 = c.pdf.zoom
				return true
			}
		}
		return false
	})

	ch := make(chan bool, 1)
	tp.SendZoomWheel(platform.WheelEvent{X: 300, Y: 200, DY: -48, Mods: platform.ModCtrl}, func(c bool) { ch <- c })
	select {
	case canceled := <-ch:
		if canceled {
			t.Fatal("Ctrl+wheel over embedded PDF was canceled; want outer page zoom")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SendZoomWheel timed out")
	}

	tp.SetZoom(1.5)
	tp.do(func(d *Doc) {
		if math.Abs(d.ds.p.dpr-1.5) > 1e-6 {
			t.Errorf("outer page dpr = %v, want 1.5", d.ds.p.dpr)
		}
		for _, c := range d.ds.childFrames() {
			if c.pdf != nil && math.Abs(c.pdf.zoom-childZoom0) > 1e-6 {
				t.Errorf("embedded PDF zoom changed: %v -> %v", childZoom0, c.pdf.zoom)
			}
		}
	})
}

// TestPDFZoomStepResetBFCacheAndHiDPI exercises PDFZoom, PDFZoomStep
// (+/-/0), OnPDFZoom, SetDisplayScale, corrupt PDF fallback, and
// back/forward cache transitions between HTML and a PDF viewer.
func TestPDFZoomStepResetBFCacheAndHiDPI(t *testing.T) {
	pdf := testPDF(2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/doc.pdf":
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(pdf)
		case "/bad.pdf":
			w.Header().Set("Content-Type", "application/pdf")
			w.Write([]byte("not a valid pdf"))
		default:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<!doctype html><title>Page</title><body>hello</body>`)
		}
	}))
	defer srv.Close()

	var notifyCh = make(chan struct {
		z  float64
		ok bool
	}, 32)
	tp := newTestPage(t, false, func(c *Config) {
		c.Width, c.Height = 2000, 1400
		c.DPR = 3          // 150% page zoom on a 2x display
		c.DisplayScale = 2 // 100% = 2x display scale
		c.OnPDFZoom = func(z float64, active bool) {
			select {
			case notifyCh <- struct {
				z  float64
				ok bool
			}{z, active}:
			default:
			}
		}
	})

	tp.load(srv.URL + "/a.html")
	if _, ok := tp.PDFZoom(); ok {
		t.Fatal("PDFZoom active on HTML page")
	}
	tp.do(func(d *Doc) {
		if math.Abs(d.ds.p.dpr-3) > 1e-6 {
			t.Fatalf("html dpr = %v, want 3", d.ds.p.dpr)
		}
	})

	// Navigate to PDF: DPR switches to DisplayScale (2), not 3.
	tp.load(srv.URL + "/doc.pdf")
	tp.waitFor("pdf loaded", func(d *Doc) bool {
		return d.ds.pdf != nil && d.ds.pdf.bind()
	})
	z0, ok := tp.PDFZoom()
	if !ok || !(z0 > 0) {
		t.Fatalf("PDFZoom() = (%v, %v), want active", z0, ok)
	}
	tp.do(func(d *Doc) {
		if math.Abs(d.ds.p.dpr-2) > 1e-6 {
			t.Fatalf("HiDPI PDF dpr = %v, want DisplayScale 2", d.ds.p.dpr)
		}
	})

	// PDFZoomStep(1) steps along pdfZoomSteps, PDFZoomStep(0) restores default fit.
	tp.PDFZoomStep(1)
	tp.waitFor("step in", func(d *Doc) bool {
		z, ok := tp.PDFZoom()
		return ok && z > z0+1e-3
	})
	z1, _ := tp.PDFZoom()
	tp.PDFZoomStep(-1)
	tp.waitFor("step out", func(d *Doc) bool {
		z, ok := tp.PDFZoom()
		return ok && z < z1-1e-3
	})
	tp.PDFZoomStep(0)
	tp.waitFor("reset fit", func(d *Doc) bool {
		return d.ds.pdf != nil && d.ds.pdf.fit == "auto" && math.Abs(d.ds.pdf.zoom-z0) < 1e-3
	})

	// SetDisplayScale updates the viewer's 100% DPR while preserving explicit PDF zoom.
	tp.PDFZoomStep(1)
	tp.waitFor("explicit zoom", func(d *Doc) bool { return d.ds.pdf != nil && d.ds.pdf.fit == "" })
	zExp, _ := tp.PDFZoom()
	tp.SetDisplayScale(1)
	tp.do(func(d *Doc) {
		if math.Abs(d.ds.p.dpr-1) > 1e-6 {
			t.Errorf("dpr after SetDisplayScale(1) = %v, want 1", d.ds.p.dpr)
		}
		if math.Abs(d.ds.pdf.zoom-zExp) > 1e-6 {
			t.Errorf("explicit PDF zoom changed across display scale change: %v -> %v", zExp, d.ds.pdf.zoom)
		}
	})

	// Back to HTML (possibly from BFCache): restores page DPR 3 and clears PDFZoom.
	tp.Back()
	tp.waitFor("back to html", func(d *Doc) bool {
		return d.ds.pdf == nil && d.ds.url != nil && d.ds.url.Path == "/a.html"
	})
	if _, ok := tp.PDFZoom(); ok || tp.ShowsPDFViewer() {
		t.Fatal("PDF viewer state still active after Back to HTML")
	}
	tp.do(func(d *Doc) {
		if math.Abs(d.ds.p.dpr-3) > 1e-6 {
			t.Errorf("html dpr after Back = %v, want 3", d.ds.p.dpr)
		}
	})

	// Forward back to PDF (possibly from BFCache): restores DisplayScale 1 and PDFZoom.
	tp.Forward()
	tp.waitFor("forward to pdf", func(d *Doc) bool {
		return d.ds.pdf != nil && !d.ds.pdf.closed.Load()
	})
	if _, ok := tp.PDFZoom(); !ok || !tp.ShowsPDFViewer() {
		t.Fatal("PDF viewer state not restored after Forward to PDF")
	}
	tp.do(func(d *Doc) {
		if math.Abs(d.ds.p.dpr-1) > 1e-6 {
			t.Errorf("pdf dpr after Forward = %v, want 1", d.ds.p.dpr)
		}
	})

	// Corrupt PDF closes the viewer and restores normal page DPR (3).
	tp.load(srv.URL + "/bad.pdf")
	tp.do(func(d *Doc) {
		if tp.ShowsPDFViewer() {
			t.Error("ShowsPDFViewer true on corrupt PDF error page")
		}
		if _, ok := tp.PDFZoom(); ok {
			t.Error("PDFZoom active on corrupt PDF error page")
		}
		if math.Abs(d.ds.p.dpr-3) > 1e-6 {
			t.Errorf("dpr on corrupt PDF error page = %v, want 3", d.ds.p.dpr)
		}
	})

	// OnPDFZoom should have received at least one active=true and one active=false.
	var sawOn, sawOff bool
	for len(notifyCh) > 0 {
		ev := <-notifyCh
		if ev.ok {
			sawOn = true
		} else {
			sawOff = true
		}
	}
	if !sawOn || !sawOff {
		t.Errorf("OnPDFZoom notifications: sawOn=%v sawOff=%v, want both", sawOn, sawOff)
	}
}
