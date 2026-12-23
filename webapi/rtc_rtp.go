package webapi

// WebRTC bindings: RTCRtpTransceiver, RTCRtpSender, RTCRtpReceiver
// (getParameters/setParameters with the [[LastReturnedParameters]]
// rules, sendEncodings validation for simulcast, replaceTrack on the
// operations chain, setStreams, setCodecPreferences, getCapabilities, the
// header extension negotiation API) and their wrapper caches.

import (
	"crypto/rand"
	"encoding/hex"
	"math"
	"strings"
	"time"

	"browser/js"
	"browser/media/mstream"
	"browser/rtc/pc"
)

// rtcTransceiverJS is the host of RTCRtpTransceiver objects.
type rtcTransceiverJS struct {
	pcj      *rtcPeerConnection
	t        rtcTransceiver
	kind     mstream.Kind
	sender   *rtcSenderJS
	receiver *rtcReceiverJS
	stopped  bool // stop() was called or the connection closed
	closed   bool
	obj      *js.Object
	hdrExts  []pc.HeaderExtensionCapability // HeaderExtensionsToNegotiate (nil: capabilities)
}

func (t *rtcTransceiverJS) JSObject() *js.Object { return t.obj }

func (t *rtcTransceiverJS) isStopped() bool {
	if t.stopped {
		return true
	}
	if s, ok := t.t.(rtcStoppedReporter); ok {
		return s.Stopped()
	}
	return false
}

// isNegotiatedStopped is [[Stopped]]: true once negotiation (or close)
// completed a stop; a transceiver that is only stopping is false.
func (t *rtcTransceiverJS) isNegotiatedStopped() bool {
	if t.closed {
		return true
	}
	if s, ok := t.t.(rtcStoppedReporter); ok {
		return s.Stopped()
	}
	return false
}

// rtcSenderJS is the host of RTCRtpSender objects.
type rtcSenderJS struct {
	pcj  *rtcPeerConnection
	tx   *rtcTransceiverJS
	s    rtcSender
	obj  *js.Object
	dtmf *rtcDTMFSender
	// lastParams is [[LastReturnedParameters]] (nil: none).
	lastParams *rtcSendParamsCopy
	degr       string // degradationPreference set by script
}

func (s *rtcSenderJS) JSObject() *js.Object { return s.obj }

// rtcReceiverJS is the host of RTCRtpReceiver objects.
type rtcReceiverJS struct {
	pcj      *rtcPeerConnection
	tx       *rtcTransceiverJS
	r        rtcReceiver
	obj      *js.Object
	jbTarget *float64 // ms
	playout  *float64 // s (Chromium's playoutDelayHint)
}

func (r *rtcReceiverJS) JSObject() *js.Object { return r.obj }

// rtcSendParamsCopy is what getParameters returned (for the
// read-only member checks of setParameters).
type rtcSendParamsCopy struct {
	txid   string
	params pc.SendParameters
}

// transceivers synchronizes the wrapper list with the core's transceivers
// (creation order) and returns it.
func (p *rtcPeerConnection) transceivers() []*rtcTransceiverJS {
	if p.closed {
		return p.txs
	}
	list := p.peer.Transceivers()
	if len(list) > 4096 {
		list = list[:4096]
	}
	out := make([]*rtcTransceiverJS, 0, len(list))
	for _, t := range list {
		if t == nil || t.Sender() == nil || t.Receiver() == nil {
			continue
		}
		out = append(out, p.wrapTx(t))
	}
	p.txs = out
	return out
}

// wrapTx returns the wrapper of t (one per transceiver).
func (p *rtcPeerConnection) wrapTx(t rtcTransceiver) *rtcTransceiverJS {
	if x := p.txByKey[t]; x != nil {
		return x
	}
	w := p.w
	x := &rtcTransceiverJS{pcj: p, t: t, kind: t.Kind()}
	x.obj = w.rt.NewHostObject(w.classes["RTCRtpTransceiver"].JS, x)
	x.sender = p.wrapSender(t.Sender(), x)
	x.receiver = p.wrapReceiver(t.Receiver(), x)
	p.txByKey[t] = x
	return x
}

func (p *rtcPeerConnection) wrapSender(s rtcSender, tx *rtcTransceiverJS) *rtcSenderJS {
	if x := p.senders[s]; x != nil {
		return x
	}
	w := p.w
	x := &rtcSenderJS{pcj: p, tx: tx, s: s}
	x.obj = w.rt.NewHostObject(w.classes["RTCRtpSender"].JS, x)
	p.senders[s] = x
	return x
}

func (p *rtcPeerConnection) wrapReceiver(r rtcReceiver, tx *rtcTransceiverJS) *rtcReceiverJS {
	if x := p.receivers[r]; x != nil {
		return x
	}
	w := p.w
	x := &rtcReceiverJS{pcj: p, tx: tx, r: r}
	x.obj = w.rt.NewHostObject(w.classes["RTCRtpReceiver"].JS, x)
	p.receivers[r] = x
	return x
}

var rtcDirections = []string{"sendrecv", "sendonly", "recvonly", "inactive", "stopped"}

