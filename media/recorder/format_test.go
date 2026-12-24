package recorder

import (
	"testing"

	"browser/media"
)

// chromium holds Chromium 156's MediaRecorder.isTypeSupported answers
// (Linux). needs lists the encoders a "true" answer needs here; a type
// whose codecs we cannot encode must answer false.
var chromium = []struct {
	mime  string
	want  bool
	needs []string
}{
	{"", true, nil},
	{"video/webm", true, nil},
	{"audio/webm", true, nil},
	{"video/webm;codecs=vp8", true, nil},
	{"video/webm;codecs=vp9", true, []string{media.CodecVP9}},
	{"video/webm;codecs=vp8,opus", true, nil},
	{"video/webm;codecs=vp8.0", true, nil},
	{"video/webm;codecs=vp9.0", true, []string{media.CodecVP9}},
	{`video/webm;codecs="vp8,opus"`, true, nil},
	{"video/webm; codecs=vp8, opus", true, nil},
	{"video/webm;codecs=VP8", true, nil},
	{"video/webm;codecs=h264", true, []string{media.CodecH264}},
	{"video/webm;codecs=avc1", true, []string{media.CodecH264}},
	{"video/webm;codecs=av1", true, []string{media.CodecAV1}},
	{"video/webm;codecs=av01", true, []string{media.CodecAV1}},
	{"video/webm;codecs=opus", true, nil},
	{"video/webm;codecs=pcm", true, nil},
	{"video/webm;codecs=vorbis", false, nil},
	{"audio/webm;codecs=opus", true, nil},
	{"audio/webm;codecs=pcm", true, nil},
	{"audio/webm;codecs=vorbis", false, nil},
	{"audio/webm;codecs=vp8", false, nil},
	{"video/x-matroska", true, nil},
	{"video/x-matroska;codecs=avc1", true, []string{media.CodecH264}},
	{"video/x-matroska;codecs=h264", true, []string{media.CodecH264}},
	{"video/x-matroska;codecs=vp8", true, nil},
	{"video/x-matroska;codecs=hevc", false, nil},
	{"video/x-matroska;codecs=pcm", true, nil},
	{"audio/x-matroska", true, nil},
	{"video/mp4", true, []string{"mp4"}},
	{"audio/mp4", true, []string{"mp4"}},
	{"video/mp4;codecs=avc1", true, []string{"mp4"}},
	{"video/mp4;codecs=avc1.42E01E", true, []string{"mp4"}},
	{"video/mp4;codecs=avc1.42E01E,mp4a.40.2", false, nil},
	{"video/mp4;codecs=avc1,opus", true, []string{"mp4"}},
	{"video/mp4;codecs=vp9", true, []string{"mp4-vp9"}},
	{"video/mp4;codecs=av01", true, []string{"mp4-av1"}},
	{"video/mp4;codecs=hvc1", false, nil},
	{"video/mp4;codecs=mp4a.40.2", false, nil},
	{"video/mp4;codecs=opus", true, []string{"mp4"}},
	{"audio/mp4;codecs=opus", true, []string{"mp4"}},
	{"audio/mp4;codecs=mp4a.40.2", false, nil},
	{"audio/mp4;codecs=aac", false, nil},
	{"video/mp4;codecs=h264", false, nil},
	{"audio/ogg", false, nil},
	{"audio/ogg;codecs=opus", false, nil},
	{"video/ogg", false, nil},
	{"audio/wav", false, nil},
	{"audio/mpeg", false, nil},
	{"text/html", false, nil},
	{"video/WEBM", true, nil},
	{"VIDEO/WEBM;CODECS=VP8", true, nil},
	{"video/webm;codecs=", true, nil},
	{"video/webm;codecs=,", false, nil},
	{"video/webm;codecs=vp8,", false, nil},
	{"video/webm;foo=bar", true, nil},
	{"video", false, nil},
	{"video/", false, nil},
	{"video/webm;codecs=vp8,vp9", true, []string{media.CodecVP9}},
	{"video/webm;codecs=opus,opus", true, nil},
	{"audio/webm;codecs=opus,pcm", true, nil},
	{"video/webm;codecs=vp09.00.10.08", false, nil},
	{"video/webm;codecs=avc1.42E01E", true, []string{media.CodecH264}},
	{"video/webm;codecs=h264,opus", true, []string{media.CodecH264}},
	{"video/mp4;codecs=avc3", true, []string{"mp4"}},
	{"video/mp4;codecs=avc1.640028", true, []string{"mp4"}},
	{`audio/webm;codecs="opus"`, true, nil},
	{"video/webm ;codecs=vp8", true, nil},
	{" video/webm", true, nil},
	{"video/webm;codecs=vp8;codecs=vp9", true, []string{media.CodecVP9}},
	{"audio/aac", false, nil},
	{"audio/mp4a-latm", false, nil},
}

