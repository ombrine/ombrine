package engine

import (
	"fmt"
	"math"
	"sync"
	"sync/atomic"

	"browser/platform"
)

// PDF viewer zoom routing.
//
// While the top-level document is the built-in PDF viewer, browser zoom
// controls (Ctrl+plus/minus/0, Ctrl+wheel, the zoom menu, touch pinch)
// zoom the PDF pages instead of the viewer document itself, so the
// toolbar and sidebar stay at 100% (displayDPR). Leaving the PDF
// restores the page's normal zoom (pageDPR). Embedded PDFs
// (<embed>/<iframe>) are unaffected and keep the outer page's zoom.

// pdfWheelZoomStep is the accumulated Ctrl+wheel delta (CSS px) per
// zoom step, matching ui/wheelzoom.go's wheelZoomStep.
const pdfWheelZoomStep = 20.0

// pagePDFZoom holds the page's PDF zoom state (Page.pdfz).
type pagePDFZoom struct {
	// zoomBits stores math.Float64bits(zoom) while the top-level
	// document is the PDF viewer, and 0 otherwise (any goroutine).
	zoomBits atomic.Uint64
	notified uint64 // loop goroutine: last zoomBits passed to OnPDFZoom

	// coalesced pinch gesture deltas (any goroutine -> loop)
	mu         sync.Mutex
	pinchScale float64
	pinchX     float64
	pinchY     float64
}

// PDFZoom reports the built-in PDF viewer's zoom factor (1 = 100%) and
// true while the page's top-level document is the PDF viewer; otherwise
// (0, false). Goroutine-safe; no wait for the page loop.
func (p *Page) PDFZoom() (float64, bool) {
	bits := p.pdfz.zoomBits.Load()
	if bits == 0 {
		return 0, false
	}
	return math.Float64frombits(bits), true
}

// PDFZoomStep changes the top-level PDF viewer's zoom: dir > 0 steps in,
// dir < 0 steps out (along pdfZoomSteps, like the viewer's own buttons),
// and dir == 0 resets to the viewer's default fit ("auto"). No effect
// when the top-level document is not an open PDF viewer. Goroutine-safe.
func (p *Page) PDFZoomStep(dir int) {
	p.post("user-interaction", func() {
		v := p.activePDF()
		if v == nil || v.doc == nil {
			return
		}
		switch {
		case dir > 0:
			v.zoomStep(1)
		case dir < 0:
			v.zoomStep(-1)
		default:
			v.resetZoom()
		}
	})
}

// SetDisplayScale updates the display scale factor (100% page zoom),
// keeping an active top-level PDF viewer's chrome at 100% when the
// window's display scale changes. Goroutine-safe.
func (p *Page) SetDisplayScale(scale float64) {
	if !(scale > 0) || math.IsNaN(scale) || math.IsInf(scale, 0) {
		return
	}
	if scale < 0.25 {
		scale = 0.25
	}
	if scale > 5 {
		scale = 5
	}
	p.post("rendering", func() {
		p.displayDPR = scale
		p.applyEffectiveDPR()
	})
}

// activePDF returns the top-level document's live PDF viewer, if any
// (loop goroutine).
func (p *Page) activePDF() *pdfViewer {
	if p.cur != nil && p.cur.pdf != nil && !p.cur.pdf.closed.Load() {
		return p.cur.pdf
	}
	return nil
}

// effectiveDPR returns the DPR to render the current document at:
// displayDPR (100% page zoom) for the top-level PDF viewer, else pageDPR.
func (p *Page) effectiveDPR() float64 {
	if p.activePDF() != nil {
		return p.displayDPR
	}
	return p.pageDPR
}

// applyEffectiveDPR switches p.dpr (or the mobile viewport's base DPR)
// to effectiveDPR() if it differs (loop goroutine).
func (p *Page) applyEffectiveDPR() {
	dpr := p.effectiveDPR()
	if !(dpr > 0) {
		return
	}
	if p.vv.on {
		p.vv.mu.Lock()
		same := math.Abs(p.vv.baseDPR-dpr) < 1e-9
		p.vv.mu.Unlock()
		if !same {
			p.vvSetBase(dpr)
		}
		return
	}
	if math.Abs(p.dpr-dpr) < 1e-9 {
		return
	}
	p.dpr = dpr
	p.comp.invalidate()
	if p.cur != nil {
		p.cur.viewportChanged()
	}
	p.invalidate()
}

// pdfEnterTop registers a newly opened top-level PDF viewer and puts
// the page at 100% display DPR before the viewer computes its initial
// sidebar visibility and fit zoom (loop goroutine).
func (p *Page) pdfEnterTop(ds *docState) {
	if ds == nil || ds.parent != nil || ds.pdf == nil {
		return
	}
	pdfTopViewers.Store(p, ds.pdf)
	p.applyEffectiveDPR()
	if p.vv.on {
		p.vvCheck(ds)
	}
}

