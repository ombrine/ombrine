//go:build linux

package wayland

import (
	"image"
	"os"
	"testing"
	"time"
)

// TestStaleShmBufferCap verifies that alternating compositor resizes without
// wl_buffer.release cannot accumulate unbounded stale mmap'd SHM buffers.
func TestStaleShmBufferCap(t *testing.T) {
	s := newFakeServer(t, defaultGlobals())
	w := openFake(t, s, 64, 64)
	s.setOnRequest(func(r fakeReq) bool {
		if r.iface == "wl_surface" && r.name == "commit" { // answer frame callback, withhold wl_buffer.release
			s.releaseFrames()
			return true
		}
		return false
	})
	img := image.NewRGBA(image.Rect(0, 0, 128, 128))
	for i := 0; i < 15; i++ {
		sz := 64 + i
		s.configure(s.tl(), s.xs(), sz, sz, nil)
		time.Sleep(15 * time.Millisecond)
		_ = w.Present(img, image.Rect(0, 0, 16, 16))
	}
	w.mu.Lock()
	nbufs := len(w.bufs)
	w.mu.Unlock()
	if nbufs > 6 {
		t.Fatalf("stale SHM buffers grew unboundedly: %d > 6", nbufs)
	}
}

// TestWriteFDRejectsRegularFile verifies that wl_data_source.send refuses
// non-FIFO/non-socket FDs (such as regular files or FUSE files where
// SetWriteDeadline has no effect).
func TestWriteFDRejectsRegularFile(t *testing.T) {
	s := newFakeServer(t, defaultGlobals())
	w := openFake(t, s, 64, 64)
	if err := w.WriteClipboard("secret clipboard text"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	src := s.object("wl_data_source")
	if src == 0 {
		t.Fatal("no wl_data_source")
	}
	f, err := os.CreateTemp(t.TempDir(), "not-a-pipe")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s.send(newMsg(src, 1).str("text/plain;charset=utf-8").fd(int(f.Fd())))
	time.Sleep(80 * time.Millisecond)
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != 0 {
		t.Fatalf("writeFD wrote %d bytes to regular file FD, want 0", len(b))
	}
}
