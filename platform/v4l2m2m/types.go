package v4l2m2m

import (
	"errors"
	"fmt"
	"time"

	"browser/media/codec/video"
)

// Codec is a canonical codec name of package media (media.CodecH264,
// media.CodecHEVC, media.CodecVP8, media.CodecVP9, media.CodecAV1).
type Codec = string

// Device is one stateful V4L2 codec device found by Probe.
type Device struct {
	Path   string // /dev/videoN
	Driver string // v4l2_capability.driver
	Card   string // v4l2_capability.card
	// Decode lists the codecs the device decodes (compressed formats on
	// its OUTPUT queue, raw ones on CAPTURE); Encode the codecs it
	// encodes (compressed on CAPTURE, raw on OUTPUT).
	Decode, Encode []Codec
	// MaxW, MaxH: the largest coded size VIDIOC_ENUM_FRAMESIZES reports
	// for any of the codecs (clamped to the media limits; 0 = unknown).
	MaxW, MaxH int
}

// DecoderOptions tunes OpenDecoder. The zero value means defaults.
type DecoderOptions struct {
	// Width, Height: the coded size from the container, used as the
	// OUTPUT format's placeholder size and for the OUTPUT buffer size
	// (0 = unknown; the stream header decides).
	Width, Height int
	// MaxWidth, MaxHeight, MaxPixels lower the media package limits for
	// decoded frames (0 = media.MaxVideoWidth / MaxVideoHeight /
	// MaxVideoPixels).
	MaxWidth, MaxHeight, MaxPixels int
	// OutputBuffers, ExtraCaptureBuffers: buffer counts (0 = 6 and 4;
	// the total per queue is capped at 32).
	OutputBuffers, ExtraCaptureBuffers int
	// Timeout bounds every wait on the device (0 = 2 s).
	Timeout time.Duration
	// LowLatency (real-time streams) asks the driver to return each
	// picture as soon as it is decoded (display delay 0) where it has the
	// V4L2_CID_MPEG_VIDEO_DEC_DISPLAY_DELAY controls.
	LowLatency bool
}

// MaxSampleSize bounds one coded sample (and the OUTPUT buffer size the
// decoder asks for).
const MaxSampleSize = 16 << 20

var (
	// ErrUnavailable: V4L2 is not available on this platform.
	ErrUnavailable = errors.New("v4l2m2m: not available on this platform")
	// ErrNoDevice: the path is not a usable stateful codec device for the
	// requested codec and direction.
	ErrNoDevice = errors.New("v4l2m2m: no such codec device")
	// ErrUnsupported: the device lacks a needed feature (codec, raw
	// format). It wraps video.ErrUnsupported.
	ErrUnsupported = fmt.Errorf("v4l2m2m: %w", video.ErrUnsupported)
	// ErrTimeout: the device did not answer within the timeout; the
	// handle is dead.
	ErrTimeout = errors.New("v4l2m2m: device timed out")
	// ErrDevice: the driver reported something invalid (sizes, counts,
	// indexes, flags) or failed an operation; the handle may be dead.
	ErrDevice = errors.New("v4l2m2m: device error")
	// ErrClosed: the Decoder or Encoder was closed.
	ErrClosed = errors.New("v4l2m2m: closed")
)
