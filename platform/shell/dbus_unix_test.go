//go:build unix && !darwin

package shell

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestMain points the session bus at nothing, so no test can ever reach
// the real desktop bus; tests that need a bus start a fake one.
func TestMain(m *testing.M) {
	os.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent/browsergo-test-bus")
	os.Setenv("XDG_RUNTIME_DIR", "/nonexistent")
	callTimeout = 2 * time.Second
	os.Exit(m.Run())
}

// --- signatures and marshaling ------------------------------------------------

func TestValidSignature(t *testing.T) {
	good := []string{"", "y", "a{sv}", "(ii)", "aas", "sha{sv}", "a(yv)", "a{s(ai)}", "v", strings.Repeat("a", 32) + "y"}
	bad := []string{"a", "()", "(i", "i)", "a{vs}", "{ss}", "a{s}", "a{sss}", "z", strings.Repeat("a", 33) + "y",
		strings.Repeat("(", 33) + "y" + strings.Repeat(")", 33), strings.Repeat("y", 256)}
	for _, s := range good {
		if err := validSignature(s); err != nil {
			t.Errorf("validSignature(%q): %v", s, err)
		}
	}
	for _, s := range bad {
		if validSignature(s) == nil {
			t.Errorf("validSignature(%q) accepted", s)
		}
	}
}

func TestMarshalRoundTrip(t *testing.T) {
	cases := []struct {
		sig string
		val any
	}{
		{"y", byte(7)},
		{"b", true},
		{"b", false},
		{"n", int16(-3)},
		{"q", uint16(65535)},
		{"i", int32(-100000)},
		{"u", uint32(4000000000)},
		{"x", int64(-1 << 40)},
		{"t", uint64(1 << 63)},
		{"d", 3.25},
		{"h", unixFD(2)},
		{"s", "héllo"},
		{"s", ""},
		{"o", objectPath("/org/freedesktop/portal/desktop")},
		{"o", objectPath("/")},
		{"g", signature("a{sv}")},
		{"ay", []byte{1, 2, 3}},
		{"ay", []byte{}},
		{"as", []any{"a", "bc", ""}},
		{"as", []any{}},
		{"(ysu)", []any{byte(1), "x", uint32(9)}},
		{"a(yv)", []any{[]any{byte(1), variant{"o", objectPath("/a")}}, []any{byte(8), variant{"g", signature("s")}}}},
		{"v", variant{"as", []any{"x"}}},
		{"v", variant{"v", variant{"t", uint64(5)}}},
		{"a{sv}", []any{dictEntry{"ask", variant{"b", false}}, dictEntry{"n", variant{"u", uint32(1)}}}},
		{"a{ua{sv}}", []any{dictEntry{uint32(1), []any{dictEntry{"k", variant{"y", byte(2)}}}}}},
		{"(yt)", []any{byte(1), uint64(2)}},
	}
	for _, c := range cases {
		var e encoder
		e.b = []byte{0} // misalign the start to exercise padding
		if err := e.encode(c.sig, c.val); err != nil {
			t.Errorf("encode %q %v: %v", c.sig, c.val, err)
			continue
		}
		d := decoder{b: e.b, off: 1, order: binary.LittleEndian}
		got, err := d.decode(c.sig, 0)
		if err != nil {
			t.Errorf("decode %q: %v", c.sig, err)
			continue
		}
		if d.off != len(e.b) {
			t.Errorf("decode %q: consumed %d of %d bytes", c.sig, d.off, len(e.b))
		}
		if !reflect.DeepEqual(got, c.val) {
			t.Errorf("round trip %q: got %#v, want %#v", c.sig, got, c.val)
		}
	}
}

