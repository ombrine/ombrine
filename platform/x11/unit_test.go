package x11

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/platform/internal/ptypes"
)

func TestParseDisplay(t *testing.T) {
	for _, tc := range []struct {
		in, proto, host, num string
		screen               int
		bad                  bool
	}{
		{in: ":0", num: "0"},
		{in: ":91.1", num: "91", screen: 1},
		{in: "unix:3", host: "unix", num: "3"},
		{in: "localhost:10.0", host: "localhost", num: "10"},
		{in: "tcp/example.org:2", proto: "tcp", host: "example.org", num: "2"},
		{in: "[::1]:5", host: "::1", num: "5"},
		{in: "/tmp/launch-x/org.xquartz:0", host: "/tmp/launch-x/org.xquartz", num: "0"},
		{in: "", bad: true},
		{in: "foo", bad: true},
		{in: ":x", bad: true},
		{in: ":1.x", bad: true},
		{in: ":-1", bad: true},
	} {
		proto, host, num, screen, err := parseDisplay(tc.in)
		if tc.bad {
			if err == nil {
				t.Errorf("%q: expected error", tc.in)
			}
			continue
		}
		if err != nil || proto != tc.proto || host != tc.host || num != tc.num || screen != tc.screen {
			t.Errorf("%q: got %q %q %q %d %v", tc.in, proto, host, num, screen, err)
		}
	}
}

func xauthRecord(fam uint16, addr, num, name string, data []byte) []byte {
	var b bytes.Buffer
	binary.Write(&b, binary.BigEndian, fam)
	for _, f := range [][]byte{[]byte(addr), []byte(num), []byte(name), data} {
		binary.Write(&b, binary.BigEndian, uint16(len(f)))
		b.Write(f)
	}
	return b.Bytes()
}

func TestXauthority(t *testing.T) {
	var file []byte
	file = append(file, xauthRecord(familyLocal, "otherhost", "0", "MIT-MAGIC-COOKIE-1", []byte("AAAA"))...)
	file = append(file, xauthRecord(familyLocal, "myhost", "1", "MIT-MAGIC-COOKIE-1", []byte("BBBB"))...)
	file = append(file, xauthRecord(familyLocal, "myhost", "0", "XDM-AUTHORIZATION-1", []byte("XXXX"))...)
	file = append(file, xauthRecord(familyLocal, "myhost", "0", "MIT-MAGIC-COOKIE-1", []byte("CCCC"))...)
	file = append(file, xauthRecord(familyWild, "", "", "MIT-MAGIC-COOKIE-1", []byte("WILD"))...)
	file = append(file, xauthRecord(familyInternet, "\x0a\x00\x00\x01", "7", "MIT-MAGIC-COOKIE-1", []byte("IPV4"))...)
	file = append(file, 0x01) // truncated garbage
	entries, err := readXauthority(bytes.NewReader(file))
	if err == nil || len(entries) != 6 {
		t.Fatalf("entries=%d err=%v", len(entries), err)
	}
	check := func(fam uint16, addr, num, want string) {
		_, d := findAuth(entries, fam, []byte(addr), num)
		if string(d) != want {
			t.Errorf("auth(%d,%q,%q)=%q want %q", fam, addr, num, d, want)
		}
	}
	check(familyLocal, "myhost", "0", "CCCC")
	check(familyLocal, "myhost", "1", "BBBB")
	check(familyLocal, "myhost", "5", "WILD")
	check(familyInternet, "\x0a\x00\x00\x01", "7", "IPV4")
	// Hostile: huge length fields are bounded by the file size.
	readXauthority(bytes.NewReader([]byte{0, 0, 0xff, 0xff, 1, 2, 3}))
}

