package webapi

// WebCodecs VideoDecoder, AudioDecoder, VideoEncoder and AudioEncoder.
//
// Each codec has a control message queue on the JS thread (configure,
// decode/encode, flush), processed in a task so that decodeQueueSize /
// encodeQueueSize count the requests not yet handed to the codec. Up to
// wcMaxInflight messages are handed at a time to the codec's
// webcodecs.Worker (one goroutine, only while there is work), which runs
// the media/webcodecs driver; results come back with Window.Post. Reset
// and close bump a generation counter so results of earlier work are
// dropped (their frames released). The queue is bounded: past
// wcMaxQueue messages or wcMaxQueueBytes of chunk data the codec is
// closed with a QuotaExceededError.

import (
	"errors"
	"math"
	"time"

	"browser/dom"
	"browser/js"
	"browser/media"
	"browser/media/webcodecs"
)

const (
	wcMaxInflight   = 4
	wcMaxQueue      = 4096
	wcMaxQueueBytes = 256 << 20
)

type wcKind int

const (
	wcVideoDecoder wcKind = iota
	wcAudioDecoder
	wcVideoEncoder
	wcAudioEncoder
)

func (k wcKind) String() string {
	return [...]string{"VideoDecoder", "AudioDecoder", "VideoEncoder", "AudioEncoder"}[k]
}

const (
	wcUnconfigured = "unconfigured"
	wcConfigured   = "configured"
	wcClosed       = "closed"
)

// wcMsg is a control message: job runs on the worker and returns the
// completion, run on the JS thread with stale=true when the codec was
// reset or closed meanwhile (to release what the job produced).
type wcMsg struct {
	counted bool // decode/encode: counts in the queue size
	bytes   int
	job     func() func(stale bool)
	drop    func() // releases the message's resources if never run
}

type wcFlush struct {
	resolve, reject func(js.Value)
}

// wcCodec is the host of the four codec interfaces.
type wcCodec struct {
	Target
	w     *Window
	obj   *js.Object
	kind  wcKind
	state string

	output, onError *js.Object

	queueSize        int
	queueBytes       int
	dequeueScheduled bool
	keyRequired      bool
	gen              uint64
	msgs             []wcMsg
	inflight         int
	processScheduled bool
	flushes          map[*wcFlush]bool
	worker           *webcodecs.Worker

	// driver state, used on the worker only
	vdec *webcodecs.VideoDecoder
	adec *webcodecs.AudioDecoder
	venc *webcodecs.VideoEncoder
	aenc *webcodecs.AudioEncoder

	// JS-thread copies of the active configuration
	vdCfg *wcVDecConfig
	adCfg *wcADecConfig
	veCfg *wcVEncConfig
	aeCfg *wcAEncConfig
	// encoder output state
	veOrient    bool // rotation/flip of the first frame recorded
	veRotation  int
	veFlip      bool
	aeSentFirst bool
}

func (c *wcCodec) pfx(method string) string {
	return "Failed to execute '" + method + "' on '" + c.kind.String() + "': "
}

// scheduleDequeue fires one "dequeue" event in a task (coalesced).
func (c *wcCodec) scheduleDequeue() {
	if c.dequeueScheduled {
		return
	}
	c.dequeueScheduled = true
	c.w.Post("webcodecs", func() {
		c.dequeueScheduled = false
		c.w.FireEvent(c, "dequeue", false, false)
	})
}

// enqueue adds a control message and schedules processing. It reports
// false (after closing the codec) when the queue bounds are exceeded.
func (c *wcCodec) enqueue(m wcMsg) bool {
	if len(c.msgs) >= wcMaxQueue || c.queueBytes+m.bytes > wcMaxQueueBytes {
		if m.drop != nil {
			m.drop()
		}
		c.closeWith(DOMErr("QuotaExceededError", "Codec reclaimed due to insufficient resources: too many queued requests."))
		return false
	}
	if m.counted {
		c.queueSize++
	}
	c.queueBytes += m.bytes
	c.msgs = append(c.msgs, m)
	if !c.processScheduled {
		c.processScheduled = true
		c.w.Post("webcodecs", c.process)
	}
	return true
}

// process hands queued messages to the worker while it is not saturated.
func (c *wcCodec) process() {
	c.processScheduled = false
	for len(c.msgs) > 0 && c.inflight < wcMaxInflight && c.state != wcClosed {
		m := c.msgs[0]
		c.msgs[0] = wcMsg{}
		c.msgs = c.msgs[1:]
		c.queueBytes -= m.bytes
		if m.counted {
			c.queueSize--
			c.scheduleDequeue()
		}
		gen := c.gen
		c.inflight++
		job := m.job
		ok := c.worker.Do(func() {
			done := job()
			c.w.Post("webcodecs", func() {
				c.inflight--
				stale := c.gen != gen || c.state == wcClosed
				if done != nil {
					done(stale)
				}
				c.process()
			})
		})
		if !ok {
			c.inflight--
			if m.drop != nil {
				m.drop()
			}
		}
	}
	if len(c.msgs) == 0 {
		c.msgs = nil
	}
}

// reset is "Reset <codec>" with the exception pending flushes are
// rejected with.
func (c *wcCodec) reset(exc error) {
	c.state = wcUnconfigured
	c.gen++
	for _, m := range c.msgs {
		if m.drop != nil {
			m.drop()
		}
	}
	c.msgs = nil
	c.queueBytes = 0
	if c.queueSize > 0 {
		c.queueSize = 0
		c.scheduleDequeue()
	}
	if len(c.flushes) > 0 {
		v := c.w.ErrorValue(exc)
		for f := range c.flushes {
			f.reject(v)
		}
		clear(c.flushes)
	}
	c.vdCfg, c.adCfg, c.veCfg, c.aeCfg = nil, nil, nil, nil
	// drop driver state in order with the jobs already handed over
	c.worker.Do(func() {
		if c.vdec != nil {
			c.vdec.Reset()
		}
		if c.aenc != nil {
			c.aenc.Reset()
		}
		if c.adec != nil {
			c.adec.Flush()
		}
	})
}

// closeWith is "Close <codec>": reset, release the codec, and report
// errors other than AbortError to the error callback.
func (c *wcCodec) closeWith(exc error) {
	if c.state == wcClosed {
		return
	}
	c.reset(exc)
	c.state = wcClosed
	c.worker.Close(func() {
		if c.vdec != nil {
			c.vdec.Close()
		}
		if c.adec != nil {
			c.adec.Close()
		}
		if c.venc != nil {
			c.venc.Close()
		}
		if c.aenc != nil {
			c.aenc.Close()
		}
	})
	var de *dom.DOMException
	if errors.As(exc, &de) && de.Name == "AbortError" {
		return
	}
	c.w.callCallback(c.onError, c.w.ErrorValue(exc))
}

