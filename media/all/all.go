// Package all registers every media container and codec (blank imports),
// and the pure-Go VP8 encoder (WebRTC senders find it with
// video.NewEncoder / video.EncoderCodecs).
// The playback pipeline's users (webapi) import it once.
package all

import (
	// containers
	_ "browser/media/container/adts"
	_ "browser/media/container/flac"
	_ "browser/media/container/mp3"
	_ "browser/media/container/mp4"
	_ "browser/media/container/ogg"
	_ "browser/media/container/wav"
	_ "browser/media/container/webm"

	// audio codecs
	_ "browser/media/codec/audio/aac"
	_ "browser/media/codec/audio/flac"
	_ "browser/media/codec/audio/mp3"
	_ "browser/media/codec/audio/opus"
	_ "browser/media/codec/audio/pcm"
	_ "browser/media/codec/audio/vorbis"

	// video codecs
	_ "browser/media/codec/video/av1"
	_ "browser/media/codec/video/vp8"
	_ "browser/media/codec/video/vp9"

	// video encoders (pure Go; the platform encoders come with hw/all)
	_ "browser/media/codec/video/vp8enc"

	// hardware and OS video codecs: VA-API / V4L2 m2m on Linux, Media
	// Foundation on Windows, VideoToolbox on macOS (user decision
	// 2026-12-23). On Linux this makes the binary dynamically linked
	// against the system loader (purego); build with -tags novaapi for a
	// static binary without hardware video (e.g. musl distributions).
	_ "browser/media/codec/video/hw/all"
)