// fakeKeymap builds a keymap like Xvfb's: per=7 with level3 columns.
func fakeKeymap() *keymap {
	per := 7
	km := &keymap{minKeycode: 8, count: 248, per: per, syms: make([]uint32, 248*per)}
	set := func(kc int, syms ...uint32) {
		copy(km.syms[(kc-8)*per:], syms)
	}
	set(38, 'a', 'A', 'a', 'A', 0xe6, 0xc6)   // a A æ Æ
	set(10, '1', '!', '1', '!', 0xb9, 0xa1)   // 1 ! ¹ ¡
	set(26, 'e', 'E', 'e', 'E', 0x20ac, 0xa2) // e E € ¢ (EuroSign keysym 0x20ac)
	set(87, 0xff9c, 0xffb1)                   // KP_End KP_1
	set(24, 0x6d1, 0x6f1)                     // Cyrillic ya / YA
	set(25, 0x7e1)                            // Greek alpha (single, alphabetic)
	set(50, ksShiftL)
	set(66, ksCapsLock)
	set(77, ksNumLock)
	set(92, ksISOLevel3Shift)
	set(64, ksAltL, ksMetaL)
	set(133, ksSuperL)
	km.lockIsCaps = true
	km.numLockMask = 1 << 4 // Mod2
	km.level3Mask = 1 << 7  // Mod5
	km.altMask = stMod1     // Mod1
	km.metaMask = 1 << 6    // Mod4
	return km
}

func TestKeymapLookup(t *testing.T) {
	km := fakeKeymap()
	const mod2, mod5 = 1 << 4, 1 << 7
	for _, tc := range []struct {
		kc    byte
		state uint16
		want  uint32
	}{
		{38, 0, 'a'},
		{38, stShift, 'A'},
		{38, stLock, 'A'},
		{38, stShift | stLock, 'A'}, // caps + shift on a letter: K2 uppercased stays 'A'
		{10, stLock, '1'},           // caps lock does not shift digits
		{10, stShift, '!'},
		{10, mod5, 0xb9},
		{38, mod5, 0xe6},
		{38, mod5 | stShift, 0xc6},
		{26, mod5, 0x20ac},
		{87, 0, 0xff9c},
		{87, mod2, 0xffb1},
		{87, mod2 | stShift, 0xff9c},
		{24, stShift, 0x6f1},
		{24, stLock, 0x6f1},
		{25, 0, 0x7e1},
		{25, stShift, 0x7c1}, // Greek ALPHA via case conversion
		{25, stLock, 0x7c1},
		{200, 0, 0},
	} {
		if got := km.lookup(tc.kc, tc.state); got != tc.want {
			t.Errorf("lookup(%d, %#x) = %#x want %#x", tc.kc, tc.state, got, tc.want)
		}
	}
	m := km.mods(stShift | stControl | stMod1 | 1<<6 | mod5 | stLock | mod2)
	want := ptypes.ModShift | ptypes.ModCtrl | ptypes.ModAlt | ptypes.ModMeta | ptypes.ModAltGraph | ptypes.ModCapsLock | ptypes.ModNumLock
	if m != want {
		t.Errorf("mods = %v want %v", m, want)
	}
}

func TestParseKeymapRoles(t *testing.T) {
	// GetKeyboardMapping reply: per=2, keycodes 8..11.
	kd := make([]byte, 32+4*2*4)
	kd[1] = 2
	syms := []uint32{ksShiftL, 0, ksNumLock, 0, ksISOLevel3Shift, 0, ksAltL, ksMetaL}
	for i, s := range syms {
		le.PutUint32(kd[32+4*i:], s)
	}
	// GetModifierMapping reply: 1 keycode per modifier.
	md := make([]byte, 32+8)
	md[1] = 1
	md[32+0] = 8  // shift
	md[32+3] = 11 // mod1: Alt/Meta
	md[32+4] = 9  // mod2: NumLock
	md[32+7] = 10 // mod5: Level3
	km, err := parseKeymap(8, 4, kd, md)
	if err != nil {
		t.Fatal(err)
	}
	if km.numLockMask != 1<<4 || km.level3Mask != 1<<7 || km.altMask != stMod1 || km.metaMask != 0 {
		t.Errorf("roles: num=%#x l3=%#x alt=%#x meta=%#x", km.numLockMask, km.level3Mask, km.altMask, km.metaMask)
	}
	// Hostile replies.
	if _, err := parseKeymap(8, 4, kd[:10], md); err == nil {
		t.Error("short reply accepted")
	}
	kd[1] = 0
	if _, err := parseKeymap(8, 4, kd, md); err == nil {
		t.Error("per=0 accepted")
	}
	kd[1] = 50 // claims more data than present: truncated, no panic
	if _, err := parseKeymap(8, 4, kd, md); err != nil {
		t.Error(err)
	}
	md[1] = 255
	parseKeymap(8, 4, kd, md)
}

