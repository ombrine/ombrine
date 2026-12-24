package ui

import (
	"image"

	"browser/engine"
	"browser/platform"
)

// Hardware video layers (Android SurfaceView punch-through).
// Each tab reports its active video layers in page-viewport device pixels
// through engine.Config.OnVideoLayers; the UI offsets them by pageOrigin,
// clips them to the page area, hides them when overlays/tab switcher/stopped
// cover the page, and forwards changes to platform.VideoLayerer.

func (b *Browser) videoLayerConfigure(t *tab, cfg *engine.Config) {
	if _, ok := b.win.(platform.VideoLayerer); !ok {
		return
	}
	cfg.OnVideoLayers = func(layers []engine.VideoLayer) {
		t.mu.Lock()
		t.vlayers = append([]engine.VideoLayer(nil), layers...)
		t.mu.Unlock()
		t.post(func(b *Browser) {
			if b.cur() == t {
				b.syncVideoLayers()
			}
		})
	}
}

func (b *Browser) syncVideoLayers() {
	vl, ok := b.win.(platform.VideoLayerer)
	if !ok {
		return
	}
	t := b.cur()
	if b.vlStopped || b.winHidden || b.tabSwitcherOpen() || t == nil || t.dialog != nil || t.print != nil {
		vl.SetVideoLayers(nil)
		return
	}
	t.mu.Lock()
	src := t.vlayers
	t.mu.Unlock()
	if len(src) == 0 {
		vl.SetVideoLayers(nil)
		return
	}
	org := b.pageOrigin()
	area := image.Rect(org.X, b.ch, b.w, b.h)
	out := make([]platform.VideoLayer, len(src))
	for i, l := range src {
		l.Dst = l.Dst.Add(org)
		l.Clip = l.Clip.Add(org).Intersect(area)
		l.Visible = l.Visible && !l.Clip.Empty() && !l.Dst.Empty()
		out[i] = l
	}
	vl.SetVideoLayers(out)
}

// videoLayerSnap makes a tab snapshot opaque over black where it has
// transparent pixels: the holes of hardware video layers, whose frames
// never reach the page, show as a black video area in the tab switcher
// instead of the card background. Only with hardware video layers.
func (b *Browser) videoLayerSnap(img *image.RGBA) {
	if _, ok := b.win.(platform.VideoLayerer); !ok || img == nil {
		return
	}
	pix := img.Pix
	for i := 3; i < len(pix); i += 4 {
		pix[i] = 0xff // premultiplied: over black keeps the color
	}
}
