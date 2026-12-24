package webapi

// Memory budget for Web Audio sample storage (security review 3, M4).
//
// AudioBuffers (createBuffer, new AudioBuffer, decodeAudioData results)
// and the render target an OfflineAudioContext reserves at construction
// are charged to their window and to the process before anything is
// allocated. Entries are tracked through weak pointers, so a buffer the
// page dropped stops counting once the garbage collector has reclaimed
// it; a charge that does not fit collects garbage once before failing,
// as the canvas pixel budget does (canvas.go reservePixels). Buffers
// smaller than waTrackMin are not tracked (their JS objects are bounded
// by the script heap). decodeAudioData jobs run at most
// waDecodeConcurrency at a time in the process.

import (
	"sync"
	"weak"

	"browser/internal/gctune"
	"browser/media/webaudio"
)

const (
	// waWindowBudget is the sample storage one window may hold.
	waWindowBudget = 1 << 30
	// waProcessBudget is the sample storage all windows together may hold.
	waProcessBudget = 3 << 30
	// waTrackMin is the smallest charge that is tracked.
	waTrackMin = 16 << 10
	// waDecodeConcurrency bounds concurrent decodeAudioData jobs.
	waDecodeConcurrency = 4
)

type waBudgetEntry struct {
	alive func() bool
	n     int64
	w     *waAcct
}

// waAcct is one window's share (kept apart from Window so that entries
// do not keep a closed window reachable).
type waAcct struct{ live int64 }

var (
	waBudgetMu   sync.Mutex
	waBudgetList []waBudgetEntry
	waBudgetLive int64
	waAccts      = map[*Window]*waAcct{}
	waDecodeSem  = make(chan struct{}, waDecodeConcurrency)
)

func (w *Window) waAccount() *waAcct {
	a := waAccts[w]
	if a == nil {
		a = &waAcct{}
		waAccts[w] = a
		if done := w.ctx; done != nil {
			go func() {
				<-done.Done()
				waBudgetMu.Lock()
				delete(waAccts, w)
				waBudgetMu.Unlock()
			}()
		}
	}
	return a
}

// waPruneLocked drops the entries whose object was collected.
func waPruneLocked() {
	out := waBudgetList[:0]
	for _, e := range waBudgetList {
		if e.alive() {
			out = append(out, e)
			continue
		}
		e.w.live -= e.n
		waBudgetLive -= e.n
	}
	clear(waBudgetList[len(out):])
	waBudgetList = out
}

// waFits reports whether n more bytes fit the window's and the process
// budget, collecting garbage once before giving up.
func (w *Window) waFits(n int64) bool {
	if n < waTrackMin {
		return true
	}
	if n > waWindowBudget {
		return false
	}
	fits := func() bool {
		a := w.waAccount()
		return a.live+n <= waWindowBudget && waBudgetLive+n <= waProcessBudget
	}
	waBudgetMu.Lock()
	ok := fits()
	if !ok {
		waPruneLocked()
		ok = fits()
	}
	waBudgetMu.Unlock()
	if ok {
		return true
	}
	if ran, _ := gctune.ForceGC(); !ran {
		return false
	}
	waBudgetMu.Lock()
	defer waBudgetMu.Unlock()
	waPruneLocked()
	return fits()
}

// waCharge records n bytes held by the object alive reports on.
func (w *Window) waCharge(n int64, alive func() bool) {
	if n < waTrackMin {
		return
	}
	waBudgetMu.Lock()
	a := w.waAccount()
	a.live += n
	waBudgetLive += n
	waBudgetList = append(waBudgetList, waBudgetEntry{alive: alive, n: n, w: a})
	waBudgetMu.Unlock()
}

// waBufferBytes is the storage of a channels x length buffer.
func waBufferBytes(channels, length int) int64 {
	if channels < 0 || length < 0 {
		return 0
	}
	return int64(channels) * int64(length) * 4
}

// waChargeBuffer charges an allocated buffer.
func (w *Window) waChargeBuffer(b *webaudio.Buffer) {
	if b == nil {
		return
	}
	wp := weak.Make(b)
	w.waCharge(waBufferBytes(b.Channels(), b.Length), func() bool { return wp.Value() != nil })
}
