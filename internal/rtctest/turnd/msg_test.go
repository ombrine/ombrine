package turnd

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"net/netip"
	"strings"
	"testing"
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

// RFC 5769 test vectors.
const (
	rfc5769Request = `
00 01 00 58 21 12 a4 42 b7 e7 a7 01 bc 34 d6 86 fa 87 df ae
80 22 00 10 53 54 55 4e 20 74 65 73 74 20 63 6c 69 65 6e 74
00 24 00 04 6e 00 01 ff
80 29 00 08 93 2f f9 b1 51 26 3b 36
00 06 00 09 65 76 74 6a 3a 68 36 76 59 20 20 20
00 08 00 14 9a ea a7 0c bf d8 cb 56 78 1e f2 b5 b2 d3 f2 49 c1 b5 71 a2
80 28 00 04 e5 7a 3b cf`
	rfc5769Resp4 = `
01 01 00 3c 21 12 a4 42 b7 e7 a7 01 bc 34 d6 86 fa 87 df ae
80 22 00 0b 74 65 73 74 20 76 65 63 74 6f 72 20
00 20 00 08 00 01 a1 47 e1 12 a6 43
00 08 00 14 2b 91 f5 99 fd 9e 90 c3 8c 74 89 f9 2a f9 ba 53 f0 6b e7 d7
80 28 00 04 c0 7d 4c 96`
	rfc5769Resp6 = `
01 01 00 48 21 12 a4 42 b7 e7 a7 01 bc 34 d6 86 fa 87 df ae
80 22 00 0b 74 65 73 74 20 76 65 63 74 6f 72 20
00 20 00 14 00 02 a1 47 01 13 a9 fa a5 d3 f1 79 bc 25 f4 b5 be d2 b9 d9
00 08 00 14 a3 82 95 4e 4b e6 7b f1 17 84 c9 7c 82 92 c2 75 bf e3 ed 41
80 28 00 04 c8 fb 0b 4c`
	rfc5769LongTerm = `
00 01 00 60 21 12 a4 42 78 ad 34 33 c6 ad 72 c0 29 da 41 2e
00 06 00 12 e3 83 9e e3 83 88 e3 83 aa e3 83 83 e3 82 af e3 82 b9 00 00
00 15 00 1c 66 2f 2f 34 39 39 6b 39 35 34 64 36 4f 4c 33 34 6f 4c 39 46 53 54 76 79 36 34 73 41
00 14 00 0b 65 78 61 6d 70 6c 65 2e 6f 72 67 00
00 08 00 14 f6 70 24 65 6d d6 4a 3e 02 b8 e0 71 2e 85 c9 a2 8c a8 96 66`
)

func TestRFC5769SampleRequest(t *testing.T) {
	raw := unhex(t, rfc5769Request)
	m, err := parseMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if m.method != methodBinding || m.class != classRequest {
		t.Fatalf("type %x/%d", m.method, m.class)
	}
	if !m.checkFingerprint() {
		t.Fatal("fingerprint")
	}
	if !m.checkIntegrity([]byte("VOkJxbRl1RmTxUk/WvJxBt")) {
		t.Fatal("integrity")
	}
	if m.checkIntegrity([]byte("VOkJxbRl1RmTxUk/WvJxBT")) {
		t.Fatal("integrity with wrong key")
	}
	if u, _ := m.get(attrUsername); string(u) != "evtj:h6vY" {
		t.Fatalf("username %q", u)
	}
	if len(m.unknownRequired()) != 0 {
		t.Fatalf("unknown %v", m.unknownRequired())
	}
	// The builder reproduces the vector byte for byte (padding with
	// spaces as in the RFC aside: rebuild with the same padding bytes).
	b := newBuilder(methodBinding, classRequest, m.tid)
	b.add(attrSoftware, []byte("STUN test client"))
	b.add(attrPriority, unhex(t, "6e0001ff"))
	b.add(attrICEControlled, unhex(t, "932ff9b151263b36"))
	b.add(attrUsername, []byte("evtj:h6vY"))
	copy(b.b[len(b.b)-3:], "   ") // the RFC pads with 0x20
	b.addIntegrity([]byte("VOkJxbRl1RmTxUk/WvJxBt"))
	b.addFingerprint()
	if !bytes.Equal(b.bytes(), raw) {
		t.Fatalf("builder\n got %x\nwant %x", b.bytes(), raw)
	}
}

func TestRFC5769Responses(t *testing.T) {
	for _, tc := range []struct {
		vec  string
		want string
	}{
		{rfc5769Resp4, "192.0.2.1:32853"},
		{rfc5769Resp6, "[2001:db8:1234:5678:11:2233:4455:6677]:32853"},
	} {
		raw := unhex(t, tc.vec)
		m, err := parseMessage(raw)
		if err != nil {
			t.Fatal(err)
		}
		if m.class != classSuccess || !m.checkFingerprint() || !m.checkIntegrity([]byte("VOkJxbRl1RmTxUk/WvJxBt")) {
			t.Fatalf("%s: class %d fp %v", tc.want, m.class, m.checkFingerprint())
		}
		v, _ := m.get(attrXORMappedAddress)
		got, err := parseXORAddr(v, m.tid)
		if err != nil || got != netip.MustParseAddrPort(tc.want) {
			t.Fatalf("xor-mapped %v %v want %s", got, err, tc.want)
		}
		if enc := appendXORAddr(nil, got, m.tid); !bytes.Equal(enc, v) {
			t.Fatalf("re-encode %x want %x", enc, v)
		}
	}
}

