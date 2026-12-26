//go:build linux

package android

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"browser/internal/androidenv"
	"browser/platform/internal/hostsvc"
	"browser/platform/internal/ptypes"
)

// exitAfterLoss is how long the process may live once the shell is gone
// (the ui saves the session on CloseEvent); an orphaned browser would
// only drain the battery. 0 disables it (tests).
var exitAfterLoss atomic.Int64

func init() { exitAfterLoss.Store(int64(10 * time.Second)) }

// opened: Open was called (the shell's socket and token are single-use).
var opened atomic.Bool

// Open connects to the Android shell (the socket path is in
// $OMBRINE_ANDROID_SOCK, the authentication token on stdin) and waits for
// the first CONFIG, so that Size is known when it returns.
func Open() (*Window, error) {
	if !opened.CompareAndSwap(false, true) {
		return nil, errors.New("android: the app has a single window")
	}
	return openAt(os.Getenv(androidenv.EnvSock), os.Stdin)
}

func openAt(path string, stdin io.Reader) (*Window, error) {
	if path == "" || !strings.HasPrefix(path, "/") || len(path) > 100 {
		return nil, errors.New("android: $OMBRINE_ANDROID_SOCK is not a socket path")
	}
	c, h, err := listenShell(path, stdin)
	if err != nil {
		return nil, err
	}
	w := &Window{
		c:          c,
		sdk:        h.sdk,
		bufs:       newMemfdPool(),
		exitOnLoss: true,
		events:     make(chan ptypes.Event, eventQueue),
		runDone:    make(chan struct{}),
		haveCfg:    make(chan struct{}),
		visible:    true,
		notifEvs:   map[uint32]func(int){},
	}
	w.gest = newGestures(w.emit, func() { w.c.send(gHaptic, new(enc).u32(1).b) })
	activeWindow.Store(w)
	go w.run()
	select {
	case <-w.haveCfg:
	case <-c.done:
		return nil, errClosed
	case <-time.After(30 * time.Second):
		c.c.Close()
		return nil, errors.New("android: no CONFIG from the shell")
	}
	hostsvc.Set(w.androidHost())
	androidenv.SetMediaStarter(mediaStarter{c}) // the media service (media.go); may fix the video capabilities
	w.logf("android: connected (shell API %d, protocol %d)", h.sdk, ProtocolVersion)
	return w, nil
}

func (w *Window) androidHost() *hostsvc.Host {
	return &hostsvc.Host{
		Keyring:   keystore{w: w, name: "Android Keystore"},
		Notifier:  notifier{w},
		Opener:    opener{w},
		Publisher: publisher{w},
		Languages: androidenv.Locales,
		Audio:     w.openAudio, // audio.go
		Capture:   androidCapture{w},
	}
}

func (w *Window) onDisconnected() {
	if !w.exitOnLoss {
		return
	}
	if d := time.Duration(exitAfterLoss.Load()); d > 0 {
		time.AfterFunc(d, func() { os.Exit(0) })
	}
}

// applyOOMAdj mirrors the shell's oom_score_adj (OOM_ADJ): Android
// adjusts the app process (0 in the foreground, 700+ cached) but not its
// children, so without this the low-memory killer would rank a cached
// app's browser like a foreground process. The browser cannot read the
// shell's /proc entry (SELinux), so the shell sends its value.
func (w *Window) applyOOMAdj(v int) {
	if w.inProcess || v < -1000 || v > 1000 {
		return
	}
	w.mu.Lock()
	same := v == w.oomAdj
	w.oomAdj = v
	w.mu.Unlock()
	if same {
		return
	}
	if err := os.WriteFile("/proc/self/oom_score_adj", []byte(fmt.Sprint(v)), 0); err != nil && !w.oomWarned {
		w.oomWarned = true
		w.logf("android: oom_score_adj: %v", err)
	}
}

func readSmallInt(path string) (int, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	b := make([]byte, 16)
	n, _ := f.Read(b)
	s := strings.TrimSpace(string(b[:n]))
	v := 0
	neg := false
	for i, c := range s {
		if i == 0 && c == '-' {
			neg = true
			continue
		}
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + int(c-'0')
	}
	if s == "" || s == "-" {
		return 0, false
	}
	if neg {
		v = -v
	}
	return v, true
}
