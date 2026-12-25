package webapi

// Web Audio API bindings over media/webaudio (the rendering engine):
// BaseAudioContext, AudioContext, OfflineAudioContext, AudioNode,
// AudioDestinationNode, AudioParam, AudioScheduledSourceNode,
// OscillatorNode, AudioBufferSourceNode, ConstantSourceNode, GainNode,
// AnalyserNode, MediaElementAudioSourceNode, AudioBuffer, PeriodicWave,
// OfflineAudioCompletionEvent; AudioWorklet in webaudio_worklet.go.
// Interfaces we do not implement (convolver, panner, ...) are absent, so
// feature detection works.
//
// Threading: the engine renders on its own goroutine; methods here run on
// the event loop and take the engine's lock briefly. Engine callbacks
// (ended, statechange, offline completion) come back through w.Post.
//
// Autoplay policy (Chromium): an AudioContext starts "running" only with
// sticky (or transient) user activation; otherwise it stays "suspended"
// with a console warning, and resume() stays pending until it is called
// again with activation.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sync"
	"weak"

	"browser/dom"
	"browser/js"
	"browser/media/pipeline"
	"browser/media/webaudio"
)

// webAudioState is a window's Web Audio bookkeeping, kept outside Window (a
// side table cleaned up when the window closes).
type webAudioState struct {
	contexts map[*audioCtxHost]bool
	// routes maps a media element to the MediaElementAudioSourceNode that
	// captured it (see mediaAudioRoute).
	routes map[*dom.Node]*webaudio.Node
	// realms counts the live AudioWorklet realms (webaudio_worklet.go).
	realms int
	// sinks holds the media elements' non-default sinkId (webaudio_sink.go).
	sinks map[*dom.Node]string
}

var (
	waMu            sync.Mutex
	webAudioStates  = map[*Window]*webAudioState{}
	waDecodePending = make(chan struct{}, 64)
)

func (w *Window) webAudioSt() *webAudioState {
	waMu.Lock()
	defer waMu.Unlock()
	st := webAudioStates[w]
	if st == nil {
		st = &webAudioState{contexts: map[*audioCtxHost]bool{}, routes: map[*dom.Node]*webaudio.Node{}}
		webAudioStates[w] = st
		if done := w.ctx; done != nil {
			go func() {
				<-done.Done()
				waMu.Lock()
				st := webAudioStates[w]
				delete(webAudioStates, w)
				var hs []*audioCtxHost
				if st != nil {
					for h := range st.contexts {
						hs = append(hs, h)
					}
				}
				waMu.Unlock()
				for _, h := range hs {
					// worklets first: a running process() holds the
					// engine lock that ctx.Close takes until interrupted
					h.closeWorklets()
					h.ctx.Close()
				}
			}()
		}
	}
	return st
}

// mediaAudioRoute returns the opener the media pipeline should use for
// element n's audio when a MediaElementAudioSourceNode captured it (nil
// otherwise): the element's audio then flows into the audio graph
// instead of the device. Used by media.go (see webapi/TODO.md).
func (w *Window) mediaAudioRoute(n *dom.Node) func(rate, ch int) (pipeline.AudioStream, error) {
	waMu.Lock()
	st := webAudioStates[w]
	var node *webaudio.Node
	if st != nil {
		node = st.routes[n]
	}
	waMu.Unlock()
	if node == nil {
		return nil
	}
	return func(rate, ch int) (pipeline.AudioStream, error) {
		s, err := webaudio.OpenMediaSink(node, rate, ch)
		if err != nil {
			return nil, err
		}
		return s, nil
	}
}

// AudioOutputHost is an optional Host extension: when present, an
// AudioContext renders to the stream it opens; otherwise contexts render
// silently on the wall clock. MediaHost.OpenAudio is used as a fallback.
type AudioOutputHost interface {
	OpenAudioOutput(sampleRate, channels int) (webaudio.Output, error)
}

// ---- hosts ----

type audioCtxHost struct {
	Target
	w        *Window
	ctx      *webaudio.Context
	obj      *js.Object
	dest     *js.Object
	offline  bool
	pending  []func(js.Value) // resume() promises waiting for activation
	rendered js.Value         // OfflineAudioContext result
	started  bool             // startRendering called
	worklet  *audioWorkletObj // audioWorklet, once used (webaudio_worklet.go)
	realms   []*workletRealm  // its AudioWorkletGlobalScope (at most one)
	sinkID   js.Value         // sinkId (webaudio_sink.go); undefined: ""
}

type audioNodeHost struct {
	Target
	w           *Window
	ch          *audioCtxHost
	n           *webaudio.Node
	params      map[string]*js.Object
	buffer      js.Value // AudioBufferSourceNode.buffer
	bufferSet   bool     // AudioBufferSourceNode [[buffer set]] internal slot
	started     bool     // AudioScheduledSourceNode start() succeeded
	media       js.Value // MediaElementAudioSourceNode.mediaElement
	curve       js.Value // WaveShaperNode.curve (a private copy) or null
	ended       bool
	wk          *workletNodeState // AudioWorkletNode (webaudio_worklet.go)
	snapCharge  *waNodeCharge     // AudioBufferSourceNode snapshot budget charge
	curveCharge *waNodeCharge     // WaveShaperNode curve budget charge
}

type audioParamHost struct {
	p           *webaudio.Param
	ch          *audioCtxHost
	curveCharge *waCurveCharge
}

type audioBufferHost struct {
	rate   float64
	length int
	data   *webaudio.Buffer // authoritative for channels without arrays
	arrays []*js.Object     // Float32Array per channel once exposed
}

type periodicWaveHost struct{ pw *webaudio.PeriodicWave }

// waErr maps engine errors to DOM exceptions.
func waErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, webaudio.ErrRange):
		return RangeErr("%s", err.Error())
	case errors.Is(err, webaudio.ErrIndexSize):
		return DOMErr("IndexSizeError", err.Error())
	case errors.Is(err, webaudio.ErrInvalidState), errors.Is(err, webaudio.ErrClosed):
		return DOMErr("InvalidStateError", err.Error())
	case errors.Is(err, webaudio.ErrInvalidAccess), errors.Is(err, webaudio.ErrNotConnected):
		return DOMErr("InvalidAccessError", err.Error())
	case errors.Is(err, webaudio.ErrEncoding):
		return DOMErr("EncodingError", "Unable to decode audio data")
	}
	return DOMErr("NotSupportedError", err.Error())
}

// ---- AudioBuffer storage ----

func newAudioBufferHost(b *webaudio.Buffer) *audioBufferHost {
	return &audioBufferHost{rate: b.Rate, length: b.Length, data: b, arrays: make([]*js.Object, b.Channels())}
}

// array returns channel c as a Float32Array (created on first use).
func (h *audioBufferHost) array(w *Window, c int) *js.Object {
	if h.arrays[c] == nil {
		src := h.data.Data[c]
		b := make([]byte, 4*len(src))
		for i, v := range src {
			binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(v))
		}
		h.arrays[c] = w.rt.NewTypedArray(js.TypedFloat32, b)
	}
	return h.arrays[c]
}

// snapshotBytes returns the newly allocated byte size that snapshot() will
// create (only exposed channels are copied; unexposed channels are shared).
func (h *audioBufferHost) snapshotBytes() int64 {
	exposed := 0
	for _, a := range h.arrays {
		if a != nil {
			exposed++
		}
	}
	return waBufferBytes(exposed, h.length)
}

// snapshot returns the buffer contents for playback ("acquire the
// content"): exposed channels are copied from their arrays, others are
// shared (they are never written after creation).
func (h *audioBufferHost) snapshot() *webaudio.Buffer {
	exposed := false
	for _, a := range h.arrays {
		if a != nil {
			exposed = true
		}
	}
	if !exposed {
		return h.data
	}
	s := &webaudio.Buffer{Rate: h.rate, Length: h.length, Data: make([][]float32, len(h.arrays))}
	for c, a := range h.arrays {
		if a == nil {
			s.Data[c] = h.data.Data[c]
			continue
		}
		d := make([]float32, h.length)
		if b, _, ok := a.TypedArrayBytes(); ok {
			for i := 0; i < h.length && 4*i+4 <= len(b); i++ {
				d[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
			}
		}
		s.Data[c] = d
	}
	return s
}

// float32Arg returns the live bytes of a Float32Array argument.
func float32Arg(c *Call, i int, what string) []byte {
	o := c.Obj(i)
	if o != nil {
		if b, k, ok := o.TypedArrayBytes(); ok && k == js.TypedFloat32 {
			return b
		}
	}
	c.TypeError("Failed to execute '%s': parameter %d is not of type 'Float32Array'.", what, i+1)
	return nil
}

// floatSeq converts a Float32Array or sequence<float> argument.
func (c *Call) floatSeq(v js.Value, what string, limit int) []float32 {
	o := v.Object()
	if o == nil {
		c.TypeError("Failed to execute '%s': The provided value cannot be converted to a sequence.", what)
	}
	if b, k, ok := o.TypedArrayBytes(); ok {
		if k != js.TypedFloat32 {
			c.TypeError("Failed to execute '%s': The provided value is not of type 'Float32Array'.", what)
		}
		if len(b)/4 > limit {
			c.Throw(DOMErr("NotSupportedError", "array too long"))
		}
		out := make([]float32, len(b)/4)
		for i := range out {
			out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
		}
		return out
	}
	n := c.W.toNum(c.Get(o, "length"))
	if !(n >= 0) || n > float64(limit) {
		c.Throw(DOMErr("NotSupportedError", "sequence too long"))
	}
	out := make([]float32, int(n))
	for i := range out {
		f := c.W.toNum(c.Get(o, itoa(i)))
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("Failed to execute '%s': The provided float value is non-finite.", what)
		}
		out[i] = float32(f)
	}
	return out
}