func TestRFC5769LongTerm(t *testing.T) {
	raw := unhex(t, rfc5769LongTerm)
	m, err := parseMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := m.get(attrUsername)
	r, _ := m.get(attrRealm)
	n, _ := m.get(attrNonce)
	if string(u) != "\u30DE\u30C8\u30EA\u30C3\u30AF\u30B9" || string(r) != "example.org" || string(n) != "f//499k954d6OL34oL9FSTvy64sA" {
		t.Fatalf("attrs %q %q %q", u, r, n)
	}
	// The password "The<U+00AD>M<U+00AA>tr<U+2168>" is "TheMatrIX" after
	// SASLprep.
	key := md5.Sum([]byte(string(u) + ":" + string(r) + ":TheMatrIX"))
	if !m.checkIntegrity(key[:]) {
		t.Fatal("long-term integrity")
	}
}

func TestTypeEncoding(t *testing.T) {
	for _, c := range []struct {
		m     uint16
		class uint8
		want  uint16
	}{
		{methodBinding, classRequest, 0x0001},
		{methodBinding, classSuccess, 0x0101},
		{methodBinding, classError, 0x0111},
		{methodAllocate, classRequest, 0x0003},
		{methodAllocate, classError, 0x0113},
		{methodSend, classIndication, 0x0016},
		{methodData, classIndication, 0x0017},
		{methodChannelBind, classSuccess, 0x0109},
		{0xFFF, classError, 0x3FFF},
	} {
		if got := msgType(c.m, c.class); got != c.want {
			t.Errorf("msgType(%x,%d) = %04x want %04x", c.m, c.class, got, c.want)
		}
		if m, cl := splitType(c.want); m != c.m || cl != c.class {
			t.Errorf("splitType(%04x) = %x,%d", c.want, m, cl)
		}
	}
}

func TestParseRejects(t *testing.T) {
	good := unhex(t, rfc5769Request)
	cases := map[string][]byte{
		"short":    good[:19],
		"top bits": append([]byte{0x80}, good[1:]...),
		"cookie":   append(append(append([]byte{}, good[:4]...), 0, 0, 0, 0), good[8:]...),
		"length":   good[:len(good)-4],
		"after fp": append(append([]byte{}, good...), 0, 0, 0, 0),
		"attr overrun": func() []byte {
			b := append([]byte{}, good[:24]...)
			b[3] = 4
			b[22], b[23] = 0, 9
			return b
		}(),
	}
	for name, b := range cases {
		if _, err := parseMessage(b); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	// Too many attributes.
	b := newBuilder(methodBinding, classRequest, [12]byte{})
	for i := 0; i <= maxAttrs; i++ {
		b.add(attrSoftware, nil)
	}
	if _, err := parseMessage(b.bytes()); err == nil {
		t.Error("too many attributes parsed")
	}
}

func TestIntegrity256AndTruncation(t *testing.T) {
	key := []byte("k")
	b := newBuilder(methodAllocate, classRequest, [12]byte{1, 2, 3})
	b.add(attrUsername, []byte("u"))
	b.addIntegrity256(key)
	b.addFingerprint()
	m, err := parseMessage(b.bytes())
	if err != nil || !m.checkIntegrity256(key) || !m.checkFingerprint() {
		t.Fatalf("sha256 integrity: %v", err)
	}
	if m.checkIntegrity256([]byte("x")) {
		t.Fatal("wrong key accepted")
	}
	// Attributes after MESSAGE-INTEGRITY are ignored.
	b2 := newBuilder(methodBinding, classRequest, [12]byte{})
	b2.addIntegrity(key)
	b2.add(attrSoftware, []byte("ignored"))
	m2, err := parseMessage(b2.bytes())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m2.get(attrSoftware); ok {
		t.Fatal("attribute after MI kept")
	}
}

func TestFramer(t *testing.T) {
	var frames [][]byte
	emit := func(f []byte) { frames = append(frames, append([]byte(nil), f...)) }
	stun := unhex(t, rfc5769Request)
	cd := appendChannelData(nil, 0x4001, []byte("hello"), true)
	if len(cd) != 12 {
		t.Fatalf("padded channel data %d bytes", len(cd))
	}
	stream := append(append(append([]byte{}, stun...), cd...), stun...)
	for chunk := 1; chunk <= len(stream); chunk++ {
		frames = nil
		f := newFramer(256)
		for i := 0; i < len(stream); i += chunk {
			if err := f.push(stream[i:min(i+chunk, len(stream))], emit); err != nil {
				t.Fatalf("chunk %d: %v", chunk, err)
			}
		}
		if len(frames) != 3 || !bytes.Equal(frames[0], stun) || !bytes.Equal(frames[1], cd) {
			t.Fatalf("chunk %d: %d frames", chunk, len(frames))
		}
	}
	if err := newFramer(64).push(stun, emit); err == nil {
		t.Fatal("frame over the buffer accepted")
	}
	if err := newFramer(64).push([]byte{0x80, 0, 0, 0}, emit); err == nil {
		t.Fatal("bad first bits accepted")
	}
	if err := newFramer(64).push([]byte{0x50, 0, 0, 0}, emit); err == nil {
		t.Fatal("reserved channel accepted")
	}
}
