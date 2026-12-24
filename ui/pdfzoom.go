package ui

import (
	"math"

	"browser/engine"
)

// PDF viewer zoom integration (engine/pdfzoom.go): while the active tab
// shows the built-in PDF viewer, browser zoom commands zoom the PDF
// instead of the viewer UI, and the zoom menu and address-bar indicator
// reflect the PDF zoom.

// pdfZoomConfigure wires the engine's PDF zoom notifications to chrome
// and menu repaints (newEnginePage).
func (b *Browser) pdfZoomConfigure(t *tab, cfg *engine.Config) {
	cfg.OnPDFZoom = func(float64, bool) {
		t.post(func(b *Browser) {
			b.dirtyCh = true
			if b.popupOpen() {
				b.pop.dirty = true
			}
		})
	}
}

// tabZoomFactor returns t's displayed zoom relative to 100%: the PDF
// viewer's zoom while a top-level PDF is shown, else t's page zoom.
func (b *Browser) tabZoomFactor(t *tab) float64 {
	if t == nil {
		return 1
	}
	if t.page != nil {
		if z, ok := t.page.PDFZoom(); ok {
			return z
		}
	}
	if b.cfg.DPR <= 0 {
		return 1
	}
	return t.zoom / b.cfg.DPR
}

// tabZoomPercent returns t's displayed zoom as a whole percentage.
func (b *Browser) tabZoomPercent(t *tab) int {
	return int(math.Round(b.tabZoomFactor(t) * 100))
}
