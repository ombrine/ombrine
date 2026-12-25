package mdns

import (
	"context"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// TestSecCacheNotThrashedByInvalidOrUnsolicited verifies that:
//  1. Unsolicited mDNS responses with invalid addresses (0.0.0.0, 127.0.0.1) or
//     random unqueried UUIDs do not evict legitimate cached entries.
//  2. An expired positive record does not permanently block subsequent NSEC
//     negative caching.
func TestSecCacheNotThrashedByInvalidOrUnsolicited(t *testing.T) {
	e := newEnv()
	a, _ := e.open(t, "10.0.0.1", "fd00::1", Limits{MaxCacheEntries: 4})
	b, _ := e.open(t, "10.0.0.2", "fd00::2", Limits{MaxCacheEntries: 4})

	// Populate a legitimate resolved entry in b's cache.
	name, rel := a.Register(netip.MustParseAddr("10.0.0.1"))
	if name == "" {
		t.Fatal("Register returned empty name")
	}
	defer rel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ch := resolveAsync(b, ctx, name)
	e.clk.Advance(100 * time.Millisecond)
	res := waitResult(t, ch)
	if res.err != nil || res.addr != netip.MustParseAddr("10.0.0.1") {
		t.Fatalf("initial resolve failed: %v %v", res.addr, res.err)
	}

	// Flood b with unsolicited responses for 16 random UUIDs (some with invalid
	// 127.0.0.1, some with LAN 10.0.0.99).
	for i := 0; i < 16; i++ {
		rndName := fmt.Sprintf("aaaaaaaa-aaaa-4aaa-8aaa-%012x.local", i+1)
		ip := [4]byte{10, 0, 0, byte(20 + i)}
		if i%2 == 0 {
			ip = [4]byte{127, 0, 0, 1}
		}
		mb := dnsmessage.NewBuilder(nil, dnsmessage.Header{Response: true, Authoritative: true})
		_ = mb.StartAnswers()
		dn, _ := dnsmessage.NewName(rndName + ".")
		_ = mb.AResource(dnsmessage.ResourceHeader{Name: dn, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 120}, dnsmessage.AResource{A: ip})
		pkt, _ := mb.Finish()
		b.mu.Lock()
		var p dnsmessage.Parser
		var m message
		if parseMessage(&p, pkt, &m) {
			b.learnLocked(&m)
		}
		b.mu.Unlock()
	}

	// Legitimate cached entry must still be present (not evicted by unsolicited flood).
	b.mu.Lock()
	_, stillCached := b.cache[name]
	b.mu.Unlock()
	if !stillCached {
		t.Fatalf("legitimate cached entry %s was evicted by unsolicited/invalid mDNS responses", name)
	}

	// Advance past TTL (120s) so the positive A record expires, then feed an NSEC
	// negative record; it must populate negative state rather than being ignored.
	e.clk.Advance(130 * time.Second)
	b.mu.Lock()
	b.learnLocked(&message{
		answers: []answer{{name: name, rtype: typeNSEC, has4: false, has6: false, ttl: 120}},
	})
	ce := b.cache[name]
	negSet := ce != nil && ce.v4.neg && e.clk.Now().Before(ce.v4.exp)
	b.mu.Unlock()
	if !negSet {
		t.Fatalf("expired positive cache entry blocked NSEC negative caching")
	}
}
