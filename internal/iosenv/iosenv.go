// Package iosenv holds the host configuration passed by the native iOS
// Swift shell into the Go browser (OmbrineStart and OmbrineSetMemLimit in
// cmd/browser/ios.go, plus LOCALES and NETWORK updates over the shell
// socket).
//
// Like internal/androidenv, nothing here talks to the shell directly.
// Packages that enable mobile behavior on iOS (internal/gctune,
// internal/appdirs, netload, ui, platform) query this package instead of
// activating Android-only OS hooks (such as Android DNS, Conscrypt CA
// paths, or Android fonts.xml).
package iosenv

import (
	"math"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
)

var (
	testActive atomic.Bool

	mu       sync.Mutex
	dataDir  string
	cacheDir string
	locales  []string
	memLimit int64
	scale    float64
	startFD  = -1
	hasFD    bool
	netSubs  []func()
)

// Active reports whether the browser is running in the iOS app
// (GOOS=ios, or enabled in unit tests).
func Active() bool {
	return runtime.GOOS == "ios" || testActive.Load()
}

// Configure stores the startup arguments passed by OmbrineStart.
func Configure(data, cache, lang string, memLimitBytes int64, displayScale float64) {
	mu.Lock()
	dataDir = cleanDir(data)
	cacheDir = cleanDir(cache)
	locales = parseLocales(lang)
	if memLimitBytes > 0 {
		memLimit = memLimitBytes
	} else {
		memLimit = 0
	}
	if !math.IsNaN(displayScale) && !math.IsInf(displayScale, 0) && displayScale > 0 && displayScale <= 10 {
		scale = displayScale
	} else {
		scale = 0
	}
	mu.Unlock()
}

// DataDir returns the application data directory passed by the iOS shell
// ("" when unset).
func DataDir() string {
	mu.Lock()
	defer mu.Unlock()
	return dataDir
}

// CacheDir returns the application cache directory passed by the iOS
// shell ("" when unset).
func CacheDir() string {
	mu.Lock()
	defer mu.Unlock()
	return cacheDir
}

// Locales returns the user's preferred BCP 47 language tags from the iOS
// shell (nil when unset).
func Locales() []string {
	mu.Lock()
	defer mu.Unlock()
	if len(locales) == 0 {
		return nil
	}
	return append([]string(nil), locales...)
}

// SetLocales updates the preferred language tags from a shell LOCALES
// message.
func SetLocales(l []string) {
	mu.Lock()
	locales = parseLocales(strings.Join(l, ","))
	mu.Unlock()
}

// MemLimitBytes returns the memory limit in bytes reported by the iOS
// shell (os_proc_available_memory minus a margin), or 0 if not yet set.
func MemLimitBytes() int64 {
	mu.Lock()
	defer mu.Unlock()
	return memLimit
}

// SetMemLimitBytes updates the memory limit reported by the iOS shell
// (OmbrineSetMemLimit). Non-positive values are ignored.
func SetMemLimitBytes(limit int64) {
	if limit <= 0 {
		return
	}
	mu.Lock()
	memLimit = limit
	mu.Unlock()
}

// Scale returns the initial display scale factor passed by OmbrineStart
// (0 when unset).
func Scale() float64 {
	mu.Lock()
	defer mu.Unlock()
	return scale
}

// SetStartFD records the pre-connected socketpair fd passed to
// OmbrineStart so platform.Open can attach to it.
func SetStartFD(fd int) {
	mu.Lock()
	startFD = fd
	hasFD = fd >= 0
	mu.Unlock()
}

// TakeStartFD consumes and returns the socketpair fd recorded by
// SetStartFD.
func TakeStartFD() (int, bool) {
	mu.Lock()
	defer mu.Unlock()
	if !hasFD {
		return -1, false
	}
	fd := startFD
	startFD = -1
	hasFD = false
	return fd, true
}

// OnNetworkChange registers fn to be called when the iOS shell reports a
// network transition (NETWORK message).
func OnNetworkChange(fn func()) {
	if fn == nil {
		return
	}
	mu.Lock()
	netSubs = append(netSubs, fn)
	mu.Unlock()
}

// NotifyNetworkChange invokes all registered network-change callbacks.
func NotifyNetworkChange() {
	mu.Lock()
	subs := append([]func(){}, netSubs...)
	mu.Unlock()
	for _, fn := range subs {
		fn()
	}
}

func cleanDir(d string) string {
	d = strings.TrimSpace(d)
	if d == "" || d[0] != '/' || strings.IndexByte(d, 0) >= 0 || len(d) > 4096 {
		return ""
	}
	return filepath.Clean(d)
}

func parseLocales(s string) []string {
	var out []string
	for _, t := range strings.Split(s, ",") {
		t = strings.TrimSpace(t)
		if t == "" || len(t) > 35 || len(out) >= 16 {
			continue
		}
		ok := true
		for i := 0; i < len(t); i++ {
			c := t[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, strings.ReplaceAll(t, "_", "-"))
		}
	}
	return out
}

// SetActiveForTest overrides Active() during tests and returns a cleanup
// function that restores the prior state.
func SetActiveForTest(on bool) func() {
	prev := testActive.Swap(on)
	mu.Lock()
	prevData, prevCache := dataDir, cacheDir
	prevLoc := append([]string(nil), locales...)
	prevMem, prevScale := memLimit, scale
	prevFD, prevHasFD := startFD, hasFD
	prevSubs := append([]func(){}, netSubs...)
	mu.Unlock()
	return func() {
		testActive.Store(prev)
		mu.Lock()
		dataDir, cacheDir = prevData, prevCache
		locales = prevLoc
		memLimit, scale = prevMem, prevScale
		startFD, hasFD = prevFD, prevHasFD
		netSubs = prevSubs
		mu.Unlock()
	}
}
