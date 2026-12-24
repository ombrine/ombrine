package webapi

// WebCodecs (https://w3c.github.io/webcodecs/): VideoDecoder,
// VideoEncoder, AudioDecoder, AudioEncoder, EncodedVideoChunk,
// EncodedAudioChunk, VideoFrame, AudioData, VideoColorSpace,
// ImageDecoder, ImageTrackList and ImageTrack, in windows and dedicated
// workers. The codecs and ImageDecoder are [SecureContext]; the data
// types are exposed everywhere, as in Chromium. The Go side (codec
// strings, support answers, frame layouts and conversions, the codec
// drivers) is media/webcodecs.
//
// Files: webcodecs.go (install, shared conversions, memory budget),
// webcodecs_frame.go (VideoFrame, VideoColorSpace, canvas wiring,
// cloning and transfer), webcodecs_data.go (EncodedVideoChunk,
// EncodedAudioChunk, AudioData), webcodecs_codec.go (the codecs' control
// message queue and the four codec interfaces), webcodecs_image.go
// (ImageDecoder).
//
// Budgets: decoded and constructed frames and AudioData are charged to a
// per-page budget (wcFrameBudget bytes; the page's windows and workers
// share it). A VideoFrame that script drops without close() is released
// when the garbage collector reclaims it, with Chromium's console warning
// (at most once per wcWarnInterval). Codec control queues are bounded
// (wcMaxQueue messages, wcMaxQueueBytes chunk bytes); past them the codec
// is closed with a QuotaExceededError, as Chromium does when it reclaims a
// codec. The payload copies of script-built EncodedVideoChunk and
// EncodedAudioChunk objects and of ImageDecoder buffer data are charged
// to the page's network budget like script-built Blob bytes (chunkAlloc,
// webcodecs_data.go): past it the constructor throws QuotaExceededError.

import (
	"math"
	"runtime"
	"strings"
	"sync"
	"time"
	"weak"

	"browser/internal/gctune"
	"browser/js"
	"browser/media/webcodecs"
)

const (
	// wcFrameBudget bounds the bytes of live VideoFrame and AudioData
	// resources of one page.
	wcFrameBudget = 1 << 30
	// wcWarnInterval rate-limits the unclosed-frame warning.
	wcWarnInterval = 10 * time.Second
)

// wcBudget is the per-page memory budget of WebCodecs resources
// (goroutine-safe: releases come from cleanups and workers).
type wcBudget struct {
	mu       sync.Mutex
	used     int64
	lastWarn time.Time // last unclosed-frame warning (webcodecs_frame.go)
}

// wcBudgets maps a page's netBudget (shared by its windows and workers)
// to its WebCodecs budget.
var wcBudgets sync.Map // weak.Pointer[netBudget] -> *wcBudget

func (w *Window) wcBudget() *wcBudget {
	nb := w.netBudget()
	k := weak.Make(nb)
	if b, ok := wcBudgets.Load(k); ok {
		return b.(*wcBudget)
	}
	b, loaded := wcBudgets.LoadOrStore(k, &wcBudget{})
	if !loaded {
		// the entry goes when the page's netBudget is collected
		runtime.AddCleanup(nb, func(k weak.Pointer[netBudget]) { wcBudgets.Delete(k) }, k)
	}
	return b.(*wcBudget)
}

// charge reserves n bytes; when the budget is exhausted it collects
// garbage once (unclosed frames that script dropped are released by
// their cleanups) and tries again.
func (b *wcBudget) charge(n int64) bool {
	if n <= 0 {
		return true
	}
	for try := 0; try < 3; try++ {
		b.mu.Lock()
		if b.used+n <= wcFrameBudget {
			b.used += n
			b.mu.Unlock()
			return true
		}
		b.mu.Unlock()
		if try == 0 {
			if ran, _ := gctune.ForceGC(); !ran {
				return false
			}
		}
		// cleanups run on their own goroutine after the collection
		time.Sleep(time.Duration(try+1) * 5 * time.Millisecond)
	}
	return false
}

func (b *wcBudget) release(n int64) {
	b.mu.Lock()
	b.used = max(0, b.used-n)
	b.mu.Unlock()
}

// chargeFrame charges a new frame resource to the page and arranges the
// release when its last reference goes. false: over budget (the frame is
// released).
func (w *Window) chargeFrame(f *webcodecs.Frame) bool {
	b := w.wcBudget()
	n := f.Bytes()
	if !b.charge(n) {
		f.Unref()
		return false
	}
	f.SetOnFree(func() { b.release(n) })
	return true
}

// ---------------------------------------------------------------------------
// Install