// flush queues a flush message: run on the worker, then resolve after
// its outputs.
func (c *wcCodec) flush(run func() func(stale bool)) js.Value {
	if c.state != wcConfigured {
		return c.w.RejectedPromise(DOMErr("InvalidStateError", c.pfx("flush")+"Cannot call 'flush' on a "+c.state+" codec."))
	}
	c.keyRequired = true
	p, resolve, reject := c.w.NewPromise()
	f := &wcFlush{resolve: resolve, reject: reject}
	if c.flushes == nil {
		c.flushes = map[*wcFlush]bool{}
	}
	c.flushes[f] = true
	c.enqueue(wcMsg{job: func() func(bool) {
		var done func(bool)
		if run != nil {
			done = run()
		}
		return func(stale bool) {
			if done != nil {
				done(stale)
			}
			if !stale && c.flushes[f] {
				delete(c.flushes, f)
				f.resolve(js.Undefined)
			}
		}
	}})
	return p.Value()
}

// fail closes the codec from a job completion (when not stale).
func (c *wcCodec) fail(err error) {
	switch {
	case errors.Is(err, webcodecs.ErrConfig):
		c.closeWith(DOMErr("NotSupportedError", "Unsupported configuration: "+err.Error()))
	default:
		c.closeWith(DOMErr("EncodingError", err.Error()))
	}
}

// ---------------------------------------------------------------------------
// Install

func (w *Window) installWebCodecsCodecs() {
	for k := wcVideoDecoder; k <= wcAudioEncoder; k++ {
		w.installCodec(k)
	}
}

func (w *Window) installCodec(kind wcKind) {
	name := kind.String()
	ctorPfx := "Failed to construct '" + name + "': "
	initDict := name + "Init"
	cl := w.DefineClass(name, "EventTarget", func(c *Call) js.Value {
		c.Need(1)
		d := c.wcDict(c.Arg(0), ctorPfx, initDict)
		fn := func(k string) *js.Object {
			v := c.wcGet(d, k)
			c.wcRequired(v, ctorPfx, k, initDict)
			o := v.Object()
			if o == nil || !v.IsCallable() {
				c.TypeError("%sFailed to read the '%s' property from '%s': The provided callback is not a function.", ctorPfx, k, initDict)
			}
			return o
		}
		if d == nil {
			c.TypeError("%sFailed to read the 'error' property from '%s': Required member is undefined.", ctorPfx, initDict)
		}
		errFn := fn("error")
		outFn := fn("output")
		h := &wcCodec{w: w, obj: c.This.Object(), kind: kind, state: wcUnconfigured, output: outFn, onError: errFn,
			keyRequired: true, worker: &webcodecs.Worker{}}
		switch kind {
		case wcVideoDecoder:
			h.vdec = &webcodecs.VideoDecoder{}
		case wcAudioDecoder:
			h.adec = &webcodecs.AudioDecoder{}
		case wcVideoEncoder:
			h.venc = &webcodecs.VideoEncoder{}
		case wcAudioEncoder:
			h.aenc = &webcodecs.AudioEncoder{}
		}
		h.SetJSObject(h.obj)
		h.obj.SetHost(h)
		return js.Undefined
	}, 1)
	hc := func(c *Call) *wcCodec {
		h := HostAs[*wcCodec](c)
		if h.kind != kind {
			c.TypeError("Illegal invocation")
		}
		return h
	}
	cl.Getter("state", func(c *Call) js.Value { return Str(hc(c).state) })
	qName := "decodeQueueSize"
	if kind == wcVideoEncoder || kind == wcAudioEncoder {
		qName = "encodeQueueSize"
	}
	cl.Getter(qName, func(c *Call) js.Value { return Int(hc(c).queueSize) })
	cl.Handlers("dequeue")
	cl.Method("configure", 1, func(c *Call) js.Value {
		h := hc(c)
		c.Need(1)
		pfx := h.pfx("configure")
		switch kind {
		case wcVideoDecoder:
			cfg := c.wcVDecConfig(c.Arg(0), pfx)
			h.checkOpen(c, "configure")
			h.configureVDec(cfg)
		case wcAudioDecoder:
			cfg := c.wcADecConfig(c.Arg(0), pfx)
			h.checkOpen(c, "configure")
			h.configureADec(cfg)
		case wcVideoEncoder:
			cfg := c.wcVEncConfig(c.Arg(0), pfx)
			h.checkOpen(c, "configure")
			h.configureVEnc(cfg)
		case wcAudioEncoder:
			cfg := c.wcAEncConfig(c.Arg(0), pfx)
			h.checkOpen(c, "configure")
			h.configureAEnc(cfg)
		}
		return js.Undefined
	})
	switch kind {
	case wcVideoDecoder, wcAudioDecoder:
		cl.Method("decode", 1, func(c *Call) js.Value {
			hc(c).decode(c)
			return js.Undefined
		})
	case wcVideoEncoder:
		cl.Method("encode", 1, func(c *Call) js.Value {
			hc(c).encodeVideo(c)
			return js.Undefined
		})
	case wcAudioEncoder:
		cl.Method("encode", 1, func(c *Call) js.Value {
			hc(c).encodeAudio(c)
			return js.Undefined
		})
	}
	cl.PromiseMethod("flush", 0, func(c *Call) js.Value { return hc(c).flushCodec() })
	cl.Method("reset", 0, func(c *Call) js.Value {
		h := hc(c)
		h.checkOpen(c, "reset")
		h.reset(DOMErr("AbortError", "Aborted due to reset()"))
		return js.Undefined
	})
	cl.Method("close", 0, func(c *Call) js.Value {
		h := hc(c)
		h.checkOpen(c, "close")
		h.closeWith(DOMErr("AbortError", "Aborted due to close()"))
		return js.Undefined
	})
	cl.Static("isConfigSupported", 1, func(c *Call) js.Value {
		return w.wcIsConfigSupported(c, kind)
	})
}

func (c *wcCodec) checkOpen(call *Call, method string) {
	if c.state == wcClosed {
		call.DOMError("InvalidStateError", c.pfx(method)+"Cannot call '"+method+"' on a closed codec.")
	}
}

// wcCatch runs fn(c) synchronously, turning a thrown exception into a
// rejected promise. c is passed rather than captured, so no closure holds
// the recycled *Call (TestCallNotRetained).
func (w *Window) wcCatch(c *Call, fn func(*Call) js.Value) (ret js.Value) {
	defer func() {
		if r := recover(); r != nil {
			ts, ok := r.(throwSignal)
			var ie *js.InterruptedError
			if !ok || errors.As(ts.err, &ie) {
				panic(r)
			}
			ret = w.RejectedPromise(ts.err)
		}
	}()
	return fn(c)
}