func (w *Window) installRTCRtp() {
	// --- RTCRtpTransceiver -----------------------------------------------
	tc := w.DefineClass("RTCRtpTransceiver", "", nil, 0)
	th := func(c *Call) *rtcTransceiverJS { return HostAs[*rtcTransceiverJS](c) }
	tc.Getter("mid", func(c *Call) js.Value {
		t := th(c)
		if m := t.t.Mid(); m != "" {
			return Str(m)
		}
		return js.Null
	})
	tc.Getter("sender", func(c *Call) js.Value { return th(c).sender.obj.Value() })
	tc.Getter("receiver", func(c *Call) js.Value { return th(c).receiver.obj.Value() })
	tc.Getter("stopped", func(c *Call) js.Value { return Bool(th(c).isNegotiatedStopped()) })
	tc.Prop("direction", func(c *Call) js.Value {
		t := th(c)
		if t.stopped {
			return Str("stopped")
		}
		return Str(orStr(t.t.Direction(), "sendrecv"))
	}, func(c *Call, v js.Value) {
		t := th(c)
		const pfx = "Failed to set the 'direction' property on 'RTCRtpTransceiver': "
		d := w.toStr(v)
		valid := false
		for _, x := range rtcDirections {
			valid = valid || x == d
		}
		if !valid {
			return // WebIDL: an invalid enum value is ignored
		}
		if t.pcj.closed {
			c.DOMError("InvalidStateError", pfx+rtcClosedMsg)
		}
		if t.isStopped() {
			c.DOMError("InvalidStateError", pfx+"The transceiver is stopped.")
		}
		if d == "stopped" {
			c.TypeError(pfx + "The provided value 'stopped' is not an allowed value.")
		}
		if err := t.t.SetDirection(d); err != nil {
			c.DOMError(rtcErrName(err, "InvalidStateError"), pfx+rtcErrMessage(err))
		}
	})
	tc.Getter("currentDirection", func(c *Call) js.Value {
		t := th(c)
		if t.closed || (t.stopped && t.t.CurrentDirection() == "") {
			if t.closed {
				return Str("stopped")
			}
		}
		if d := t.t.CurrentDirection(); d != "" {
			return Str(d)
		}
		return js.Null
	})
	tc.Method("stop", 0, func(c *Call) js.Value {
		t := th(c)
		const pfx = "Failed to execute 'stop' on 'RTCRtpTransceiver': "
		if t.pcj.closed {
			c.DOMError("InvalidStateError", pfx+rtcClosedMsg)
		}
		if t.stopped {
			return js.Undefined
		}
		if err := t.t.Stop(); err != nil {
			c.DOMError(rtcErrName(err, "InvalidStateError"), pfx+rtcErrMessage(err))
		}
		t.stopped = true
		return js.Undefined
	})
	tc.Method("setCodecPreferences", 1, func(c *Call) js.Value {
		t := th(c)
		const pfx = "Failed to execute 'setCodecPreferences' on 'RTCRtpTransceiver': "
		seq := w.rtcSequence(c, c.Arg(0), pfx, "RTCRtpCodec", "codecs", 256)
		var codecs []pc.CodecCapability
		for _, x := range seq {
			codecs = append(codecs, w.rtcReadCodec(c, x, pfx))
		}
		if len(codecs) > 0 {
			caps := rtcCapabilities(t.kind, false)
			for _, cd := range codecs {
				if !rtcCodecIn(cd, caps.Codecs) {
					c.DOMError("InvalidModificationError", pfx+"Invalid codec preferences: Missing codec from codec capabilities.")
				}
			}
			media := false
			for _, cd := range codecs {
				if !rtcIsResiliency(cd.MimeType) {
					media = true
				}
			}
			if !media {
				c.DOMError("InvalidModificationError", pfx+"Invalid codec preferences: Missing codec from codec capabilities.")
			}
		}
		if err := t.t.SetCodecPreferences(codecs); err != nil {
			c.DOMError(rtcErrName(err, "InvalidModificationError"), pfx+rtcErrMessage(err))
		}
		return js.Undefined
	})
	tc.Method("getHeaderExtensionsToNegotiate", 0, func(c *Call) js.Value {
		t := th(c)
		return w.rtcHdrExtList(t.headerExtsToNegotiate())
	})
	tc.Method("setHeaderExtensionsToNegotiate", 1, func(c *Call) js.Value {
		t := th(c)
		const pfx = "Failed to execute 'setHeaderExtensionsToNegotiate' on 'RTCRtpTransceiver': "
		cur := t.headerExtsToNegotiate()
		seq := w.rtcSequence(c, c.Arg(0), pfx, "RTCRtpHeaderExtensionCapability", "extensions", 256)
		var next []pc.HeaderExtensionCapability
		for _, x := range seq {
			o := x.Object()
			if o == nil {
				c.TypeError(pfx + "The provided value is not of type 'RTCRtpHeaderExtensionCapability'.")
			}
			dv := c.Get(o, "direction")
			d := "sendrecv"
			if !dv.IsUndefined() {
				d = w.toStr(dv)
				valid := false
				for _, x := range rtcDirections {
					valid = valid || x == d
				}
				if !valid {
					c.TypeError(pfx+"The provided value '%s' is not a valid enum value of type RTCRtpTransceiverDirection.", rtcClip(d))
				}
			}
			uv := c.Get(o, "uri")
			if uv.IsUndefined() {
				c.TypeError(pfx + "Failed to read the 'uri' property from 'RTCRtpHeaderExtensionCapability': Required member is undefined.")
			}
			next = append(next, pc.HeaderExtensionCapability{URI: w.toStr(uv), Direction: d})
		}
		if len(next) != len(cur) {
			c.DOMError("InvalidModificationError", pfx+"Size of extensions does not match.")
		}
		for i := range next {
			if next[i].URI != cur[i].URI {
				c.DOMError("InvalidModificationError", pfx+"Extension URIs do not match.")
			}
			if next[i].URI == "urn:ietf:params:rtp-hdrext:sdes:mid" && next[i].Direction != cur[i].Direction {
				c.DOMError("InvalidModificationError", pfx+"Attempted to modify a mandatory extension.")
			}
		}
		t.hdrExts = next
		return js.Undefined
	})
	tc.Method("getNegotiatedHeaderExtensions", 0, func(c *Call) js.Value {
		t := th(c)
		var out []pc.HeaderExtensionCapability
		for _, e := range t.headerExtsToNegotiate() {
			// negotiated directions are not reported by the core yet
			out = append(out, pc.HeaderExtensionCapability{URI: e.URI, Direction: "stopped"})
		}
		return w.rtcHdrExtList(out)
	})

	// --- RTCRtpSender ----------------------------------------------------
	sc := w.DefineClass("RTCRtpSender", "", nil, 0)
	sh := func(c *Call) *rtcSenderJS { return HostAs[*rtcSenderJS](c) }
	sc.Static("getCapabilities", 1, func(c *Call) js.Value { return w.rtcCapsFor(c.Str(0), true) })
	sc.Getter("track", func(c *Call) js.Value { return w.rtcWrapTrack(sh(c).s.Track()) })
	sc.Getter("transport", func(c *Call) js.Value { return sh(c).pcj.transportValue(sh(c).tx) })
	sc.Getter("rtcpTransport", func(c *Call) js.Value { sh(c); return js.Null })
	sc.Getter("dtmf", func(c *Call) js.Value { return sh(c).dtmfValue() })
	sc.Prop("transform", func(c *Call) js.Value { sh(c); return js.Null }, func(c *Call, v js.Value) {
		sh(c)
		if !v.IsNull() {
			c.TypeError("Failed to set the 'transform' property on 'RTCRtpSender': The provided value is not of type '(RTCRtpScriptTransform or RTCRtpSFrameTransform)'.")
		}
	})
	sc.Method("getParameters", 0, func(c *Call) js.Value { return sh(c).getParameters() })
	sc.PromiseMethod("setParameters", 1, func(c *Call) js.Value { return sh(c).setParameters(c) })
	sc.PromiseMethod("replaceTrack", 1, func(c *Call) js.Value { return sh(c).replaceTrack(c) })
	sc.Method("setStreams", 0, func(c *Call) js.Value {
		s := sh(c)
		const pfx = "Failed to execute 'setStreams' on 'RTCRtpSender': "
		var ids []string
		for i := 0; i < len(c.Args) && i < 1024; i++ {
			st, ok := w.rtcStreamOf(c.Args[i])
			if !ok {
				c.TypeError(pfx+"parameter %d is not of type 'MediaStream'.", i+1)
			}
			ids = append(ids, st.ID())
		}
		if s.pcj.closed {
			c.DOMError("InvalidStateError", pfx+rtcClosedMsg)
		}
		if err := s.s.SetStreams(ids...); err != nil {
			c.DOMError(rtcErrName(err, "InvalidStateError"), pfx+rtcErrMessage(err))
		}
		return js.Undefined
	})
	sc.PromiseMethod("getStats", 0, func(c *Call) js.Value {
		s := sh(c)
		return s.pcj.stats(s.s)
	})

	// --- RTCRtpReceiver --------------------------------------------------
	rc := w.DefineClass("RTCRtpReceiver", "", nil, 0)
	rh := func(c *Call) *rtcReceiverJS { return HostAs[*rtcReceiverJS](c) }
	rc.Static("getCapabilities", 1, func(c *Call) js.Value { return w.rtcCapsFor(c.Str(0), false) })
	rc.Getter("track", func(c *Call) js.Value { return w.rtcWrapTrack(rh(c).r.Track()) })
	rc.Getter("transport", func(c *Call) js.Value { return rh(c).pcj.transportValue(rh(c).tx) })
	rc.Getter("rtcpTransport", func(c *Call) js.Value { rh(c); return js.Null })
	rc.Prop("transform", func(c *Call) js.Value { rh(c); return js.Null }, func(c *Call, v js.Value) {
		rh(c)
		if !v.IsNull() {
			c.TypeError("Failed to set the 'transform' property on 'RTCRtpReceiver': The provided value is not of type '(RTCRtpScriptTransform or RTCRtpSFrameTransform)'.")
		}
	})
	rc.Prop("jitterBufferTarget", func(c *Call) js.Value {
		if p := rh(c).jbTarget; p != nil {
			return Num(*p)
		}
		return js.Null
	}, func(c *Call, v js.Value) {
		r := rh(c)
		const pfx = "Failed to set the 'jitterBufferTarget' property on 'RTCRtpReceiver': "
		if v.IsNull() {
			r.jbTarget = nil
			r.r.SetJitterBufferTarget(0)
			return
		}
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError(pfx + "The provided double value is non-finite.")
		}
		if f < 0 || f > 4000 {
			c.RangeError(pfx + "jitterBufferTarget is out of expected range 0 to 4000 ms")
		}
		r.jbTarget = &f
		r.r.SetJitterBufferTarget(time.Duration(f * float64(time.Millisecond)))
	})
	rc.Prop("playoutDelayHint", func(c *Call) js.Value {
		if p := rh(c).playout; p != nil {
			return Num(*p)
		}
		return js.Null
	}, func(c *Call, v js.Value) {
		r := rh(c)
		if v.IsNull() {
			r.playout = nil
			return
		}
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("Failed to set the 'playoutDelayHint' property on 'RTCRtpReceiver': The provided double value is non-finite.")
		}
		if f < 0 {
			c.DOMError("InvalidAccessError", "Failed to set the 'playoutDelayHint' property on 'RTCRtpReceiver': playoutDelayHint can't be negative")
		}
		r.playout = &f
		if r.jbTarget == nil && f <= 4 {
			r.r.SetJitterBufferTarget(time.Duration(f * float64(time.Second)))
		}
	})
	rc.Method("getParameters", 0, func(c *Call) js.Value {
		r := rh(c)
		var sp pc.SendParameters
		if p, ok := r.r.(rtcReceiveParameterser); ok {
			sp = p.Parameters()
		}
		return w.rtcRecvParamsValue(sp)
	})
	rc.Method("getContributingSources", 0, func(c *Call) js.Value { rh(c); return w.NewArray() })
	rc.Method("getSynchronizationSources", 0, func(c *Call) js.Value { rh(c); return w.NewArray() })
	rc.PromiseMethod("getStats", 0, func(c *Call) js.Value {
		r := rh(c)
		return r.pcj.stats(r.r)
	})
}

