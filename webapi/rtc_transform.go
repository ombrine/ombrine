package webapi

// WebRTC Encoded Transform (videoconferencing M4; Discord's DAVE, Jitsi
// and Webex end-to-end encryption): RTCRtpScriptTransform and the
// worker-side RTCRtpScriptTransformer / RTCTransformEvent, the encoded
// frames RTCEncodedVideoFrame / RTCEncodedAudioFrame, and Chromium's
// no createEncodedStreams() (Chromium 156 no longer has it; Discord and
// Jitsi use it only when RTCRtpScriptTransform is missing).
//
// The frames come from rtc/pc (pc.Sender.SetTransform /
// pc.Receiver.SetTransform) on media goroutines. A link queues them as
// tasks of the realm that owns the readable stream (the worker for a
// script transform), bounded per
// link: frames beyond the bound are dropped, as are frames the page
// leaves unread (more than rtcXformQueue in the readable's queue). Frames
// written to the writable go back to the core with their changed bytes.
//
// The worker is reached with an ordinary worker message (so MessagePorts
// in the options transfer as usual) whose delivery creates the
// transformer and fires rtctransform instead of a message event
// (message.deliver).

import (
	"sync"

	"browser/js"
	"browser/rtc/pc"
)

const (
	rtcXformInflightAudio = 128 // frames posted to the realm, not yet in the readable
	rtcXformInflightVideo = 32
	rtcXformQueue         = 60 // frames waiting in the readable (Chromium drops beyond 60)
)

// rtcTransformable is the optional backend capability of a sender or
// receiver that supports encoded transforms (rtc_backend.go).
type rtcTransformable interface {
	SetTransform(sink pc.FrameSink) *pc.TransformPort
}

// rtcXformLink joins a transform's frame source (a sender or receiver)
// to the realm reading its frames. Goroutine-safe.
type rtcXformLink struct {
	mu       sync.Mutex
	rw       *Window                  // realm of the readable/writable (nil until known)
	enq      func(f *pc.EncodedFrame) // runs on rw's loop
	port     *pc.TransformPort        // the attached sender/receiver (nil when detached)
	inflight int
}

// sink is the pc.FrameSink: it posts the frame to the reading realm.
func (l *rtcXformLink) sink(f *pc.EncodedFrame) {
	l.mu.Lock()
	rw := l.rw
	max := rtcXformInflightAudio
	if f.Video {
		max = rtcXformInflightVideo
	}
	if rw == nil || l.inflight >= max {
		l.mu.Unlock()
		return
	}
	l.inflight++
	l.mu.Unlock()
	ok := rw.tryPost("webrtc", func() {
		l.mu.Lock()
		l.inflight--
		enq := l.enq
		l.mu.Unlock()
		if enq != nil {
			enq(f)
		}
	})
	if !ok {
		l.mu.Lock()
		l.inflight--
		l.mu.Unlock()
	}
}

func (l *rtcXformLink) currentPort() *pc.TransformPort {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.port
}

// attach connects the link to a sender or receiver; false if the backend
// has no encoded transforms.
func (l *rtcXformLink) attach(b any) bool {
	t, ok := b.(rtcTransformable)
	if !ok {
		return false
	}
	l.detach()
	p := t.SetTransform(l.sink)
	l.mu.Lock()
	l.port = p
	l.mu.Unlock()
	return true
}

func (l *rtcXformLink) detach() {
	l.mu.Lock()
	p := l.port
	l.port = nil
	l.mu.Unlock()
	p.Close()
}

// rtcScriptTransform is an RTCRtpScriptTransform (window side).
type rtcScriptTransform struct {
	link  *rtcXformLink
	owner any // *rtcSenderJS or *rtcReceiverJS using it
	obj   *js.Object
}

func (t *rtcScriptTransform) JSObject() *js.Object { return t.obj }

// rtcEncodedFrame is an RTCEncodedVideoFrame or RTCEncodedAudioFrame.
type rtcEncodedFrame struct {
	f    *pc.EncodedFrame
	data *js.Object // the ArrayBuffer returned by / assigned to .data (nil: not made yet)
}

