package x11

import (
	"bytes"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"browser/internal/fuzzcheck"
)

// FuzzSmallParsers covers the small parsers of server- and
// environment-supplied data: .Xauthority files, $DISPLAY, the
// RESOURCE_MANAGER Xft.dpi value and selection text.
func FuzzSmallParsers(f *testing.F) {
	xa := append(xauthRecord(familyLocal, "host", "0", "MIT-MAGIC-COOKIE-1", bytes.Repeat([]byte{7}, 16)),
		xauthRecord(familyWild, "", "", "MIT-MAGIC-COOKIE-1", []byte{1, 2})...)
	f.Add(byte(0), xa, ":0")
	f.Add(byte(0), []byte{0xff, 0xff, 0xff, 0xff}, "host:0")
	f.Add(byte(1), []byte("Xft.dpi:\t144\nXft.dpi: 1e400\n  Xft.dpi :  96.5  \n"), "")
	f.Add(byte(2), []byte("caf\xe9 \xff\xfe"), "")
	f.Add(byte(3), []byte("\xc3\xa9\xed\xa0\x80"), "")
	f.Add(byte(4), []byte{}, "tcp/[::1]:10.2")
	f.Add(byte(4), []byte{}, "/tmp/launch-x/org.xquartz:0")
	f.Fuzz(func(t *testing.T, which byte, data []byte, display string) {
		fuzzcheck.Run(t, func() {
			switch which % 5 {
			case 0:
				es, _ := readXauthority(bytes.NewReader(data))
				if len(es) > 4096 {
					t.Fatalf("%d xauth entries", len(es))
				}
				for _, fam := range []uint16{familyLocal, familyInternet, familyInternet6, familyWild} {
					findAuth(es, fam, []byte(display), display)
				}
			case 1:
				if dpi, ok := parseXftDPI(data); ok && (dpi <= 0 || dpi > 10000) {
					t.Fatalf("dpi %v", dpi)
				}
				if s := clampScale(float64(len(data)) / 7); s <= 0 {
					t.Fatalf("scale %v", s)
				}
			case 2, 3:
				typ := uint32(atomString)
				if which%5 == 3 {
					typ = 0
				}
				if s := decodeSelText(typ, data); !utf8.ValidString(s) {
					t.Fatalf("invalid UTF-8 selection text %q", s)
				}
			case 4:
				if _, _, num, screen, err := parseDisplay(display); err == nil && (screen < 0 || num == "") {
					t.Fatalf("parseDisplay(%q): num %q screen %d", display, num, screen)
				}
			}
		}, which, data, display)
	})
}

// FuzzParseKeymap feeds GetKeyboardMapping / GetModifierMapping replies
// to the keymap builder and looks up every key in every state.
func FuzzParseKeymap(f *testing.F) {
	kd := make([]byte, 32+4*2*4)
	kd[1] = 2
	for i, s := range []uint32{ksShiftL, 0, ksNumLock, 0, ksISOLevel3Shift, ksModeSwitch, ksAltL, ksMetaL} {
		le.PutUint32(kd[32+4*i:], s)
	}
	md := make([]byte, 32+8)
	md[1] = 1
	md[32+0], md[32+1], md[32+3], md[32+4], md[32+7] = 8, 9, 11, 9, 10
	f.Add(byte(8), byte(4), kd, md)
	kd2 := append([]byte(nil), kd...)
	kd2[1] = 50
	md2 := append([]byte(nil), md...)
	md2[1] = 255
	f.Add(byte(0), byte(255), kd2, md2)
	f.Fuzz(func(t *testing.T, min, count byte, kdata, mdata []byte) {
		fuzzcheck.Run(t, func() {
			km, err := parseKeymap(min, int(count), kdata, mdata)
			if err != nil {
				return
			}
			if len(km.syms) > len(kdata) {
				t.Fatalf("%d keysyms from %d bytes", len(km.syms), len(kdata))
			}
			for kc := 0; kc < 256; kc++ {
				for _, st := range []uint16{0, stShift, stLock, stControl, stMod1, 1 << 4, 1 << 7, 0x2000, 0xffff} {
					km.lookup(byte(kc), st)
				}
				for col := 0; col < km.per+2; col++ {
					km.sym(byte(kc), col)
				}
			}
			km.mods(0xffff)
		}, min, count, kdata, mdata)
	})
}