func (w *Window) installWebCodecs() {
	if w.classes["VideoFrame"] != nil {
		return
	}
	// [Exposed=(Window,DedicatedWorker)]
	if w.classes["ServiceWorkerGlobalScope"] != nil || w.classes["SharedWorkerGlobalScope"] != nil {
		return
	}
	w.installVideoColorSpace()
	w.installVideoFrame()
	w.installEncodedChunks()
	w.installAudioData()
	w.registerWebCodecsClones()
	if !w.secureContext() {
		return
	}
	w.installWebCodecsCodecs()
	w.installImageDecoder()
}

// ---------------------------------------------------------------------------
// Conversions shared by the WebCodecs bindings

// wcDict converts a dictionary argument: nil for undefined/null, a
// TypeError for other non-objects.
func (c *Call) wcDict(v js.Value, ctx, typ string) *js.Object {
	if v.IsNullish() {
		return nil
	}
	o := v.Object()
	if o == nil {
		c.TypeError("%sThe provided value is not of type '%s'.", ctx, typ)
	}
	return o
}

// wcGet reads a dictionary member (undefined when the dictionary is nil).
func (c *Call) wcGet(o *js.Object, key string) js.Value {
	if o == nil {
		return js.Undefined
	}
	return c.Get(o, key)
}

// wcRequired throws the WebIDL TypeError for a missing required member.
func (c *Call) wcRequired(v js.Value, ctx, member, dict string) {
	if v.IsUndefined() {
		c.TypeError("%sFailed to read the '%s' property from '%s': Required member is undefined.", ctx, member, dict)
	}
}

// wcInt converts v with [EnforceRange] to an integer in [lo, hi].
func (c *Call) wcInt(v js.Value, lo, hi float64, ctx, member, dict, typ string) int64 {
	f := c.W.toNum(v)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		c.TypeError("%sFailed to read the '%s' property from '%s': Value is not of type '%s'.", ctx, member, dict, typ)
	}
	f = math.Trunc(f)
	if f < lo || f > hi {
		c.TypeError("%sFailed to read the '%s' property from '%s': Value is outside the '%s' value range.", ctx, member, dict, typ)
	}
	return int64(f)
}

// wcUL is [EnforceRange] unsigned long.
func (c *Call) wcUL(v js.Value, ctx, member, dict string) int {
	return int(c.wcInt(v, 0, math.MaxUint32, ctx, member, dict, "unsigned long"))
}

// wcLL is [EnforceRange] long long (within the safe integer range).
func (c *Call) wcLL(v js.Value, ctx, member, dict string) int64 {
	return c.wcInt(v, -(1<<53 - 1), 1<<53-1, ctx, member, dict, "long long")
}

// wcULL is [EnforceRange] unsigned long long.
func (c *Call) wcULL(v js.Value, ctx, member, dict string) int64 {
	return c.wcInt(v, 0, 1<<53-1, ctx, member, dict, "unsigned long long")
}

// wcDouble is a restricted double member.
func (c *Call) wcDouble(v js.Value, ctx, member, dict string) float64 {
	f := c.W.toNum(v)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		c.TypeError("%sFailed to read the '%s' property from '%s': The provided double value is non-finite.", ctx, member, dict)
	}
	return f
}

// wcEnum converts an enum member.
func (c *Call) wcEnum(v js.Value, values []string, ctx, member, dict, enum string) string {
	s := c.W.toStr(v)
	for _, x := range values {
		if x == s {
			return s
		}
	}
	c.TypeError("%sFailed to read the '%s' property from '%s': The provided value '%s' is not a valid enum value of type %s.", ctx, member, dict, s, enum)
	return ""
}

// wcBuffer returns the bytes of an AllowSharedBufferSource (ArrayBuffer,
// SharedArrayBuffer or a view); isBuf is false for other values and
// detached reports a detached buffer (no bytes). The slice aliases the
// buffer: copy before script runs again.
func (w *Window) wcBuffer(v js.Value) (b []byte, isBuf, detached bool) {
	o := v.Object()
	if o == nil {
		return nil, false, false
	}
	if b, ok := o.BufferSourceBytes(); ok {
		return b, true, false
	}
	if w.IsBufferSource(v) {
		return nil, true, true
	}
	return nil, false, false
}

