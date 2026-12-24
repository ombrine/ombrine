package mediahelper

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"browser/internal/androidenv"
	"browser/media/codec/video/hw"
)

// Capability answers for a whole session.
//
// The media helper probes the codecs in its own process, which takes from
// a few tens of milliseconds to seconds (a cold start, a loaded machine,
// macOS waiting for main). Pages asking before the probe finished would
// get other answers than pages asking after it (canPlayType "" then
// "probably" for H.264). As Chromium answers from a start-up snapshot of
// the GPU, the browser fixes the answers at start (hw.FreezeCaps) from
// the probe's result on the previous run, saved in the profile, and saves
// this run's result, applied at the next start. Without a usable snapshot
// (first run, another executable, a changed driver environment) the start
// waits at most FirstProbeWait for the probe. Sites without the hardware
// video permission are unaffected: their answers never depend on the
// hardware (engine/hwvpolicy.go, media/support/scope.go).

// CapsCacheName is the snapshot's file name in the profile directory.
const CapsCacheName = "hwvideo-caps.json"

// FirstProbeWait bounds the wait for the helper's probe at start when no
// snapshot can be used.
const FirstProbeWait = 2 * time.Second

// saveWait bounds the wait for this run's probe before saving it.
const saveWait = time.Minute

// UseCapsCache fixes the hardware video capability answers for this
// session (hw.FreezeCaps) from the snapshot in file, written by an earlier
// run ("" or no usable snapshot: wait at most FirstProbeWait for the
// probe). With save, this run's probe result replaces the snapshot once
// it is in, when it differs. Call it once from main, before any page
// loads and after the helper-role check (macOS starts helpers only then).
func UseCapsCache(file string, save bool) {
	useCapsCache(file, save, capsKey(), FirstProbeWait)
}

// deferFreeze reports whether, without a snapshot, the answers are fixed
// later, when the media service can start (onMediaReady), instead of now:
// under the Android shell the service starts only once platform/android
// has connected to the shell, after this call and before the ui loads any
// page, so waiting here would freeze empty answers for the session. That
// happens on the first start and after an OS update (see capsKey).
// hw.Install's automatic freeze stays as the safety net.
var deferFreeze = androidenv.Active

// onMediaReady runs f once the Android media service can be started
// (synchronously in platform/android's Open, before the window is
// returned).
var onMediaReady = androidenv.OnMediaStarter

// androidProbeVersion is part of the snapshot key under the Android shell:
// bump it whenever the media service's capability mapping
// (android/shell/.../MediaCodecs.java) or the media protocol changes.
const androidProbeVersion = 1

// savedHook, when set (tests), gets the background save's result.
var savedHook func(error)

// The hw calls (replaced in tests).
var (
	freezeCaps = hw.FreezeCaps
	probedCaps = hw.ProbedCaps
)

func useCapsCache(file string, save bool, key string, wait time.Duration) {
	var old []byte
	var snap map[string][]hw.Capability
	if file != "" {
		if b, err := readCapped(file); err == nil {
			old = b
			if s, err := hw.ParseCaps(key, b); err == nil {
				snap = s
			}
		}
	}
	if snap == nil && deferFreeze() {
		onMediaReady(func() { freezeCaps(nil, wait) })
	} else {
		freezeCaps(snap, wait)
	}
	if !save || file == "" {
		return
	}
	go func() {
		err := saveCaps(file, key, old)
		if err != nil {
			logf("mediahelper: capability snapshot not saved: %v", err)
		}
		if savedHook != nil {
			savedHook(err)
		}
	}()
}

// saveCaps writes this run's probe result to file unless it equals old.
func saveCaps(file, key string, old []byte) error {
	caps, ok := probedCaps(saveWait)
	if !ok {
		return nil // no helper backends, or the probe never finished
	}
	b, err := hw.MarshalCaps(key, caps)
	if err != nil {
		return err
	}
	if bytes.Equal(b, old) {
		return nil
	}
	if fi, err := os.Stat(filepath.Dir(file)); err != nil || !fi.IsDir() {
		return nil // no profile directory yet: the next run saves it
	}
	// write a sibling, then rename over the snapshot: a reader never
	// sees half a file
	tmp := file + ".new"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// maxCapsRead bounds the snapshot read (hw.ParseCaps refuses more).
const maxCapsRead = 512 << 10

func readCapped(file string) ([]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxCapsRead))
}

// capsKey names what the probe result depends on besides the hardware:
// the executable (an update may change the backends) and the environment
// variables that change what the helper loads or reports.
func capsKey() string {
	var k strings.Builder
	fmt.Fprintf(&k, "%s/%s", runtime.GOOS, runtime.GOARCH)
	if androidenv.Active() {
		// Android: every app update replaces the executable while the
		// device's codecs stay; an OS update may change them.
		fmt.Fprintf(&k, " android sdk=%d probe=%d", androidenv.SDK(), androidProbeVersion)
	} else if exe, err := os.Executable(); err == nil {
		if fi, err := os.Stat(exe); err == nil {
			fmt.Fprintf(&k, " exe=%d,%d", fi.Size(), fi.ModTime().UnixNano())
		}
	}
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "LIBVA_") || strings.HasPrefix(kv, "BROWSER_MEDIA_HELPER") ||
			strings.HasPrefix(kv, "BROWSER_HELPER_") {
			env = append(env, kv)
		}
	}
	sort.Strings(env)
	for _, kv := range env {
		k.WriteString(" " + kv)
	}
	return k.String()
}
