package opus

import (
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

func init() {
	audio.RegisterEncoder(media.CodecOpus, func() audio.Encoder { return &AudioEncoder{} })
}

// AudioEncoder adapts StreamEncoder to audio.Encoder with libwebrtc's
// defaults (complexity 9, constrained VBR, VoIP application for voice).
type AudioEncoder struct {
	st    *StreamEncoder
	cfg   audio.EncoderConfig
	frame int
}

// Configure (re)creates the encoder for c.
func (a *AudioEncoder) Configure(c audio.EncoderConfig) error {
	if c.FrameDuration > 120*time.Millisecond {
		return ErrBadArg
	}
	frame := c.Frames()
	if c.SampleRate <= 0 || frameSizeSelect(frame, c.SampleRate) <= 0 {
		return ErrBadArg
	}
	app := ApplicationAudio
	if c.Voice {
		app = ApplicationVoIP
	}
	st, err := NewStreamEncoder(c.SampleRate, c.Channels, app)
	if err != nil {
		return err
	}
	br := c.Bitrate
	if br <= 0 {
		br = 32000 * c.Channels
	}
	st.SetBitrate(br)
	cx := c.Complexity
	if cx <= 0 || cx > 10 {
		cx = 9
	}
	st.SetComplexity(cx)
	st.SetVBR(!c.CBR)
	if c.FEC {
		st.SetInbandFEC(1)
	}
	st.SetPacketLossPerc(max(0, min(100, c.ExpectedLossPercent)))
	st.SetDTX(c.DTX)
	if hz := c.MaxBandwidthHz; hz > 0 {
		bw := BandwidthFull
		switch {
		case hz <= 4000:
			bw = BandwidthNarrow
		case hz <= 6000:
			bw = BandwidthMedium
		case hz <= 8000:
			bw = BandwidthWide
		case hz <= 12000:
			bw = BandwidthSuperWide
		}
		st.SetMaxBandwidth(bw)
	}
	a.st, a.cfg, a.frame = st, c, frame
	return nil
}

// Encode encodes one frame; a result of 2 bytes or less is a DTX frame.
func (a *AudioEncoder) Encode(pcm []float32, dst []byte) (n int, err error) {
	defer audio.Guard(&err, nil)
	if a.st == nil {
		return 0, ErrBadArg
	}
	if len(pcm) != a.frame*a.cfg.Channels {
		return 0, ErrBadArg
	}
	return a.st.Encode(pcm, a.frame, dst)
}

// SetBitrate changes the target bitrate.
func (a *AudioEncoder) SetBitrate(bps int) {
	if a.st != nil && bps > 0 {
		a.st.SetBitrate(bps)
	}
}

// SetExpectedLoss sets the expected packet loss (tunes in-band FEC).
func (a *AudioEncoder) SetExpectedLoss(percent int) {
	if a.st != nil {
		a.st.SetPacketLossPerc(max(0, min(100, percent)))
	}
}

// Lookahead is the encoder delay in samples at the input rate.
func (a *AudioEncoder) Lookahead() int {
	if a.st == nil {
		return 0
	}
	return a.st.Lookahead()
}

// FinalRange is the last packet's final range coder state.
func (a *AudioEncoder) FinalRange() uint32 {
	if a.st == nil {
		return 0
	}
	return a.st.FinalRange()
}

// Close releases the encoder.
func (a *AudioEncoder) Close() { a.st = nil }