func TestKeysymText(t *testing.T) {
	for _, tc := range []struct {
		ks        uint32
		key       string
		printable bool
	}{
		{'a', "a", true},
		{' ', " ", true},
		{0xe9, "é", true},
		{0x1a1, "Ą", true},
		{0x6c1, "а", true},
		{0x7e1, "α", true},
		{0x20ac, "€", true},
		{0x100263a, "☺", true},
		{0x0101f600, "😀", true},
		{0xff0d, "Enter", false},
		{0xff08, "Backspace", false},
		{0xff51, "ArrowLeft", false},
		{0xffc2, "F5", false},
		{0xffe0, "F35", false},
		{0xffe1, "Shift", false},
		{0xffeb, "Meta", false},
		{0xfe03, "AltGraph", false},
		{0xfe51, "Dead", false},
		{0xffb5, "5", true}, // KP_5
		{0xffaa, "*", true}, // KP_Multiply
		{0xff95, "Home", false},
		{0x1008ff26, "BrowserBack", false},
		{0x12345678, "Unidentified", false},
		{0x0110ffff + 1, "Unidentified", false},
	} {
		key, p := KeysymKey(tc.ks)
		if key != tc.key || p != tc.printable {
			t.Errorf("KeysymKey(%#x) = %q,%v want %q,%v", tc.ks, key, p, tc.key, tc.printable)
		}
	}
	if RuneToKeysym('é') != 0xe9 || RuneToKeysym('α') != 0x7e1 || RuneToKeysym('☺') != 0x100263a {
		t.Error("RuneToKeysym")
	}
	if KeycodeCode(38) != "KeyA" || KeycodeCode(36) != "Enter" || KeycodeCode(0) != "" {
		t.Error("KeycodeCode")
	}
}

func TestF13ToF24AndCopilotKey(t *testing.T) {
	km := fakeKeymap()
	const mod4 = 1 << 6 // Super / Meta
	for n := 13; n <= 24; n++ {
		kc := byte(191 + (n - 13)) // evdev KEY_F13..KEY_F24 (183..194) + 8
		ks := uint32(0xffca + (n - 13))
		want := "F" + strconv.Itoa(n)
		km.syms[int(kc-km.minKeycode)*km.per] = ks
		gotKS := km.lookup(kc, stShift|mod4)
		if gotKS != ks {
			t.Errorf("%s: lookup(%d, Shift|Mod4) = %#x, want %#x", want, kc, gotKS, ks)
		}
		if key, printable := KeysymKey(gotKS); key != want || printable {
			t.Errorf("%s: KeysymKey(%#x) = %q,%v, want %q,false", want, gotKS, key, printable, want)
		}
		if code := KeycodeCode(kc); code != want {
			t.Errorf("%s: KeycodeCode(%d) = %q, want %q", want, kc, code, want)
		}
	}
	if got := km.mods(stShift | mod4); got != ptypes.ModShift|ptypes.ModMeta {
		t.Errorf("mods(Shift|Mod4) = %v, want Shift+Meta", got)
	}
	// Standard xkeyboard-config inet maps <FK23> (keycode 201) to
	// XF86TouchpadOff (0x1008ffb1); Code must still report "F23".
	km.syms[int(201-km.minKeycode)*km.per] = 0x1008ffb1
	if gotKS := km.lookup(201, stShift|mod4); gotKS != 0x1008ffb1 {
		t.Errorf("XF86TouchpadOff lookup = %#x, want 0x1008ffb1", gotKS)
	}
	if code := KeycodeCode(201); code != "F23" {
		t.Errorf("KeycodeCode(201) = %q, want F23", code)
	}
}

