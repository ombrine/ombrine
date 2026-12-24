package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"

	"browser/internal/gctune"
	"browser/profile"
	"browser/ui"
)

// -profile in the one-shot modes (-headless, -o, -dump-dom,
// -print-to-pdf, -save-page, -dump). With -profile DIR the run uses that
// profile fully, as the GUI does: it takes the profile lock, the page
// sees the profile's cookies, localStorage, IndexedDB and other site
// storage, what the page changes is saved, and the profile is flushed
// and closed before the process exits (also on SIGINT/SIGTERM). A
// profile held by another instance is an error (exit 1), as for -mcp:
// the GUI falls back to a temporary profile with a warning, but a
// scripted run that asked for a profile must not silently run without
// it. Without -profile these modes use a temporary in-memory profile and
// never touch the default profile.

// openRunProfile opens -profile DIR for a one-shot run; nil (and no
// error) without -profile.
func openRunProfile(dir string) (*profile.Profile, error) {
	if dir == "" {
		return nil, nil
	}
	p, err := profile.Open(profile.Options{Dir: dir, LockWait: profileLockWait()})
	if errors.Is(err, profile.ErrLocked) {
		return nil, fmt.Errorf("the profile %s is in use by another browser instance: close it first, or run without -profile for a temporary profile", dir)
	}
	if err != nil {
		return nil, fmt.Errorf("cannot open profile %s: %w", dir, err)
	}
	return p, nil
}

// lockWait is how long a start waits for a profile held by another
// process (profile.Options.LockWait): a browser closing, or killed and
// still exiting (Android's relaunch after an ANR takes seconds), releases
// it within moments. Tests lower it.
var lockWait = 5 * time.Second

func profileLockWait() time.Duration {
	if runtime.GOOS == "android" && lockWait > 0 {
		return 2 * lockWait // the previous process can take longer to go
	}
	return lockWait
}

// closeRunProfile flushes and closes a profile opened by openRunProfile
// (nil: nothing to do).
func closeRunProfile(p *profile.Profile) {
	if p == nil {
		return
	}
	if err := p.Close(); err != nil {
		warn("saving profile:", err)
	}
}

// windowCloseWait bounds how long a signal waits for the windows to
// close (above ui's shared page-close deadline, so that ui.Run normally
// finishes and writes the session); profileCloseWait bounds how long it
// then waits for the profile to be flushed before the process exits
// anyway (generous: saving is what the wait is for, on slow disks too).
const (
	windowCloseWait  = 6 * time.Second
	profileCloseWait = 10 * time.Second
)

// closeOnSignal makes SIGINT, SIGTERM and SIGHUP (quitSignals) flush and
// close prof, then exit with 128+N, instead of killing the process with
// writes still pending (the profile debounces its saves): a GUI or a
// one-shot run ended by kill or Ctrl+C keeps what the pages stored. A
// second signal exits at once. The returned func stops watching (call it
// once the run closed the profile itself). prof nil or in memory:
// nothing to do.
func closeOnSignal(prof *profile.Profile) (stop func()) {
	if prof == nil || prof.InMemory() || len(quitSignals) == 0 {
		return func() {}
	}
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, quitSignals...)
	done := make(chan struct{})
	go func() {
		var s os.Signal
		select {
		case s = <-sig:
		case <-done:
			return
		}
		gctune.BeginShutdown()
		closed := make(chan struct{})
		go func() {
			closeRunProfile(prof)
			close(closed)
		}()
		select {
		case <-closed:
		case <-sig:
			warn("second signal: exiting without waiting for the profile to be saved")
		case <-time.After(profileCloseWait):
			warn("the profile was not saved in time; exiting anyway")
		}
		os.Exit(signalExitCode(s))
	}()
	return func() {
		signal.Stop(sig)
		close(done)
	}
}

// quitOnSignal is closeOnSignal for the GUI: the first signal closes
// every window as Ctrl+Q does (ui.QuitAll: pages get pagehide,
// visibilitychange and unload, the session is written) and ui.Run
// returns; main then closes the profile and exits with 128+N (stop
// returns the signal). If the windows are not closed within
// windowCloseWait, or on a second signal, the profile is closed here
// and the process exits.
func quitOnSignal(prof *profile.Profile) (stop func() os.Signal) {
	if len(quitSignals) == 0 {
		return func() os.Signal { return nil }
	}
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, quitSignals...)
	done := make(chan struct{})
	var got atomic.Value
	go func() {
		var s os.Signal
		select {
		case s = <-sig:
		case <-done:
			return
		}
		gctune.BeginShutdown()
		got.Store(s)
		if quitAll() {
			select {
			case <-done:
				return // main closes the profile and exits
			case <-sig:
				warn("second signal: exiting without waiting for the windows to close")
			case <-time.After(windowCloseWait):
				warn("the windows did not close in time; saving the profile and exiting")
			}
		}
		if prof != nil && !prof.InMemory() {
			closed := make(chan struct{})
			go func() { closeRunProfile(prof); close(closed) }()
			select {
			case <-closed:
			case <-sig:
			case <-time.After(profileCloseWait):
			}
		}
		os.Exit(signalExitCode(s))
	}()
	return func() os.Signal {
		signal.Stop(sig)
		close(done)
		s, _ := got.Load().(os.Signal)
		return s
	}
}

// quitAll is ui.QuitAll (tests replace it).
var quitAll = ui.QuitAll

// signalExitCode is the conventional exit status for signal s (128+N).
func signalExitCode(s os.Signal) int {
	if n, ok := s.(syscall.Signal); ok && n > 0 && n < 128 {
		return 128 + int(n)
	}
	return 1
}
