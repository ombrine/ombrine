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