func TestPixfmtRoundTrip(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 7, 3))
	for y := 0; y < 3; y++ {
		for x := 0; x < 7; x++ {
			img.SetRGBA(x, y, color.RGBA{uint8(x * 36), uint8(y * 120), uint8(255 - x*30), 255})
		}
	}
	for _, tc := range []struct {
		name     string
		depth    byte
		bpp      byte
		r, g, b  uint32
		msb      bool
		lossless bool
	}{
		{"bgrx-lsb", 24, 32, 0xff0000, 0xff00, 0xff, false, true},
		{"xrgb-msb", 24, 32, 0xff0000, 0xff00, 0xff, true, true},
		{"argb32", 32, 32, 0xff0000, 0xff00, 0xff, false, true},
		{"rgbx-generic", 24, 32, 0xff, 0xff00, 0xff0000, false, true},
		{"packed24", 24, 24, 0xff0000, 0xff00, 0xff, false, true},
		{"packed24-msb", 24, 24, 0xff0000, 0xff00, 0xff, true, true},
		{"rgb565", 16, 16, 0xf800, 0x07e0, 0x001f, false, false},
		{"rgb555-msb", 15, 16, 0x7c00, 0x03e0, 0x001f, true, false},
	} {
		v := VisualType{Class: visualTrueColor, RedMask: tc.r, GreenMask: tc.g, BlueMask: tc.b}
		pf, err := newPixfmt(tc.depth, v, []Format{{Depth: tc.depth, BitsPerPixel: tc.bpp, ScanlinePad: 32}}, tc.msb)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		data := pf.encode(nil, img, img.Rect)
		if len(data) != pf.stride(7)*3 || pf.stride(7)%4 != 0 {
			t.Fatalf("%s: bad data length %d", tc.name, len(data))
		}
		back, err := pf.decode(data, 7, 3)
		if err != nil {
			t.Fatal(err)
		}
		for y := 0; y < 3; y++ {
			for x := 0; x < 7; x++ {
				a, b := img.RGBAAt(x, y), back.RGBAAt(x, y)
				d := func(p, q uint8) int {
					if p > q {
						return int(p - q)
					}
					return int(q - p)
				}
				tol := 0
				if !tc.lossless {
					tol = 8
				}
				if d(a.R, b.R) > tol || d(a.G, b.G) > tol || d(a.B, b.B) > tol {
					t.Errorf("%s (%d,%d): %v -> %v", tc.name, x, y, a, b)
				}
			}
		}
		if _, err := pf.decode(data[:len(data)-1], 7, 3); err == nil {
			t.Errorf("%s: short data accepted", tc.name)
		}
	}
	if _, err := newPixfmt(8, VisualType{Class: visualTrueColor, RedMask: 0xe0, GreenMask: 0x1c, BlueMask: 3},
		[]Format{{Depth: 8, BitsPerPixel: 8, ScanlinePad: 32}}, false); err == nil {
		t.Error("8bpp accepted")
	}
}

// buildSetup creates a minimal valid setup reply body.
func buildSetup() []byte {
	var b []byte
	b = le.AppendUint32(b, 1)          // release
	b = le.AppendUint32(b, 0x00200000) // id base
	b = le.AppendUint32(b, 0x001fffff) // id mask
	b = le.AppendUint32(b, 0)
	vendor := "Fake"
	b = le.AppendUint16(b, uint16(len(vendor)))
	b = le.AppendUint16(b, 0xffff)
	b = append(b, 1, 1, 0, 0, 32, 32, 8, 255)
	b = append(b, 0, 0, 0, 0)
	b = append(b, vendor...)
	b = append(b, 24, 32, 32, 0, 0, 0, 0, 0) // format
	// screen
	b = le.AppendUint32(b, 0x100) // root
	b = le.AppendUint32(b, 0x20)
	b = le.AppendUint32(b, 0xffffff)
	b = le.AppendUint32(b, 0)
	b = le.AppendUint32(b, 0)
	b = le.AppendUint16(b, 1280)
	b = le.AppendUint16(b, 800)
	b = le.AppendUint16(b, 300)
	b = le.AppendUint16(b, 200)
	b = le.AppendUint32(b, 0x10001)
	b = le.AppendUint32(b, 0x21) // root visual
	b = append(b, 0, 0, 24, 1)
	b = append(b, 24, 0)
	b = le.AppendUint16(b, 1)
	b = append(b, 0, 0, 0, 0)
	b = le.AppendUint32(b, 0x21)
	b = append(b, visualTrueColor, 8)
	b = le.AppendUint16(b, 256)
	b = le.AppendUint32(b, 0xff0000)
	b = le.AppendUint32(b, 0xff00)
	b = le.AppendUint32(b, 0xff)
	b = le.AppendUint32(b, 0)
	return b
}

