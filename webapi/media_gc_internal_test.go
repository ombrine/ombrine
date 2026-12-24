package webapi

import (
	"runtime"
	"testing"
	"weak"

	"browser/dom"
	"browser/js"
	"browser/media/pipeline"
)

func gcWaitUntil(pred func() bool) bool {
	for i := 0; i < 60; i++ {
		if pred() {
			return true
		}
		runtime.GC()
		runtime.Gosched()
	}
	return pred()
}

func newTestMediaEl(w *Window, withPlayer bool) (*mediaEl, weak.Pointer[mediaEl], *mediaRes) {
	doc := dom.NewDocument()
	n := doc.CreateElement("audio") // disconnected
	m := &mediaEl{
		w:         w,
		n:         n,
		paused:    true,
		srcObject: js.Null,
	}
	w.media.track(m)
	if withPlayer {
		p := pipeline.New(pipeline.Config{})
		m.player = p
		m.setPlayerRes(p)
	}
	return m, weak.Make(m), m.res
}

// TestMediaGCWhiteboxPinnedBeforeCanPlayThrough verifies that a
// disconnected, paused progressive media element remains pinned after
// fetchDone() sets networkState=netIdle while its player is still
// decoding toward HAVE_ENOUGH_DATA (canplaythrough).
func TestMediaGCWhiteboxPinnedBeforeCanPlayThrough(t *testing.T) {
	w := &Window{media: &mediaState{}}

	var wm weak.Pointer[mediaEl]
	var res *mediaRes
	func() {
		m, weakM, r := newTestMediaEl(w, true)
		wm, res = weakM, r
		m.networkState = netIdle
		m.readyState = haveNothing
		m.review()
		if !m.needsPin() {
			t.Errorf("needsPin() = false before HAVE_ENOUGH_DATA, want true")
		}
		if _, ok := w.media.pins[m]; !ok {
			t.Errorf("media element was unpinned before HAVE_ENOUGH_DATA")
		}
	}()

	for i := 0; i < 5; i++ {
		runtime.GC()
		runtime.Gosched()
	}
	live := wm.Value()
	if live == nil {
		t.Fatal("disconnected paused media element was GC-collected before HAVE_ENOUGH_DATA")
	}
	if res.player.Load() == nil {
		t.Fatal("media cleanup closed player before HAVE_ENOUGH_DATA")
	}

	// Clean up the player and allow collection.
	live.readyState = haveEnoughData
	live.review()
	live.closePlayer()
	runtime.KeepAlive(w)
}

// TestMediaGCWhiteboxUnpinsAfterCanPlayThrough verifies that once a
// disconnected paused media element reaches HAVE_ENOUGH_DATA (or errors,
// or has no player as with preload="none"), needsPin() returns false so
// GC can collect it and its cleanup closes the player (no leak).
func TestMediaGCWhiteboxUnpinsAfterCanPlayThrough(t *testing.T) {
	t.Run("have_enough_data", func(t *testing.T) {
		w := &Window{media: &mediaState{}}
		var wm weak.Pointer[mediaEl]
		var res *mediaRes
		func() {
			m, weakM, r := newTestMediaEl(w, true)
			wm, res = weakM, r
			m.networkState = netIdle
			m.readyState = haveEnoughData
			m.review()
			if m.needsPin() {
				t.Errorf("needsPin() = true at HAVE_ENOUGH_DATA, want false")
			}
			if _, ok := w.media.pins[m]; ok {
				t.Errorf("media element remained pinned at HAVE_ENOUGH_DATA")
			}
		}()

		if !gcWaitUntil(func() bool { return wm.Value() == nil && res.player.Load() == nil }) {
			t.Fatalf("expected GC collection and player cleanup after HAVE_ENOUGH_DATA (live=%v player=%v)",
				wm.Value() != nil, res.player.Load() != nil)
		}
		runtime.KeepAlive(w)
	})

	t.Run("error_unpins", func(t *testing.T) {
		w := &Window{media: &mediaState{}}
		var wm weak.Pointer[mediaEl]
		var res *mediaRes
		func() {
			m, weakM, r := newTestMediaEl(w, true)
			wm, res = weakM, r
			m.networkState = netIdle
			m.readyState = haveNothing
			m.err = &mediaError{code: pipeline.ErrDecode, message: "decode"}
			m.review()
			if m.needsPin() {
				t.Errorf("needsPin() = true after error, want false")
			}
		}()

		if !gcWaitUntil(func() bool { return wm.Value() == nil && res.player.Load() == nil }) {
			t.Fatalf("expected GC collection and player cleanup on error (live=%v player=%v)",
				wm.Value() != nil, res.player.Load() != nil)
		}
		runtime.KeepAlive(w)
	})

	t.Run("preload_none_no_player", func(t *testing.T) {
		w := &Window{media: &mediaState{}}
		m, _, _ := newTestMediaEl(w, false)
		m.networkState = netIdle
		m.readyState = haveNothing
		m.review()
		if m.needsPin() {
			t.Errorf("needsPin() = true with nil player, want false")
		}
		if _, ok := w.media.pins[m]; ok {
			t.Errorf("media element with nil player should not stay pinned")
		}
		runtime.KeepAlive(w)
	})
}