// wcIsConfigSupported is the static isConfigSupported: the config is
// validated and cloned now, the support answer (which may wait for the
// hardware probe) computed off the JS thread.
func (w *Window) wcIsConfigSupported(c *Call, kind wcKind) js.Value {
	return w.wcCatch(c, func(c *Call) js.Value {
		pfx := "Failed to execute 'isConfigSupported' on '" + kind.String() + "': "
		if len(c.Args) < 1 {
			c.TypeError("%s1 argument required, but only 0 present.", pfx)
		}
		var supported func() bool
		var clone func() js.Value
		switch kind {
		case wcVideoDecoder:
			cfg := c.wcVDecConfig(c.Arg(0), pfx)
			supported, clone = cfg.supported, func() js.Value { return w.wcVDecDict(cfg) }
		case wcAudioDecoder:
			cfg := c.wcADecConfig(c.Arg(0), pfx)
			supported, clone = cfg.supported, func() js.Value { return w.wcADecDict(cfg) }
		case wcVideoEncoder:
			cfg := c.wcVEncConfig(c.Arg(0), pfx)
			supported, clone = cfg.supported, func() js.Value { return w.wcVEncDict(cfg) }
		case wcAudioEncoder:
			cfg := c.wcAEncConfig(c.Arg(0), pfx)
			supported, clone = cfg.supported, func() js.Value { return w.wcAEncDict(cfg) }
		}
		p, resolve, _ := w.NewPromise()
		go func() {
			ok := supported()
			w.Post("webcodecs", func() {
				o := w.rt.NewObject()
				o.Set(w.rt, "supported", Bool(ok))
				o.Set(w.rt, "config", clone())
				resolve(o.Value())
			})
		}()
		return p.Value()
	})
}

func (c *wcCodec) flushCodec() js.Value {
	switch c.kind {
	case wcVideoDecoder:
		return c.flush(func() func(bool) {
			frames := c.vdec.Flush()
			return func(stale bool) { c.outputFrames(frames, stale) }
		})
	case wcAudioDecoder:
		return c.flush(func() func(bool) {
			c.adec.Flush()
			return nil
		})
	case wcVideoEncoder:
		return c.flush(nil)
	default:
		return c.flush(func() func(bool) {
			out, err := c.aenc.Flush()
			return func(stale bool) { c.outputAudioChunks(out, err, stale) }
		})
	}
}

// ---------------------------------------------------------------------------
// Decoders

func (c *wcCodec) decode(call *Call) {
	pfx := c.pfx("decode")
	call.Need(1)
	o := call.Obj(0)
	want := "EncodedVideoChunk"
	if c.kind == wcAudioDecoder {
		want = "EncodedAudioChunk"
	}
	if o == nil || !c.w.isClass(o, want) {
		call.TypeError("%sparameter 1 is not of type '%s'.", pfx, want)
	}
	ch := o.Host().(*encodedChunkHost).c
	if c.state != wcConfigured {
		call.DOMError("InvalidStateError", pfx+"Cannot call 'decode' on an "+c.state+" codec.")
	}
	if c.keyRequired {
		if !ch.Key {
			call.DOMError("DataError", pfx+"A key frame is required after configure() or flush(). If you're using AAC formatted H.264 an avcC description must be provided in configure().")
		}
		if c.kind == wcVideoDecoder && c.vdCfg != nil {
			avc := 0
			if c.vdCfg.vc.Codec == media.CodecH264 {
				avc = webcodecs.AVCLengthSize(c.vdCfg.desc)
			}
			if key, ok := webcodecs.IsKeyFrame(c.vdCfg.vc.Codec, ch.Data, avc); ok && !key {
				call.DOMError("DataError", pfx+"A key frame is required after configure() or flush(). The chunk marked 'key' is not a key frame.")
			}
		}
		c.keyRequired = false
	}
	switch c.kind {
	case wcVideoDecoder:
		c.enqueue(wcMsg{counted: true, bytes: len(ch.Data), job: func() func(bool) {
			frames, err := c.vdec.Decode(ch)
			return func(stale bool) {
				c.outputFrames(frames, stale)
				if err != nil && !stale {
					c.fail(err)
				}
			}
		}})
	case wcAudioDecoder:
		c.enqueue(wcMsg{counted: true, bytes: len(ch.Data), job: func() func(bool) {
			a, err := c.adec.Decode(ch)
			return func(stale bool) {
				if stale {
					return
				}
				if a != nil && a.Audio != nil && a.Audio.Frames > 0 {
					c.outputAudio(a)
				}
				if err != nil {
					c.fail(err)
				}
			}
		}})
	}
}

// outputFrames wraps decoded frames as VideoFrames and calls the output
// callback (or releases them when stale).
func (c *wcCodec) outputFrames(frames []webcodecs.DecodedFrame, stale bool) {
	for i, d := range frames {
		if stale || c.state != wcConfigured || c.vdCfg == nil {
			d.Frame.Unref()
			continue
		}
		if !c.w.chargeFrame(d.Frame) {
			for _, r := range frames[i+1:] {
				r.Frame.Unref()
			}
			c.closeWith(DOMErr("QuotaExceededError", "Codec reclaimed due to insufficient resources: too many unclosed VideoFrames."))
			return
		}
		cfg := c.vdCfg
		f := d.Frame
		if cfg.cs != nil {
			f.Color = *cfg.cs
		}
		vis := webcodecs.Rect{W: f.CodedWidth, H: f.CodedHeight}
		dw, dh := vis.W, vis.H
		if cfg.dAW > 0 && cfg.dAH > 0 {
			// display size keeps the larger visible dimension
			if float64(cfg.dAW)/float64(cfg.dAH) > float64(vis.W)/float64(max(1, vis.H)) {
				dw = int(math.Round(float64(vis.H) * float64(cfg.dAW) / float64(cfg.dAH)))
			} else {
				dh = int(math.Round(float64(vis.W) * float64(cfg.dAH) / float64(cfg.dAW)))
			}
		}
		if cfg.rotation == 90 || cfg.rotation == 270 {
			dw, dh = dh, dw
		}
		v := c.w.newVideoFrame(f, wcFrameMeta{vis: vis, dispW: dw, dispH: dh, ts: d.Timestamp, dur: d.Duration,
			hasDur: d.HasDuration, rotation: cfg.rotation, flip: cfg.flip})
		c.w.callCallback(c.output, v)
	}
}

func (c *wcCodec) outputAudio(a *webcodecs.DecodedAudio) {
	if c.state != wcConfigured {
		return
	}
	if !c.w.chargeAudio(a.Audio) {
		c.closeWith(DOMErr("QuotaExceededError", "Codec reclaimed due to insufficient resources: too many unclosed AudioData."))
		return
	}
	c.w.callCallback(c.output, c.w.newAudioData(a.Audio, a.Timestamp))
}

// wcVDecConfig is a validated VideoDecoderConfig.
type wcVDecConfig struct {
	codec                   string
	vc                      webcodecs.VideoCodec
	parsed                  bool
	desc                    []byte
	hasDesc                 bool
	codedW, codedH          int
	hasCoded                bool
	dAW, dAH                int
	hasDA                   bool
	cs                      *webcodecs.ColorSpace
	accel                   string
	latency, hasLatency     bool
	rotation                int
	hasRotation, flip       bool
	hasFlip                 bool
	accelParsed             webcodecs.Accel
	rotationValue           float64
	hasAccel                bool
	colorSpaceGiven         bool
	descriptionWasDetached  bool
	displayAspectGivenBoth  bool
	codedDimensionsGivenAll bool
	noPlatform              bool // hwvideo_policy.go: the site may not use hardware/OS codecs
}

var wcAccelValues = []string{"no-preference", "prefer-hardware", "prefer-software"}

