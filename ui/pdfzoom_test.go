package ui

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

// minimalTestPDF builds a small valid n-page PDF for UI zoom tests.
func minimalTestPDF(n int) []byte {
	var objs []string
	add := func(s string) int { objs = append(objs, s); return len(objs) }
	add("") // 1 catalog
	add("") // 2 pages
	font := add("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	var kids []string
	for i := 0; i < n; i++ {
		content := fmt.Sprintf("BT /F1 24 Tf 72 720 Td (Page %d) Tj ET", i+1)
		c := add(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content))
		add(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents %d 0 R /Resources << /Font << /F1 %d 0 R >> >> >>", c, font))
		kids = append(kids, fmt.Sprintf("%d 0 R", len(objs)))
	}
	objs[0] = "<< /Type /Catalog /Pages 2 0 R >>"
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n)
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
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R /Info << /Title (PDF Zoom Test) >> >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)
	return b.Bytes()
}

func parsePct(s string) int {
	var digits strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	n, _ := strconv.Atoi(digits.String())
	return n
}

type pdfDocMetrics struct {
	dpr      float64
	zoomBox  string
	zoomPct  int
	sbDevW   float64
	sbFontPx float64
	tbDevH   float64
	page1W   float64
	hasSB    bool
	hasZoom  bool
}

func readPDFMetrics(t *testing.T, h *uiHarness) pdfDocMetrics {
	t.Helper()
	var p *engine.Page
	h.call(func() { p = h.b.cur().page })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var m pdfDocMetrics
	p.Do(ctx, func(d *engine.Doc) {
		m.dpr = d.AgentInfo().Zoom
		doc := d.Document()
		if doc == nil {
			return
		}
		if zb := doc.GetElementByID("pdfv-zoom"); zb != nil {
			m.hasZoom = true
			m.zoomBox = zb.Value()
			m.zoomPct = parsePct(m.zoomBox)
		}
		lt := d.Layout()
		if lt == nil {
			return
		}
		if sb := doc.GetElementByID("sb"); sb != nil {
			if bb, ok := lt.BorderBox(sb); ok && bb.W() > 0 {
				m.hasSB = true
				m.sbDevW = bb.W() * m.dpr
			}
			if vals, _ := d.AgentStyle(sb, []string{"font-size"}); vals != nil {
				if fs, err := strconv.ParseFloat(strings.TrimSuffix(vals["font-size"], "px"), 64); err == nil {
					m.sbFontPx = fs * m.dpr
				}
			}
		}
		if tb := doc.GetElementByID("tb"); tb != nil {
			if bb, ok := lt.BorderBox(tb); ok {
				m.tbDevH = bb.H() * m.dpr
			}
		}
		if pg := doc.GetElementByID("page1"); pg != nil {
			if bb, ok := lt.BorderBox(pg); ok {
				m.page1W = bb.W() * m.dpr
			}
		}
	})
	return m
}

func startWideUI(t *testing.T, cfg Config) *uiHarness {
	t.Helper()
	w, ht := 1000, 700
	win := headless.New(w, ht)
	cfg.Window = win
	cfg.Width, cfg.Height = w, ht-int(chromeH)
	cfg.Quiet = true
	h := &uiHarness{t: t, win: win, done: make(chan error, 1)}
	started := make(chan *Browser, 1)
	go func() { h.done <- run(cfg, func(b *Browser) { started <- b }) }()
	h.b = <-started
	t.Cleanup(h.quit)
	return h
}

