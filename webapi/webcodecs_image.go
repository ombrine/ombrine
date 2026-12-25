package webapi

// WebCodecs ImageDecoder, ImageTrackList and ImageTrack, backed by
// imagecodec (PNG/APNG, JPEG, GIF, WebP, BMP, ICO, AVIF).
//
// The decoder keeps the encoded bytes (a BufferSource is copied, a
// ReadableStream is read up to wcImageMaxBytes) and decodes them off the
// JS thread with imagecodec.DecodeAllBytes, again as more stream data
// arrives while requests wait. Requests resolve in order: a frame is
// served once it is complete, a frame index past the end is a RangeError
// once all data is in, and undecodable data closes the decoder with an
// EncodingError. One track is exposed (imagecodec composes animations
// into one sequence; multi-track AVIF shows its first track). The EXIF
// orientation becomes the frames' rotation and flip.

import (
	"errors"
	"math"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"browser/imagecodec"
	"browser/js"
	"browser/media/webcodecs"
)

const (
	// wcImageMaxBytes bounds the encoded bytes an ImageDecoder buffers.
	wcImageMaxBytes = 256 << 20
	// wcImageMaxPending bounds queued decode() requests.
	wcImageMaxPending = 4096
)

// wcImageTypes maps supported MIME types to imagecodec formats.
var wcImageTypes = map[string]string{
	"image/png": imagecodec.FormatPNG, "image/apng": imagecodec.FormatPNG,
	"image/jpeg": imagecodec.FormatJPEG, "image/jpg": imagecodec.FormatJPEG, "image/pjpeg": imagecodec.FormatJPEG,
	"image/gif":  imagecodec.FormatGIF,
	"image/webp": imagecodec.FormatWebP,
	"image/bmp":  imagecodec.FormatBMP, "image/x-ms-bmp": imagecodec.FormatBMP,
	"image/x-icon": imagecodec.FormatICO, "image/vnd.microsoft.icon": imagecodec.FormatICO,
	"image/avif": imagecodec.FormatAVIF,
}

// wcParseMIME returns the lowercased essence of a MIME type string, ""
// when it is not a valid MIME type.
func wcParseMIME(s string) string {
	ess := strings.Trim(s, " \t\n\r")
	if i := strings.IndexByte(ess, ';'); i >= 0 {
		ess = strings.TrimRight(ess[:i], " \t\n\r")
	}
	slash := strings.IndexByte(ess, '/')
	if slash <= 0 || slash == len(ess)-1 {
		return ""
	}
	for i := 0; i < len(ess); i++ {
		c := ess[i]
		if i == slash {
			continue
		}
		if c <= ' ' || c >= 0x7f || strings.IndexByte("()<>@,;:\\\"/[]?={}", c) >= 0 {
			return ""
		}
	}
	return strings.ToLower(ess)
}

type imgReq struct {
	idx             int
	resolve, reject func(js.Value)
}

// imageDecoderHost is the host of an ImageDecoder.
type imageDecoderHost struct {
	w      *Window
	mime   string
	format string // imagecodec format of the type ("" unsupported)

	data     []byte // append-only
	complete bool
	closed   bool
	cancel   func() // cancels the stream read

	completedP                 *js.Object
	completedRes, completedRej func(js.Value)
	completedDone              bool
	tracksObj                  *js.Object
	readyP                     *js.Object
	readyRes, readyRej         func(js.Value)
	readyDone                  bool
	track                      *imageTrackHost
	trackObj                   *js.Object
	selected                   int // -1 none
	pending                    []*imgReq
	busy                       bool
	gen                        int
	snapN                      int // bytes the cached state was decoded from (-1 none)
	snapComplete               bool
	anim                       *imagecodec.Animation
	animCharge                 *wcAnimCharge
	animErr                    error
	orient                     int
	infoOK                     bool
}

type wcAnimCharge struct {
	b *wcBudget
	n atomic.Int64
}

func (c *wcAnimCharge) release() {
	if c == nil {
		return
	}
	if n := c.n.Swap(0); n > 0 && c.b != nil {
		c.b.release(n)
	}
}

func animBytes(a *imagecodec.Animation) int64 {
	if a == nil {
		return 0
	}
	var total int64
	for _, fr := range a.Frames {
		if fr != nil {
			total += int64(len(fr.Pix))
		}
	}
	return total
}

