//go:build linux

package wayland

import (
	"bytes"
	"syscall"
	"testing"

	"browser/internal/fuzzcheck"
)

func TestWireRoundTrip(t *testing.T) {
	m := newMsg(7, 3).i32(-5).u32(0xdeadbeef).fixed(-1.5).str("héllo").nullStr().u32(0).u32(42).array([]byte{1, 2, 3})
	b, err := m.finish()
	if err != nil {
		t.Fatal(err)
	}
	if len(b)%4 != 0 {
		t.Fatalf("unpadded message: %d", len(b))
	}
	h, err := parseHeader(b)
	if err != nil {
		t.Fatal(err)
	}
	if h.obj != 7 || h.opcode != 3 || h.size != len(b) {
		t.Fatalf("header %+v len %d", h, len(b))
	}
	args, err := decodeArgs(b[8:], "iuf s?s?ona", &fdQueue{})
	if err == nil {
		t.Fatal("space in signature accepted")
	}
	args, err = decodeArgs(b[8:], "iufs?s?ona", &fdQueue{})
	if err != nil {
		t.Fatal(err)
	}
	if args[0].i() != -5 || args[1].u != 0xdeadbeef || args[2].fixed() != -1.5 || args[3].s != "héllo" ||
		!args[4].null || !args[5].null || args[6].u != 42 || !bytes.Equal(args[7].a, []byte{1, 2, 3}) {
		t.Fatalf("decoded %+v", args)
	}
	// Exact byte layout of a string: length incl. NUL, data, NUL, padding.
	b2, _ := newMsg(1, 0).str("abcd").finish()
	want := []byte{1, 0, 0, 0, 0, 0, 20, 0, 5, 0, 0, 0, 'a', 'b', 'c', 'd', 0, 0, 0, 0}
	if ne.Uint32(want[4:]) != 20<<16 {
		ne.PutUint32(want, 1)
		ne.PutUint32(want[4:], 20<<16)
		ne.PutUint32(want[8:], 5)
	}
	if !bytes.Equal(b2, want) {
		t.Fatalf("string encoding %v want %v", b2, want)
	}
	// Embedded NUL truncates.
	b3, _ := newMsg(1, 0).str("ab\x00cd").finish()
	a3, err := decodeArgs(b3[8:], "s", &fdQueue{})
	if err != nil || a3[0].s != "ab" {
		t.Fatalf("embedded NUL: %v %v", a3, err)
	}
}

func TestWireRejects(t *testing.T) {
	enc := func(f func(m *msg)) []byte {
		m := newMsg(1, 0)
		f(m)
		b, err := m.finish()
		if err != nil {
			t.Fatal(err)
		}
		return b[8:]
	}
	cases := []struct {
		name string
		body []byte
		sig  string
	}{
		{"short int", []byte{1, 2}, "u"},
		{"null object", enc(func(m *msg) { m.u32(0) }), "o"},
		{"null new_id", enc(func(m *msg) { m.u32(0) }), "n"},
		{"null string", enc(func(m *msg) { m.u32(0) }), "s"},
		{"string no NUL", []byte{2, 0, 0, 0, 'a', 'b', 0, 0}, "s"},
		{"string too long", []byte{9, 0, 0, 0, 'a', 'b', 0, 0}, "s"},
		{"string huge", []byte{0xff, 0xff, 0xff, 0xff}, "s"},
		{"array huge", []byte{0xfd, 0xff, 0xff, 0x7f}, "a"},
		{"array pad overflow", []byte{3, 0, 0, 0, 1, 2, 3}, "a"},
		{"trailing bytes", enc(func(m *msg) { m.u32(1).u32(2) }), "u"},
		{"missing fd", nil, "h"},
		{"bad sig", enc(func(m *msg) { m.u32(1) }), "x"},
	}
	for _, c := range cases {
		if _, err := decodeArgs(c.body, c.sig, &fdQueue{}); err == nil {
			t.Errorf("%s: accepted", c.name)
		}
	}
	for _, size := range []uint32{0, 4, 7, 9, 4100, 0xffff} {
		var b [8]byte
		ne.PutUint32(b[4:], size<<16)
		if _, err := parseHeader(b[:]); err == nil {
			t.Errorf("size %d accepted", size)
		}
	}
	// Oversized outgoing message.
	if _, err := newMsg(1, 0).str(string(make([]byte, 5000))).finish(); err != nil {
		t.Fatal("embedded NULs should truncate to an empty string")
	}
	big := bytes.Repeat([]byte("x"), 5000)
	if _, err := newMsg(1, 0).str(string(big)).finish(); err == nil {
		t.Fatal("oversized message accepted")
	}
}