func (c *Call) wcVDecConfig(v js.Value, pfx string) *wcVDecConfig {
	const dict = "VideoDecoderConfig"
	d := c.wcDict(v, pfx, dict)
	cfg := &wcVDecConfig{accel: "no-preference", noPlatform: c.W != nil && c.W.noPlatformVideo()}
	cfg.codec = c.wcCodecString(d, pfx, dict)
	var hasW, hasH bool
	if x := c.wcGet(d, "codedHeight"); !x.IsUndefined() {
		cfg.codedH, hasH = c.wcUL(x, pfx, "codedHeight", dict), true
	}
	if x := c.wcGet(d, "codedWidth"); !x.IsUndefined() {
		cfg.codedW, hasW = c.wcUL(x, pfx, "codedWidth", dict), true
	}
	if x := c.wcGet(d, "colorSpace"); !x.IsUndefined() {
		cs := c.wcColorSpaceInit(x, pfx)
		cfg.cs = &cs
	}
	descV := c.wcGet(d, "description")
	if !descV.IsUndefined() {
		if _, isBuf, _ := c.W.wcBuffer(descV); !isBuf {
			c.TypeError("%sFailed to read the 'description' property from '%s': The provided value is not of type '(ArrayBuffer or ArrayBufferView)'.", pfx, dict)
		}
	}
	var hasDAW, hasDAH bool
	if x := c.wcGet(d, "displayAspectHeight"); !x.IsUndefined() {
		cfg.dAH, hasDAH = c.wcUL(x, pfx, "displayAspectHeight", dict), true
	}
	if x := c.wcGet(d, "displayAspectWidth"); !x.IsUndefined() {
		cfg.dAW, hasDAW = c.wcUL(x, pfx, "displayAspectWidth", dict), true
	}
	if x := c.wcGet(d, "flip"); !x.IsUndefined() {
		cfg.flip, cfg.hasFlip = c.RT.ToBoolean(x), true
	}
	if x := c.wcGet(d, "hardwareAcceleration"); !x.IsUndefined() {
		cfg.accel, cfg.hasAccel = c.wcEnum(x, wcAccelValues, pfx, "hardwareAcceleration", dict, "HardwareAcceleration"), true
	}
	if x := c.wcGet(d, "optimizeForLatency"); !x.IsUndefined() {
		cfg.latency, cfg.hasLatency = c.RT.ToBoolean(x), true
	}
	if x := c.wcGet(d, "rotation"); !x.IsUndefined() {
		cfg.rotationValue = c.wcDouble(x, pfx, "rotation", dict)
		cfg.hasRotation = true
		cfg.rotation = wcRotation(cfg.rotationValue)
	}
	// validity (TypeError)
	if hasW != hasH {
		c.TypeError("%sInvalid config; codedWidth and codedHeight must both be present or both absent.", pfx)
	}
	if hasW && (cfg.codedW == 0 || cfg.codedH == 0) {
		c.TypeError("%sInvalid coded size; codedWidth and codedHeight must be non-zero.", pfx)
	}
	cfg.hasCoded = hasW
	if hasDAW != hasDAH {
		c.TypeError("%sInvalid config; displayAspectWidth and displayAspectHeight must both be present or both absent.", pfx)
	}
	if hasDAW && (cfg.dAW == 0 || cfg.dAH == 0) {
		c.TypeError("%sInvalid display aspect; displayAspectWidth and displayAspectHeight must be non-zero.", pfx)
	}
	cfg.hasDA = hasDAW
	if !descV.IsUndefined() {
		b, _, detached := c.W.wcBuffer(descV)
		if detached {
			c.TypeError("%sdescription is detached.", pfx)
		}
		if len(b) > media.MaxSampleSize {
			c.TypeError("%sdescription is too large.", pfx)
		}
		cfg.desc, cfg.hasDesc = append([]byte{}, b...), true
	}
	cfg.vc, cfg.parsed = webcodecs.ParseVideoCodec(cfg.codec)
	cfg.accelParsed, _ = webcodecs.ParseAccel(cfg.accel)
	return cfg
}

func (cfg *wcVDecConfig) supported() bool {
	if !cfg.parsed {
		return false
	}
	return webcodecs.VideoDecoderSupportedFor(cfg.vc, cfg.codedW, cfg.codedH, cfg.accelParsed, cfg.noPlatform)
}

func (w *Window) wcVDecDict(cfg *wcVDecConfig) js.Value {
	o := w.rt.NewObject()
	o.Set(w.rt, "codec", Str(cfg.codec))
	if cfg.hasDesc {
		o.Set(w.rt, "description", w.rt.NewArrayBuffer(append([]byte{}, cfg.desc...)).Value())
	}
	if cfg.hasCoded {
		o.Set(w.rt, "codedWidth", Int(cfg.codedW))
		o.Set(w.rt, "codedHeight", Int(cfg.codedH))
	}
	if cfg.hasDA {
		o.Set(w.rt, "displayAspectWidth", Int(cfg.dAW))
		o.Set(w.rt, "displayAspectHeight", Int(cfg.dAH))
	}
	if cfg.cs != nil {
		o.Set(w.rt, "colorSpace", w.wcColorSpaceDict(*cfg.cs))
	}
	o.Set(w.rt, "hardwareAcceleration", Str(cfg.accel))
	if cfg.hasLatency {
		o.Set(w.rt, "optimizeForLatency", Bool(cfg.latency))
	}
	o.Set(w.rt, "rotation", Int(cfg.rotation))
	o.Set(w.rt, "flip", Bool(cfg.flip))
	return o.Value()
}

func (c *wcCodec) configureVDec(cfg *wcVDecConfig) {
	c.state = wcConfigured
	c.keyRequired = true
	c.vdCfg = cfg
	if !cfg.supported() {
		// queued so earlier work completes first, as a failed configure
		c.enqueue(wcMsg{job: func() func(bool) {
			return func(stale bool) {
				if !stale {
					c.closeWith(DOMErr("NotSupportedError", "Unsupported configuration: "+cfg.codec))
				}
			}
		}})
		return
	}
	gc := webcodecs.VideoDecoderConfig{Codec: cfg.vc, Description: cfg.desc, CodedWidth: cfg.codedW, CodedHeight: cfg.codedH,
		Accel: cfg.accelParsed, OptimizeForLatency: cfg.latency, NoPlatform: cfg.noPlatform}
	c.enqueue(wcMsg{job: func() func(bool) {
		err := c.vdec.Configure(gc)
		return func(stale bool) {
			if err != nil && !stale {
				c.fail(err)
			}
		}
	}})
}

// wcADecConfig is a validated AudioDecoderConfig.
type wcADecConfig struct {
	codec    string
	ac       webcodecs.AudioCodec
	parsed   bool
	rate     int
	channels int
	desc     []byte
	hasDesc  bool
}

