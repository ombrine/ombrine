package webapi

// WebRTC bindings: RTCPeerConnection.
//
// The binding owns what webrtc-pc puts on the JS side of the API: the
// operations chain (createOffer, createAnswer, setLocalDescription,
// setRemoteDescription, addIceCandidate and replaceTrack run one at a
// time, the next starting after the previous promise settled), the state
// slots the attributes read (updated in the same task as their events),
// [[IsClosed]] handling (operations pending at close never settle, no
// events after close), argument conversion with Chromium's exception names
// and messages, the negotiationneeded gating on an empty chain and a
// stable signaling state, and the legacy callback overloads. JSEP itself
// (state machine, SDP, transceiver matching) is the core's (rtc/pc).

import (
	"browser/js"
	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/pc"
	"errors"
	"strings"
)

// rtcPeerConnection is the host of RTCPeerConnection objects.
type rtcPeerConnection struct {
	Target
	w      *Window
	peer   rtcPeer
	cfg    rtcConfig
	closed bool

	// state slots
	signaling      string
	iceConnState   string
	iceGatherState string
	connState      string
	snap           pc.State
	descs          [4]rtcDescSlot // current local, pending local, current remote, pending remote

	ops        []func()
	negPending bool
	lastOffer  string
	lastAnswer string

	txs       []*rtcTransceiverJS
	txByKey   map[rtcTransceiver]*rtcTransceiverJS
	senders   map[rtcSender]*rtcSenderJS
	receivers map[rtcReceiver]*rtcReceiverJS
	channels  map[rtcChannel]*rtcDataChannel
	dtls      *rtcDtlsTransport
	sctp      *rtcSctpTransport

	localStreams  []*mstream.Stream
	remoteStreams []*mstream.Stream
}

// rtcDescSlot caches the RTCSessionDescription object of one description
// slot so the attribute returns the same object until it changes.
type rtcDescSlot struct {
	typ, sdp string
	obj      js.Value
	set      bool
}

const rtcPCIface = "RTCPeerConnection"

func rtcExecPrefix(op string) string {
	return "Failed to execute '" + op + "' on 'RTCPeerConnection': "
}

const rtcClosedMsg = "The RTCPeerConnection's signalingState is 'closed'."

