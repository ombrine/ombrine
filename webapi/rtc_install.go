package webapi

// WebRTC bindings (videoconferencing design, seat 13 API-INTEROP):
// installation, gating and per-window state.
//
// Exposure (design b' "Exposure", decisions D3 and D5): the interfaces
// exist only when the host implements RTCHost and RTCEnv() returns an
// environment for this document. The engine returns nil while the WebRTC
// pref is off, for opaque origins and, unless the user allowed insecure
// contexts, for insecure documents. Nil means no RTCPeerConnection global
// at all (and no RTC* interfaces), so feature detection fails cleanly
// instead of finding a constructor that throws. Workers get nothing (the
// M4 RTCRtpScriptTransform work adds RTCDataChannel transfer and encoded
// frames there).

import (
	"browser/js"
	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/pc"
)

// rtcWindowState is the WebRTC state of one window (stored on its
// document node: the window type belongs to the webapi owner).
type rtcWindowState struct {
	env   *pc.Env // the host's environment with Post routed through Window.Post
	peers map[*rtcPeerConnection]struct{}

	trackWrappers  map[*mstream.Track]*js.Object
	streamWrappers map[*mstream.Stream]*js.Object
	fallbackTrack  *Class
	fallbackStream *Class
}

const rtcStateKey = "webapi.rtc"

// rtcState returns the window's WebRTC state (nil when not installed).
func (w *Window) rtcState() *rtcWindowState {
	if w.doc == nil {
		return nil
	}
	st, _ := w.doc.Node.UserData(rtcStateKey).(*rtcWindowState)
	return st
}

// rtcHostEnv asks the host for the document's environment.
func (w *Window) rtcHostEnv() *pc.Env {
	if w.wk != nil || w.doc == nil {
		return nil
	}
	h, ok := w.host.(RTCHost)
	if !ok {
		return nil
	}
	return h.RTCEnv()
}

// installRTC defines the WebRTC interfaces when the host allows them.
// Called once while the window is installed (ext_install.go).
func (w *Window) installRTC() {
	if w.rtcState() != nil {
		return // already installed
	}
	env := w.rtcHostEnv()
	if env == nil {
		return
	}
	// The backend posts through the window: closed-window check, panic
	// guard and a microtask checkpoint after each callback.
	e := *env
	e.Post = func(fn func()) { w.Post("webrtc", fn) }
	if e.Limits == (rtc.Limits{}) {
		e.Limits = rtc.DefaultLimits()
	}
	e.Limits = e.Limits.WithDefaults()
	st := &rtcWindowState{
		env:            &e,
		peers:          map[*rtcPeerConnection]struct{}{},
		trackWrappers:  map[*mstream.Track]*js.Object{},
		streamWrappers: map[*mstream.Stream]*js.Object{},
	}
	w.doc.Node.SetUserData(rtcStateKey, st)
	w.installRTCMediaFallback(st)
	w.installRTCErrors()            // rtc_events.go: RTCError, RTCErrorEvent
	w.installRTCEvents()            // rtc_events.go: RTCPeerConnectionIceEvent, RTCTrackEvent, ...
	w.installRTCDescriptions()      // rtc_sdp.go: RTCSessionDescription, RTCIceCandidate
	w.installRTCCertificate()       // rtc_transport.go
	w.installRTCTransports()        // rtc_transport.go: RTCDtlsTransport, RTCIceTransport, RTCSctpTransport
	w.installRTCStatsReport()       // rtc_stats.go
	w.installRTCDTMF()              // rtc_dtmf.go
	w.installRTCRtp()               // rtc_rtp.go: RTCRtpTransceiver, RTCRtpSender, RTCRtpReceiver
	w.installRTCEncodedTransforms() // rtc_transform.go: RTCRtpScriptTransform, RTCEncoded*Frame
	w.installRTCDataChannel()       // rtc_dc.go
	w.installRTCPeerConnection()
}

// rtcClose closes every peer connection of the window (navigation, tab
// close, discard; Window.Close calls it).
func (w *Window) rtcClose() {
	st := w.rtcState()
	if st == nil {
		return
	}
	for p := range st.peers {
		p.closeConnection(false)
	}
}

// rtcBlocksBFCache reports whether an open peer connection keeps the
// document out of the back/forward cache (Chromium: "WebRTC" blocker;
// closed connections do not block).
func (w *Window) rtcBlocksBFCache() bool {
	st := w.rtcState()
	return st != nil && len(st.peers) > 0
}