// pdfSyncTop reconciles pdfTopViewers, effectiveDPR, mobile viewport and
// OnPDFZoom with p.cur (install, bfRestore, or failed PDF load; loop).
func (p *Page) pdfSyncTop() {
	if v := p.activePDF(); v != nil {
		pdfTopViewers.Store(p, v)
	} else {
		pdfTopViewers.Delete(p)
	}
	p.applyEffectiveDPR()
	if p.vv.on && p.cur != nil && (p.cur.pdf != nil || p.cur.parseDone) {
		p.vvCheck(p.cur)
	}
	p.pdfZoomNotify()
}

// pdfZoomNotify publishes the current top-level PDF zoom and invokes
// Config.OnPDFZoom when it changed (loop goroutine).
func (p *Page) pdfZoomNotify() {
	var bits uint64
	if v := p.activePDF(); v != nil {
		z := v.zoom
		if !(z > 0) || math.IsNaN(z) || math.IsInf(z, 0) {
			z = 1
		}
		bits = math.Float64bits(z)
	}
	p.pdfz.zoomBits.Store(bits)
	if bits == p.pdfz.notified {
		return
	}
	p.pdfz.notified = bits
	if p.cfg.OnPDFZoom != nil {
		if bits == 0 {
			p.cfg.OnPDFZoom(0, false)
		} else {
			p.cfg.OnPDFZoom(math.Float64frombits(bits), true)
		}
	}
}

// pdfPinchZoom routes a touch pinch gesture to the top-level PDF viewer
// instead of scaling the visual viewport. Returns true when handled
// (goroutine-safe).
func (p *Page) pdfPinchZoom(scaleDelta, fx, fy float64) bool {
	if !p.ShowsPDFViewer() {
		return false
	}
	if !(scaleDelta > 0) || math.IsInf(scaleDelta, 0) || math.IsNaN(fx) || math.IsNaN(fy) {
		return true
	}
	p.pdfz.mu.Lock()
	if p.pdfz.pinchScale == 0 {
		p.pdfz.pinchScale = scaleDelta
		p.pdfz.pinchX, p.pdfz.pinchY = fx, fy
		p.pdfz.mu.Unlock()
		p.post("user-interaction", p.applyPDFPinch)
	} else {
		p.pdfz.pinchScale = math.Min(math.Max(p.pdfz.pinchScale*scaleDelta, 1e-3), 1e3)
		p.pdfz.pinchX, p.pdfz.pinchY = fx, fy
		p.pdfz.mu.Unlock()
	}
	return true
}

func (p *Page) applyPDFPinch() {
	p.pdfz.mu.Lock()
	scale, fx, fy := p.pdfz.pinchScale, p.pdfz.pinchX, p.pdfz.pinchY
	p.pdfz.pinchScale = 0
	p.pdfz.mu.Unlock()
	v := p.activePDF()
	if !(scale > 0) || v == nil || v.doc == nil {
		return
	}
	dpr := p.dpr
	if !(dpr > 0) {
		dpr = 1
	}
	v.zoomByAt(scale, fx/dpr, fy/dpr)
}

// resetZoom restores the viewer's initial default fit ("auto").
func (v *pdfViewer) resetZoom() {
	v.setZoom(v.fitZoom("auto"), "auto", true)
}

// nextZoomStep returns the next zoom in pdfZoomSteps in direction dir.
func (v *pdfViewer) nextZoomStep(dir int) float64 {
	z := v.zoom
	if dir > 0 {
		next := pdfZoomSteps[len(pdfZoomSteps)-1]
		for _, s := range pdfZoomSteps {
			if s > z+1e-3 {
				return s
			}
		}
		return next
	}
	next := pdfZoomSteps[0]
	for k := len(pdfZoomSteps) - 1; k >= 0; k-- {
		if pdfZoomSteps[k] < z-1e-3 {
			return pdfZoomSteps[k]
		}
	}
	return next
}

// zoomStepAt steps zoom along pdfZoomSteps anchored around viewport CSS
// point (vx, vy).
func (v *pdfViewer) zoomStepAt(dir int, vx, vy float64) {
	next := v.nextZoomStep(dir)
	if math.Abs(next-v.zoom) < 1e-9 && v.fit == "" {
		return
	}
	v.setZoomAt(next, "", true, vx, vy, true)
}

// zoomByAt scales zoom continuously by scale anchored around viewport
// CSS point (vx, vy) (touch pinch).
func (v *pdfViewer) zoomByAt(scale, vx, vy float64) {
	next := pdfClamp(v.zoom*scale, 0.25, 5)
	if math.Abs(next-v.zoom) < 1e-9 && v.fit == "" {
		return
	}
	v.setZoomAt(next, "", true, vx, vy, true)
}