// wcTransfer converts a "transfer" member (sequence<ArrayBuffer>) and
// checks it: duplicates and detached buffers are DataCloneErrors. The
// buffers are detached by wcDetach once the object is built.
func (c *Call) wcTransfer(v js.Value, ctx, dict string) []*js.Object {
	if v.IsUndefined() {
		return nil
	}
	var out []*js.Object
	c.iterate(v, 1024, func(x js.Value) {
		o := x.Object()
		if r, err := c.W.callHelper("isArrayBuffer", x); o == nil || err != nil || !r.BoolValue() {
			c.TypeError("%sFailed to read the 'transfer' property from '%s': Failed to convert value to 'ArrayBuffer'.", ctx, dict)
		}
		out = append(out, o)
	})
	for i, o := range out {
		for _, p := range out[:i] {
			if p == o {
				c.DOMError("DataCloneError", ctx+"Duplicate ArrayBuffer in the transfer list.")
			}
		}
		if _, ok := o.ArrayBufferBytes(); !ok {
			c.DOMError("DataCloneError", ctx+"ArrayBuffer in the transfer list is detached.")
		}
		if o.IsHostArrayBuffer() {
			c.DOMError("DataCloneError", ctx+"ArrayBuffer in the transfer list is not detachable.")
		}
	}
	return out
}

// wcDetach detaches transferred buffers (the object holds a copy).
func wcDetach(list []*js.Object) {
	for _, o := range list {
		o.DetachArrayBuffer()
	}
}

// wcRectInit converts a DOMRectInit member to integer coordinates; nil
// when absent. Chromium requires the members to be finite; fractional
// values are truncated toward zero after the bounds checks of the
// caller.
func (c *Call) wcRectInit(v js.Value, ctx, member, dict string) *webcodecs.Rect {
	if v.IsUndefined() {
		return nil
	}
	o := c.wcDict(v, ctx, "DOMRectInit")
	get := func(k string) float64 {
		x := c.wcGet(o, k)
		if x.IsUndefined() {
			return 0
		}
		f := c.W.toNum(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("%sFailed to read the '%s' property from '%s': The provided double value is non-finite.", ctx, member, dict)
		}
		return f
	}
	// DOMRectInit members in lexicographic order
	h, wd, x, y := get("height"), get("width"), get("x"), get("y")
	if x < 0 || y < 0 || wd < 0 || h < 0 || x+wd > 1<<31 || y+h > 1<<31 {
		c.TypeError("%sInvalid %s.", ctx, member)
	}
	if x != math.Trunc(x) || y != math.Trunc(y) || wd != math.Trunc(wd) || h != math.Trunc(h) {
		c.TypeError("%s%s must be integral.", ctx, member)
	}
	return &webcodecs.Rect{X: int(x), Y: int(y), W: int(wd), H: int(h)}
}

// wcLayout converts a sequence<PlaneLayout> member.
func (c *Call) wcLayout(v js.Value, ctx, dict string) []webcodecs.PlaneLayout {
	if v.IsUndefined() {
		return nil
	}
	out := []webcodecs.PlaneLayout{}
	c.iterate(v, 16, func(x js.Value) {
		o := c.wcDict(x, ctx, "PlaneLayout")
		ov, sv := c.wcGet(o, "offset"), c.wcGet(o, "stride")
		c.wcRequired(ov, ctx, "offset", "PlaneLayout")
		off := c.wcUL(ov, ctx, "offset", "PlaneLayout")
		c.wcRequired(sv, ctx, "stride", "PlaneLayout")
		st := c.wcUL(sv, ctx, "stride", "PlaneLayout")
		out = append(out, webcodecs.PlaneLayout{Offset: off, Stride: st})
	})
	return out
}

// wcLayoutValue converts plane layouts to a JS array of PlaneLayout
// dictionaries.
func (w *Window) wcLayoutValue(l []webcodecs.PlaneLayout) js.Value {
	vals := make([]js.Value, len(l))
	for i, p := range l {
		o := w.rt.NewObject()
		o.Set(w.rt, "offset", Int(p.Offset))
		o.Set(w.rt, "stride", Int(p.Stride))
		vals[i] = o.Value()
	}
	return w.rt.NewArray(vals...).Value()
}

// wcRotation parses a rotation member: the nearest multiple of 90
// (ties towards +infinity), normalized into [0, 360).
func wcRotation(r float64) int {
	// reduce first: math.Mod is exact, r/90 is not for large r
	m := math.Mod(r, 360)
	if m < 0 {
		m += 360
	}
	a := math.Floor(m/90+0.5) * 90
	if a >= 360 {
		a -= 360
	}
	return int(a)
}

// wcCodecString validates a codec member: missing or empty (after
// stripping ASCII whitespace) is a TypeError.
func (c *Call) wcCodecString(o *js.Object, ctx, dict string) string {
	v := c.wcGet(o, "codec")
	c.wcRequired(v, ctx, "codec", dict)
	s := c.W.toStr(v)
	if strings.Trim(s, " \t\n\f\r") == "" {
		c.TypeError("%sInvalid codec; codec is required.", ctx)
	}
	return s
}

// wcErrValue makes the DOMException value of a codec error.
func (w *Window) wcErrValue(name, msg string) js.Value { return w.newDOMException(name, msg) }
