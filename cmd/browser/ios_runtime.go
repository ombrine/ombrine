//go:build ios

package main

import (
	"sync/atomic"
	"syscall"

	"browser/engine"
	"browser/internal/gctune"
	"browser/internal/iosenv"
	"browser/netload"
	"browser/platform/android"
	"browser/profile"
	"browser/rtc/pc"
	"browser/ui"
)

var iosStarted atomic.Bool

// startIOS validates the Swift shell's startup parameters, configures
// the iOS runtime environment and memory limits, launches the browser
// in a background goroutine, and returns 0 immediately.
//
// Return codes:
//
//	 0  started
//	-1  invalid socket fd (not an open stream socket)
//	-2  already started
func startIOS(fd int, dataDir, cacheDir, lang string, memLimitBytes int64, scale float64) int32 {
	if fd < 0 {
		return -1
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil || uint32(st.Mode)&syscall.S_IFMT != syscall.S_IFSOCK {
		return -1
	}
	typ, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE)
	if err != nil || typ != syscall.SOCK_STREAM {
		return -1
	}
	if !iosStarted.CompareAndSwap(false, true) {
		return -2
	}
	iosenv.Configure(dataDir, cacheDir, lang, memLimitBytes, scale)
	iosenv.SetStartFD(fd)
	gctune.Start(gctune.Config{})
	engine.ApplyMobileBudgets(gctune.BudgetScale())
	go runIOSBrowser()
	return 0
}

// iosMemoryWarning responds to UIApplication didReceiveMemoryWarning:
// drops shared caches immediately and delivers a critical pressure event
// to the active window so background tabs are discarded and memory is
// returned to the OS.
func iosMemoryWarning() {
	engine.TrimSharedCaches()
	android.NotifyMemoryWarning()
}

// iosSetMemLimit updates GOMEMLIMIT and mobile budgets when
// os_proc_available_memory changes.
func iosSetMemLimit(memLimitBytes int64) {
	if memLimitBytes <= 0 {
		return
	}
	gctune.SetMemLimit(memLimitBytes)
	engine.ApplyMobileBudgets(gctune.BudgetScale())
}

// runIOSBrowser runs the browser UI inside the iOS app process without
// parsing CLI flags or calling os.Exit.
func runIOSBrowser() {
	engine.SetRTCNet(secureRTCNet(pc.SystemNet()))
	if langs := iosenv.Locales(); len(langs) > 0 {
		netload.SetSystemLanguages(netload.ExpandLanguages(langs))
	} else {
		netload.SetSystemLanguages([]string{"en-US", "en"})
	}
	profDir, _ := profile.DefaultDir()
	cacheDir, _ := profile.DefaultCacheDir()
	var prof *profile.Profile
	if profDir != "" {
		if p, err := profile.Open(profile.Options{
			Dir:      profDir,
			CacheDir: cacheDir,
			LockWait: retryLockWait,
		}); err == nil {
			prof = p
		} else {
			warn("ios: cannot open profile:", err, "- using temporary private profile")
		}
	}
	if prof == nil {
		prof = profile.OpenPrivate(profile.ReadPrefs(profDir))
	}
	netload.SetDefaultNetworkState(prof.NetworkState())
	iosenv.OnNetworkChange(func() {
		prof.NetworkState().CloseConnections()
	})
	applyPersonPosture(prof, profDir, prof.Private(), false)
	initUILanguage(prof, true)

	cfg := ui.Config{
		Width:           390,
		Height:          844,
		Scripting:       true,
		Profile:         prof,
		Private:         prof.Private(),
		FirstRun:        !prof.Private(),
		RestoreGeometry: false,
	}
	if err := ui.Run(cfg); err != nil {
		warn("ios: ui exited:", err)
	}
	if err := prof.Close(); err != nil {
		warn("ios: saving profile:", err)
	}
}