// zoomWheel handles Ctrl+wheel (and trackpad pinch) on a top-level PDF
// viewer, accumulating small deltas before stepping zoom around (vx, vy).
func (v *pdfViewer) zoomWheel(e platform.WheelEvent, vx, vy float64) {
	if v.doc == nil {
		return
	}
	dpr := v.ds.p.dpr
	if !(dpr > 0) {
		dpr = 1
	}
	dy := e.DY / dpr
	switch e.DeltaMode {
	case platform.DeltaLine:
		dy = e.DY * 40
	case platform.DeltaPage:
		dy = math.Copysign(pdfWheelZoomStep, e.DY)
	}
	if dy == 0 || math.IsNaN(dy) || math.IsInf(dy, 0) {
		return
	}
	if (v.wheelAcc < 0) != (dy < 0) {
		v.wheelAcc = 0
	}
	v.wheelAcc += dy
	if math.Abs(v.wheelAcc) < pdfWheelZoomStep {
		return
	}
	v.wheelAcc = 0
	dir := -1
	if dy < 0 {
		dir = 1
	}
	v.zoomStepAt(dir, vx, vy)
}

// setZoomAt applies z and fit, keeping either the page point under
// viewport CSS point (vx, vy) (when hasPt and over the pages pane) or
// the current page's top under the toolbar (when keepAnchor) in place.
func (v *pdfViewer) setZoomAt(z float64, fit string, keepAnchor bool, vx, vy float64, hasPt bool) {
	z = pdfClamp(z, 0.25, 5)
	if !v.bind() {
		v.zoom, v.fit = z, fit
		if v.ds.parent == nil {
			v.ds.p.pdfZoomNotify()
		}
		return
	}
	ds := v.ds
	if ds.parent == nil {
		ds.p.syncCompositorScroll()
	}
	anchorPage, anchorFracX, anchorFracY := v.currentPage(), 0.0, 0.0
	usePt := false
	if t := ds.layoutTree(); t != nil {
		if hasPt && vy >= pdfToolbarH {
			sbW := 0.0
			if v.side {
				sbW = pdfSidebarW
				if sb := ds.doc.GetElementByID("sb"); sb != nil {
					if sbBox, ok := t.BorderBox(sb); ok && sbBox.W() > 0 {
						sbW = sbBox.W()
					}
				}
			}
			if vx >= sbW {
				docX, docY := ds.scrollX+vx, ds.scrollY+vy
				p := v.pageAtY(t, docY)
				if p < len(v.pageDivs) {
					if bb, ok := t.BorderBox(v.pageDivs[p]); ok && bb.W() > 0 && bb.H() > 0 {
						anchorPage = p
						anchorFracX = (docX - bb.Min.X) / bb.W()
						anchorFracY = (docY - bb.Min.Y) / bb.H()
						usePt = true
					}
				}
			}
		}
		if !usePt && keepAnchor && anchorPage < len(v.pageDivs) {
			if bb, ok := t.BorderBox(v.pageDivs[anchorPage]); ok && bb.H() > 0 {
				anchorFracY = (ds.scrollY + pdfToolbarH - bb.Min.Y) / bb.H()
			}
		}
	}
	v.zoom, v.fit = z, fit
	for i, div := range v.pageDivs {
		g := v.geom[i]
		div.SetAttribute("style", pageStyle(g, g.W*pdfPt*z, g.H*pdfPt*z))
		layer := fmt.Sprintf("width:%.2fpx;height:%.2fpx;transform:scale(%.4f)", g.W*pdfPt, g.H*pdfPt, z)
		if t := v.textDivs[i]; t != nil {
			t.SetAttribute("style", layer)
		}
		if a := v.linkDivs[i]; a != nil {
			a.SetAttribute("style", layer)
		}
	}
	v.fm.relayout()
	if v.zoomBox != nil {
		v.zoomBox.SetValue(zoomLabel(z))
	}
	if v.ds.parent == nil {
		v.ds.p.pdfZoomNotify()
	}
	if usePt {
		if t := ds.layoutTree(); t != nil && anchorPage < len(v.pageDivs) {
			if bb, ok := t.BorderBox(v.pageDivs[anchorPage]); ok {
				ds.scrollTo(bb.Min.X+anchorFracX*bb.W()-vx, bb.Min.Y+anchorFracY*bb.H()-vy)
			}
		}
	} else if keepAnchor {
		if t := ds.layoutTree(); t != nil && anchorPage < len(v.pageDivs) {
			if bb, ok := t.BorderBox(v.pageDivs[anchorPage]); ok {
				ds.scrollTo(ds.scrollX, bb.Min.Y+anchorFracY*bb.H()-pdfToolbarH)
			}
		}
	}
	ds.p.dirty = true
}