// ---- install ----

func (w *Window) installWebAudio() {
	ctxOf := func(c *Call) *audioCtxHost { return HostAs[*audioCtxHost](c) }
	nodeOf := func(c *Call) *audioNodeHost { return HostAs[*audioNodeHost](c) }
	paramOf := func(c *Call) *audioParamHost { return HostAs[*audioParamHost](c) }
	bufOf := func(c *Call) *audioBufferHost { return HostAs[*audioBufferHost](c) }

	// -- BaseAudioContext --
	base := w.DefineClass("BaseAudioContext", "EventTarget", func(c *Call) js.Value {
		c.TypeError("Illegal constructor")
		return js.Undefined
	}, 0)
	base.Getter("sampleRate", func(c *Call) js.Value { return Num(ctxOf(c).ctx.SampleRate()) })
	base.Getter("currentTime", func(c *Call) js.Value { return Num(ctxOf(c).ctx.CurrentTime()) })
	base.Getter("state", func(c *Call) js.Value { return Str(ctxOf(c).ctx.State().String()) })
	base.Getter("destination", func(c *Call) js.Value { return ctxOf(c).dest.Value() })
	base.Handlers("statechange")
	base.Method("createGain", 0, func(c *Call) js.Value { return w.waCreateNode(c, ctxOf(c), "GainNode", js.Undefined, 0) })
	base.Method("createOscillator", 0, func(c *Call) js.Value {
		return w.waCreateNode(c, ctxOf(c), "OscillatorNode", js.Undefined, 0)
	})
	base.Method("createBufferSource", 0, func(c *Call) js.Value {
		return w.waCreateNode(c, ctxOf(c), "AudioBufferSourceNode", js.Undefined, 0)
	})
	base.Method("createConstantSource", 0, func(c *Call) js.Value {
		return w.waCreateNode(c, ctxOf(c), "ConstantSourceNode", js.Undefined, 0)
	})
	base.Method("createBiquadFilter", 0, func(c *Call) js.Value {
		return w.waCreateNode(c, ctxOf(c), "BiquadFilterNode", js.Undefined, 0)
	})
	base.Method("createDelay", 0, func(c *Call) js.Value {
		max := 1.0
		if c.Has(0) {
			max = c.Finite(0)
		}
		return w.waCreateNode(c, ctxOf(c), "DelayNode", js.Undefined, max)
	})
	base.Method("createStereoPanner", 0, func(c *Call) js.Value {
		return w.waCreateNode(c, ctxOf(c), "StereoPannerNode", js.Undefined, 0)
	})
	base.Method("createChannelSplitter", 0, func(c *Call) js.Value {
		return w.waCreateNode(c, ctxOf(c), "ChannelSplitterNode", js.Undefined, float64(c.ULongOr(0, 6)))
	})
	base.Method("createChannelMerger", 0, func(c *Call) js.Value {
		return w.waCreateNode(c, ctxOf(c), "ChannelMergerNode", js.Undefined, float64(c.ULongOr(0, 6)))
	})
	base.Method("createWaveShaper", 0, func(c *Call) js.Value {
		return w.waCreateNode(c, ctxOf(c), "WaveShaperNode", js.Undefined, 0)
	})
	base.Method("createDynamicsCompressor", 0, func(c *Call) js.Value {
		return w.waCreateNode(c, ctxOf(c), "DynamicsCompressorNode", js.Undefined, 0)
	})
	base.Method("createAnalyser", 0, func(c *Call) js.Value {
		return w.waCreateNode(c, ctxOf(c), "AnalyserNode", js.Undefined, 0)
	})
	base.Method("createBuffer", 3, func(c *Call) js.Value {
		c.Need(3)
		return w.waNewBuffer(c, int(c.ULong(0)), int(c.ULong(1)), c.Num(2))
	})
	base.Method("createPeriodicWave", 2, func(c *Call) js.Value {
		c.Need(2)
		real := c.floatSeq(c.Arg(0), "createPeriodicWave", webaudio.MaxPeriodicWaveCoefficients)
		imag := c.floatSeq(c.Arg(1), "createPeriodicWave", webaudio.MaxPeriodicWaveCoefficients)
		disable := false
		if o := c.Obj(2); o != nil {
			disable = w.toBool(c.Get(o, "disableNormalization"))
		}
		pw, err := webaudio.NewPeriodicWave(real, imag, disable)
		if err != nil {
			c.Throw(waErr(err))
		}
		return w.rt.NewHostObject(w.classes["PeriodicWave"].JS, &periodicWaveHost{pw}).Value()
	})
	base.PromiseMethod("decodeAudioData", 1, func(c *Call) js.Value {
		h := ctxOf(c)
		c.Need(1)
		o := c.Obj(0)
		data, ok := []byte(nil), false
		if o != nil {
			data, ok = o.ArrayBufferBytes()
		}
		if !ok {
			c.TypeError("Failed to execute 'decodeAudioData' on 'BaseAudioContext': parameter 1 is not of type 'ArrayBuffer'.")
		}
		success, failure := c.Func(1), c.Func(2)
		p, resolve, reject := w.NewPromise()
		if len(data) > 256<<20 {
			if b, ok := o.DetachArrayBuffer(); ok {
				_ = b
			}
			w.Post("webaudio", func() {
				ev := w.ErrorValue(DOMErr("EncodingError", "Unable to decode audio data"))
				if failure != nil {
					if _, err := w.rt.Call(failure.Value(), js.Undefined, ev); err != nil {
						w.reportException(err)
					}
				}
				reject(ev)
			})
			return p.Value()
		}
		select {
		case waDecodePending <- struct{}{}:
		default:
			if b, ok := o.DetachArrayBuffer(); ok {
				_ = b
			}
			w.Post("webaudio", func() {
				ev := w.ErrorValue(DOMErr("QuotaExceededError", "Too many pending audio decodes."))
				if failure != nil {
					if _, err := w.rt.Call(failure.Value(), js.Undefined, ev); err != nil {
						w.reportException(err)
					}
				}
				reject(ev)
			})
			return p.Value()
		}
		// The spec detaches the buffer; copy instead so the decoder never
		// races with script (the page keeps a usable buffer, harmless).
		cp := append([]byte(nil), data...)
		if b, ok := o.DetachArrayBuffer(); ok {
			_ = b
		}
		rate := h.ctx.SampleRate()
		wctx := w.ctx
		go func() {
			defer func() { <-waDecodePending }()
			select {
			case waDecodeSem <- struct{}{}: // bounded concurrent decodes (M4)
			case <-wctx.Done():
				return
			}
			var buf *webaudio.Buffer
			var err error
			func() {
				defer func() {
					<-waDecodeSem
					if r := recover(); r != nil {
						buf, err = nil, webaudio.ErrEncoding
					}
				}()
				buf, err = webaudio.DecodeAudioData(cp, rate)
			}()
			if wctx.Err() != nil {
				return
			}
			w.Post("webaudio", func() {
				if err == nil && !w.waFits(waBufferBytes(buf.Channels(), buf.Length)) {
					buf, err = nil, errors.New("not enough memory for the decoded audio")
				}
				if err == nil {
					w.waChargeBuffer(buf)
				}
				if err != nil {
					ev := w.ErrorValue(waErr(err))
					if failure != nil {
						if _, err := w.rt.Call(failure.Value(), js.Undefined, ev); err != nil {
							w.reportException(err)
						}
					}
					reject(ev)
					return
				}
				bv := w.rt.NewHostObject(w.classes["AudioBuffer"].JS, newAudioBufferHost(buf)).Value()
				if success != nil {
					if _, err := w.rt.Call(success.Value(), js.Undefined, bv); err != nil {
						w.reportException(err)
					}
				}
				resolve(bv)
			})
		}()
		return p.Value()
	})

	// -- AudioContext --
	ac := w.DefineClass("AudioContext", "BaseAudioContext", func(c *Call) js.Value {
		rate := 0.0
		if o := c.Obj(0); o != nil {
			if v := c.Get(o, "sampleRate"); !v.IsUndefined() {
				rate = w.toNum(v)
				if !(rate >= webaudio.MinSampleRate && rate <= webaudio.MaxSampleRate) {
					c.Throw(DOMErr("NotSupportedError", "The hardware sample rate provided ("+w.toStr(Num(rate))+") is outside the range [3000, 768000]."))
				}
			}
		} else if c.Has(0) && !c.Arg(0).IsNull() {
			c.TypeError("Failed to construct 'AudioContext': The provided value is not of type 'AudioContextOptions'.")
		}
		ctx, err := webaudio.NewContext(webaudio.Options{
			SampleRate: rate,
			Open:       w.waOpener(),
			Post:       func(fn func()) { w.Post("webaudio", fn) },
		})
		if err != nil {
			c.Throw(waErr(err))
		}
		h := w.waInitContext(c.This.Object(), ctx, false)
		if w.waAllowedToStart() {
			ctx.Resume()
		} else {
			w.consoleOut("warn", "The AudioContext was not allowed to start. It must be resumed (or created) after a user gesture on the page.")
		}
		_ = h
		return js.Undefined
	}, 0)
	ac.Getter("baseLatency", func(c *Call) js.Value { return Num(ctxOf(c).ctx.BaseLatency()) })
	ac.Getter("outputLatency", func(c *Call) js.Value { return Num(ctxOf(c).ctx.OutputLatency()) })
	ac.Method("getOutputTimestamp", 0, func(c *Call) js.Value {
		h := ctxOf(c)
		o := w.rt.NewObject()
		o.Set(w.rt, "contextTime", Num(h.ctx.CurrentTime()))
		o.Set(w.rt, "performanceTime", Num(w.nowMS())) // clamped (timeclamp.go)
		return o.Value()
	})
	ac.PromiseMethod("resume", 0, func(c *Call) js.Value {
		h := ctxOf(c)
		if h.ctx.State() == webaudio.StateClosed {
			return w.RejectedPromise(DOMErr("InvalidStateError", "Cannot resume a closed AudioContext."))
		}
		p, resolve, _ := w.NewPromise()
		if !w.waAllowedToStart() {
			if len(h.pending) < 64 {
				h.pending = append(h.pending, resolve)
			}
			return p.Value()
		}
		h.ctx.Resume()
		for _, r := range h.pending {
			r(js.Undefined)
		}
		h.pending = nil
		resolve(js.Undefined)
		return p.Value()
	})
	ac.PromiseMethod("suspend", 0, func(c *Call) js.Value {
		h := ctxOf(c)
		if err := h.ctx.Suspend(); err != nil {
			return w.RejectedPromise(waErr(err))
		}
		return w.ResolvedPromise(js.Undefined)
	})
	ac.PromiseMethod("close", 0, func(c *Call) js.Value {
		h := ctxOf(c)
		// worklets first, before anything that takes the engine lock
		// (State, Close): a running process() holds it until interrupted
		// (a closed context's worklets are already stopped)
		h.closeWorklets()
		if h.ctx.State() == webaudio.StateClosed {
			return w.RejectedPromise(DOMErr("InvalidStateError", "Cannot close a closed AudioContext."))
		}
		h.ctx.Close()
		st := w.webAudioSt()
		waMu.Lock()
		delete(st.contexts, h)
		waMu.Unlock()
		return w.ResolvedPromise(js.Undefined)
	})
	ac.Method("createMediaElementSource", 1, func(c *Call) js.Value {
		c.Need(1)
		el := c.ElementArg(0)
		if !el.IsHTMLElement("audio") && !el.IsHTMLElement("video") {
			c.TypeError("Failed to execute 'createMediaElementSource' on 'AudioContext': parameter 1 is not of type 'HTMLMediaElement'.")
		}
		return w.waCreateNode(c, ctxOf(c), "MediaElementAudioSourceNode", c.Arg(0), 0)
	})

	// -- OfflineAudioContext --
	oac := w.DefineClass("OfflineAudioContext", "BaseAudioContext", func(c *Call) js.Value {
		c.Need(1)
		var ch, length int
		var rate float64
		if o := c.Obj(0); o != nil && len(c.Args) == 1 {
			ch = int(toUint32(w.toNum(c.Get(o, "numberOfChannels"))))
			if v := c.Get(o, "numberOfChannels"); v.IsUndefined() {
				ch = 1
			}
			lv, rv := c.Get(o, "length"), c.Get(o, "sampleRate")
			if lv.IsUndefined() || rv.IsUndefined() {
				c.TypeError("Failed to construct 'OfflineAudioContext': required member missing.")
			}
			length, rate = int(toUint32(w.toNum(lv))), w.toNum(rv)
		} else {
			c.Need(3)
			ch, length, rate = int(c.ULong(0)), int(c.ULong(1)), c.Num(2)
		}
		// the render target is reserved up front (security review 3, M4)
		if !w.waFits(waBufferBytes(ch, length)) {
			c.Throw(DOMErr("NotSupportedError", "Failed to construct 'OfflineAudioContext': not enough memory for the rendered buffer."))
		}
		ctx, err := webaudio.NewOfflineContext(ch, length, rate, func(fn func()) { w.Post("webaudio", fn) })
		if err != nil {
			c.Throw(DOMErr("NotSupportedError", "Failed to construct 'OfflineAudioContext': invalid number of channels, length or sample rate."))
		}
		wc := weak.Make(ctx)
		w.waCharge(waBufferBytes(ch, length), func() bool { return wc.Value() != nil })
		w.waInitContext(c.This.Object(), ctx, true)
		return js.Undefined
	}, 1)
	oac.Getter("length", func(c *Call) js.Value { return Int(ctxOf(c).ctx.Length()) })
	oac.Handlers("complete")
	oac.PromiseMethod("startRendering", 0, func(c *Call) js.Value {
		h := ctxOf(c)
		if h.started {
			return w.RejectedPromise(DOMErr("InvalidStateError", "cannot call startRendering more than once"))
		}
		h.started = true
		p, resolve, reject := w.NewPromise()
		err := h.ctx.StartRendering(func(b *webaudio.Buffer, err error) {
			if err != nil {
				reject(w.ErrorValue(waErr(err)))
				return
			}
			w.waChargeBuffer(b)
			bv := w.rt.NewHostObject(w.classes["AudioBuffer"].JS, newAudioBufferHost(b)).Value()
			h.rendered = bv
			ev := dom.NewEvent("complete", false, false)
			ev.Interface = "OfflineAudioCompletionEvent"
			d := &EventData{}
			d.setValue("renderedBuffer", bv)
			ev.Detail = d
			w.DispatchTo(h, ev)
			resolve(bv)
		})
		if err != nil {
			return w.RejectedPromise(waErr(err))
		}
		return p.Value()
	})
	oac.PromiseMethod("suspend", 1, func(c *Call) js.Value {
		h := ctxOf(c)
		c.Need(1)
		t := c.Num(0)
		p, resolve, reject := w.NewPromise()
		err := h.ctx.SuspendAt(t, func() { resolve(js.Undefined) })
		if err != nil {
			msg := fmt.Sprintf("Failed to execute 'suspend' on 'OfflineAudioContext': cannot schedule a suspend at %g seconds.", t)
			if errors.Is(err, webaudio.ErrRange) {
				reject(w.ErrorValue(RangeErr("%s", msg)))
			} else {
				reject(w.ErrorValue(DOMErr("InvalidStateError", msg)))
			}
		}
		return p.Value()
	})
	oac.PromiseMethod("resume", 0, func(c *Call) js.Value {
		h := ctxOf(c)
		if err := h.ctx.ResumeOffline(); err != nil {
			return w.RejectedPromise(DOMErr("InvalidStateError", "Failed to execute 'resume' on 'OfflineAudioContext': cannot resume an offline context that has not started."))
		}
		return w.ResolvedPromise(js.Undefined)
	})

	evc := w.DefineClass("OfflineAudioCompletionEvent", "Event", func(c *Call) js.Value {
		c.TypeError("Failed to construct 'OfflineAudioCompletionEvent': use OfflineAudioContext")
		return js.Undefined
	}, 2)
	evc.Getter("renderedBuffer", func(c *Call) js.Value {
		ev, ok := c.Host().(*dom.Event)
		if !ok {
			c.TypeError("Illegal invocation")
		}
		if d := eventData(ev); d != nil {
			return d.value("renderedBuffer")
		}
		return js.Null
	})

	// -- AudioNode --
	an := w.DefineClass("AudioNode", "EventTarget", func(c *Call) js.Value {
		c.TypeError("Illegal constructor")
		return js.Undefined
	}, 0)
	an.Getter("context", func(c *Call) js.Value { return nodeOf(c).ch.obj.Value() })
	an.Getter("numberOfInputs", func(c *Call) js.Value { return Int(nodeOf(c).n.NumberOfInputs()) })
	an.Getter("numberOfOutputs", func(c *Call) js.Value { return Int(nodeOf(c).n.NumberOfOutputs()) })
	an.Prop("channelCount", func(c *Call) js.Value { return Int(nodeOf(c).n.ChannelCount()) }, func(c *Call, v js.Value) {
		c.Check(waErr(nodeOf(c).n.SetChannelCount(int(toUint32(w.toNum(v))))))
	})
	an.Prop("channelCountMode", func(c *Call) js.Value {
		switch nodeOf(c).n.ChannelCountMode() {
		case webaudio.ModeClampedMax:
			return Str("clamped-max")
		case webaudio.ModeExplicit:
			return Str("explicit")
		}
		return Str("max")
	}, func(c *Call, v js.Value) {
		var m webaudio.ChannelCountMode
		switch w.toStr(v) {
		case "max":
			m = webaudio.ModeMax
		case "clamped-max":
			m = webaudio.ModeClampedMax
		case "explicit":
			m = webaudio.ModeExplicit
		default:
			return
		}
		c.Check(waErr(nodeOf(c).n.SetChannelCountMode(m)))
	})
	an.Prop("channelInterpretation", func(c *Call) js.Value {
		if nodeOf(c).n.ChannelInterpretation() == webaudio.InterpDiscrete {
			return Str("discrete")
		}
		return Str("speakers")
	}, func(c *Call, v js.Value) {
		switch w.toStr(v) {
		case "speakers":
			c.Check(waErr(nodeOf(c).n.SetChannelInterpretation(webaudio.InterpSpeakers)))
		case "discrete":
			c.Check(waErr(nodeOf(c).n.SetChannelInterpretation(webaudio.InterpDiscrete)))
		}
	})
	an.Method("connect", 1, func(c *Call) js.Value {
		h := nodeOf(c)
		c.Need(1)
		out := int(c.ULongOr(1, 0))
		if dn, ok := ArgHost[*audioNodeHost](c, 0); ok {
			in := int(c.ULongOr(2, 0))
			c.Check(waErr(h.n.Connect(dn.n, out, in)))
			return c.Arg(0)
		}
		if ph, ok := ArgHost[*audioParamHost](c, 0); ok {
			c.Check(waErr(h.n.ConnectParam(ph.p, out)))
			return js.Undefined
		}
		c.TypeError("Failed to execute 'connect' on 'AudioNode': Overload resolution failed.")
		return js.Undefined
	})
	an.Method("disconnect", 0, func(c *Call) js.Value {
		h := nodeOf(c)
		if !c.Has(0) {
			h.n.Disconnect(-1, nil, -1, nil)
			return js.Undefined
		}
		if dn, ok := ArgHost[*audioNodeHost](c, 0); ok {
			out, in := -1, -1
			if c.Has(1) {
				out = int(c.ULong(1))
			}
			if c.Has(2) {
				in = int(c.ULong(2))
			}
			c.Check(waErr(h.n.Disconnect(out, dn.n, in, nil)))
			return js.Undefined
		}
		if ph, ok := ArgHost[*audioParamHost](c, 0); ok {
			out := -1
			if c.Has(1) {
				out = int(c.ULong(1))
			}
			c.Check(waErr(h.n.Disconnect(out, nil, -1, ph.p)))
			return js.Undefined
		}
		if c.Arg(0).IsObject() {
			c.TypeError("Failed to execute 'disconnect' on 'AudioNode': Overload resolution failed.")
		}
		c.Check(waErr(h.n.Disconnect(int(c.ULong(0)), nil, -1, nil)))
		return js.Undefined
	})

	dn := w.DefineClass("AudioDestinationNode", "AudioNode", func(c *Call) js.Value {
		c.TypeError("Illegal constructor")
		return js.Undefined
	}, 0)
	dn.Getter("maxChannelCount", func(c *Call) js.Value { return Int(nodeOf(c).ch.ctx.MaxChannelCount()) })

	// -- AudioParam --
	ap := w.DefineClass("AudioParam", "", func(c *Call) js.Value {
		c.TypeError("Illegal constructor")
		return js.Undefined
	}, 0)
	ap.Prop("value", func(c *Call) js.Value {
		h := paramOf(c)
		var v float64
		h.ch.ctx.Do(func() { v = h.p.Value() })
		return Num(float64(float32(v)))
	}, func(c *Call, v js.Value) {
		h := paramOf(c)
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("Failed to set the 'value' property on 'AudioParam': The provided float value is non-finite.")
		}
		h.ch.ctx.Do(func() { h.p.SetValueAttribute(float64(float32(f))) })
	})
	ap.Getter("defaultValue", func(c *Call) js.Value { return Num(float64(float32(paramOf(c).p.Default))) })
	ap.Getter("minValue", func(c *Call) js.Value { return Num(float64(float32(paramOf(c).p.Min))) })
	ap.Getter("maxValue", func(c *Call) js.Value { return Num(float64(float32(paramOf(c).p.Max))) })
	ap.Prop("automationRate", func(c *Call) js.Value {
		h := paramOf(c)
		r := webaudio.ARate
		h.ch.ctx.Do(func() { r = h.p.Rate })
		if r == webaudio.KRate {
			return Str("k-rate")
		}
		return Str("a-rate")
	}, func(c *Call, v js.Value) {
		h := paramOf(c)
		var r webaudio.AutomationRate
		switch w.toStr(v) {
		case "a-rate":
			r = webaudio.ARate
		case "k-rate":
			r = webaudio.KRate
		default:
			return
		}
		var err error
		h.ch.ctx.Do(func() {
			if h.p.FixedRate && r != h.p.Rate {
				err = webaudio.ErrInvalidState
				return
			}
			h.p.Rate = r
		})
		c.Check(waErr(err))
	})
	// automation: the arguments are converted (which may run page script
	// through valueOf) before the context lock is taken, and the *Call is
	// not captured by the closure run under the lock.
	automation := func(name string, n int, args func(c *Call) func(p *webaudio.Param) error) {
		ap.Method(name, n, func(c *Call) js.Value {
			h := paramOf(c)
			c.Need(n)
			op := args(c)
			var err error
			h.ch.ctx.Do(func() { err = op(h.p) })
			c.Check(waErr(err))
			return c.This
		})
	}
	finite := func(c *Call, i int) float64 { return c.Finite(i) }
	automation("setValueAtTime", 2, func(c *Call) func(p *webaudio.Param) error {
		v, t := float64(float32(finite(c, 0))), finite(c, 1)
		return func(p *webaudio.Param) error { return p.SetValueAtTime(v, t) }
	})
	automation("linearRampToValueAtTime", 2, func(c *Call) func(p *webaudio.Param) error {
		v, t := float64(float32(finite(c, 0))), finite(c, 1)
		return func(p *webaudio.Param) error { return p.LinearRampToValueAtTime(v, t) }
	})
	automation("exponentialRampToValueAtTime", 2, func(c *Call) func(p *webaudio.Param) error {
		v, t := float64(float32(finite(c, 0))), finite(c, 1)
		return func(p *webaudio.Param) error { return p.ExponentialRampToValueAtTime(v, t) }
	})
	automation("setTargetAtTime", 3, func(c *Call) func(p *webaudio.Param) error {
		v, t, k := float64(float32(finite(c, 0))), finite(c, 1), float64(float32(finite(c, 2)))
		return func(p *webaudio.Param) error { return p.SetTargetAtTime(v, t, k) }
	})
	ap.Method("setValueCurveAtTime", 3, func(c *Call) js.Value {
		h := paramOf(c)
		c.Need(3)
		curve := c.floatSeq(c.Arg(0), "setValueCurveAtTime", 1<<20)
		t, d := finite(c, 1), finite(c, 2)
		bytes := int64(len(curve)) * 4
		if !w.waFitsAll(bytes) {
			c.Throw(DOMErr("NotSupportedError", "Failed to execute 'setValueCurveAtTime' on 'AudioParam': not enough memory for the curve."))
		}
		var err error
		h.ch.ctx.Do(func() { err = h.p.SetValueCurveAtTime(curve, t, d) })
		c.Check(waErr(err))
		w.waSyncParamCurves(h)
		return c.This
	})
	ap.Method("cancelScheduledValues", 1, func(c *Call) js.Value {
		h := paramOf(c)
		c.Need(1)
		t := finite(c, 0)
		var err error
		h.ch.ctx.Do(func() { err = h.p.CancelScheduledValues(t) })
		c.Check(waErr(err))
		w.waSyncParamCurves(h)
		return c.This
	})
	ap.Method("cancelAndHoldAtTime", 1, func(c *Call) js.Value {
		h := paramOf(c)
		c.Need(1)
		t := finite(c, 0)
		var err error
		h.ch.ctx.Do(func() { err = h.p.CancelAndHoldAtTime(t) })
		c.Check(waErr(err))
		w.waSyncParamCurves(h)
		return c.This
	})

	// -- AudioScheduledSourceNode --
	ss := w.DefineClass("AudioScheduledSourceNode", "AudioNode", func(c *Call) js.Value {
		c.TypeError("Illegal constructor")
		return js.Undefined
	}, 0)
	ss.Handlers("ended")
	ss.Method("start", 0, func(c *Call) js.Value {
		h := nodeOf(c)
		when := 0.0
		if c.Has(0) {
			when = c.Finite(0)
		}
		if when < 0 {
			c.RangeError("Failed to execute 'start' on 'AudioScheduledSourceNode': The start time provided (%g) is less than the minimum bound (0).", when)
		}
		if h.n.Kind == "AudioBufferSourceNode" {
			offset, dur := 0.0, -1.0
			if c.Has(1) {
				offset = c.Finite(1)
			}
			if c.Has(2) {
				dur = c.Finite(2)
				if dur < 0 {
					c.RangeError("Failed to execute 'start' on 'AudioBufferSourceNode': The duration provided (%g) is less than the minimum bound (0).", dur)
				}
			}
			if offset < 0 {
				c.RangeError("Failed to execute 'start' on 'AudioBufferSourceNode': The offset provided (%g) is less than the minimum bound (0).", offset)
			}
			if !h.started && h.buffer.IsObject() {
				if bh, ok := h.buffer.Object().Host().(*audioBufferHost); ok {
					w.waSetBufferSnapshot(c, h, bh, true, "execute 'start'")
				}
			}
			c.Check(waErr(webaudio.StartBuffer(h.n, when, offset, dur)))
			h.started = true
			return js.Undefined
		}
		c.Check(waErr(webaudio.Start(h.n, when)))
		return js.Undefined
	})
	ss.Method("stop", 0, func(c *Call) js.Value {
		h := nodeOf(c)
		when := 0.0
		if c.Has(0) {
			when = c.Finite(0)
		}
		if when < 0 {
			c.RangeError("Failed to execute 'stop' on 'AudioScheduledSourceNode': The stop time provided (%g) is less than the minimum bound (0).", when)
		}
		c.Check(waErr(webaudio.Stop(h.n, when)))
		return js.Undefined
	})

	paramGetter := func(cl *Class, name string) {
		cl.Getter(name, func(c *Call) js.Value { return nodeOf(c).params[name].Value() })
	}
	nodeCtor := func(kind string) Fn {
		return func(c *Call) js.Value {
			c.Need(1)
			ch, ok := ArgHost[*audioCtxHost](c, 0)
			if !ok {
				c.TypeError("Failed to construct '%s': parameter 1 is not of type 'BaseAudioContext'.", kind)
			}
			var media js.Value = js.Undefined
			if kind == "MediaElementAudioSourceNode" {
				o := c.Obj(1)
				if o == nil {
					c.TypeError("Failed to construct '%s': parameter 2 is not of type 'MediaElementAudioSourceOptions'.", kind)
				}
				media = c.Get(o, "mediaElement")
				if n, ok := media.Object().Host().(*dom.Node); !ok || !media.IsObject() || !(n.IsHTMLElement("audio") || n.IsHTMLElement("video")) {
					c.TypeError("Failed to construct '%s': member mediaElement is not of type 'HTMLMediaElement'.", kind)
				}
				if ch.offline {
					c.TypeError("Failed to construct '%s': parameter 1 is not of type 'AudioContext'.", kind)
				}
			}
			arg := 0.0
			opt := c.Obj(1)
			optNum := func(name string, def float64) float64 {
				if opt == nil {
					return def
				}
				v := c.Get(opt, name)
				if v.IsUndefined() {
					return def
				}
				return w.toNum(v)
			}
			switch kind {
			case "DelayNode":
				arg = optNum("maxDelayTime", 1)
			case "ChannelSplitterNode":
				arg = float64(toUint32(optNum("numberOfOutputs", 6)))
			case "ChannelMergerNode":
				arg = float64(toUint32(optNum("numberOfInputs", 6)))
			}
			w.waBuildNode(c, ch, kind, c.This.Object(), media, arg)
			w.waApplyOptions(c, nodeOf(c), c.Arg(1))
			return js.Undefined
		}
	}

	// -- OscillatorNode --
	osc := w.DefineClass("OscillatorNode", "AudioScheduledSourceNode", nodeCtor("OscillatorNode"), 1)
	paramGetter(osc, "frequency")
	paramGetter(osc, "detune")
	osc.Prop("type", func(c *Call) js.Value { return Str(webaudio.OscillatorType(nodeOf(c).n)) }, func(c *Call, v js.Value) {
		c.Check(waErr(webaudio.SetOscillatorType(nodeOf(c).n, w.toStr(v))))
	})
	osc.Method("setPeriodicWave", 1, func(c *Call) js.Value {
		c.Need(1)
		pw, ok := ArgHost[*periodicWaveHost](c, 0)
		if !ok {
			c.TypeError("Failed to execute 'setPeriodicWave' on 'OscillatorNode': parameter 1 is not of type 'PeriodicWave'.")
		}
		webaudio.SetPeriodicWave(nodeOf(c).n, pw.pw)
		return js.Undefined
	})

	// -- AudioBufferSourceNode --
	abs := w.DefineClass("AudioBufferSourceNode", "AudioScheduledSourceNode", nodeCtor("AudioBufferSourceNode"), 1)
	paramGetter(abs, "playbackRate")
	paramGetter(abs, "detune")
	abs.Prop("buffer", func(c *Call) js.Value {
		h := nodeOf(c)
		if h.buffer.IsUndefined() {
			return js.Null
		}
		return h.buffer
	}, func(c *Call, v js.Value) {
		h := nodeOf(c)
		if v.IsNull() {
			h.buffer = js.Null
			webaudio.SetBuffer(h.n, nil)
			w.waSetNodeCharge(&h.snapCharge, h.n, 0)
			return
		}
		bh, ok := v.Object().Host().(*audioBufferHost)
		if !v.IsObject() || !ok {
			c.TypeError("Failed to set the 'buffer' property on 'AudioBufferSourceNode': The provided value is not of type 'AudioBuffer'.")
		}
		if h.bufferSet {
			c.DOMError("InvalidStateError", "Cannot set buffer to non-null after it has been already been set to a non-null buffer")
		}
		w.waSetBufferSnapshot(c, h, bh, false, "set the 'buffer' property")
		h.buffer = v
		h.bufferSet = true
	})
	loopProp := func(name string, get func(l bool, s, e float64) js.Value, set func(c *Call, h *audioNodeHost, v js.Value)) {
		abs.Prop(name, func(c *Call) js.Value {
			h := nodeOf(c)
			l, s, e := h.loopState()
			return get(l, s, e)
		}, func(c *Call, v js.Value) { set(c, nodeOf(c), v) })
	}
	loopProp("loop", func(l bool, _, _ float64) js.Value { return Bool(l) }, func(c *Call, h *audioNodeHost, v js.Value) {
		_, s, e := h.loopState()
		webaudio.SetLoop(h.n, w.toBool(v), s, e)
	})
	loopProp("loopStart", func(_ bool, s, _ float64) js.Value { return Num(s) }, func(c *Call, h *audioNodeHost, v js.Value) {
		l, _, e := h.loopState()
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("The provided double value is non-finite.")
		}
		webaudio.SetLoop(h.n, l, f, e)
	})
	loopProp("loopEnd", func(_ bool, _, e float64) js.Value { return Num(e) }, func(c *Call, h *audioNodeHost, v js.Value) {
		l, s, _ := h.loopState()
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("The provided double value is non-finite.")
		}
		webaudio.SetLoop(h.n, l, s, f)
	})

	// -- ConstantSourceNode, GainNode --
	cs := w.DefineClass("ConstantSourceNode", "AudioScheduledSourceNode", nodeCtor("ConstantSourceNode"), 1)
	paramGetter(cs, "offset")
	gn := w.DefineClass("GainNode", "AudioNode", nodeCtor("GainNode"), 1)
	paramGetter(gn, "gain")

	// -- AnalyserNode --
	ana := w.DefineClass("AnalyserNode", "AudioNode", nodeCtor("AnalyserNode"), 1)
	anOf := func(c *Call) webaudio.Analyser {
		a, ok := webaudio.AsAnalyser(nodeOf(c).n)
		if !ok {
			c.TypeError("Illegal invocation")
		}
		return a
	}
	ana.Prop("fftSize", func(c *Call) js.Value { return Int(anOf(c).FFTSize()) }, func(c *Call, v js.Value) {
		c.Check(waErr(anOf(c).SetFFTSize(int(toUint32(w.toNum(v))))))
	})
	ana.Getter("frequencyBinCount", func(c *Call) js.Value { return Int(anOf(c).FFTSize() / 2) })
	ana.Prop("minDecibels", func(c *Call) js.Value { lo, _ := anOf(c).Decibels(); return Num(lo) }, func(c *Call, v js.Value) {
		a := anOf(c)
		_, hi := a.Decibels()
		c.Check(waErr(a.SetDecibels(w.toNum(v), hi)))
	})
	ana.Prop("maxDecibels", func(c *Call) js.Value { _, hi := anOf(c).Decibels(); return Num(hi) }, func(c *Call, v js.Value) {
		a := anOf(c)
		lo, _ := a.Decibels()
		c.Check(waErr(a.SetDecibels(lo, w.toNum(v))))
	})
	ana.Prop("smoothingTimeConstant", func(c *Call) js.Value { return Num(anOf(c).Smoothing()) }, func(c *Call, v js.Value) {
		c.Check(waErr(anOf(c).SetSmoothing(w.toNum(v))))
	})
	ana.Method("getFloatFrequencyData", 1, func(c *Call) js.Value {
		c.Need(1)
		b := float32Arg(c, 0, "getFloatFrequencyData")
		a := anOf(c)
		spec := make([]float64, min(len(b)/4, a.FFTSize()/2))
		a.Frequency(spec)
		for i, v := range spec {
			binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(float32(v)))
		}
		return js.Undefined
	})
	ana.Method("getByteFrequencyData", 1, func(c *Call) js.Value {
		c.Need(1)
		o := c.Obj(0)
		b, k, ok := []byte(nil), js.TypedArrayKind(0), false
		if o != nil {
			b, k, ok = o.TypedArrayBytes()
		}
		if !ok || k != js.TypedUint8 {
			c.TypeError("Failed to execute 'getByteFrequencyData' on 'AnalyserNode': parameter 1 is not of type 'Uint8Array'.")
		}
		a := anOf(c)
		lo, hi := a.Decibels()
		spec := make([]float64, min(len(b), a.FFTSize()/2))
		a.Frequency(spec)
		for i, v := range spec {
			s := 255 * (v - lo) / (hi - lo)
			b[i] = byte(math.Max(0, math.Min(255, math.Floor(s))))
		}
		return js.Undefined
	})
	ana.Method("getFloatTimeDomainData", 1, func(c *Call) js.Value {
		c.Need(1)
		b := float32Arg(c, 0, "getFloatTimeDomainData")
		a := anOf(c)
		td := make([]float32, min(len(b)/4, a.FFTSize()))
		a.TimeDomain(td)
		for i, v := range td {
			binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(v))
		}
		return js.Undefined
	})
	ana.Method("getByteTimeDomainData", 1, func(c *Call) js.Value {
		c.Need(1)
		o := c.Obj(0)
		b, k, ok := []byte(nil), js.TypedArrayKind(0), false
		if o != nil {
			b, k, ok = o.TypedArrayBytes()
		}
		if !ok || k != js.TypedUint8 {
			c.TypeError("Failed to execute 'getByteTimeDomainData' on 'AnalyserNode': parameter 1 is not of type 'Uint8Array'.")
		}
		a := anOf(c)
		td := make([]float32, min(len(b), a.FFTSize()))
		a.TimeDomain(td)
		for i, v := range td {
			b[i] = byte(math.Max(0, math.Min(255, math.Floor(128*(1+float64(v))))))
		}
		return js.Undefined
	})

	// -- MediaElementAudioSourceNode --
	mes := w.DefineClass("MediaElementAudioSourceNode", "AudioNode", nodeCtor("MediaElementAudioSourceNode"), 2)
	mes.Getter("mediaElement", func(c *Call) js.Value { return nodeOf(c).media })

	// -- BiquadFilterNode --
	bq := w.DefineClass("BiquadFilterNode", "AudioNode", nodeCtor("BiquadFilterNode"), 1)
	for _, name := range []string{"frequency", "detune", "Q", "gain"} {
		paramGetter(bq, name)
	}
	bq.Prop("type", func(c *Call) js.Value { return Str(webaudio.BiquadType(nodeOf(c).n)) }, func(c *Call, v js.Value) {
		webaudio.SetBiquadType(nodeOf(c).n, w.toStr(v))
	})
	bq.Method("getFrequencyResponse", 3, func(c *Call) js.Value {
		c.Need(3)
		fb := float32Arg(c, 0, "getFrequencyResponse")
		mb := float32Arg(c, 1, "getFrequencyResponse")
		pb := float32Arg(c, 2, "getFrequencyResponse")
		if len(mb) != len(fb) || len(pb) != len(fb) {
			c.DOMError("InvalidAccessError", "Failed to execute 'getFrequencyResponse' on 'BiquadFilterNode': the arrays must have the same length.")
		}
		n := len(fb) / 4
		f, m, ph := make([]float32, n), make([]float32, n), make([]float32, n)
		for i := range f {
			f[i] = math.Float32frombits(binary.LittleEndian.Uint32(fb[4*i:]))
		}
		webaudio.BiquadFrequencyResponse(nodeOf(c).n, f, m, ph)
		for i := 0; i < n; i++ {
			binary.LittleEndian.PutUint32(mb[4*i:], math.Float32bits(m[i]))
			binary.LittleEndian.PutUint32(pb[4*i:], math.Float32bits(ph[i]))
		}
		return js.Undefined
	})
	// -- DelayNode, StereoPannerNode, ChannelSplitterNode, ChannelMergerNode --
	dl := w.DefineClass("DelayNode", "AudioNode", nodeCtor("DelayNode"), 1)
	paramGetter(dl, "delayTime")
	sp := w.DefineClass("StereoPannerNode", "AudioNode", nodeCtor("StereoPannerNode"), 1)
	paramGetter(sp, "pan")
	w.DefineClass("ChannelSplitterNode", "AudioNode", nodeCtor("ChannelSplitterNode"), 1)
	w.DefineClass("ChannelMergerNode", "AudioNode", nodeCtor("ChannelMergerNode"), 1)

	// -- WaveShaperNode --
	wsh := w.DefineClass("WaveShaperNode", "AudioNode", nodeCtor("WaveShaperNode"), 1)
	wsh.Prop("curve", func(c *Call) js.Value { return nodeOf(c).curve }, func(c *Call, v js.Value) {
		w.waSetCurve(c, nodeOf(c), v)
	})
	wsh.Prop("oversample", func(c *Call) js.Value { return Str(webaudio.WaveShaperOversample(nodeOf(c).n, "")) }, func(c *Call, v js.Value) {
		webaudio.WaveShaperOversample(nodeOf(c).n, w.toStr(v))
	})

	// -- DynamicsCompressorNode --
	dc := w.DefineClass("DynamicsCompressorNode", "AudioNode", nodeCtor("DynamicsCompressorNode"), 1)
	for _, name := range []string{"threshold", "knee", "ratio", "attack", "release"} {
		paramGetter(dc, name)
	}
	dc.Getter("reduction", func(c *Call) js.Value { return Num(float64(float32(webaudio.CompressorReduction(nodeOf(c).n)))) })

	// -- AudioBuffer --
	ab := w.DefineClass("AudioBuffer", "", func(c *Call) js.Value {
		c.Need(1)
		o := c.Obj(0)
		if o == nil {
			c.TypeError("Failed to construct 'AudioBuffer': parameter 1 is not of type 'AudioBufferOptions'.")
		}
		lv, rv := c.Get(o, "length"), c.Get(o, "sampleRate")
		if lv.IsUndefined() || rv.IsUndefined() {
			c.TypeError("Failed to construct 'AudioBuffer': required member missing.")
		}
		ch := 1
		if v := c.Get(o, "numberOfChannels"); !v.IsUndefined() {
			ch = int(toUint32(w.toNum(v)))
		}
		length := int(toUint32(w.toNum(lv)))
		if !w.waFits(waBufferBytes(ch, length)) {
			c.Throw(DOMErr("NotSupportedError", "Failed to construct 'AudioBuffer': not enough memory for the buffer."))
		}
		b, err := webaudio.NewBuffer(ch, length, w.toNum(rv))
		if err != nil {
			c.Throw(DOMErr("NotSupportedError", "Failed to construct 'AudioBuffer': invalid number of channels, length or sample rate."))
		}
		w.waChargeBuffer(b)
		c.This.Object().SetHost(newAudioBufferHost(b))
		return js.Undefined
	}, 1)
	ab.Getter("sampleRate", func(c *Call) js.Value { return Num(bufOf(c).rate) })
	ab.Getter("length", func(c *Call) js.Value { return Int(bufOf(c).length) })
	ab.Getter("duration", func(c *Call) js.Value { return Num(float64(bufOf(c).length) / bufOf(c).rate) })
	ab.Getter("numberOfChannels", func(c *Call) js.Value { return Int(len(bufOf(c).arrays)) })
	ab.Method("getChannelData", 1, func(c *Call) js.Value {
		h := bufOf(c)
		c.Need(1)
		ch := int(c.ULong(0))
		if ch >= len(h.arrays) {
			c.DOMError("IndexSizeError", "Failed to execute 'getChannelData' on 'AudioBuffer': channel index exceeds number of channels.")
		}
		return h.array(w, ch).Value()
	})
	copyCh := func(c *Call, to bool) {
		h := bufOf(c)
		c.Need(2)
		what := "copyFromChannel"
		if to {
			what = "copyToChannel"
		}
		b := float32Arg(c, 0, what)
		ch := int(c.ULong(1))
		start := int(c.ULongOr(2, 0))
		if ch >= len(h.arrays) {
			c.DOMError("IndexSizeError", "channel index exceeds number of channels")
		}
		if start >= h.length {
			return
		}
		arr, _, ok := h.array(w, ch).TypedArrayBytes()
		if !ok {
			return
		}
		n := min(len(b)/4, h.length-start)
		if to {
			copy(arr[4*start:4*(start+n)], b[:4*n])
		} else {
			copy(b[:4*n], arr[4*start:4*(start+n)])
		}
	}
	ab.Method("copyFromChannel", 2, func(c *Call) js.Value { copyCh(c, false); return js.Undefined })
	ab.Method("copyToChannel", 2, func(c *Call) js.Value { copyCh(c, true); return js.Undefined })

	pw := w.DefineClass("PeriodicWave", "", func(c *Call) js.Value {
		c.Need(1)
		ch, ok := ArgHost[*audioCtxHost](c, 0)
		if !ok {
			c.TypeError("Failed to construct 'PeriodicWave': parameter 1 is not of type 'BaseAudioContext'.")
		}
		_ = ch
		var real, imag []float32
		disable := false
		if o := c.Obj(1); o != nil {
			rv, iv := c.Get(o, "real"), c.Get(o, "imag")
			if !rv.IsUndefined() {
				real = c.floatSeq(rv, "PeriodicWave", webaudio.MaxPeriodicWaveCoefficients)
			}
			if !iv.IsUndefined() {
				imag = c.floatSeq(iv, "PeriodicWave", webaudio.MaxPeriodicWaveCoefficients)
			}
			disable = w.toBool(c.Get(o, "disableNormalization"))
		}
		if real == nil && imag == nil {
			real, imag = []float32{0, 0}, []float32{0, 1}
		} else if real == nil {
			real = make([]float32, len(imag))
		} else if imag == nil {
			imag = make([]float32, len(real))
		}
		p, err := webaudio.NewPeriodicWave(real, imag, disable)
		if err != nil {
			c.Throw(waErr(err))
		}
		c.This.Object().SetHost(&periodicWaveHost{p})
		return js.Undefined
	}, 1)
	_ = pw
	w.installAudioWorklet() // webaudio_worklet.go
	w.installAudioSink(ac)  // webaudio_sink.go
}