func available(need string) bool {
	switch need {
	case "mp4":
		return mp4Available()
	case "mp4-vp9", "mp4-av1":
		return false // the MP4 muxer writes H.264 only
	}
	return canEncode(need)
}

func TestIsTypeSupportedMatchesChromium(t *testing.T) {
	for _, c := range chromium {
		want := c.want
		for _, n := range c.needs {
			if !available(n) {
				want = false
			}
		}
		if got := IsTypeSupported(c.mime); got != want {
			t.Errorf("IsTypeSupported(%q) = %v, want %v (Chromium: %v)", c.mime, got, want, c.want)
		}
	}
}

// Chromium's resolved mimeType at the start event.
func TestResolveMatchesChromium(t *testing.T) {
	for _, c := range []struct {
		mime  string
		v, a  bool
		want  string // "" = NotSupportedError at start
		needs string
	}{
		{"", true, true, "video/webm;codecs=vp8,opus", ""},
		{"", false, true, "audio/webm;codecs=opus", ""},
		{"", true, false, "video/webm;codecs=vp8", ""},
		{"video/webm", false, true, "video/webm;codecs=opus", ""},
		{"video/webm;codecs=vp8", true, true, "video/webm;codecs=vp8,opus", ""},
		{"video/webm;codecs=opus", true, true, "video/webm;codecs=vp8,opus", ""},
		{"audio/webm", true, true, "", ""},
		{"audio/webm;codecs=opus", true, true, "", ""},
		{"audio/webm", true, false, "", ""},
		{"VIDEO/WEBM;CODECS=VP8", true, true, "VIDEO/WEBM;codecs=vp8,opus", ""},
		{`video/webm;codecs="vp8, opus"`, true, true, "video/webm;codecs=vp8,opus", ""},
		{"video/webm;codecs=vp8.0,opus", true, true, "video/webm;codecs=vp8,opus", ""},
		{"video/webm;foo=bar", true, true, "video/webm;codecs=vp8,opus", ""},
		{" video/webm", true, true, "video/webm;codecs=vp8,opus", ""},
		{"audio/webm;codecs=opus,pcm", false, true, "audio/webm;codecs=opus", ""},
		{"video/webm;codecs=vp8,vp9", true, true, "video/webm;codecs=vp9,opus", media.CodecVP9},
		{"video/webm;codecs=vp8,opus", true, false, "video/webm;codecs=vp8", ""},
		{"video/x-matroska", true, true, "video/x-matroska;codecs=vp8,opus", ""},
		{"video/x-matroska;codecs=avc1", true, false, "video/x-matroska;codecs=avc1", media.CodecH264},
		{"video/webm;codecs=h264", true, false, "video/x-matroska;codecs=avc1", media.CodecH264},
		{"audio/webm;codecs=pcm", false, true, "audio/webm;codecs=pcm", ""},
		{"audio/mp4", false, true, "audio/mp4;codecs=opus", "mp4"},
		{"video/mp4;codecs=avc1", true, false, "video/mp4;codecs=avc1", "mp4"},
	} {
		if c.needs != "" && !available(c.needs) {
			continue
		}
		s, ok := Parse(c.mime)
		if !ok {
			t.Errorf("Parse(%q) failed", c.mime)
			continue
		}
		f, err := s.Resolve(c.v, c.a)
		got := f.MimeType
		if err != nil {
			got = ""
		}
		if got != c.want {
			t.Errorf("Resolve(%q, video %v, audio %v) = %q, want %q", c.mime, c.v, c.a, got, c.want)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, c := range chromium {
		f.Add(c.mime)
	}
	f.Fuzz(func(t *testing.T, mime string) {
		s, ok := Parse(mime)
		if !ok {
			return
		}
		for _, v := range []bool{false, true} {
			for _, a := range []bool{false, true} {
				fm, err := s.Resolve(v, a)
				if err != nil {
					continue
				}
				if fm.MimeType == "" || (v && fm.Video == "") || (a && fm.Audio == "") || (fm.DocType == "" && fm.Container != MP4) {
					t.Fatalf("Resolve(%q, %v, %v) = %+v", mime, v, a, fm)
				}
			}
		}
	})
}
