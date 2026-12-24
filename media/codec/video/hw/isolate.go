package hw

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"browser/media/codec/video"
)

// Process isolation support (media helper, owner decision 2026-12-24):
// in the browser process the in-process platform backends are replaced by
// proxies of the same name that forward validated access units to the
// sandboxed media helper process (media/codec/video/hw/remote); inside the
// helper the real backends serve requests through the ordinary wrappers,
// restricted to the backend the browser chose.

// Replace registers b in place of the registered backend of the same name
// (or adds it). A later Register of that name is ignored, so the order of
// package initialisation does not matter. Call it before the first probe
// (from package init, before Install).
func Replace(b Backend) {
	regMu.Lock()
	defer regMu.Unlock()
	e := &entry{b: b, done: make(chan struct{})}
	for i, old := range backends {
		if old.b.Name() == b.Name() {
			backends[i] = e
			return
		}
	}
	backends = append(backends, e)
}

// ProbeResult is one backend's probe outcome.
type ProbeResult struct {
	Name  string
	Caps  []Capability
	Err   error
	Ready bool // false: the probe did not finish within the wait
}

// ProbeResults probes every registered backend, waiting up to wait for
// each (wait < 0: no limit). The policy is not applied.
func ProbeResults(wait time.Duration) []ProbeResult {
	regMu.Lock()
	list := append([]*entry(nil), backends...)
	regMu.Unlock()
	out := make([]ProbeResult, 0, len(list))
	for _, e := range list {
		ready := e.probe(wait)
		regMu.Lock()
		r := ProbeResult{Name: e.b.Name(), Ready: ready}
		if ready {
			r.Caps, r.Err = append([]Capability(nil), e.caps...), e.err
		}
		regMu.Unlock()
		out = append(out, r)
	}
	return out
}

// restrict filters candidates to one backend (name) and acceleration
// (AccelUnknown: any). name "" keeps everything.
func restrict(cs []candidate, name string, accel Accel) []candidate {
	if name == "" {
		return cs
	}
	out := cs[:0:0]
	for _, c := range cs {
		if c.b.Name() == name && (accel == AccelUnknown || c.cap.Accel == accel) {
			out = append(out, c)
		}
	}
	return out
}

// NewEncoderFor is NewEncoder restricted to one backend and acceleration
// (the media helper's side of a proxied encoder): no other backend is
// tried.
func NewEncoderFor(codec, backend string, accel Accel) video.Encoder {
	return &encoder{codec: codec, speed: SpeedAuto, only: backend, onlyAccel: accel}
}

// FrameAllocator provides the memory of decoded frames instead of the
// heap pools: inside the media helper, backends then write frames (VA
// readback, for instance) straight into the memory shared with the
// browser, with no extra copy.
type FrameAllocator interface {
	// Alloc returns n bytes, 64-byte aligned, and a function that frees
	// them (called at most once); ok false makes NewFrame use the heap.
	Alloc(n int) (buf []byte, free func(), ok bool)
}

var frameAlloc atomic.Pointer[FrameAllocator]

// SetFrameAllocator installs a (nil: no) frame allocator for frames
// created by NewFrame and NewFrame16 from now on.
func SetFrameAllocator(a FrameAllocator) {
	if a == nil {
		frameAlloc.Store(nil)
		return
	}
	frameAlloc.Store(&a)
}

// allocatedFrame builds a 4:2:0 frame (8-bit, or 16-bit samples for
// depth 10/12) of samples Y+U+V samples from the frame allocator, already
// charged n bytes to acct; ok false: no allocator or it declined.
func allocatedFrame(w, h, depth, samples int, n int64, acct Accountant, pts time.Duration) (*video.Frame, bool) {
	ap := frameAlloc.Load()
	if ap == nil {
		return nil, false
	}
	es := 1
	if depth > 8 {
		es = 2
	}
	buf, free, ok := (*ap).Alloc(samples * es)
	if !ok || len(buf) < samples*es || (es == 2 && uintptr(unsafe.Pointer(&buf[0]))%2 != 0) {
		if ok {
			free()
		}
		return nil, false
	}
	cw, ch := (w+1)/2, (h+1)/2
	ys, cs := w*h, cw*ch
	f := &video.Frame{Width: w, Height: h, BitDepth: depth, ChromaShiftX: 1, ChromaShiftY: 1,
		YStride: w, UVStride: cw, PTS: pts}
	if es == 1 {
		f.Y, f.U, f.V = buf[:ys:ys], buf[ys:ys+cs:ys+cs], buf[ys+cs:samples:samples]
	} else {
		b16 := unsafe.Slice((*uint16)(unsafe.Pointer(&buf[0])), samples)
		f.Y16, f.U16, f.V16 = b16[:ys:ys], b16[ys:ys+cs:ys+cs], b16[ys+cs:samples:samples]
	}
	c := &charge{n: n, acct: acct}
	var once sync.Once
	f.SetRelease(func() {
		c.refund()
		once.Do(free)
	})
	runtime.AddCleanup(f, func(c *charge) { c.refund() }, c)
	return f, true
}

// Charge charges n bytes of decoded frame memory to the accountant (the
// media helper's proxies wrap shared memory as frames without NewFrame).
// The returned function refunds it (idempotent).
func Charge(n int64) (refund func(), err error) {
	acct := currentAccountant()
	if !acct.Charge(n) {
		return nil, ErrBudget
	}
	c := &charge{n: n, acct: acct}
	return c.refund, nil
}