func (c *Call) wcADecConfig(v js.Value, pfx string) *wcADecConfig {
	const dict = "AudioDecoderConfig"
	d := c.wcDict(v, pfx, dict)
	cfg := &wcADecConfig{}
	cfg.codec = c.wcCodecString(d, pfx, dict)
	descV := c.wcGet(d, "description")
	if !descV.IsUndefined() {
		if _, isBuf, _ := c.W.wcBuffer(descV); !isBuf {
			c.TypeError("%sFailed to read the 'description' property from '%s': The provided value is not of type '(ArrayBuffer or ArrayBufferView)'.", pfx, dict)
		}
	}
	x := c.wcGet(d, "numberOfChannels")
	c.wcRequired(x, pfx, "numberOfChannels", dict)
	cfg.channels = c.wcUL(x, pfx, "numberOfChannels", dict)
	x = c.wcGet(d, "sampleRate")
	c.wcRequired(x, pfx, "sampleRate", dict)
	cfg.rate = c.wcUL(x, pfx, "sampleRate", dict)
	if cfg.rate == 0 {
		c.TypeError("%sInvalid sample rate.", pfx)
	}
	if cfg.channels == 0 {
		c.TypeError("%sInvalid channel count.", pfx)
	}
	if !descV.IsUndefined() {
		b, _, detached := c.W.wcBuffer(descV)
		if detached {
			c.TypeError("%sdescription is detached.", pfx)
		}
		if len(b) > media.MaxSampleSize {
			c.TypeError("%sdescription is too large.", pfx)
		}
		cfg.desc, cfg.hasDesc = append([]byte{}, b...), true
	}
	cfg.ac, cfg.parsed = webcodecs.ParseAudioCodec(cfg.codec)
	return cfg
}

func (cfg *wcADecConfig) supported() bool {
	return cfg.parsed && webcodecs.AudioDecoderSupported(cfg.ac, cfg.rate, cfg.channels)
}

func (w *Window) wcADecDict(cfg *wcADecConfig) js.Value {
	o := w.rt.NewObject()
	o.Set(w.rt, "codec", Str(cfg.codec))
	o.Set(w.rt, "sampleRate", Int(cfg.rate))
	o.Set(w.rt, "numberOfChannels", Int(cfg.channels))
	if cfg.hasDesc {
		o.Set(w.rt, "description", w.rt.NewArrayBuffer(append([]byte{}, cfg.desc...)).Value())
	}
	return o.Value()
}

func (c *wcCodec) configureADec(cfg *wcADecConfig) {
	c.state = wcConfigured
	c.keyRequired = true
	c.adCfg = cfg
	ok := cfg.supported()
	gc := webcodecs.AudioDecoderConfig{Codec: cfg.ac, SampleRate: cfg.rate, Channels: cfg.channels, Description: cfg.desc}
	c.enqueue(wcMsg{job: func() func(bool) {
		var err error
		if ok {
			err = c.adec.Configure(gc)
		}
		return func(stale bool) {
			if stale {
				return
			}
			if !ok {
				c.closeWith(DOMErr("NotSupportedError", "Unsupported configuration: "+cfg.codec))
			} else if err != nil {
				c.fail(err)
			}
		}
	}})
}

// ---------------------------------------------------------------------------
// Video encoder

// wcVEncConfig is a validated VideoEncoderConfig.
type wcVEncConfig struct {
	codec             string
	vc                webcodecs.VideoCodec
	parsed            bool
	width, height     int
	dispW, dispH      int
	hasDispW          bool
	hasDispH          bool
	bitrate           int64
	hasBitrate        bool
	framerate         float64
	hasFramerate      bool
	accel             string
	alpha             string
	scalability       string
	hasScalability    bool
	bitrateMode       string
	latencyMode       string
	contentHint       string
	hasContentHint    bool
	avcFormat         string // "" when no avc member
	hevcFormat        string
	layers            int
	scalabilityParsed bool
	noPlatform        bool // hwvideo_policy.go: the site may not use hardware/OS codecs
}

func (c *Call) wcVEncConfig(v js.Value, pfx string) *wcVEncConfig {
	const dict = "VideoEncoderConfig"
	d := c.wcDict(v, pfx, dict)
	cfg := &wcVEncConfig{accel: "no-preference", alpha: "discard", bitrateMode: "variable", latencyMode: "quality",
		noPlatform: c.W != nil && c.W.noPlatformVideo()}
	// members in lexicographic order
	if x := c.wcGet(d, "alpha"); !x.IsUndefined() {
		cfg.alpha = c.wcEnum(x, []string{"keep", "discard"}, pfx, "alpha", dict, "AlphaOption")
	}
	if x := c.wcGet(d, "avc"); !x.IsUndefined() {
		ad := c.wcDict(x, pfx, "AvcEncoderConfig")
		cfg.avcFormat = "avc"
		if f := c.wcGet(ad, "format"); !f.IsUndefined() {
			cfg.avcFormat = c.wcEnum(f, []string{"annexb", "avc"}, pfx, "format", "AvcEncoderConfig", "AvcBitstreamFormat")
		}
	}
	if x := c.wcGet(d, "bitrate"); !x.IsUndefined() {
		cfg.bitrate, cfg.hasBitrate = c.wcULL(x, pfx, "bitrate", dict), true
	}
	if x := c.wcGet(d, "bitrateMode"); !x.IsUndefined() {
		cfg.bitrateMode = c.wcEnum(x, []string{"constant", "variable", "quantizer"}, pfx, "bitrateMode", dict, "VideoEncoderBitrateMode")
	}
	cfg.codec = c.wcCodecString(d, pfx, dict)
	if x := c.wcGet(d, "contentHint"); !x.IsUndefined() {
		cfg.contentHint, cfg.hasContentHint = c.W.toStr(x), true
	}
	if x := c.wcGet(d, "displayHeight"); !x.IsUndefined() {
		cfg.dispH, cfg.hasDispH = c.wcUL(x, pfx, "displayHeight", dict), true
	}
	if x := c.wcGet(d, "displayWidth"); !x.IsUndefined() {
		cfg.dispW, cfg.hasDispW = c.wcUL(x, pfx, "displayWidth", dict), true
	}
	if x := c.wcGet(d, "framerate"); !x.IsUndefined() {
		cfg.framerate, cfg.hasFramerate = c.wcDouble(x, pfx, "framerate", dict), true
	}
	if x := c.wcGet(d, "hardwareAcceleration"); !x.IsUndefined() {
		cfg.accel = c.wcEnum(x, wcAccelValues, pfx, "hardwareAcceleration", dict, "HardwareAcceleration")
	}
	x := c.wcGet(d, "height")
	c.wcRequired(x, pfx, "height", dict)
	cfg.height = c.wcUL(x, pfx, "height", dict)
	if x := c.wcGet(d, "hevc"); !x.IsUndefined() {
		hd := c.wcDict(x, pfx, "HevcEncoderConfig")
		cfg.hevcFormat = "hevc"
		if f := c.wcGet(hd, "format"); !f.IsUndefined() {
			cfg.hevcFormat = c.wcEnum(f, []string{"annexb", "hevc"}, pfx, "format", "HevcEncoderConfig", "HevcBitstreamFormat")
		}
	}
	if x := c.wcGet(d, "latencyMode"); !x.IsUndefined() {
		cfg.latencyMode = c.wcEnum(x, []string{"quality", "realtime"}, pfx, "latencyMode", dict, "LatencyMode")
	}
	if x := c.wcGet(d, "scalabilityMode"); !x.IsUndefined() {
		cfg.scalability, cfg.hasScalability = c.W.toStr(x), true
	}
	x = c.wcGet(d, "width")
	c.wcRequired(x, pfx, "width", dict)
	cfg.width = c.wcUL(x, pfx, "width", dict)
	// validity (TypeError)
	if cfg.width == 0 || cfg.height == 0 {
		c.TypeError("%sInvalid width or height; they must be non-zero.", pfx)
	}
	if (cfg.hasDispW && cfg.dispW == 0) || (cfg.hasDispH && cfg.dispH == 0) {
		c.TypeError("%sInvalid display size; displayWidth and displayHeight must be non-zero.", pfx)
	}
	if cfg.hasBitrate && cfg.bitrate == 0 {
		c.TypeError("%sbitrate must be greater than zero.", pfx)
	}
	if cfg.hasFramerate && cfg.framerate <= 0 {
		c.TypeError("%sframerate must be greater than zero.", pfx)
	}
	if !cfg.hasDispW {
		cfg.dispW = cfg.width
	}
	if !cfg.hasDispH {
		cfg.dispH = cfg.height
	}
	cfg.vc, cfg.parsed = webcodecs.ParseVideoCodec(cfg.codec)
	cfg.layers, cfg.scalabilityParsed = 1, true
	if cfg.hasScalability {
		cfg.layers, cfg.scalabilityParsed = webcodecs.TemporalLayers(cfg.scalability)
	}
	return cfg
}

