package mstream

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"testing"
)

type chromiumCase struct {
	C          any            `json:"c"`
	OK         map[string]any `json:"ok"`
	Err        string         `json:"err"`
	Constraint string         `json:"constraint"`
}

// chromiumFakeDevices model Chromium's fake devices
// (--use-fake-device-for-media-stream).
var chromiumFakeDevices = []Device{
	{ID: "default", GroupID: "g0", Kind: Audio, Label: "Fake Default Audio Input", SampleRate: 44100, Channels: 2},
	{ID: "fake-video", GroupID: "g1", Kind: Video, Label: "fake_device_0", Formats: []Format{{640, 480, 20}}},
}

func loadChromium(t *testing.T) (video, audio []chromiumCase) {
	t.Helper()
	b, err := os.ReadFile("testdata/chromium_fake_constraints.json")
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Video, Audio []chromiumCase
	}
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d.Video, d.Audio
}

func describe(s Selection, kind Kind) map[string]any {
	st := s.Settings
	if kind == Video {
		return map[string]any{"width": float64(st.Width), "height": float64(st.Height), "frameRate": st.FrameRate,
			"aspectRatio": math.Round(st.AspectRatio*1e6) / 1e6, "resizeMode": st.ResizeMode}
	}
	m := map[string]any{"autoGainControl": st.AutoGainControl, "channelCount": float64(st.ChannelCount),
		"echoCancellation": any(st.EchoCancellation), "noiseSuppression": st.NoiseSuppression,
		"sampleRate": float64(st.SampleRate), "sampleSize": float64(st.SampleSize), "latency": st.Latency,
		"voiceIsolation": st.VoiceIsolation}
	if st.EchoCancellationMode != "" {
		m["echoCancellation"] = st.EchoCancellationMode
	}
	if st.SuppressLocalAudioPlayback != nil {
		m["suppressLocalAudioPlayback"] = *st.SuppressLocalAudioPlayback
	}
	return m
}

func sameSettings(want, got map[string]any) bool {
	for k, w := range want {
		g := got[k]
		if wf, ok := w.(float64); ok {
			gf, ok := g.(float64)
			if !ok || math.Abs(wf-gf) > 1e-5*math.Max(1, math.Abs(wf)) {
				return false
			}
			continue
		}
		if fmt.Sprint(w) != fmt.Sprint(g) {
			return false
		}
	}
	return true
}

func runChromiumTable(t *testing.T, kind Kind, cases []chromiumCase) (pass int) {
	for _, tc := range cases {
		cj, _ := json.Marshal(tc.C)
		c, ok, err := ParseConstraints(ValueOf(tc.C))
		var got string
		var gotSet map[string]any
		var oe *OverconstrainedError
		switch {
		case err != nil:
			got = "TypeError"
		case !ok:
			got = "not requested"
		case UnsupportedMandatory(c) != "":
			got = "TypeError"
		default:
			var sel Selection
			sel, oe = SelectSettings(chromiumFakeDevices, kind, c)
			if oe != nil {
				got = "OverconstrainedError " + oe.Constraint
			} else {
				gotSet = describe(sel, kind)
			}
		}
		if tc.Err != "" {
			want := tc.Err
			if tc.Constraint != "" {
				want += " " + tc.Constraint
			}
			if got != want {
				t.Errorf("%s %s: got %s %v, want %s", kind, cj, got, gotSet, want)
				continue
			}
		} else if gotSet == nil || !sameSettings(tc.OK, gotSet) {
			t.Errorf("%s %s: got %s %v, want %v", kind, cj, got, gotSet, tc.OK)
			continue
		}
		pass++
	}
	return pass
}

// TestChromiumConstraintTable compares SelectSettings with Chromium's
// answers for the same constraint sets against its fake devices
// (testdata/chromium_fake_constraints.json, recorded with headless
// Chromium 156).
func TestChromiumConstraintTable(t *testing.T) {
	video, audio := loadChromium(t)
	pv := runChromiumTable(t, Video, video)
	pa := runChromiumTable(t, Audio, audio)
	t.Logf("video %d/%d, audio %d/%d match Chromium", pv, len(video), pa, len(audio))
}
