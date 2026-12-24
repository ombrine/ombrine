package recorder

import (
	"errors"
	"slices"
	"strings"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/video"
	"browser/media/support"
)

// Container formats.
const (
	WebM     = "webm"
	Matroska = "matroska"
	MP4      = "mp4"
)

// Spec is a parsed MediaRecorder mimeType (MediaRecorderOptions.mimeType).
type Spec struct {
	// Essence is the type as the page wrote it (trimmed, case kept), ""
	// for the empty type; Chromium keeps it in the resolved mimeType.
	Essence   string
	Container string // WebM, Matroska or MP4 ("" for the empty type)
	AudioOnly bool   // an audio/* type
	// Video and Audio are the requested codecs (canonical media names),
	// "" when the type names none: the last video codec and the first
	// audio codec of the list count, as in Chromium.
	Video, Audio string
}

// Format is what a recording produces: the container, the codecs of the
// tracks present and the mimeType Chromium reports
// ("video/webm;codecs=vp8,opus").
type Format struct {
	Container string
	DocType   string // WebM/Matroska DocType: "webm" or "matroska"
	Video     string // "" without a video track
	Audio     string // "" without an audio track
	MimeType  string
}

// ErrNotSupported is returned by Resolve when the type cannot record the
// tracks (an audio type with a video track, a codec without encoder).
var ErrNotSupported = errors.New("recorder: type cannot record these tracks")

// essences maps the supported MIME essences to their container.
var essences = map[string]struct {
	container string
	audioOnly bool
}{
	"video/webm":       {WebM, false},
	"audio/webm":       {WebM, true},
	"video/x-matroska": {Matroska, false},
	"audio/x-matroska": {Matroska, true},
	"video/mp4":        {MP4, false},
	"audio/mp4":        {MP4, true},
}

// codecToken maps a codecs-list entry (lowercased, before its first '.')
// to a canonical codec and whether it is a video codec, per container
// family, as Chromium's MediaRecorderHandler accepts them.
func codecToken(container, tok string) (codec string, isVideo, ok bool) {
	name, _, _ := strings.Cut(strings.ToLower(tok), ".")
	if container == MP4 {
		// the MP4 muxer writes H.264 video only (Chromium also accepts
		// vp9 and av01 there)
		switch name {
		case "avc1", "avc3":
			return media.CodecH264, true, true
		case "opus":
			return media.CodecOpus, false, true
		case "mp4a":
			if strings.EqualFold(tok, "mp4a.40.2") {
				return media.CodecAAC, false, true
			}
		}
		return "", false, false
	}
	switch name {
	case "vp8":
		return media.CodecVP8, true, true
	case "vp9":
		return media.CodecVP9, true, true
	case "av1", "av01":
		return media.CodecAV1, true, true
	case "h264", "avc1":
		return media.CodecH264, true, true
	case "opus":
		return media.CodecOpus, false, true
	case "pcm":
		return media.CodecPCM, false, true
	}
	return "", false, false
}

// Parse parses a MediaRecorder mimeType. ok is false for types the
// recorder cannot produce (MediaRecorder.isTypeSupported answers false
// and the constructor throws NotSupportedError).
func Parse(mime string) (s Spec, ok bool) {
	trimmed := strings.TrimSpace(mime)
	if trimmed == "" {
		return Spec{}, true
	}
	essence, codecs, _, valid := support.ParseType(trimmed)
	if !valid {
		return Spec{}, false
	}
	e, known := essences[essence]
	if !known {
		return Spec{}, false
	}
	s.Container, s.AudioOnly = e.container, e.audioOnly
	if i := strings.IndexByte(trimmed, ';'); i >= 0 {
		s.Essence = strings.TrimSpace(trimmed[:i])
	} else {
		s.Essence = trimmed
	}
	if s.Container == MP4 && !mp4Available() {
		return Spec{}, false
	}
	for _, c := range codecs {
		codec, isVideo, known := codecToken(s.Container, c)
		if !known || (isVideo && s.AudioOnly) || !canEncode(codec) {
			return Spec{}, false
		}
		if isVideo {
			s.Video = codec
		} else if s.Audio == "" {
			s.Audio = codec
		}
	}
	return s, true
}