func (w *Window) installRTCPeerConnection() {
	st := w.rtcState()
	cl := w.DefineClass("RTCPeerConnection", "EventTarget", func(c *Call) js.Value {
		const pfx = "Failed to construct 'RTCPeerConnection': "
		if !c.This.IsObject() {
			c.TypeError(pfx + "Please use the 'new' operator, this DOM object constructor cannot be called as a function.")
		}
		cfg := w.rtcReadConfig(c, c.Arg(0), pfx, st.env.Limits.MaxICEServerURLs)
		// Legacy second argument (goog* media constraints): accepted
		// and ignored, as current Chromium does.
		if v := c.Arg(1); !v.IsNullish() && !v.IsObject() {
			c.TypeError(pfx + "The provided value is not of type 'GoogMediaConstraints'.")
		}
		for _, rc := range cfg.certificates {
			if w.rtcCertExpired(rc) {
				c.DOMError("InvalidAccessError", pfx+"Expired certificate(s).")
			}
		}
		if n := st.env.Limits.MaxPeerConnectionsPerPage; n > 0 && len(st.peers) >= n {
			c.DOMError("UnknownError", pfx+"Cannot create so many PeerConnections")
		}
		peer, err := rtcNewPeer(st.env, rtcCoreConfig(cfg))
		if err != nil {
			if errors.Is(err, rtc.ErrBudget) {
				c.DOMError("UnknownError", pfx+"Cannot create so many PeerConnections")
			}
			c.DOMError(rtcErrName(err, "UnknownError"), pfx+rtcErrMessage(err))
		}
		p := &rtcPeerConnection{
			w: w, peer: peer, cfg: cfg,
			txByKey:   map[rtcTransceiver]*rtcTransceiverJS{},
			senders:   map[rtcSender]*rtcSenderJS{},
			receivers: map[rtcReceiver]*rtcReceiverJS{},
			channels:  map[rtcChannel]*rtcDataChannel{},
		}
		p.snap = peer.Snapshot()
		p.signaling = orStr(p.snap.Signaling, "stable")
		p.iceConnState = orStr(p.snap.ICEConnection, "new")
		p.iceGatherState = orStr(p.snap.ICEGathering, "new")
		p.connState = orStr(p.snap.Connection, "new")
		p.SetJSObject(c.This.Object())
		c.This.Object().SetHost(p)
		st.peers[p] = struct{}{}
		peer.SetObserver(p)
		return js.Undefined
	}, 0)
	// Chromium still exposes the prefixed alias (the same constructor).
	w.global.DefineDataProperty("webkitRTCPeerConnection", cl.Ctor().Value(), true, false, true)

	ph := func(c *Call) *rtcPeerConnection { return HostAs[*rtcPeerConnection](c) }

	// Chromium's diagnostic logging statics (feature-detected, no-ops here)
	for _, n := range []string{"startDiagnosticLogging", "stopDiagnosticLogging", "cancelDiagnosticLogging"} {
		cl.Static(n, 0, func(c *Call) js.Value { return js.Undefined })
	}
	cl.Static("generateCertificate", 1, func(c *Call) (ret js.Value) {
		defer func() {
			if r := recover(); r != nil {
				ts, ok := r.(throwSignal)
				if !ok {
					panic(r)
				}
				ret = w.RejectedPromise(ts.err)
			}
		}()
		return w.rtcGenerateCertificate(c)
	})

	// --- offer/answer -------------------------------------------------

	cl.PromiseMethod("createOffer", 0, func(c *Call) js.Value {
		p := ph(c)
		const op = "createOffer"
		if c.Arg(0).IsCallable() {
			// legacy: createOffer(success, failure, options)
			success, failure := w.rtcLegacyCallbacks(c, op)
			opts := w.rtcReadOfferOptions(c, c.Arg(2), rtcExecPrefix(op))
			return p.legacy(p.createOffer(opts), success, failure, true)
		}
		opts := w.rtcReadOfferOptions(c, c.Arg(0), rtcExecPrefix(op))
		return p.createOffer(opts)
	})
	cl.PromiseMethod("createAnswer", 0, func(c *Call) js.Value {
		p := ph(c)
		if c.Arg(0).IsCallable() {
			success, failure := w.rtcLegacyCallbacks(c, "createAnswer")
			return p.legacy(p.createAnswer(), success, failure, true)
		}
		if v := c.Arg(0); !v.IsNullish() && !v.IsObject() {
			c.TypeError("%s", rtcExecPrefix("createAnswer")+"The provided value is not of type 'RTCAnswerOptions'.")
		}
		return p.createAnswer()
	})
	cl.PromiseMethod("setLocalDescription", 0, func(c *Call) js.Value {
		p := ph(c)
		const op = "setLocalDescription"
		typ, hasTyp, sdp := w.rtcReadDescriptionInit(c, c.Arg(0), rtcExecPrefix(op), "RTCLocalSessionDescriptionInit", true)
		prom := p.setLocal(typ, hasTyp, sdp)
		if c.Arg(1).IsCallable() || c.Arg(2).IsCallable() {
			success, failure := w.rtcLegacyCallbacksAt(c, op, 1)
			return p.legacy(prom, success, failure, false)
		}
		return prom
	})
	cl.PromiseMethod("setRemoteDescription", 1, func(c *Call) js.Value {
		p := ph(c)
		const op = "setRemoteDescription"
		typ, _, sdp := w.rtcReadDescriptionInit(c, c.Arg(0), rtcExecPrefix(op), "RTCSessionDescriptionInit", false)
		prom := p.setRemote(typ, sdp)
		if c.Arg(1).IsCallable() || c.Arg(2).IsCallable() {
			success, failure := w.rtcLegacyCallbacksAt(c, op, 1)
			return p.legacy(prom, success, failure, false)
		}
		return prom
	})
	cl.PromiseMethod("addIceCandidate", 0, func(c *Call) js.Value {
		p := ph(c)
		const op = "addIceCandidate"
		pfx := rtcExecPrefix(op)
		cand := &rtcCandidate{}
		if v := c.Arg(0); !v.IsNullish() {
			o := v.Object()
			if o == nil {
				c.TypeError("%s", pfx+"The provided value is not of type '(RTCIceCandidateInit or RTCIceCandidate)'.")
			}
			w.rtcReadCandidateInit(c, o, pfx, cand, false)
		}
		if cand.candidate != "" && cand.sdpMid == nil && cand.sdpMLineIndex == nil {
			c.TypeError("%s", pfx+"Candidate missing values for both sdpMid and sdpMLineIndex")
		}
		prom := p.addCandidate(cand)
		if c.Arg(1).IsCallable() || c.Arg(2).IsCallable() {
			success, failure := w.rtcLegacyCallbacksAt(c, op, 1)
			return p.legacy(prom, success, failure, false)
		}
		return prom
	})
	cl.Method("restartIce", 0, func(c *Call) js.Value {
		p := ph(c)
		if !p.closed {
			p.peer.RestartICE()
		}
		return js.Undefined
	})

	// --- configuration ------------------------------------------------

	cl.Method("getConfiguration", 0, func(c *Call) js.Value { return w.rtcConfigValue(ph(c).cfg) })
	cl.Method("setConfiguration", 0, func(c *Call) js.Value {
		p := ph(c)
		pfx := rtcExecPrefix("setConfiguration")
		if p.closed {
			c.DOMError("InvalidStateError", pfx+rtcClosedMsg)
		}
		ncfg := w.rtcReadConfig(c, c.Arg(0), pfx, st.env.Limits.MaxICEServerURLs)
		const unsupported = "Attempted to modify the PeerConnection's configuration in an unsupported way."
		if v := c.Arg(0).Object(); v == nil || c.Get(v, "certificates").IsUndefined() {
			ncfg.certificates, ncfg.certObjs = p.cfg.certificates, p.cfg.certObjs
		}
		if !rtcCertsEqual(ncfg.certificates, p.cfg.certificates) ||
			ncfg.bundlePolicy != p.cfg.bundlePolicy || ncfg.rtcpMuxPolicy != p.cfg.rtcpMuxPolicy {
			c.DOMError("InvalidModificationError", pfx+unsupported)
		}
		if ncfg.iceCandidatePool != p.cfg.iceCandidatePool && p.snap.LocalDescription() != nil {
			c.DOMError("InvalidModificationError", pfx+unsupported)
		}
		if err := p.peer.SetConfiguration(rtcCoreConfig(ncfg)); err != nil && !errors.Is(err, rtc.ErrUnsupported) {
			// ErrUnsupported: the M0 core stub cannot apply a
			// configuration yet; the binding still records it.
			c.DOMError(rtcErrName(err, "InvalidModificationError"), pfx+rtcErrMessage(err))
		}
		p.cfg = ncfg
		return js.Undefined
	})
	cl.Method("close", 0, func(c *Call) js.Value {
		ph(c).closeConnection(true)
		return js.Undefined
	})

	// --- attributes ---------------------------------------------------

	cl.Getter("localDescription", func(c *Call) js.Value {
		p := ph(c)
		if p.snap.PendingLocal != nil {
			return p.descValue(1, p.snap.PendingLocal)
		}
		return p.descValue(0, p.snap.CurrentLocal)
	})
	cl.Getter("currentLocalDescription", func(c *Call) js.Value { p := ph(c); return p.descValue(0, p.snap.CurrentLocal) })
	cl.Getter("pendingLocalDescription", func(c *Call) js.Value { p := ph(c); return p.descValue(1, p.snap.PendingLocal) })
	cl.Getter("remoteDescription", func(c *Call) js.Value {
		p := ph(c)
		if p.snap.PendingRemote != nil {
			return p.descValue(3, p.snap.PendingRemote)
		}
		return p.descValue(2, p.snap.CurrentRemote)
	})
	cl.Getter("currentRemoteDescription", func(c *Call) js.Value { p := ph(c); return p.descValue(2, p.snap.CurrentRemote) })
	cl.Getter("pendingRemoteDescription", func(c *Call) js.Value { p := ph(c); return p.descValue(3, p.snap.PendingRemote) })
	cl.Getter("signalingState", func(c *Call) js.Value { return Str(ph(c).signaling) })
	cl.Getter("iceGatheringState", func(c *Call) js.Value { return Str(ph(c).iceGatherState) })
	cl.Getter("iceConnectionState", func(c *Call) js.Value { return Str(ph(c).iceConnState) })
	cl.Getter("connectionState", func(c *Call) js.Value { return Str(ph(c).connState) })
	cl.Getter("canTrickleIceCandidates", func(c *Call) js.Value {
		if b := ph(c).snap.CanTrickle; b != nil {
			return Bool(*b)
		}
		return js.Null
	})
	cl.Getter("sctp", func(c *Call) js.Value {
		if p := ph(c); !p.hasSCTP() {
			return js.Null
		} else if s := p.sctpTransport(); s != nil {
			return s.JSObject().Value()
		}
		return js.Null
	})
	cl.Handlers("negotiationneeded", "icecandidate", "icecandidateerror", "signalingstatechange",
		"iceconnectionstatechange", "icegatheringstatechange", "connectionstatechange",
		"track", "datachannel", "addstream", "removestream")

	// --- RTP media API ------------------------------------------------

	cl.Method("getSenders", 0, func(c *Call) js.Value {
		p := ph(c)
		var vals []js.Value
		for _, t := range p.transceivers() {
			if !t.isNegotiatedStopped() {
				vals = append(vals, t.sender.JSObject().Value())
			}
		}
		return w.NewArray(vals...)
	})
	cl.Method("getReceivers", 0, func(c *Call) js.Value {
		p := ph(c)
		var vals []js.Value
		for _, t := range p.transceivers() {
			if !t.isNegotiatedStopped() {
				vals = append(vals, t.receiver.JSObject().Value())
			}
		}
		return w.NewArray(vals...)
	})
	cl.Method("getTransceivers", 0, func(c *Call) js.Value {
		p := ph(c)
		var vals []js.Value
		for _, t := range p.transceivers() {
			vals = append(vals, t.JSObject().Value())
		}
		return w.NewArray(vals...)
	})
	cl.Method("addTrack", 1, func(c *Call) js.Value { return ph(c).addTrack(c) })
	cl.Method("removeTrack", 1, func(c *Call) js.Value { ph(c).removeTrack(c); return js.Undefined })
	cl.Method("addTransceiver", 1, func(c *Call) js.Value { return ph(c).addTransceiver(c) })
	cl.Method("createDataChannel", 1, func(c *Call) js.Value { return ph(c).createDataChannel(c) })
	cl.PromiseMethod("getStats", 0, func(c *Call) js.Value { return ph(c).getStats(c) })

	// --- legacy (Plan B era) members Chromium still ships ----------------

	cl.Method("addStream", 1, func(c *Call) js.Value { ph(c).addStream(c); return js.Undefined })
	cl.Method("removeStream", 1, func(c *Call) js.Value { ph(c).removeStream(c); return js.Undefined })
	cl.Method("getLocalStreams", 0, func(c *Call) js.Value {
		p := ph(c)
		var vals []js.Value
		for _, s := range p.localStreams {
			vals = append(vals, w.rtcWrapStream(s))
		}
		return w.NewArray(vals...)
	})
	cl.Method("getRemoteStreams", 0, func(c *Call) js.Value {
		p := ph(c)
		var vals []js.Value
		for _, s := range p.remoteStreams {
			vals = append(vals, w.rtcWrapStream(s))
		}
		return w.NewArray(vals...)
	})
	cl.Method("createDTMFSender", 1, func(c *Call) js.Value {
		p := ph(c)
		t, ok := w.rtcTrackOf(c.Arg(0))
		if !ok {
			c.TypeError("%s", rtcExecPrefix("createDTMFSender")+"parameter 1 is not of type 'MediaStreamTrack'.")
		}
		for _, tx := range p.transceivers() {
			if tx.sender.s.Track() == t {
				return tx.sender.dtmfValue()
			}
		}
		c.DOMError("SyntaxError", rtcExecPrefix("createDTMFSender")+"No RTCRtpSender is available for the track provided.")
		return js.Undefined
	})
}

func orStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// rtcLegacyCallbacks reads the (successCallback, failureCallback) pair of
// a legacy overload starting at argument 0.
func (w *Window) rtcLegacyCallbacks(c *Call, op string) (js.Value, js.Value) {
	return w.rtcLegacyCallbacksAt(c, op, 0)
}

func (w *Window) rtcLegacyCallbacksAt(c *Call, op string, at int) (js.Value, js.Value) {
	s, f := c.Arg(at), c.Arg(at+1)
	if !s.IsCallable() {
		c.TypeError("%s", rtcExecPrefix(op)+"The callback provided as parameter "+itoa(at+1)+" is not a function.")
	}
	if !f.IsCallable() {
		c.TypeError("%s", rtcExecPrefix(op)+"The callback provided as parameter "+itoa(at+2)+" is not a function.")
	}
	return s, f
}

// legacy hooks the callbacks of a legacy overload to prom and returns a
// promise that resolves with undefined once a callback ran.
func (p *rtcPeerConnection) legacy(prom, success, failure js.Value, withValue bool) js.Value {
	w := p.w
	out, resolve, _ := w.NewPromise()
	po := prom.Object()
	onOK := w.Func("", 1, func(c *Call) js.Value {
		if withValue {
			// Chromium passes an RTCSessionDescription, not the init dict
			v := c.Arg(0)
			if o := v.Object(); o != nil {
				var typ, sdp string
				if t, err := o.Get(w.rt, "type"); err == nil && t.IsString() {
					typ = t.StringValue()
				}
				if s, err := o.Get(w.rt, "sdp"); err == nil && s.IsString() {
					sdp = s.StringValue()
				}
				v = w.newRTCDescription(typ, sdp)
			}
			w.rtcCallback(success, js.Undefined, v)
		} else {
			w.rtcCallback(success, js.Undefined)
		}
		resolve(js.Undefined)
		return js.Undefined
	})
	onErr := w.Func("", 1, func(c *Call) js.Value {
		w.rtcCallback(failure, js.Undefined, c.Arg(0))
		resolve(js.Undefined)
		return js.Undefined
	})
	if then, err := po.Get(w.rt, "then"); err == nil && then.IsCallable() {
		_, _ = w.rt.Call(then, prom, onOK.Value(), onErr.Value())
	}
	return out.Value()
}