func (h *imageDecoderHost) releaseAnim() {
	h.anim = nil
	if h.animCharge != nil {
		h.animCharge.release()
	}
}

type imageTrackListHost struct{ d *imageDecoderHost }

type imageTrackHost struct {
	d        *imageDecoderHost
	animated bool
	frames   int
	rep      float64
}

func (w *Window) installImageDecoder() {
	const ctorPfx = "Failed to construct 'ImageDecoder': "
	const dict = "ImageDecoderInit"
	cl := w.DefineClass("ImageDecoder", "", func(c *Call) js.Value {
		c.Need(1)
		d := c.wcDict(c.Arg(0), ctorPfx, dict)
		if d == nil {
			c.TypeError("%sFailed to read the 'data' property from '%s': Required member is undefined.", ctorPfx, dict)
		}
		if x := c.wcGet(d, "colorSpaceConversion"); !x.IsUndefined() {
			c.wcEnum(x, []string{"default", "none"}, ctorPfx, "colorSpaceConversion", dict, "ColorSpaceConversion")
		}
		dataV := c.wcGet(d, "data")
		c.wcRequired(dataV, ctorPfx, "data", dict)
		var stream *js.Object
		if o := dataV.Object(); o != nil && w.isClass(o, "ReadableStream") {
			stream = o
		} else if _, isBuf, _ := w.wcBuffer(dataV); !isBuf {
			c.TypeError("%sFailed to read the 'data' property from '%s': The provided value is not of type '(AllowSharedBufferSource or ReadableStream)'.", ctorPfx, dict)
		}
		if x := c.wcGet(d, "desiredHeight"); !x.IsUndefined() {
			c.wcUL(x, ctorPfx, "desiredHeight", dict)
		}
		if x := c.wcGet(d, "desiredWidth"); !x.IsUndefined() {
			c.wcUL(x, ctorPfx, "desiredWidth", dict)
		}
		c.RT.ToBoolean(c.wcGet(d, "preferAnimation"))
		transfer := c.wcTransfer(c.wcGet(d, "transfer"), ctorPfx, dict)
		tv := c.wcGet(d, "type")
		c.wcRequired(tv, ctorPfx, "type", dict)
		typ := w.toStr(tv)
		ess := wcParseMIME(typ)
		if ess == "" {
			c.TypeError("%sImageDecoder type must be a valid MIME type.", ctorPfx)
		}
		h := &imageDecoderHost{w: w, mime: typ, format: wcImageTypes[ess], selected: -1, snapN: -1}
		if stream == nil {
			b, _, detached := w.wcBuffer(dataV)
			if detached || len(b) == 0 {
				c.TypeError("%sThe provided data is empty or detached.", ctorPfx)
			}
			if len(b) > wcImageMaxBytes {
				c.RangeError("%sThe image data is too large.", ctorPfx)
			}
			h.data = w.chunkAlloc(c, b, ctorPfx) // charged (webcodecs_data.go)
			h.complete = true
		}
		wcDetach(transfer)
		o := c.This.Object()
		o.SetHost(h)
		h.completedP, h.completedRes, h.completedRej = w.NewPromise()
		h.readyP, h.readyRes, h.readyRej = w.NewPromise()
		h.tracksObj = w.NewList(w.classes["ImageTrackList"], &imageTrackListHost{d: h}, &ListHooks{
			Length: func() int {
				if h.track != nil && h.trackObj != nil {
					return 1
				}
				return 0
			},
			Item: func(i int) js.Value {
				if i == 0 && h.track != nil && h.trackObj != nil {
					return h.trackObj.Value()
				}
				return js.Undefined
			},
		})
		if h.format == "" {
			// unsupported type: closed with NotSupportedError
			w.Post("webcodecs", func() { h.fail(DOMErr("NotSupportedError", "The provided image type ("+typ+") is not supported.")) })
			return js.Undefined
		}
		if stream != nil {
			if err := h.readStream(stream); err != nil {
				c.Throw(err)
			}
		} else {
			h.resolveCompleted()
			w.Post("webcodecs", h.work)
		}
		return js.Undefined
	}, 1)
	hd := func(c *Call) *imageDecoderHost { return HostAs[*imageDecoderHost](c) }
	cl.Getter("type", func(c *Call) js.Value { return Str(hd(c).mime) })
	cl.Getter("complete", func(c *Call) js.Value { return Bool(hd(c).complete) })
	cl.PromiseGetter("completed", func(c *Call) js.Value { return hd(c).completedP.Value() })
	cl.Getter("tracks", func(c *Call) js.Value { return hd(c).tracksObj.Value() })
	cl.PromiseMethod("decode", 0, func(c *Call) js.Value {
		const pfx = "Failed to execute 'decode' on 'ImageDecoder': "
		h := hd(c)
		idx := 0
		if d := c.wcDict(c.Arg(0), pfx, "ImageDecodeOptions"); d != nil {
			c.RT.ToBoolean(c.wcGet(d, "completeFramesOnly"))
			if x := c.wcGet(d, "frameIndex"); !x.IsUndefined() {
				idx = c.wcUL(x, pfx, "frameIndex", "ImageDecodeOptions")
			}
		}
		if h.closed {
			c.DOMError("InvalidStateError", pfx+"The decoder has been closed.")
		}
		if h.readyDone && h.selected < 0 {
			c.DOMError("InvalidStateError", pfx+"No selected track.")
		}
		if len(h.pending) >= wcImageMaxPending {
			c.DOMError("QuotaExceededError", pfx+"Too many pending decode requests.")
		}
		p, resolve, reject := w.NewPromise()
		h.pending = append(h.pending, &imgReq{idx: idx, resolve: resolve, reject: reject})
		// served in a task, as Chromium: a decode error found for an
		// earlier request rejects this one with it too
		gen := h.gen
		w.Post("webcodecs", func() {
			if gen == h.gen {
				h.serve()
			}
		})
		return p.Value()
	})
	cl.Method("reset", 0, func(c *Call) js.Value {
		h := hd(c)
		if h.closed {
			c.DOMError("InvalidStateError", "Failed to execute 'reset' on 'ImageDecoder': The decoder has been closed.")
		}
		h.abortPending(DOMErr("AbortError", "Aborted by reset."))
		return js.Undefined
	})
	cl.Method("close", 0, func(c *Call) js.Value {
		h := hd(c)
		h.fail(DOMErr("AbortError", "Aborted by close."))
		// a closed decoder reports no type and no tracks (Chromium)
		h.mime = ""
		if h.trackObj != nil {
			h.tracksObj.Delete(w.rt, "0")
		}
		h.track, h.trackObj, h.selected = nil, nil, -1
		return js.Undefined
	})
	cl.Static("isTypeSupported", 1, func(c *Call) js.Value {
		return w.wcCatch(c, func(c *Call) js.Value {
			c.Need(1)
			ess := wcParseMIME(c.Str(0))
			if ess == "" || !strings.HasPrefix(ess, "image/") {
				c.TypeError("Failed to execute 'isTypeSupported' on 'ImageDecoder': Invalid MIME type.")
			}
			return w.ResolvedPromise(Bool(wcImageTypes[ess] != ""))
		})
	})

	tl := w.DefineClass("ImageTrackList", "", nil, 0)
	ht := func(c *Call) *imageDecoderHost { return HostAs[*imageTrackListHost](c).d }
	tl.PromiseGetter("ready", func(c *Call) js.Value { return ht(c).readyP.Value() })
	tl.Getter("length", func(c *Call) js.Value {
		if ht(c).track != nil {
			return Int(1)
		}
		return Int(0)
	})
	tl.Getter("selectedIndex", func(c *Call) js.Value { return Int(ht(c).selected) })
	tl.Getter("selectedTrack", func(c *Call) js.Value {
		h := ht(c)
		if h.selected < 0 || h.trackObj == nil {
			return js.Null
		}
		return h.trackObj.Value()
	})

	tr := w.DefineClass("ImageTrack", "", nil, 0)
	htr := func(c *Call) *imageTrackHost { return HostAs[*imageTrackHost](c) }
	tr.Getter("animated", func(c *Call) js.Value { return Bool(htr(c).animated) })
	tr.Getter("frameCount", func(c *Call) js.Value { return Int(htr(c).frames) })
	tr.Getter("repetitionCount", func(c *Call) js.Value { return Num(htr(c).rep) })
	tr.Prop("selected", func(c *Call) js.Value { return Bool(htr(c).d.selected == 0) }, func(c *Call, v js.Value) {
		t := htr(c)
		h := t.d
		sel := c.RT.ToBoolean(v)
		if h.closed || sel == (h.selected == 0) {
			return
		}
		// a track change aborts pending decodes
		h.abortPending(DOMErr("AbortError", "Aborted by a track change."))
		if sel {
			h.selected = 0
		} else {
			h.selected = -1
		}
	})
}

