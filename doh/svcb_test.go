package doh

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net/netip"
	"testing"
	"time"
)

// svcParam appends one SvcParam.
func svcParam(b []byte, key uint16, v []byte) []byte {
	b = binary.BigEndian.AppendUint16(b, key)
	b = binary.BigEndian.AppendUint16(b, uint16(len(v)))
	return append(b, v...)
}

// testECHList is a syntactically valid ECHConfigList with a pkLen-byte
// key of 9s (a valid X25519 key; not a valid point for the NIST curves).
func testECHList(kem uint16, pkLen int, ext []byte) []byte {
	return testECHListKey(kem, bytes.Repeat([]byte{9}, pkLen), "public.example", ext)
}

// testECHListKey is an ECHConfigList of one configuration.
func testECHListKey(kem uint16, pk []byte, publicName string, ext []byte) []byte {
	var c []byte
	c = append(c, 7)
	c = binary.BigEndian.AppendUint16(c, kem)
	c = binary.BigEndian.AppendUint16(c, uint16(len(pk)))
	c = append(c, pk...)
	c = binary.BigEndian.AppendUint16(c, 8)
	c = append(c, 0, 1, 0, 1, 0, 1, 0, 3)
	c = append(c, 0, byte(len(publicName)))
	c = append(c, publicName...)
	c = binary.BigEndian.AppendUint16(c, uint16(len(ext)))
	c = append(c, ext...)
	cfg := binary.BigEndian.AppendUint16(nil, 0xfe0d)
	cfg = binary.BigEndian.AppendUint16(cfg, uint16(len(c)))
	cfg = append(cfg, c...)
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(cfg))), cfg...)
}

// sampleHTTPS is "1 . alpn=h3,h2 ipv4hint=192.0.2.7 ech=... ipv6hint=2001:db8::7".
func sampleHTTPS() []byte {
	b := []byte{0, 1, 0}
	b = svcParam(b, svcALPN, []byte("\x02h3\x02h2"))
	b = svcParam(b, svcIPv4Hint, []byte{192, 0, 2, 7})
	b = svcParam(b, svcECH, testECHList(0x0020, 32, nil))
	b = svcParam(b, svcIPv6Hint, netip.MustParseAddr("2001:db8::7").AsSlice())
	return b
}