// IsTypeSupported answers MediaRecorder.isTypeSupported.
func IsTypeSupported(mime string) bool {
	_, ok := Parse(mime)
	return ok
}

// ParseFor is Parse for a site under the hardware video policy:
// noPlatform (hardware and OS codecs not allowed for the site) refuses
// what needs a platform encoder (H.264, hence MP4), so the answer does
// not depend on this machine's hardware.
func ParseFor(mime string, noPlatform bool) (Spec, bool) {
	s, ok := Parse(mime)
	if ok && noPlatform && (s.Container == MP4 || s.Video == media.CodecH264) {
		return Spec{}, false
	}
	return s, ok
}

// IsTypeSupportedFor is IsTypeSupported for a site (ParseFor).
func IsTypeSupportedFor(mime string, noPlatform bool) bool {
	_, ok := ParseFor(mime, noPlatform)
	return ok
}

// canEncode reports whether a codec can be recorded here.
func canEncode(codec string) bool {
	switch codec {
	case media.CodecPCM:
		return true
	case media.CodecOpus, media.CodecAAC:
		return slices.Contains(audio.EncoderCodecs(), codec)
	case media.CodecH264:
		return h264Available()
	}
	return slices.Contains(video.EncoderCodecs(), codec)
}

// h264Available reports whether an H.264 encoder (hardware or OS) is
// registered.
func h264Available() bool {
	return slices.Contains(video.EncoderCodecs(), media.CodecH264)
}

// mp4Available: MP4 recording needs an H.264 encoder (and the
// fragmented MP4 muxer).
func mp4Available() bool { return mp4MuxerAvailable && h264Available() }

// codecName is the codecs-list name of a codec in the resolved mimeType.
func codecName(c string) string {
	switch c {
	case media.CodecH264:
		return "avc1"
	case media.CodecAV1:
		return "av01"
	case media.CodecAAC:
		return "mp4a.40.2"
	}
	return c
}

// Resolve picks the codecs for a recording of the given track kinds
// (MediaRecorder.start): requested codecs first, else VP8 (WebM,
// Matroska) or H.264 (MP4) video and Opus audio. A recording with H.264
// in WebM becomes Matroska ("video/x-matroska"), and PCM audio is
// written with the "matroska" DocType, as Chromium does.
func (s Spec) Resolve(hasVideo, hasAudio bool) (Format, error) {
	if !hasVideo && !hasAudio {
		return Format{}, ErrNotSupported
	}
	if hasVideo && s.AudioOnly {
		return Format{}, ErrNotSupported
	}
	f := Format{Container: s.Container}
	essence := s.Essence
	if f.Container == "" {
		f.Container = WebM
		essence = "audio/webm"
		if hasVideo {
			essence = "video/webm"
		}
	}
	if hasVideo {
		f.Video = s.Video
		if f.Video == "" {
			f.Video = media.CodecVP8
			if f.Container == MP4 {
				f.Video = media.CodecH264
			}
		}
		if !canEncode(f.Video) {
			return Format{}, ErrNotSupported
		}
	}
	if hasAudio {
		f.Audio = s.Audio
		if f.Audio == "" {
			f.Audio = media.CodecOpus
		}
		if !canEncode(f.Audio) {
			return Format{}, ErrNotSupported
		}
	}
	if f.Video == media.CodecH264 && f.Container == WebM {
		f.Container, essence = Matroska, "video/x-matroska"
	}
	switch {
	case f.Container == MP4:
		if !mp4Available() {
			return Format{}, ErrNotSupported
		}
	case f.Container == Matroska || f.Audio == media.CodecPCM:
		f.DocType = "matroska"
	default:
		f.DocType = "webm"
	}
	var names []string
	if f.Video != "" {
		names = append(names, codecName(f.Video))
	}
	if f.Audio != "" {
		names = append(names, codecName(f.Audio))
	}
	f.MimeType = essence + ";codecs=" + strings.Join(names, ",")
	return f, nil
}