// waAllowedToStart reports whether an AudioContext may start (autoplay
// policy, as for unmuted media).
func (w *Window) waAllowedToStart() bool {
	if w.mediaSt().autoplayOK {
		return true
	}
	if blocksAutoplay(w.autoplayPolicy()) { // site setting (autoplay.go): a direct gesture, or a call
		return w.captureExempt() || w.hasTransientActivation()
	}
	if h, ok := w.host.(StickyActivationHost); ok && h.HasStickyActivation() {
		return true
	}
	if w.capturingMedia() { // the page captures camera or microphone (mediadevices.go)
		return true
	}
	return w.hasTransientActivation()
}

// waOpener returns the device opener for real-time contexts.
func (w *Window) waOpener() func(rate, ch int) (webaudio.Output, error) {
	if h, ok := w.host.(AudioOutputHost); ok {
		return h.OpenAudioOutput
	}
	if h, ok := w.host.(MediaHost); ok {
		return func(rate, ch int) (webaudio.Output, error) {
			s, err := h.OpenAudio(rate, ch)
			if err != nil || s == nil {
				return nil, err
			}
			return s, nil
		}
	}
	return nil
}

// waInitContext sets up the host of a new context object.
func (w *Window) waInitContext(o *js.Object, ctx *webaudio.Context, offline bool) *audioCtxHost {
	h := &audioCtxHost{w: w, ctx: ctx, obj: o, offline: offline, rendered: js.Null}
	h.SetJSObject(o)
	o.SetHost(h)
	dest := w.rt.NewHostObject(w.classes["AudioDestinationNode"].JS, nil)
	dh := &audioNodeHost{w: w, ch: h, n: ctx.Destination(), params: map[string]*js.Object{}, buffer: js.Undefined, media: js.Undefined, curve: js.Null}
	dh.SetJSObject(dest)
	dest.SetHost(dh)
	h.dest = dest
	ctx.OnStateChange(func(webaudio.State) { w.FireEvent(h, "statechange", false, false) })
	st := w.webAudioSt()
	waMu.Lock()
	st.contexts[h] = true
	waMu.Unlock()
	return h
}

