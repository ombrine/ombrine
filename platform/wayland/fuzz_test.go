//go:build linux

package wayland

import (
	"os"
	"strings"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
)

// lenientTB keeps the fake compositor's complaints about the client (it
// does not model every object a hostile event stream can conjure) from
// failing a fuzz iteration; the connection just ends.
type lenientTB struct{ testing.TB }

func (lenientTB) Errorf(string, ...any) {}

// fuzzIfaces maps a message's object selector to a live object of the
// fake compositor; selectors past the table name server-created ids.
var fuzzIfaces = []string{"wl_display", "wl_registry", "wl_surface", "xdg_wm_base", "xdg_surface", "xdg_toplevel",
	"wl_seat", "wl_pointer", "wl_keyboard", "wl_output", "wl_data_device", "zwp_primary_selection_device_v1",
	"zxdg_toplevel_decoration_v1", "wl_shm", "wl_buffer", "wl_callback"}

// fuzzRef in a message body is replaced by the id of the object named by
// its low 5 bits (same table as the selector).
const fuzzRef = 0xEEEEEE00

// fuzzMsg encodes one seed message: selector, opcode, body words.
func fuzzMsg(sel, op byte, words ...uint32) []byte {
	b := []byte{sel, op, byte(4 * len(words))}
	for _, w := range words {
		b = ne.AppendUint32(b, w)
	}
	return b
}

// FuzzCompositor connects a real Window to the fake compositor and then
// sends it a stream of events built from the input: each message is
// [object selector][opcode][body length][body]. The client must neither
// crash, hang nor panic in an event handler.
func FuzzCompositor(f *testing.F) {
	os.Setenv("BROWSER_WAYLAND_QUIET", "1")
	f.Cleanup(func() { os.Unsetenv("BROWSER_WAYLAND_QUIET") })
	ref := func(sel uint32) uint32 { return fuzzRef | sel }
	cat := func(ms ...[]byte) []byte {
		var b []byte
		for _, m := range ms {
			b = append(b, m...)
		}
		return b
	}
	// Pointer: enter, motion, button, axis, frame, leave.
	f.Add(cat(fuzzMsg(7, 0, 1, ref(2), 10<<8, 10<<8), fuzzMsg(7, 2, 5, 20<<8, 30<<8), fuzzMsg(7, 3, 2, 6, 0x110, 1),
		fuzzMsg(7, 4, 7, 0, 15<<8), fuzzMsg(7, 5), fuzzMsg(7, 3, 3, 8, 0x111, 0), fuzzMsg(7, 1, 4, ref(2))))
	// Keyboard: enter, modifiers, key down/up, repeat info, leave.
	f.Add(cat(fuzzMsg(8, 1, 1, ref(2), 0), fuzzMsg(8, 4, 2, 1, 0, 0, 0), fuzzMsg(8, 3, 3, 100, 30, 1),
		fuzzMsg(8, 3, 4, 101, 30, 0), fuzzMsg(8, 5, 25, 600), fuzzMsg(8, 3, 5, 102, 0xffffffff, 1), fuzzMsg(8, 2, 6, ref(2))))
	// Configure / scale / output.
	f.Add(cat(fuzzMsg(5, 0, 300, 200, 8, 1, 0, 0, 0), fuzzMsg(4, 0, 9), fuzzMsg(9, 3, 2), fuzzMsg(9, 2),
		fuzzMsg(2, 0, ref(9)), fuzzMsg(2, 2, 3), fuzzMsg(5, 1), fuzzMsg(3, 0, 77), fuzzMsg(12, 0, 2)))
	// Selection offers: new offer, mime types, selection, then a fresh one.
	f.Add(cat(fuzzMsg(10, 0, 0xff000000), fuzzMsg(16, 0, 11, 0x74786574, 0x6c702f74, 0x006e6961), fuzzMsg(10, 5, 0xff000000),
		fuzzMsg(10, 5, 0), fuzzMsg(10, 0, 0xff000001), fuzzMsg(17, 0, 4, 0x00797a78)))
	// Registry churn and display errors.
	f.Add(cat(fuzzMsg(1, 0, 99, 8, 0x735f6c77, 0x00746165, 3), fuzzMsg(1, 1, 4), fuzzMsg(1, 1, 99), fuzzMsg(0, 1, ref(15)), fuzzMsg(6, 0, 7), fuzzMsg(6, 1, 4, 0x00783e78)))
	f.Fuzz(func(t *testing.T, data []byte) {
		// Window.Close waits up to 2s for a roundtrip a wedged (fuzzed)
		// compositor never answers: that bounded wait is by design.
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{Slow: 7 * time.Second}, func() {
			s := newFakeServer(lenientTB{t}, nil)
			defer s.close()
			win, err := OpenDisplay(s.path, "fuzz", 20, 20)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			ids := make([]uint32, 32)
			for i := range ids {
				if i < len(fuzzIfaces) {
					if ids[i] = s.object(fuzzIfaces[i]); ids[i] == 0 {
						ids[i] = 0x7fffffff // no such object: dropped by the client
					}
				} else {
					ids[i] = serverIDBase + uint32(i-len(fuzzIfaces))
				}
			}
			var stream []byte
			data := data
			for len(data) >= 3 && len(stream) < 64<<10 {
				obj, op, n := ids[data[0]%32], uint16(data[1]%16), int(data[2]%128)
				data = data[3:]
				n = min(n, len(data))
				body := append([]byte(nil), data[:n]...)
				data = data[n:]
				for k := 0; k+4 <= len(body); k += 4 {
					if w := ne.Uint32(body[k:]); w&^0xff == fuzzRef {
						ne.PutUint32(body[k:], ids[w&0x1f])
					}
				}
				stream = append(stream, raw(obj, op, body)...)
			}
			if len(stream) > 0 {
				s.sendRaw(stream)
			}
			// The client has handled every event once a roundtrip completes
			// (or the connection is gone).
			rt := make(chan error, 1)
			go func() { rt <- win.c.roundtrip() }()
			rtDone := false
			select {
			case <-rt:
				rtDone = true
			case <-s.done:
			case <-win.c.done:
			}
			if err := win.c.closeError(); err != nil && strings.Contains(err.Error(), "internal error") {
				t.Fatalf("event handler panicked: %v", err)
			}
			win.Close()
			if !rtDone {
				<-rt
			}
		}, data)
	})
}
