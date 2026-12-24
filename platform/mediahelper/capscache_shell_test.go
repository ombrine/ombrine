//go:build linux

package mediahelper

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video/hw"
)

// Under the Android shell without a snapshot, the answers are frozen when
// the media service can start (platform/android's Open, before any page
// loads), not at the top of main; with a snapshot, at once.
func TestCapsCacheDeferredOnAndroid(t *testing.T) {
	live := map[string][]hw.Capability{AndroidBackend: {
		{Codec: media.CodecH264, Accel: hw.AccelHardware, Profiles: []int{66, 77, 100}, MaxWidth: 4096, MaxHeight: 4096},
	}}
	froze := 0
	var gotSnap map[string][]hw.Capability
	var gotWait time.Duration
	var pending []func()
	saved := make(chan error, 1)
	oldFreeze, oldProbed, oldDefer, oldReady := freezeCaps, probedCaps, deferFreeze, onMediaReady
	freezeCaps = func(s map[string][]hw.Capability, w time.Duration) { gotSnap, gotWait = s, w; froze++ }
	probedCaps = func(time.Duration) (map[string][]hw.Capability, bool) { return live, true }
	deferFreeze = func() bool { return true }
	onMediaReady = func(f func()) { pending = append(pending, f) }
	savedHook = func(err error) { saved <- err }
	t.Cleanup(func() {
		freezeCaps, probedCaps, deferFreeze, onMediaReady, savedHook = oldFreeze, oldProbed, oldDefer, oldReady, nil
	})
	file := filepath.Join(t.TempDir(), CapsCacheName)

	useCapsCache(file, true, "android-k", FirstProbeWait)
	if froze != 0 || len(pending) != 1 {
		t.Fatalf("froze %d times before the shell connection, %d deferred", froze, len(pending))
	}
	pending[0]() // platform/android installed the media starter
	if froze != 1 || gotSnap != nil || gotWait != FirstProbeWait {
		t.Fatalf("deferred freeze: %d, snapshot %v, wait %v", froze, gotSnap, gotWait)
	}
	select {
	case err := <-saved:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("snapshot not saved")
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal(err)
	}

	// next start: the snapshot freezes at once, nothing is deferred
	pending = nil
	useCapsCache(file, false, "android-k", FirstProbeWait)
	if froze != 2 || len(pending) != 0 || len(gotSnap[AndroidBackend]) != 1 {
		t.Fatalf("with snapshot: froze %d, deferred %d, snapshot %v", froze, len(pending), gotSnap)
	}
}
