package ui

import (
	"sync"
	"time"

	"browser/engine"
	"browser/internal/gctune"
	"browser/internal/iosenv"
	"browser/platform"
)

// Memory pressure: platform.MemoryPressureEvent (Android onTrimMemory).
//
//   - Moderate: every background tab drops its rendered pixels (the
//     tab's frame copy, its band, frame and compositor buffers) and its
//     decoded images, which are decoded and painted again when it is
//     shown; the visible tab drops cached paint and the bands away from
//     its viewport (engine.Page.TrimMemory).
//   - Critical: the background tabs are also discarded with the memory
//     saver's machinery (discard.go: their state is saved and they
//     reload when shown), whatever the memory saver setting; tabs that
//     play audio, show a dialog or hold unsaved form input are kept.
//
// Then the free heap memory goes back to the OS. Every window of the
// run is trimmed; repeated reports within pressureEvery are ignored
// unless they are more severe.

const pressureEvery = 5 * time.Second

var lastPressure struct {
	mu    sync.Mutex
	at    time.Time
	level platform.MemoryPressure
}

// pressureDue reports whether a pressure report of level at now should
// be acted on (and records it).
func pressureDue(level platform.MemoryPressure, now time.Time) bool {
	lastPressure.mu.Lock()
	defer lastPressure.mu.Unlock()
	if level <= lastPressure.level && now.Sub(lastPressure.at) < pressureEvery {
		return false
	}
	lastPressure.at, lastPressure.level = now, level
	return true
}

// handleMemoryPressure trims every window for e (UI goroutine).
func (b *Browser) handleMemoryPressure(e platform.MemoryPressureEvent) {
	if e.Level < platform.MemoryModerate || !pressureDue(e.Level, time.Now()) {
		return
	}
	critical := e.Level >= platform.MemoryCritical
	b.trimSharedCaches(critical)
	b.trimForPressure(critical)
	if b.app != nil {
		for _, w := range b.app.windows() {
			if w != b {
				w.postUser(func() { w.trimForPressure(critical) })
			}
		}
	}
	// after the pages' loops have dropped their buffers, and again once
	// the discards (a state capture on each page first) have closed
	// their pages. iOS Jetsam leaves very little time after a memory
	// warning, so release sooner there.
	firstDelay, secondDelay := time.Second, 6*time.Second
	if iosenv.Active() {
		firstDelay, secondDelay = 200*time.Millisecond, time.Second
	}
	time.AfterFunc(firstDelay, gctune.ReleaseMemory)
	if critical {
		time.AfterFunc(secondDelay, gctune.ReleaseMemory)
	}
}

// trimSharedCaches frees what no tab owns: the in-memory HTTP cache
// (half of it, or all of it when all: what the disk cache also holds is
// served from there, the rest is fetched again) and, when all, the
// compiled script cache.
func (b *Browser) trimSharedCaches(all bool) {
	if b.prof != nil {
		if c := b.prof.Cache(); c != nil {
			target := c.Size() / 2
			if all {
				target = 0
			}
			c.Trim(target)
		}
	}
	if all {
		engine.TrimSharedCaches()
	}
}

// trimForPressure trims this window's tabs (UI goroutine).
func (b *Browser) trimForPressure(critical bool) {
	cur := b.cur()
	for _, t := range b.tabs {
		if t == cur {
			t.page.TrimMemory(false)
			continue
		}
		if critical { // (the engine frees the frames: framemem.go)
			t.mu.Lock()
			t.snap = nil
			t.mu.Unlock()
		}
		t.page.TrimMemory(true)
		if critical {
			b.discardTab(t)
		}
	}
}
