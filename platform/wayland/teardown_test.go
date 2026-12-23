//go:build linux

package wayland

import (
	"runtime"
	"testing"
	"time"
)

// Close after the compositor broke the connection (protocol error) must
// still unmap the window's shm buffers and stop key repeat: Close used to
// skip all of that when the connection was already closed.
func TestCloseAfterDisconnectFreesBuffers(t *testing.T) {
	s := newFakeServer(t, nil)
	win, err := OpenDisplay(s.path, "t", 30, 30)
	if err != nil {
		t.Fatal(err)
	}
	p := pattern(30, 30)
	if err := win.Present(p, p.Rect); err != nil {
		t.Fatal(err)
	}
	win.mu.Lock()
	bufs := append([]*shmBuffer(nil), win.bufs...)
	win.mu.Unlock()
	if len(bufs) == 0 {
		t.Fatal("no shm buffers after Present")
	}
	in := win.inp.Load()
	if in != nil {
		in.mu.Lock()
		in.repeatRate, in.repeatDelay = 25, 600
		in.startRepeatLocked(30)
		in.mu.Unlock()
	}
	s.send(newMsg(1, 0).u32(1).u32(3).str("bad things")) // wl_display.error
	if !waitClosed(win, 2*time.Second) {
		t.Fatal("connection not closed by the protocol error")
	}
	win.Close()
	for i, b := range bufs {
		if b.data != nil {
			t.Errorf("buffer %d still mapped after Close", i)
		}
	}
	if in != nil {
		in.mu.Lock()
		timer := in.repeatTimer
		in.mu.Unlock()
		if timer != nil {
			t.Error("key repeat timer still armed after Close")
		}
	}
}

// A window that fails to open (here: no xdg_wm_base) must not leave
// goroutines behind; the event pump's helper used to wait forever for a
// Close that never comes.
func TestFailedOpenNoGoroutineLeak(t *testing.T) {
	var globals []fakeGlobal
	for _, g := range defaultGlobals() {
		if g.iface != "xdg_wm_base" {
			globals = append(globals, g)
		}
	}
	open := func() {
		s := newFakeServer(t, globals)
		win, err := OpenDisplay(s.path, "t", 30, 30)
		if err == nil {
			win.Close()
			t.Fatal("OpenDisplay succeeded without xdg_wm_base")
		}
		s.close()
	}
	open() // warm up
	settle := func() int {
		n := runtime.NumGoroutine()
		for i := 0; i < 100; i++ {
			time.Sleep(10 * time.Millisecond)
			if m := runtime.NumGoroutine(); m <= n {
				n = m
			}
		}
		return n
	}
	before := settle()
	const rounds = 10
	for i := 0; i < rounds; i++ {
		open()
	}
	if after := settle(); after-before >= rounds/2 {
		t.Errorf("goroutines grew from %d to %d over %d failed opens", before, after, rounds)
	}
}
