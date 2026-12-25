package video

// Encoder side of the video codec registry (WebRTC senders; see the
// videoconferencing design, contract b.6 "Codec encoders"). Encoders take
// 8-bit 4:2:0 Frames (I420: Y, U, V planes, ChromaShiftX = ChromaShiftY = 1)
// and return one compressed frame per call.
//
// Contract summary:
//
//   - An Encoder is driven by one goroutine (the sender's encode worker)
//     and may use up to EncoderConfig.Threads internal workers.
//   - Encode never panics on any input frame (sizes are validated against
//     the configured size; implementations recover at the boundary with
//     Guard). The returned EncodedFrame and its Data are owned by the
//     caller until the next Encode call on the same encoder, which may
//     reuse the buffer.
//   - (nil, nil) from Encode means rate control dropped the frame (the
//     caller sends nothing; the next frame still decodes).
//   - Configure may be called again at any time (resolution, layer or
//     rate change); a resolution or layer-count change makes the next
//     frame a key frame.

import (
	"browser/media"
	"fmt"
	"sort"
	"sync"
	"time"
)

// EncoderConfig configures a video encoder.
type EncoderConfig struct {
	Width, Height int // coded size; frames passed to Encode must match
	FPS           float64

	// StartBitrate, MinBitrate, MaxBitrate in bits per second. Zero
	// values pick defaults from the size and frame rate.
	StartBitrate, MinBitrate, MaxBitrate int

	// TemporalLayers is 1..3 (WebRTC L1T1..L1T3).
	TemporalLayers int

	// Threads bounds the encoder's internal workers (0 = 1).
	Threads int
	// Screen is the content hint for screen sharing (text and detail over
	// motion).
	Screen bool

	// MaxNALSize is for H.264 packetization-mode 0; 0 = unlimited.
	MaxNALSize int
	// Fmtp holds negotiated SDP format parameters (profile-level-id, ...).
	Fmtp map[string]string
	// NoPlatform forbids hardware and OS encoders (the per-site hardware
	// video policy): only pure-Go encoders (VP8) may serve the stream;
	// otherwise Configure fails with ErrPlatformNotAllowed.
	NoPlatform bool
}

// EncodedFrame is one compressed frame.
type EncodedFrame struct {
	Data          []byte
	Key           bool
	PTS           time.Duration
	Width, Height int

	// TemporalID is the temporal layer (0 = base). LayerSync is set when
	// the frame references only the base layer, so a receiver that
	// switches up to TemporalID may start decoding here. Droppable means
	// no later frame references this one.
	TemporalID int
	LayerSync  bool
	Droppable  bool

	// QP is the quantizer used, on the codec's own scale (VP8: 0..127).
	QP int
}

// Encoder compresses a stream of frames.
type Encoder interface {
	// Configure sets (or changes) the encoder configuration.
	Configure(c EncoderConfig) error
	// Encode compresses one frame. forceKey requests a key frame (PLI,
	// FIR, new receiver). (nil, nil) means the frame was dropped by rate
	// control.
	Encode(f *Frame, forceKey bool) (*EncodedFrame, error)
	// SetRates updates the target bitrate (bps) and frame rate, from the
	// congestion controller's allocation.
	SetRates(bitrate int, fps float64)
	// Close releases resources (worker goroutines).
	Close()
}

// EncoderFactory creates an encoder.
type EncoderFactory func() Encoder

var (
	encMu    sync.RWMutex
	encoders = map[string]EncoderFactory{}
)

// RegisterEncoder makes an encoder available for a canonical codec name
// (media.CodecVP8, media.CodecH264, ...).
func RegisterEncoder(codec string, f func() Encoder) {
	encMu.Lock()
	encoders[codec] = f
	encMu.Unlock()
}

// NewEncoder returns a new encoder for the codec.
func NewEncoder(codec string) (Encoder, error) {
	encMu.RLock()
	f := encoders[codec]
	encMu.RUnlock()
	if f == nil {
		return nil, fmt.Errorf("%w: no encoder for %q", ErrUnsupported, codec)
	}
	return f(), nil
}

// EncoderCodecs lists codecs with a registered encoder.
func EncoderCodecs() []string {
	encMu.RLock()
	defer encMu.RUnlock()
	s := make([]string, 0, len(encoders))
	for k := range encoders {
		s = append(s, k)
	}
	sort.Strings(s)
	return s
}

// CheckI420 reports whether f is an 8-bit 4:2:0 frame of exactly w x h
// whose planes and strides cover the visible area. Encoders call it
// before reading any plane.
func CheckI420(f *Frame, w, h int) error {
	if f == nil {
		return fmt.Errorf("%w: nil frame", ErrCorrupt)
	}
	if f.Width != w || f.Height != h {
		return fmt.Errorf("%w: frame is %dx%d, encoder configured for %dx%d", ErrCorrupt, f.Width, f.Height, w, h)
	}
	if f.HighBitDepth() || (f.BitDepth != 0 && f.BitDepth != 8) || f.ChromaShiftX != 1 || f.ChromaShiftY != 1 {
		return fmt.Errorf("%w: encoder needs 8-bit 4:2:0", ErrUnsupported)
	}
	cw, ch := (w+1)>>1, (h+1)>>1
	if w <= 0 || h <= 0 || w > media.MaxVideoWidth || h > media.MaxVideoHeight || int64(w)*int64(h) > media.MaxVideoPixels ||
		!planeFits(len(f.Y), f.YStride, w, h) || !planeFits(len(f.U), f.UVStride, cw, ch) || !planeFits(len(f.V), f.UVStride, cw, ch) {
		return fmt.Errorf("%w: planes too small for %dx%d", ErrCorrupt, w, h)
	}
	return nil
}
