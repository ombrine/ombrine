package support

import (
	"testing"

	"browser/media"
)

// TestPreferHardwareCodecs: with an OS/hardware H.264 decoder, the
// isTypeSupported probe stops offering the software-only VP9/AV1
// (YouTube then streams avc1), while addSourceBuffer still accepts them
// and progressive playback and the other codecs are unaffected.
func TestPreferHardwareCodecs(t *testing.T) {
	if hwDecodes(media.CodecVP9) || hwDecodes(media.CodecAV1) {
		t.Skip("VP9/AV1 have a hardware decoder here: never hidden")
	}
	old, oldPref := h264Available, preferHW.Load()
	t.Cleanup(func() { h264Available = old; preferHW.Store(oldPref) })
	const vp9, av1 = `video/webm; codecs="vp09.00.51.08"`, `video/mp4; codecs="av01.0.08M.08"`
	const opus, vp8 = `audio/webm; codecs="opus"`, `video/webm; codecs="vp8"`

	h264Available = func() bool { return false }
	SetPreferHardwareCodecs(true)
	for _, typ := range []string{vp9, av1, opus, vp8} {
		if !IsTypeAdvertised(typ) {
			t.Errorf("no H.264 decoder: IsTypeAdvertised(%s) = false", typ)
		}
	}

	h264Available = func() bool { return true }
	for _, typ := range []string{vp9, av1} {
		if IsTypeAdvertised(typ) {
			t.Errorf("hardware H.264: IsTypeAdvertised(%s) = true", typ)
		}
		if !IsTypeSupported(typ) {
			t.Errorf("hardware H.264: IsTypeSupported(%s) = false (addSourceBuffer must accept it)", typ)
		}
		if CanPlayType(typ) != "probably" {
			t.Errorf("hardware H.264: CanPlayType(%s) = %q", typ, CanPlayType(typ))
		}
	}
	for _, typ := range []string{opus, vp8} {
		if !IsTypeAdvertised(typ) {
			t.Errorf("hardware H.264: IsTypeAdvertised(%s) = false", typ)
		}
	}

	SetPreferHardwareCodecs(false)
	if !IsTypeAdvertised(vp9) || !IsTypeAdvertised(av1) {
		t.Error("preference off: VP9/AV1 hidden")
	}
}