// readStream reads a ReadableStream into the decoder (bounded).
func (h *imageDecoderHost) readStream(s *js.Object) error {
	w := h.w
	reader, err := w.rt.Call(w.wcStreamHelper(), js.Undefined, s.Value(),
		w.Func("", 1, func(c *Call) js.Value {
			if h.closed {
				return Bool(false)
			}
			b, isBuf, _ := w.wcBuffer(c.Arg(0))
			if !isBuf || len(h.data)+len(b) > wcImageMaxBytes {
				h.fail(DOMErr("EncodingError", "The image data stream is invalid or too large."))
				return Bool(false)
			}
			h.data = append(h.data, b...)
			if len(h.pending) > 0 || !h.readyDone {
				h.work()
			}
			return Bool(true)
		}).Value(),
		w.Func("", 0, func(c *Call) js.Value {
			if h.closed {
				return js.Undefined
			}
			h.complete = true
			h.resolveCompleted()
			h.work()
			return js.Undefined
		}).Value(),
		w.Func("", 1, func(c *Call) js.Value {
			h.fail(DOMErr("EncodingError", "Failed to read the image data stream."))
			return js.Undefined
		}).Value())
	if err != nil {
		return err
	}
	h.cancel = func() {
		if ro := reader.Object(); ro != nil {
			if cancel, _ := ro.Get(w.rt, "cancel"); cancel.IsCallable() {
				w.rt.Call(cancel, reader)
			}
		}
	}
	return nil
}

