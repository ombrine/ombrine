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

// waCurveCharge tracks one AudioParam's live setValueCurveAtTime storage
// without exempting curves smaller than waTrackMin (a single AudioParam can
// retain up to 65,536 curves from one small Float32Array) and refunds bytes
// when curves are cancelled or pruned.
type waCurveCharge struct {
	wp     weak.Pointer[webaudio.Param]
	w      *waAcct
	n      int64
	inList bool
}

// waNodeCharge tracks a replaceable or clearable allocation owned by an
// AudioNode (AudioBufferSourceNode snapshot or WaveShaperNode curve) so its
// charge can be updated or refunded immediately while still being reclaimed if
// the node is garbage-collected.
type waNodeCharge struct {
	wp     weak.Pointer[webaudio.Node]
	w      *waAcct
	n      int64
	inList bool
}

// waAcct is one window's share (kept apart from Window so that entries
// do not keep a closed window reachable).
type waAcct struct{ live int64 }

var (
	waBudgetMu   sync.Mutex
	waBudgetList []waBudgetEntry
	waCurveList  []*waCurveCharge
	waNodeList   []*waNodeCharge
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

// waPruneLocked drops the entries whose object was collected and reconciles
// live AudioParam curve charges against pruned or collected params.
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

	outC := waCurveList[:0]
	for _, cc := range waCurveList {
		p := cc.wp.Value()
		if p == nil {
			cc.w.live -= cc.n
			waBudgetLive -= cc.n
			cc.n = 0
			cc.inList = false
			continue
		}
		cur := p.CurveBytes()
		if cur != cc.n {
			delta := cur - cc.n
			cc.w.live += delta
			waBudgetLive += delta
			cc.n = cur
		}
		if cc.n == 0 {
			cc.inList = false
			continue
		}
		outC = append(outC, cc)
	}
	clear(waCurveList[len(outC):])
	waCurveList = outC

	outN := waNodeList[:0]
	for _, nc := range waNodeList {
		if nc.wp.Value() == nil {
			nc.w.live -= nc.n
			waBudgetLive -= nc.n
			nc.n = 0
			nc.inList = false
			continue
		}
		if nc.n == 0 {
			nc.inList = false
			continue
		}
		outN = append(outN, nc)
	}
	clear(waNodeList[len(outN):])
	waNodeList = outN
}

// waFits reports whether n more bytes fit the window's and the process
// budget, collecting garbage once before giving up.
func (w *Window) waFits(n int64) bool {
	if n < waTrackMin {
		return true
	}
	return w.waFitsAll(n)
}

// waFitsAll is waFits without the waTrackMin exemption (for allocations like
// AudioParam curves where many small slices can accumulate on one host object).
func (w *Window) waFitsAll(n int64) bool {
	if n <= 0 {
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

// waSyncParamCurves updates the window/process budget charge to match h.p's
// current retained curve bytes (charging additions and refunding cancellations).
func (w *Window) waSyncParamCurves(h *audioParamHost) {
	waBudgetMu.Lock()
	defer waBudgetMu.Unlock()
	cur := h.p.CurveBytes()
	if h.curveCharge == nil {
		if cur == 0 {
			return
		}
		h.curveCharge = &waCurveCharge{wp: weak.Make(h.p), w: w.waAccount()}
	}
	cc := h.curveCharge
	if delta := cur - cc.n; delta != 0 {
		cc.n = cur
		cc.w.live += delta
		waBudgetLive += delta
	}
	if cur > 0 && !cc.inList {
		cc.inList = true
		waCurveList = append(waCurveList, cc)
	}
}

// waNodeCharged returns the currently charged byte count of nc.
func (w *Window) waNodeCharged(nc *waNodeCharge) int64 {
	if nc == nil {
		return 0
	}
	waBudgetMu.Lock()
	defer waBudgetMu.Unlock()
	return nc.n
}

// waSetNodeCharge updates or clears a mutable charge owned by node n.
func (w *Window) waSetNodeCharge(slot **waNodeCharge, n *webaudio.Node, bytes int64) {
	if bytes < waTrackMin {
		bytes = 0
	}
	waBudgetMu.Lock()
	defer waBudgetMu.Unlock()
	nc := *slot
	if nc == nil {
		if bytes == 0 {
			return
		}
		nc = &waNodeCharge{wp: weak.Make(n), w: w.waAccount()}
		*slot = nc
	}
	if delta := bytes - nc.n; delta != 0 {
		nc.n = bytes
		nc.w.live += delta
		waBudgetLive += delta
	}
	if bytes > 0 && !nc.inList {
		nc.inList = true
		waNodeList = append(waNodeList, nc)
	}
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