// callCallback invokes a page callback, reporting its exception.
func (w *Window) rtcCallback(fn, this js.Value, args ...js.Value) {
	if _, err := w.rt.Call(fn, this, args...); err != nil {
		w.reportException(err)
	}
}

// ---------------------------------------------------------------------------
// Operations chain

// chain runs op on the operations chain and returns the promise of its
// outcome. op calls settle exactly once (possibly synchronously). After
// close the promise of a pending operation never settles.
func (p *rtcPeerConnection) chain(op func(settle func(ok bool, v js.Value))) js.Value {
	w := p.w
	prom, resolve, reject := w.NewPromise()
	var run func()
	run = func() {
		done := false
		op(func(ok bool, v js.Value) {
			if done {
				return
			}
			done = true
			if p.closed {
				return
			}
			if ok {
				resolve(v)
			} else {
				reject(v)
			}
			// the next operation starts once the reactions to this
			// promise ran (webrtc-pc "chain an operation" step 7)
			w.rt.EnqueueJob(func() {
				if p.closed || len(p.ops) == 0 {
					return
				}
				p.ops[0] = nil // the array outlives the slice head
				p.ops = p.ops[1:]
				if len(p.ops) > 0 {
					p.ops[0]()
				} else {
					p.updateNegotiationNeeded()
				}
			})
		})
	}
	p.ops = append(p.ops, run)
	if len(p.ops) == 1 {
		run()
	}
	return prom.Value()
}

