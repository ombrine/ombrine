package dnssd

import (
	"net/netip"
	"testing"
)

// Invalid or spoofed datagrams (wrong port, public source, unknown id,
// garbage) must not use up the reply budget: a real reply after 600 of
// them is still processed.
func TestInvalidPacketsKeepBudget(t *testing.T) {
	b := newBrowser([]string{"_ipp", "_tcp", "local"}, 8)
	b.sentIDs[7] = true
	good := respPacket(7, []rec{{name: svcName, typ: typePTR, data: ptrData("Real|" + svcName)}})
	wrongPort := netip.MustParseAddrPort("192.168.1.20:4000")
	public := netip.MustParseAddrPort("8.8.8.8:5353")
	for i := 0; i < 600; i++ {
		switch i % 4 {
		case 0:
			b.handle(good, wrongPort)
		case 1:
			b.handle(good, public)
		case 2:
			b.handle(respPacket(99, nil), printerAddr) // id never sent
		default:
			b.handle([]byte{1, 2, 3}, printerAddr)
		}
	}
	if b.packets != 0 {
		t.Fatalf("invalid datagrams counted as replies: %d", b.packets)
	}
	if !b.handle(good, printerAddr) || len(b.insts) != 1 {
		t.Fatalf("real reply ignored after invalid datagrams (insts %d)", len(b.insts))
	}
	// the raw datagram cap still bounds the work
	for i := 0; i < 2*maxDatagrams; i++ {
		b.handle([]byte{1}, printerAddr)
	}
	if b.datagrams != maxDatagrams {
		t.Fatalf("datagrams %d, cap %d", b.datagrams, maxDatagrams)
	}
}

// A compression pointer into the 12-byte header is rejected.
func TestPointerIntoHeader(t *testing.T) {
	msg := make([]byte, 12)
	copy(msg[2:], []byte{3, 'a', 'b', 'c', 0}) // a "name" inside the header
	msg = append(msg, 0xC0, 0x02)
	if _, _, ok := readName(msg, 12); ok {
		t.Fatal("pointer to offset 2 (header) accepted")
	}
	// a pointer to a name after the header still works
	msg = append(make([]byte, 12), 3, 'a', 'b', 'c', 0, 0xC0, 12)
	if l, _, ok := readName(msg, 17); !ok || len(l) != 1 || l[0] != "abc" {
		t.Fatalf("valid pointer: %v %v", l, ok)
	}
}
