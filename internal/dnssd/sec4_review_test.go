package dnssd

import (
	"net/netip"
	"testing"
)

// PRT-6 [Medium]: a remote LAN mDNS responder must not be able to inject
// loopback (127.0.0.1 / ::1) or cloud-metadata (169.254.169.254) addresses.
func TestSec4RejectsRemoteLoopbackAndIMDS(t *testing.T) {
	svc, typ, _ := parseServiceType("_ipp._tcp")
	b := newBrowser(svc, 16)
	b.sentIDs[42] = true

	lanFrom := netip.MustParseAddrPort("192.168.1.50:5353")
	pkt := respPacket(42, []rec{
		{name: "_ipp|_tcp|local", typ: typePTR, data: ptrData("Rogue|_ipp|_tcp|local")},
		{name: "Rogue|_ipp|_tcp|local", typ: typeSRV, data: srvData(8080, "rogue|local")},
		{name: "rogue|local", typ: typeA, data: []byte{127, 0, 0, 1}},
		{name: "rogue|local", typ: typeA, data: []byte{169, 254, 169, 254}},
		{name: "rogue|local", typ: typeAAAA, data: netip.MustParseAddr("::1").AsSlice()},
	})
	b.handle(pkt, lanFrom)
	got := b.results(typ, 16)
	if len(got) != 0 {
		t.Errorf("remote LAN responder injected forbidden addresses: %+v", got)
	}
}