func (p *rtcPeerConnection) closedRejection(op string) js.Value {
	return p.w.RejectedPromise(DOMErr("InvalidStateError", rtcExecPrefix(op)+rtcClosedMsg))
}

func (p *rtcPeerConnection) createOffer(opts pc.OfferOptions) js.Value {
	w := p.w
	const op = "createOffer"
	if p.closed {
		return p.closedRejection(op)
	}
	return p.chain(func(settle func(bool, js.Value)) {
		// The offer reflects the state after the calling script: Chromium
		// generates it asynchronously, so a track added right after
		// createOffer() is in it (WPT createOffer "added when createOffer()
		// is running in parallel"). A microtask gives the same order.
		w.rt.EnqueueJob(func() {
			if p.closed {
				return // the chain stays pending after close
			}
			p.peer.CreateOffer(opts, func(sdp string, err error) {
				if err != nil {
					settle(false, w.rtcErrValue(rtcPCIface, op, "OperationError", err))
					return
				}
				p.lastOffer = sdp
				settle(true, w.rtcDescInit("offer", sdp))
			})
		})
	})
}

func (p *rtcPeerConnection) createAnswer() js.Value {
	w := p.w
	const op = "createAnswer"
	if p.closed {
		return p.closedRejection(op)
	}
	return p.chain(func(settle func(bool, js.Value)) {
		if p.signaling != "have-remote-offer" && p.signaling != "have-local-pranswer" {
			settle(false, w.newDOMException("InvalidStateError", rtcExecPrefix(op)+
				"PeerConnection cannot create an answer in a state other than have-remote-offer or have-local-pranswer."))
			return
		}
		w.rt.EnqueueJob(func() {
			if p.closed {
				return
			}
			p.peer.CreateAnswer(func(sdp string, err error) {
				if err != nil {
					settle(false, w.rtcErrValue(rtcPCIface, op, "OperationError", err))
					return
				}
				p.lastAnswer = sdp
				settle(true, w.rtcDescInit("answer", sdp))
			})
		})
	})
}

// rtcDescInit is the RTCSessionDescriptionInit createOffer/createAnswer
// resolve with (a plain object; Chromium's member order).
func (w *Window) rtcDescInit(typ, sdp string) js.Value {
	o := w.rt.NewObject()
	o.Set(w.rt, "sdp", Str(sdp))
	o.Set(w.rt, "type", Str(typ))
	return o.Value()
}

