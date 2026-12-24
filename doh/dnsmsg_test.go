package doh

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"strings"
	"testing"
)

// testRR is a record for building test responses.
type testRR struct {
	name  string
	typ   uint16
	ttl   uint32
	data  []byte
	cname string // CNAME target (written compressed when it ends in the question name)
}

func appendName(b []byte, name string) []byte {
	if name != "" {
		for _, l := range strings.Split(name, ".") {
			b = append(b, byte(len(l)))
			b = append(b, l...)
		}
	}
	return append(b, 0)
}

// buildResponse answers query (as BuildQuery makes it) with rcode and
// records; owner names equal to the question are written as pointers to
// it (compression).
func buildResponse(t testing.TB, query []byte, rcode int, rrs []testRR) []byte {
	m, err := ParseMessage(query)
	if err != nil {
		t.Fatal(err)
	}
	q := m.Questions[0]
	b := make([]byte, headerLen)
	binary.BigEndian.PutUint16(b[2:], flagQR|flagRD|1<<7|uint16(rcode))
	binary.BigEndian.PutUint16(b[4:], 1)
	binary.BigEndian.PutUint16(b[6:], uint16(len(rrs)))
	b = appendName(b, q.Name)
	b = binary.BigEndian.AppendUint16(b, q.Type)
	b = binary.BigEndian.AppendUint16(b, q.Class)
	for _, rr := range rrs {
		if strings.EqualFold(rr.name, q.Name) {
			b = append(b, 0xc0, headerLen)
		} else {
			b = appendName(b, rr.name)
		}
		b = binary.BigEndian.AppendUint16(b, rr.typ)
		b = binary.BigEndian.AppendUint16(b, ClassINET)
		b = binary.BigEndian.AppendUint32(b, rr.ttl)
		data := rr.data
		if rr.typ == TypeCNAME {
			data = appendName(nil, rr.cname)
		}
		b = binary.BigEndian.AppendUint16(b, uint16(len(data)))
		b = append(b, data...)
	}
	return b
}

func TestBuildQuery(t *testing.T) {
	q, err := BuildQuery("www.Example.com.", TypeAAAA)
	if err != nil {
		t.Fatal(err)
	}
	if len(q)%paddingBlock != 0 {
		t.Fatalf("query of %d bytes is not padded to %d", len(q), paddingBlock)
	}
	m, err := ParseMessage(q)
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != 0 || m.Flags != flagRD || len(m.Questions) != 1 || m.Questions[0] != (Question{"www.Example.com", TypeAAAA, ClassINET}) {
		t.Fatalf("parsed query %+v", m)
	}
	for _, bad := range []string{"", ".", "a..b", "-ok.but space", strings.Repeat("a", 64) + ".com", strings.Repeat("a.", 127) + "com", "ex\x00ample.com", "é.com"} {
		if _, err := BuildQuery(bad, TypeA); err == nil {
			t.Errorf("BuildQuery(%q) accepted", bad)
		}
	}
}

func TestExtract(t *testing.T) {
	q, _ := BuildQuery("www.example.com", TypeA)
	resp := buildResponse(t, q, RCodeSuccess, []testRR{
		{name: "www.example.com", typ: TypeCNAME, ttl: 300, cname: "edge.cdn.test"},
		{name: "edge.cdn.test", typ: TypeA, ttl: 60, data: []byte{192, 0, 2, 1}},
		{name: "edge.cdn.test", typ: TypeA, ttl: 120, data: []byte{192, 0, 2, 2}},
		{name: "other.test", typ: TypeA, ttl: 1, data: []byte{10, 0, 0, 1}}, // not on the chain
	})
	a, err := extract(resp, "www.example.com", TypeA)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.addrs) != 2 || a.addrs[0] != netip.MustParseAddr("192.0.2.1") || a.ttl != 60 {
		t.Fatalf("answer %+v", a)
	}
	// NXDOMAIN, SERVFAIL, NODATA
	if _, err := extract(buildResponse(t, q, RCodeNXDomain, nil), "www.example.com", TypeA); !errors.Is(err, errNXDomain) {
		t.Fatalf("NXDOMAIN: %v", err)
	}
	var se *serverError
	if _, err := extract(buildResponse(t, q, RCodeServFail, nil), "www.example.com", TypeA); !errors.As(err, &se) {
		t.Fatalf("SERVFAIL: %v", err)
	}
	if _, err := extract(buildResponse(t, q, RCodeSuccess, nil), "www.example.com", TypeA); !errors.Is(err, errNoData) {
		t.Fatalf("NODATA: %v", err)
	}
	// question mismatch
	if _, err := extract(resp, "www.example.org", TypeA); !errors.Is(err, errBadQuestion) {
		t.Fatalf("wrong question: %v", err)
	}
	if _, err := extract(resp, "www.example.com", TypeAAAA); !errors.Is(err, errBadQuestion) {
		t.Fatalf("wrong type: %v", err)
	}
	// TC set
	tc := append([]byte(nil), resp...)
	tc[2] |= flagTC >> 8
	if _, err := extract(tc, "www.example.com", TypeA); !errors.Is(err, errTruncated) {
		t.Fatalf("TC: %v", err)
	}
	// a query is not a response
	if _, err := extract(q, "www.example.com", TypeA); !errors.Is(err, errNotResponse) {
		t.Fatalf("query as response: %v", err)
	}
	// bad A length
	bad := buildResponse(t, q, RCodeSuccess, []testRR{{name: "www.example.com", typ: TypeA, data: []byte{1, 2, 3}}})
	if _, err := extract(bad, "www.example.com", TypeA); err == nil {
		t.Fatal("3-byte A record accepted")
	}
}