func TestParseSetup(t *testing.T) {
	b := buildSetup()
	s, err := parseSetup(b)
	if err != nil {
		t.Fatal(err)
	}
	if s.Vendor != "Fake" || len(s.Screens) != 1 || s.Screens[0].RootDepth != 24 ||
		len(s.Screens[0].Depths[0].Visuals) != 1 || s.Formats[0].BitsPerPixel != 32 {
		t.Fatalf("bad parse: %+v", s)
	}
	d, v, root, err := chooseVisual(s, &s.Screens[0])
	if err != nil || d != 24 || v.ID != 0x21 || !root {
		t.Errorf("chooseVisual: %d %v %v %v", d, v, root, err)
	}
	// Every truncation must fail cleanly.
	for i := 0; i < len(b); i++ {
		if _, err := parseSetup(b[:i]); err == nil && i < len(b) {
			t.Errorf("truncated at %d accepted", i)
		}
	}
}

func FuzzParseSetup(f *testing.F) {
	f.Add(buildSetup())
	b := buildSetup()
	f.Add(b[:len(b)-5])
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			s, err := parseSetup(b)
			if err == nil {
				for i := range s.Screens {
					chooseVisual(s, &s.Screens[i])
				}
			}
		}, b)
	})
}

// fakeServer runs a scripted server on one end of a pipe.
func fakeServer(t *testing.T, script func(srv net.Conn)) (*conn, error) {
	cli, srv := net.Pipe()
	go func() {
		defer srv.Close()
		// Read client setup (12 bytes + empty auth).
		hdr := make([]byte, 12)
		if _, err := io.ReadFull(srv, hdr); err != nil {
			return
		}
		n := int(le.Uint16(hdr[6:])) + int(le.Uint16(hdr[8:]))
		io.ReadFull(srv, make([]byte, n+pad4(int(le.Uint16(hdr[6:])))+pad4(int(le.Uint16(hdr[8:])))))
		body := buildSetup()
		for len(body)%4 != 0 {
			body = append(body, 0)
		}
		reply := []byte{1, 0, 11, 0, 0, 0, 0, 0}
		le.PutUint16(reply[6:], uint16(len(body)/4))
		srv.Write(append(reply, body...))
		script(srv)
	}()
	c, err := newConn(cli, "", nil, 0)
	if c != nil {
		c.logf = t.Logf
	}
	return c, err
}

func readReq(srv net.Conn) ([]byte, error) {
	h := make([]byte, 4)
	if _, err := io.ReadFull(srv, h); err != nil {
		return nil, err
	}
	n := int(le.Uint16(h[2:])) * 4
	if n == 0 { // big request
		ext := make([]byte, 4)
		io.ReadFull(srv, ext)
		n = int(le.Uint32(ext)) * 4
		n -= 4
	}
	rest := make([]byte, n-4)
	_, err := io.ReadFull(srv, rest)
	return append(h, rest...), err
}

