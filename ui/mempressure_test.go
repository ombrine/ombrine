package ui

import (
	"testing"
	"time"

	"browser/platform"
)

func TestPressureDue(t *testing.T) {
	t.Cleanup(func() {
		lastPressure.mu.Lock()
		lastPressure.at, lastPressure.level = time.Time{}, 0
		lastPressure.mu.Unlock()
	})
	now := time.Now()
	if !pressureDue(platform.MemoryModerate, now) {
		t.Fatal("first report ignored")
	}
	if pressureDue(platform.MemoryModerate, now.Add(time.Second)) {
		t.Error("repeated report acted on")
	}
	if !pressureDue(platform.MemoryCritical, now.Add(2*time.Second)) {
		t.Error("more severe report ignored")
	}
	if !pressureDue(platform.MemoryModerate, now.Add(2*time.Second+pressureEvery)) {
		t.Error("report after the quiet time ignored")
	}
}

// A critical memory report discards the background tabs (not the active
// one) and drops their frames. The discard itself is checked in both
// modes; the frame trim reads the engine's own frame memory, so it is
// asserted in one process only (a tab process keeps its frames in shared
// slots, trimmed by the browser that owns them).
func TestMemoryPressureDiscards(t *testing.T) {
	t.Cleanup(func() {
		lastPressure.mu.Lock()
		lastPressure.at, lastPressure.level = time.Time{}, 0
		lastPressure.mu.Unlock()
	})
	oneProcess := !remoteTabsEnabled(false)
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/1"}, false)
	h.waitFor("p1", func() bool { return !h.b.cur().loading && tabTitle(h.b.cur()) != "New Tab" })
	var bg, active *tab
	h.on(func() { bg = h.b.cur() })
	h.openTabs(srv, 2, 1)
	h.on(func() {
		active = h.b.cur()
		h.b.handle(platform.MemoryPressureEvent{Level: platform.MemoryModerate})
	})
	h.on(func() {
		if oneProcess && tabHasFrame(bg) { // (framemem.go)
			t.Error("moderate pressure: background tab kept its frame")
		}
		if bg.x.disc != nil {
			t.Error("moderate pressure discarded a tab")
		}
		h.b.handle(platform.MemoryPressureEvent{Level: platform.MemoryCritical})
	})
	h.waitFor("discarded", func() bool { return bg.x.disc != nil })
	h.on(func() {
		if active.x.disc != nil || h.b.cur() != active {
			t.Error("active tab discarded")
		}
	})
}