func TestParseSVCB(t *testing.T) {
	s, err := ParseSVCB(sampleHTTPS())
	if err != nil {
		t.Fatal(err)
	}
	if s.Priority != 1 || s.Target != "" || len(s.ALPN) != 2 || s.ALPN[1] != "h2" ||
		len(s.IPv4Hint) != 1 || s.IPv4Hint[0] != netip.MustParseAddr("192.0.2.7") ||
		len(s.IPv6Hint) != 1 || !ValidECHConfigList(s.ECH) {
		t.Fatalf("parsed %+v", s)
	}
	// AliasMode with a target
	alias := append([]byte{0, 0}, appendName(nil, "svc.example.net")...)
	if s, err := ParseSVCB(alias); err != nil || s.Priority != 0 || s.Target != "svc.example.net" {
		t.Fatalf("alias: %+v %v", s, err)
	}
	bad := map[string][]byte{
		"keys out of order":       svcParam(svcParam([]byte{0, 1, 0}, svcPort, []byte{1, 187}), svcALPN, []byte("\x02h2")),
		"duplicate key":           svcParam(svcParam([]byte{0, 1, 0}, svcALPN, []byte("\x02h2")), svcALPN, []byte("\x02h3")),
		"empty alpn id":           svcParam([]byte{0, 1, 0}, svcALPN, []byte{0}),
		"alpn overrun":            svcParam([]byte{0, 1, 0}, svcALPN, []byte{5, 'h'}),
		"port length":             svcParam([]byte{0, 1, 0}, svcPort, []byte{1}),
		"ipv4hint length":         svcParam([]byte{0, 1, 0}, svcIPv4Hint, []byte{1, 2, 3}),
		"ipv6hint length":         svcParam([]byte{0, 1, 0}, svcIPv6Hint, make([]byte, 15)),
		"no-default-alpn value":   svcParam(svcParam([]byte{0, 1, 0}, svcALPN, []byte("\x02h2")), svcNoDefaultALPN, []byte{1}),
		"no-default-alpn alone":   svcParam([]byte{0, 1, 0}, svcNoDefaultALPN, nil),
		"mandatory missing key":   svcParam([]byte{0, 1, 0}, svcMandatory, []byte{0, 1}),
		"mandatory lists itself":  svcParam([]byte{0, 1, 0}, svcMandatory, []byte{0, 0}),
		"param header overrun":    []byte{0, 1, 0, 0, 1, 0},
		"param value overrun":     []byte{0, 1, 0, 0, 1, 0, 9, 2, 'h', '2'},
		"compressed target":       []byte{0, 1, 0xc0, 12},
		"short":                   []byte{0, 1},
		"empty ech":               svcParam([]byte{0, 1, 0}, svcECH, nil),
		"reserved key 65535":      svcParam([]byte{0, 1, 0}, 65535, nil),
		"label overruns the data": []byte{0, 1, 5, 'a'},
	}
	for name, b := range bad {
		if _, err := ParseSVCB(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// a mandatory key we do not know: the record is to be ignored
	unk := svcParam([]byte{0, 1, 0}, svcMandatory, []byte{0, 9})
	unk = svcParam(unk, 9, []byte("x"))
	if _, err := ParseSVCB(unk); !errors.Is(err, ErrUnsupportedMandatory) {
		t.Fatalf("unknown mandatory key: %v", err)
	}
	// an unknown optional key is skipped
	opt := svcParam(svcParam([]byte{0, 1, 0}, svcALPN, []byte("\x02h2")), 99, []byte("x"))
	if _, err := ParseSVCB(opt); err != nil {
		t.Fatalf("unknown optional key: %v", err)
	}
}

func TestValidECHConfigList(t *testing.T) {
	if !ValidECHConfigList(testECHList(0x0020, 32, nil)) {
		t.Fatal("valid X25519 list rejected")
	}
	if !ValidECHConfigList(testECHListKey(0x0010, testP256Key(t), "public.example", []byte{0, 5, 0, 0})) {
		t.Fatal("valid P-256 list with an optional extension rejected")
	}
	bad := map[string][]byte{
		"unknown KEM":         testECHList(0x0099, 32, nil),
		"wrong key size":      testECHList(0x0020, 31, nil),
		"mandatory extension": testECHList(0x0020, 32, []byte{0x80, 1, 0, 0}),
		"empty":               {0, 0},
		"length mismatch":     append(testECHList(0x0020, 32, nil), 0),
		"truncated":           testECHList(0x0020, 32, nil)[:20],
	}
	for name, b := range bad {
		if ValidECHConfigList(b) {
			t.Errorf("%s: accepted", name)
		}
	}
	// an unknown version is skipped, a known one after it is used
	other := []byte{0xfe, 0x0a, 0, 2, 1, 2}
	good := testECHList(0x0020, 32, nil)[2:]
	both := append(append([]byte{}, other...), good...)
	list := append(binary.BigEndian.AppendUint16(nil, uint16(len(both))), both...)
	if !ValidECHConfigList(list) {
		t.Fatal("list with an unknown version first rejected")
	}
}

func FuzzParseSVCB(f *testing.F) {
	f.Add(sampleHTTPS())
	f.Add(append([]byte{0, 0}, appendName(nil, "svc.example.net")...))
	f.Fuzz(func(t *testing.T, b []byte) {
		s, err := ParseSVCB(b)
		if err != nil {
			return
		}
		if len(s.ALPN) > 16 || len(s.IPv4Hint) > 16 || len(s.IPv6Hint) > 16 {
			t.Fatal("unbounded hint lists")
		}
		ValidECHConfigList(s.ECH)
	})
}

func FuzzECHConfigList(f *testing.F) {
	f.Add(testECHList(0x0020, 32, nil))
	f.Add(testECHList(0x0010, 65, []byte{0, 5, 0, 0}))
	f.Fuzz(func(t *testing.T, b []byte) { ValidECHConfigList(b) })
}

// RFC 9460 details: port=0 is a port, not "no port"; a record whose
// mandatory ECH cannot be used is ignored; TTLs with the high bit set
// are 0 (RFC 2181 section 8).
func TestSVCBPortMandatoryECHAndTTL(t *testing.T) {
	port0 := svcParam([]byte{0, 1, 0}, svcPort, []byte{0, 0})
	s, err := ParseSVCB(port0)
	if err != nil || !s.HasPort || s.Port != 0 {
		t.Fatalf("port=0: %+v %v", s, err)
	}
	if pickService("example.com", []*SVCB{s}, true) != nil {
		t.Fatal("port=0 record used as port 443")
	}
	if s, _ := ParseSVCB(svcParam([]byte{0, 1, 0}, svcPort, []byte{1, 187})); pickService("example.com", []*SVCB{s}, true) == nil {
		t.Fatal("port=443 record ignored")
	}

	mandECH := func(ech []byte) *SVCB {
		b := svcParam([]byte{0, 1, 0}, svcMandatory, []byte{0, svcECH})
		b = svcParam(b, svcIPv4Hint, []byte{192, 0, 2, 9})
		b = svcParam(b, svcECH, ech)
		s, err := ParseSVCB(b)
		if err != nil || !s.MandatoryECH {
			t.Fatalf("mandatory=ech: %+v %v", s, err)
		}
		return s
	}
	noAddrs := func() (*queryResult, *queryResult) {
		return &queryResult{qtype: TypeA, err: errNoData}, &queryResult{qtype: TypeAAAA, err: errNoData}
	}
	for name, tc := range map[string]struct {
		ech []byte
		on  bool
	}{
		"unusable ECH": {[]byte{0xde, 0xad, 0xbe, 0xef}, true},
		"ECH off":      {testECHList(0x0020, 32, nil), false},
	} {
		v4, v6 := noAddrs()
		res, err := combine("example.com", v4, v6, &queryResult{qtype: TypeHTTPS, a: answer{svcb: []*SVCB{mandECH(tc.ech)}, ttl: 60}}, tc.on)
		if err == nil || len(res.Addrs) != 0 {
			t.Errorf("%s: record with mandatory ech used: %+v %v", name, res, err)
		}
	}
	v4, v6 := noAddrs()
	res, err := combine("example.com", v4, v6, &queryResult{qtype: TypeHTTPS, a: answer{svcb: []*SVCB{mandECH(testECHList(0x0020, 32, nil))}, ttl: 60}}, true)
	if err != nil || len(res.Addrs) != 1 || len(res.ECHConfigList) == 0 {
		t.Fatalf("usable mandatory ech: %+v %v", res, err)
	}

	q, _ := BuildQuery("ttl.example", TypeA)
	for _, ttl := range []uint32{0x80000000, 0xffffffff} {
		raw := buildResponse(t, q, RCodeSuccess, []testRR{{name: "ttl.example", typ: TypeA, ttl: ttl, data: []byte{192, 0, 2, 1}}})
		a, err := extract(raw, "ttl.example", TypeA)
		if err != nil {
			t.Fatal(err)
		}
		res, err := combine("ttl.example", &queryResult{qtype: TypeA, a: a}, nil, nil, false)
		if err != nil || res.TTL != time.Second { // 0, reported as the minimum
			t.Errorf("TTL %#x: got %v, want 0 (1s)", ttl, res.TTL)
		}
	}
}
