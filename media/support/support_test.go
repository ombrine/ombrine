package support

import (
	"testing"

	_ "browser/media/all" // real containers and decoders (TestMatroska)
)

func TestParseType(t *testing.T) {
	ess, codecs, has, ok := ParseType(`Video/WebM; codecs="vp09.00.10.08, opus"`)
	if !ok || !has || ess != "video/webm" || len(codecs) != 2 || codecs[0] != "vp09.00.10.08" || codecs[1] != "opus" {
		t.Fatalf("%q %q %v %v", ess, codecs, has, ok)
	}
	if _, _, _, ok := ParseType("not a type"); ok {
		t.Error("garbage parsed")
	}
}

func TestCanPlayType(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "",
		"video/x-unknown":        "",
		"text/html":              "",
		"video/webm; codecs=foo": "",
	} {
		if got := CanPlayType(in); got != want {
			t.Errorf("CanPlayType(%q) = %q, want %q", in, got, want)
		}
	}
}

func FuzzParseType(f *testing.F) {
	f.Add(`video/webm; codecs="vp9, opus"`)
	f.Add(`audio/mp4;codecs=mp4a.40.2;foo="bar\"baz"`)
	f.Fuzz(func(t *testing.T, s string) {
		ParseType(s)
		CanPlayType(s)
		IsTypeSupported(s)
	})
}

func TestMatroska(t *testing.T) {
	for _, c := range []struct {
		typ, can string
		mse      bool
	}{
		{`audio/x-matroska; codecs="opus"`, "probably", false},
		{`audio/x-matroska; codecs="mp4a.40.2"`, "probably", false},
		{`audio/x-matroska; codecs="vp8"`, "", false},
		{`video/x-matroska`, "maybe", false},
		{`video/x-matroska; codecs="vp9"`, "", false},
		{`video/x-matroska; codecs="vp8"`, "probably", false},
		{`video/x-matroska; codecs="vp09.00.10.08"`, "probably", false},
		{`video/x-matroska; codecs="flac"`, "probably", false},
		{`video/x-matroska; codecs="hev1.1.6.L93.B0"`, "", false},
		{`video/webm; codecs="vp8"`, "probably", true},
		{`audio/mpeg`, "probably", true},
		{`audio/mpeg; codecs="mp3"`, "probably", false},
	} {
		if got := CanPlayType(c.typ); got != c.can {
			t.Errorf("CanPlayType(%s) = %q, want %q", c.typ, got, c.can)
		}
		if got := IsTypeSupported(c.typ); got != c.mse {
			t.Errorf("IsTypeSupported(%s) = %v", c.typ, got)
		}
	}
}

func TestSmooth(t *testing.T) {
	for _, c := range []struct {
		codec    string
		w, h, fr float64
		want     bool
	}{
		{"vp9", 1920, 1080, 60, true},
		{"vp9", 2560, 1440, 30, true},
		{"vp9", 2560, 1440, 60, false},
		{"vp9", 3840, 2160, 30, false},
		{"av1", 1920, 1080, 30, true},
		{"av1", 1080, 1920, 30, true},
		{"av1", 1280, 720, 60, true},
		{"av1", 1920, 1080, 60, false},
		{"av1", 2560, 1440, 24, false},
		{"h264", 3840, 2160, 60, true},
		{"av1", 0, 0, 0, true},
	} {
		if got := Smooth(c.codec, c.w, c.h, c.fr); got != c.want && cpuShare() == 1 && !HardwareDecodes(c.codec) {
			t.Errorf("Smooth(%s %vx%v@%v) = %v", c.codec, c.w, c.h, c.fr, got)
		}
		if c.w > 0 && c.codec != "h264" {
			if got := smoothSW(c.codec, c.w, c.h, c.fr, 1); got != c.want {
				t.Errorf("smoothSW(%s %vx%v@%v) = %v", c.codec, c.w, c.h, c.fr, got)
			}
		}
	}
	// a 4-thread machine: VP9 720p30 but not 1080p30, AV1 480p30
	for _, c := range []struct {
		codec    string
		w, h, fr float64
		want     bool
	}{
		{"vp9", 1280, 720, 30, true},
		{"vp9", 1920, 1080, 30, false},
		{"vp9", 1280, 720, 60, false},
		{"av1", 854, 480, 30, true},
		{"av1", 1280, 720, 30, false},
	} {
		if got := smoothSW(c.codec, c.w, c.h, c.fr, 0.25); got != c.want {
			t.Errorf("smoothSW(%s %vx%v@%v, 4 threads) = %v", c.codec, c.w, c.h, c.fr, got)
		}
	}
}

// TestHEAAC: HE-AAC (mp4a.40.5) and HE-AAC v2 (mp4a.40.29) are reported
// playable. The AAC decoder plays their AAC-LC core (no SBR/PS tool for
// now: reduced bandwidth, PS streams mono or duplicated), as decoders
// without SBR do; see media/codec/audio/aac/TODO.md.
func TestHEAAC(t *testing.T) {
	for _, c := range []string{"mp4a.40.5", "mp4a.40.05", "mp4a.40.29"} {
		typ := `audio/mp4; codecs="` + c + `"`
		if got := CanPlayType(typ); got != "probably" {
			t.Errorf("CanPlayType(%s) = %q", typ, got)
		}
		if !IsTypeSupported(typ) {
			t.Errorf("IsTypeSupported(%s) = false", typ)
		}
	}
}