const wcStreamHelperSrc = `(function(s, onChunk, onDone, onErr) {
	const r = s.getReader();
	(async () => {
		try {
			for (;;) {
				const {value, done} = await r.read();
				if (done) { onDone(); return; }
				if (!onChunk(value)) { r.cancel().catch(() => {}); return; }
			}
		} catch (e) { onErr(e); }
	})();
	return r;
})`

// wcStreamHelper returns the stream reading helper (compiled per use:
// stream-fed ImageDecoders are rare).
func (w *Window) wcStreamHelper() js.Value {
	v, err := w.rt.RunScript("webapi:webcodecs-stream", wcStreamHelperSrc)
	if err != nil {
		return js.Undefined
	}
	return v
}

func (h *imageDecoderHost) resolveCompleted() {
	if !h.completedDone {
		h.completedDone = true
		h.completedRes(js.Undefined)
	}
}

// fail closes the decoder with err: pending requests, tracks.ready and
// completed (when unsettled) are rejected.
func (h *imageDecoderHost) fail(err error) {
	if h.closed {
		return
	}
	h.closed = true
	h.gen++
	h.releaseAnim()
	v := h.w.ErrorValue(err)
	for _, r := range h.pending {
		r.reject(v)
	}
	h.pending = nil
	if !h.readyDone {
		h.readyDone = true
		h.readyRej(v)
		markHandled(h.w, h.readyP)
	}
	if !h.completedDone {
		h.completedDone = true
		h.completedRej(v)
		markHandled(h.w, h.completedP)
	}
	if h.cancel != nil {
		h.cancel()
		h.cancel = nil
	}
}

// markHandled marks a rejected promise as handled (script may never read
// it; an unhandled rejection would be reported).
func markHandled(w *Window, p *js.Object) {
	if w.promiseThen.IsCallable() {
		w.rt.Call(w.promiseThen, p.Value(), js.Undefined, w.Func("", 1, func(c *Call) js.Value { return js.Undefined }).Value())
	}
}

// wcImageSem bounds concurrent ImageDecoder decode goroutines across pages.
var wcImageSem = make(chan struct{}, 4)

