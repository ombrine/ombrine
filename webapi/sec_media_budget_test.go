package webapi

import (
	"bytes"
	"image"
	stdpng "image/png"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
	"browser/imagecodec"
	"browser/media/webaudio"
)

type secTaskHost struct {
	minHost
	mu    sync.Mutex
	tasks []func()
}

func (h *secTaskHost) PostTask(_ string, fn func()) {
	h.mu.Lock()
	h.tasks = append(h.tasks, fn)
	h.mu.Unlock()
}

func (h *secTaskHost) drain(w *Window) {
	for {
		h.mu.Lock()
		if len(h.tasks) == 0 {
			h.mu.Unlock()
			w.PerformMicrotaskCheckpoint()
			return
		}
		fn := h.tasks[0]
		h.tasks = h.tasks[1:]
		h.mu.Unlock()
		fn()
		w.PerformMicrotaskCheckpoint()
	}
}

func newSecBudgetWindow(t *testing.T) (*Window, *secTaskHost) {
	t.Helper()
	d := dom.NewDocument()
	d.URL = "https://example.test/"
	h := &secTaskHost{minHost: minHost{doc: d, now: time.Now()}}
	w := NewWindow(h, Options{})
	t.Cleanup(func() { w.Close() })
	return w, h
}

func runTasksUntil(w *Window, h *secTaskHost, deadline time.Time, done func() bool) {
	for time.Now().Before(deadline) {
		h.drain(w)
		if done() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.drain(w)
}

// TestSecWebAPIImageDecoderChargesWCBudget exercises imageDecoderHost.apply()
// directly on a Window to verify decoded animation frames charge wcBudget,
// fail closed when wcBudget is full, and release on releaseAnim().
func TestSecWebAPIImageDecoderChargesWCBudget(t *testing.T) {
	w, _ := newSecBudgetWindow(t)
	b := w.wcBudget()

	anim := &imagecodec.Animation{
		Width:  128,
		Height: 128,
		Frames: []*image.RGBA{image.NewRGBA(image.Rect(0, 0, 128, 128))},
	}
	wantBytes := animBytes(anim)
	if wantBytes != 128*128*4 {
		t.Fatalf("animBytes = %d, want %d", wantBytes, 128*128*4)
	}

	makeHost := func() *imageDecoderHost {
		_, rRes, rRej := w.NewPromise()
		_, cRes, cRej := w.NewPromise()
		return &imageDecoderHost{
			w:            w,
			mime:         "image/png",
			format:       imagecodec.FormatPNG,
			tracksObj:    w.rt.NewObject(),
			readyRes:     rRes,
			readyRej:     rRej,
			completedRes: cRes,
			completedRej: cRej,
		}
	}

	h := makeHost()
	info := imagecodec.Info{Format: imagecodec.FormatPNG}
	h.apply(100, true, info, nil, anim, nil, 1)
	if h.closed {
		t.Fatalf("apply() closed decoder unexpectedly when wcBudget had room")
	}
	b.mu.Lock()
	used := b.used
	b.mu.Unlock()
	if used != wantBytes {
		t.Fatalf("wcBudget used after apply() = %d, want %d", used, wantBytes)
	}
	h.releaseAnim()
	b.mu.Lock()
	used = b.used
	b.mu.Unlock()
	if used != 0 {
		t.Fatalf("wcBudget used after releaseAnim() = %d, want 0", used)
	}

	// Fill wcBudget so another 64 KiB animation cannot fit; apply() must fail closed.
	fill := wcFrameBudget - wantBytes/2
	if !b.charge(fill) {
		t.Fatalf("failed to pre-fill wcBudget by %d", fill)
	}
	defer b.release(fill)

	h2 := makeHost()
	h2.apply(100, true, info, nil, anim, nil, 1)
	if !h2.closed {
		t.Fatalf("apply() succeeded when wcBudget had only %d bytes free (need %d)", wantBytes/2, wantBytes)
	}
	if h2.anim != nil {
		t.Fatalf("apply() retained animation after wcBudget rejection")
	}
}

// TestSecWebAPIImageDecoderAbortKeepsBusyWhileInFlight verifies abortPending
// does not clear h.busy while a decode goroutine is still running (which would
// allow concurrent DecodeAllBytes goroutines to pile up).
func TestSecWebAPIImageDecoderAbortKeepsBusyWhileInFlight(t *testing.T) {
	h := &imageDecoderHost{busy: true, gen: 1}
	h.abortPending(DOMErr("AbortError", "reset"))
	if !h.busy {
		t.Fatalf("abortPending cleared h.busy while worker was still in flight")
	}
	if h.gen != 2 {
		t.Fatalf("abortPending did not bump gen: got %d, want 2", h.gen)
	}
}

// TestSecWebAudioSetValueCurveSmallBypass verifies that curves smaller than
// waTrackMin (16 KiB) are still charged to the Web Audio memory budget so
// scheduling thousands of 4095-float curves cannot bypass waWindowBudget.
func TestSecWebAudioSetValueCurveSmallBypass(t *testing.T) {
	w, _ := newSecBudgetWindow(t)
	if _, err := w.Eval(`
		window._ctx = new AudioContext();
		window._g = _ctx.createGain();
		window._small = new Float32Array(4095); // 16380 bytes < waTrackMin (16384)
		_g.gain.setValueCurveAtTime(_small, 0, 0.1);
	`); err != nil {
		t.Fatalf("setup eval failed: %v", err)
	}

	waBudgetMu.Lock()
	live := w.waAccount().live
	waBudgetMu.Unlock()
	const want = 4095 * 4
	if live < want {
		t.Fatalf("4095-float curve (< waTrackMin) charged only %d bytes, want >= %d", live, want)
	}

	// Pre-fill the window budget leaving only 8 KiB free; another 16380-byte
	// curve must throw NotSupportedError instead of bypassing waFits.
	const leave = 8 << 10
	waBudgetMu.Lock()
	a := w.waAccount()
	pad := waWindowBudget - a.live - leave
	a.live += pad
	waBudgetLive += pad
	waBudgetMu.Unlock()
	defer func() {
		waBudgetMu.Lock()
		a.live -= pad
		waBudgetLive -= pad
		waBudgetMu.Unlock()
	}()

	got, err := w.Eval(`(function() {
		try {
			_g.gain.setValueCurveAtTime(_small, 1, 0.1);
			return 'ok';
		} catch (e) {
			return e.name;
		}
	})()`)
	if err != nil {
		t.Fatalf("eval failed: %v", err)
	}
	if s := w.toStr(got); s != "NotSupportedError" {
		t.Fatalf("setValueCurveAtTime(<16KiB) with 8KiB free returned %q, want NotSupportedError", s)
	}
}

// TestSecWebAudioSetValueCurveCancelRefund verifies that cancelling scheduled
// value curves refunds their charged bytes instead of leaking budget for the
// lifetime of the AudioParam.
func TestSecWebAudioSetValueCurveCancelRefund(t *testing.T) {
	w, _ := newSecBudgetWindow(t)
	if _, err := w.Eval(`
		window._ctx = new AudioContext();
		window._g = _ctx.createGain();
		window._big = new Float32Array(16384); // 64 KiB
		_g.gain.setValueCurveAtTime(_big, 1, 1);
	`); err != nil {
		t.Fatalf("schedule eval failed: %v", err)
	}

	waBudgetMu.Lock()
	live := w.waAccount().live
	waBudgetMu.Unlock()
	if live < 64<<10 {
		t.Fatalf("live after setValueCurveAtTime(64KiB) = %d, want >= %d", live, 64<<10)
	}

	if _, err := w.Eval(`_g.gain.cancelScheduledValues(0);`); err != nil {
		t.Fatalf("cancelScheduledValues failed: %v", err)
	}
	waBudgetMu.Lock()
	live = w.waAccount().live
	waBudgetMu.Unlock()
	if live != 0 {
		t.Fatalf("live after cancelScheduledValues(0) = %d, want 0 (budget leaked)", live)
	}

	// Repeat with cancelAndHoldAtTime dropping a future curve.
	if _, err := w.Eval(`
		_g.gain.setValueCurveAtTime(_big, 2, 1);
		_g.gain.cancelAndHoldAtTime(1);
	`); err != nil {
		t.Fatalf("cancelAndHoldAtTime eval failed: %v", err)
	}
	waBudgetMu.Lock()
	live = w.waAccount().live
	waBudgetMu.Unlock()
	if live != 0 {
		t.Fatalf("live after cancelAndHoldAtTime(1) = %d, want 0 (budget leaked)", live)
	}
}

// TestSecWebAudioBufferSourceStartBudgetAndState verifies that
// AudioBufferSourceNode.start() counts only exposed channels in its snapshot
// budget check and preserves the engine-side buffer if the budget check fails.
func TestSecWebAudioBufferSourceStartBudgetAndState(t *testing.T) {
	w, _ := newSecBudgetWindow(t)
	// 4 channels x 16384 samples = 256 KiB total, 64 KiB per channel.
	// Assign before exposing channel 0 so the initial assignment shares bh.data
	// and start() acquires the 64 KiB snapshot of only the exposed channel.
	if _, err := w.Eval(`
		window._ctx = new AudioContext();
		window._buf = _ctx.createBuffer(4, 16384, 48000);
		window._src1 = _ctx.createBufferSource();
		_src1.buffer = _buf;
		window._src2 = _ctx.createBufferSource();
		_src2.buffer = _buf;
		_buf.getChannelData(0)[0] = 0.5;
	`); err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	waBudgetMu.Lock()
	a := w.waAccount()
	// Leave 128 KiB free: enough for 1 exposed channel (64 KiB), not all 4 (256 KiB).
	pad1 := waWindowBudget - a.live - (128 << 10)
	a.live += pad1
	waBudgetLive += pad1
	waBudgetMu.Unlock()

	got1, err := w.Eval(`(function() {
		try { _src1.start(); return 'ok'; } catch (e) { return e.name; }
	})()`)
	waBudgetMu.Lock()
	a.live -= pad1
	waBudgetLive -= pad1
	waBudgetMu.Unlock()
	if err != nil {
		t.Fatalf("src1.start eval failed: %v", err)
	}
	if s := w.toStr(got1); s != "ok" {
		t.Fatalf("src1.start() with 128KiB free and 1 exposed 64KiB channel got %q, want ok (overcharged unexposed channels)", s)
	}

	// Now leave only 16 KiB free (< 64 KiB exposed channel). src2.start() must
	// throw NotSupportedError WITHOUT clearing src2's engine-side buffer.
	waBudgetMu.Lock()
	pad2 := waWindowBudget - a.live - (16 << 10)
	a.live += pad2
	waBudgetLive += pad2
	waBudgetMu.Unlock()

	got2, err := w.Eval(`(function() {
		try { _src2.start(); return 'ok'; } catch (e) { return e.name; }
	})()`)
	waBudgetMu.Lock()
	a.live -= pad2
	waBudgetLive -= pad2
	waBudgetMu.Unlock()
	if err != nil {
		t.Fatalf("src2.start eval failed: %v", err)
	}
	if s := w.toStr(got2); s != "NotSupportedError" {
		t.Fatalf("src2.start() with 16KiB free got %q, want NotSupportedError", s)
	}

	// Verify h.n still holds its buffer: SetBuffer(h.n, dummy) must fail with
	// ErrInvalidState rather than succeeding on a cleared buffer.
	src2Val, err := w.Eval(`_src2`)
	if err != nil {
		t.Fatal(err)
	}
	h2 := src2Val.Object().Host().(*audioNodeHost)
	dummy, err := webaudio.NewBuffer(1, 16, 48000)
	if err != nil {
		t.Fatal(err)
	}
	if err := webaudio.SetBuffer(h2.n, dummy); err != webaudio.ErrInvalidState {
		t.Fatalf("failed start() cleared engine-side buffer (SetBuffer returned %v, want ErrInvalidState)", err)
	}
}

// TestSecWebAudioDecodeAudioDataOversizeAsyncAndDetach verifies that
// decodeAudioData on a buffer > 256 MiB detaches the ArrayBuffer synchronously,
// invokes failure asynchronously, and rejects with the same DOMException.
func TestSecWebAudioDecodeAudioDataOversizeAsyncAndDetach(t *testing.T) {
	w, th := newSecBudgetWindow(t)
	big := make([]byte, (256<<20)+1)
	w.rt.Global().Set(w.rt, "_bigAB", w.rt.NewArrayBuffer(big).Value())

	syncRes, err := w.Eval(`(function() {
		window._cbCalledSync = false;
		window._cbErr = null;
		window._promErr = null;
		window._done = false;
		var ctx = new AudioContext();
		var inCall = true;
		var p = ctx.decodeAudioData(_bigAB, function() {}, function(err) {
			if (inCall) window._cbCalledSync = true;
			window._cbErr = err;
		});
		inCall = false;
		p.catch(function(err) {
			window._promErr = err;
			window._done = true;
		});
		return [_bigAB.byteLength, window._cbCalledSync].join(',');
	})()`)
	if err != nil {
		t.Fatalf("decodeAudioData eval failed: %v", err)
	}
	if s := w.toStr(syncRes); s != "0,false" {
		t.Fatalf("sync [byteLength, cbCalledSync] = %q, want 0,false", s)
	}

	runTasksUntil(w, th, time.Now().Add(2*time.Second), func() bool {
		v, _ := w.Eval(`window._done`)
		return v.BoolValue()
	})
	asyncRes, err := w.Eval(`[
		window._done,
		window._cbErr !== null && window._cbErr.name,
		window._promErr !== null && window._promErr.name,
		window._cbErr === window._promErr
	].join(',')`)
	if err != nil {
		t.Fatalf("async check eval failed: %v", err)
	}
	if s := w.toStr(asyncRes); s != "true,EncodingError,EncodingError,true" {
		t.Fatalf("async result = %q, want true,EncodingError,EncodingError,true", s)
	}
}

// TestSecWebAudioWaveShaperCurveBudget verifies WaveShaperNode.curve enforces
// the Web Audio memory budget and charges curves >= waTrackMin.
func TestSecWebAudioWaveShaperCurveBudget(t *testing.T) {
	w, _ := newSecBudgetWindow(t)
	if _, err := w.Eval(`
		window._ctx = new AudioContext();
		window._ws1 = _ctx.createWaveShaper();
		window._ws2 = _ctx.createWaveShaper();
		window._curve = new Float32Array(16384); // 64 KiB
		_ws1.curve = _curve;
	`); err != nil {
		t.Fatalf("ws1.curve failed: %v", err)
	}

	waBudgetMu.Lock()
	a := w.waAccount()
	live := a.live
	waBudgetMu.Unlock()
	if live < 64<<10 {
		t.Fatalf("WaveShaperNode.curve(64KiB) charged only %d bytes", live)
	}

	// Fill budget leaving 16 KiB free; ws2.curve must throw NotSupportedError.
	waBudgetMu.Lock()
	pad := waWindowBudget - a.live - (16 << 10)
	a.live += pad
	waBudgetLive += pad
	waBudgetMu.Unlock()
	defer func() {
		waBudgetMu.Lock()
		a.live -= pad
		waBudgetLive -= pad
		waBudgetMu.Unlock()
	}()

	got, err := w.Eval(`(function() {
		try { _ws2.curve = _curve; return 'ok'; } catch (e) { return e.name; }
	})()`)
	if err != nil {
		t.Fatalf("ws2.curve eval failed: %v", err)
	}
	if s := w.toStr(got); s != "NotSupportedError" {
		t.Fatalf("WaveShaperNode.curve over budget got %q, want NotSupportedError", s)
	}
}

// TestSecWebAudioBufferSourceSetterAndCtorBudget verifies that
// AudioBufferSourceNode.buffer setter and constructor options enforce and
// charge the Web Audio snapshot budget, avoid double-charging on start(),
// handle incremental channel exposure on start(), and refund on buffer = null.
func TestSecWebAudioBufferSourceSetterAndCtorBudget(t *testing.T) {
	w, _ := newSecBudgetWindow(t)
	// 4 channels x 16384 samples = 256 KiB total, 64 KiB per channel.
	// Expose channel 0 before setting buffer so snapshot() copies 64 KiB.
	if _, err := w.Eval(`
		window._ctx = new AudioContext();
		window._buf = _ctx.createBuffer(4, 16384, 48000);
		_buf.getChannelData(0)[0] = 0.5;
	`); err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	liveBytes := func() int64 {
		waBudgetMu.Lock()
		defer waBudgetMu.Unlock()
		return w.waAccount().live
	}
	const chBytes = 64 << 10
	base := liveBytes()

	// 1. Setter must charge exposed channel (64 KiB).
	if _, err := w.Eval(`window._s1 = _ctx.createBufferSource(); _s1.buffer = _buf;`); err != nil {
		t.Fatalf("s1.buffer = _buf failed: %v", err)
	}
	if got := liveBytes() - base; got != chBytes {
		t.Fatalf("s1.buffer = _buf charged %d bytes, want %d", got, chBytes)
	}

	// 2. Constructor option must charge exposed channel (64 KiB).
	if _, err := w.Eval(`window._s2 = new AudioBufferSourceNode(_ctx, { buffer: _buf });`); err != nil {
		t.Fatalf("new AudioBufferSourceNode({buffer}) failed: %v", err)
	}
	if got := liveBytes() - base; got != 2*chBytes {
		t.Fatalf("constructor {buffer} total delta = %d bytes, want %d", got, 2*chBytes)
	}

	// 3 & 4. With only 16 KiB free, both setter and constructor must throw
	// NotSupportedError without mutating state or leaking charges.
	waBudgetMu.Lock()
	a := w.waAccount()
	pad := waWindowBudget - a.live - (16 << 10)
	a.live += pad
	waBudgetLive += pad
	waBudgetMu.Unlock()

	res, err := w.Eval(`(function() {
		window._s3 = _ctx.createBufferSource();
		var e1 = 'ok', e2 = 'ok';
		try { _s3.buffer = _buf; } catch (e) { e1 = e.name; }
		try { new AudioBufferSourceNode(_ctx, { buffer: _buf }); } catch (e) { e2 = e.name; }
		return [e1, e2, _s3.buffer === null].join(',');
	})()`)
	if err != nil {
		waBudgetMu.Lock()
		a.live -= pad
		waBudgetLive -= pad
		waBudgetMu.Unlock()
		t.Fatalf("over-budget setter/ctor eval failed: %v", err)
	}
	if s := w.toStr(res); s != "NotSupportedError,NotSupportedError,true" {
		waBudgetMu.Lock()
		a.live -= pad
		waBudgetLive -= pad
		waBudgetMu.Unlock()
		t.Fatalf("over-budget setter/ctor got %q, want NotSupportedError,NotSupportedError,true", s)
	}

	// 5. s1.start() refreshes an already-charged 64 KiB snapshot -> delta 0,
	// so it succeeds even with only 16 KiB free and does not double-charge.
	start1, err := w.Eval(`(function() {
		try { _s1.start(); return 'ok'; } catch (e) { return e.name; }
	})()`)
	if err != nil {
		waBudgetMu.Lock()
		a.live -= pad
		waBudgetLive -= pad
		waBudgetMu.Unlock()
		t.Fatalf("s1.start eval failed: %v", err)
	}
	if s := w.toStr(start1); s != "ok" {
		waBudgetMu.Lock()
		a.live -= pad
		waBudgetLive -= pad
		waBudgetMu.Unlock()
		t.Fatalf("s1.start() after charged setter got %q, want ok (double-counted)", s)
	}

	// 6. Exposing channel 1 increases snapshot size to 128 KiB (+64 KiB delta).
	// With 16 KiB free, s2.start() must throw NotSupportedError and preserve s2's buffer.
	start2, err := w.Eval(`(function() {
		_buf.getChannelData(1)[0] = 0.25;
		try { _s2.start(); return 'ok'; } catch (e) { return e.name; }
	})()`)
	waBudgetMu.Lock()
	a.live -= pad
	waBudgetLive -= pad
	waBudgetMu.Unlock()
	if err != nil {
		t.Fatalf("s2.start eval failed: %v", err)
	}
	if s := w.toStr(start2); s != "NotSupportedError" {
		t.Fatalf("s2.start() with newly exposed channel over budget got %q, want NotSupportedError", s)
	}
	if got := liveBytes() - base; got != 2*chBytes {
		t.Fatalf("live delta after rejected s2.start() = %d, want %d", got, 2*chBytes)
	}
	s2Val, err := w.Eval(`_s2`)
	if err != nil {
		t.Fatal(err)
	}
	h2 := s2Val.Object().Host().(*audioNodeHost)
	dummy, err := webaudio.NewBuffer(1, 16, 48000)
	if err != nil {
		t.Fatal(err)
	}
	if err := webaudio.SetBuffer(h2.n, dummy); err != webaudio.ErrInvalidState {
		t.Fatalf("failed s2.start() cleared engine-side buffer (SetBuffer=%v, want ErrInvalidState)", err)
	}

	// Now with budget free, s2.start() succeeds and charges only the +64 KiB delta.
	if _, err := w.Eval(`_s2.start();`); err != nil {
		t.Fatalf("s2.start() with free budget failed: %v", err)
	}
	if got := liveBytes() - base; got != 3*chBytes {
		t.Fatalf("live delta after s2.start() with 2 exposed channels = %d, want %d", got, 3*chBytes)
	}

	// 7. Assigning buffer = null refunds s2's 128 KiB snapshot immediately and
	// still prevents assigning another non-null buffer (InvalidStateError).
	nullRes, err := w.Eval(`(function() {
		_s2.buffer = null;
		try { _s2.buffer = _buf; return 'ok'; } catch (e) { return e.name; }
	})()`)
	if err != nil {
		t.Fatalf("s2.buffer = null eval failed: %v", err)
	}
	if s := w.toStr(nullRes); s != "InvalidStateError" {
		t.Fatalf("s2.buffer = _buf after null got %q, want InvalidStateError", s)
	}
	if got := liveBytes() - base; got != chBytes {
		t.Fatalf("live delta after s2.buffer = null = %d, want %d (snapshot not refunded)", got, chBytes)
	}
}

// TestSecWebAudioWaveShaperCurveNullRefund verifies that setting
// WaveShaperNode.curve = null immediately refunds its charged budget bytes
// instead of leaking charges until GC.
func TestSecWebAudioWaveShaperCurveNullRefund(t *testing.T) {
	w, _ := newSecBudgetWindow(t)
	if _, err := w.Eval(`
		window._ctx = new AudioContext();
		window._ws = _ctx.createWaveShaper();
		window._curve = new Float32Array(16384); // 64 KiB
		_ws.curve = _curve;
	`); err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	liveBytes := func() int64 {
		waBudgetMu.Lock()
		defer waBudgetMu.Unlock()
		return w.waAccount().live
	}
	if got := liveBytes(); got < 64<<10 {
		t.Fatalf("WaveShaperNode.curve(64KiB) charged %d, want >= 65536", got)
	}
	if _, err := w.Eval(`_ws.curve = null;`); err != nil {
		t.Fatalf("ws.curve = null failed: %v", err)
	}
	if got := liveBytes(); got != 0 {
		t.Fatalf("live after ws.curve = null = %d, want 0 (budget leaked)", got)
	}
	if _, err := w.Eval(`
		for (var i = 0; i < 20; i++) {
			_ws.curve = _curve;
			_ws.curve = null;
		}
	`); err != nil {
		t.Fatalf("curve set/null loop failed: %v", err)
	}
	if got := liveBytes(); got != 0 {
		t.Fatalf("live after 20 curve set/null cycles = %d, want 0", got)
	}
}

// TestSecWebAPICreateImageBitmapBlobResizePrecheck verifies createImageBitmap
// on a Blob rejects excessive resize dimensions via bitmapOutPixels before
// allocating a giant RGBA buffer.
func TestSecWebAPICreateImageBitmapBlobResizePrecheck(t *testing.T) {
	w, th := newSecBudgetWindow(t)
	var pngBuf bytes.Buffer
	if err := stdpng.Encode(&pngBuf, image.NewNRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	w.rt.Global().Set(w.rt, "_pngBytes", w.rt.NewArrayBuffer(pngBuf.Bytes()).Value())
	if _, err := w.Eval(`
		window._bmRes = '';
		var blob = new Blob([_pngBytes], {type: 'image/png'});
		createImageBitmap(blob, 0, 0, 65535, 65535, {resizeWidth: 65535, resizeHeight: 65535}).then(
			function() { window._bmRes = 'ok'; },
			function(e) { window._bmRes = e.name; }
		);
	`); err != nil {
		t.Fatalf("createImageBitmap eval failed: %v", err)
	}
	runTasksUntil(w, th, time.Now().Add(3*time.Second), func() bool {
		v, _ := w.Eval(`window._bmRes !== ''`)
		return v.BoolValue()
	})
	got, err := w.Eval(`window._bmRes`)
	if err != nil {
		t.Fatal(err)
	}
	if s := w.toStr(got); !strings.EqualFold(s, "InvalidStateError") {
		t.Fatalf("createImageBitmap oversize resize got %q, want InvalidStateError", s)
	}
}
