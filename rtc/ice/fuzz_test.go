package ice

import (
	"encoding/binary"
	"net/netip"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/rtc"
	"browser/rtc/stun"
)

// connectedPair builds two connected agents on a quiet network.
func connectedPair(t *testing.T) (*env, *peer, *peer) {
	e := newEnv(t, 21)
	ha := e.host(nil, "a", "198.51.100.10", 5*time.Millisecond)
	hb := e.host(nil, "b", "198.51.100.20", 5*time.Millisecond)
	a := e.agent("a", ha, true, nil)
	b := e.agent("b", hb, false, nil)
	connect(a, b)
	if !e.run([]*peer{a, b}, 5*time.Second, bothConnected(a, b)) {
		t.Fatal("not connected")
	}
	return e, a, b
}

func FuzzICEAgentPackets(f *testing.F) {
	m := stun.New(stun.BindingRequest)
	m.AddString(stun.AttrUsername, "x:y")
	f.Add(m.Marshal(nil, []byte("k"), true), uint8(0))
	f.Add([]byte{0x16, 0xfe, 0xfd, 0, 0}, uint8(1))
	attrs := []byte{0x00, 0x24, 0x00, 0x04, 0x6e, 0x00, 0x01, 0xff, 0x00, 0x25, 0x00, 0x00}
	f.Add(attrs, uint8(2))
	f.Add(append([]byte{0x00, 0x20, 0x00, 0x08, 0x00, 0x01, 0xa1, 0x47, 0xe1, 0x12, 0xa6, 0x43}, attrs...), uint8(3))
	f.Fuzz(func(t *testing.T, data []byte, mode uint8) {
		fuzzcheck.Run(t, func() {
			e, a, b := connectedPair(t)
			now := e.clk.Now()
			sel := a.a.sendPair()
			if sel == nil {
				t.Fatal("no pair")
			}
			base := sel.local
			validated := sel.remote.addr
			inject := func(pkt []byte, from netip.AddrPort) {
				if len(pkt) > rtc.BufferSize-1 {
					pkt = pkt[:rtc.BufferSize-1]
				}
				buf := rtc.GetBuffer()
				copy(buf.Space(), pkt)
				buf.SetLen(len(pkt))
				a.a.handleDatagram(now, base.sock, buf, from)
			}
			switch mode % 5 {
			case 0:
				inject(data, validated)
			case 1:
				inject(data, netip.MustParseAddrPort("192.0.2.200:4444"))
			case 2, 4:
				// data as the attributes of an authenticated request.
				pkt := withAttrs(stun.BindingRequest, stun.NewTransactionID(), data, []byte(a.pwd), a.ufrag+":"+b.ufrag)
				from := validated
				if mode%5 == 4 {
					from = netip.MustParseAddrPort("192.0.2.201:5555")
				}
				inject(pkt, from)
			case 3:
				// data as the attributes of a response to an outstanding
				// check (consent or connectivity).
				for id, ref := range a.a.txs {
					if ref.pair == nil {
						continue
					}
					inject(withAttrs(stun.BindingSuccess, id, data, []byte(b.pwd), ""), ref.pair.remote.addr)
					inject(withAttrs(stun.BindingError, id, data, []byte(b.pwd), ""), ref.pair.remote.addr)
					break
				}
			}
			e.run([]*peer{a, b}, 200*time.Millisecond, nil)
			a.a.Stats()
			a.a.Send([]byte("still alive"))
			if len(a.a.recvQ) > maxRecvQueue || len(a.a.cur.remotes) > a.a.lim.MaxRemoteCandidates || len(a.a.cur.pairs) > a.a.lim.MaxCandidatePairs {
				t.Fatal("bounds exceeded")
			}
			a.a.Close()
			b.a.Close()
		}, data, mode)
	})
}

// withAttrs builds a STUN message from raw attribute bytes (truncated to a
// whole number of TLVs) plus USERNAME, MESSAGE-INTEGRITY and FINGERPRINT.
func withAttrs(t stun.MessageType, id [12]byte, attrs, key []byte, user string) []byte {
	m := &stun.Message{Type: t, TransactionID: id}
	if user != "" {
		m.AddString(stun.AttrUsername, user)
	}
	for len(attrs) >= 4 && len(m.Attrs) < 32 {
		typ := stun.AttrType(binary.BigEndian.Uint16(attrs))
		l := int(binary.BigEndian.Uint16(attrs[2:]))
		if l > len(attrs)-4 {
			l = len(attrs) - 4
		}
		if typ != stun.AttrMessageIntegrity && typ != stun.AttrFingerprint && typ != stun.AttrMessageIntegritySHA256 {
			m.Add(typ, attrs[4:4+l])
		}
		attrs = attrs[4+l:]
	}
	return m.Marshal(nil, key, true)
}
