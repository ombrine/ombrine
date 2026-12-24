// Package support answers "can this type play?" questions the way
// Chromium does: HTMLMediaElement.canPlayType, MediaSource.isTypeSupported
// and MediaCapabilities.decodingInfo. Answers are honest: a codec counts
// only when a decoder for it is registered (media/codec/video,
// media/codec/audio) and the container has a parser registered (package
// media), so pages (YouTube's format selection) never pick a stream we
// cannot decode.
package support

import (
	"strings"
	"sync"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/video"
)

// ParseType splits a MIME type with parameters into its lowercase essence
// and the entries of its codecs parameter (RFC 6381). ok is false when
// the type is syntactically invalid.
func ParseType(s string) (essence string, codecs []string, hasCodecs, ok bool) {
	s = strings.TrimSpace(s)
	if len(s) > 4096 {
		return "", nil, false, false
	}
	parts := splitParams(s)
	if len(parts) == 0 {
		return "", nil, false, false
	}
	essence = strings.ToLower(strings.TrimSpace(parts[0]))
	slash := strings.IndexByte(essence, '/')
	if slash <= 0 || slash == len(essence)-1 || strings.ContainsAny(essence, " \t\"") {
		return "", nil, false, false
	}
	for _, p := range parts[1:] {
		k, v, found := strings.Cut(p, "=")
		if !found {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		if k != "codecs" {
			continue
		}
		if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			v = v[1 : len(v)-1]
		} else if strings.ContainsRune(v, '"') {
			return "", nil, false, false
		}
		hasCodecs = true
		for _, c := range strings.Split(v, ",") {
			// an empty entry ("vp9,") stays: it names no codec, so the
			// type is not playable (Chromium)
			if c = strings.TrimSpace(c); c != "" || strings.TrimSpace(v) != "" {
				codecs = append(codecs, c)
			}
			if len(codecs) > 16 {
				return "", nil, false, false
			}
		}
	}
	return essence, codecs, hasCodecs, true
}