// waCreateNode implements the create*() factory methods.
func (w *Window) waCreateNode(c *Call, ch *audioCtxHost, kind string, media js.Value, arg float64) js.Value {
	o := w.rt.NewHostObject(w.classes[kind].JS, nil)
	w.waBuildNode(c, ch, kind, o, media, arg)
	return o.Value()
}

// waBuildNode creates the engine node for kind and attaches its host to o.
// arg is maxDelayTime (DelayNode), numberOfOutputs (ChannelSplitterNode)
// or numberOfInputs (ChannelMergerNode).
func (w *Window) waBuildNode(c *Call, ch *audioCtxHost, kind string, o *js.Object, media js.Value, arg float64) *audioNodeHost {
	ctx := ch.ctx
	var (
		n   *webaudio.Node
		err error
	)
	switch kind {
	case "GainNode":
		n, err = ctx.NewGain()
	case "OscillatorNode":
		n, err = ctx.NewOscillator()
	case "AudioBufferSourceNode":
		n, err = ctx.NewBufferSource()
	case "ConstantSourceNode":
		n, err = ctx.NewConstantSource()
	case "AnalyserNode":
		n, err = ctx.NewAnalyser()
	case "MediaElementAudioSourceNode":
		n, err = ctx.NewMediaElementSource()
	case "BiquadFilterNode":
		n, err = ctx.NewBiquadFilter()
	case "DelayNode":
		n, err = ctx.NewDelay(arg)
	case "StereoPannerNode":
		n, err = ctx.NewStereoPanner()
	case "ChannelSplitterNode":
		n, err = ctx.NewChannelSplitter(int(arg))
	case "ChannelMergerNode":
		n, err = ctx.NewChannelMerger(int(arg))
	case "WaveShaperNode":
		n, err = ctx.NewWaveShaper()
	case "DynamicsCompressorNode":
		n, err = ctx.NewDynamicsCompressor()
	default:
		c.TypeError("Illegal constructor")
	}
	if err != nil {
		c.Throw(waErr(err))
	}
	h := &audioNodeHost{w: w, ch: ch, n: n, params: map[string]*js.Object{}, buffer: js.Undefined, media: media, curve: js.Null}
	h.SetJSObject(o)
	o.SetHost(h)
	for _, p := range n.Params() {
		h.params[p.Name] = w.rt.NewHostObject(w.classes["AudioParam"].JS, &audioParamHost{p: p, ch: ch})
	}
	switch kind {
	case "OscillatorNode", "AudioBufferSourceNode", "ConstantSourceNode":
		webaudio.OnEnded(n, func() { w.FireEvent(h, "ended", false, false) })
	case "MediaElementAudioSourceNode":
		if el, ok := media.Object().Host().(*dom.Node); ok {
			st := w.webAudioSt()
			waMu.Lock()
			if st.routes[el] != nil {
				waMu.Unlock()
				c.DOMError("InvalidStateError", "HTMLMediaElement already connected previously to a different MediaElementSourceNode.")
			}
			st.routes[el] = n
			waMu.Unlock()
			w.mediaRouteChanged(el)
		}
	}
	return h
}