// transportValue is RTCRtpSender/Receiver.transport: the bundle
// transport once a description was applied, null before.
func (p *rtcPeerConnection) transportValue(t *rtcTransceiverJS) js.Value {
	if !p.hasLocalTransport() || t.t.Mid() == "" {
		return js.Null
	}
	return p.dtls.JSObject().Value()
}

// headerExtsToNegotiate is [[HeaderExtensionsToNegotiate]].
func (t *rtcTransceiverJS) headerExtsToNegotiate() []pc.HeaderExtensionCapability {
	if t.hdrExts != nil {
		return t.hdrExts
	}
	caps := rtcCapabilities(t.kind, true)
	out := make([]pc.HeaderExtensionCapability, 0, len(caps.HeaderExtensions))
	for _, e := range caps.HeaderExtensions {
		d := e.Direction
		if d == "" {
			d = "sendrecv"
		}
		out = append(out, pc.HeaderExtensionCapability{URI: e.URI, Direction: d})
	}
	return out
}

func (w *Window) rtcHdrExtList(exts []pc.HeaderExtensionCapability) js.Value {
	vals := make([]js.Value, 0, len(exts))
	for _, e := range exts {
		o := w.rt.NewObject()
		o.Set(w.rt, "direction", Str(e.Direction))
		o.Set(w.rt, "uri", Str(e.URI))
		vals = append(vals, o.Value())
	}
	return w.NewArray(vals...)
}