// fuzzWinID is the window id of the test window (see reviewWindow).
const fuzzWinID = 0x200001

// fuzzEvent builds a 32-byte event aimed at the test window.
func fuzzEvent(code byte, detail byte, words ...uint32) []byte {
	ev := make([]byte, 32)
	ev[0], ev[1] = code, detail
	for i, w := range words {
		if 4+4*i+4 <= 32 {
			le.PutUint32(ev[4+4*i:], w)
		}
	}
	return ev
}

// FuzzServerStream plays an arbitrary byte stream as the X server's side
// of an established connection (events, replies and errors) into a window
// and drains the decoded events.
func FuzzServerStream(f *testing.F) {
	old := replyTimeout
	replyTimeout = 300 * time.Millisecond
	f.Cleanup(func() { replyTimeout = old })
	os.Setenv("BROWSER_X11_QUIET", "1")
	f.Cleanup(func() { os.Unsetenv("BROWSER_X11_QUIET") })

	cat := func(evs ...[]byte) []byte { return bytes.Join(evs, nil) }
	key := fuzzEvent(evKeyPress, 38, 1000, 0x100, fuzzWinID, 0, 0x000a000a, 0x00050005)
	rel := fuzzEvent(evKeyRelease, 38, 1000, 0x100, fuzzWinID, 0, 0x000a000a, 0x00050005)
	f.Add(cat(key, rel, key))
	f.Add(cat(fuzzEvent(evButtonPress, 4, 1, 0x100, fuzzWinID), fuzzEvent(evMotionNotify, 0, 2, 0x100, fuzzWinID),
		fuzzEvent(evButtonRelease, 1, 3, 0x100, fuzzWinID), fuzzEvent(evEnterNotify, 0, 4, 0x100, fuzzWinID)))
	f.Add(cat(fuzzEvent(evConfigureNotify, 0, fuzzWinID, fuzzWinID, 0, 0x00100010, 0x7fff7fff),
		fuzzEvent(evExpose, 0, fuzzWinID, 0, 0xffffffff), fuzzEvent(evFocusIn, 0, fuzzWinID), fuzzEvent(evMapNotify, 0, fuzzWinID, fuzzWinID)))
	f.Add(cat(fuzzEvent(evClientMessage, 32, fuzzWinID, 300, 302, 77), fuzzEvent(evClientMessage, 32, fuzzWinID, 300, 301)))
	f.Add(cat(fuzzEvent(evSelectionRequest, 0, 5, 0x900001, fuzzWinID, 310, 311, 320), fuzzEvent(evSelectionRequest, 0, 5, 0x900001, fuzzWinID, 310, atomString, 0),
		fuzzEvent(evSelectionClear, 0, 6, fuzzWinID, 310), fuzzEvent(evPropertyNotify, 0, 0x900001, 320, 7, 1<<8)))
	f.Add(cat(fuzzEvent(evMappingNotify, 0, 1<<8|1), fuzzEvent(evSelectionNotify, 0, 8, fuzzWinID, 310, 305, 320)))
	gen := fuzzEvent(evGenericEvent, 0, 3)
	f.Add(cat(gen, make([]byte, 12), fuzzEvent(0, 3, 1), fuzzEvent(1, 0, 2, 0x1000), make([]byte, 64)))
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			cli, srv := net.Pipe()
			srvDone := make(chan struct{})
			go func() {
				defer close(srvDone)
				defer srv.Close()
				hdr := make([]byte, 12)
				if _, err := io.ReadFull(srv, hdr); err != nil {
					return
				}
				body := buildSetup()
				for len(body)%4 != 0 {
					body = append(body, 0)
				}
				reply := []byte{1, 0, 11, 0, 0, 0, 0, 0}
				le.PutUint16(reply[6:], uint16(len(body)/4))
				if _, err := srv.Write(append(reply, body...)); err != nil {
					return
				}
				go io.Copy(io.Discard, srv) // requests are ignored
				srv.Write(data)
			}()
			c, err := newConn(cli, "", nil, 0)
			if err != nil {
				t.Fatalf("setup: %v", err)
			}
			w := reviewWindow(c, reviewPixfmt(t, 24, 32, 32))
			w.clip.mu.Lock()
			w.clip.owned, w.clip.text = true, strings.Repeat("clip ", 100)
			w.clip.mu.Unlock()
			for range w.Events() {
			}
			w.Close()
			<-srvDone
		}, data)
	})
}