func (h *imageDecoderHost) abortPending(err error) {
	h.gen++
	// Do not clear h.busy here: any in-flight decode goroutine will clear it
	// on completion and re-run h.work() if needed, preventing a reset()/decode()
	// loop from spawning unbounded concurrent decodes.
	if len(h.pending) == 0 {
		return
	}
	v := h.w.ErrorValue(err)
	for _, r := range h.pending {
		r.reject(v)
	}
	h.pending = nil
}

// work decodes the current data off the JS thread when the cached state
// is out of date.
func (h *imageDecoderHost) work() {
	if h.closed || h.busy {
		return
	}
	if h.snapN == len(h.data) && h.snapComplete == h.complete {
		h.serve()
		return
	}
	h.busy = true
	gen := h.gen
	snap := h.data[:len(h.data):len(h.data)]
	complete := h.complete
	wctx := h.w.ctx
	go func() {
		select {
		case wcImageSem <- struct{}{}:
		case <-wctx.Done():
			return
		}
		defer func() { <-wcImageSem }()
		if wctx.Err() != nil {
			return
		}
		var info imagecodec.Info
		var ierr error
		var anim *imagecodec.Animation
		var aerr error
		orient := 1
		func() {
			defer func() {
				if r := recover(); r != nil {
					ierr = errors.New("image decode panic")
				}
			}()
			info, ierr = imagecodec.DecodeInfo(snap, imagecodec.Options{})
			if ierr == nil {
				anim, _, aerr = imagecodec.DecodeAllBytes(snap, imagecodec.Options{})
				if !complete && aerr != nil && info.Format == imagecodec.FormatGIF {
					// a stream cut between GIF frames: with a trailer the
					// frames so far decode cleanly (all complete)
					t := append(snap[:len(snap):len(snap)], 0x3b)
					if a2, _, err := imagecodec.DecodeAllBytes(t, imagecodec.Options{}); err == nil && a2 != nil {
						anim, aerr = a2, errGIFOpen
					}
				}
				orient = imagecodec.Orientation(snap)
			}
		}()
		if wctx.Err() != nil {
			return
		}
		h.w.Post("webcodecs", func() {
			h.busy = false
			if h.closed {
				return
			}
			if gen != h.gen {
				h.work()
				return
			}
			h.apply(len(snap), complete, info, ierr, anim, aerr, orient)
			h.work()
		})
	}()
}

func (h *imageDecoderHost) apply(n int, complete bool, info imagecodec.Info, ierr error, anim *imagecodec.Animation, aerr error, orient int) {
	h.snapN, h.snapComplete = n, complete
	if ierr != nil {
		if complete {
			h.fail(DOMErr("EncodingError", "Failed to decode the image: "+ierr.Error()))
		}
		return
	}
	if info.Format != h.format {
		h.fail(DOMErr("EncodingError", "The image data does not match the type "+h.mime+"."))
		return
	}
	h.releaseAnim()
	if n := animBytes(anim); n > 0 {
		b := h.w.wcBudget()
		if !b.charge(n) {
			h.fail(DOMErr("EncodingError", "Failed to decode the image: not enough memory."))
			return
		}
		if h.animCharge == nil {
			h.animCharge = &wcAnimCharge{b: b}
			runtime.AddCleanup(h, (*wcAnimCharge).release, h.animCharge)
		}
		h.animCharge.n.Store(n)
	}
	h.anim, h.animErr, h.orient, h.infoOK = anim, aerr, orient, true
	if h.track == nil {
		h.track = &imageTrackHost{d: h}
		h.trackObj = h.w.rt.NewHostObject(h.w.classes["ImageTrack"].JS, h.track)
		h.tracksObj.DefineDataProperty("0", h.trackObj.Value(), false, true, true)
		h.selected = 0
	}
	t := h.track
	if anim != nil {
		t.frames = h.available()
		if complete || aerr == nil || aerr == errGIFOpen {
			t.frames = len(anim.Frames)
		}
		t.animated = len(anim.Frames) > 1 || h.format == imagecodec.FormatGIF && anim.LoopCount >= 0 || !complete && h.format == imagecodec.FormatGIF
		switch {
		case !t.animated:
			t.rep = 0
		case anim.LoopCount == 0:
			t.rep = math.Inf(1)
		case anim.LoopCount > 0:
			t.rep = float64(anim.LoopCount - 1)
		default:
			t.rep = 0
		}
	} else if t.frames == 0 {
		t.frames = 1
	}
	if !h.readyDone {
		h.readyDone = true
		h.readyRes(js.Undefined)
	}
	h.serve()
}