// setLocal applies a local description. The core receives (typ, sdp)
// verbatim, so pages may munge SDP between createOffer and
// setLocalDescription (simulcast SSRC groups, x-google-* parameters), as
// Chromium allows. An empty sdp with a type means "create a description
// of that type and apply it"; ("", "") lets the core infer the type.
func (p *rtcPeerConnection) setLocal(typ string, hasTyp bool, sdp string) js.Value {
	w := p.w
	const op = "setLocalDescription"
	if p.closed {
		return p.closedRejection(op)
	}
	return p.chain(func(settle func(bool, js.Value)) {
		t, s := typ, sdp
		if !hasTyp {
			// implicit: the type follows the signaling state
			switch p.signaling {
			case "have-remote-offer", "have-local-pranswer":
				t = "answer"
			default:
				t = "offer"
			}
			s = ""
		}
		if s == "" {
			switch t {
			case "offer":
				s = p.lastOffer
			case "answer", "pranswer":
				s = p.lastAnswer
			}
		}
		if t == "rollback" {
			s = ""
			if st := p.peer.Snapshot().Signaling; st != "have-local-offer" && st != "have-remote-offer" {
				settle(false, w.newDOMException("InvalidStateError", rtcExecPrefix(op)+"Called in wrong signalingState: "+st))
				return
			}
		} else if e := rtcSDPSyntax(s); s != "" && e != "" {
			settle(false, w.newDOMException("OperationError", rtcExecPrefix(op)+e))
			return
		}
		p.peer.SetLocalDescription(t, s, func(err error) {
			if err != nil {
				settle(false, w.rtcErrValue(rtcPCIface, op, "OperationError", err))
				return
			}
			p.refresh()
			if t != "rollback" {
				p.dtlsTransport()
			}
			p.syncTransports(true)
			settle(true, js.Undefined)
		})
	})
}

func (p *rtcPeerConnection) setRemote(typ, sdp string) js.Value {
	w := p.w
	const op = "setRemoteDescription"
	if p.closed {
		return p.closedRejection(op)
	}
	return p.chain(func(settle func(bool, js.Value)) {
		if typ != "rollback" {
			if e := rtcSDPSyntax(sdp); e != "" {
				settle(false, w.newDOMException("OperationError", rtcExecPrefix(op)+e))
				return
			}
		}
		apply := func() {
			p.peer.SetRemoteDescription(typ, sdp, func(err error) {
				if err != nil {
					settle(false, w.rtcErrValue(rtcPCIface, op, "OperationError", err))
					return
				}
				p.refresh()
				if typ != "rollback" {
					p.dtlsTransport()
				}
				p.syncTransports(true)
				settle(true, js.Undefined)
			})
		}
		// Implicit rollback (webrtc-pc 4.4.1.6 setRemoteDescription step
		// 4): a remote offer in have-local-offer first rolls the local
		// offer back. Perfect negotiation's polite peer relies on it.
		if typ == "offer" && p.peer.Snapshot().Signaling == "have-local-offer" {
			p.peer.SetLocalDescription("rollback", "", func(err error) {
				if err != nil {
					settle(false, w.rtcErrValue(rtcPCIface, op, "OperationError", err))
					return
				}
				p.refresh()
				apply()
			})
			return
		}
		apply()
	})
}

func (p *rtcPeerConnection) addCandidate(cand *rtcCandidate) js.Value {
	w := p.w
	const op = "addIceCandidate"
	if p.closed {
		return p.closedRejection(op)
	}
	init := pc.ICECandidateInit{Candidate: cand.candidate, SDPMid: cand.sdpMid, SDPMLineIndex: cand.sdpMLineIndex, UsernameFragment: cand.ufrag}
	return p.chain(func(settle func(bool, js.Value)) {
		if p.snap.RemoteDescription() == nil {
			settle(false, w.newDOMException("InvalidStateError", rtcExecPrefix(op)+"The remote description was null"))
			return
		}
		p.peer.AddICECandidate(init, func(err error) {
			if err != nil {
				settle(false, w.rtcErrValue(rtcPCIface, op, "OperationError", err))
				return
			}
			p.refresh()
			settle(true, js.Undefined)
		})
	})
}

// refresh re-reads the descriptions from the core.
func (p *rtcPeerConnection) refresh() {
	if p.closed {
		return
	}
	p.snap = p.peer.Snapshot()
}

// descValue returns the RTCSessionDescription object of slot i.
func (p *rtcPeerConnection) descValue(i int, d *pc.SessionDescription) js.Value {
	if d == nil {
		p.descs[i] = rtcDescSlot{}
		return js.Null
	}
	sl := &p.descs[i]
	if !sl.set || sl.typ != d.Type || sl.sdp != d.SDP {
		*sl = rtcDescSlot{typ: d.Type, sdp: d.SDP, obj: p.w.newRTCDescription(d.Type, d.SDP), set: true}
	}
	return sl.obj
}

// ---------------------------------------------------------------------------
// Close and events

// closeConnection implements "close the connection" (fromScript: close()
// was called; otherwise teardown by the page lifecycle). No events fire.
func (p *rtcPeerConnection) closeConnection(fromScript bool) {
	if p.closed {
		return
	}
	p.closed = true
	p.ops = nil
	p.negPending = false
	p.signaling, p.iceConnState, p.connState = "closed", "closed", "closed"
	for _, t := range p.txs {
		t.stopped = true
		t.closed = true
	}
	for _, d := range p.channels {
		d.readyState = "closed"
	}
	if dt := p.dtls; dt != nil {
		dt.state, dt.ice.state = "closed", "closed"
	}
	if s := p.sctp; s != nil {
		s.state = "closed"
	}
	p.peer.Close()
	if st := p.w.rtcState(); st != nil {
		delete(st.peers, p)
	}
}