// rtcCapsFor is the static getCapabilities(kind).
func (w *Window) rtcCapsFor(kind string, send bool) js.Value {
	var k mstream.Kind
	switch kind {
	case "audio":
		k = mstream.Audio
	case "video":
		k = mstream.Video
	default:
		return js.Null
	}
	caps := rtcCapabilities(k, send)
	var codecs []js.Value
	for _, cd := range caps.Codecs {
		codecs = append(codecs, w.rtcCodecValue(cd.MimeType, cd.ClockRate, cd.Channels, cd.SDPFmtpLine, -1))
	}
	o := w.rt.NewObject()
	o.Set(w.rt, "codecs", w.NewArray(codecs...))
	var exts []pc.HeaderExtensionCapability
	for _, e := range caps.HeaderExtensions {
		d := e.Direction
		if d == "" {
			d = "sendrecv"
		}
		exts = append(exts, pc.HeaderExtensionCapability{URI: e.URI, Direction: d})
	}
	o.Set(w.rt, "headerExtensions", w.rtcHdrExtList(exts))
	return o.Value()
}

// rtcCodecValue builds an RTCRtpCodec / RTCRtpCodecParameters dictionary
// (payloadType < 0: none).
func (w *Window) rtcCodecValue(mime string, clock, channels int, fmtp string, payloadType int) js.Value {
	o := w.rt.NewObject()
	if channels > 0 {
		o.Set(w.rt, "channels", Int(channels))
	}
	o.Set(w.rt, "clockRate", Int(clock))
	o.Set(w.rt, "mimeType", Str(mime))
	if fmtp != "" {
		o.Set(w.rt, "sdpFmtpLine", Str(fmtp))
	}
	if payloadType >= 0 {
		o.Set(w.rt, "payloadType", Int(payloadType))
	}
	return o.Value()
}

// rtcReadCodec reads an RTCRtpCodec dictionary.
func (w *Window) rtcReadCodec(c *Call, v js.Value, pfx string) pc.CodecCapability {
	o := v.Object()
	if o == nil {
		c.TypeError("%s", pfx+"The provided value is not of type 'RTCRtpCodec'.")
	}
	var cd pc.CodecCapability
	if x := c.Get(o, "channels"); !x.IsUndefined() {
		cd.Channels = int(toUint32(w.toNum(x)) & 0xffff)
	}
	cr := c.Get(o, "clockRate")
	if cr.IsUndefined() {
		c.TypeError("%s", pfx+"Failed to read the 'clockRate' property from 'RTCRtpCodec': Required member is undefined.")
	}
	cd.ClockRate = int(toUint32(w.toNum(cr)))
	mt := c.Get(o, "mimeType")
	if mt.IsUndefined() {
		c.TypeError("%s", pfx+"Failed to read the 'mimeType' property from 'RTCRtpCodec': Required member is undefined.")
	}
	cd.MimeType = rtcClip(w.toStr(mt))
	if x := c.Get(o, "sdpFmtpLine"); !x.IsUndefined() {
		cd.SDPFmtpLine = rtcClip(w.toStr(x))
	}
	return cd
}

func rtcCodecIn(cd pc.CodecCapability, caps []pc.CodecCapability) bool {
	for _, x := range caps {
		if strings.EqualFold(x.MimeType, cd.MimeType) && x.ClockRate == cd.ClockRate &&
			x.Channels == cd.Channels && x.SDPFmtpLine == cd.SDPFmtpLine {
			return true
		}
	}
	return false
}

// rtcIsResiliency reports RTX, RED and FEC codecs (not media codecs).
func rtcIsResiliency(mime string) bool {
	m := strings.ToLower(mime)
	return strings.HasSuffix(m, "/rtx") || strings.HasSuffix(m, "/red") ||
		strings.HasSuffix(m, "/ulpfec") || strings.HasSuffix(m, "/flexfec-03")
}

// ---------------------------------------------------------------------------
// Parameters

func rtcNewTransactionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// effectiveParams fills the defaults Chromium reports (one encoding
// before negotiation).
func (s *rtcSenderJS) effectiveParams() pc.SendParameters {
	sp := s.s.Parameters()
	if len(sp.Encodings) == 0 {
		sp.Encodings = []pc.Encoding{{Active: true}}
	}
	for i := range sp.Encodings {
		e := &sp.Encodings[i]
		if e.Priority == "" {
			e.Priority = "low"
		}
		if e.NetworkPriority == "" {
			e.NetworkPriority = "low"
		}
		if s.tx.kind == mstream.Video && e.ScaleResolutionDownBy == 0 {
			e.ScaleResolutionDownBy = 1
		}
	}
	return sp
}

func (s *rtcSenderJS) getParameters() js.Value {
	w := s.pcj.w
	sp := s.effectiveParams()
	if sp.TransactionID == "" {
		// the core keeps its own [[LastReturnedParameters]] id when it
		// has one; otherwise the binding makes one
		sp.TransactionID = rtcNewTransactionID()
	}
	// Chromium reports degradationPreference only once script set it
	sp.DegradationPreference = s.degr
	cp := &rtcSendParamsCopy{txid: sp.TransactionID, params: sp}
	s.lastParams = cp
	// [[LastReturnedParameters]] is cleared by a queued task
	w.Post("webrtc", func() {
		if s.lastParams == cp {
			s.lastParams = nil
		}
	})
	return w.rtcSendParamsValue(sp, s.tx.kind)
}

func (w *Window) rtcCommonParams(o *js.Object, sp pc.SendParameters, withCname bool) {
	var codecs []js.Value
	for _, cd := range sp.Codecs {
		codecs = append(codecs, w.rtcCodecValue(cd.MimeType, cd.ClockRate, cd.Channels, cd.SDPFmtpLine, int(cd.PayloadType)))
	}
	o.Set(w.rt, "codecs", w.NewArray(codecs...))
	var exts []js.Value
	for _, e := range sp.HeaderExtensions {
		eo := w.rt.NewObject()
		eo.Set(w.rt, "encrypted", Bool(e.Encrypted))
		eo.Set(w.rt, "id", Int(e.ID))
		eo.Set(w.rt, "uri", Str(e.URI))
		exts = append(exts, eo.Value())
	}
	o.Set(w.rt, "headerExtensions", w.NewArray(exts...))
	rtcp := w.rt.NewObject()
	if withCname {
		rtcp.Set(w.rt, "cname", Str(sp.RTCPCName))
	}
	rtcp.Set(w.rt, "reducedSize", Bool(sp.RTCPReducedSize))
	o.Set(w.rt, "rtcp", rtcp.Value())
}

func (w *Window) rtcSendParamsValue(sp pc.SendParameters, kind mstream.Kind) js.Value {
	o := w.rt.NewObject()
	w.rtcCommonParams(o, sp, true)
	if sp.DegradationPreference != "" {
		o.Set(w.rt, "degradationPreference", Str(sp.DegradationPreference))
	}
	var encs []js.Value
	for _, e := range sp.Encodings {
		eo := w.rt.NewObject()
		if e.RID != "" {
			eo.Set(w.rt, "rid", Str(e.RID))
		}
		eo.Set(w.rt, "active", Bool(e.Active))
		eo.Set(w.rt, "adaptivePtime", Bool(false))
		if e.MaxBitrate > 0 {
			eo.Set(w.rt, "maxBitrate", Int(e.MaxBitrate))
		}
		if e.MaxFramerate > 0 {
			eo.Set(w.rt, "maxFramerate", Num(e.MaxFramerate))
		}
		eo.Set(w.rt, "networkPriority", Str(e.NetworkPriority))
		eo.Set(w.rt, "priority", Str(e.Priority))
		if e.ScalabilityMode != "" {
			eo.Set(w.rt, "scalabilityMode", Str(e.ScalabilityMode))
		}
		if kind == mstream.Video && e.ScaleResolutionDownBy > 0 {
			eo.Set(w.rt, "scaleResolutionDownBy", Num(e.ScaleResolutionDownBy))
		}
		encs = append(encs, eo.Value())
	}
	o.Set(w.rt, "encodings", w.NewArray(encs...))
	o.Set(w.rt, "transactionId", Str(sp.TransactionID))
	return o.Value()
}

func (w *Window) rtcRecvParamsValue(sp pc.SendParameters) js.Value {
	o := w.rt.NewObject()
	w.rtcCommonParams(o, sp, false)
	o.Set(w.rt, "encodings", w.NewArray())
	return o.Value()
}

var rtcPriorities = []string{"very-low", "low", "medium", "high"}

// rtcEncodingInput is one RTCRtpEncodingParameters as given by script.
type rtcEncodingInput struct {
	enc      pc.Encoding
	hasRID   bool
	hasCodec bool
	codec    pc.CodecCapability
	hasScale bool
}

