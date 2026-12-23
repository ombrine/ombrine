//go:build unix && !darwin

package shell

import (
	"encoding/binary"
	"testing"
	"time"
	"unicode/utf8"

	"browser/internal/fuzzcheck"
)

// buildShellFuzzMsg constructs a framed D-Bus message for shell's parser.
func buildShellFuzzMsg(data []byte) []byte {
	if len(data) < 4 {
		return data
	}
	endian := byte('l')
	var order binary.ByteOrder = binary.LittleEndian
	if data[0]&1 != 0 {
		endian = 'B'
		order = binary.BigEndian
	}
	typ := 1 + (data[1] % 5) // 1..5 (includes unknown 5)
	flags := data[2]
	nFields := int(data[3] % 7)
	rest := data[4:]

	var fields []byte
	pad8 := func(b []byte) []byte {
		for len(b)%8 != 0 {
			b = append(b, 0)
		}
		return b
	}
	u32 := func(b []byte, v uint32) []byte {
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
		var tmp [4]byte
		order.PutUint32(tmp[:], v)
		return append(b, tmp[:]...)
	}
	str := func(b []byte, s string) []byte {
		b = u32(b, uint32(len(s)))
		b = append(b, s...)
		return append(b, 0)
	}
	for i := 0; i < nFields && len(rest) >= 2; i++ {
		code := 1 + (rest[0] % 10)
		arg := rest[1]
		rest = rest[2:]
		fields = pad8(fields)
		fields = append(fields, code)
		switch code {
		case fieldPath:
			fields = append(fields, 1, 'o', 0)
			fields = str(fields, "/org/freedesktop/portal/desktop/request/1_42/tok")
		case fieldInterface:
			fields = append(fields, 1, 's', 0)
			fields = str(fields, portalReq)
		case fieldMember:
			fields = append(fields, 1, 's', 0)
			fields = str(fields, "Response")
		case fieldErrorName:
			fields = append(fields, 1, 's', 0)
			fields = str(fields, "org.freedesktop.portal.Error.Failed")
		case fieldReplySerial:
			fields = append(fields, 1, 'u', 0)
			fields = u32(fields, uint32(arg))
		case fieldDestination, fieldSender:
			fields = append(fields, 1, 's', 0)
			fields = str(fields, ":1.42")
		case fieldSignature:
			sigs := []string{"", "s", "o", "u", "ua{sv}", "a{sv}", "v", "as", "ay", "(yv)"}
			s := sigs[int(arg)%len(sigs)]
			fields = append(fields, 1, 'g', 0, byte(len(s)))
			fields = append(fields, s...)
			fields = append(fields, 0)
		case fieldUnixFDs:
			fields = append(fields, 1, 'u', 0)
			fields = u32(fields, uint32(arg%4))
		default:
			fields = append(fields, 1, 'y', 0, arg)
		}
	}
	body := rest
	if len(body) > 4096 {
		body = body[:4096]
	}
	var hdr []byte
	hdr = append(hdr, endian, typ, flags, 1)
	hdr = u32(hdr, uint32(len(body)))
	hdr = u32(hdr, 1)
	hdr = u32(hdr, uint32(len(fields)))
	hdr = append(hdr, fields...)
	hdr = pad8(hdr)
	return append(hdr, body...)
}

// FuzzWireAndPortalHelpers tests shell's D-Bus codec, framing, address
// parsing, requestPath, responseError, and truncate with round-trip and
// UTF-8 invariants.
func FuzzWireAndPortalHelpers(f *testing.F) {
	f.Add(byte(0), []byte{0, 4, 0, 4, 1, 0, 2, 0, 3, 0, 8, 4, 2, 0, 0, 0, 0, 0, 0, 0})
	f.Add(byte(1), []byte("unix:path=/tmp/a%20b,guid=1;unix:abstract=foo"))
	f.Add(byte(2), []byte("éééééééééééééééé\x00\x1b[31m"))

	f.Fuzz(func(t *testing.T, mode byte, data []byte) {
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{Slow: 300 * time.Millisecond, Alloc: 16 << 20}, func() {
			switch mode % 3 {
			case 0:
				raw := buildShellFuzzMsg(data)
				if _, err := headerSize(raw); err != nil {
					return
				}
				m, err := parseMessage(raw)
				if err != nil {
					return
				}
				args, err := m.args()
				_ = responseError(m)
				if err != nil {
					return
				}
				// Round-trip invariant for standard message types 1..4 (little-endian).
				if m.typ >= 1 && m.typ <= 4 && m.order == binary.LittleEndian {
					m2 := &message{
						typ: m.typ, flags: m.flags, serial: m.serial, path: m.path,
						iface: m.iface, member: m.member, errName: m.errName,
						replySerial: m.replySerial, dest: m.dest, sender: m.sender, nfds: m.nfds,
					}
					if m.sig != "" {
						if err := m2.setBody(m.sig, args...); err != nil {
							t.Fatalf("setBody(%q) failed after args(): %v", m.sig, err)
						}
					}
					wire, err := m2.marshal()
					if err != nil {
						t.Fatalf("marshal failed after parseMessage: %v", err)
					}
					m3, err := parseMessage(wire)
					if err != nil {
						t.Fatalf("re-parseMessage failed: %v", err)
					}
					args3, err := m3.args()
					if err != nil {
						t.Fatalf("re-args failed: %v", err)
					}
					if len(args) != len(args3) {
						t.Fatalf("args len mismatch: %d != %d", len(args), len(args3))
					}
				}
			case 1:
				s := string(data)
				_, _ = parseBusAddress(s)
				_, _ = unescapeAddr(s)
				_ = requestPath(s, "tok")
				_ = checkPath(s)
				_ = fileURI(s)
			case 2:
				s := string(data)
				for _, lim := range []int{0, 1, 7, 16, 64, 256} {
					tr := truncate(s, lim)
					if len(tr) > lim {
						t.Fatalf("truncate(%d) returned %d bytes", lim, len(tr))
					}
					if !utf8.ValidString(tr) {
						t.Fatalf("truncate produced invalid UTF-8: %x", tr)
					}
				}
			}
		}, mode, data)
	})
}