func TestHostileServer(t *testing.T) {
	// 1. Reply claiming 2^32*4 bytes: must not allocate; the cookie fails
	//    and the connection dies when the data never comes.
	c, err := fakeServer(t, func(srv net.Conn) {
		readReq(srv)
		r := make([]byte, 32)
		r[0] = 1
		le.PutUint16(r[2:], 1)
		le.PutUint32(r[4:], 0xffffffff)
		srv.Write(r)
		srv.Write(make([]byte, 100))
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.roundTrip(newReq(opGetInputFocus, 0, 0)); err == nil {
		t.Error("expected error for huge reply")
	}
	c.close()

	// 2. Error for a reply request, unexpected reply, garbage events,
	//    generic event with length, then EOF: no panic, events channel ends.
	c, err = fakeServer(t, func(srv net.Conn) {
		readReq(srv)
		e := make([]byte, 32)
		e[0], e[1] = 0, 3 // BadWindow
		le.PutUint16(e[2:], 1)
		srv.Write(e)
		r := make([]byte, 32)
		r[0] = 1
		le.PutUint16(r[2:], 999)
		srv.Write(r)
		for code := byte(2); code < 128; code++ {
			ev := make([]byte, 32)
			ev[0] = code
			for i := 1; i < 32; i++ {
				ev[i] = 0xff
			}
			if code == evGenericEvent {
				le.PutUint32(ev[4:], 2)
				ev = append(ev, make([]byte, 8)...)
			}
			srv.Write(ev)
		}
		time.Sleep(50 * time.Millisecond)
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.roundTrip(newReq(opGetInputFocus, 0, 0))
	if xe, ok := err.(*Error); !ok || xe.Code != 3 {
		t.Errorf("expected BadWindow, got %v", err)
	}
	// Feed the garbage events through the window decoder.
	w := &Window{c: c, id: 0xffffffff, events: make(chan ptypes.Event, 1000), closing: make(chan struct{}), done: make(chan struct{})}
	w.km = fakeKeymap()
	go w.eventLoop()
	n := 0
	for range w.events {
		n++
	}
	t.Logf("decoded %d events from garbage", n)

	// 3. Setup refusal and truncated setup.
	cli, srv := net.Pipe()
	go func() {
		io.ReadFull(srv, make([]byte, 12))
		srv.Write([]byte{0, 5, 11, 0, 0, 0, 2, 0, 'n', 'o', 'p', 'e', '!', 0, 0, 0})
		srv.Close()
	}()
	if _, err := newConn(cli, "", nil, 0); err == nil || !strings.Contains(err.Error(), "nope!") {
		t.Errorf("refusal: %v", err)
	}
	cli2, srv2 := net.Pipe()
	go func() {
		io.ReadFull(srv2, make([]byte, 12))
		srv2.Write([]byte{1, 0, 11, 0, 0, 0, 0xff, 0xff})
		srv2.Close()
	}()
	if _, err := newConn(cli2, "", nil, 0); err == nil {
		t.Error("truncated setup accepted")
	}
}

func TestBigRequestEncoding(t *testing.T) {
	got := make(chan []byte, 1)
	c, err := fakeServer(t, func(srv net.Conn) {
		b, _ := readReq(srv)
		got <- b
		time.Sleep(10 * time.Millisecond)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	c.bigReq, c.maxReqLen = true, 1<<22
	tail := make([]byte, 300000)
	tail[len(tail)-1] = 0x42
	if _, err := c.send(newReq(opPutImage, 2, 20).zero(20), tail, false); err != nil {
		t.Fatal(err)
	}
	b := <-got
	if len(b) != 24+300000 || b[0] != opPutImage || b[len(b)-1] != 0x42 {
		t.Fatalf("bad big request: len %d", len(b))
	}
	c.bigReq = false
	c.maxReqLen = 65535
	if _, err := c.send(newReq(opPutImage, 2, 20).zero(20), tail, false); err != errRequestTooLarge {
		t.Errorf("oversized request: %v", err)
	}
}

// TestX11Auth needs an Xvfb started with -auth (and optionally -listen tcp):
//
//	xauth -f /path/xa add :92 MIT-MAGIC-COOKIE-1 0123456789abcdef0123456789abcdef
//	Xvfb :92 -auth /path/xa -listen tcp &
//	BROWSER_X11_TEST_AUTH_DISPLAY=:92 BROWSER_X11_TEST_XAUTH=/path/xa go test ./platform/x11/
func TestX11Auth(t *testing.T) {
	disp, xa := os.Getenv("BROWSER_X11_TEST_AUTH_DISPLAY"), os.Getenv("BROWSER_X11_TEST_XAUTH")
	if disp == "" || xa == "" {
		t.Skip("BROWSER_X11_TEST_AUTH_DISPLAY / BROWSER_X11_TEST_XAUTH not set")
	}
	t.Setenv("XAUTHORITY", xa)
	_, _, num, _, _ := parseDisplay(disp)
	for _, d := range []string{disp, "unix" + disp, "localhost:" + num} {
		c, err := dial(d)
		if err != nil {
			if strings.HasPrefix(d, "localhost") && strings.Contains(err.Error(), "refused") {
				t.Logf("%s: no TCP listener (%v)", d, err)
				continue
			}
			t.Errorf("%s: %v", d, err)
			continue
		}
		if err := c.sync(); err != nil {
			t.Errorf("%s: sync: %v", d, err)
		}
		t.Logf("%s: connected (vendor %q)", d, c.setup.Vendor)
		c.close()
	}
	// Wrong cookie must be refused with the server's reason.
	t.Setenv("XAUTHORITY", os.DevNull)
	if _, err := dial(disp); err == nil {
		t.Error("connection without cookie accepted")
	} else {
		t.Logf("without cookie: %v", err)
	}
}
