// Package all registers every media container and codec (blank imports).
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
)
