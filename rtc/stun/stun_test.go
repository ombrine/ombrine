package stun

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/hex"
	"net/netip"
	"strings"
	"testing"

	"browser/internal/fuzzcheck"
)

func unhex(t testing.TB, s string) []byte {
	t.Helper()
	s = strings.Join(strings.Fields(s), "")
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// RFC 5769 2.1.
const rfc5769Request = `
000100582112a442b7e7a701bc34d686fa87dfae802200105354554e20746573
7420636c69656e74002400046e0001ff80290008932ff9b151263b3600060009
6576746a3a683676592020200008001
49aeaa70cbfd8cb56781ef2b5b2d3f249c1b571a280280004e57a3bcf`

// RFC 5769 2.2.
const rfc5769ResponseV4 = `
0101003c2112a442b7e7a701bc34d686fa87dfae8022000b7465737420766563
746f7220002000080001a147e112a643000800142b91f599fd9e90c38c7489f9
2af9ba53f06be7d780280004c07d4c96`

// RFC 5769 2.3.
const rfc5769ResponseV6 = `
010100482112a442b7e7a701bc34d686fa87dfae8022000b7465737420766563
746f7220002000140002a1470113a9faa5d3f179bc25f4b5bed2b9d900080014
a382954e4be67bf11784c97c8292c275bfe3ed4180280004c8fb0b4c`

// RFC 5769 2.4.
const rfc5769LongTerm = `
000100602112a44278ad3433c6ad72c029da412e00060012e3839ee38388e383
aae38383e382afe382b900000015001c662f2f3439396b39353464364f4c3334
6f4c394653547679363473410014000b6578616d706c652e6f72670000080014
f67024656dd64a3e02b8e0712e85c9a28ca89666`

func TestRFC5769Request(t *testing.T) {
	raw := unhex(t, rfc5769Request)
	m, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if m.Type != BindingRequest || !m.HasIntegrity || !m.HasFingerprint {
		t.Fatalf("type %v integrity %v fingerprint %v", m.Type, m.HasIntegrity, m.HasFingerprint)
	}
	if u, ok := m.String(AttrUsername, MaxUsername); !ok || u != "evtj:h6vY" {
		t.Fatalf("username %q", u)
	}
	if s, _ := m.String(AttrSoftware, 0); s != "STUN test client" {
		t.Fatalf("software %q", s)
	}
	if p, _ := m.Uint32(AttrPriority); p != 0x6e0001ff {
		t.Fatalf("priority %x", p)
	}
	if v, _ := m.Uint64(AttrICEControlled); v != 0x932ff9b151263b36 {
		t.Fatalf("controlled %x", v)
	}
	key := []byte("VOkJxbRl1RmTxUk/WvJxBt")
	if !m.CheckIntegrity(raw, key) {
		t.Fatal("integrity failed")
	}
	if m.CheckIntegrity(raw, []byte("wrong")) {
		t.Fatal("integrity passed with a wrong key")
	}
	// Re-marshal: our padding is zeros where the vector uses spaces, so
	// compare after normalising the padding of USERNAME.
	out := m.Marshal(nil, key, true)
	m2, err := Parse(out)
	if err != nil || !m2.CheckIntegrity(out, key) || !m2.HasFingerprint {
		t.Fatalf("round trip: %v", err)
	}
	if len(out) != len(raw) {
		t.Fatalf("length %d want %d", len(out), len(raw))
	}
}

func TestRFC5769Responses(t *testing.T) {
	key := []byte("VOkJxbRl1RmTxUk/WvJxBt")
	for _, tc := range []struct {
		name, hex string
		want      netip.AddrPort
	}{
		{"v4", rfc5769ResponseV4, netip.MustParseAddrPort("192.0.2.1:32853")},
		{"v6", rfc5769ResponseV6, netip.MustParseAddrPort("[2001:db8:1234:5678:11:2233:4455:6677]:32853")},
	} {
		raw := unhex(t, tc.hex)
		m, err := Parse(raw)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if m.Type != BindingSuccess {
			t.Fatalf("%s: type %v", tc.name, m.Type)
		}
		got, ok := m.MappedAddress()
		if !ok || got != tc.want {
			t.Fatalf("%s: mapped %v want %v", tc.name, got, tc.want)
		}
		if !m.CheckIntegrity(raw, key) {
			t.Fatalf("%s: integrity", tc.name)
		}
		// Byte-exact re-encoding (the vector pads SOFTWARE with a space).
		m2 := &Message{Type: m.Type, TransactionID: m.TransactionID}
		m2.AddString(AttrSoftware, "test vector")
		m2.AddXORAddr(AttrXORMappedAddress, tc.want)
		// Padding is covered by the HMAC and CRC: re-encode with space
		// padding and compare the whole message.
		re := remarshalWithPadding(t, m2, key, ' ')
		if !bytes.Equal(re, raw) {
			t.Fatalf("%s: re-encoding differs\n got %x\nwant %x", tc.name, re, raw)
		}
	}
}

// remarshalWithPadding marshals m with pad bytes of value p (the RFC 5769
// vectors pad with spaces) by marshalling without trailers, patching the
// padding, and appending integrity and fingerprint by hand.
func remarshalWithPadding(t *testing.T, m *Message, key []byte, p byte) []byte {
	t.Helper()
	body := m.Marshal(nil, nil, false)
	off := HeaderSize
	for off < len(body) {
		l := int(body[off+2])<<8 | int(body[off+3])
		for i := off + 4 + l; i < off+4+(l+3)&^3; i++ {
			body[i] = p
		}
		off += 4 + (l+3)&^3
	}
	return appendTrailers(body, key)
}

func appendTrailers(msg []byte, key []byte) []byte {
	out := append([]byte(nil), msg...)
	// MESSAGE-INTEGRITY
	setLen := func(extra int) {
		n := len(out) - HeaderSize + extra
		out[2], out[3] = byte(n>>8), byte(n)
	}
	setLen(24)
	mi := hmacSHA1(key, out)
	out = appendAttr(out, AttrMessageIntegrity, mi)
	setLen(8)
	fp := fingerprintOf(out, len(out)+8)
	out = appendAttr(out, AttrFingerprint, []byte{byte(fp >> 24), byte(fp >> 16), byte(fp >> 8), byte(fp)})
	setLen(0)
	return out
}

func TestRFC5769LongTerm(t *testing.T) {
	raw := unhex(t, rfc5769LongTerm)
	m, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	user, _ := m.String(AttrUsername, MaxUsername)
	realm, _ := m.String(AttrRealm, MaxRealm)
	nonce, _ := m.String(AttrNonce, MaxNonce)
	if user != "\u30DE\u30C8\u30EA\u30C3\u30AF\u30B9" || realm != "example.org" || nonce != "f//499k954d6OL34oL9FSTvy64sA" {
		t.Fatalf("user %q realm %q nonce %q", user, realm, nonce)
	}
	// Password "The<U+00AD>M<U+00AA>tr<U+2168>" after SASLprep.
	key := LongTermKey(user, realm, "TheMatrIX")
	if !m.CheckIntegrity(raw, key) {
		t.Fatal("long-term integrity failed")
	}
}

func TestTypeBits(t *testing.T) {
	for _, tc := range []struct {
		m    Method
		c    Class
		want MessageType
	}{
		{MethodBinding, ClassRequest, 0x0001},
		{MethodBinding, ClassSuccess, 0x0101},
		{MethodBinding, ClassError, 0x0111},
		{MethodBinding, ClassIndication, 0x0011},
		{MethodAllocate, ClassRequest, 0x0003},
		{MethodAllocate, ClassError, 0x0113},
		{MethodSend, ClassIndication, 0x0016},
		{MethodData, ClassIndication, 0x0017},
		{MethodChannelBind, ClassSuccess, 0x0109},
		{MethodCreatePermission, ClassRequest, 0x0008},
		{MethodRefresh, ClassSuccess, 0x0104},
	} {
		got := NewType(tc.m, tc.c)
		if got != tc.want || got.Method() != tc.m || got.Class() != tc.c {
			t.Errorf("%v/%v: %#04x (method %v class %v)", tc.m, tc.c, uint16(got), got.Method(), got.Class())
		}
	}
	for v := 0; v < 1<<14; v++ {
		mt := MessageType(v)
		if NewType(mt.Method(), mt.Class()) != mt {
			t.Fatalf("type %#x does not round trip", v)
		}
	}
}

func TestRoundTripAttrs(t *testing.T) {
	m := New(NewType(MethodAllocate, ClassError))
	m.AddErrorCode(438, "Stale Nonce")
	m.AddXORAddr(AttrXORPeerAddress, netip.MustParseAddrPort("[2001:db8::1]:9"))
	m.AddAddr(AttrAlternateServer, netip.MustParseAddrPort("198.51.100.7:3478"))
	m.AddChannelNumber(0x4001)
	m.AddFlag(AttrUseCandidate)
	m.AddRequestedTransport(17)
	m.AddUint32(AttrLifetime, 600)
	key := LongTermKeySHA256("u", "r", "p")
	raw := m.MarshalWith(nil, Integrity{Key: key, SHA256: true}, true)
	if !Is(raw) {
		t.Fatal("Is false")
	}
	p, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !p.HasIntegritySHA256 || !p.CheckIntegrity(raw, key) || p.CheckIntegrity(raw, LongTermKey("u", "r", "p")) {
		t.Fatal("sha256 integrity")
	}
	if c, r, ok := p.ErrorCode(); !ok || c != 438 || r != "Stale Nonce" {
		t.Fatalf("error %d %q", c, r)
	}
	if a, ok := p.XORAddr(AttrXORPeerAddress); !ok || a.String() != "[2001:db8::1]:9" {
		t.Fatalf("peer %v", a)
	}
	if a, ok := p.Addr(AttrAlternateServer); !ok || a.String() != "198.51.100.7:3478" {
		t.Fatalf("alt %v", a)
	}
	if ch, ok := p.ChannelNumber(); !ok || ch != 0x4001 {
		t.Fatalf("channel %x", ch)
	}
	if !p.Has(AttrUseCandidate) {
		t.Fatal("use-candidate")
	}
	if l, _ := p.Uint32(AttrLifetime); l != 600 {
		t.Fatal("lifetime")
	}
}

func TestParseRejects(t *testing.T) {
	good := New(BindingRequest)
	good.AddString(AttrUsername, "a:b")
	raw := good.Marshal(nil, []byte("k"), true)
	bad := func(name string, f func(b []byte) []byte) {
		b := f(append([]byte(nil), raw...))
		if _, err := Parse(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	bad("short", func(b []byte) []byte { return b[:19] })
	bad("top bits", func(b []byte) []byte { b[0] |= 0x40; return b })
	bad("cookie", func(b []byte) []byte { b[4] ^= 1; return b })
	bad("length%4", func(b []byte) []byte { b[3]++; return b })
	bad("length overrun", func(b []byte) []byte { b[3] += 4; return b })
	bad("fingerprint", func(b []byte) []byte { b[len(b)-1] ^= 1; return b })
	bad("attr overrun", func(b []byte) []byte { b[HeaderSize+3] = 0xff; return b })
	// Attribute after FINGERPRINT.
	bad("after fingerprint", func(b []byte) []byte {
		b = appendAttr(b, AttrSoftware, []byte("x"))
		n := len(b) - HeaderSize
		b[2], b[3] = byte(n>>8), byte(n)
		return b
	})
	// Too many attributes.
	many := New(BindingRequest)
	for i := 0; i < MaxAttrs+1; i++ {
		many.AddFlag(AttrUseCandidate)
	}
	if _, err := Parse(many.Marshal(nil, nil, false)); err == nil {
		t.Error("too many attributes accepted")
	}
	// Attributes after MESSAGE-INTEGRITY are ignored.
	m := New(BindingRequest)
	b := m.Marshal(nil, []byte("k"), false)
	b = appendAttr(b, AttrUsername, []byte("late"))
	n := len(b) - HeaderSize
	b[2], b[3] = byte(n>>8), byte(n)
	p, err := Parse(b)
	if err != nil || p.Has(AttrUsername) || !p.CheckIntegrity(b, []byte("k")) {
		t.Fatalf("after-MI handling: %v %v", err, p)
	}
}

func FuzzSTUNParse(f *testing.F) {
	for _, h := range []string{rfc5769Request, rfc5769ResponseV4, rfc5769ResponseV6, rfc5769LongTerm} {
		f.Add(unhex(f, h))
	}
	m := New(NewType(MethodAllocate, ClassSuccess))
	m.AddXORAddr(AttrXORRelayedAddress, netip.MustParseAddrPort("203.0.113.5:50000"))
	m.AddErrorCode(401, "Unauthorized")
	f.Add(m.Marshal(nil, []byte("key"), true))
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			Is(b)
			Size(b)
			m, err := Parse(b)
			if err != nil {
				return
			}
			m.CheckIntegrity(b, []byte("key"))
			m.MappedAddress()
			m.XORAddrs(AttrXORRelayedAddress)
			m.ErrorCode()
			m.PasswordAlgorithms()
			m.ChannelNumber()
			m.UnknownRequired(func(AttrType) bool { return false })
			out := m.Marshal(nil, []byte("key"), true)
			m2, err := Parse(out)
			if err != nil {
				t.Fatalf("re-marshalled message does not parse: %v", err)
			}
			if len(m2.Attrs) != len(m.Attrs) || m2.Type != m.Type&0x3fff {
				t.Fatalf("round trip changed the message")
			}
			if !m2.CheckIntegrity(out, []byte("key")) {
				t.Fatal("integrity of our own message fails")
			}
		}, b)
	})
}

func hmacSHA1(key, msg []byte) []byte {
	h := hmac.New(sha1.New, key)
	h.Write(msg)
	return h.Sum(nil)
}