func TestMarshalConvenienceTypes(t *testing.T) {
	var e encoder
	if err := e.encode("as", []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if err := e.encode("a{sv}", map[string]variant{"z": {"s", "1"}, "a": {"b", true}}); err != nil {
		t.Fatal(err)
	}
	d := decoder{b: e.b, order: binary.LittleEndian}
	as, err := d.decode("as", 0)
	if err != nil || !reflect.DeepEqual(as, []any{"a", "b"}) {
		t.Fatalf("as: %#v %v", as, err)
	}
	m, err := d.decode("a{sv}", 0)
	want := []any{dictEntry{"a", variant{"b", true}}, dictEntry{"z", variant{"s", "1"}}} // sorted keys
	if err != nil || !reflect.DeepEqual(m, want) {
		t.Fatalf("a{sv}: %#v %v", m, err)
	}
}

func TestEncodeRejects(t *testing.T) {
	cases := []struct {
		sig string
		val any
	}{
		{"s", 5}, {"s", "a\x00b"}, {"s", "\xff"}, {"o", objectPath("a/b")}, {"o", objectPath("/a/")},
		{"o", "/a"}, {"g", signature("a")}, {"(ii)", []any{int32(1)}}, {"(i)", []any{int32(1), int32(2)}},
		{"v", variant{"ss", "a"}}, {"as", []int{1}}, {"ay", []string{"x"}}, {"a{sv}", map[string]variant{"a": {"zz", 1}}},
	}
	for _, c := range cases {
		var e encoder
		if e.encode(c.sig, c.val) == nil {
			t.Errorf("encode %q %#v accepted", c.sig, c.val)
		}
	}
}

func TestDecodeRejects(t *testing.T) {
	le := binary.LittleEndian
	u32 := func(v uint32) []byte { return le.AppendUint32(nil, v) }
	big := make([]byte, 0, 4+4*(maxValues+10))
	big = append(big, u32(4*(maxValues+10))...)
	big = append(big, make([]byte, 4*(maxValues+10))...)
	cases := []struct {
		name string
		sig  string
		b    []byte
	}{
		{"empty", "u", nil},
		{"short u32", "u", []byte{1, 2}},
		{"bool 2", "b", u32(2)},
		{"string no NUL", "s", append(u32(1), 'a', 'b')},
		{"string too long", "s", append(u32(100), 'a', 0)},
		{"string huge", "s", append(u32(0xffffffff), 'a', 0)},
		{"string bad utf8", "s", append(u32(1), 0xff, 0)},
		{"string inner NUL", "s", append(u32(2), 'a', 0, 0)},
		{"object path", "o", append(u32(1), 'a', 0)},
		{"sig bad", "g", []byte{1, 'z', 0}},
		{"sig no NUL", "g", []byte{1, 'y', 'y'}},
		{"array too long", "ay", append(u32(10), 1, 2)},
		{"array mismatch", "au", append(u32(6), make([]byte, 6)...)},
		{"padding nonzero", "(yu)", []byte{1, 9, 9, 9, 0, 0, 0, 0}},
		{"variant two types", "v", []byte{2, 'y', 'y', 0, 1, 1}},
		{"variant empty", "v", []byte{0, 0}},
		{"too many values", "au", big},
	}
	for _, c := range cases {
		d := decoder{b: c.b, order: le}
		if _, err := d.decode(c.sig, 0); err == nil {
			t.Errorf("%s: accepted", c.name)
		}
	}
	// Deeply nested variants are refused, not recursed into without bound.
	var deep []byte
	for i := 0; i < 200; i++ {
		deep = append(deep, 1, 'v', 0)
	}
	deep = append(deep, 1, 'y', 0, 7)
	d := decoder{b: deep, order: le}
	if _, err := d.decode("v", 0); err == nil {
		t.Error("deep variant nesting accepted")
	}
}

// TestHelloWireBytes checks the exact bytes of a method call against a
// hand-assembled message (the classic libdbus Hello).
func TestHelloWireBytes(t *testing.T) {
	m := &message{typ: msgMethodCall, serial: 1, dest: "org.freedesktop.DBus", path: "/org/freedesktop/DBus", iface: "org.freedesktop.DBus", member: "Hello"}
	got, err := m.marshal()
	if err != nil {
		t.Fatal(err)
	}
	want := "l\x01\x00\x01" + "\x00\x00\x00\x00" + "\x01\x00\x00\x00" + "\x6d\x00\x00\x00" +
		"\x01\x01o\x00" + "\x15\x00\x00\x00" + "/org/freedesktop/DBus\x00" + "\x00\x00" +
		"\x02\x01s\x00" + "\x14\x00\x00\x00" + "org.freedesktop.DBus\x00" + "\x00\x00\x00" +
		"\x03\x01s\x00" + "\x05\x00\x00\x00" + "Hello\x00" + "\x00\x00" +
		"\x06\x01s\x00" + "\x14\x00\x00\x00" + "org.freedesktop.DBus\x00" + "\x00\x00\x00"
	if string(got) != want {
		t.Fatalf("Hello bytes:\n got %s\nwant %s", hex.EncodeToString(got), hex.EncodeToString([]byte(want)))
	}
	p, err := parseMessage(got)
	if err != nil {
		t.Fatal(err)
	}
	if p.typ != msgMethodCall || p.serial != 1 || p.dest != m.dest || p.path != m.path || p.iface != m.iface || p.member != m.member || len(p.body) != 0 {
		t.Fatalf("parsed %+v", p)
	}
}

func TestMessageRoundTripBigEndian(t *testing.T) {
	// A signal from a big-endian peer: built by hand.
	be := binary.BigEndian
	var h []byte
	h = append(h, 'B', msgSignal, 0, 1)
	h = be.AppendUint32(h, 4) // body: u32
	h = be.AppendUint32(h, 7)
	fields := []byte{}
	fields = append(fields, fieldPath, 1, 'o', 0)
	fields = be.AppendUint32(fields, 2)
	fields = append(fields, '/', 'a', 0, 0, 0, 0, 0, 0) // pad to 16
	fields = append(fields, fieldInterface, 1, 's', 0)
	fields = be.AppendUint32(fields, 3)
	fields = append(fields, 'a', '.', 'b', 0, 0, 0, 0, 0)
	fields = append(fields, fieldMember, 1, 's', 0)
	fields = be.AppendUint32(fields, 1)
	fields = append(fields, 'M', 0, 0, 0, 0, 0, 0, 0)
	fields = append(fields, fieldSignature, 1, 'g', 0, 1, 'u', 0)
	h = be.AppendUint32(h, uint32(len(fields)))
	h = append(h, fields...)
	for len(h)%8 != 0 {
		h = append(h, 0)
	}
	h = be.AppendUint32(h, 0x01020304)
	m, err := parseMessage(h)
	if err != nil {
		t.Fatal(err)
	}
	a, err := m.args()
	if err != nil || len(a) != 1 || a[0] != uint32(0x01020304) || m.path != "/a" || m.iface != "a.b" || m.member != "M" {
		t.Fatalf("got %+v %v %v", m, a, err)
	}
}

func TestParseMessageRejects(t *testing.T) {
	good := mustMarshal(t, &message{typ: msgMethodReturn, serial: 2, replySerial: 1}, "s", "x")
	mut := func(f func(b []byte) []byte) []byte { return f(append([]byte(nil), good...)) }
	cases := map[string][]byte{
		"short":         good[:10],
		"truncated":     good[:len(good)-1],
		"extra":         append(append([]byte(nil), good...), 0),
		"endian":        mut(func(b []byte) []byte { b[0] = 'x'; return b }),
		"version":       mut(func(b []byte) []byte { b[3] = 2; return b }),
		"type 0":        mut(func(b []byte) []byte { b[1] = 0; return b }),
		"serial 0":      mut(func(b []byte) []byte { b[8] = 0; return b }),
		"huge body":     mut(func(b []byte) []byte { b[7] = 0x7f; return b }),
		"huge fields":   mut(func(b []byte) []byte { b[15] = 0x7f; return b }),
		"no reply ser":  mustMarshal(t, &message{typ: msgMethodReturn, serial: 2}, "", nil),
		"error noname":  mustMarshal(t, &message{typ: msgError, serial: 2, replySerial: 1}, "", nil),
		"signal nopath": mustMarshal(t, &message{typ: msgSignal, serial: 2, iface: "a.b", member: "c"}, "", nil),
	}
	for name, b := range cases {
		if _, err := parseMessage(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A header field with the wrong type.
	var e encoder
	e.b = []byte{'l', msgMethodReturn, 0, 1}
	e.u32(0)
	e.u32(2)
	e.encode("a(yv)", []any{[]any{byte(fieldReplySerial), variant{"s", "x"}}})
	e.pad(8)
	if _, err := parseMessage(e.b); err == nil {
		t.Error("REPLY_SERIAL of type s accepted")
	}
}

func mustMarshal(t testing.TB, m *message, sig string, arg any) []byte {
	t.Helper()
	if sig != "" {
		if err := m.setBody(sig, arg); err != nil {
			t.Fatal(err)
		}
	}
	b, err := m.marshal()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseBusAddress(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"unix:path=/run/user/1000/bus", []string{"/run/user/1000/bus"}},
		{"unix:path=/tmp/a%20b,guid=0123", []string{"/tmp/a b"}},
		{"tcp:host=localhost,port=1;unix:abstract=/tmp/dbus-XYZ,guid=1;unix:path=/x", []string{"@/tmp/dbus-XYZ", "/x"}},
		{"autolaunch:;unixexec:path=/bin/sh;unix:path=/ok", []string{"/ok"}},
		{"unix:path=/bad%2;unix:path=/good", []string{"/good"}},
		{"unix:path=/nul%00x;unix:path=/good", []string{"/good"}},
		{";;unix:path=/a;", []string{"/a"}},
	}
	for _, c := range cases {
		got, err := parseBusAddress(c.in)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("parseBusAddress(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	for _, in := range []string{"", "tcp:host=x", "unix:", "unix:tmpdir=/tmp", "garbage", "unix:path", strings.Repeat("x", maxAddrLen+1)} {
		if got, err := parseBusAddress(in); err == nil {
			t.Errorf("parseBusAddress(%q) = %q, want error", in, got)
		}
	}
}

func TestSessionBusFallback(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1234/")
	got, err := sessionBusSockets()
	if err != nil || !reflect.DeepEqual(got, []string{"/run/user/1234/bus"}) {
		t.Fatalf("got %q %v", got, err)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	if _, err := sessionBusSockets(); err == nil {
		t.Fatal("no address accepted")
	}
}

func TestRequestPath(t *testing.T) {
	if got := requestPath(":1.42", "browsergo12"); got != "/org/freedesktop/portal/desktop/request/1_42/browsergo12" {
		t.Errorf("got %q", got)
	}
	if got := requestPath("", "t"); got != "" {
		t.Errorf("empty name: %q", got)
	}
	if got := requestPath(":1.4-2", "t"); got != "" {
		t.Errorf("invalid name: %q", got)
	}
}

// --- fake bus -----------------------------------------------------------------

type fakeConn struct {
	t      *testing.T
	c      *net.UnixConn
	r      wireReader
	serial uint32
}

func (fc *fakeConn) send(m *message) {
	fc.serial++
	m.serial = fc.serial
	if m.sender == "" {
		m.sender = "org.freedesktop.DBus"
	}
	raw, err := m.marshal()
	if err != nil {
		fc.t.Errorf("fake bus marshal: %v", err)
		return
	}
	writeAll(fc.c, raw, nil)
}

func (fc *fakeConn) reply(call *message, sig string, args ...any) {
	m := &message{typ: msgMethodReturn, replySerial: call.serial, dest: ":1.42"}
	if sig != "" {
		if err := m.setBody(sig, args...); err != nil {
			fc.t.Errorf("fake bus reply: %v", err)
		}
	}
	fc.send(m)
}

func (fc *fakeConn) replyErr(call *message, name, text string) {
	m := &message{typ: msgError, replySerial: call.serial, errName: name, dest: ":1.42"}
	m.setBody("s", text)
	fc.send(m)
}

func (fc *fakeConn) signal(path objectPath, iface, member, sig string, args ...any) {
	m := &message{typ: msgSignal, path: path, iface: iface, member: member, dest: ":1.42"}
	if sig != "" {
		m.setBody(sig, args...)
	}
	fc.send(m)
}

type recorded struct {
	m   *message
	fds []int
}

type fakeBus struct {
	t        *testing.T
	sock     string
	mu       sync.Mutex
	calls    []recorded
	authLine string
	// auth, when set, replaces the standard SASL server side.
	auth func(fc *fakeConn) bool
	// handle answers calls other than Hello and AddMatch.
	handle func(fc *fakeConn, m *message, fds []int)
}

// startFakeBus serves a fake session bus on a unix socket in a temp dir
// and points $DBUS_SESSION_BUS_ADDRESS at it.
func startFakeBus(t *testing.T, handle func(fc *fakeConn, m *message, fds []int)) *fakeBus {
	t.Helper()
	return startFakeBusAuth(t, nil, handle)
}

// startFakeBusAuth is startFakeBus with a custom SASL server side.
func startFakeBusAuth(t *testing.T, auth func(fc *fakeConn) bool, handle func(fc *fakeConn, m *message, fds []int)) *fakeBus {
	t.Helper()
	fb := &fakeBus{t: t, sock: filepath.Join(t.TempDir(), "bus"), auth: auth, handle: handle}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: fb.sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+fb.sock+",guid=0123456789abcdef")
	go func() {
		for {
			c, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			go fb.serve(c)
		}
	}()
	return fb
}

func (fb *fakeBus) serve(c *net.UnixConn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fc := &fakeConn{t: fb.t, c: c}
	fc.r.c = c
	defer fc.r.closeFDs()
	if fb.auth != nil {
		if !fb.auth(fc) {
			return
		}
	} else if !fb.standardAuth(fc) {
		return
	}
	for {
		m, err := fc.r.readMessage()
		if err != nil {
			return
		}
		fds := append([]int(nil), fc.r.fds...)
		fc.r.fds = fc.r.fds[:0]
		fb.mu.Lock()
		fb.calls = append(fb.calls, recorded{m, fds})
		fb.mu.Unlock()
		switch {
		case m.member == "Hello" && m.dest == "org.freedesktop.DBus":
			fc.reply(m, "s", ":1.42")
		case m.member == "AddMatch" && m.dest == "org.freedesktop.DBus":
			fc.reply(m, "")
		case fb.handle != nil:
			fb.handle(fc, m, fds)
		default:
			fc.replyErr(m, "org.freedesktop.DBus.Error.ServiceUnknown", "no such service")
		}
	}
}

func (fb *fakeBus) standardAuth(fc *fakeConn) bool {
	if fc.r.ensure(1) != nil || fc.r.consume(1)[0] != 0 {
		fb.t.Error("fake bus: missing initial NUL byte")
		return false
	}
	line, err := fc.r.readLine()
	if err != nil {
		return false
	}
	fb.mu.Lock()
	fb.authLine = line
	fb.mu.Unlock()
	fc.c.Write([]byte("OK 0123456789abcdef0123456789abcdef\r\n"))
	if line, err = fc.r.readLine(); err != nil || line != "NEGOTIATE_UNIX_FD" {
		fb.t.Errorf("fake bus: got %q, want NEGOTIATE_UNIX_FD", line)
		return false
	}
	fc.c.Write([]byte("AGREE_UNIX_FD\r\n"))
	if line, err = fc.r.readLine(); err != nil || line != "BEGIN" {
		fb.t.Errorf("fake bus: got %q, want BEGIN", line)
		return false
	}
	return true
}

// call returns the recorded calls with the given member.
func (fb *fakeBus) find(member string) []recorded {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	var out []recorded
	for _, r := range fb.calls {
		if r.m.member == member {
			out = append(out, r)
		}
	}
	return out
}

// closeAll closes fds received by the fake bus (at test end).
func (fb *fakeBus) closeAll() {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	for _, r := range fb.calls {
		for _, fd := range r.fds {
			syscall.Close(fd)
		}
	}
}

func tempFile(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func checkSameFile(t *testing.T, fd int, path string) {
	t.Helper()
	var a, b syscall.Stat_t
	if err := syscall.Fstat(fd, &a); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Stat(path, &b); err != nil {
		t.Fatal(err)
	}
	if a.Dev != b.Dev || a.Ino != b.Ino {
		t.Fatalf("passed fd is not %s", path)
	}
}

// portalHandler answers portal OpenURI calls: it replies with the request
// handle and emits Response(code).
func portalHandler(code uint32) func(fc *fakeConn, m *message, fds []int) {
	return func(fc *fakeConn, m *message, fds []int) {
		if m.dest != portalDest {
			fc.replyErr(m, "org.freedesktop.DBus.Error.ServiceUnknown", "The name is not activatable")
			return
		}
		a, _ := m.args()
		var token string
		if len(a) == 3 {
			for _, e := range a[2].([]any) {
				de := e.(dictEntry)
				if de.key == "handle_token" {
					token, _ = de.val.(variant).val.(string)
				}
			}
		}
		h := requestPath(":1.42", token)
		fc.reply(m, "o", h)
		fc.signal(h, portalReq, "Response", "ua{sv}", code, map[string]variant{})
	}
}

// --- end-to-end calls against the fake bus -----------------------------------

func TestShowInFolderFileManager1(t *testing.T) {
	fb := startFakeBus(t, func(fc *fakeConn, m *message, fds []int) {
		if m.dest == fmDest && m.member == "ShowItems" {
			fc.reply(m, "")
			return
		}
		fc.replyErr(m, "org.freedesktop.DBus.Error.UnknownMethod", "?")
	})
	if err := ShowInFolder("/a"); err != nil {
		t.Fatal(err)
	}
	fb.mu.Lock()
	authLine := fb.authLine
	fb.mu.Unlock()
	if want := "AUTH EXTERNAL " + hex.EncodeToString([]byte(strconv.Itoa(os.Getuid()))); authLine != want {
		t.Errorf("auth line %q, want %q", authLine, want)
	}
	calls := fb.find("ShowItems")
	if len(calls) != 1 {
		t.Fatalf("%d ShowItems calls", len(calls))
	}
	m := calls[0].m
	if m.typ != msgMethodCall || m.dest != fmDest || m.path != fmPath || m.iface != fmDest || m.sig != "ass" || m.nfds != 0 || len(calls[0].fds) != 0 {
		t.Fatalf("ShowItems call %+v", m)
	}
	// as ["file:///a"], s "": exact body bytes.
	want := []byte("\x0e\x00\x00\x00" + "\x09\x00\x00\x00file:///a\x00" + "\x00\x00" + "\x00\x00\x00\x00\x00")
	if !bytes.Equal(m.body, want) {
		t.Fatalf("body %x, want %x", m.body, want)
	}
	if len(fb.find("Hello")) != 1 {
		t.Error("Hello not sent once")
	}
}

func TestShowInFolderURIEncoding(t *testing.T) {
	fb := startFakeBus(t, func(fc *fakeConn, m *message, fds []int) { fc.reply(m, "") })
	p := "/tmp/dossier été/a #1 100%.pdf"
	if err := ShowInFolder(p); err != nil {
		t.Fatal(err)
	}
	a, err := fb.find("ShowItems")[0].m.args()
	if err != nil {
		t.Fatal(err)
	}
	want := []any{[]any{"file:///tmp/dossier%20%C3%A9t%C3%A9/a%20%231%20100%25.pdf"}, ""}
	if !reflect.DeepEqual(a, want) {
		t.Fatalf("args %#v", a)
	}
}

func TestShowInFolderPortalFallback(t *testing.T) {
	fb := startFakeBus(t, portalHandler(0))
	defer fb.closeAll()
	p := tempFile(t, "x.txt")
	if err := ShowInFolder(p); err != nil {
		t.Fatal(err)
	}
	if len(fb.find("ShowItems")) != 1 {
		t.Fatal("FileManager1 not tried first")
	}
	calls := fb.find("OpenDirectory")
	if len(calls) != 1 {
		t.Fatalf("%d OpenDirectory calls", len(calls))
	}
	c := calls[0]
	if c.m.dest != portalDest || c.m.path != portalPath || c.m.iface != portalURI || c.m.sig != "sha{sv}" || c.m.nfds != 1 {
		t.Fatalf("call %+v", c.m)
	}
	if len(c.fds) != 1 {
		t.Fatalf("%d fds passed", len(c.fds))
	}
	checkSameFile(t, c.fds[0], p)
	a, err := c.m.args()
	if err != nil {
		t.Fatal(err)
	}
	if a[0] != "" || a[1] != unixFD(0) {
		t.Fatalf("args %#v", a)
	}
	for _, e := range a[2].([]any) {
		if e.(dictEntry).key == "ask" {
			t.Error("OpenDirectory got an ask option")
		}
	}
}

func TestOpenFile(t *testing.T) {
	fb := startFakeBus(t, portalHandler(0))
	defer fb.closeAll()
	p := tempFile(t, "doc é.pdf")
	if err := OpenFile(p); err != nil {
		t.Fatal(err)
	}
	calls := fb.find("OpenFile")
	if len(calls) != 1 || len(calls[0].fds) != 1 {
		t.Fatalf("calls %+v", calls)
	}
	checkSameFile(t, calls[0].fds[0], p)
	flags, err := fcntlGetfl(calls[0].fds[0])
	if err == nil && flags&syscall.O_ACCMODE != syscall.O_RDONLY {
		t.Errorf("fd flags %#x, want O_RDONLY", flags)
	}
	a, _ := calls[0].m.args()
	var ask, token bool
	for _, e := range a[2].([]any) {
		de := e.(dictEntry)
		switch de.key {
		case "ask":
			ask = reflect.DeepEqual(de.val, variant{"b", false})
		case "handle_token":
			s, _ := de.val.(variant).val.(string)
			token = strings.HasPrefix(s, "browsergo")
		}
	}
	if !ask || !token {
		t.Errorf("options %#v", a[2])
	}
	if len(fb.find("AddMatch")) != 1 {
		t.Error("no AddMatch for the Response signal")
	}
}

func TestOpenFileResponseFailure(t *testing.T) {
	fb := startFakeBus(t, portalHandler(2))
	defer fb.closeAll()
	err := OpenFile(tempFile(t, "a.bin"))
	if err == nil || !strings.Contains(err.Error(), "response 2") {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenFileBusError(t *testing.T) {
	fb := startFakeBus(t, func(fc *fakeConn, m *message, fds []int) {
		fc.replyErr(m, "org.freedesktop.portal.Error.NotAllowed", "nope\r\n")
	})
	defer fb.closeAll()
	err := OpenFile(tempFile(t, "a.bin"))
	var be *busError
	if !errors.As(err, &be) || be.name != "org.freedesktop.portal.Error.NotAllowed" || be.text != "nope" {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenFileNoResponseLingers(t *testing.T) {
	old, oldL := portalWait, lingerTimeout
	portalWait, lingerTimeout = 100*time.Millisecond, 300*time.Millisecond
	defer func() { portalWait, lingerTimeout = old, oldL }()
	fb := startFakeBus(t, func(fc *fakeConn, m *message, fds []int) {
		fc.reply(m, "o", objectPath("/org/freedesktop/portal/desktop/request/1_42/other"))
	})
	defer fb.closeAll()
	start := time.Now()
	if err := OpenFile(tempFile(t, "a.bin")); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("took %v", d)
	}
}

func TestOpenFileRejectsNonRegular(t *testing.T) {
	fb := startFakeBus(t, portalHandler(0))
	defer fb.closeAll()
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip("mkfifo:", err)
	}
	done := make(chan error, 1)
	go func() { done <- OpenFile(fifo) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("FIFO accepted")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OpenFile on a FIFO hung")
	}
	if OpenFile(filepath.Join(dir, "missing")) == nil {
		t.Fatal("missing file accepted")
	}
	if len(fb.find("OpenFile")) != 0 {
		t.Fatal("portal called for a bad file")
	}
}

func TestNoBus(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "none"))
	if ShowInFolder("/a") == nil || OpenFile("/a") == nil {
		t.Fatal("no bus: no error")
	}
}

func TestAuthRejected(t *testing.T) {
	for _, resp := range []string{"REJECTED EXTERNAL\r\n", "ERROR\r\n", "OK\n", strings.Repeat("x", 3000)} {
		startFakeBusAuth(t, func(fc *fakeConn) bool {
			fc.r.ensure(1)
			fc.r.readLine()
			fc.c.Write([]byte(resp))
			time.Sleep(50 * time.Millisecond)
			return false
		}, nil)
		if err := ShowInFolder("/a"); err == nil {
			t.Errorf("auth reply %.20q accepted", resp)
		}
	}
}

func TestAuthDataRoundTrip(t *testing.T) {
	auth := func(fc *fakeConn) bool {
		fc.r.ensure(1)
		fc.r.consume(1)
		fc.r.readLine()
		fc.c.Write([]byte("DATA\r\n"))
		if l, _ := fc.r.readLine(); l != "DATA" {
			return false
		}
		fc.c.Write([]byte("OK 00\r\n"))
		fc.r.readLine()
		fc.c.Write([]byte("ERROR\r\n")) // no fd passing
		fc.r.readLine()
		return true
	}
	startFakeBusAuth(t, auth, func(fc *fakeConn, m *message, fds []int) { fc.reply(m, "") })
	if err := ShowInFolder("/a"); err != nil {
		t.Fatal(err)
	}
	// Without fd passing the portal cannot be used.
	if err := OpenFile(tempFile(t, "a")); !errors.Is(err, errNoFDs) {
		t.Fatalf("err = %v, want errNoFDs", err)
	}
}

func TestSkipsUnrelatedMessages(t *testing.T) {
	startFakeBus(t, func(fc *fakeConn, m *message, fds []int) {
		fc.signal("/x", "a.b", "Sig", "s", "noise")
		fc.send(&message{typ: msgMethodReturn, replySerial: m.serial + 100})
		fc.send(&message{typ: msgMethodCall, path: "/x", member: "Ping"})
		fc.reply(m, "")
	})
	if err := ShowInFolder("/a"); err != nil {
		t.Fatal(err)
	}
}

// TestGarbageReplies feeds malformed data from the bus: every call must
// fail (or succeed) promptly, never panic or hang.
func TestGarbageReplies(t *testing.T) {
	old := callTimeout
	callTimeout = 500 * time.Millisecond
	defer func() { callTimeout = old }()
	valid := mustMarshal(t, &message{typ: msgMethodReturn, serial: 5, replySerial: 2}, "s", "x")
	garbage := map[string][]byte{
		"random":     []byte("\x13\x37 this is not d-bus at all, not at all......"),
		"huge":       append([]byte{'l', 2, 0, 1, 0xff, 0xff, 0xff, 0x7f, 1, 0, 0, 0, 0, 0, 0, 0}, make([]byte, 64)...),
		"truncated":  valid[:len(valid)-3], // then stall
		"header":     valid[:12],
		"bad field":  bytes.Replace(append([]byte(nil), valid...), []byte{1, 'u', 0}, []byte{1, 's', 0}, 1),
		"zeros":      make([]byte, 4096),
		"big-endian": append([]byte{'B'}, valid[1:]...),
	}
	for name, g := range garbage {
		g := g
		startFakeBus(t, func(fc *fakeConn, m *message, fds []int) {
			fc.c.Write(g)
			time.Sleep(time.Second) // stall, keeping the socket open
		})
		done := make(chan error, 1)
		go func() { done <- ShowInFolder("/a") }()
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Fatalf("%s: ShowInFolder hung", name)
		}
	}
	// A bus that closes right after accepting, or stalls during auth.
	for _, stall := range []bool{false, true} {
		stall := stall
		startFakeBusAuth(t, func(fc *fakeConn) bool {
			if stall {
				time.Sleep(time.Second)
			}
			return false
		}, nil)
		start := time.Now()
		if ShowInFolder("/a") == nil {
			t.Error("dead bus: no error")
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("dead bus took %v", d)
		}
	}
}

func fcntlGetfl(fd int) (int, error) {
	r, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFL, 0)
	if e != 0 {
		return 0, e
	}
	return int(r), nil
}

// --- fuzzing ------------------------------------------------------------------

func FuzzParseMessage(f *testing.F) {
	hello := &message{typ: msgMethodCall, serial: 1, dest: "org.freedesktop.DBus", path: "/org/freedesktop/DBus", iface: "org.freedesktop.DBus", member: "Hello"}
	b, _ := hello.marshal()
	f.Add(b)
	f.Add(mustMarshal(f, &message{typ: msgMethodReturn, serial: 5, replySerial: 2}, "s", ":1.42"))
	f.Add(mustMarshal(f, &message{typ: msgError, serial: 5, replySerial: 2, errName: "a.b"}, "s", "x"))
	sig := &message{typ: msgSignal, serial: 9, path: "/r", iface: portalReq, member: "Response"}
	sig.setBody("ua{sv}", uint32(0), map[string]variant{"uris": {"as", []string{"file:///a"}}})
	b, _ = sig.marshal()
	f.Add(b)
	f.Fuzz(func(t *testing.T, raw []byte) {
		if _, err := headerSize(raw); err != nil {
			return
		}
		m, err := parseMessage(raw)
		if err != nil {
			return
		}
		m.args()
	})
}

func FuzzDecodeBody(f *testing.F) {
	f.Add("a{sv}", []byte{8, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 'k', 0, 1, 'y', 0, 7})
	f.Add("v", []byte{1, 'v', 0, 1, 'y', 0, 1})
	f.Add("(yv)as", []byte{1, 1, 'u', 0, 9, 0, 0, 0})
	f.Fuzz(func(t *testing.T, sig string, body []byte) {
		m := &message{sig: sig, body: body, order: binary.LittleEndian}
		m.args()
	})
}

// A portal without OpenDirectory (OpenURI version < 3): the folder is
// opened with OpenFile on the directory instead.
func TestShowInFolderOldPortalOpenFileDir(t *testing.T) {
	open := portalHandler(0)
	fb := startFakeBus(t, func(fc *fakeConn, m *message, fds []int) {
		if m.dest == portalDest && m.member == "OpenDirectory" {
			fc.replyErr(m, "org.freedesktop.DBus.Error.UnknownMethod", "No such method")
			return
		}
		open(fc, m, fds)
	})
	defer fb.closeAll()
	p := tempFile(t, "x.txt")
	if err := ShowInFolder(p); err != nil {
		t.Fatal(err)
	}
	calls := fb.find("OpenFile")
	if len(fb.find("OpenDirectory")) != 1 || len(calls) != 1 || len(calls[0].fds) != 1 {
		t.Fatalf("OpenDirectory %d, OpenFile %+v", len(fb.find("OpenDirectory")), calls)
	}
	checkSameFile(t, calls[0].fds[0], filepath.Dir(p))
}

// Neither service: an error naming both (the UI then shows the folder
// itself and says so).
func TestShowInFolderNoService(t *testing.T) {
	startFakeBus(t, nil) // every call: ServiceUnknown
	err := ShowInFolder(tempFile(t, "x.txt"))
	if err == nil || !strings.Contains(err.Error(), "file manager") || !strings.Contains(err.Error(), "portal") {
		t.Fatalf("err %v", err)
	}
}
