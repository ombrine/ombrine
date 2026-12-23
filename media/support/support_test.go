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
		if got := Smooth(c.codec, c.w, c.h, c.fr); got != c.want {
			t.Errorf("Smooth(%s %vx%v@%v) = %v", c.codec, c.w, c.h, c.fr, got)
		}
	}
}
