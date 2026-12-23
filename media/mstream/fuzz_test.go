package mstream

import (
	"encoding/json"
	"testing"
	"time"
)

// fuzzDevices mixes cameras with several formats, a display surface and
// microphones with and without processing.
var fuzzDevices = []Device{
	{ID: "cam0", GroupID: "g0", Kind: Video, Label: "cam0", Facing: "user", Formats: []Format{{320, 240, 15}, {640, 480, 30}, {1280, 720, 30}, {1920, 1080, 60}}},
	{ID: "cam1", GroupID: "g1", Kind: Video, Label: "cam1", Facing: "environment", Formats: []Format{{640, 360, 24}, {3840, 2160, 30}}},
	{ID: "cam2", Kind: Video, Label: "noformats"},
	{ID: "mic0", GroupID: "g0", Kind: Audio, Label: "mic0", SampleRate: 44100, Channels: 2},
	{ID: "mic1", GroupID: "g1", Kind: Audio, Label: "mic1", SampleRate: 16000, Channels: 1, NoProcessing: true},
}

// FuzzConstraints parses arbitrary JSON as MediaTrackConstraints (the
// JS conversion rules of ValueOf), selects settings for both kinds and
// applies the constraints to a track: no panics, bounded work, and every
// selection stays within its device's limits.
func FuzzConstraints(f *testing.F) {
	for _, s := range []string{
		`true`, `{}`, `{"width":640}`, `{"width":{"min":1e308,"max":-1}}`,
		`{"advanced":[{"width":1280},{"aspectRatio":{"exact":1.7777}}]}`,
		`{"deviceId":["cam1","cam0"],"facingMode":{"exact":"environment"}}`,
		`{"echoCancellation":"remote-only","channelCount":{"ideal":2},"sampleRate":48000}`,
		`{"mandatory":{"minWidth":640,"maxFrameRate":10},"optional":[{"googNoiseSuppression":false}]}`,
		`{"resizeMode":"crop-and-scale","width":{"exact":7},"height":{"exact":3}}`,
		`{"frameRate":{"max":0.0001},"aspectRatio":{"min":100}}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<16 {
			return
		}
		var v any
		if json.Unmarshal(data, &v) != nil {
			return
		}
		start := time.Now()
		c, ok, err := ParseConstraints(ValueOf(v))
		if err != nil || !ok {
			return
		}
		if len(c.Advanced) > MaxAdvancedSets {
			t.Fatalf("%d advanced sets", len(c.Advanced))
		}
		for _, kind := range []Kind{Video, Audio} {
			sel, oe := SelectSettings(fuzzDevices, kind, c)
			if oe != nil {
				continue
			}
			s := sel.Settings
			if kind == Video {
				if s.Width <= 0 || s.Height <= 0 || s.Width > sel.Format.Width || s.Height > sel.Format.Height {
					t.Fatalf("video %dx%d from format %+v", s.Width, s.Height, sel.Format)
				}
				if s.FrameRate <= 0 || s.FrameRate > sel.Format.FPS+1e-9 {
					t.Fatalf("fps %v from %v", s.FrameRate, sel.Format.FPS)
				}
				tr := NewTrackFromSelection(&fuzzSource{set: sel.Settings, dev: sel.Device, f: sel.Format}, sel, c)
				_ = tr.ApplyConstraints(c)
				_ = tr.Settings()
			} else if s.ChannelCount <= 0 || s.SampleRate <= 0 {
				t.Fatalf("audio %+v", s)
			}
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("selection took %v", d)
		}
	})
}

type fuzzSource struct {
	SourceBase
	set Settings
	dev Device
	f   Format
}

func (s *fuzzSource) Kind() Kind                 { return Video }
func (s *fuzzSource) Label() string              { return s.dev.Label }
func (s *fuzzSource) Remote() bool               { return false }
func (s *fuzzSource) Capabilities() Capabilities { return Capabilities{} }
func (s *fuzzSource) Settings() Settings {
	st := s.set
	st.Width, st.Height, st.FrameRate = s.f.Width, s.f.Height, s.f.FPS
	return st
}
func (s *fuzzSource) Apply(Constraints) error { return nil }
func (s *fuzzSource) Stop()                   { s.End() }