func TestCNAMELoop(t *testing.T) {
	q, _ := BuildQuery("a.test", TypeA)
	resp := buildResponse(t, q, RCodeSuccess, []testRR{
		{name: "a.test", typ: TypeCNAME, cname: "b.test"},
		{name: "b.test", typ: TypeCNAME, cname: "a.test"},
	})
	if _, err := extract(resp, "a.test", TypeA); err == nil {
		t.Fatal("CNAME loop accepted")
	}
}

func TestParseMessageStrict(t *testing.T) {
	q, _ := BuildQuery("example.com", TypeA)
	good := buildResponse(t, q, RCodeSuccess, []testRR{{name: "example.com", typ: TypeA, data: []byte{192, 0, 2, 1}}})
	if _, err := ParseMessage(good); err != nil {
		t.Fatal(err)
	}
	cases := map[string][]byte{
		"short header": good[:11],
		"trailing":     append(append([]byte(nil), good...), 0),
		"truncated":    good[:len(good)-1],
	}
	// a pointer to itself (loop) as the answer's owner
	loop := append([]byte(nil), good...)
	qEnd := headerLen + len("\x07example\x03com\x00") + 4
	loop[qEnd], loop[qEnd+1] = 0xc0, byte(qEnd)
	cases["self pointer"] = loop
	// a forward pointer
	fwd := append([]byte(nil), good...)
	fwd[qEnd], fwd[qEnd+1] = 0xc0, byte(qEnd+2)
	cases["forward pointer"] = fwd
	// a pointer into the header
	hdr := append([]byte(nil), good...)
	hdr[qEnd], hdr[qEnd+1] = 0xc0, 2
	cases["pointer into header"] = hdr
	// label type 0x40
	ext := append([]byte(nil), good...)
	ext[headerLen] = 0x41
	cases["extended label"] = ext
	// counts that cannot fit
	big := append([]byte(nil), good...)
	binary.BigEndian.PutUint16(big[6:], 0xffff)
	cases["huge count"] = big
	// a 256-byte name
	long := make([]byte, headerLen)
	binary.BigEndian.PutUint16(long[4:], 1)
	for range 5 {
		long = append(long, 63)
		long = append(long, strings.Repeat("a", 63)...)
	}
	long = append(long, 0, 0, 1, 0, 1)
	cases["name too long"] = long
	for name, b := range cases {
		if _, err := ParseMessage(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func FuzzParseMessage(f *testing.F) {
	q, _ := BuildQuery("www.example.com", TypeHTTPS)
	f.Add(q)
	f.Add(buildResponse(f, q, RCodeSuccess, []testRR{
		{name: "www.example.com", typ: TypeCNAME, ttl: 5, cname: "x.example.net"},
		{name: "x.example.net", typ: TypeHTTPS, ttl: 5, data: sampleHTTPS()},
	}))
	qa, _ := BuildQuery("a.test", TypeA)
	f.Add(buildResponse(f, qa, RCodeSuccess, []testRR{{name: "a.test", typ: TypeA, data: []byte{1, 2, 3, 4}}}))
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := ParseMessage(b)
		if err != nil {
			return
		}
		for _, rr := range m.Answers {
			if rr.Type == TypeCNAME {
				m.cnameTarget(rr)
			}
			if rr.Type == TypeHTTPS || rr.Type == TypeSVCB {
				if s, err := ParseSVCB(rr.Data); err == nil && len(s.ECH) > 0 {
					ValidECHConfigList(s.ECH)
				}
			}
			if len(rr.Name) > 255 {
				t.Fatalf("name of %d bytes", len(rr.Name))
			}
		}
		if len(m.Questions) == 1 {
			extract(b, m.Questions[0].Name, m.Questions[0].Type)
		}
	})
}
