package mediahelper

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video/hw"
)

// The session's capability answers come from the previous run's probe
// (canPlayType start-up race): UseCapsCache reads the snapshot, freezes
// the answers with it and saves this run's probe for the next start.
func TestUseCapsCache(t *testing.T) {
	live := map[string][]hw.Capability{"vaapi": {
		{Codec: media.CodecH264, Accel: hw.AccelHardware, Profiles: []int{66, 77, 100}, MaxWidth: 4096, MaxHeight: 4096},
	}}
	var gotSnap map[string][]hw.Capability
	var gotWait time.Duration
	froze := 0
	saved := make(chan error, 1)
	oldFreeze, oldProbed := freezeCaps, probedCaps
	freezeCaps = func(s map[string][]hw.Capability, w time.Duration) { gotSnap, gotWait = s, w; froze++ }
	probedCaps = func(time.Duration) (map[string][]hw.Capability, bool) { return live, true }
	savedHook = func(err error) { saved <- err }
	t.Cleanup(func() { freezeCaps, probedCaps, savedHook = oldFreeze, oldProbed, nil })
	waitSaved := func() {
		t.Helper()
		select {
		case err := <-saved:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("snapshot not saved")
		}
	}
	file := filepath.Join(t.TempDir(), CapsCacheName)

	// first run: no snapshot, the bounded wait; the probe is saved
	useCapsCache(file, true, "k1", FirstProbeWait)
	if gotSnap != nil || gotWait != FirstProbeWait || froze != 1 {
		t.Fatalf("first run: snapshot %v, wait %v", gotSnap, gotWait)
	}
	waitSaved()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := hw.ParseCaps("k1", b); err != nil || !reflect.DeepEqual(s, live) {
		t.Fatalf("saved %s (%v)", b, err)
	}

	// next run: the snapshot; an unchanged probe is not written again
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	os.Chtimes(file, old, old)
	useCapsCache(file, true, "k1", FirstProbeWait)
	if !reflect.DeepEqual(gotSnap, live) {
		t.Fatalf("second run: snapshot %v", gotSnap)
	}
	waitSaved()
	if fi, err := os.Stat(file); err != nil || !fi.ModTime().Equal(old) {
		t.Errorf("unchanged snapshot rewritten (%v)", err)
	}

	// another executable or environment: no snapshot, rewritten
	useCapsCache(file, true, "k2", FirstProbeWait)
	if gotSnap != nil {
		t.Fatalf("snapshot for another key used: %v", gotSnap)
	}
	waitSaved()
	if b, _ := os.ReadFile(file); func() bool { _, err := hw.ParseCaps("k2", b); return err != nil }() {
		t.Errorf("snapshot not rewritten for the new key: %s", b)
	}

	// a corrupt file is ignored; without save nothing is written
	os.WriteFile(file, []byte(`{"version":1,"key":"k2","backends":{"x":[{"Codec":"h264","Profiles":[999]}]}}`), 0o600)
	useCapsCache(file, false, "k2", FirstProbeWait)
	if gotSnap != nil {
		t.Fatalf("corrupt snapshot used: %v", gotSnap)
	}
	select {
	case <-saved:
		t.Error("saved without save")
	case <-time.After(100 * time.Millisecond):
	}

	// no file name (private sessions without a profile directory)
	useCapsCache("", true, "k2", FirstProbeWait)
	if gotSnap != nil || froze != 5 {
		t.Errorf("no file: snapshot %v, froze %d", gotSnap, froze)
	}
}

func TestCapsKeyStable(t *testing.T) {
	if a, b := capsKey(), capsKey(); a != b || a == "" {
		t.Errorf("capsKey %q then %q", a, b)
	}
}
