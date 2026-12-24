package androidenv

import (
	"encoding/binary"
	"testing"
)

func TestParseNetwork(t *testing.T) {
	n := ParseNetwork(" 10.0.2.3, fe80::1%wlan0 ,bogus,0.0.0.0,::ffff:1.2.3.4", "hostname:dns.Example.ORG")
	if len(n.DNS) != 3 || n.DNS[0].String() != "10.0.2.3" || n.DNS[1].String() != "fe80::1" || n.DNS[2].String() != "1.2.3.4" {
		t.Fatalf("DNS = %v", n.DNS)
	}
	if n.PrivateDNS != PrivateDNSStrict || n.PrivateDNSHost != "dns.example.org" {
		t.Fatalf("private = %v %q", n.PrivateDNS, n.PrivateDNSHost)
	}
	if n := ParseNetwork("", "hostname:bad host"); n.PrivateDNS != PrivateDNSOff {
		t.Fatalf("bad host accepted")
	}
	if n := ParseNetwork("", "opportunistic"); n.PrivateDNS != PrivateDNSOpportunistic {
		t.Fatalf("opportunistic")
	}
}

func TestParseLocales(t *testing.T) {
	got := parseLocales("fr-FR, en-US,,x<y>,de")
	if len(got) != 3 || got[0] != "fr-FR" || got[2] != "de" {
		t.Fatalf("%v", got)
	}
}

func packTZ(names []string, blobs [][]byte) []byte {
	idx := 24
	data := idx + 52*len(names)
	b := make([]byte, data)
	copy(b, "tzdata2026a\x00")
	off := 0
	for i, n := range names {
		e := b[idx+52*i:]
		copy(e[:40], n)
		binary.BigEndian.PutUint32(e[40:], uint32(off))
		binary.BigEndian.PutUint32(e[44:], uint32(len(blobs[i])))
		off += len(blobs[i])
	}
	for _, x := range blobs {
		b = append(b, x...)
	}
	binary.BigEndian.PutUint32(b[12:], uint32(idx))
	binary.BigEndian.PutUint32(b[16:], uint32(data))
	binary.BigEndian.PutUint32(b[20:], uint32(len(b)))
	return b
}

func TestLookupTZData(t *testing.T) {
	b := packTZ([]string{"Europe/Paris", "UTC"}, [][]byte{[]byte("PARIS"), []byte("U")})
	if d, err := lookupTZData(b, "UTC"); err != nil || string(d) != "U" {
		t.Fatalf("UTC: %q %v", d, err)
	}
	if d, err := lookupTZData(b, "Europe/Paris"); err != nil || string(d) != "PARIS" {
		t.Fatalf("Paris: %q %v", d, err)
	}
	if _, err := lookupTZData(b, "Mars/Olympus"); err == nil {
		t.Fatal("unknown zone found")
	}
}

func FuzzLookupTZData(f *testing.F) {
	f.Add(packTZ([]string{"UTC"}, [][]byte{[]byte("x")}), "UTC")
	f.Add([]byte("tzdata"), "")
	f.Fuzz(func(t *testing.T, b []byte, name string) {
		d, err := lookupTZData(b, name)
		if err == nil && len(d) == 0 {
			t.Fatal("empty data without error")
		}
	})
}

func FuzzParseNetwork(f *testing.F) {
	f.Add("10.0.2.3,::1", "hostname:dns.google")
	f.Fuzz(func(t *testing.T, dns, private string) {
		n := ParseNetwork(dns, private)
		if len(n.DNS) > MaxDNSServers {
			t.Fatal("too many servers")
		}
	})
}