// bytes returns the frame's current bytes (a copy when they live in a
// JS ArrayBuffer); ok is false for a detached buffer.
func (e *rtcEncodedFrame) bytes() ([]byte, bool) {
	if e.data == nil {
		return e.f.Data, true
	}
	b, ok := e.data.ArrayBufferBytes()
	if !ok {
		return nil, false
	}
	return append([]byte(nil), b...), true
}

// newEncodedFrame wraps f for script.
func (w *Window) newEncodedFrame(f *pc.EncodedFrame) js.Value {
	name := "RTCEncodedAudioFrame"
	if f.Video {
		name = "RTCEncodedVideoFrame"
	}
	cl := w.classes[name]
	if cl == nil {
		return js.Undefined
	}
	return w.rt.NewHostObject(cl.JS, &rtcEncodedFrame{f: f}).Value()
}

// newXformStreams creates the readable and writable of a link in w's
// realm (the transformer's).
func (w *Window) newXformStreams(l *rtcXformLink) (readable, writable js.Value, ok bool) {
	st := w.streams()
	if st == nil {
		return js.Undefined, js.Undefined, false
	}
	rs := st.createReadableStream(nil, nil, nil, 0, nil)
	write := func(chunk js.Value) *js.Object {
		e, ok := hostOf[*rtcEncodedFrame](chunk)
		if !ok || e.f == nil {
			return st.resolved(js.Undefined) // Chromium ignores other chunks
		}
		if p := l.currentPort(); p != nil {
			if b, ok := e.bytes(); ok {
				f := *e.f
				f.Data = b
				_ = p.Write(&f)
			}
		}
		return st.resolved(js.Undefined)
	}
	ws := st.createWritableStream(nil, write, nil, nil, 1, nil)
	l.mu.Lock()
	l.rw = w
	l.enq = func(f *pc.EncodedFrame) {
		c, ok := rs.controller.(*rsDefaultController)
		if !ok || !c.canCloseOrEnqueue() {
			return
		}
		if d, ok := c.desiredSize(); ok && d <= -rtcXformQueue {
			return // the page is not keeping up: drop
		}
		v := w.newEncodedFrame(f)
		if v.IsUndefined() {
			return
		}
		_ = c.enqueue(v)
	}
	l.mu.Unlock()
	return rs.obj.Value(), ws.obj.Value(), true
}

// rtcEncodedClasses defines RTCEncodedVideoFrame and RTCEncodedAudioFrame
// (windows with WebRTC and dedicated workers).
func (w *Window) rtcEncodedClasses() {
	if w.classes["RTCEncodedVideoFrame"] != nil {
		return
	}
	for _, video := range []bool{true, false} {
		name := "RTCEncodedAudioFrame"
		if video {
			name = "RTCEncodedVideoFrame"
		}
		video := video
		cl := w.DefineClass(name, "", func(c *Call) js.Value {
			// new RTCEncodedVideoFrame(originalFrame[, options]): a copy
			c.Need(1)
			e, ok := hostOf[*rtcEncodedFrame](c.Arg(0))
			if !ok || e.f == nil || e.f.Video != video {
				c.TypeError("Failed to construct '%s': parameter 1 is not of type '%s'.", name, name)
			}
			b, ok := e.bytes()
			if !ok {
				c.DOMError("InvalidStateError", "Failed to construct '"+name+"': Underlying frame data is not accessible.")
			}
			f := e.f.Clone()
			f.Data = append([]byte(nil), b...)
			c.This.Object().SetHost(&rtcEncodedFrame{f: f})
			return js.Undefined
		}, 1)
		fh := func(c *Call) *rtcEncodedFrame { return HostAs[*rtcEncodedFrame](c) }
		if video {
			cl.Getter("type", func(c *Call) js.Value {
				e := fh(c)
				switch {
				case len(e.f.Data) == 0 && e.data == nil:
					return Str("empty")
				case e.f.Key:
					return Str("key")
				}
				return Str("delta")
			})
		}
		cl.Getter("timestamp", func(c *Call) js.Value { return Num(float64(fh(c).f.Timestamp)) })
		cl.Prop("data", func(c *Call) js.Value {
			e := fh(c)
			if e.data == nil {
				e.data = w.rt.NewArrayBuffer(append([]byte(nil), e.f.Data...))
			}
			return e.data.Value()
		}, func(c *Call, v js.Value) {
			e := fh(c)
			o := v.Object()
			if o == nil {
				c.TypeError("Failed to set the 'data' property on '%s': The provided value is not of type 'ArrayBuffer'.", name)
			}
			_, isAB := o.ArrayBufferBytes() // ArrayBuffer or SharedArrayBuffer
			if _, notShared := w.bufferSource(v); !isAB || !notShared {
				c.TypeError("Failed to set the 'data' property on '%s': The provided value is not of type 'ArrayBuffer'.", name)
			}
			e.data = o
		})
		cl.Method("getMetadata", 0, func(c *Call) js.Value { return w.rtcFrameMetadata(fh(c).f) })
		cl.Method("toString", 0, func(c *Call) js.Value {
			e := fh(c)
			return Str(name + "{rtpTimestamp: " + itoa(int(e.f.Timestamp)) + ", size: " + itoa(len(e.f.Data)) + " bytes}")
		})
	}
}