// waApplyOptions applies an AudioNodeOptions-derived dictionary.
func (w *Window) waApplyOptions(c *Call, h *audioNodeHost, opts js.Value) {
	o := opts.Object()
	if o == nil {
		if !opts.IsNullish() {
			c.TypeError("Failed to construct '%s': parameter 2 is not of type 'AudioNodeOptions'.", h.n.Kind)
		}
		return
	}
	if v := c.Get(o, "channelCount"); !v.IsUndefined() {
		c.Check(waErr(h.n.SetChannelCount(int(toUint32(w.toNum(v))))))
	}
	if v := c.Get(o, "channelCountMode"); !v.IsUndefined() {
		switch w.toStr(v) {
		case "max":
			c.Check(waErr(h.n.SetChannelCountMode(webaudio.ModeMax)))
		case "clamped-max":
			c.Check(waErr(h.n.SetChannelCountMode(webaudio.ModeClampedMax)))
		case "explicit":
			c.Check(waErr(h.n.SetChannelCountMode(webaudio.ModeExplicit)))
		default:
			c.TypeError("The provided value is not a valid enum value of type ChannelCountMode.")
		}
	}
	if v := c.Get(o, "channelInterpretation"); !v.IsUndefined() {
		switch w.toStr(v) {
		case "speakers":
			c.Check(waErr(h.n.SetChannelInterpretation(webaudio.InterpSpeakers)))
		case "discrete":
			c.Check(waErr(h.n.SetChannelInterpretation(webaudio.InterpDiscrete)))
		default:
			c.TypeError("The provided value is not a valid enum value of type ChannelInterpretation.")
		}
	}
	for name, po := range h.params {
		if v := c.Get(o, name); !v.IsUndefined() {
			f := w.toNum(v)
			if math.IsNaN(f) || math.IsInf(f, 0) {
				c.TypeError("The provided float value is non-finite.")
			}
			ph := po.Host().(*audioParamHost)
			h.ch.ctx.Do(func() { ph.p.SetValue(float64(float32(f))) })
		}
	}
	switch h.n.Kind {
	case "OscillatorNode":
		if v := c.Get(o, "periodicWave"); !v.IsUndefined() {
			pw, ok := v.Object().Host().(*periodicWaveHost)
			if !v.IsObject() || !ok {
				c.TypeError("member periodicWave is not of type 'PeriodicWave'.")
			}
			webaudio.SetPeriodicWave(h.n, pw.pw)
		} else if v := c.Get(o, "type"); !v.IsUndefined() {
			if w.toStr(v) == "custom" {
				c.DOMError("InvalidStateError", "A PeriodicWave must be specified if the type is set to \"custom\"")
			}
			webaudio.SetOscillatorType(h.n, w.toStr(v))
		}
	case "AudioBufferSourceNode":
		if v := c.Get(o, "buffer"); v.IsObject() {
			if bh, ok := v.Object().Host().(*audioBufferHost); ok {
				w.waSetBufferSnapshot(c, h, bh, false, "construct")
				h.buffer = v
				h.bufferSet = true
			}
		}
		l, s, e := h.loopState()
		if v := c.Get(o, "loop"); !v.IsUndefined() {
			l = w.toBool(v)
		}
		if v := c.Get(o, "loopStart"); !v.IsUndefined() {
			s = w.toNum(v)
		}
		if v := c.Get(o, "loopEnd"); !v.IsUndefined() {
			e = w.toNum(v)
		}
		webaudio.SetLoop(h.n, l, s, e)
	case "BiquadFilterNode":
		if v := c.Get(o, "type"); !v.IsUndefined() {
			webaudio.SetBiquadType(h.n, w.toStr(v))
		}
	case "WaveShaperNode":
		if v := c.Get(o, "curve"); !v.IsNullish() {
			w.waSetCurve(c, h, v)
		}
		if v := c.Get(o, "oversample"); !v.IsUndefined() {
			webaudio.WaveShaperOversample(h.n, w.toStr(v))
		}
	case "AnalyserNode":
		a, _ := webaudio.AsAnalyser(h.n)
		if v := c.Get(o, "fftSize"); !v.IsUndefined() {
			c.Check(waErr(a.SetFFTSize(int(toUint32(w.toNum(v))))))
		}
		lo, hi := a.Decibels()
		if v := c.Get(o, "minDecibels"); !v.IsUndefined() {
			lo = w.toNum(v)
		}
		if v := c.Get(o, "maxDecibels"); !v.IsUndefined() {
			hi = w.toNum(v)
		}
		c.Check(waErr(a.SetDecibels(lo, hi)))
		if v := c.Get(o, "smoothingTimeConstant"); !v.IsUndefined() {
			c.Check(waErr(a.SetSmoothing(w.toNum(v))))
		}
	}
}