func (p *rtcPeerConnection) OnSignalingStateChange(s string) {
	if p.closed || s == "" {
		return
	}
	p.refresh()
	if s == p.signaling {
		return
	}
	p.signaling = s
	p.w.FireEvent(p, "signalingstatechange", false, false)
	if s == "stable" {
		p.updateNegotiationNeeded()
	}
}

func (p *rtcPeerConnection) OnICEGatheringStateChange(s string) {
	if p.closed || s == "" || s == p.iceGatherState {
		return
	}
	p.iceGatherState = s
	p.syncTransports(true)
	p.w.FireEvent(p, "icegatheringstatechange", false, false)
}

func (p *rtcPeerConnection) OnICEConnectionStateChange(s string) {
	if p.closed || s == "" || s == p.iceConnState {
		return
	}
	p.iceConnState = s
	p.syncTransports(true)
	p.w.FireEvent(p, "iceconnectionstatechange", false, false)
}

func (p *rtcPeerConnection) OnConnectionStateChange(s string) {
	if p.closed || s == "" || s == p.connState {
		return
	}
	p.connState = s
	p.refresh()
	p.syncTransports(true)
	p.w.FireEvent(p, "connectionstatechange", false, false)
}

func (p *rtcPeerConnection) OnICECandidate(c *pc.ICECandidateInit, url string) {
	if p.closed {
		return
	}
	p.refresh()
	w := p.w
	var cand js.Value = js.Null
	if c != nil {
		rc := &rtcCandidate{candidate: c.Candidate, sdpMid: c.SDPMid, sdpMLineIndex: c.SDPMLineIndex, ufrag: c.UsernameFragment}
		if url != "" {
			u := url
			rc.url = &u
		}
		rc.parsed = parseICECandidate(rc.candidate)
		cand = w.rt.NewHostObject(w.classes["RTCIceCandidate"].JS, rc).Value()
	}
	w.fireRTCEvent(p, "icecandidate", "RTCPeerConnectionIceEvent", "candidate", cand)
}

func (p *rtcPeerConnection) OnICECandidateError(address string, port int, url string, code int, text string) {
	if p.closed {
		return
	}
	w := p.w
	var addr, host, portV js.Value = js.Null, js.Null, js.Null
	if address != "" {
		addr = Str(address)
		host = Str(address + ":" + itoa(port))
		portV = Int(port)
	}
	if len(text) > 256 {
		text = text[:256]
	}
	w.fireRTCEvent(p, "icecandidateerror", "RTCPeerConnectionIceErrorEvent",
		"address", addr, "hostCandidate", host, "port", portV, "url", Str(url),
		"errorCode", Int(code), "errorText", Str(text))
}

func (p *rtcPeerConnection) OnTrack(r rtcReceiver, t rtcTransceiver, streams []*mstream.Stream) {
	if p.closed || t == nil {
		return
	}
	w := p.w
	tx := p.wrapTx(t)
	rj := tx.receiver
	if r != nil && r != tx.receiver.r {
		rj = p.wrapReceiver(r, tx)
	}
	var svals []js.Value
	for _, s := range streams {
		if s != nil {
			svals = append(svals, w.rtcWrapStream(s))
		}
	}
	w.fireRTCEvent(p, "track", "RTCTrackEvent",
		"receiver", rj.JSObject().Value(),
		"track", w.rtcWrapTrack(rj.r.Track()),
		"streams", w.frozenArray(svals),
		"transceiver", tx.JSObject().Value())
	for _, s := range streams {
		if s == nil || p.hasRemoteStream(s) || len(p.remoteStreams) >= 1024 {
			continue
		}
		p.remoteStreams = append(p.remoteStreams, s)
		w.fireRTCEvent(p, "addstream", "MediaStreamEvent", "stream", w.rtcWrapStream(s))
	}
}

func (p *rtcPeerConnection) hasRemoteStream(s *mstream.Stream) bool {
	for _, x := range p.remoteStreams {
		if x == s {
			return true
		}
	}
	return false
}

func (p *rtcPeerConnection) OnDataChannel(d rtcChannel) {
	if p.closed || d == nil {
		return
	}
	dc := p.wrapChannel(d, nil)
	p.w.fireRTCEvent(p, "datachannel", "RTCDataChannelEvent", "channel", dc.JSObject().Value())
	dc.announced()
}

func (p *rtcPeerConnection) OnNegotiationNeeded() {
	if p.closed {
		return
	}
	if len(p.ops) > 0 || p.signaling != "stable" {
		p.negPending = true
		return
	}
	p.negPending = false
	p.w.FireEvent(p, "negotiationneeded", false, false)
}

