package ui

import (
	"image"
	"sync"
	"testing"

	"browser/engine"
	"browser/platform"
	"browser/platform/headless"
)

type videoLayerWin struct {
	*touchOnlyWin
	mu     sync.Mutex
	layers []platform.VideoLayer
}

func (w *videoLayerWin) SetVideoLayers(layers []platform.VideoLayer) {
	w.mu.Lock()
	w.layers = append([]platform.VideoLayer(nil), layers...)
	w.mu.Unlock()
}

func (w *videoLayerWin) got() []platform.VideoLayer {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]platform.VideoLayer(nil), w.layers...)
}

func TestUIVideoLayersOffsetTabSwitchAndLifecycle(t *testing.T) {
	sw := &syncWin{Window: headless.New(400, 800), ev: make(chan platform.Event)}
	vw := &videoLayerWin{touchOnlyWin: &touchOnlyWin{&touchWin{syncWin: sw, scale: 2, touch: true}}}
	h := &bh{t: t, win: sw, done: make(chan error, 1)}
	cfg := Config{Window: vw, Width: 400, Height: 800, Scripting: true, Quiet: true}
	started := make(chan *Browser, 1)
	go func() { h.done <- run(cfg, func(b *Browser) { started <- b }) }()
	h.b = <-started
	t.Cleanup(h.quit)

	var ch int
	h.call(func() {
		ch = h.b.ch
		t0 := h.b.cur()
		t0.mu.Lock()
		t0.vlayers = []engine.VideoLayer{{
			ID:      7,
			Dst:     image.Rect(0, 10, 400, 235),
			Clip:    image.Rect(0, 10, 400, 235),
			Visible: true,
		}}
		t0.mu.Unlock()
		h.b.syncVideoLayers()
	})
	got := vw.got()
	if len(got) != 1 || got[0].ID != 7 {
		t.Fatalf("got %+v, want layer 7", got)
	}
	if want := image.Rect(0, ch+10, 400, ch+235); got[0].Dst != want {
		t.Errorf("Dst = %v, want %v (offset by toolbar height %d)", got[0].Dst, want, ch)
	}

	// Switching to a second tab without video clears layers; switching back restores them.
	h.call(func() {
		h.b.newTab("about:blank")
		h.b.switchTab(1)
	})
	if ls := vw.got(); len(ls) != 0 {
		t.Errorf("on tab 1 without video, got %+v, want empty", ls)
	}
	h.call(func() { h.b.switchTab(0) })
	if ls := vw.got(); len(ls) != 1 || ls[0].ID != 7 {
		t.Errorf("back on tab 0, got %+v, want layer 7", ls)
	}

	// LifecycleStopped hides layers; LifecycleStarted restores them.
	h.call(func() { h.b.handleLifecycle(platform.LifecycleEvent{State: platform.LifecycleStopped}) })
	if ls := vw.got(); len(ls) != 0 {
		t.Errorf("while stopped, got %+v, want empty", ls)
	}
	h.call(func() { h.b.handleLifecycle(platform.LifecycleEvent{State: platform.LifecycleStarted}) })
	if ls := vw.got(); len(ls) != 1 || ls[0].ID != 7 {
		t.Errorf("after started, got %+v, want layer 7", ls)
	}
}