// loopState reads an AudioBufferSourceNode's loop attributes.
func (h *audioNodeHost) loopState() (bool, float64, float64) {
	return webaudio.LoopState(h.n)
}

// waNewBuffer implements createBuffer.
func (w *Window) waNewBuffer(c *Call, ch, length int, rate float64) js.Value {
	if !w.waFits(waBufferBytes(ch, length)) {
		c.Throw(DOMErr("NotSupportedError", "Failed to execute 'createBuffer' on 'BaseAudioContext': not enough memory for the buffer."))
	}
	b, err := webaudio.NewBuffer(ch, length, rate)
	if err != nil {
		c.Throw(DOMErr("NotSupportedError", "Failed to execute 'createBuffer' on 'BaseAudioContext': invalid number of channels, length or sample rate."))
	}
	w.waChargeBuffer(b)
	return w.rt.NewHostObject(w.classes["AudioBuffer"].JS, newAudioBufferHost(b)).Value()
}

// waSetBufferSnapshot checks the Web Audio memory budget, allocates a snapshot
// of bh for AudioBufferSourceNode h, installs it on h.n, and updates h's
// snapshot charge. When replace is true (start() refresh), h.n's existing
// buffer is preserved if the budget check throws.
func (w *Window) waSetBufferSnapshot(c *Call, h *audioNodeHost, bh *audioBufferHost, replace bool, op string) {
	target := bh.snapshotBytes()
	if target < waTrackMin {
		target = 0
	}
	prev := w.waNodeCharged(h.snapCharge)
	if delta := target - prev; delta > 0 && !w.waFitsAll(delta) {
		c.Throw(DOMErr("NotSupportedError", fmt.Sprintf("Failed to %s on 'AudioBufferSourceNode': not enough memory for the buffer.", op)))
	}
	snap := bh.snapshot()
	if replace {
		webaudio.SetBuffer(h.n, nil)
	}
	c.Check(waErr(webaudio.SetBuffer(h.n, snap)))
	if snap == bh.data {
		target = 0
	}
	w.waSetNodeCharge(&h.snapCharge, h.n, target)
}

