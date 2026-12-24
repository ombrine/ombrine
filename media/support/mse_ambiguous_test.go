package support

import "testing"

// TestMSEAmbiguousCodecs: MediaSource.isTypeSupported refuses the codec
// strings Chromium (156) refuses although canPlayType accepts them: the
// ambiguous "mp4a.40" ("maybe") and the "vp8.0"/"vp9.0" forms; "vp8"
// and "vp9" stay accepted.
func TestMSEAmbiguousCodecs(t *testing.T) {
	for _, c := range []struct {
		typ, can string
		mse      bool
	}{
		{`video/webm; codecs="vp8"`, "probably", true},
		{`video/webm; codecs="vp8.0"`, "probably", false},
		{`video/webm; codecs="vp9"`, "probably", true},
		{`video/webm; codecs="vp9.0"`, "probably", false},
		{`video/webm; codecs="vp8.0, opus"`, "probably", false},
		{`audio/mp4; codecs="mp4a.40"`, "maybe", false},
		{`audio/mp4; codecs="mp4a.40.2"`, "probably", true},
	} {
		if got := CanPlayType(c.typ); got != c.can {
			t.Errorf("CanPlayType(%s) = %q, want %q", c.typ, got, c.can)
		}
		if got := IsTypeSupported(c.typ); got != c.mse {
			t.Errorf("IsTypeSupported(%s) = %v, want %v", c.typ, got, c.mse)
		}
	}
	// "avc1" without profile and level: refused even where an H.264
	// decoder is registered (canPlayType "maybe" there)
	if IsTypeSupported(`video/mp4; codecs="avc1"`) {
		t.Error(`IsTypeSupported(video/mp4; codecs="avc1") = true`)
	}
}
