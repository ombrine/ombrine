//go:build unix

package tui

import (
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// TestTUIJobControl: Ctrl-Z leaves the alternate screen, gives the
// terminal its settings back and stops the process; SIGCONT (fg) applies
// raw mode again and repaints (review nx4 #5).
func TestTUIJobControl(t *testing.T) {
	jobs := make(chan os.Signal, 2)
	var stops atomic.Int32
	testJobSignals, stopProcess = jobs, func() error { stops.Add(1); return nil }
	t.Cleanup(func() { testJobSignals, stopProcess = nil, stopSelf })
	srv, _ := featServer(t)
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("first link")
	raws, restores := r.ft.raws.Load(), r.ft.restores.Load()
	before := len(r.ft.emu.rawBytes())
	r.ft.send("\x1a") // Ctrl-Z
	deadline := time.Now().Add(5 * time.Second)
	for stops.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	out := string(r.ft.emu.rawBytes()[before:])
	if stops.Load() != 1 || r.ft.restores.Load() != restores+1 || !strings.Contains(out, "\x1b[?1049l") || !strings.Contains(out, "\x1b[?1000l") {
		t.Fatalf("Ctrl-Z: stops %d, restores %d->%d, output %q", stops.Load(), restores, r.ft.restores.Load(), out)
	}
	time.Sleep(100 * time.Millisecond)
	if tail := string(r.ft.emu.rawBytes()[before:]); strings.Count(tail, "\x1b[?1049h") != 0 {
		t.Fatalf("drew while stopped: %q", tail)
	}
	jobs <- syscall.SIGCONT
	r.wait("repainted after SIGCONT", func(sc string) bool {
		return strings.Contains(string(r.ft.emu.rawBytes()[before:]), "\x1b[?1049h") && strings.Contains(sc, "first link")
	})
	if r.ft.raws.Load() != raws+1 {
		t.Fatalf("raw mode not applied again: %d -> %d", raws, r.ft.raws.Load())
	}
	// kill -TSTP does the same
	jobs <- syscall.SIGTSTP
	r.wait("stopped again", func(string) bool { return stops.Load() == 2 })
	jobs <- syscall.SIGCONT
	r.waitText("first link")
}