// TestUIPDFZoomRouting checks that Ctrl+plus/minus/0, the zoom menu and
// Ctrl+wheel zoom the PDF viewer while keeping page zoom at 100%, keeping
// the sidebar width and text size unchanged, not storing per-site zoom,
// showing the PDF zoom in the menu, and restoring normal page zoom when
// navigating away.
func TestUIPDFZoomRouting(t *testing.T) {
	pdf := minimalTestPDF(2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/doc.pdf":
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(pdf)
		default:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<!doctype html><title>Normal HTML</title><body><p>Hello</p></body>`)
		}
	}))
	defer srv.Close()

	prof := profile.OpenInMemory()
	h := startWideUI(t, Config{Profile: prof, Home: srv.URL + "/doc.pdf"})
	h.waitTitle("PDF Zoom Test")
	waitUntil(t, "pdf viewer ready", func() bool {
		m := readPDFMetrics(t, h)
		return m.hasZoom && m.hasSB && m.page1W > 0
	})

	m0 := readPDFMetrics(t, h)
	if math.Abs(m0.dpr-1) > 1e-6 {
		t.Fatalf("initial PDF page dpr = %v, want 1", m0.dpr)
	}
	var menuPct0 int
	h.call(func() { menuPct0 = h.b.zoomPercent() })
	if menuPct0 != m0.zoomPct {
		t.Fatalf("initial menu zoomPercent = %d, want PDF zoom %d", menuPct0, m0.zoomPct)
	}

	// Ctrl+plus zooms the PDF viewer, not the page or sidebar.
	h.key("=", "=", accelMod())
	waitUntil(t, "PDF zoom increases on Ctrl+plus", func() bool {
		return readPDFMetrics(t, h).zoomPct > m0.zoomPct
	})
	m1 := readPDFMetrics(t, h)
	if math.Abs(m1.dpr-1) > 1e-6 {
		t.Errorf("after Ctrl+plus, page dpr = %v, want 1", m1.dpr)
	}
	if math.Abs(m1.sbDevW-m0.sbDevW) > 0.5 {
		t.Errorf("after Ctrl+plus, sidebar width = %v, want %v", m1.sbDevW, m0.sbDevW)
	}
	if math.Abs(m1.sbFontPx-m0.sbFontPx) > 0.5 {
		t.Errorf("after Ctrl+plus, sidebar font-size = %v, want %v", m1.sbFontPx, m0.sbFontPx)
	}
	if math.Abs(m1.tbDevH-m0.tbDevH) > 0.5 {
		t.Errorf("after Ctrl+plus, toolbar height = %v, want %v", m1.tbDevH, m0.tbDevH)
	}
	if !(m1.page1W > m0.page1W) {
		t.Errorf("after Ctrl+plus, page1 width %v did not grow from %v", m1.page1W, m0.page1W)
	}
	var menuPct1 int
	h.call(func() { menuPct1 = h.b.zoomPercent() })
	if menuPct1 != m1.zoomPct {
		t.Errorf("menu zoomPercent = %d, want %d", menuPct1, m1.zoomPct)
	}
	site := profile.NormalizeSite(srv.URL)
	if ss, ok := prof.Prefs().Site(site); ok && ss.Zoom != 0 {
		t.Errorf("per-site zoom stored for PDF: %+v", ss)
	}

	// Menu zoom "+" button zooms the PDF another step.
	h.call(func() {
		h.b.openPopup(popupMenu, false)
		items := h.b.popupItems()
		for i, it := range items {
			if it.kind == itemZoom {
				h.b.activateItem(items, i, 2)
				break
			}
		}
		h.b.closePopup()
	})
	waitUntil(t, "PDF zoom increases via menu +", func() bool {
		return readPDFMetrics(t, h).zoomPct > m1.zoomPct
	})
	m2 := readPDFMetrics(t, h)
	if math.Abs(m2.dpr-1) > 1e-6 {
		t.Errorf("after menu +, page dpr = %v, want 1", m2.dpr)
	}

	// Ctrl+minus zooms out one step.
	h.key("-", "-", accelMod())
	waitUntil(t, "PDF zoom decreases on Ctrl+minus", func() bool {
		return readPDFMetrics(t, h).zoomPct == m1.zoomPct
	})

	// Ctrl+wheel zooms the PDF, leaving page dpr at 1.
	h.win.Inject(platform.WheelEvent{X: 600, Y: int(chromeH) + 300, DY: -48, Mods: platform.ModCtrl})
	waitUntil(t, "PDF zoom increases on Ctrl+wheel", func() bool {
		return readPDFMetrics(t, h).zoomPct > m1.zoomPct
	})
	if got := readPDFMetrics(t, h).dpr; math.Abs(got-1) > 1e-6 {
		t.Errorf("after Ctrl+wheel, page dpr = %v, want 1", got)
	}

	// Ctrl+0 resets to the viewer's default fit.
	h.key("0", "0", accelMod())
	waitUntil(t, "PDF zoom resets on Ctrl+0", func() bool {
		return readPDFMetrics(t, h).zoomPct == m0.zoomPct
	})
	var menuPctReset int
	h.call(func() { menuPctReset = h.b.zoomPercent() })
	if menuPctReset != m0.zoomPct {
		t.Errorf("menu zoomPercent after Ctrl+0 = %d, want %d", menuPctReset, m0.zoomPct)
	}

	// Navigating away restores normal page zoom and per-site zoom storage.
	h.call(func() { h.b.navigateInput(h.b.cur(), srv.URL+"/page.html") })
	h.waitTitle("Normal HTML")
	h.key("=", "=", accelMod())
	waitUntil(t, "HTML page zooms on Ctrl+plus", func() bool {
		return math.Abs(readPDFMetrics(t, h).dpr-1.1) < 1e-6
	})
	waitUntil(t, "per-site zoom stored for HTML", func() bool {
		ss, ok := prof.Prefs().Site(site)
		return ok && math.Abs(ss.Zoom-1.1) < 1e-6
	})

	// Returning to the PDF on the same site keeps viewer page zoom at 100%
	// and does not leak the site's 110% zoom into the viewer chrome.
	h.call(func() { h.b.navigateInput(h.b.cur(), srv.URL+"/doc.pdf") })
	h.waitTitle("PDF Zoom Test")
	waitUntil(t, "returned to PDF at dpr 1", func() bool {
		m := readPDFMetrics(t, h)
		return m.hasZoom && math.Abs(m.dpr-1) < 1e-6
	})
	mBack := readPDFMetrics(t, h)
	if math.Abs(mBack.sbDevW-m0.sbDevW) > 0.5 {
		t.Errorf("sidebar width after returning to PDF = %v, want %v", mBack.sbDevW, m0.sbDevW)
	}
	// Leaving the PDF back to the same site restores the site's 110% zoom.
	h.call(func() { h.b.navigateInput(h.b.cur(), srv.URL+"/page.html") })
	h.waitTitle("Normal HTML")
	waitUntil(t, "site zoom restored after leaving PDF", func() bool {
		return math.Abs(readPDFMetrics(t, h).dpr-1.1) < 1e-6
	})
}

// TestUIPDFZoomEmbedded verifies that embedded PDFs (<embed>/<iframe>)
// keep the outer page's zoom behaviour.
func TestUIPDFZoomEmbedded(t *testing.T) {
	pdf := minimalTestPDF(1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/doc.pdf" {
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(pdf)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><title>Embedded Host</title><body style="margin:0"><embed src="/doc.pdf" type="application/pdf" style="width:600px;height:400px"></body>`)
	}))
	defer srv.Close()

	old := wheelZoomTimeout
	wheelZoomTimeout = 5 * time.Second
	t.Cleanup(func() { wheelZoomTimeout = old })

	h := startWideUI(t, Config{Home: srv.URL + "/host.html"})
	h.waitTitle("Embedded Host")

	// Ctrl+plus zooms the outer page.
	h.key("=", "=", accelMod())
	waitUntil(t, "outer page zooms on Ctrl+plus", func() bool {
		return math.Abs(readPDFMetrics(t, h).dpr-1.1) < 1e-6
	})

	// Ctrl+wheel over the <embed> zooms the outer page.
	h.win.Inject(platform.WheelEvent{X: 300, Y: int(chromeH) + 200, DY: -48, Mods: platform.ModCtrl})
	waitUntil(t, "outer page zooms on Ctrl+wheel over embed", func() bool {
		return math.Abs(readPDFMetrics(t, h).dpr-1.25) < 1e-6
	})
}