func (cfg *wcVEncConfig) params() webcodecs.EncoderParams {
	accel, _ := webcodecs.ParseAccel(cfg.accel)
	return webcodecs.EncoderParams{Width: cfg.width, Height: cfg.height, TemporalLayers: cfg.layers, Accel: accel,
		Quantizer: cfg.bitrateMode == "quantizer", Alpha: cfg.alpha == "keep", NoPlatform: cfg.noPlatform}
}

func (cfg *wcVEncConfig) supported() bool {
	if !cfg.parsed || !cfg.scalabilityParsed || cfg.hevcFormat != "" && cfg.vc.Codec != media.CodecHEVC {
		return cfg.parsed && cfg.scalabilityParsed && cfg.vc.Codec != media.CodecHEVC && cfg.hevcFormat != "" && webcodecs.VideoEncoderSupported(cfg.vc, cfg.params())
	}
	return webcodecs.VideoEncoderSupported(cfg.vc, cfg.params())
}

func (w *Window) wcVEncDict(cfg *wcVEncConfig) js.Value {
	o := w.rt.NewObject()
	o.Set(w.rt, "codec", Str(cfg.codec))
	o.Set(w.rt, "width", Int(cfg.width))
	o.Set(w.rt, "height", Int(cfg.height))
	o.Set(w.rt, "displayWidth", Int(cfg.dispW))
	o.Set(w.rt, "displayHeight", Int(cfg.dispH))
	if cfg.hasBitrate {
		o.Set(w.rt, "bitrate", Num(float64(cfg.bitrate)))
	}
	if cfg.hasFramerate {
		o.Set(w.rt, "framerate", Num(cfg.framerate))
	}
	o.Set(w.rt, "hardwareAcceleration", Str(cfg.accel))
	o.Set(w.rt, "alpha", Str(cfg.alpha))
	if cfg.hasScalability {
		o.Set(w.rt, "scalabilityMode", Str(cfg.scalability))
	}
	o.Set(w.rt, "bitrateMode", Str(cfg.bitrateMode))
	o.Set(w.rt, "latencyMode", Str(cfg.latencyMode))
	if cfg.hasContentHint {
		o.Set(w.rt, "contentHint", Str(cfg.contentHint))
	}
	if cfg.avcFormat != "" {
		a := w.rt.NewObject()
		a.Set(w.rt, "format", Str(cfg.avcFormat))
		o.Set(w.rt, "avc", a.Value())
	}
	if cfg.hevcFormat != "" {
		a := w.rt.NewObject()
		a.Set(w.rt, "format", Str(cfg.hevcFormat))
		o.Set(w.rt, "hevc", a.Value())
	}
	return o.Value()
}

func (c *wcCodec) configureVEnc(cfg *wcVEncConfig) {
	c.state = wcConfigured
	c.veCfg = cfg
	c.veOrient = false
	ok := cfg.supported()
	accel, _ := webcodecs.ParseAccel(cfg.accel)
	gc := webcodecs.VideoEncoderConfig{Codec: cfg.vc, Width: cfg.width, Height: cfg.height, Bitrate: cfg.bitrate,
		Framerate: cfg.framerate, TemporalLayers: cfg.layers, Accel: accel, Realtime: cfg.latencyMode == "realtime",
		Screen: cfg.contentHint == "detail" || cfg.contentHint == "text", ConstantRate: cfg.bitrateMode == "constant",
		AnnexB: cfg.avcFormat == "annexb", NoPlatform: cfg.noPlatform}
	c.enqueue(wcMsg{job: func() func(bool) {
		var err error
		if ok {
			err = c.venc.Configure(gc)
		}
		return func(stale bool) {
			if stale {
				return
			}
			if !ok {
				c.closeWith(DOMErr("NotSupportedError", "Unsupported configuration: "+cfg.codec))
			} else if err != nil {
				c.fail(err)
			}
		}
	}})
}

func (c *wcCodec) encodeVideo(call *Call) {
	pfx := c.pfx("encode")
	call.Need(1)
	o := call.Obj(0)
	if o == nil || !c.w.isClass(o, "VideoFrame") {
		call.TypeError("%sparameter 1 is not of type 'VideoFrame'.", pfx)
	}
	fh := o.Host().(*videoFrameHost)
	key := false
	if d := call.wcDict(call.Arg(1), pfx, "VideoEncoderEncodeOptions"); d != nil {
		key = call.RT.ToBoolean(call.wcGet(d, "keyFrame"))
		// per-codec options (vp9/av1/avc quantizer) are accepted and ignored
	}
	f := fh.frame()
	if f == nil {
		call.TypeError("%sCannot encode closed frame.", pfx)
	}
	if c.state != wcConfigured {
		call.DOMError("InvalidStateError", pfx+"Cannot call 'encode' on an "+c.state+" codec.")
	}
	// all frames after configure must share the orientation
	if !c.veOrient {
		c.veOrient, c.veRotation, c.veFlip = true, fh.rotation, fh.flip
	} else if fh.rotation != c.veRotation || fh.flip != c.veFlip {
		call.DOMError("DataError", pfx+"Encoding frames with different orientation is not supported; reconfigure first.")
	}
	ref := f.Ref()
	vis, ts, dur, hasDur := fh.vis, fh.ts, fh.dur, fh.hasDur
	cfg := c.veCfg
	rot, flip := fh.rotation, fh.flip
	c.enqueue(wcMsg{counted: true, job: func() func(bool) {
		out, err := c.venc.Encode(ref, vis, ts, dur, hasDur, key)
		ref.Unref()
		return func(stale bool) {
			if stale {
				return
			}
			if err != nil {
				c.fail(err)
				return
			}
			if out != nil {
				c.outputVideoChunk(out, cfg, rot, flip)
			}
		}
	}, drop: ref.Unref})
}

