//go:build linux

package wayland

import (
	"fmt"
	"image"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// TestSelectionRapidWrite models a strict compositor
// (like Mutter) that immediately sends source.cancelled when a new
// set_selection replaces the previous source, and treats any request on
// a destroyed object as a fatal protocol error ("invalid object N").
//
// Regression test for rapid PRIMARY and clipboard selection writes
// (e.g. selecting text in a search box with the mouse).
func TestSelectionRapidWrite(t *testing.T) {
	for _, tc := range []struct {
		name    string
		primary bool
	}{
		{"primary", true},
		{"clipboard", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newFakeServer(t, nil)
			win := openFake(t, s, 64, 48)
			kb := s.object("wl_keyboard")
			s.send(newMsg(kb, 1).u32(s.nextSerial()).u32(s.surf()).array(nil))
			waitEvent(t, win, "focus", func(e ptypes.Event) bool { _, ok := e.(ptypes.FocusEvent); return ok })

			write := win.WriteClipboard
			read := win.ReadClipboard
			if tc.primary {
				write = win.WritePrimary
				read = win.ReadPrimary
			}
			for i := 0; i < 200; i++ {
				text := fmt.Sprintf("search query selection %d", i)
				if err := write(text); err != nil {
					t.Fatalf("write %d failed: %v", i, err)
				}
			}
			if err := win.c.roundtrip(); err != nil {
				t.Fatalf("roundtrip after rapid writes: %v", err)
			}
			got, err := read()
			if err != nil {
				t.Fatalf("read after rapid writes: %v", err)
			}
			if want := "search query selection 199"; got != want {
				t.Fatalf("read %q, want %q", got, want)
			}
		})
	}
}

// TestSelectionCancelDuringWrite deterministically reproduces the race
// between selection.write() and handleSource(evSourceCancel): when
// source.cancelled arrives while selection.write() holds s.mu (e.g.
// between set_selection / offer and destroying the old source),
// handleSource waits on s.mu and then must NOT send a second destroy on
// the already-destroyed source object.
func TestSelectionCancelDuringWrite(t *testing.T) {
	for _, tc := range []struct {
		name      string
		primary   bool
		createReq string
		cancelOp  uint16
	}{
		{"primary", true, "zwp_primary_selection_device_manager_v1.create_source", 1},
		{"clipboard", false, "wl_data_device_manager.create_data_source", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newFakeServer(t, nil)
			win := openFake(t, s, 64, 48)
			kb := s.object("wl_keyboard")
			s.send(newMsg(kb, 1).u32(s.nextSerial()).u32(s.surf()).array(nil))
			waitEvent(t, win, "focus", func(e ptypes.Event) bool { _, ok := e.(ptypes.FocusEvent); return ok })

			write := win.WriteClipboard
			if tc.primary {
				write = win.WritePrimary
			}
			if err := write("first selection"); err != nil {
				t.Fatal(err)
			}
			if err := win.c.roundtrip(); err != nil {
				t.Fatal(err)
			}

			// Run several rounds: while each write holds s.mu and creates
			// the new source, send cancelled for the previous source so
			// the reader goroutine enters handleSource and blocks on s.mu.
			s.setOnRequest(func(r fakeReq) bool {
				if r.iface+"."+r.name == tc.createReq {
					s.mu.Lock()
					prev := s.clipSrc
					if tc.primary {
						prev = s.primSrc
					}
					s.mu.Unlock()
					if prev != 0 {
						s.send(newMsg(prev, tc.cancelOp))
						time.Sleep(5 * time.Millisecond)
					}
				}
				return false
			})

			for i := 0; i < 10; i++ {
				if err := write(fmt.Sprintf("selection %d", i)); err != nil {
					t.Fatalf("write %d: %v", i, err)
				}
			}
			if err := win.c.roundtrip(); err != nil {
				t.Fatalf("roundtrip after cancel-during-write: %v", err)
			}
		})
	}
}

