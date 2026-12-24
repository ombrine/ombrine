//go:build linux

package soak

import (
	"image"
	"sync"
	"time"

	"browser/platform"
	"browser/platform/headless"
)

// window is a headless platform window that records when frames are
// presented, for input-to-paint latency and frame times. Embedding
// keeps every optional interface of headless.Window (clipboard, ...).
type window struct {
	*headless.Window

	mu       sync.Mutex
	seq      uint64
	last     time.Time
	lastRect image.Rectangle
	notify   chan struct{} // closed and replaced at every present
	recOn    bool
	rec      []time.Time
	ring     [64]frame // the last presents (ring[seq%64] is the newest)
}

type frame struct {
	at   time.Time
	rect image.Rectangle
}

func newWindow(w, h int) *window {
	return &window{Window: headless.New(w, h), notify: make(chan struct{})}
}

// Present records the frame and forwards it.
func (w *window) Present(img *image.RGBA, dirty image.Rectangle) error {
	err := w.Window.Present(img, dirty)
	now := time.Now()
	w.mu.Lock()
	w.seq++
	w.last, w.lastRect = now, dirty
	w.ring[w.seq%uint64(len(w.ring))] = frame{now, dirty}
	if w.recOn && len(w.rec) < maxRecorded {
		w.rec = append(w.rec, now)
	}
	close(w.notify)
	w.notify = make(chan struct{})
	w.mu.Unlock()
	return err
}

// waitPresent waits for a frame presented after since whose dirty
// rectangle meets area (any frame when area is empty), at most timeout.
// It returns the frame's time.
func (w *window) waitPresent(since time.Time, area image.Rectangle, timeout time.Duration) (time.Time, bool) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		w.mu.Lock()
		var found time.Time
		// the earliest matching present after since among the recent ones
		for k := uint64(0); k < uint64(len(w.ring)) && k < w.seq; k++ {
			f := w.ring[(w.seq-k)%uint64(len(w.ring))]
			if !f.at.After(since) {
				break
			}
			if area.Empty() || f.rect.Overlaps(area) {
				found = f.at
			}
		}
		ch := w.notify
		w.mu.Unlock()
		if !found.IsZero() {
			return found, true
		}
		select {
		case <-ch:
		case <-deadline.C:
			return time.Time{}, false
		}
	}
}

// frames returns the number of frames presented so far.
func (w *window) frames() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seq
}

// record starts collecting the times of frames presented (until
// stopRecord); at most maxRecorded.
func (w *window) record() {
	w.mu.Lock()
	w.rec, w.recOn = w.rec[:0], true
	w.mu.Unlock()
}

const maxRecorded = 4096

// stopRecord returns the frame times collected since record.
func (w *window) stopRecord() []time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.recOn = false
	return append([]time.Time(nil), w.rec...)
}

var _ platform.Window = (*window)(nil)
