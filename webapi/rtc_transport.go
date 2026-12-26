package webapi

// WebRTC bindings: RTCCertificate (and RTCPeerConnection.generateCertificate),
// RTCDtlsTransport, RTCIceTransport and RTCSctpTransport.
//
// The core runs one ICE+DTLS transport per BUNDLE group; we negotiate
// max-bundle-compatible offers, so every sender and receiver of a peer
// connection shares one RTCDtlsTransport (created when the first local or
// remote description is applied, null before, as in Chromium). Their
// states follow the peer connection's connection and ICE states until the
// core reports per-transport states.

import (
	"crypto/rand"
	"math"
	"strings"
	"time"

	"browser/dom"
	"browser/js"
	"browser/rtc/dtls"
	"browser/rtc/pc"
)

// Certificate expiry bounds: Chromium caps certificates at one year.
const rtcMaxCertExpiry = 365 * 24 * time.Hour

func (w *Window) installRTCCertificate() {
	cl := w.DefineClass("RTCCertificate", "", nil, 0)
	ch := func(c *Call) *rtcCertificate { return HostAs[*rtcCertificate](c) }
	cl.Getter("expires", func(c *Call) js.Value {
		return Num(float64(ch(c).cert.NotAfter.UnixMilli()))
	})
	cl.Method("getFingerprints", 0, func(c *Call) js.Value {
		var vals []js.Value
		for _, f := range ch(c).fps {
			o := w.rt.NewObject()
			o.Set(w.rt, "algorithm", Str(f.alg))
			o.Set(w.rt, "value", Str(f.value))
			vals = append(vals, o.Value())
		}
		return w.NewArray(vals...)
	})
}

// rtcGenerateCertificate implements RTCPeerConnection.generateCertificate.
func (w *Window) rtcGenerateCertificate(c *Call) js.Value {
	const pfx = "Failed to execute 'generateCertificate' on 'RTCPeerConnection': "
	c.Need(1)
	notSupported := func() {
		c.DOMError("NotSupportedError", pfx+"The 1st argument provided is an AlgorithmIdentifier with a supported algorithm name, but the parameters are not supported.")
	}
	v := c.Arg(0)
	o := v.Object()
	if o == nil {
		// a string AlgorithmIdentifier names no parameters
		c.DOMError("NotSupportedError", pfx+"The 1st argument provided is an AlgorithmIdentifier, but it has no supported parameters.")
	}
	name := strings.ToUpper(w.toStr(c.Get(o, "name")))
	var alg dtls.KeyAlg
	switch name {
	case "ECDSA":
		if w.toStr(c.Get(o, "namedCurve")) != "P-256" {
			notSupported()
		}
		alg = dtls.ECDSAP256
	case "RSASSA-PKCS1-V1_5":
		if !strings.EqualFold(w.toStr(c.Get(o, "hash")), "SHA-256") {
			notSupported()
		}
		ml := w.toNum(c.Get(o, "modulusLength"))
		switch ml {
		case 2048:
			alg = dtls.RSA2048
		case 1024:
			alg = dtls.RSA1024
		default:
			notSupported()
		}
		pe, ok, err := w.BytesOf(c.Get(o, "publicExponent"))
		c.Check(err)
		if !ok || string(pe) != "\x01\x00\x01" {
			notSupported()
		}
	default:
		c.DOMError("NotSupportedError", pfx+"The 1st argument provided is an AlgorithmIdentifier, but the algorithm is not supported.")
	}
	validity := 30 * 24 * time.Hour
	expiresSet := false
	if ev := c.Get(o, "expires"); !ev.IsUndefined() {
		f := w.toNum(ev)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError(pfx + "Failed to read the 'expires' property from 'RTCCertificateExpiration': Value is not a finite number.")
		}
		f = math.Trunc(f)
		if f < 0 || f > 1<<53 {
			c.TypeError(pfx + "Failed to read the 'expires' property from 'RTCCertificateExpiration': Value is outside the 'unsigned long long' value range.")
		}
		validity = time.Duration(math.Min(f, float64(rtcMaxCertExpiry/time.Millisecond))) * time.Millisecond
		expiresSet = true
	}
	p, resolve, reject := w.NewPromise()
	select {
	case rtcCertPending <- struct{}{}:
	default:
		reject(w.newDOMException("OperationError", pfx+"Too many pending certificate generations."))
		return p.Value()
	}
	now := w.host.Now()
	wctx := w.ctx
	go func() {
		defer func() { <-rtcCertPending }()
		select {
		case rtcCertSem <- struct{}{}:
		case <-wctx.Done():
			return
		}
		defer func() { <-rtcCertSem }()
		// key generation (RSA: tens of milliseconds) off the page loop
		genValidity := validity
		if genValidity <= 0 {
			genValidity = time.Millisecond // dtls treats <= 0 as its default
		}
		cert, err := dtls.GenerateCertificate(alg, genValidity, rand.Reader)
		if wctx.Err() != nil {
			return
		}
		var fp string
		if err == nil {
			fp, err = dtls.Fingerprint(cert.DER, "sha-256")
		}
		w.Post("webrtc", func() {
			if err != nil {
				reject(w.newDOMException("OperationError", pfx+"Certificate generation failed."))
				return
			}
			if expiresSet || validity > 0 {
				// the attribute follows the requested lifetime exactly
				cert.NotAfter = now.Add(validity)
			}
			rc := &rtcCertificate{cert: cert, fps: []rtcFingerprint{{alg: "sha-256", value: strings.ToLower(fp)}}}
			resolve(w.rt.NewHostObject(w.classes["RTCCertificate"].JS, rc).Value())
		})
	}()
	return p.Value()
}