// rtcReadEncoding converts one RTCRtpEncodingParameters dictionary
// (members in lexicographic order). defaults gives the values of absent
// members.
func (w *Window) rtcReadEncoding(c *Call, v js.Value, pfx string, def pc.Encoding) rtcEncodingInput {
	const dict = "RTCRtpEncodingParameters"
	o := v.Object()
	if o == nil {
		c.TypeError(pfx+"The provided value is not of type '%s'.", dict)
	}
	in := rtcEncodingInput{enc: def}
	e := &in.enc
	if x := c.Get(o, "active"); !x.IsUndefined() {
		e.Active = c.RT.ToBoolean(x)
	} else {
		e.Active = true
	}
	c.Get(o, "adaptivePtime")
	if x := c.Get(o, "codec"); !x.IsUndefined() {
		in.codec = w.rtcReadCodec(c, x, pfx)
		in.hasCodec = true
	}
	if x := c.Get(o, "maxBitrate"); !x.IsUndefined() {
		e.MaxBitrate = int(toUint32(w.toNum(x)))
	} else {
		e.MaxBitrate = 0
	}
	if x := c.Get(o, "maxFramerate"); !x.IsUndefined() {
		f := w.toNum(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError(pfx+"Failed to read the 'maxFramerate' property from '%s': The provided double value is non-finite.", dict)
		}
		if f < 0 {
			c.RangeError("%s", pfx+"maxFramerate must be non-negative.")
		}
		e.MaxFramerate = f
	} else {
		e.MaxFramerate = 0
	}
	e.NetworkPriority = w.rtcEnum(c, o, pfx, dict, "networkPriority", "RTCPriorityType", rtcPriorities, "low")
	e.Priority = w.rtcEnum(c, o, pfx, dict, "priority", "RTCPriorityType", rtcPriorities, "low")
	if x := c.Get(o, "rid"); !x.IsUndefined() {
		e.RID = w.toStr(x)
		in.hasRID = true
	} else {
		e.RID = ""
	}
	if x := c.Get(o, "scalabilityMode"); !x.IsUndefined() {
		e.ScalabilityMode = rtcClip(w.toStr(x))
	} else {
		e.ScalabilityMode = ""
	}
	if x := c.Get(o, "scaleResolutionDownBy"); !x.IsUndefined() {
		f := w.toNum(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError(pfx+"Failed to read the 'scaleResolutionDownBy' property from '%s': The provided double value is non-finite.", dict)
		}
		if f < 1 {
			c.RangeError("%s", pfx+"Attempted to set RtpParameters scaleResolutionDownBy to a value less than 1.0")
		}
		e.ScaleResolutionDownBy = f
		in.hasScale = true
	} else {
		e.ScaleResolutionDownBy = 0
	}
	return in
}

// rtcValidRID: RFC 8852 rid (alphanumeric only), at most 16 characters
// as in Chromium.
func rtcValidRID(s string) bool {
	if len(s) == 0 || len(s) > 16 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9') {
			return false
		}
	}
	return true
}

// rtcReadSendEncodings converts and validates sendEncodings of
// addTransceiver (webrtc-pc addTransceiver steps 5 to 8).
func (w *Window) rtcReadSendEncodings(c *Call, v js.Value, pfx string, kind mstream.Kind, maxLayers int) []pc.Encoding {
	seq := w.rtcSequence(c, v, pfx, "RTCRtpTransceiverInit", "sendEncodings", 64)
	var out []pc.Encoding
	seen := map[string]bool{}
	var codecs []pc.CodecCapability
	for _, x := range seq {
		in := w.rtcReadEncoding(c, x, pfx, pc.Encoding{})
		if in.hasCodec {
			codecs = append(codecs, in.codec)
		}
		if in.hasRID {
			if !rtcValidRID(in.enc.RID) {
				c.TypeError("%s", pfx+"Invalid rid value.")
			}
			if seen[in.enc.RID] {
				c.TypeError("%s", pfx+"Duplicate rid values are not allowed.")
			}
			seen[in.enc.RID] = true
		}
		if kind == mstream.Audio {
			in.enc.ScaleResolutionDownBy = 0
		}
		out = append(out, in.enc)
	}
	if len(out) > 1 {
		for _, e := range out {
			if e.RID == "" {
				c.TypeError("%s", pfx+"Some but not all encodings have a rid.")
			}
		}
	}
	// webrtc-pc addTransceiver: an encoding codec must be one of
	// RTCRtpSender.getCapabilities(kind).codecs (the core does not take a
	// per-encoding codec yet: requested in rtc/TODO.md)
	if len(codecs) > 0 {
		caps := rtcCapabilities(kind, true).Codecs
		for _, cd := range codecs {
			if !rtcCodecIn(cd, caps) {
				c.DOMError("OperationError", pfx+"Invalid codec in sendEncodings: "+rtcClip(cd.MimeType))
			}
		}
	}
	if maxLayers > 0 && len(out) > maxLayers {
		out = out[:maxLayers] // webrtc-pc: trim from the tail to maxN
	}
	if kind == mstream.Audio && len(out) > 1 {
		out = out[:1]
	}
	if kind == mstream.Video && len(out) > 0 {
		// webrtc-pc: when no encoding has scaleResolutionDownBy, each
		// layer gets 2^(n-1-i); otherwise a missing one means 1
		anyScale := false
		for _, e := range out {
			anyScale = anyScale || e.ScaleResolutionDownBy != 0
		}
		n := len(out)
		for i := range out {
			if out[i].ScaleResolutionDownBy == 0 {
				if anyScale {
					out[i].ScaleResolutionDownBy = 1
				} else {
					out[i].ScaleResolutionDownBy = math.Pow(2, float64(n-1-i))
				}
			}
		}
	}
	return out
}

