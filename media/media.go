// Package media holds the types shared by the container parsers
// (media/container/...), the codecs (media/codec/...) and the playback
// pipeline (media/pipeline, engine/webapi bindings).
//
// Everything that parses media bytes treats them as hostile input:
// allocations are bounded by the input size and by explicit caps, loops
// and recursion are bounded, and no panic may escape a parser or decoder
// (they recover at their public boundary as defence in depth only).
//
// Times are time.Duration (nanoseconds) on a presentation timeline that
// starts wherever the container says (fragmented MP4 and WebM clusters
// may start late; MSE timestampOffset shifts them).
package media

import (
	"errors"
	"time"
)

// TrackKind classifies a track.
type TrackKind int

const (
	KindVideo TrackKind = iota + 1
	KindAudio
	KindText
)

func (k TrackKind) String() string {
	switch k {
	case KindVideo:
		return "video"
	case KindAudio:
		return "audio"
	case KindText:
		return "text"
	}
	return "unknown"
}

// Canonical codec names (Track.Codec). Containers map their codec ids
// (Matroska "V_VP9", MP4 "vp09"/"avc1"/"mp4a"+OTI, ...) to these.
const (
	CodecVP8    = "vp8"
	CodecVP9    = "vp9"
	CodecAV1    = "av1"
	CodecH264   = "h264"
	CodecHEVC   = "hevc"
	CodecOpus   = "opus"
	CodecVorbis = "vorbis"
	CodecAAC    = "aac"
	CodecMP3    = "mp3"
	CodecFLAC   = "flac"
	CodecPCM    = "pcm" // Config: pcm.Format record (media/codec/audio/pcm: Format.Encode / ParseConfig)
	CodecPCMU   = "pcmu"
	CodecPCMA   = "pcma"
	CodecG722   = "g722"
	CodecCN     = "cn"
	CodecWebVTT = "webvtt"
)

// Track describes one elementary stream of a container.
type Track struct {
	ID    int // container track number/ID; Sample.Track refers to it
	Kind  TrackKind
	Codec string // canonical name above
	// CodecString is the RFC 6381 / WebM codecs-parameter form when the
	// container carries enough to build it ("vp09.00.10.08", "av01.0.04M.08",
	// "mp4a.40.2", "opus"); may be empty.
	CodecString string
	// Config is the codec configuration: Matroska CodecPrivate, MP4 avcC/
	// hvcC/av1C/vpcC payload, AAC AudioSpecificConfig (from esds), Opus
	// OpusHead (dOps is converted to OpusHead layout), FLAC STREAMINFO,
	// Vorbis the three Xiph-laced headers.
	Config []byte

	// Video
	Width, Height               int // coded/pixel size from the container
	DisplayWidth, DisplayHeight int // 0 = same as Width/Height
	Color                       ColorInfo

	// Audio
	SampleRate    int
	Channels      int
	BitsPerSample int // PCM only
	// CodecDelay and SeekPreRoll (Matroska; Opus pre-skip lives in Config
	// too). Decoders trim CodecDelay at the start of the stream.
	CodecDelay  time.Duration
	SeekPreRoll time.Duration

	Language string
	Name     string
	Default  bool

	// Duration of the track when known (0 = unknown / live).
	Duration time.Duration

	// Encrypted marks a protected track (MP4 encv/enca + sinf, WebM
	// ContentEncryption). Codec names the original codec; samples are
	// not decodable without EME (the pipeline reports
	// MEDIA_ERR_SRC_NOT_SUPPORTED).
	Encrypted bool
}

// Sample is one encoded access unit (a frame, or a block of audio frames).
type Sample struct {
	Track    int
	PTS      time.Duration
	DTS      time.Duration // == PTS for codecs without reordering
	Duration time.Duration // 0 = unknown (pipeline estimates from the next sample)
	Key      bool          // random access point
	Data     []byte
	// DiscardPadding: duration of decoded audio to drop at the end of this
	// sample (Matroska DiscardPadding, MP4 edit-list trimming).
	DiscardPadding time.Duration
	// DiscardFront is audio to drop from the start of the decoded frame
	// (MSE partial append window trimming); 0 for containers.
	DiscardFront time.Duration
}

// ColorInfo carries the colour description of a video stream or frame.
// Unspecified colour is Matrix = MatrixUnspecified (2) with limited range
// (BT.709 is then assumed for HD, BT.601 for SD, as browsers do). Note
// Matrix 0 is identity (GBR) per H.273: producers that do not know the
// matrix must set MatrixUnspecified, not leave the zero value; the YUV
// converter treats 0 on chroma-subsampled frames as unspecified since
// H.273 forbids identity there.
type ColorInfo struct {
	Matrix    MatrixCoefficients
	Primaries int // ISO/IEC 23091-4 colour_primaries code; 0/2 = unspecified
	Transfer  int // ISO/IEC 23091-4 transfer_characteristics; 0/2 = unspecified
	FullRange bool
}

// MatrixCoefficients is the ISO/IEC 23091-4 matrix_coefficients code.
type MatrixCoefficients int

const (
	MatrixIdentity    MatrixCoefficients = 0
	MatrixBT709       MatrixCoefficients = 1
	MatrixUnspecified MatrixCoefficients = 2
	MatrixFCC         MatrixCoefficients = 4
	MatrixBT470BG     MatrixCoefficients = 5 // == BT.601 625
	MatrixBT601       MatrixCoefficients = 6 // SMPTE 170M
	MatrixSMPTE240    MatrixCoefficients = 7
	MatrixBT2020NCL   MatrixCoefficients = 9
	MatrixBT2020CL    MatrixCoefficients = 10
)

// Errors shared across media packages.
var (
	ErrUnsupported = errors.New("media: unsupported format or codec")
	ErrInvalid     = errors.New("media: invalid data")
	ErrTooLarge    = errors.New("media: limit exceeded")
	// ErrNeedMore is returned by incremental parsers when the bytes seen so
	// far end inside a structure; feed more and call again.
	ErrNeedMore = errors.New("media: need more data")
)

// Limits applied by every parser and decoder in the media tree.
const (
	MaxVideoWidth  = 8192
	MaxVideoHeight = 8192
	MaxVideoPixels = 8192 * 4352 // 8K
	MaxSampleSize  = 32 << 20    // one encoded access unit
	MaxTracks      = 64
	MaxChannels    = 8
	MaxSampleRate  = 384000
)

// ReadStatus is the outcome of pulling a sample from a reader (MSE track
// buffer readers, progressive demux readers).
type ReadStatus int

const (
	ReadOK    ReadStatus = iota
	ReadWait             // nothing available at the reader position yet
	ReadEOF              // end of stream
	ReadError            // unrecoverable stream error
)