var (
	rtcCertSem     = make(chan struct{}, 4)
	rtcCertPending = make(chan struct{}, 32)
)

// rtcCertExpired reports whether a certificate is expired at the window's
// current time.
func (w *Window) rtcCertExpired(rc *rtcCertificate) bool {
	return !rc.cert.NotAfter.After(w.host.Now())
}

// ---------------------------------------------------------------------------
// Transports

type rtcIceTransport struct {
	Target
	pcj      *rtcPeerConnection
	state    string
	gather   string
	role     string
	selected bool
}

type rtcDtlsTransport struct {
	Target
	pcj   *rtcPeerConnection
	ice   *rtcIceTransport
	state string
}

type rtcSctpTransport struct {
	Target
	pcj         *rtcPeerConnection
	state       string
	maxMessage  int
	maxChannels int // 0: null (not connected yet)
}

func (w *Window) installRTCTransports() {
	it := w.DefineClass("RTCIceTransport", "EventTarget", nil, 0)
	ih := func(c *Call) *rtcIceTransport { return HostAs[*rtcIceTransport](c) }
	it.Getter("role", func(c *Call) js.Value { return Str(ih(c).role) })
	it.Getter("state", func(c *Call) js.Value { return Str(ih(c).state) })
	it.Getter("gatheringState", func(c *Call) js.Value { return Str(ih(c).gather) })
	it.Method("getLocalCandidates", 0, func(c *Call) js.Value { ih(c); return w.NewArray() })
	it.Method("getRemoteCandidates", 0, func(c *Call) js.Value { ih(c); return w.NewArray() })
	it.Method("getSelectedCandidatePair", 0, func(c *Call) js.Value { ih(c); return js.Null })
	it.Method("getLocalParameters", 0, func(c *Call) js.Value { ih(c); return js.Null })
	it.Method("getRemoteParameters", 0, func(c *Call) js.Value { ih(c); return js.Null })
	it.Handlers("statechange", "gatheringstatechange", "selectedcandidatepairchange")

	dt := w.DefineClass("RTCDtlsTransport", "EventTarget", nil, 0)
	dh := func(c *Call) *rtcDtlsTransport { return HostAs[*rtcDtlsTransport](c) }
	dt.Getter("iceTransport", func(c *Call) js.Value { return dh(c).ice.JSObject().Value() })
	dt.Getter("state", func(c *Call) js.Value { return Str(dh(c).state) })
	dt.Method("getRemoteCertificates", 0, func(c *Call) js.Value { dh(c); return w.NewArray() })
	dt.Handlers("statechange", "error")

	st := w.DefineClass("RTCSctpTransport", "EventTarget", nil, 0)
	sh := func(c *Call) *rtcSctpTransport { return HostAs[*rtcSctpTransport](c) }
	st.Getter("transport", func(c *Call) js.Value {
		s := sh(c)
		return s.pcj.dtlsTransport().JSObject().Value()
	})
	st.Getter("state", func(c *Call) js.Value { return Str(sh(c).state) })
	st.Getter("maxMessageSize", func(c *Call) js.Value {
		s := sh(c)
		if s.maxMessage <= 0 {
			return Num(math.Inf(1))
		}
		return Int(s.maxMessage)
	})
	st.Getter("maxChannels", func(c *Call) js.Value {
		if n := sh(c).maxChannels; n > 0 {
			return Int(n)
		}
		return js.Null
	})
	st.Handlers("statechange")
}

