package mdns

import (
	"encoding/binary"
	"net/netip"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

// additionalAfterUnrelated is a response with no answers whose additional
// section holds an unrelated record (a non-UUID name), then a record of an
// unsupported type for peerName, then peerName's A record.
func additionalAfterUnrelated() []byte {
	b := appendHeader(nil, flagsResponse, 0, 0, 0, 3)
	// "printer.local" TXT: not a UUID name.
	b = append(b, 7)
	b = append(b, "printer"...)
	b = append(b, 5)
	b = append(b, "local"...)
	b = append(b, 0)
	b = binary.BigEndian.AppendUint16(b, 16) // TXT
	b = binary.BigEndian.AppendUint16(b, classIN)
	b = binary.BigEndian.AppendUint32(b, 120)
	b = binary.BigEndian.AppendUint16(b, 4)
	b = append(b, 3, 'a', '=', 'b')
	// peerName TXT: right name, unsupported type.
	b = appendName(b, peerName)
	b = binary.BigEndian.AppendUint16(b, 16)
	b = binary.BigEndian.AppendUint16(b, classIN)
	b = binary.BigEndian.AppendUint32(b, 120)
	b = binary.BigEndian.AppendUint16(b, 1)
	b = append(b, 0)
	return appendAddrRR(b, &record{name: peerName, addr: netip.MustParseAddr("10.0.0.7")}, 120)
}

// Records skipped in the additional section must use the additional
// section's skip: the answer-section skip fails there with ErrSectionDone,
// which ended the walk and lost the address record after an unrelated one
// (G6 of the 2026-12-24 fuzz-gap static review).
func TestAdditionalSectionSkipsUnrelatedRecords(t *testing.T) {
	var p dnsmessage.Parser
	var m message
	if !parseMessage(&p, additionalAfterUnrelated(), &m) {
		t.Fatal("packet rejected")
	}
	want := netip.MustParseAddr("10.0.0.7")
	for _, a := range m.answers {
		if a.name == peerName && a.rtype == typeA && a.addr == want {
			return
		}
	}
	t.Fatalf("A record after unrelated additionals lost: %+v", m.answers)
}
