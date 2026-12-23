package engine

import (
	"runtime"
	"sync"
	"time"
)

// Process-wide admission of image decodes.
//
// Every raster image decode (on arrival, at paint time, of an animation)
// first takes a slot here, weighted by the decoder's estimated working
// memory (imagecodec.DecodeInfo: AV1 planes, grid canvases, intermediate
// copies; the resulting bitmap is charged to the page image budget as
// well). At most decodeSlots decodes run at once in the process and their
// working memory stays within decodeBytes, so a page cannot start one
// multi-megabyte decode per <img> at the same time. One page may hold at
// most decodeSlots-1 slots and half of the bytes: another tab can always
// make progress. A decode heavier than half the bytes is admitted at half
// (it then runs with little else). Waiting decodes queue per page and
// pages are served in turn. Waiting happens on worker goroutines only; the
// event loop uses tryAcquireDecode.

var (
	decodeSlots = min(max(runtime.GOMAXPROCS(0), 2), 8)
	decodeBytes = pick64(1<<30, 256<<20)
)

type decodeSched struct {
	mu     sync.Mutex
	slots  int
	bytes  int64
	queues map[*pageMem][]*decodeWaiter // waiting decodes per page, FIFO
	order  []*pageMem                   // pages with waiters, served in turn
}

var decodes decodeSched

type decodeWaiter struct {
	pm       *pageMem
	weight   int64
	ch       chan struct{} // closed when granted
	granted  bool
	canceled bool
}

// decodeTicket is a held decode slot; release returns it.
type decodeTicket struct {
	pm     *pageMem
	weight int64
	done   bool
}

func clampDecodeWeight(weight int64) int64 {
	return min(max(weight, 1), decodeBytes/2)
}

// fits reports whether a decode of weight may start for pm (s.mu held).
func (s *decodeSched) fits(pm *pageMem, weight int64) bool {
	if s.slots >= decodeSlots || pm.decSlots >= max(decodeSlots-1, 1) {
		return false
	}
	if s.slots > 0 && s.bytes+weight > decodeBytes {
		return false
	}
	return pm.decSlots == 0 || pm.decBytes+weight <= decodeBytes/2
}

func (s *decodeSched) take(pm *pageMem, weight int64) {
	s.slots++
	s.bytes += weight
	pm.decSlots++
	pm.decBytes += weight
}

// dispatch grants waiting decodes that fit, one page after the other
// (s.mu held).
func (s *decodeSched) dispatch() {
	for progress := true; progress && len(s.order) > 0 && s.slots < decodeSlots; {
		progress = false
		var keep []*pageMem
		for _, pm := range s.order {
			q := s.queues[pm]
			for len(q) > 0 && q[0].canceled {
				q = q[1:]
			}
			if len(q) > 0 && s.fits(pm, q[0].weight) {
				w := q[0]
				q = q[1:]
				s.take(pm, w.weight)
				w.granted = true
				close(w.ch)
				progress = true
			}
			if len(q) == 0 {
				delete(s.queues, pm)
				continue
			}
			s.queues[pm] = q
			keep = append(keep, pm)
		}
		s.order = keep
	}
}

// tryAcquireDecode takes a decode slot for page pm without waiting (and
// without overtaking decodes of pm that wait).
func tryAcquireDecode(pm *pageMem, weight int64) (*decodeTicket, bool) {
	weight = clampDecodeWeight(weight)
	s := &decodes
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.fits(pm, weight) {
		return nil, false
	}
	for _, w := range s.queues[pm] {
		if !w.canceled {
			return nil, false
		}
	}
	s.take(pm, weight)
	return &decodeTicket{pm: pm, weight: weight}, true
}

// forceAcquireDecode admits a decode at once, over the limits if need be:
// for decodes the event loop must finish now (estimated under
// syncDecodeMax, or canvas drawImage, which Chromium also decodes
// synchronously). It is charged like any other, so worker decodes wait
// for it.
func forceAcquireDecode(pm *pageMem, weight int64) *decodeTicket {
	weight = clampDecodeWeight(weight)
	s := &decodes
	s.mu.Lock()
	defer s.mu.Unlock()
	s.take(pm, weight)
	return &decodeTicket{pm: pm, weight: weight}
}

// acquireDecode waits for a decode slot for page pm (worker goroutines
// only). It gives up when stop reports true (polled while waiting).
func acquireDecode(pm *pageMem, weight int64, stop func() bool) (*decodeTicket, bool) {
	if stop != nil && stop() {
		return nil, false
	}
	weight = clampDecodeWeight(weight)
	s := &decodes
	s.mu.Lock()
	if len(s.queues[pm]) == 0 && s.fits(pm, weight) { // fast path
		s.take(pm, weight)
		s.mu.Unlock()
		return &decodeTicket{pm: pm, weight: weight}, true
	}
	w := &decodeWaiter{pm: pm, weight: weight, ch: make(chan struct{})}
	if s.queues == nil {
		s.queues = map[*pageMem][]*decodeWaiter{}
	}
	if len(s.queues[pm]) == 0 {
		s.order = append(s.order, pm)
	}
	s.queues[pm] = append(s.queues[pm], w)
	s.dispatch() // canceled waiters ahead may be all that blocks it
	s.mu.Unlock()
	t := time.NewTicker(100 * time.Millisecond) // re-check stop
	defer t.Stop()
	for {
		select {
		case <-w.ch:
			return &decodeTicket{pm: pm, weight: weight}, true
		case <-t.C:
		}
		if stop != nil && stop() {
			s.mu.Lock()
			if w.granted {
				s.mu.Unlock()
				(&decodeTicket{pm: pm, weight: weight}).release()
				return nil, false
			}
			w.canceled = true
			s.dispatch() // drop it, let the next ones start
			s.mu.Unlock()
			return nil, false
		}
	}
}

// release returns the slot (once; nil-safe).
func (t *decodeTicket) release() {
	if t == nil || t.done {
		return
	}
	t.done = true
	s := &decodes
	s.mu.Lock()
	s.slots--
	s.bytes -= t.weight
	t.pm.decSlots--
	t.pm.decBytes -= t.weight
	s.dispatch()
	s.mu.Unlock()
}

// decodeStats reports the decodes running in the process and their
// admitted working bytes (tests).
func decodeStats() (slots int, bytes int64) {
	s := &decodes
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.slots, s.bytes
}