// errGIFOpen marks a GIF stream whose frames so far are all complete
// (no trailer yet).
var errGIFOpen = errors.New("gif stream open")

// available is the number of complete frames in the cached state.
func (h *imageDecoderHost) available() int {
	if h.anim == nil {
		return 0
	}
	n := len(h.anim.Frames)
	if h.animErr != nil && h.animErr != errGIFOpen && !h.snapComplete && n > 0 {
		n-- // the last frame may be partial
	}
	return n
}

// serve resolves waiting requests in order from the cached state.
func (h *imageDecoderHost) serve() {
	for len(h.pending) > 0 && !h.closed {
		if h.snapN != len(h.data) || h.snapComplete != h.complete {
			h.work()
			return
		}
		if !h.infoOK {
			// the data so far does not decode: wait for more (apply
			// fails the decoder once the data is complete); calling
			// work here recursed without bound (work serves when the
			// snapshot is current)
			return
		}
		r := h.pending[0]
		if h.selected < 0 {
			h.pending = h.pending[1:]
			r.reject(h.w.ErrorValue(DOMErr("InvalidStateError", "No selected track.")))
			continue
		}
		avail := h.available()
		if h.snapComplete && h.animErr != nil && (r.idx >= avail || errors.Is(h.animErr, imagecodec.ErrTruncated) && r.idx >= avail-1) {
			h.fail(DOMErr("EncodingError", "Failed to decode the image: "+h.animErr.Error()))
			return
		}
		if r.idx >= avail {
			if !h.snapComplete {
				return // wait for more data
			}
			h.pending = h.pending[1:]
			r.reject(h.w.ErrorValue(RangeErr("Frame index %d is out of range (%d frames).", r.idx, avail)))
			continue
		}
		h.pending = h.pending[1:]
		v, err := h.frameValue(r.idx)
		if err != nil {
			r.reject(h.w.ErrorValue(err))
			continue
		}
		res := h.w.rt.NewObject()
		res.Set(h.w.rt, "image", v)
		res.Set(h.w.rt, "complete", Bool(true))
		r.resolve(res.Value())
	}
}

// wcExifOrientation maps an EXIF orientation to VideoFrame rotation and
// flip (rotation first, then a horizontal flip).
func wcExifOrientation(o int) (int, bool) {
	switch o {
	case 2:
		return 0, true
	case 3:
		return 180, false
	case 4:
		return 180, true
	case 5:
		return 90, true
	case 6:
		return 90, false
	case 7:
		return 270, true
	case 8:
		return 270, false
	}
	return 0, false
}

func (h *imageDecoderHost) frameValue(i int) (js.Value, error) {
	img := h.anim.Frames[i]
	f := webcodecs.FrameFromImage(img, false)
	if f == nil {
		return js.Undefined, DOMErr("EncodingError", "Failed to convert the decoded image.")
	}
	if !h.w.chargeFrame(f) {
		return js.Undefined, DOMErr("QuotaExceededError", "Insufficient resources to allocate the VideoFrame.")
	}
	var ts int64
	for k := 0; k < i && k < len(h.anim.Delays); k++ {
		ts += int64(h.anim.Delays[k] / time.Microsecond)
	}
	rot, flip := wcExifOrientation(h.orient)
	vis := webcodecs.Rect{W: f.CodedWidth, H: f.CodedHeight}
	m := wcFrameMeta{vis: vis, dispW: vis.W, dispH: vis.H, ts: ts, rotation: rot, flip: flip}
	if rot == 90 || rot == 270 {
		m.dispW, m.dispH = vis.H, vis.W
	}
	if h.track != nil && h.track.animated && i < len(h.anim.Delays) {
		m.dur, m.hasDur = int64(h.anim.Delays[i]/time.Microsecond), true
	}
	return h.w.newVideoFrame(f, m), nil
}