// waSetCurve implements the WaveShaperNode.curve setter (a Float32Array
// or sequence copied once, or null).
func (w *Window) waSetCurve(c *Call, h *audioNodeHost, v js.Value) {
	if v.IsNull() {
		webaudio.SetWaveShaperCurve(h.n, nil)
		h.curve = js.Null
		w.waSetNodeCharge(&h.curveCharge, h.n, 0)
		return
	}
	if h.curve.IsObject() {
		c.DOMError("InvalidStateError", "Failed to set the 'curve' property on 'WaveShaperNode': The curve can only be set once.")
	}
	curve := c.floatSeq(v, "WaveShaperNode.curve", 1<<22)
	bytes := int64(len(curve)) * 4
	if !w.waFits(bytes) {
		c.Throw(DOMErr("NotSupportedError", "Failed to set the 'curve' property on 'WaveShaperNode': not enough memory for the curve."))
	}
	if err := webaudio.SetWaveShaperCurve(h.n, curve); err != nil {
		c.DOMError("InvalidStateError", fmt.Sprintf("Failed to set the 'curve' property on 'WaveShaperNode': The curve length provided (%d) is less than the minimum bound (2).", len(curve)))
	}
	w.waSetNodeCharge(&h.curveCharge, h.n, bytes)
	b := make([]byte, 4*len(curve))
	for i, f := range curve {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	h.curve = w.rt.NewTypedArray(js.TypedFloat32, b).Value()
}
