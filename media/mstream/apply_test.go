package mstream

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
)

type applyCase struct {
	Audio       bool           `json:"audio"`
	C           any            `json:"c"`
	OK          map[string]any `json:"ok"`
	Err         string         `json:"err"`
	Constraints map[string]any `json:"constraints"`
}

// selSource is a source opened for a selection (its native format).
type selSource struct {
	SourceBase
	kind Kind
	sel  Selection
}

func (s *selSource) Kind() Kind                 { return s.kind }
func (s *selSource) Label() string              { return s.sel.Device.Label }
func (s *selSource) Remote() bool               { return false }
func (s *selSource) Capabilities() Capabilities { return Capabilities{} }
func (s *selSource) Settings() Settings {
	st := s.sel.Settings
	if s.kind == Video {
		f := s.sel.Format
		st.Width, st.Height, st.FrameRate, st.ResizeMode = f.Width, f.Height, f.FPS, ResizeNone
		st.AspectRatio = float64(f.Width) / float64(f.Height)
	}
	return st
}
func (s *selSource) Apply(Constraints) error { return nil }
func (s *selSource) Stop()                   { s.End() }

func (s *selSource) InitialTrack() (Selection, Constraints, bool) { return s.sel, Constraints{}, true }

// TestChromiumApplyConstraints replays a sequence of applyConstraints
// calls recorded from Chromium 156 with its fake devices on one video and
// one audio track (failed calls keep the previous settings and
// constraints).
func TestChromiumApplyConstraints(t *testing.T) {
	b, err := os.ReadFile("testdata/chromium_fake_apply.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []applyCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	tracks := map[bool]*Track{}
	for _, audio := range []bool{false, true} {
		kind := Video
		if audio {
			kind = Audio
		}
		sel, oe := SelectSettings(chromiumFakeDevices, kind, Constraints{})
		if oe != nil {
			t.Fatal(oe)
		}
		tracks[audio] = NewTrack(&selSource{kind: kind, sel: sel})
	}
	pass := 0
	for i, c := range cases {
		tr := tracks[c.Audio]
		cons, _, err := ParseConstraints(ValueOf(c.C))
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		oe := tr.ApplyConstraints(cons)
		ok := true
		switch {
		case c.Err != "":
			if oe == nil || oe.Constraint != c.Err {
				t.Errorf("case %d %v: got %v, want OverconstrainedError(%s)", i, c.C, oe, c.Err)
				ok = false
			}
		case oe != nil:
			t.Errorf("case %d %v: unexpected %v", i, c.C, oe)
			ok = false
		default:
			s := tr.Settings()
			got := map[string]any{"width": float64(s.Width), "height": float64(s.Height), "frameRate": s.FrameRate,
				"resizeMode": s.ResizeMode, "aspectRatio": math.Round(s.AspectRatio*1e6) / 1e6,
				"echoCancellation": s.EchoCancellation, "autoGainControl": s.AutoGainControl,
				"noiseSuppression": s.NoiseSuppression, "sampleRate": float64(s.SampleRate), "channelCount": float64(s.ChannelCount)}
			for k, want := range c.OK {
				if g := got[k]; g != want {
					t.Errorf("case %d %v: %s = %v, want %v", i, c.C, k, g, want)
					ok = false
				}
			}
		}
		if c.Constraints != nil {
			var names []string
			for n := range c.Constraints {
				names = append(names, n)
			}
			sortNames(names)
			if g, w := strings.Join(tr.Constraints().Basic.Names(), ","), strings.Join(names, ","); g != w {
				t.Errorf("case %d %v: constraints %s, want %s", i, c.C, g, w)
				ok = false
			}
		}
		if ok {
			pass++
		}
	}
	t.Logf("applyConstraints: %d/%d match Chromium", pass, len(cases))
}

func sortNames(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
