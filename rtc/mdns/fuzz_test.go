package mdns

import (
	"net/netip"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"browser/internal/fuzzcheck"
)

// FuzzMDNSMessage feeds arbitrary datagrams into the responder and
// resolver path of a live Conn (two registered names, one pending lookup,
// a populated cache) and checks the parser and state caps.
func FuzzMDNSMessage(f *testing.F) {
	link := newFakeLink()
	clk := newFakeClock()
	n := newFakeNet(link, "10.0.0.1", "fd00::1")
	c, err := OpenConfig(Config{Net: n, Clock: clk, Scheduler: clk, Rand: &seqReader{}, Limits: Limits{MaxCacheEntries: 8}})
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { c.Close() })
	name4, _ := c.Register(netip.MustParseAddr("10.0.0.1"))
	name6, _ := c.Register(netip.MustParseAddr("fd00::1"))

	qu := queryPacket(name6, typeAAAA)
	qu[len(qu)-2] |= 0x80
	var mq []byte
	mq = appendHeader(mq, 0, 2, 0, 0, 0)
	mq = append(appendName(mq, name4), 0, typeAAAA, 0, 1)
	mq = append(mq, 0xc0, 12, 0, typeANY, 0x80, 1) // compressed repeat
	for _, s := range [][]byte{
		queryPacket(name4, typeA), queryPacket(name4, typeAAAA), qu, mq,
		answerPkt(peerName, 120, false, "10.0.0.7"),
		additionalAfterUnrelated(), // G6: skip within the additional section
		answerPkt(peerName, 120, true, "192.168.0.3", "fd00::3"),
		answerPkt(peerName, 0, false, "10.0.0.7"),
		negativePacket(&record{name: peerName, addr: netip.MustParseAddr("10.0.0.8")}),
		answerPkt(name4, 120, false, "10.0.0.9"), // conflict with our own name
		{}, {0, 0, 0x84, 0},
	} {
		for _, sel := range []uint8{0, 0x81} {
			f.Add(s, sel)
		}
	}
	srcs := []netip.AddrPort{
		netip.MustParseAddrPort("10.0.0.66:5353"),
		netip.MustParseAddrPort("[fe80::66%eth0]:5353"),
		netip.MustParseAddrPort("8.8.8.8:5353"),
		netip.MustParseAddrPort("192.168.7.7:40000"),
	}
	f.Fuzz(func(t *testing.T, data []byte, sel uint8) {
		fuzzcheck.Run(t, func() {
			// Keep a lookup pending so answers reach the query path.
			c.startQuery(peerName)
			hop := 255
			switch sel >> 5 & 3 {
			case 1:
				hop = -1
			case 2:
				hop = 64
			}
			info := RecvInfo{From: srcs[int(sel)&3], HopLimit: hop}
			var p dnsmessage.Parser
			var m message
			c.mu.Lock()
			if c.active {
				c.handleLocked(c.socks[int(sel>>2)%len(c.socks)], &p, &m, data, info)
			}
			if len(m.questions) > maxQuestions || len(m.answers) > maxRecords {
				t.Fatalf("parser caps exceeded: %d questions, %d answers", len(m.questions), len(m.answers))
			}
			for _, a := range m.answers {
				if (a.rtype == typeA && !a.addr.Is4()) || (a.rtype == typeAAAA && !a.addr.Is6()) {
					t.Fatalf("record type/address mismatch %+v", a)
				}
			}
			if len(c.cache) > c.lim.MaxCacheEntries {
				t.Fatalf("cache holds %d entries", len(c.cache))
			}
			for _, s := range c.socks {
				if len(s.queue) > sendQueueCap {
					t.Fatalf("send queue holds %d packets", len(s.queue))
				}
			}
			if len(c.names) != 2 {
				t.Fatalf("registered names changed: %d", len(c.names))
			}
			c.mu.Unlock()
			if sel&0x80 != 0 {
				clk.Advance(time.Second)
			}
		}, data, sel)
	})
}