// rtcFrameMetadata is getMetadata(): RTCEncodedVideoFrameMetadata or
// RTCEncodedAudioFrameMetadata, members present when known (Chromium).
func (w *Window) rtcFrameMetadata(f *pc.EncodedFrame) js.Value {
	o := w.rt.NewObject()
	set := func(k string, v js.Value) { o.Set(w.rt, k, v) }
	csrcs := make([]js.Value, 0, len(f.CSRCs))
	for _, c := range f.CSRCs {
		csrcs = append(csrcs, Num(float64(c)))
	}
	if f.Video {
		set("frameId", Num(float64(f.FrameID)))
		deps := make([]js.Value, 0, len(f.Dependencies))
		for _, d := range f.Dependencies {
			deps = append(deps, Num(float64(d)))
		}
		set("dependencies", w.NewArray(deps...))
		set("width", Int(f.Width))
		set("height", Int(f.Height))
		set("spatialIndex", Int(f.SpatialIndex))
		set("temporalIndex", Int(f.TemporalIndex))
	}
	set("synchronizationSource", Num(float64(f.SSRC)))
	set("payloadType", Int(int(f.PayloadType)))
	set("contributingSources", w.NewArray(csrcs...))
	if !f.Video && f.SequenceNumber >= 0 {
		set("sequenceNumber", Int(f.SequenceNumber))
	}
	set("rtpTimestamp", Num(float64(f.Timestamp)))
	if !f.ReceiveTime.IsZero() {
		set("receiveTime", Num(w.clampMS(msSince(f.ReceiveTime, w.timeOrigin))))
	}
	if f.MimeType != "" {
		set("mimeType", Str(f.MimeType))
	}
	if f.RID != "" {
		set("rid", Str(f.RID))
	}
	return o.Value()
}

// installRTCEncodedTransforms defines the window side (called by
// installRTC): RTCRtpScriptTransform and the frame classes.
// RTCRtpSender/RTCRtpReceiver's transform attribute is in rtc_rtp.go and
// calls rtcSetTransform.
func (w *Window) installRTCEncodedTransforms() {
	w.rtcEncodedClasses()
	cl := w.DefineClass("RTCRtpScriptTransform", "", func(c *Call) js.Value {
		const pfx = "Failed to construct 'RTCRtpScriptTransform': "
		c.Need(1)
		wo, ok := hostOf[*workerObj](c.Arg(0))
		if !ok {
			c.TypeError(pfx + "parameter 1 is not of type 'Worker'.")
		}
		var transfer []*js.Object
		if !c.Arg(2).IsUndefined() {
			transfer = c.transferList(c.Arg(2))
		}
		m, err := w.serializeMessage(c.Arg(1), transfer)
		c.Check(err)
		t := &rtcScriptTransform{link: &rtcXformLink{}, obj: c.This.Object()}
		c.This.Object().SetHost(t)
		link := t.link
		m.deliver = func(wk *Window, options js.Value) { wk.rtcFireTransform(link, options) }
		if wo.h == nil {
			m.discard()
			return js.Undefined
		}
		w.postOn(wo.h.outside, m)
		return js.Undefined
	}, 1)
	_ = cl
}

