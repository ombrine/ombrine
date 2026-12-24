package webapi

// Lifetime of media elements. The window lists every <video>/<audio>
// element it saw (for Window.Close, visibility, back/forward cache and
// Media Session) only weakly, and keeps an element alive itself
// ("pinned") only while it is connected to a document or has work in
// flight: playing, seeking, loading a resource, play() promises or
// timers pending, a MediaStream source. A removed element that is idle
// and that the page no longer references is collected like any other
// node, and its player (decoded frames, decoder, goroutines) is closed
// by a cleanup; the SourceBuffers of its MediaSource then return their
// memory through their own cleanup (media/mse budget.go). Without this
// a page that rotates video elements (ad players) kept every player
// until the tab closed.
//
// The player's callbacks (Notify, OpenAudio, OnPlatformNeeded) run on
// its goroutines, which are GC roots: they hold the element and its
// node only through weak pointers (newPlayer).

import (
	"runtime"
	"sync/atomic"
	"weak"

	"browser/media/pipeline"
)

// mediaRes is what the cleanup of a collected element releases. It must
// not reference the element.
type mediaRes struct {
	player atomic.Pointer[pipeline.Player]
}

func releaseMediaRes(r *mediaRes) {
	if p := r.player.Swap(nil); p != nil {
		p.Close() // safe on any goroutine; idempotent
	}
}

// track registers a new element: listed weakly, pinned, its player
// closed when it is collected.
func (st *mediaState) track(m *mediaEl) {
	if st.els == nil {
		st.els = map[weak.Pointer[mediaEl]]struct{}{}
	}
	if st.pins == nil {
		st.pins = map[*mediaEl]struct{}{}
	}
	if len(st.els) >= 2*st.pruned+64 {
		st.prune()
	}
	st.els[weak.Make(m)] = struct{}{}
	st.pins[m] = struct{}{}
	m.res = &mediaRes{}
	runtime.AddCleanup(m, releaseMediaRes, m.res)
}

// prune drops the entries of collected elements.
func (st *mediaState) prune() {
	for k := range st.els {
		if k.Value() == nil {
			delete(st.els, k)
		}
	}
	st.pruned = len(st.els)
}

// each calls fn for every live element of the window.
func (st *mediaState) each(fn func(*mediaEl)) {
	for k := range st.els {
		if m := k.Value(); m != nil {
			fn(m)
		} else {
			delete(st.els, k)
		}
	}
}

// live reports whether the window has any media element.
func (st *mediaState) live() bool { return st != nil && len(st.els) > 0 }

// needsPin reports whether the window must keep m alive whatever the
// page holds.
func (m *mediaEl) needsPin() bool {
	return m.n.IsConnected() || !m.paused || m.seeking || m.timer != 0 || m.stalledTimer != 0 ||
		len(m.pending) > 0 || !m.srcObject.IsNull() ||
		(m.ms == nil && (m.networkState == netLoading ||
			(m.player != nil && m.err == nil && m.readyState < haveEnoughData))) // fetching or decoding to canplaythrough
}

// review pins or unpins m after a state change.
func (m *mediaEl) review() {
	st := m.w.media
	if st == nil || st.pins == nil || m.w.closed { // (pins nil: closed)
		return
	}
	if m.needsPin() {
		if _, ok := st.pins[m]; !ok {
			st.pins[m] = struct{}{}
		}
	} else {
		delete(st.pins, m)
	}
}

// setPlayerRes records the element's current player for its cleanup.
func (m *mediaEl) setPlayerRes(p *pipeline.Player) {
	if m.res != nil {
		m.res.player.Store(p)
	}
}

// closePlayer closes and forgets the element's player.
func (m *mediaEl) closePlayer() {
	if m.player != nil {
		m.player.Close()
		m.player = nil
	}
	m.setPlayerRes(nil)
}
