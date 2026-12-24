//go:build unix

package x11

import (
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// TestSelectionRequestRejectsSelfAndRoot verifies that a SelectionRequest
// targeting our own window (w.id) or the root window is refused, so an X11
// peer cannot wipe our event mask via INCR or overwrite our properties.
func TestSelectionRequestRejectsSelfAndRoot(t *testing.T) {
	for _, tc := range []struct {
		name      string
		requestor uint32
	}{
		{"self", 0x200001},
		{"root", 0x100}, // buildSetup() root window ID
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var touchedProp, touchedAttr bool
			var gotNotifyProp uint32
			done := make(chan struct{})
			c, err := fakeServer(t, func(srv net.Conn) {
				ev := make([]byte, 32)
				ev[0] = evSelectionRequest
				le.PutUint32(ev[8:], 0x200001)      // owner = w.id
				le.PutUint32(ev[12:], tc.requestor) // malicious requestor
				le.PutUint32(ev[16:], 310)          // CLIPBOARD
				le.PutUint32(ev[20:], 305)          // UTF8_STRING
				le.PutUint32(ev[24:], 500)          // prop
				time.Sleep(30 * time.Millisecond)
				srv.Write(ev)

				seq := 0
				for {
					b, err := readReq(srv)
					if err != nil {
						return
					}
					seq++
					switch b[0] {
					case opChangeWindowAttributes:
						if le.Uint32(b[4:]) == tc.requestor {
							mu.Lock()
							touchedAttr = true
							mu.Unlock()
						}
					case opChangeProperty:
						if le.Uint32(b[4:]) == tc.requestor {
							mu.Lock()
							touchedProp = true
							mu.Unlock()
						}
					case opSendEvent:
						if len(b) >= 44 && b[12] == evSelectionNotify {
							mu.Lock()
							gotNotifyProp = le.Uint32(b[12+20:])
							mu.Unlock()
							select {
							case <-done:
							default:
								close(done)
							}
						}
					case opGetInputFocus:
						replyFocus(srv, seq)
					}
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			w := reviewWindow(c, reviewPixfmt(t, 24, 32, 32))
			t.Cleanup(func() { c.close(); <-w.done })
			w.clip.mu.Lock()
			w.clip.owned = true
			w.clip.text = strings.Repeat("A", 300000)
			w.clip.mu.Unlock()

			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for SelectionNotify")
			}
			mu.Lock()
			defer mu.Unlock()
			if touchedAttr {
				t.Errorf("ChangeWindowAttributes sent to %s window", tc.name)
			}
			if touchedProp {
				t.Errorf("ChangeProperty sent to %s window", tc.name)
			}
			if gotNotifyProp != atomNone {
				t.Errorf("SelectionNotify property = %d, want None (0)", gotNotifyProp)
			}
		})
	}
}

// TestConfigureNotifyDimensionCap verifies that huge ConfigureNotify
// dimensions (up to 65535x65535) are clamped to safe bounds.
func TestConfigureNotifyDimensionCap(t *testing.T) {
	c, err := fakeServer(t, func(srv net.Conn) {
		ev := make([]byte, 32)
		ev[0] = evConfigureNotify
		le.PutUint32(ev[8:], 0x200001)
		le.PutUint16(ev[20:], 65535)
		le.PutUint16(ev[22:], 65535)
		time.Sleep(20 * time.Millisecond)
		srv.Write(ev)
		for {
			if _, err := readReq(srv); err != nil {
				return
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	w := reviewWindow(c, reviewPixfmt(t, 24, 32, 32))
	t.Cleanup(func() { c.close(); <-w.done })
	select {
	case e := <-w.events:
		re, ok := e.(ptypes.ResizeEvent)
		if !ok {
			t.Fatalf("got event %T, want ResizeEvent", e)
		}
		if re.W > 16384 || re.H > 16384 || int64(re.W)*int64(re.H) > 64<<20 {
			t.Fatalf("unclamped ResizeEvent %dx%d", re.W, re.H)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ResizeEvent")
	}
}

// TestIncrReadTrickleTimeout verifies that an INCR sender trickling 1-byte
// chunks faster than selectionTimeout cannot hang readIncr indefinitely.
func TestIncrReadTrickleTimeout(t *testing.T) {
	oldSel := selectionTimeout
	selectionTimeout = 40 * time.Millisecond
	defer func() { selectionTimeout = oldSel }()

	c, err := fakeServer(t, func(srv net.Conn) {
		var wmu sync.Mutex
		write := func(b []byte) { wmu.Lock(); srv.Write(b); wmu.Unlock() }
		notify := func() {
			ev := make([]byte, 32)
			ev[0] = evPropertyNotify
			le.PutUint32(ev[4:], 0x200001)
			le.PutUint32(ev[8:], 320)
			write(ev)
		}
		seq, step := 0, 0
		for {
			b, err := readReq(srv)
			if err != nil {
				return
			}
			seq++
			switch b[0] {
			case opConvertSelection:
				notify()
				ev := make([]byte, 32)
				ev[0] = evSelectionNotify
				copy(ev[8:], b[4:20])
				write(ev)
			case opGetProperty:
				var typ uint32
				var val []byte
				format := byte(8)
				if step == 0 {
					typ, format, val = 313, 32, u32list(100000)
				} else {
					time.Sleep(10 * time.Millisecond) // faster than selectionTimeout!
					typ, val = 305, []byte("x")
				}
				step++
				r := make([]byte, 32+len(val)+pad4(len(val)))
				r[0], r[1] = 1, format
				le.PutUint16(r[2:], uint16(seq))
				le.PutUint32(r[4:], uint32((len(r)-32)/4))
				le.PutUint32(r[8:], typ)
				le.PutUint32(r[16:], uint32(len(val)/int(format/8)))
				copy(r[32:], val)
				write(r)
				notify()
			case opGetInputFocus:
				replyFocus(srv, seq)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	w := incrWindow(t, c)
	done := make(chan error, 1)
	go func() {
		_, err := w.ReadClipboard()
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("trickle INCR unexpectedly succeeded")
		}
	case <-time.After(800 * time.Millisecond):
		c.close()
		<-done
		t.Fatal("trickle INCR hung past overall deadline")
	}
}