func (s *rtcSenderJS) setParameters(c *Call) js.Value {
	w := s.pcj.w
	const pfx = "Failed to execute 'setParameters' on 'RTCRtpSender': "
	const dict = "RTCRtpSendParameters"
	o := c.Arg(0).Object()
	if o == nil {
		c.TypeError(pfx+"The provided value is not of type '%s'.", dict)
	}
	// conversion (RTCRtpParameters members, then RTCRtpSendParameters')
	// codecs, headerExtensions and rtcp are optional in Chromium's IDL:
	// leaving one out is a read-only modification (WPT
	// RTCRtpParameters-codecs "codecs undefined")
	missing := false
	cv := c.Get(o, "codecs")
	var codecSeq []js.Value
	if cv.IsUndefined() {
		missing = true
	} else {
		codecSeq = w.rtcSequence(c, cv, pfx, dict, "codecs", 256)
	}
	hv := c.Get(o, "headerExtensions")
	var hdrSeq []js.Value
	if hv.IsUndefined() {
		missing = true
	} else {
		hdrSeq = w.rtcSequence(c, hv, pfx, dict, "headerExtensions", 256)
	}
	rtcpV := c.Get(o, "rtcp")
	if rtcpV.IsUndefined() {
		missing = true
	}
	degr := ""
	if x := c.Get(o, "degradationPreference"); !x.IsUndefined() {
		degr = w.rtcEnum(c, o, pfx, dict, "degradationPreference", "RTCDegradationPreference",
			[]string{"maintain-framerate", "maintain-resolution", "balanced", "maintain-framerate-and-resolution"}, "")
	}
	ev := c.Get(o, "encodings")
	if ev.IsUndefined() {
		c.TypeError(pfx + "Failed to read the 'encodings' property from 'RTCRtpSendParameters': Required member is undefined.")
	}
	encSeq := w.rtcSequence(c, ev, pfx, dict, "encodings", 64)
	tv := c.Get(o, "transactionId")
	if tv.IsUndefined() {
		c.TypeError(pfx + "Failed to read the 'transactionId' property from 'RTCRtpSendParameters': Required member is undefined.")
	}
	txid := w.toStr(tv)

	last := s.lastParams
	var encs []pc.Encoding
	var encCodecs []pc.CodecCapability
	for i, x := range encSeq {
		def := pc.Encoding{}
		if last != nil && i < len(last.params.Encodings) {
			def = last.params.Encodings[i]
		}
		in := w.rtcReadEncoding(c, x, pfx, def)
		if in.hasCodec {
			encCodecs = append(encCodecs, in.codec)
		}
		if s.tx.kind == mstream.Audio {
			in.enc.ScaleResolutionDownBy = 0
		} else if !in.hasScale {
			in.enc.ScaleResolutionDownBy = def.ScaleResolutionDownBy
		}
		encs = append(encs, in.enc)
	}
	if s.pcj.closed {
		c.DOMError("InvalidStateError", pfx+rtcClosedMsg)
	}
	if s.tx.isStopped() {
		c.DOMError("InvalidStateError", pfx+"The transceiver is stopped.")
	}
	if last == nil {
		c.DOMError("InvalidStateError", pfx+"getParameters() needs to be called before setParameters().")
	}
	s.lastParams = nil
	const ro = "Read-only field modified in setParameters()."
	if txid != last.txid || missing {
		c.DOMError("InvalidModificationError", pfx+ro)
	}
	if len(encs) != len(last.params.Encodings) || len(codecSeq) != len(last.params.Codecs) || len(hdrSeq) != len(last.params.HeaderExtensions) {
		c.DOMError("InvalidModificationError", pfx+ro)
	}
	for i := range encs {
		if encs[i].RID != last.params.Encodings[i].RID {
			c.DOMError("InvalidModificationError", pfx+ro)
		}
	}
	negotiated := make([]pc.CodecCapability, 0, len(last.params.Codecs))
	for i, x := range codecSeq {
		cd := w.rtcReadCodec(c, x, pfx)
		lc := last.params.Codecs[i]
		pt := -1
		if o := x.Object(); o != nil {
			if v := c.Get(o, "payloadType"); !v.IsUndefined() {
				pt = int(toUint32(w.toNum(v)))
			}
		}
		if pt != int(lc.PayloadType) || !strings.EqualFold(cd.MimeType, lc.MimeType) || cd.ClockRate != lc.ClockRate || cd.Channels != lc.Channels || cd.SDPFmtpLine != lc.SDPFmtpLine {
			c.DOMError("InvalidModificationError", pfx+ro)
		}
	}
	for _, lc := range last.params.Codecs {
		negotiated = append(negotiated, pc.CodecCapability{MimeType: lc.MimeType, ClockRate: lc.ClockRate, Channels: lc.Channels, SDPFmtpLine: lc.SDPFmtpLine})
	}
	for _, cd := range encCodecs {
		if !rtcCodecIn(cd, negotiated) {
			c.DOMError("InvalidModificationError", pfx+"Attempted to use a codec that was not negotiated.")
		}
	}
	if ro2 := rtcpV.Object(); ro2 != nil {
		if x := c.Get(ro2, "cname"); !x.IsUndefined() && w.toStr(x) != last.params.RTCPCName {
			c.DOMError("InvalidModificationError", pfx+ro)
		}
		if x := c.Get(ro2, "reducedSize"); !x.IsUndefined() && c.RT.ToBoolean(x) != last.params.RTCPReducedSize {
			c.DOMError("InvalidModificationError", pfx+ro)
		}
	}
	sp := last.params
	sp.TransactionID = txid
	sp.Encodings = encs
	sp.DegradationPreference = degr
	prom, resolve, reject := w.NewPromise()
	s.s.SetParameters(sp, func(err error) {
		if err != nil {
			reject(w.rtcErrValue("RTCRtpSender", "setParameters", "InvalidModificationError", err))
			return
		}
		s.degr = degr
		resolve(js.Undefined)
	})
	return prom.Value()
}

func (s *rtcSenderJS) replaceTrack(c *Call) js.Value {
	w := s.pcj.w
	const pfx = "Failed to execute 'replaceTrack' on 'RTCRtpSender': "
	var track *mstream.Track
	if v := c.Arg(0); !v.IsNull() {
		t, ok := w.rtcTrackOf(v)
		if !ok {
			c.TypeError(pfx + "parameter 1 is not of type 'MediaStreamTrack'.")
		}
		track = t
	}
	if track != nil && track.Kind() != s.tx.kind {
		c.TypeError(pfx + "Track kind does not match Sender kind")
	}
	p := s.pcj
	if p.closed {
		return w.RejectedPromise(DOMErr("InvalidStateError", pfx+rtcClosedMsg))
	}
	return p.chain(func(settle func(bool, js.Value)) {
		if s.tx.isStopped() {
			settle(false, w.newDOMException("InvalidStateError", pfx+"The transceiver is stopped."))
			return
		}
		s.s.ReplaceTrack(track, func(err error) {
			if err != nil {
				settle(false, w.rtcErrValue("RTCRtpSender", "replaceTrack", "InvalidModificationError", err))
				return
			}
			settle(true, js.Undefined)
		})
	})
}

