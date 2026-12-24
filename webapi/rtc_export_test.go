package webapi

// Test hooks for the WebRTC bindings (used by rtc_*_test.go in package
// webapi_test).

import (
	"browser/js"
	"browser/media/mstream"
	"browser/rtc/pc"
)

// Backend interfaces under exported names, so tests can implement a
// scripted fake core.
type (
	RTCPeerT        = rtcPeer
	RTCObserverT    = rtcObserver
	RTCTransceiverT = rtcTransceiver
	RTCSenderT      = rtcSender
	RTCReceiverT    = rtcReceiver
	RTCChannelT     = rtcChannel
)

// InstallRTCForTest installs the WebRTC interfaces (ext_install.go does
// it for windows once the webapi owner wires installRTC in).
func (w *Window) InstallRTCForTest() { w.installRTC() }

// RTCCloseForTest runs the page-lifecycle teardown of peer connections.
func (w *Window) RTCCloseForTest() { w.rtcClose() }

// RTCPeerCountForTest is the number of open peer connections.
func (w *Window) RTCPeerCountForTest() int {
	if st := w.rtcState(); st != nil {
		return len(st.peers)
	}
	return 0
}

// RTCBlocksBFCacheForTest reports the back/forward cache blocker.
func (w *Window) RTCBlocksBFCacheForTest() bool { return w.rtcBlocksBFCache() }

// RTCWrapTrackForTest returns the JS object of a Go track (a local track
// for addTrack without getUserMedia).
func (w *Window) RTCWrapTrackForTest(t *mstream.Track) js.Value { return w.rtcWrapTrack(t) }

// RTCWrapStreamForTest returns the JS object of a Go stream.
func (w *Window) RTCWrapStreamForTest(s *mstream.Stream) js.Value { return w.rtcWrapStream(s) }

// SetRTCBackendForTest replaces the core constructor; the returned
// function restores it.
func SetRTCBackendForTest(f func(env *pc.Env, c pc.Configuration) (rtcPeer, error)) func() {
	old := rtcNewPeer
	rtcNewPeer = f
	return func() { rtcNewPeer = old }
}

// SetRTCCapabilitiesForTest replaces the capability source.
func SetRTCCapabilitiesForTest(f func(mstream.Kind, bool) pc.RTPCapabilities) func() {
	old, oldO := rtcCapabilities, rtcCapsOverridden
	rtcCapabilities, rtcCapsOverridden = f, true
	return func() { rtcCapabilities, rtcCapsOverridden = old, oldO }
}

// ParseICECandidateForTest exposes the candidate parser (fuzzing).
func ParseICECandidateForTest(s string) (foundation string, ok bool) {
	f := parseICECandidate(s)
	if f == nil {
		return "", false
	}
	return f.foundation, true
}

// ParseICEURLForTest exposes the STUN/TURN URL checker (fuzzing).
func ParseICEURLForTest(u string) (string, bool) { return parseICEURL(u) }

// NewStatsReportForTest converts a core report into a JS RTCStatsReport.
func (w *Window) NewStatsReportForTest(r pc.Report) js.Value { return w.newStatsReport(r) }