// rtcFireTransform runs in the worker when an RTCRtpScriptTransform's
// message arrives: it creates the transformer and fires rtctransform.
func (w *Window) rtcFireTransform(l *rtcXformLink, options js.Value) {
	if w.wk == nil || w.classes["RTCRtpScriptTransformer"] == nil {
		return
	}
	readable, writable, ok := w.newXformStreams(l)
	if !ok {
		return
	}
	tr := &rtcTransformer{link: l, readable: readable, writable: writable, options: options}
	tr.obj = w.rt.NewHostObject(w.classes["RTCRtpScriptTransformer"].JS, tr)
	d := &EventData{Values: map[string]js.Value{"transformer": tr.obj.Value()}}
	w.FireEventData(w, "rtctransform", "RTCTransformEvent", false, false, d)
}

// rtcTransformer is an RTCRtpScriptTransformer (worker side).
type rtcTransformer struct {
	link                        *rtcXformLink
	readable, writable, options js.Value
	obj                         *js.Object
}

func (t *rtcTransformer) JSObject() *js.Object { return t.obj }

// installRTCWorker defines the worker side in dedicated workers
// (worker_scope.go): RTCTransformEvent, RTCRtpScriptTransformer, the
// frame classes and onrtctransform.
func (w *Window) installRTCWorker() {
	if w.wk == nil || w.wk.sw != nil {
		return
	}
	w.rtcEncodedClasses()
	w.defineRTCEvent("RTCTransformEvent", 2, []string{"transformer"}, nil)
	cl := w.DefineClass("RTCRtpScriptTransformer", "", nil, 0)
	th := func(c *Call) *rtcTransformer { return HostAs[*rtcTransformer](c) }
	cl.Getter("readable", func(c *Call) js.Value { return th(c).readable })
	cl.Getter("writable", func(c *Call) js.Value { return th(c).writable })
	cl.Getter("options", func(c *Call) js.Value { return th(c).options })
	keyFrame := func(c *Call, rid string, send bool) js.Value {
		p, res, rej := w.NewPromise()
		t := th(c)
		port := t.link.currentPort()
		if port == nil {
			rej(w.newDOMException("InvalidStateError", "Not attached to a receiver or sender."))
			return p.Value()
		}
		if err := port.RequestKeyFrame(rid); err != nil {
			rej(w.newDOMException("InvalidStateError", "Not attached to a receiver or sender."))
			return p.Value()
		}
		res(js.Undefined)
		return p.Value()
	}
	cl.Method("generateKeyFrame", 0, func(c *Call) js.Value {
		rid := ""
		if !c.Arg(0).IsUndefined() {
			rid = c.Str(0)
		}
		return keyFrame(c, rid, true)
	})
	cl.Method("sendKeyFrameRequest", 0, func(c *Call) js.Value { return keyFrame(c, "", false) })
	if g := w.classes["DedicatedWorkerGlobalScope"]; g != nil {
		g.Handlers("rtctransform")
	}
}

// rtcTransformValue is the transform attribute's value.
func rtcTransformValue(t *rtcScriptTransform) js.Value {
	if t == nil {
		return js.Null
	}
	return t.obj.Value()
}

// rtcSetTransform implements the transform setter of RTCRtpSender
// (iface "RTCRtpSender") and RTCRtpReceiver: owner is the binding object,
// backend its Go side, cur its current transform.
func (w *Window) rtcSetTransform(c *Call, iface string, owner, backend any, cur **rtcScriptTransform, v js.Value) {
	pfx := "Failed to set the 'transform' property on '" + iface + "': "
	if v.IsNull() {
		if *cur != nil {
			(*cur).link.detach()
			(*cur).owner = nil
			*cur = nil
		}
		return
	}
	t, ok := hostOf[*rtcScriptTransform](v)
	if !ok {
		c.TypeError("%sThe provided value is not of type '(RTCRtpScriptTransform or RTCRtpSFrameTransform)'.", pfx)
	}
	if t == *cur {
		return
	}
	if t.owner != nil {
		c.DOMError("InvalidStateError", pfx+"Transform is already in use")
	}
	if *cur != nil {
		(*cur).link.detach()
		(*cur).owner = nil
	}
	t.link.attach(backend)
	t.owner = owner
	*cur = t
}
