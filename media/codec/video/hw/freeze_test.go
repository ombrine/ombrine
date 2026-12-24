package hw_test

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
	"browser/media/codec/video/hw/hwtest"
)

// slowWaiter is a media-helper-like backend (hw.ProbeWaiter) whose probe
// finishes only when release is called.
type slowWaiter struct {
	*hwtest.Backend
	gate chan struct{}
	once sync.Once
}

func (s *slowWaiter) Probe() ([]hw.Capability, error) {
	<-s.gate
	return s.Backend.Probe()
}

func (s *slowWaiter) ProbeWait() time.Duration { return time.Second }

func (s *slowWaiter) release() { s.once.Do(func() { close(s.gate) }) }

func setupWaiter(t *testing.T) *slowWaiter {
	t.Helper()
	s := &slowWaiter{
		Backend: &hwtest.Backend{ID: "helper", Caps: hwtest.H264Caps(hw.AccelHardware, hw.FramingAnnexB)},
		gate:    make(chan struct{}),
	}
	hw.ResetRegistry()
	hw.Register(s)
	t.Cleanup(func() {
		s.release()
		hw.ResetRegistry()
	})
	return s
}

func decodeCaps() []hw.Capability {
	var out []hw.Capability
	for _, c := range hw.Capabilities() {
		if !c.Encode {
			out = append(out, c)
		}
	}
	return out
}

func probed(t *testing.T) {
	t.Helper()
	if _, ok := hw.ProbedCaps(5 * time.Second); !ok {
		t.Fatal("probe did not finish")
	}
}

// The canPlayType start-up race: a helper probe finishing after the first
// capability query must not change the answers. With the previous run's
// snapshot the answers come from it at once and stay.
func TestFreezeCapsSnapshot(t *testing.T) {
	s := setupWaiter(t)
	snap := map[string][]hw.Capability{"helper": {
		{Codec: media.CodecH264, Accel: hw.AccelHardware, Profiles: []int{77}, MaxWidth: 4096, MaxHeight: 4096},
	}}
	start := time.Now()
	hw.FreezeCaps(snap, time.Second)
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Errorf("FreezeCaps with a snapshot took %v", d)
	}
	check := func(when string) {
		t.Helper()
		caps := decodeCaps()
		if len(caps) != 1 || len(caps[0].Profiles) != 1 || caps[0].Profiles[0] != 77 {
			t.Errorf("%s: capabilities %+v, want the snapshot's", when, caps)
		}
		if !video.SupportsCodecString("avc1.4D401F") || video.SupportsCodecString("avc1.640028") {
			t.Errorf("%s: codec strings do not follow the snapshot", when)
		}
		if hw.Installed("enc:" + media.CodecH264) {
			t.Errorf("%s: encoder registered, not in the snapshot", when)
		}
	}
	check("before the probe")
	s.release()
	probed(t)
	hw.FreezeCaps(nil, 0) // later calls change nothing
	check("after the probe")
	// codec opens still follow the live probe
	if _, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{}); err != nil {
		t.Errorf("open after the probe: %v", err)
	}
}

// Without a snapshot the first freeze waits a bounded time; a probe that
// finishes later adds nothing for the session.
func TestFreezeCapsBoundedWait(t *testing.T) {
	s := setupWaiter(t)
	start := time.Now()
	hw.FreezeCaps(nil, 100*time.Millisecond)
	if d := time.Since(start); d < 90*time.Millisecond || d > time.Second {
		t.Errorf("FreezeCaps waited %v, want about 100ms", d)
	}
	s.release()
	probed(t)
	if caps := hw.Capabilities(); len(caps) != 0 {
		t.Errorf("capabilities after a late probe: %+v", caps)
	}
	if hw.Installed("dec:"+media.CodecH264) || hw.Installed("enc:"+media.CodecH264) {
		t.Error("codec registered after a late probe")
	}
}

// A probe that finished before the freeze wins over the snapshot (it is
// what the session's opens use).
func TestFreezeCapsPrefersFinishedProbe(t *testing.T) {
	s := setupWaiter(t)
	s.release()
	probed(t)
	hw.FreezeCaps(map[string][]hw.Capability{"helper": {}}, 0)
	caps := decodeCaps()
	if len(caps) != 1 || len(caps[0].Profiles) != 3 {
		t.Errorf("capabilities %+v, want the probe's", caps)
	}
	if !hw.Installed("dec:"+media.CodecH264) || !hw.Installed("enc:"+media.CodecH264) {
		t.Error("probed codecs not registered")
	}
}

func TestParseCaps(t *testing.T) {
	caps := map[string][]hw.Capability{
		"vaapi":   hwtest.H264Caps(hw.AccelHardware, hw.FramingParsed),
		"v4l2m2m": {},
	}
	b, err := hw.MarshalCaps("k1", caps)
	if err != nil {
		t.Fatal(err)
	}
	got, err := hw.ParseCaps("k1", b)
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := hw.MarshalCaps("k1", got)
	if !bytes.Equal(b, b2) {
		t.Errorf("round trip:\n%s\n%s", b, b2)
	}
	if got["v4l2m2m"] == nil || len(got["vaapi"]) != 2 {
		t.Errorf("parsed %+v", got)
	}
	if _, err := hw.ParseCaps("k2", b); err == nil {
		t.Error("snapshot for another key accepted")
	}
	bad := []string{
		``, `null`, `{}`, `[]`, `{"version":2,"key":"k1","backends":{}}`,
		`{"version":1,"key":"k1","backends":{"a":[{"Codec":"mpeg2"}]}}`,
		`{"version":1,"key":"k1","backends":{"a":[{"Codec":"h264","Profiles":[256]}]}}`,
		`{"version":1,"key":"k1","backends":{"a":[{"Codec":"h264","BitDepths":[4]}]}}`,
		`{"version":1,"key":"k1","backends":{"a":[{"Codec":"h264","MaxWidth":100000}]}}`,
		`{"version":1,"key":"k1","backends":{"a":[{"Codec":"h264","Accel":3}]}}`,
		`{"version":1,"key":"k1","backends":{"a":[{"Codec":"h264","Framing":9}]}}`,
		`{"version":1,"key":"k1","backends":{"":[]}}`,
		`{"version":1,"key":"k1","backends":{"a":[]}}` + strings.Repeat(" ", 300<<10),
	}
	for _, s := range bad {
		if _, err := hw.ParseCaps("k1", []byte(s)); err == nil {
			t.Errorf("accepted %.80q", s)
		}
	}
	if got, err := hw.ParseCaps("k1", []byte(`{"version":1,"key":"k1","backends":{"a":null}}`)); err != nil || got["a"] == nil {
		t.Errorf("null list: %v %v", got, err)
	}
}

func FuzzParseCaps(f *testing.F) {
	b, _ := hw.MarshalCaps("k", map[string][]hw.Capability{"vaapi": hwtest.H264Caps(hw.AccelHardware, hw.FramingAnnexB)})
	f.Add(b)
	f.Add([]byte(`{"version":1,"key":"k","backends":{"a":[{"Codec":"vp9","Profiles":[0,2],"BitDepths":[8,10]}]}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		caps, err := hw.ParseCaps("k", data)
		if err != nil {
			return
		}
		out, err := hw.MarshalCaps("k", caps)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hw.ParseCaps("k", out); err != nil {
			t.Fatalf("re-encoded snapshot refused: %v", err)
		}
	})
}