// ---------------------------------------------------------------------------
// RTCPeerConnection media methods

func (p *rtcPeerConnection) addTrack(c *Call) js.Value {
	w := p.w
	pfx := rtcExecPrefix("addTrack")
	t, ok := w.rtcTrackOf(c.Arg(0))
	if !ok {
		c.TypeError("%s", pfx+"parameter 1 is not of type 'MediaStreamTrack'.")
	}
	var ids []string
	var streams []*mstream.Stream
	for i := 1; i < len(c.Args) && i <= 1024; i++ {
		s, ok := w.rtcStreamOf(c.Args[i])
		if !ok {
			c.TypeError(pfx+"parameter %d is not of type 'MediaStream'.", i+1)
		}
		ids = append(ids, s.ID())
		streams = append(streams, s)
	}
	if p.closed {
		c.DOMError("InvalidStateError", pfx+rtcClosedMsg)
	}
	if p.senderFor(t) != nil {
		c.DOMError("InvalidAccessError", pfx+"A sender already exists for the track.")
	}
	snd, err := p.peer.AddTrack(t, ids...)
	if err != nil {
		c.DOMError(rtcErrName(err, "OperationError"), pfx+rtcErrMessage(err))
	}
	for _, s := range streams {
		found := false
		for _, x := range p.localStreams {
			found = found || x == s
		}
		if !found && len(p.localStreams) < 1024 {
			p.localStreams = append(p.localStreams, s)
		}
	}
	p.transceivers()
	if x := p.senders[snd]; x != nil {
		return x.obj.Value()
	}
	// the core returned a sender of a transceiver it does not list yet
	for _, tx := range p.peer.Transceivers() {
		if tx != nil && tx.Sender() == snd {
			return p.wrapTx(tx).sender.obj.Value()
		}
	}
	c.DOMError("OperationError", pfx+"The sender could not be created.")
	return js.Undefined
}

func (p *rtcPeerConnection) removeTrack(c *Call) {
	w := p.w
	pfx := rtcExecPrefix("removeTrack")
	o := c.Arg(0).Object()
	var sj *rtcSenderJS
	if o != nil {
		sj, _ = o.Host().(*rtcSenderJS)
	}
	if sj == nil || !w.isClass(o, "RTCRtpSender") {
		c.TypeError("%s", pfx+"parameter 1 is not of type 'RTCRtpSender'.")
	}
	if p.closed {
		c.DOMError("InvalidStateError", pfx+rtcClosedMsg)
	}
	if sj.pcj != p {
		c.DOMError("InvalidAccessError", pfx+"The sender was not created by this peer connection.")
	}
	if err := p.peer.RemoveTrack(sj.s); err != nil {
		c.DOMError(rtcErrName(err, "InvalidStateError"), pfx+rtcErrMessage(err))
	}
}

func (p *rtcPeerConnection) addTransceiver(c *Call) js.Value {
	w := p.w
	pfx := rtcExecPrefix("addTransceiver")
	const dict = "RTCRtpTransceiverInit"
	var kind mstream.Kind
	var track *mstream.Track
	a := c.Arg(0)
	if a.IsObject() {
		t, ok := w.rtcTrackOf(a)
		if !ok {
			c.TypeError("%s", pfx+"The provided value is not of type '(MediaStreamTrack or DOMString)'.")
		}
		track, kind = t, t.Kind()
	} else {
		switch k := w.toStr(a); k {
		case "audio":
			kind = mstream.Audio
		case "video":
			kind = mstream.Video
		default:
			c.TypeError("%s", pfx+"The argument provided as parameter 1 is not a valid MediaStreamTrack kind ('audio' or 'video').")
		}
	}
	init := pc.TransceiverInit{Direction: "sendrecv"}
	if v := c.Arg(1); !v.IsNullish() {
		o := v.Object()
		if o == nil {
			c.TypeError(pfx+"The provided value is not of type '%s'.", dict)
		}
		init.Direction = w.rtcEnum(c, o, pfx, dict, "direction", "RTCRtpTransceiverDirection", rtcDirections, "sendrecv")
		if x := c.Get(o, "sendEncodings"); !x.IsUndefined() {
			init.SendEncodings = w.rtcReadSendEncodings(c, x, pfx, kind, w.rtcState().env.Limits.MaxSimulcastLayers)
		}
		if x := c.Get(o, "streams"); !x.IsUndefined() {
			for _, sv := range w.rtcSequence(c, x, pfx, dict, "streams", 1024) {
				s, ok := w.rtcStreamOf(sv)
				if !ok {
					c.TypeError(pfx+"Failed to read the 'streams' property from '%s': Failed to convert value to 'MediaStream'.", dict)
				}
				init.Streams = append(init.Streams, s.ID())
			}
		}
		if init.Direction == "stopped" {
			c.TypeError("%s", pfx+"The provided value 'stopped' is not an allowed value for direction.")
		}
	}
	if p.closed {
		c.DOMError("InvalidStateError", pfx+rtcClosedMsg)
	}
	tx, err := p.peer.AddTransceiver(kind, track, init)
	if err != nil {
		c.DOMError(rtcErrName(err, "OperationError"), pfx+rtcErrMessage(err))
	}
	if tx.Sender() == nil || tx.Receiver() == nil {
		c.DOMError("OperationError", pfx+"The transceiver could not be created.")
	}
	x := p.wrapTx(tx)
	p.transceivers()
	return x.obj.Value()
}