// TestUIPDFDefaultZoomIgnoredOnViewer verifies that a non-100% profile
// DefaultZoom does not scale the PDF viewer's chrome, while still
// applying once the tab navigates to a normal HTML page.
func TestUIPDFDefaultZoomIgnoredOnViewer(t *testing.T) {
	old := wheelZoomTimeout
	wheelZoomTimeout = 5 * time.Second
	t.Cleanup(func() { wheelZoomTimeout = old })
	pdf := minimalTestPDF(2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/doc.pdf" {
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(pdf)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><title>Normal</title><body>hi</body>`)
	}))
	defer srv.Close()

	prof := profile.OpenInMemory()
	prof.Prefs().Update(func(p *profile.Prefs) { p.DefaultZoom = 1.25 })
	h := startWideUI(t, Config{Profile: prof, Home: srv.URL + "/doc.pdf"})
	h.waitTitle("PDF Zoom Test")
	waitUntil(t, "pdf ready", func() bool {
		m := readPDFMetrics(t, h)
		return m.hasZoom && m.hasSB
	})
	m := readPDFMetrics(t, h)
	if math.Abs(m.dpr-1) > 1e-6 {
		t.Fatalf("PDF dpr with DefaultZoom=1.25 = %v, want 1", m.dpr)
	}
	if math.Abs(m.sbDevW-260) > 0.5 {
		t.Errorf("sidebar width with DefaultZoom=1.25 = %v, want 260", m.sbDevW)
	}
	// Ctrl+wheel over chrome (Y < chromeH) is ignored (Chromium); over the
	// PDF viewer it zooms the PDF, leaving page dpr at 1.
	h.call(func() { h.b.handleWheel(platform.WheelEvent{X: 300, Y: 10, DY: -48, Mods: platform.ModCtrl}) })
	if got := readPDFMetrics(t, h).zoomPct; got != m.zoomPct {
		t.Errorf("PDF zoomPct after Ctrl+wheel over chrome = %d, want %d", got, m.zoomPct)
	}
	h.win.Inject(platform.WheelEvent{X: 600, Y: int(chromeH) + 300, DY: -48, Mods: platform.ModCtrl})
	waitUntil(t, "PDF zooms on Ctrl+wheel over page", func() bool {
		return readPDFMetrics(t, h).zoomPct > m.zoomPct
	})
	if got := readPDFMetrics(t, h).dpr; math.Abs(got-1) > 1e-6 {
		t.Errorf("PDF dpr after Ctrl+wheel over page = %v, want 1", got)
	}
	// Leaving the PDF restores DefaultZoom (125%).
	h.call(func() { h.b.navigateInput(h.b.cur(), srv.URL+"/page.html") })
	h.waitTitle("Normal")
	waitUntil(t, "DefaultZoom applied after leaving PDF", func() bool {
		return math.Abs(readPDFMetrics(t, h).dpr-1.25) < 1e-6
	})
	var pct int
	h.call(func() { pct = h.b.zoomPercent() })
	if pct != 125 {
		t.Errorf("menu zoomPercent after leaving PDF = %d, want 125", pct)
	}
}

// TestUIPDFTouchPinch verifies that on a touch screen (mobile viewport /
// Android), pinching zooms the PDF pages without scaling the viewer UI.
func TestUIPDFTouchPinch(t *testing.T) {
	pdf := minimalTestPDF(2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(pdf)
	}))
	defer srv.Close()

	tw := &rawTouchWin{Window: headless.New(400, 700)}
	h := &uiHarness{t: t, win: tw.Window, done: make(chan error, 1)}
	started := make(chan *Browser, 1)
	go func() {
		h.done <- run(Config{Window: tw, Home: srv.URL + "/doc.pdf", Width: 400, Height: 630, Quiet: true},
			func(b *Browser) { started <- b })
	}()
	h.b = <-started
	t.Cleanup(h.quit)
	h.waitTitle("PDF Zoom Test")
	waitUntil(t, "touch pdf ready", func() bool {
		m := readPDFMetrics(t, h)
		return m.hasZoom && m.page1W > 0
	})
	m0 := readPDFMetrics(t, h)

	x1, y1 := h.pagePt(150, 300)
	x2, y2 := h.pagePt(250, 300)
	h.touch(platform.TouchStart, 0, 0, gp(0, x1, y1))
	h.touch(platform.TouchStart, 10, 1, gp(0, x1, y1), gp(1, x2, y2))
	for i := 1; i <= 5; i++ {
		dx := float64(i * 15)
		h.touch(platform.TouchMove, int64(10+i*16), -1, gp(0, x1-dx, y1), gp(1, x2+dx, y2))
	}
	h.touch(platform.TouchEnd, 120, 1, gp(0, x1-75, y1), gp(1, x2+75, y2))
	h.touch(platform.TouchEnd, 130, 0, gp(0, x1-75, y1))

	waitUntil(t, "PDF zoom increases on touch pinch", func() bool {
		return readPDFMetrics(t, h).zoomPct > m0.zoomPct
	})
	m1 := readPDFMetrics(t, h)
	if math.Abs(m1.dpr-1) > 1e-6 {
		t.Errorf("touch pinch changed page dpr to %v, want 1", m1.dpr)
	}
	if math.Abs(m1.tbDevH-m0.tbDevH) > 0.5 {
		t.Errorf("touch pinch changed toolbar height from %v to %v", m0.tbDevH, m1.tbDevH)
	}
	var sc float64
	h.call(func() { sc, _, _ = h.b.cur().page.PageScale() })
	if math.Abs(sc-1) > 1e-6 {
		t.Errorf("touch pinch changed mobile PageScale to %v, want 1", sc)
	}
}