// TestConcurrentObjectCreationSequentialIDs checks that concurrent
// goroutines creating Wayland objects (Present frame callbacks/buffers,
// WritePrimary/WriteClipboard sources, SetIcon icons/buffers) always
// send new_id requests in strict sequential order on the wire, as
// libwayland-server's wl_map_insert_at requires.
func TestConcurrentObjectCreation(t *testing.T) {
	g := append(defaultGlobals(), fakeGlobal{20, "xdg_toplevel_icon_manager_v1", 1})
	s := newFakeServer(t, g)
	win := openFake(t, s, 64, 48)
	kb := s.object("wl_keyboard")
	s.send(newMsg(kb, 1).u32(s.nextSerial()).u32(s.surf()).array(nil))
	waitEvent(t, win, "focus", func(e ptypes.Event) bool { _, ok := e.(ptypes.FocusEvent); return ok })

	p := pattern(64, 48)
	icon := image.NewRGBA(image.Rect(0, 0, 16, 16))
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			if err := win.WritePrimary(fmt.Sprintf("prim-%d", i)); err != nil {
				t.Errorf("WritePrimary %d: %v", i, err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			if err := win.WriteClipboard(fmt.Sprintf("clip-%d", i)); err != nil {
				t.Errorf("WriteClipboard %d: %v", i, err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			if err := win.Present(p, image.Rect(0, 0, 8, 8)); err != nil {
				t.Errorf("Present %d: %v", i, err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			if err := win.SetIcon(icon); err != nil {
				t.Errorf("SetIcon %d: %v", i, err)
				return
			}
		}
	}()
	wg.Wait()
	if err := win.c.roundtrip(); err != nil {
		t.Fatalf("roundtrip after concurrent creation: %v", err)
	}
}

// TestPointerEnterPreservesSelectionSerial verifies that wl_pointer.enter
// does not overwrite the input serial (keyboard/button press) used for
// set_selection.
func TestSelectionSerial(t *testing.T) {
	s := newFakeServer(t, nil)
	win := openFake(t, s, 64, 48)
	kb := s.object("wl_keyboard")
	ptr := s.object("wl_pointer")
	surf := s.surf()

	keySerial := s.nextSerial()
	s.send(newMsg(kb, 1).u32(keySerial).u32(surf).array(nil))
	waitEvent(t, win, "focus", func(e ptypes.Event) bool { _, ok := e.(ptypes.FocusEvent); return ok })

	// Pointer enter arrives with a newer serial that is valid for
	// set_cursor but NOT for set_selection.
	enterSerial := s.nextSerial()
	s.send(newMsg(ptr, 0).u32(enterSerial).u32(surf).fixed(10).fixed(10))
	waitEvent(t, win, "enter", func(e ptypes.Event) bool { m, ok := e.(ptypes.MouseEvent); return ok && m.Kind == ptypes.MouseEnter })

	if err := win.WritePrimary("hello"); err != nil {
		t.Fatal(err)
	}
	r := s.waitReq(t, "zwp_primary_selection_device_v1.set_selection", nil)
	if got := r.args[1].u; got != keySerial {
		t.Fatalf("set_selection serial = %d, want keyboard serial %d (pointer enter was %d)", got, keySerial, enterSerial)
	}
	// Button press updates the selection serial; button release does not.
	btnSerial := s.nextSerial()
	s.send(newMsg(ptr, 3).u32(btnSerial).u32(0).u32(btnLeft).u32(1))
	s.send(newMsg(ptr, 3).u32(s.nextSerial()).u32(0).u32(btnLeft).u32(0))
	waitEvent(t, win, "up", func(e ptypes.Event) bool { m, ok := e.(ptypes.MouseEvent); return ok && m.Kind == ptypes.MouseUp })

	if err := win.WritePrimary("world"); err != nil {
		t.Fatal(err)
	}
	r = s.waitReq(t, "zwp_primary_selection_device_v1.set_selection", nil)
	if got := r.args[1].u; got != btnSerial {
		t.Fatalf("set_selection serial = %d, want button press serial %d", got, btnSerial)
	}
}

// TestCloseConcurrent verifies that closing a window while
// selection writes, title updates, CSD requests and configure events are
// in flight never sends a request on a destroyed object.
func TestCloseConcurrent(t *testing.T) {
	for i := 0; i < 10; i++ {
		s := newFakeServer(t, nil)
		win, err := OpenDisplay(s.path, "t", 48, 32)
		if err != nil {
			t.Fatal(err)
		}
		kb := s.object("wl_keyboard")
		s.send(newMsg(kb, 1).u32(s.nextSerial()).u32(s.surf()).array(nil))
		waitEvent(t, win, "focus", func(e ptypes.Event) bool { _, ok := e.(ptypes.FocusEvent); return ok })

		var wg sync.WaitGroup
		stop := make(chan struct{})
		wg.Add(4)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				select {
				case <-stop:
					return
				default:
					_ = win.WritePrimary(fmt.Sprintf("p%d", j))
					time.Sleep(100 * time.Microsecond)
				}
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				select {
				case <-stop:
					return
				default:
					win.SetTitle(fmt.Sprintf("t%d", j))
					time.Sleep(100 * time.Microsecond)
				}
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				select {
				case <-stop:
					return
				default:
					win.StartMove(uint32(j + 1))
					win.StartResize(ptypes.ResizeEdgeRight, uint32(j+1))
					win.ShowWindowMenu(10, 10, uint32(j+1))
					win.SetMaximized(j%2 == 0)
					time.Sleep(100 * time.Microsecond)
				}
			}
		}()
		go func() {
			defer wg.Done()
			tl, xs := s.tl(), s.xs()
			for j := 0; j < 20; j++ {
				select {
				case <-stop:
					return
				default:
					s.configure(tl, xs, 48+j, 32, nil)
					time.Sleep(time.Millisecond)
				}
			}
		}()
		time.Sleep(10 * time.Millisecond)
		_ = win.Close()
		close(stop)
		wg.Wait()
		s.close()
	}
}

// TestDebugLogsOutgoingRequests verifies that BROWSER_WAYLAND_DEBUG logs
// outgoing requests as well as incoming events.
func TestDebugLogsOutgoingRequests(t *testing.T) {
	t.Setenv("BROWSER_WAYLAND_DEBUG", "1")
	s := newFakeServer(t, nil)
	win := openFake(t, s, 48, 32)
	var mu sync.Mutex
	var lines []string
	win.c.setLogf(func(format string, args ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(format, args...))
		mu.Unlock()
	})
	win.SetTitle("debug-title")
	if err := win.WritePrimary("hello"); err != nil {
		t.Fatal(err)
	}
	if err := win.c.roundtrip(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	joined := ""
	for _, l := range lines {
		joined += l + "\n"
	}
	mu.Unlock()
	for _, want := range []string{
		"-> xdg_toplevel@",
		".set_title \"debug-title\"",
		"-> zwp_primary_selection_device_manager_v1@",
		".create_source new@",
		".set_selection obj@",
		"<- wl_callback@",
		".done ",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("debug log missing %q:\n%s", want, joined)
		}
	}
}

// TestProtocolErrorTraceAndClose checks that a compositor protocol error
// is logged once (not twice), includes a privacy-safe recent wire trace
// (omitting strings and masking wl_keyboard.key keycodes) even without
// BROWSER_WAYLAND_DEBUG, and is returned by Window.Close so callers know
// the window exited abnormally.
func TestProtocolErrorTraceAndClose(t *testing.T) {
	s := newFakeServer(t, nil)
	win, err := OpenDisplay(s.path, "secret-title", 48, 32)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var lines []string
	win.c.setLogf(func(format string, args ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(format, args...))
		mu.Unlock()
	})
	win.SetTitle("private-page-title")
	if err := win.WritePrimary("private-selection-text"); err != nil {
		t.Fatal(err)
	}
	// Send a keyboard key event with a distinctive evdev keycode (42 = Shift/secret)
	// and verify the keycode is masked in the fatal wire trace.
	kb := s.object("wl_keyboard")
	s.send(newMsg(kb, 3).u32(s.nextSerial()).u32(1234).u32(424242).u32(1))
	if err := win.c.roundtrip(); err != nil {
		t.Fatal(err)
	}

	// Simulate a fatal protocol error from the compositor.
	s.postError(1, 0, "invalid object 35")
	if !waitClosed(win, 2*time.Second) {
		t.Fatal("window did not close after protocol error")
	}
	closeErr := win.Close()
	if closeErr == nil {
		t.Fatal("Window.Close returned nil after protocol error")
	}
	pe, ok := closeErr.(*ProtocolError)
	if !ok || pe.Object != 1 || pe.Code != 0 || pe.Message != "invalid object 35" {
		t.Fatalf("Window.Close error = %T %v, want ProtocolError(1, 0, invalid object 35)", closeErr, closeErr)
	}
	// A second Close returns nil.
	if err := win.Close(); err != nil {
		t.Fatalf("second Close = %v, want nil", err)
	}

	mu.Lock()
	defer mu.Unlock()
	errCount := 0
	hasTrace := false
	for _, l := range lines {
		if strings.Contains(l, "protocol error on object 1, code 0: invalid object 35") {
			errCount++
		}
		if strings.Contains(l, "recent wire trace") && strings.Contains(l, "-> zwp_primary_selection_device_v1@") {
			hasTrace = true
		}
		if strings.Contains(l, "private-page-title") || strings.Contains(l, "private-selection-text") {
			t.Errorf("protocol error trace leaked private string: %s", l)
		}
		if strings.Contains(l, "424242") {
			t.Errorf("protocol error trace leaked raw wl_keyboard.key keycode: %s", l)
		}
	}
	if errCount != 1 {
		t.Errorf("protocol error logged %d times, want 1:\n%v", errCount, lines)
	}
	if !hasTrace {
		t.Errorf("protocol error log missing recent wire trace:\n%v", lines)
	}
}