// ProbeWaiter is implemented by backends whose first Probe is slow (the
// media helper's proxies start a sandboxed process and probe in it).
// Decoder and encoder opens wait up to ProbeWait (at most maxProbeWait)
// for such a probe instead of ProbeTimeout, so that a stream starting
// right after browser start-up does not miss the backend; Install and
// Capabilities keep ProbeTimeout.
type ProbeWaiter interface {
	ProbeWait() time.Duration
}

const maxProbeWait = 10 * time.Second

// openProbeWait is how long an open waits for b's first probe.
func openProbeWait(b Backend) time.Duration {
	if pw, ok := b.(ProbeWaiter); ok {
		if w := min(pw.ProbeWait(), maxProbeWait); w > ProbeTimeout {
			return w
		}
	}
	return ProbeTimeout
}

// frozen holds the capability answers of ProbeWaiter backends once
// FreezeCaps ran (backend name -> capabilities; nil before). regMu.
var frozen map[string][]Capability

// FreezeCaps fixes, for the rest of the process, what the ProbeWaiter
// backends (the media helper's proxies) contribute to capability answers:
// the codec registries (canPlayType, MediaSource.isTypeSupported) and
// Capabilities (MediaCapabilities, WebCodecs). Answers then never change
// during a session, whenever the helper's probe completes; Chromium
// likewise answers from a start-up snapshot. For each such backend the
// probe's result is used if it already finished; otherwise its entry in
// snapshot (the previous run's capabilities, by backend name) if any;
// otherwise the probe is waited for, at most wait in all, and contributes
// what it found (nothing if it failed or did not finish). Only the first
// call has an effect; Install makes it, with no snapshot, once every
// probe finished, so programs that never call it get one change at most
// (from nothing to the probe's result). Codec opens use the live probe.
func FreezeCaps(snapshot map[string][]Capability, wait time.Duration) {
	// installMu: no registration from the live probe between the choice
	// below and frozen being set
	installMu.Lock()
	regMu.Lock()
	list := append([]*entry(nil), backends...)
	done := frozen != nil
	regMu.Unlock()
	if done {
		installMu.Unlock()
		return
	}
	wait = min(max(wait, 0), maxProbeWait)
	deadline := time.Now().Add(wait)
	f := map[string][]Capability{}
	for _, e := range list {
		if _, ok := e.b.(ProbeWaiter); !ok {
			continue
		}
		name := e.b.Name()
		caps, cached := snapshot[name]
		if !e.probe(0) && cached {
			f[name] = append([]Capability{}, caps...)
			continue
		}
		f[name] = []Capability{}
		if e.probe(max(time.Until(deadline), 0)) {
			regMu.Lock()
			if e.err == nil {
				f[name] = append([]Capability{}, e.caps...)
			}
			regMu.Unlock()
		}
	}
	regMu.Lock()
	if frozen == nil {
		frozen = f
	}
	regMu.Unlock()
	installMu.Unlock()
	registerReady()
}

// waitersProbed returns the ProbeWaiter backends' probe results once all
// of them finished (backend name -> capabilities; a failed probe gives an
// empty list), waiting at most wait; ok false: none registered or not all
// finished in time; wait < 0: no limit. The browser saves the result for FreezeCaps at its
// next start.
func waitersProbed(wait time.Duration) (map[string][]Capability, bool) {
	regMu.Lock()
	list := append([]*entry(nil), backends...)
	regMu.Unlock()
	deadline := time.Now().Add(wait)
	out := map[string][]Capability{}
	for _, e := range list {
		if _, ok := e.b.(ProbeWaiter); !ok {
			continue
		}
		w := wait
		if wait >= 0 {
			w = max(time.Until(deadline), 0)
		}
		if !e.probe(w) {
			return nil, false
		}
		regMu.Lock()
		caps := []Capability{}
		if e.err == nil {
			caps = append(caps, e.caps...)
		}
		out[e.b.Name()] = caps
		regMu.Unlock()
	}
	return out, len(out) > 0
}

// ProbedCaps is waitersProbed for callers outside the package: what the
// media helper's backends found on this run, to be saved (MarshalCaps)
// and passed to FreezeCaps at the next start.
func ProbedCaps(wait time.Duration) (map[string][]Capability, bool) {
	return waitersProbed(min(max(wait, 0), 4*maxProbeWait))
}

// autoFreeze runs FreezeCaps without a snapshot once every ProbeWaiter
// backend's probe finished (Install; a no-op after an earlier call).
func autoFreeze() {
	regMu.Lock()
	has := false
	for _, e := range backends {
		if _, ok := e.b.(ProbeWaiter); ok {
			has = true
		}
	}
	regMu.Unlock()
	if !has {
		return
	}
	go func() {
		waitersProbed(-1)
		FreezeCaps(nil, 0)
	}()
}

// answerCaps returns e's frozen capabilities (ok false: not frozen, use
// the live probe).
func answerCaps(e *entry) ([]Capability, bool) {
	regMu.Lock()
	defer regMu.Unlock()
	caps, ok := frozen[e.b.Name()]
	return caps, ok
}

// ErrTransient marks a backend failure that may pass: the media helper
// restarting, busy or lost, or a confused exchange with it. The decoder
// then does not rule the backend out for the stream at once: it tries it
// again at the next key frame, maxTransient times at most.
var ErrTransient = errors.New("hw: transient backend failure")

// maxTransient: rtc/pc (decodeWorker's decKeyFails, which cannot import
// hw) rebuilds a decoder after one more rejected key frame than this; keep
// decKeyFails above it when changing it.
const maxTransient = 3
