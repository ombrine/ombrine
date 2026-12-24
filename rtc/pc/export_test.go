package pc

import (
	"sync"

	"browser/media/mstream"
)

// Test codec names (internal/rtctest/fake registers its encoders and
// decoders under them).
const (
	TestAudioCodec = "x-fake-audio"
	TestVideoCodec = "x-fake-video"
)

var addTestCodecs sync.Once

// AddTestCodecs makes the fake codecs negotiable (carried as Opus and VP8
// RTP payloads).
func AddTestCodecs() {
	addTestCodecs.Do(func() {
		codecTable = append(codecTable,
			codecDesc{Name: TestAudioCodec, SDPName: "X-FAKE-AUDIO", Kind: mstream.Audio, ClockRate: 48000, Channels: 2,
				FB: []string{"transport-cc"}, PT: 63, RTPFormat: "opus"},
			codecDesc{Name: TestVideoCodec, SDPName: "X-FAKE-VIDEO", Kind: mstream.Video, ClockRate: 90000,
				FB: videoFB, PT: 120, RTXPT: 121, RTPFormat: "vp8"},
		)
	})
}

// CCTargetBps is the congestion controller's last applied send target
// (0 before the first feedback). Inline environments only.
func (p *PeerConnection) CCTargetBps() int64 {
	if p.tc == nil {
		return 0
	}
	return p.tc.ccEstimate()
}

// ProbeCapabilities is getCapabilities with the PeerConnection's probe.
func (p *PeerConnection) ProbeCapabilities(kind mstream.Kind, send bool) RTPCapabilities {
	return capabilities(p.probeFunc(), kind, send)
}

// OnLoopForTest runs fn on the transport loop.
func (p *PeerConnection) OnLoopForTest(fn func()) { p.loop.do(fn) }

// UpdateBufferedForTest runs the bufferedAmount bookkeeping of a poll
// (call it on the loop).
func (p *PeerConnection) UpdateBufferedForTest() {
	if p.tc != nil {
		p.tc.updateBuffered()
	}
}