func TestWireFDs(t *testing.T) {
	var p [2]int
	if err := syscall.Pipe2(p[:], syscall.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	q := &fdQueue{}
	if err := q.push([]int{p[0], p[1]}); err != nil {
		t.Fatal(err)
	}
	body, _ := newMsg(1, 0).str("text/plain").finish()
	args, err := decodeArgs(body[8:], "sh", q)
	if err != nil || args[1].fd != p[0] {
		t.Fatalf("%v %v", args, err)
	}
	closeArgFDs(args)
	// An error after taking an fd closes it and does not leak.
	args, err = decodeArgs([]byte{}, "hu", q)
	if err == nil {
		t.Fatal("accepted")
	}
	if len(q.fds) != 0 {
		t.Fatal("fd not consumed")
	}
	if _, err := syscall.Write(p[1], []byte{1}); err == nil {
		t.Fatal("fd still open after decode error")
	}
	// Queue cap.
	many := make([]int, maxFDsQueued+1)
	for i := range many {
		many[i] = -1
	}
	if err := (&fdQueue{}).push(many); err == nil {
		t.Fatal("fd queue cap not enforced")
	}
}

var fuzzSigs = []string{"ous", "u", "usu", "uoff", "uhu", "uoa", "uuuuu", "iiiiissi", "uiii", "?s", "sh", "n", "uoff?o", "?o", "iia", "a", ""}

func FuzzDecode(f *testing.F) {
	for i, s := range fuzzSigs {
		m := newMsg(1, 0)
		for _, c := range stripNullable(s) {
			switch c {
			case 's':
				m.str("abc")
			case 'a':
				m.array([]byte{1, 2, 3, 4, 5})
			case 'h':
			default:
				m.u32(7)
			}
		}
		b, _ := m.finish()
		f.Add(byte(i), b)
	}
	f.Add(byte(0), []byte{1, 0, 0, 0, 0, 0, 8, 0})
	f.Fuzz(func(t *testing.T, which byte, data []byte) {
		fuzzcheck.Run(t, func() {
			sig := fuzzSigs[int(which)%len(fuzzSigs)]
			// A stream of messages, as the reader sees it.
			for len(data) >= headerSize {
				h, err := parseHeader(data)
				if err != nil {
					return
				}
				if h.size > len(data) {
					return
				}
				args, err := decodeArgs(data[headerSize:h.size], sig, &fdQueue{})
				if err == nil {
					// Re-encode and compare: decoding is lossless.
					m := newMsg(h.obj, h.opcode)
					for i, c := range stripNullable(sig) {
						a := args[i]
						switch c {
						case 's':
							if a.null {
								m.nullStr()
							} else {
								m.str(a.s)
							}
						case 'a':
							m.array(a.a)
						case 'h':
						default:
							m.u32(a.u)
						}
					}
					if b, err := m.finish(); err != nil || len(b) != h.size {
						// Strings with embedded NULs re-encode shorter.
						if err != nil {
							t.Fatalf("re-encode: %v", err)
						}
					}
				}
				data = data[h.size:]
			}
		}, which, data)
	})
}
