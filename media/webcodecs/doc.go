// Package webcodecs is the Go side of the WebCodecs API (VideoDecoder,
// VideoEncoder, AudioDecoder, AudioEncoder, VideoFrame, AudioData,
// ImageDecoder); the JS bindings live in webapi/webcodecs*.go.
//
// It reuses the media codec registries: video.Decoder / video.Encoder
// (pure-Go VP8, VP9, AV1 decoders and the VP8 encoder; H.264, HEVC and
// hardware VP9/AV1 through media/codec/video/hw: VA-API, V4L2,
// Media Foundation, VideoToolbox) and audio.Decoder / audio.Encoder
// (Opus, AAC, MP3, FLAC, Vorbis, PCM, G.711 decoders; the Opus encoder).
// A VideoFrame's pixels are a Frame, which wraps the decoders' own
// video.Frame for YUV formats (no copy of decoder output).
//
// Contract summary:
//
//   - Codec strings are parsed as Chromium's WebCodecs does
//     (ParseVideoCodec, ParseAudioCodec: case-sensitive, no ambiguous
//     forms) and support answers come from what the registries can
//     actually do (VideoDecoderSupported, VideoEncoderSupported,
//     AudioDecoderSupported, AudioEncoderSupported).
//   - The codec wrappers (VideoDecoder, VideoEncoder, AudioDecoder,
//     AudioEncoder) are used from one goroutine at a time: the codec's
//     Worker, whose goroutine exists only while jobs are queued. They
//     never panic on hostile chunks (decoders recover at their boundary,
//     the wrappers recover again) and every allocation is bounded by the
//     media limits (media.MaxSampleSize per chunk, media.MaxVideo* per
//     frame).
//   - Frame and Audio resources are immutable once built and shared by
//     clones; Frame is reference counted (Ref/Unref) so decoder buffers
//     and memory charges are released when the last VideoFrame using
//     them is closed or collected.
//   - Layout computations follow the specification's "Compute Layout and
//     Allocation Size", "Parse Visible Rect" and "Verify Rect Offset
//     Alignment" algorithms; errors that the bindings must throw as
//     TypeError or RangeError wrap ErrType or ErrRange.
package webcodecs