// splitParams splits on ';' outside double quotes.
func splitParams(s string) []string {
	var out []string
	q := false
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			q = !q
		case ';':
			if !q {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

// container describes what codecs a container MIME type may carry.
type container struct {
	format string   // registered media.ContainerFormat name
	video  bool     // may carry video
	codecs []string // canonical codecs allowed
	// implied: the codec the type implies without a codecs parameter
	// ("probably" without codecs, as Chromium for audio/mpeg, audio/flac)
	implied string
	mse     bool // a MediaSource byte stream format
	// noCodecs: the implied codec is the only one and a codecs
	// parameter is not accepted (Chromium's audio/flac, audio/aac)
	noCodecs bool
	// mkv: Matroska (progressive only); the legacy "vp9" name is
	// rejected as in MP4 (Chromium accepts it in WebM only)
	mkv bool
	// mseNoCodecs: the MSE byte stream format takes no codecs parameter
	// (Chromium: isTypeSupported('audio/mpeg; codecs="mp3"') is false)
	mseNoCodecs bool
}

var containers = map[string]container{
	"video/webm": {format: "webm", video: true, codecs: []string{media.CodecVP8, media.CodecVP9, media.CodecAV1, media.CodecOpus, media.CodecVorbis}, mse: true},
	"audio/webm": {format: "webm", codecs: []string{media.CodecOpus, media.CodecVorbis}, mse: true},
	"video/mp4": {format: "mp4", video: true, codecs: []string{media.CodecH264, media.CodecHEVC, media.CodecVP9, media.CodecAV1,
		media.CodecAAC, media.CodecMP3, media.CodecOpus, media.CodecFLAC}, mse: true},
	"audio/mp4":       {format: "mp4", codecs: []string{media.CodecAAC, media.CodecMP3, media.CodecOpus, media.CodecFLAC}, mse: true},
	"audio/x-m4a":     {format: "mp4", codecs: []string{media.CodecAAC, media.CodecMP3, media.CodecOpus, media.CodecFLAC}},
	"video/ogg":       {format: "ogg", video: true, codecs: []string{media.CodecOpus, media.CodecVorbis, media.CodecFLAC}},
	"audio/ogg":       {format: "ogg", codecs: []string{media.CodecOpus, media.CodecVorbis, media.CodecFLAC}},
	"application/ogg": {format: "ogg", codecs: []string{media.CodecOpus, media.CodecVorbis, media.CodecFLAC}},
	"audio/mpeg":      {format: "mp3", codecs: []string{media.CodecMP3}, implied: media.CodecMP3, mse: true, mseNoCodecs: true},
	"audio/mp3":       {format: "mp3", codecs: []string{media.CodecMP3}, implied: media.CodecMP3},
	"audio/x-mp3":     {format: "mp3", codecs: []string{media.CodecMP3}, implied: media.CodecMP3},
	"audio/aac":       {format: "adts", codecs: []string{media.CodecAAC}, implied: media.CodecAAC, mse: true, noCodecs: true},
	"audio/flac":      {format: "flac", codecs: []string{media.CodecFLAC}, implied: media.CodecFLAC, noCodecs: true},
	"audio/wav":       {format: "wav", codecs: []string{media.CodecPCM}},
	"audio/x-wav":     {format: "wav", codecs: []string{media.CodecPCM}},
	// (no audio/wave: Chromium answers "")
	// Matroska: progressive only (isTypeSupported false), "maybe"
	// without codecs; Chromium 156 accepts these codecs (not HEVC)
	"video/x-matroska": {format: "webm", video: true, mkv: true, codecs: []string{media.CodecVP8, media.CodecVP9, media.CodecAV1, media.CodecH264,
		media.CodecOpus, media.CodecVorbis, media.CodecAAC, media.CodecMP3, media.CodecFLAC, media.CodecPCM}},
	"audio/x-matroska": {format: "webm", mkv: true, codecs: []string{media.CodecOpus, media.CodecVorbis, media.CodecAAC, media.CodecMP3, media.CodecFLAC, media.CodecPCM}},
}

var (
	testMu     sync.RWMutex
	testCodecs = map[string]bool{}
)

// RegisterTestContainer adds a container MIME type for tests (the fake
// container of media/internal/fakemedia); its codecs are canonical names.
func RegisterTestContainer(mime, format string, video bool, codecs []string) {
	testMu.Lock()
	defer testMu.Unlock()
	containers[mime] = container{format: format, video: video, codecs: codecs, mse: true}
	for _, c := range codecs {
		testCodecs[c] = true
	}
}

// CanonicalCodec maps one codecs-parameter entry to a canonical codec
// name (media.Codec*). ok is false for unknown or malformed entries.
func CanonicalCodec(s string) (string, bool) {
	switch l := strings.ToLower(s); l {
	case "vp8", "vp8.0", "vp9", "vp9.0", "opus", "vorbis", "flac", "mp3", "theora":
		if s != l {
			return "", false // simple codec names are case-sensitive (Chromium)
		}
	}
	if cs, ok := video.ParseCodecString(s); ok {
		return cs.Codec, true
	}
	testMu.RLock()
	t := testCodecs[s]
	testMu.RUnlock()
	if t {
		return s, true
	}
	l := strings.ToLower(strings.TrimSpace(s))
	switch l {
	case "opus":
		return media.CodecOpus, true
	case "vorbis":
		return media.CodecVorbis, true
	case "flac":
		return media.CodecFLAC, true
	case "mp3", "mp4a.69", "mp4a.6b", "mp4a.40.34":
		return media.CodecMP3, true
	case "1": // WAVE format tag: PCM
		return media.CodecPCM, true
	case "mp4a.40.2", "mp4a.40.02", "mp4a.40.5", "mp4a.40.05", "mp4a.40.29", "mp4a.40", "mp4a.67", "mp4a.40.1":
		// HE-AAC (40.5) and HE-AAC v2 (40.29) play as their AAC-LC core
		// until the decoder has an SBR/PS tool (reduced bandwidth), as in
		// decoders without SBR.
		return media.CodecAAC, true
	}
	return "", false
}

// codecPlayable reports whether a decoder handles the entry (profile and
// bit depth checks for video). noPlatform: the site may not use hardware
// or OS video codecs (scope.go).
func codecPlayable(entry, canon string, noPlatform bool) bool {
	if noPlatform {
		if ok, isVideo := playableNoPlatform(entry, canon); isVideo {
			return ok
		}
	}
	switch canon {
	case media.CodecVP8, media.CodecVP9, media.CodecAV1, media.CodecH264, media.CodecHEVC:
		return video.SupportsCodecString(entry)
	case media.CodecAAC:
		if !audio.Supported(media.CodecAAC) {
			return false
		}
		// AAC Main (40.1) is not decoded (Chromium answers "" too)
		return !strings.EqualFold(strings.TrimSpace(entry), "mp4a.40.1")
	}
	return audio.Supported(canon) || video.Supported(canon)
}

// containerAvailable reports whether the container's parser is
// registered; progressive playback needs Open, MSE a segment parser.
func containerAvailable(c container, mse bool) bool {
	for _, f := range media.Containers() {
		if f.Name != c.format {
			continue
		}
		if mse {
			return f.NewSegmentParser != nil
		}
		return f.Open != nil
	}
	return false
}

// CanPlayType implements HTMLMediaElement.canPlayType: "", "maybe" or
// "probably".
func CanPlayType(t string) string { return canPlayType(t, false) }

func canPlayType(t string, noPlatform bool) string {
	essence, codecs, hasCodecs, ok := ParseType(t)
	if !ok {
		return ""
	}
	c, known := lookup(essence)
	if !known || !containerAvailable(c, false) {
		return ""
	}
	if !hasCodecs || len(codecs) == 0 {
		if hasCodecs {
			return "" // codecs="" names nothing playable
		}
		if c.implied != "" {
			if audio.Supported(c.implied) {
				return "probably"
			}
			return ""
		}
		// the container could hold a codec we lack: "maybe" when we can
		// decode at least one of its codecs
		for _, k := range c.codecs {
			if (k == media.CodecVP8 || k == media.CodecVP9 || k == media.CodecAV1 || k == media.CodecH264 || k == media.CodecHEVC) && videoCodecIn(k, noPlatform) || audio.Supported(k) {
				return "maybe"
			}
		}
		return ""
	}
	if c.noCodecs {
		return ""
	}
	ambiguous := false
	for _, e := range codecs {
		canon, ok := CanonicalCodec(e)
		if !ok || !allowed(c, canon) || !codecPlayable(e, canon, noPlatform) || legacyInMP4(c, e) {
			return ""
		}
		if isAmbiguous(e) {
			ambiguous = true
		}
	}
	if ambiguous {
		return "maybe"
	}
	return "probably"
}

// isAmbiguous reports codec entries Chromium answers "maybe" for: names
// without the profile/level details ("avc1", "mp4a.40", "vp9" in mp4).
func isAmbiguous(e string) bool {
	switch strings.ToLower(e) {
	case "avc1", "avc3", "mp4a.40", "hev1", "hvc1":
		return true
	}
	return false
}

func allowed(c container, canon string) bool {
	for _, k := range c.codecs {
		if k == canon {
			return true
		}
	}
	return false
}

// IsTypeSupported implements MediaSource.isTypeSupported (and
// ManagedMediaSource's): true when the byte stream format has a segment
// parser and every listed codec is decodable and allowed in it.
func IsTypeSupported(t string) bool { return isTypeSupported(t, false) }

func isTypeSupported(t string, noPlatform bool) bool {
	essence, codecs, hasCodecs, ok := ParseType(t)
	if !ok {
		return false
	}
	c, known := lookup(essence)
	if !known || !c.mse || !containerAvailable(c, true) {
		return false
	}
	if hasCodecs && len(codecs) == 0 {
		return false
	}
	if len(codecs) == 0 && c.implied == "" {
		return false // Chromium: webm/mp4 byte streams need their codecs named
	}
	if len(codecs) > 0 && (c.noCodecs || c.mseNoCodecs) {
		return false
	}
	for _, e := range codecs {
		canon, ok := CanonicalCodec(e)
		if !ok || !allowed(c, canon) || !codecPlayable(e, canon, noPlatform) {
			return false
		}
		if legacyInMP4(c, e) {
			return false
		}
		// Chromium's MSE refuses the ambiguous strings canPlayType
		// answers "maybe" for ("avc1", "mp4a.40") and the "vp8.0" and
		// "vp9.0" forms ("vp8" and "vp9" are accepted)
		if isAmbiguous(e) || strings.EqualFold(e, "vp8.0") || strings.EqualFold(e, "vp9.0") {
			return false
		}
		// MP3 in MP4 plays but is not an MSE byte stream codec (Chromium)
		if c.format == "mp4" && canon == media.CodecMP3 {
			return false
		}
	}
	return true
}

// legacyInMP4: the legacy "vp9"/"vp8" names are not accepted in MP4,
// nor "vp9" in Matroska (Chromium).
func legacyInMP4(c container, e string) bool {
	vp9 := strings.EqualFold(e, "vp9") || strings.EqualFold(e, "vp9.0")
	return c.format == "mp4" && (vp9 || strings.EqualFold(e, "vp8") || strings.EqualFold(e, "vp8.0")) || c.mkv && vp9
}

// TrackPlayable reports whether a decoder exists for a parsed track.
func TrackPlayable(t *media.Track) bool {
	switch t.Kind {
	case media.KindVideo:
		if t.CodecString != "" && video.Supported(t.Codec) {
			if cs, ok := video.ParseCodecString(t.CodecString); ok && cs.Codec == t.Codec {
				return video.SupportsCodecString(t.CodecString)
			}
		}
		return video.Supported(t.Codec)
	case media.KindAudio:
		return audio.Supported(t.Codec)
	}
	return false
}

// MSEContainer returns the registered container format of an MSE type.
func MSEContainer(t string) (*media.ContainerFormat, string, []string) {
	essence, codecs, _, ok := ParseType(t)
	if !ok {
		return nil, "", nil
	}
	c, known := lookup(essence)
	if !known {
		return nil, "", nil
	}
	for _, f := range media.Containers() {
		if f.Name == c.format {
			return f, essence, codecs
		}
	}
	return nil, essence, codecs
}

// ContainerFor returns the registered container format for a progressive
// resource's MIME type (essence), or nil.
func ContainerFor(essence string) *media.ContainerFormat {
	c, known := lookup(strings.ToLower(essence))
	if !known {
		return nil
	}
	for _, f := range media.Containers() {
		if f.Name == c.format {
			return f
		}
	}
	return nil
}

func lookup(essence string) (container, bool) {
	testMu.RLock()
	defer testMu.RUnlock()
	c, ok := containers[essence]
	return c, ok
}

// Smooth answers MediaCapabilities.decodingInfo's smooth for software
// video decoding of codec (canonical name) at width x height and fps.
// Measured on a 16-thread Zen 3 with 8 decoder threads: VP9 1080p30
// decodes at ~165 fps (8-bit) / ~123 fps (10-bit), AV1 1080p at ~71 fps
// and 720p at ~107 fps. VP9 is smooth up to 1080p60 and 1440p30; AV1 up
// to 1080p30 (720p60 too), so pages pick VP9 for 1080p60 and nothing
// above 1080p in AV1. Codecs without an entry (VP8, hardware H.264/HEVC)
// are reported smooth. Machines with fewer than 16 hardware threads get
// proportionally lower rates (cpuShare); a hardware decoder is smooth.
func Smooth(codec string, width, height, fps float64) bool {
	if !(fps > 0) {
		fps = 30
	}
	if !(width > 0) || !(height > 0) {
		return true // no size given
	}
	if HardwareDecodes(codec) {
		return true
	}
	return smoothSW(codec, width, height, fps, cpuShare())
}

// smoothSW is Smooth for the Go decoders on a machine with share times
// the measured machine's threads.
func smoothSW(codec string, width, height, fps, share float64) bool {
	long, short := max(width, height), min(width, height)
	rate := width * height * fps
	switch codec {
	case media.CodecVP9:
		return long <= 2560 && short <= 1440 && rate <= 1920*1080*60*share
	case media.CodecAV1:
		return long <= 1920 && short <= 1080 && rate <= 1920*1080*30*share
	case media.CodecVP8:
		return rate <= 1920*1080*60*share
	}
	return true
}