func (c *wcCodec) outputVideoChunk(out *webcodecs.EncodedChunk, cfg *wcVEncConfig, rot int, flip bool) {
	w := c.w
	ch := w.newEncodedChunk(false, webcodecs.Chunk{Key: out.Key, Timestamp: out.Timestamp, Duration: out.Duration,
		HasDuration: out.HasDuration, Data: out.Data})
	meta := w.rt.NewObject()
	if out.NewConfig && cfg != nil {
		dc := w.rt.NewObject()
		dc.Set(w.rt, "codec", Str(cfg.codec))
		dc.Set(w.rt, "codedWidth", Int(cfg.width))
		dc.Set(w.rt, "codedHeight", Int(cfg.height))
		dc.Set(w.rt, "displayAspectWidth", Int(cfg.dispW))
		dc.Set(w.rt, "displayAspectHeight", Int(cfg.dispH))
		dc.Set(w.rt, "colorSpace", w.wcColorSpaceDict(webcodecs.BT709ColorSpace))
		if len(out.Description) > 0 {
			dc.Set(w.rt, "description", w.rt.NewArrayBuffer(append([]byte{}, out.Description...)).Value())
		}
		dc.Set(w.rt, "rotation", Int(rot))
		dc.Set(w.rt, "flip", Bool(flip))
		meta.Set(w.rt, "decoderConfig", dc.Value())
	}
	if cfg != nil && cfg.hasScalability {
		svc := w.rt.NewObject()
		svc.Set(w.rt, "temporalLayerId", Int(out.TemporalID))
		meta.Set(w.rt, "svc", svc.Value())
	}
	if _, err := w.rt.Call(c.output.Value(), js.Undefined, ch, meta.Value()); err != nil {
		w.reportException(err)
	}
}

// ---------------------------------------------------------------------------
// Audio encoder

// wcAEncConfig is a validated AudioEncoderConfig.
type wcAEncConfig struct {
	codec       string
	ac          webcodecs.AudioCodec
	parsed      bool
	rate        int
	channels    int
	bitrate     int64
	hasBitrate  bool
	bitrateMode string
	aacFormat   string
	hasOpus     bool
	opusFormat  string
	signal      string
	application string
	frameDur    int64
	complexity  int
	hasComplex  bool
	packetLoss  int
	fec, dtx    bool
	hasFLAC     bool
	flacBlock   int
	flacLevel   int
}

func (c *Call) wcAEncConfig(v js.Value, pfx string) *wcAEncConfig {
	const dict = "AudioEncoderConfig"
	d := c.wcDict(v, pfx, dict)
	cfg := &wcAEncConfig{bitrateMode: "variable", opusFormat: "opus", signal: "auto", application: "audio", frameDur: 20000, flacLevel: 5}
	if x := c.wcGet(d, "aac"); !x.IsUndefined() {
		ad := c.wcDict(x, pfx, "AacEncoderConfig")
		cfg.aacFormat = "aac"
		if f := c.wcGet(ad, "format"); !f.IsUndefined() {
			cfg.aacFormat = c.wcEnum(f, []string{"aac", "adts"}, pfx, "format", "AacEncoderConfig", "AacBitstreamFormat")
		}
	}
	if x := c.wcGet(d, "bitrate"); !x.IsUndefined() {
		cfg.bitrate, cfg.hasBitrate = c.wcULL(x, pfx, "bitrate", dict), true
	}
	if x := c.wcGet(d, "bitrateMode"); !x.IsUndefined() {
		cfg.bitrateMode = c.wcEnum(x, []string{"constant", "variable"}, pfx, "bitrateMode", dict, "BitrateMode")
	}
	cfg.codec = c.wcCodecString(d, pfx, dict)
	if x := c.wcGet(d, "flac"); !x.IsUndefined() {
		fd := c.wcDict(x, pfx, "FlacEncoderConfig")
		cfg.hasFLAC = true
		if b := c.wcGet(fd, "blockSize"); !b.IsUndefined() {
			cfg.flacBlock = c.wcUL(b, pfx, "blockSize", "FlacEncoderConfig")
		}
		if l := c.wcGet(fd, "compressLevel"); !l.IsUndefined() {
			cfg.flacLevel = c.wcUL(l, pfx, "compressLevel", "FlacEncoderConfig")
		}
	}
	x := c.wcGet(d, "numberOfChannels")
	c.wcRequired(x, pfx, "numberOfChannels", dict)
	cfg.channels = c.wcUL(x, pfx, "numberOfChannels", dict)
	if x := c.wcGet(d, "opus"); !x.IsUndefined() {
		const od = "OpusEncoderConfig"
		odict := c.wcDict(x, pfx, od)
		cfg.hasOpus = true
		if y := c.wcGet(odict, "application"); !y.IsUndefined() {
			cfg.application = c.wcEnum(y, []string{"voip", "audio", "lowdelay"}, pfx, "application", od, "OpusApplication")
		}
		if y := c.wcGet(odict, "complexity"); !y.IsUndefined() {
			cfg.complexity, cfg.hasComplex = c.wcUL(y, pfx, "complexity", od), true
		}
		if y := c.wcGet(odict, "format"); !y.IsUndefined() {
			cfg.opusFormat = c.wcEnum(y, []string{"opus", "ogg"}, pfx, "format", od, "OpusBitstreamFormat")
		}
		if y := c.wcGet(odict, "frameDuration"); !y.IsUndefined() {
			cfg.frameDur = c.wcULL(y, pfx, "frameDuration", od)
		}
		if y := c.wcGet(odict, "packetlossperc"); !y.IsUndefined() {
			cfg.packetLoss = c.wcUL(y, pfx, "packetlossperc", od)
		}
		if y := c.wcGet(odict, "signal"); !y.IsUndefined() {
			cfg.signal = c.wcEnum(y, []string{"auto", "music", "voice"}, pfx, "signal", od, "OpusSignal")
		}
		cfg.dtx = c.RT.ToBoolean(c.wcGet(odict, "usedtx"))
		cfg.fec = c.RT.ToBoolean(c.wcGet(odict, "useinbandfec"))
	}
	x = c.wcGet(d, "sampleRate")
	c.wcRequired(x, pfx, "sampleRate", dict)
	cfg.rate = c.wcUL(x, pfx, "sampleRate", dict)
	// validity (TypeError)
	if cfg.rate == 0 {
		c.TypeError("%sInvalid sample rate.", pfx)
	}
	if cfg.channels == 0 {
		c.TypeError("%sInvalid channel count.", pfx)
	}
	if cfg.hasBitrate && cfg.bitrate == 0 {
		c.TypeError("%sbitrate must be greater than zero.", pfx)
	}
	if cfg.hasBitrate && cfg.bitrate > math.MaxUint32 {
		c.TypeError("%sbitrate is too large.", pfx)
	}
	cfg.ac, cfg.parsed = webcodecs.ParseAudioCodec(cfg.codec)
	if cfg.parsed && cfg.ac.Codec == media.CodecOpus {
		if cfg.hasBitrate && (cfg.bitrate < 6000 || cfg.bitrate > 510000) {
			c.TypeError("%sOpus bitrate must be between 6000 and 510000.", pfx)
		}
		if cfg.hasComplex && cfg.complexity > 10 {
			c.TypeError("%sOpus complexity must be between 0 and 10.", pfx)
		}
		if cfg.packetLoss > 100 {
			c.TypeError("%sOpus packetlossperc must be between 0 and 100.", pfx)
		}
		if cfg.frameDur < 2500 || cfg.frameDur > 120000 || cfg.frameDur%2500 != 0 {
			c.TypeError("%sOpus frameDuration must be a multiple of 2500 between 2500 and 120000.", pfx)
		}
	}
	if !cfg.hasComplex {
		cfg.complexity = 9
	}
	return cfg
}

