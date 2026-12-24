package doh

import (
	"context"
	"encoding/binary"
	"testing"
)

// Regression tests for the doh defensive security review.

// NET-SR-03: localhost and *.localhost must resolve locally to loopback
// without ever querying the system DNS resolver or DoH server (RFC 6761 §6.3).
func TestSecDoHLocalhostPinnedNoSystemLeak(t *testing.T) {
	d := newTestDoH(t)
	sys := &sysResolver{}
	r := newTestResolver(t, d, ModeStrict, true, sys)

	for _, host := range []string{"localhost", "evil.localhost", "a.b.localhost."} {
		res, err := r.Resolve(context.Background(), host)
		if err != nil {
			t.Fatalf("Resolve(%q): %v", host, err)
		}
		if len(res.Addrs) == 0 {
			t.Fatalf("Resolve(%q): no addresses", host)
		}
		for _, a := range res.Addrs {
			if !a.IsLoopback() {
				t.Errorf("Resolve(%q) returned non-loopback %s", host, a)
			}
		}
	}
	if asked := sys.asked(); len(asked) != 0 {
		t.Errorf("system resolver was queried for *.localhost in ModeStrict: %v", asked)
	}
	if n := d.queries.Load(); n != 0 {
		t.Errorf("DoH server was queried %d times for *.localhost", n)
	}
}

// NET-SR-12: multiple trailing dots must not bypass MayProbe or leak
// single-label queries to the plaintext system resolver in ModeStrict.
func TestSecDoHMultiDotStrictModeNoLeak(t *testing.T) {
	d := newTestDoH(t)
	sys := &sysResolver{}
	r := newTestResolver(t, d, ModeStrict, true, sys)

	for _, host := range []string{"secretterm..", "secretterm..."} {
		if r.MayProbe(host) {
			t.Errorf("MayProbe(%q) = true in ModeStrict, want false", host)
		}
		if _, err := r.Resolve(context.Background(), host); err == nil {
			t.Errorf("Resolve(%q) succeeded, want error", host)
		}
	}
	if asked := sys.asked(); len(asked) != 0 {
		t.Errorf("multi-dot names leaked to plaintext system resolver in ModeStrict: %v", asked)
	}
}

// NET-SR-13: duplicate A/AAAA records in a DNS answer must be deduplicated.
func TestSecDoHDedupIPs(t *testing.T) {
	q, err := BuildQuery("dup.example", TypeA)
	if err != nil {
		t.Fatal(err)
	}
	// Build a valid DNS response containing 8 identical A records for 192.0.2.1.
	var resp []byte
	resp = append(resp, 0, 0) // ID 0
	resp = binary.BigEndian.AppendUint16(resp, flagQR|flagRD)
	resp = binary.BigEndian.AppendUint16(resp, 1) // QDCOUNT
	resp = binary.BigEndian.AppendUint16(resp, 8) // ANCOUNT
	resp = binary.BigEndian.AppendUint16(resp, 0) // NSCOUNT
	resp = binary.BigEndian.AppendUint16(resp, 0) // ARCOUNT
	// Question from query (skip 12-byte header, copy name + qtype + qclass).
	qEnd := 12
	for q[qEnd] != 0 {
		qEnd += 1 + int(q[qEnd])
	}
	qEnd += 1 + 4
	resp = append(resp, q[12:qEnd]...)
	for range 8 {
		resp = binary.BigEndian.AppendUint16(resp, 0xc00c) // pointer to question name
		resp = binary.BigEndian.AppendUint16(resp, TypeA)
		resp = binary.BigEndian.AppendUint16(resp, ClassINET)
		resp = binary.BigEndian.AppendUint32(resp, 60)
		resp = binary.BigEndian.AppendUint16(resp, 4)
		resp = append(resp, 192, 0, 2, 1)
	}
	ans, err := extract(resp, "dup.example", TypeA)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if len(ans.addrs) != 1 {
		t.Errorf("extract returned %d duplicate IPs, want 1", len(ans.addrs))
	}
}
