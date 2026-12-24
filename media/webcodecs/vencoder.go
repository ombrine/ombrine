package webcodecs

import (
	"fmt"
	"strconv"
	"time"

	"browser/media"
	"browser/media/codec/video"
)

// VideoEncoderConfig is a validated VideoEncoderConfig.
type VideoEncoderConfig struct {
	Codec          VideoCodec
	Width, Height  int
	Bitrate        int64 // bits/s; 0 = default
	Framerate      float64
	TemporalLayers int
	Accel          Accel
	Realtime       bool
	Screen         bool // contentHint "detail" or "text"
	ConstantRate   bool
	AnnexB         bool // H.264 avc.format "annexb" (default "avc")
	// NoPlatform: hardware and OS encoders are not allowed for the site
	// (video.EncoderConfig.NoPlatform; engine/hwvpolicy.go).
	NoPlatform bool
}

// EncodedChunk is one output of a VideoEncoder.
type EncodedChunk struct {
	Data        []byte
	Key         bool
	Timestamp   int64
	Duration    int64
	HasDuration bool
	TemporalID  int
	// Description is set on key frames whose decoder configuration
	// changed: the H.264 avcC record ("avc" format), or empty for codecs
	// without one. NewConfig marks the outputs that carry a
	// decoderConfig in their metadata.
	Description []byte
	NewConfig   bool
}

// VideoEncoder drives one video.Encoder for a WebCodecs VideoEncoder
// (one goroutine at a time).
type VideoEncoder struct {
	enc       video.Encoder
	cfg       VideoEncoderConfig
	h264      h264Out
	durs      durations
	newConfig bool
	frames    int
}

// Configure creates (or reconfigures) the encoder. Errors wrap ErrConfig.
func (e *VideoEncoder) Configure(c VideoEncoderConfig) error {
	p := EncoderParams{Width: c.Width, Height: c.Height, TemporalLayers: c.TemporalLayers, Accel: c.Accel, NoPlatform: c.NoPlatform}
	if !VideoEncoderSupported(c.Codec, p) {
		return fmt.Errorf("%w: %s %dx%d", ErrConfig, c.Codec.String, c.Width, c.Height)
	}
	if e.enc != nil && e.cfg.Codec.Codec != c.Codec.Codec {
		e.Close()
	}
	if e.enc == nil {
		enc, err := video.NewEncoder(c.Codec.Codec)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrConfig, err)
		}
		e.enc = enc
	}
	fps := c.Framerate
	if fps <= 0 || fps > 240 {
		fps = 30
	}
	bitrate := int(min(c.Bitrate, 1<<31-1))
	vc := video.EncoderConfig{Width: c.Width, Height: c.Height, FPS: fps, StartBitrate: bitrate, MaxBitrate: bitrate,
		TemporalLayers: max(1, c.TemporalLayers), Screen: c.Screen, Threads: 2, NoPlatform: c.NoPlatform}
	if bitrate > 0 && !c.ConstantRate {
		vc.MaxBitrate = bitrate + bitrate/2
	}
	if c.Codec.Codec == media.CodecH264 {
		vc.Fmtp = map[string]string{"packetization-mode": "1", "level-asymmetry-allowed": "1",
			"profile-level-id": fmt.Sprintf("%02x%02x%02x", c.Codec.Profile, h264Constraints(c.Codec), c.Codec.Level)}
	}
	if err := safeConfigure(e.enc, vc); err != nil {
		e.Close()
		return fmt.Errorf("%w: %v", ErrConfig, err)
	}
	if bitrate > 0 {
		e.enc.SetRates(bitrate, fps)
	}
	e.cfg = c
	e.newConfig = true
	return nil
}

// h264Constraints returns the constraint flags byte of an avc1 string.
func h264Constraints(vc VideoCodec) int {
	s := vc.String
	if len(s) == 11 {
		if v, err := strconv.ParseUint(s[7:9], 16, 8); err == nil {
			return int(v)
		}
	}
	return 0
}

func safeConfigure(enc video.Encoder, c video.EncoderConfig) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("encoder panic: %v", r)
		}
	}()
	return enc.Configure(c)
}

// Encode compresses the visible rect of frame (scaled to the configured
// size). It returns nil when rate control dropped the frame. Errors wrap
// ErrDecode (EncodingError).
func (e *VideoEncoder) Encode(fr *Frame, visible Rect, ts, dur int64, hasDur, key bool) (*EncodedChunk, error) {
	if e.enc == nil {
		return nil, fmt.Errorf("%w: not configured", ErrDecode)
	}
	src := fr.I420For(visible, e.cfg.Width, e.cfg.Height)
	if src == nil {
		return nil, fmt.Errorf("%w: frame conversion failed", ErrDecode)
	}
	in := *src
	in.SetRelease(nil)
	in.PTS = time.Duration(ts) * time.Microsecond
	if hasDur {
		in.Duration = time.Duration(dur) * time.Microsecond
	}
	e.durs.put(ts, dur, hasDur)
	key = key || e.frames == 0 || e.newConfig
	var ef *video.EncodedFrame
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("encoder panic: %v", r)
			}
		}()
		ef, err = e.enc.Encode(&in, key)
	}()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDecode, err)
	}
	if ef == nil {
		return nil, nil
	}
	e.frames++
	out := &EncodedChunk{Key: ef.Key, Timestamp: int64(ef.PTS / time.Microsecond), TemporalID: ef.TemporalID}
	out.Duration, out.HasDuration = e.durs.get(out.Timestamp)
	if e.cfg.Codec.Codec == media.CodecH264 {
		data, desc, err := e.h264.convert(ef.Data, !e.cfg.AnnexB)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrDecode, err)
		}
		out.Data = data
		if ef.Key && (e.newConfig || desc != nil) {
			out.NewConfig = true
			if !e.cfg.AnnexB {
				if desc == nil {
					desc = e.h264.description()
				}
				out.Description = desc
			}
		}
	} else {
		out.Data = append([]byte(nil), ef.Data...)
		out.NewConfig = ef.Key && e.newConfig
	}
	if out.NewConfig {
		e.newConfig = false
	}
	return out, nil
}

// Close releases the encoder.
func (e *VideoEncoder) Close() {
	if e.enc != nil {
		func() {
			defer func() { recover() }()
			e.enc.Close()
		}()
		e.enc = nil
	}
	e.frames = 0
}

// Implementation names the encoder in use.
func (e *VideoEncoder) Implementation() string {
	if r, ok := e.enc.(video.ImplementationReporter); ok && e.enc != nil {
		n, _ := r.Implementation()
		return n
	}
	return ""
}