// updateNegotiationNeeded fires a held-back negotiationneeded event once
// the chain is empty and signaling is stable again (in a task, re-checked
// then; the core confirms negotiation is still needed when it can).
func (p *rtcPeerConnection) updateNegotiationNeeded() {
	if !p.negPending || p.closed || len(p.ops) > 0 || p.signaling != "stable" {
		return
	}
	p.w.Post("webrtc", func() {
		if !p.negPending || p.closed || len(p.ops) > 0 || p.signaling != "stable" {
			return
		}
		p.negPending = false
		if c, ok := p.peer.(rtcNegotiationChecker); ok && !c.NegotiationNeeded() {
			return
		}
		p.w.FireEvent(p, "negotiationneeded", false, false)
	})
}

// ---------------------------------------------------------------------------
// Stats

func (p *rtcPeerConnection) getStats(c *Call) js.Value {
	w := p.w
	var sel any
	if v := c.Arg(0); !v.IsNullish() {
		t, ok := w.rtcTrackOf(v)
		if !ok {
			c.TypeError("%s", rtcExecPrefix("getStats")+"parameter 1 is not of type 'MediaStreamTrack'.")
		}
		var found []any
		for _, tx := range p.transceivers() {
			if tx.sender.s.Track() == t {
				found = append(found, tx.sender.s)
			}
			if tx.receiver.r.Track() == t {
				found = append(found, tx.receiver.r)
			}
		}
		if len(found) != 1 {
			c.DOMError("InvalidAccessError", rtcExecPrefix("getStats")+"There is no sender or receiver for the track.")
		}
		sel = found[0]
	}
	return p.stats(sel)
}

// stats collects a report for selector (nil, rtcSender or rtcReceiver).
func (p *rtcPeerConnection) stats(sel any) js.Value {
	w := p.w
	prom, resolve, _ := w.NewPromise()
	p.peer.GetStats(sel, func(r pc.Report) {
		resolve(w.newStatsReport(r))
	})
	return prom.Value()
}

// ---------------------------------------------------------------------------
// Legacy stream API

func (p *rtcPeerConnection) addStream(c *Call) {
	w := p.w
	pfx := rtcExecPrefix("addStream")
	s, ok := w.rtcStreamOf(c.Arg(0))
	if !ok {
		c.TypeError("%s", pfx+"parameter 1 is not of type 'MediaStream'.")
	}
	if p.closed {
		c.DOMError("InvalidStateError", pfx+rtcClosedMsg)
	}
	for _, x := range p.localStreams {
		if x == s {
			return
		}
	}
	if len(p.localStreams) >= 1024 {
		c.DOMError("OperationError", pfx+"Too many streams.")
	}
	p.localStreams = append(p.localStreams, s)
	for _, t := range s.Tracks() {
		if p.senderFor(t) != nil {
			continue
		}
		if _, err := p.peer.AddTrack(t, s.ID()); err != nil {
			c.DOMError(rtcErrName(err, "OperationError"), pfx+rtcErrMessage(err))
		}
	}
}

func (p *rtcPeerConnection) removeStream(c *Call) {
	w := p.w
	pfx := rtcExecPrefix("removeStream")
	s, ok := w.rtcStreamOf(c.Arg(0))
	if !ok {
		c.TypeError("%s", pfx+"parameter 1 is not of type 'MediaStream'.")
	}
	if p.closed {
		c.DOMError("InvalidStateError", pfx+rtcClosedMsg)
	}
	for i, x := range p.localStreams {
		if x == s {
			p.localStreams = withoutAt(p.localStreams, i)
			break
		}
	}
	for _, t := range s.Tracks() {
		if sj := p.senderFor(t); sj != nil {
			_ = p.peer.RemoveTrack(sj.s)
		}
	}
}

// senderFor returns the sender currently sending t.
func (p *rtcPeerConnection) senderFor(t *mstream.Track) *rtcSenderJS {
	for _, tx := range p.transceivers() {
		if !tx.isStopped() && tx.sender.s.Track() == t {
			return tx.sender
		}
	}
	return nil
}

// rtcSDPSyntax is Chromium's first parse check: a description that does
// not start with "v=" fails before any state check, with this text
// ("Failed to parse SessionDescription. <sdp> Expect line: v="). Deeper
// syntax errors come from the core's parser.
func rtcSDPSyntax(sdp string) string {
	if strings.HasPrefix(sdp, "v=") {
		return ""
	}
	first := sdp
	if i := strings.IndexAny(first, "\r\n"); i >= 0 {
		first = first[:i]
	}
	return "Failed to parse SessionDescription. " + rtcClip(first) + " Expect line: v="
}