// dtlsTransport returns the peer connection's (bundle) DTLS transport,
// creating it on first use.
func (p *rtcPeerConnection) dtlsTransport() *rtcDtlsTransport {
	if p.dtls != nil {
		return p.dtls
	}
	w := p.w
	it := &rtcIceTransport{pcj: p, state: "new", gather: "new", role: "unknown"}
	it.SetJSObject(w.rt.NewHostObject(w.classes["RTCIceTransport"].JS, it))
	dt := &rtcDtlsTransport{pcj: p, ice: it, state: "new"}
	dt.SetJSObject(w.rt.NewHostObject(w.classes["RTCDtlsTransport"].JS, dt))
	p.dtls = dt
	p.syncTransports(false)
	return dt
}

// hasSCTP reports whether an applied description (local or remote,
// current or pending) has a data m-section: pc.sctp is non-null then.
func (p *rtcPeerConnection) hasSCTP() bool {
	if p.closed {
		return p.sctp != nil
	}
	for _, d := range []*pc.SessionDescription{p.snap.CurrentLocal, p.snap.PendingLocal, p.snap.CurrentRemote, p.snap.PendingRemote} {
		if d != nil && (strings.HasPrefix(d.SDP, "m=application") || strings.Contains(d.SDP, "\nm=application")) {
			return true
		}
	}
	return false
}

// hasLocalTransport reports whether a local description was applied (the
// RTCDtlsTransport of senders and receivers exists from then on).
func (p *rtcPeerConnection) hasLocalTransport() bool {
	return p.dtls != nil && (p.closed || p.snap.CurrentLocal != nil || p.snap.PendingLocal != nil)
}

// sctpTransport returns the SCTP transport once one was negotiated (nil
// before, and again after a rollback removed it).
func (p *rtcPeerConnection) sctpTransport() *rtcSctpTransport {
	if p.sctp != nil {
		return p.sctp
	}
	if !p.hasSCTP() {
		return nil
	}
	w := p.w
	s := &rtcSctpTransport{pcj: p, state: "connecting", maxMessage: p.snap.SCTPMaxMessage}
	s.SetJSObject(w.rt.NewHostObject(w.classes["RTCSctpTransport"].JS, s))
	p.sctp = s
	p.dtlsTransport()
	p.syncTransports(false)
	return s
}

// syncTransports derives the transport states from the cached peer
// connection states, firing statechange events when fire is set.
func (p *rtcPeerConnection) syncTransports(fire bool) {
	w := p.w
	if dt := p.dtls; dt != nil {
		it := dt.ice
		if s := p.iceConnState; s != it.state {
			it.state = s
			if fire {
				w.FireEvent(it, "statechange", false, false)
			}
		}
		if g := p.iceGatherState; g != it.gather {
			it.gather = g
			if fire {
				w.FireEvent(it, "gatheringstatechange", false, false)
			}
		}
		ds := dtlsStateFor(p.connState)
		if ds != dt.state && !(dt.state == "connected" && ds == "connecting") {
			dt.state = ds
			if fire {
				w.FireEvent(dt, "statechange", false, false)
			}
		}
	}
	if s := p.sctp; s != nil {
		ns := s.state
		switch p.connState {
		case "connected":
			ns = "connected"
			if s.maxChannels == 0 {
				s.maxChannels = 65535
			}
		case "closed", "failed":
			ns = "closed"
		}
		if p.snap.SCTPMaxMessage > 0 {
			s.maxMessage = p.snap.SCTPMaxMessage
		}
		if ns != s.state {
			s.state = ns
			if fire {
				w.FireEvent(s, "statechange", false, false)
			}
		}
	}
}

// dtlsStateFor maps RTCPeerConnectionState to RTCDtlsTransportState.
func dtlsStateFor(conn string) string {
	switch conn {
	case "connecting", "connected", "failed", "closed":
		return conn
	case "disconnected":
		return "connected"
	}
	return "new"
}

var _ dom.EventTarget = (*rtcDtlsTransport)(nil)
