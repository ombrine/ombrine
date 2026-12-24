package androidenv

import (
	"errors"
	"os"
	"sync"
	"time"
)

// The media service hook. On Android the hardware video decoders
// (MediaCodec) run in the shell's media service process, which the
// shell starts on the browser's request (REQUEST MEDIA_HELPER,
// android/PROTOCOL.md). platform/android holds the shell connection and
// installs the starter; platform/mediahelper calls it. This package only
// passes the call through, so that the media stack does not import the
// window backend.

// MediaStarter starts the shell's media service with a shared memory
// region of size bytes (test: the service obeys crash/hang test ops) and
// returns the browser's end of a connected stream socket and the shared
// memory fd. The caller owns both files.
type MediaStarter interface {
	StartMedia(size int, test bool) (sock, shm *os.File, err error)
	// StopMedia asks the shell to drop the service (one-way).
	StopMedia()
}

// ErrNoShell: the process does not run under the Android shell, or the
// shell connection did not come up in time.
var ErrNoShell = errors.New("androidenv: no shell connection")

// ErrMediaUnavailable: the shell cannot run the media service on this
// device (a StartMedia error wraps it).
var ErrMediaUnavailable = errors.New("androidenv: the media service is not available")

var (
	mediaMu      sync.Mutex
	mediaStarter MediaStarter
	mediaReady   = make(chan struct{})
	mediaSet     bool
	mediaHooks   []func()
)

// SetMediaStarter installs the starter (platform/android, once the shell
// connection is up and before the window is returned, so before the ui
// loads any page; nil is ignored), then runs the OnMediaStarter functions
// in this goroutine. Only the first call counts.
func SetMediaStarter(s MediaStarter) {
	if s == nil {
		return
	}
	mediaMu.Lock()
	if mediaSet {
		mediaMu.Unlock()
		return
	}
	mediaStarter, mediaSet = s, true
	close(mediaReady)
	hooks := mediaHooks
	mediaHooks = nil
	mediaMu.Unlock()
	for _, f := range hooks {
		f()
	}
}

// OnMediaStarter runs f when the starter is installed (at once if it is):
// platform/mediahelper fixes the capability answers there when it has no
// snapshot from an earlier run.
func OnMediaStarter(f func()) {
	mediaMu.Lock()
	if mediaSet {
		mediaMu.Unlock()
		f()
		return
	}
	mediaHooks = append(mediaHooks, f)
	mediaMu.Unlock()
}

// StartMedia waits at most wait for the shell connection, then asks the
// shell to start the media service. It fails at once outside the shell.
func StartMedia(size int, test bool, wait time.Duration) (sock, shm *os.File, err error) {
	if !Active() {
		return nil, nil, ErrNoShell
	}
	t := time.NewTimer(max(wait, 0))
	defer t.Stop()
	select {
	case <-mediaReady:
	case <-t.C:
		return nil, nil, ErrNoShell
	}
	mediaMu.Lock()
	s := mediaStarter
	mediaMu.Unlock()
	return s.StartMedia(size, test)
}

// StopMedia asks the shell to drop the media service (no-op without a
// starter).
func StopMedia() {
	mediaMu.Lock()
	s := mediaStarter
	mediaMu.Unlock()
	if s != nil {
		s.StopMedia()
	}
}
