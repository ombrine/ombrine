package engine

import (
	"testing"
	"time"

	"browser/platform"
)

// A page scrolled by the compositor keeps the compositor's buffer; the
// idle trim frees it, and the next compositor scroll shows the right
// frame again.
func TestIdleCompositorBufferDropped(t *testing.T) {
	sq := scratchQuiet
	t.Cleanup(func() { scratchQuiet = sq })
	scratchQuiet = time.Hour
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", ""), fl)
	scroll := func(stripe int) {
		t.Helper()
		t0 := time.Now()
		tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 100})
		if _, ok := fl.waitProbe(t, t0, stripeColor(stripe), 5*time.Second); !ok {
			t.Fatalf("no frame at stripe %d (stats %+v)", stripe, compStatsOf(tp))
		}
		tp.idle()
	}
	scroll(1)
	had := false
	tp.do(func(d *Doc) {
		p := d.ds.p
		cp := &p.comp
		// (the compositor goroutine may still be composing a frame the
		// page no longer wants: the trim leaves its buffer alone then)
		for i := 0; ; i++ {
			cp.mu.Lock()
			if !cp.want && cp.using == nil || i > 2000 {
				break
			}
			cp.mu.Unlock()
			time.Sleep(time.Millisecond)
		}
		had = cp.buf != nil
		cp.stats.shownAt = time.Now().Add(-2 * time.Hour)
		cp.mu.Unlock()
		p.tiles.trim.last = time.Now().Add(-2 * time.Hour)
		p.trimScratch()
		cp.mu.Lock()
		if cp.buf != nil {
			t.Errorf("the compositor's buffer was kept by the idle trim (want %v, using %v, shown %v ago)", cp.want, cp.using != nil, time.Since(cp.stats.shownAt))
		}
		if cp.prev == nil {
			t.Error("the presented frame was dropped")
		}
		cp.mu.Unlock()
	})
	if !had {
		t.Logf("the compositor composed no frame of its own (stats %+v)", compStatsOf(tp))
	}
	scroll(2)
	scroll(3)
	tp.do(func(d *Doc) {
		if d.ds.p.frame == nil {
			t.Error("the idle trim dropped the loop's frame")
		}
	})
}

// Desktops keep the buffer: the scratch trim that frees it is only
// scheduled where scratchQuiet is set (mobilemem.go).
func TestIdleCompositorBufferDesktop(t *testing.T) {
	if scratchQuiet != 0 {
		t.Skip("phone budgets")
	}
	tp := newCompPage(t, stripesPage("", ""), &frameLog{})
	tp.idle()
	tp.do(func(d *Doc) {
		if d.ds.p.tiles.trim.scratchTimer {
			t.Error("a scratch trim is scheduled on a desktop")
		}
	})
}