func (cfg *wcAEncConfig) supported() bool {
	return cfg.parsed && cfg.opusFormat == "opus" && webcodecs.AudioEncoderSupported(cfg.ac, cfg.rate, cfg.channels)
}

func (w *Window) wcAEncDict(cfg *wcAEncConfig) js.Value {
	o := w.rt.NewObject()
	o.Set(w.rt, "codec", Str(cfg.codec))
	o.Set(w.rt, "sampleRate", Int(cfg.rate))
	o.Set(w.rt, "numberOfChannels", Int(cfg.channels))
	if cfg.hasBitrate {
		o.Set(w.rt, "bitrate", Num(float64(cfg.bitrate)))
	}
	o.Set(w.rt, "bitrateMode", Str(cfg.bitrateMode))
	if cfg.hasOpus {
		op := w.rt.NewObject()
		op.Set(w.rt, "format", Str(cfg.opusFormat))
		op.Set(w.rt, "signal", Str(cfg.signal))
		op.Set(w.rt, "application", Str(cfg.application))
		op.Set(w.rt, "frameDuration", Num(float64(cfg.frameDur)))
		op.Set(w.rt, "complexity", Int(cfg.complexity))
		op.Set(w.rt, "packetlossperc", Int(cfg.packetLoss))
		op.Set(w.rt, "useinbandfec", Bool(cfg.fec))
		op.Set(w.rt, "usedtx", Bool(cfg.dtx))
		o.Set(w.rt, "opus", op.Value())
	}
	if cfg.aacFormat != "" {
		a := w.rt.NewObject()
		a.Set(w.rt, "format", Str(cfg.aacFormat))
		o.Set(w.rt, "aac", a.Value())
	}
	if cfg.hasFLAC {
		f := w.rt.NewObject()
		f.Set(w.rt, "blockSize", Int(cfg.flacBlock))
		f.Set(w.rt, "compressLevel", Int(cfg.flacLevel))
		o.Set(w.rt, "flac", f.Value())
	}
	return o.Value()
}

func (c *wcCodec) configureAEnc(cfg *wcAEncConfig) {
	c.state = wcConfigured
	ok := cfg.supported()
	gc := webcodecs.AudioEncoderConfig{Codec: cfg.ac, SampleRate: cfg.rate, Channels: cfg.channels, Bitrate: int(cfg.bitrate),
		ConstantRate: cfg.bitrateMode == "constant", FrameDuration: time.Duration(cfg.frameDur) * time.Microsecond,
		Complexity: cfg.complexity, PacketLoss: cfg.packetLoss, FEC: cfg.fec, DTX: cfg.dtx,
		Voice: cfg.signal == "voice" || cfg.application == "voip"}
	prev := c.aeCfg
	c.aeCfg = cfg
	c.enqueue(wcMsg{job: func() func(bool) {
		// buffered input of the previous configuration is flushed first
		var pending []webcodecs.EncodedAudio
		var perr error
		if prev != nil {
			pending, perr = c.aenc.Flush()
		}
		var err error
		if ok {
			err = c.aenc.Configure(gc)
		}
		return func(stale bool) {
			if stale {
				return
			}
			if prev != nil {
				c.aeEmit(pending, perr, prev)
				if c.state != wcConfigured {
					return
				}
			}
			c.aeSentFirst = false
			if !ok {
				c.closeWith(DOMErr("NotSupportedError", "Unsupported configuration: "+cfg.codec))
			} else if err != nil {
				c.fail(err)
			}
		}
	}})
}

func (c *wcCodec) encodeAudio(call *Call) {
	pfx := c.pfx("encode")
	call.Need(1)
	o := call.Obj(0)
	if o == nil || !c.w.isClass(o, "AudioData") {
		call.TypeError("%sparameter 1 is not of type 'AudioData'.", pfx)
	}
	ah := o.Host().(*audioDataHost)
	if ah.a == nil {
		call.TypeError("%sInput AudioData has been closed.", pfx)
	}
	if c.state != wcConfigured {
		call.DOMError("InvalidStateError", pfx+"Cannot call 'encode' on an "+c.state+" codec.")
	}
	a, ts := ah.a, ah.ts
	cfg := c.aeCfg
	if cfg != nil && (a.Channels != cfg.channels || int(a.SampleRate) != cfg.rate) {
		c.enqueue(wcMsg{counted: true, job: func() func(bool) {
			return func(stale bool) {
				if !stale {
					c.closeWith(DOMErr("EncodingError", "Input audio buffer is incompatible with codec parameters."))
				}
			}
		}})
		return
	}
	c.enqueue(wcMsg{counted: true, bytes: len(a.Data), job: func() func(bool) {
		out, err := c.aenc.Encode(a, ts)
		return func(stale bool) { c.outputAudioChunks(out, err, stale) }
	}})
}

func (c *wcCodec) outputAudioChunks(out []webcodecs.EncodedAudio, err error, stale bool) {
	if stale {
		return
	}
	c.aeEmit(out, err, c.aeCfg)
}

// aeEmit delivers encoded audio of the configuration cfg; the first
// output after configure carries the decoderConfig.
func (c *wcCodec) aeEmit(out []webcodecs.EncodedAudio, err error, cfg *wcAEncConfig) {
	w := c.w
	for _, e := range out {
		if c.state != wcConfigured {
			return
		}
		ch := w.newEncodedChunk(true, webcodecs.Chunk{Key: true, Timestamp: e.Timestamp, Duration: e.Duration, HasDuration: true, Data: e.Data})
		meta := w.rt.NewObject()
		if !c.aeSentFirst && cfg != nil {
			c.aeSentFirst = true
			dc := w.rt.NewObject()
			dc.Set(w.rt, "codec", Str(cfg.codec))
			dc.Set(w.rt, "sampleRate", Int(cfg.rate))
			dc.Set(w.rt, "numberOfChannels", Int(cfg.channels))
			if desc := c.aeDescription(); len(desc) > 0 {
				dc.Set(w.rt, "description", w.rt.NewArrayBuffer(desc).Value())
			}
			meta.Set(w.rt, "decoderConfig", dc.Value())
		}
		if _, err := w.rt.Call(c.output.Value(), js.Undefined, ch, meta.Value()); err != nil {
			w.reportException(err)
		}
	}
	if err != nil && c.state == wcConfigured {
		c.fail(err)
	}
}

// aeDescription is the OpusHead of the active encoder (read on the JS
// thread: Description only reads fields set by Configure, which
// happened-before this completion through Post).
func (c *wcCodec) aeDescription() []byte {
	if c.aenc == nil {
		return nil
	}
	return append([]byte{}, c.aenc.Description()...)
}