// TestRollbackObjectAfterUnsolicitedDeleteID verifies that rollbackObjectLocked
// does not duplicate a free ID or corrupt nextID if a hostile compositor sent an
// unsolicited wl_display.delete_id before rollback ran.
func TestRollbackObjectAfterUnsolicitedDeleteID(t *testing.T) {
	c := newConn(nil)
	c.mu.Lock()
	c.free = []uint32{7}
	o, fromFree, err := c.allocObjectLocked(ifCallback, 1, nil)
	if err != nil || !fromFree || o.id != 7 {
		c.mu.Unlock()
		t.Fatalf("alloc from free = (%v, %v, %v), want id 7 fromFree", o, fromFree, err)
	}
	c.mu.Unlock()

	// Hostile unsolicited delete_id(7) removes 7 from c.objs and pushes 7 to c.free.
	c.handleDisplay(1, []arg{{u: 7}})

	c.mu.Lock()
	c.rollbackObjectLocked(o, fromFree)
	freeCopy := append([]uint32(nil), c.free...)
	c.mu.Unlock()
	if len(freeCopy) != 1 || freeCopy[0] != 7 {
		t.Fatalf("c.free after rollback = %v, want [7] (no duplicate)", freeCopy)
	}

	// Same check for a freshly incremented ID (fromFree == false).
	c.mu.Lock()
	c.free = nil
	c.nextID = 10
	o2, fromFree2, err := c.allocObjectLocked(ifCallback, 1, nil)
	if err != nil || fromFree2 || o2.id != 10 || c.nextID != 11 {
		c.mu.Unlock()
		t.Fatalf("alloc fresh = (%v, %v, %v, next=%d)", o2, fromFree2, err, c.nextID)
	}
	c.mu.Unlock()

	c.handleDisplay(1, []arg{{u: 10}})
	c.mu.Lock()
	c.rollbackObjectLocked(o2, fromFree2)
	nextID := c.nextID
	freeCopy2 := append([]uint32(nil), c.free...)
	c.mu.Unlock()
	if nextID != 11 || len(freeCopy2) != 1 || freeCopy2[0] != 10 {
		t.Fatalf("fresh rollback corrupted state: nextID=%d free=%v, want nextID=11 free=[10]", nextID, freeCopy2)
	}
}

// TestWireTraceBoundsOverflowGuard checks that hostile 32-bit string/array
// lengths near 0x7fffffff cannot overflow padding math in extractWireWords or
// formatWireArgs.
func TestWireTraceBoundsOverflowGuard(t *testing.T) {
	for _, badLen := range []uint32{0x7ffffffd, 0x7ffffffe, 0x7fffffff, 0xffffffff} {
		body := make([]byte, 8)
		ne.PutUint32(body[0:4], badLen)
		ne.PutUint32(body[4:8], 0xdeadbeef)
		n, _ := extractWireWords(body, "su")
		if n != 0 {
			t.Fatalf("extractWireWords(0x%x) read %d words past bad length", badLen, n)
		}
		s := formatWireArgs(body, "su", nil)
		if s != "" {
			t.Fatalf("formatWireArgs(0x%x) = %q, want empty", badLen, s)
		}
	}
}
