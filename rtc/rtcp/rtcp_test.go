package rtcp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"reflect"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/rtc"
)

func roundTrip(t *testing.T, pkts ...Packet) []Packet {
	t.Helper()
	b, err := Marshal(nil, pkts...)
	if err != nil {
		t.Fatal(err)
	}
	if len(b)%4 != 0 {
		t.Fatalf("compound length %d not a multiple of 4", len(b))
	}
	var out []Packet
	if err := Unmarshal(b, func(p Packet) { out = append(out, p) }); err != nil {
		t.Fatalf("unmarshal: %v (%x)", err, b)
	}
	if len(out) != len(pkts) {
		t.Fatalf("got %d packets, want %d", len(out), len(pkts))
	}
	return out
}

func TestCompoundRoundTrip(t *testing.T) {
	rr := []ReceptionReport{{SSRC: 9, FractionLost: 12, TotalLost: -3, HighestSeq: 70000, Jitter: 33, LastSR: 0x12345678, DelaySinceLastSR: 655}}
	rrtr := uint64(0xAABBCCDD11223344)
	in := []Packet{
		&SenderReport{SSRC: 1, NTPTime: 0x0102030405060708, RTPTime: 9, PacketCount: 10, OctetCount: 11, Reports: rr},
		&ReceiverReport{SSRC: 2, Reports: rr},
		&SDES{Chunks: []SDESChunk{{Source: 1, Items: []SDESItem{{SDESCNAME, "abcd"}}}, {Source: 3, Items: []SDESItem{{SDESCNAME, "x"}, {SDESTool, "browser-go"}}}}},
		&Bye{Sources: []uint32{1, 2}, Reason: "bye now"},
		&XR{SSRC: 4, RRTR: &rrtr, DLRR: []DLRRItem{{SSRC: 5, LastRR: 6, DLRR: 7}}},
		&Nack{SenderSSRC: 1, MediaSSRC: 2, Seqs: []uint16{65535, 0, 3, 16, 17, 40}},
		&PLI{SenderSSRC: 1, MediaSSRC: 2},
		&FIR{SenderSSRC: 1, Entries: []FIREntry{{SSRC: 2, Seq: 7}}},
		&REMB{SenderSSRC: 1, Bitrate: 1234567, SSRCs: []uint32{5, 6}},
		&CCFB{SenderSSRC: 1, Timestamp: 99, Blocks: []CCFBBlock{{SSRC: 2, BeginSeq: 65534, Reports: []CCFBReport{
			{Seq: 65534, Received: true, ECN: 1, ATO: 10 * CCFBATOUnit}, {Seq: 65535}, {Seq: 0, Received: true, ATO: -1}}}}},
	}
	out := roundTrip(t, in...)
	for i := range in {
		want := in[i]
		got := out[i]
		switch w := want.(type) {
		case *Nack:
			g := got.(*Nack)
			if !reflect.DeepEqual(g.Seqs, w.Seqs) {
				t.Errorf("nack seqs %v want %v", g.Seqs, w.Seqs)
			}
		case *REMB:
			g := got.(*REMB)
			// 18-bit mantissa: allow the rounding of the encoding.
			if g.Bitrate > w.Bitrate || g.Bitrate < w.Bitrate-w.Bitrate/(1<<17) || !reflect.DeepEqual(g.SSRCs, w.SSRCs) {
				t.Errorf("remb %+v", g)
			}
		default:
			if !reflect.DeepEqual(got, want) {
				t.Errorf("packet %d (%T):\n got %+v\nwant %+v", i, want, got, want)
			}
		}
	}
}

func TestTransportCCRoundTrip(t *testing.T) {
	fb := &TransportCC{SenderSSRC: 1, MediaSSRC: 2, BaseSeq: 65530, FeedbackCount: 200, ReferenceTime: 5 * TCCRefTick}
	deltas := []time.Duration{0, 250 * time.Microsecond, -1 * time.Millisecond, 0, 70 * time.Millisecond, 500 * time.Microsecond}
	for i := 0; i < 40; i++ {
		p := TransportCCPacket{Seq: 65530 + uint16(i)}
		if i%5 != 3 && !(i > 20 && i < 36) {
			p.Received = true
			p.Delta = deltas[i%len(deltas)]
		}
		fb.Received = append(fb.Received, p)
	}
	out := roundTrip(t, fb)
	g := out[0].(*TransportCC)
	if !reflect.DeepEqual(g, fb) {
		t.Fatalf("got %+v\nwant %+v", g, fb)
	}
	// Large run of received small deltas (run-length chunk).
	fb2 := &TransportCC{BaseSeq: 1}
	for i := 0; i < 1000; i++ {
		fb2.Received = append(fb2.Received, TransportCCPacket{Seq: uint16(1 + i), Received: true, Delta: time.Millisecond})
	}
	b, _ := Marshal(nil, fb2)
	if len(b) > 20+2+1000+4 {
		t.Fatalf("run-length encoding not used: %d bytes", len(b))
	}
	out = roundTrip(t, fb2)
	if !reflect.DeepEqual(out[0], fb2) {
		t.Fatal("run round trip")
	}
}

// TestTransportCCKnown checks a hand-encoded packet: base 100, 3 packets,
// statuses received(small)/lost/received(large), ref 1, fb count 7.
func TestTransportCCKnown(t *testing.T) {
	b := []byte{
		0xAF, 205, 0x00, 0x06, // V=2 P=1 FMT=15, length 6
		0, 0, 0, 1, 0, 0, 0, 2,
		0, 100, 0, 3, 0, 0, 1, 7,
		0xD2, 0x00, // two-bit vector: 1 (small), 0 (lost), 2 (large)
		0x04,       // small delta: 1 ms
		0xFF, 0xF8, // large delta: -8 ticks = -2 ms
		0, 0, 3, // padding
	}
	var got *TransportCC
	if err := Unmarshal(b, func(p Packet) { got = p.(*TransportCC) }); err != nil {
		t.Fatal(err)
	}
	want := &TransportCC{SenderSSRC: 1, MediaSSRC: 2, BaseSeq: 100, FeedbackCount: 7, ReferenceTime: 64 * time.Millisecond,
		Received: []TransportCCPacket{{Seq: 100, Received: true, Delta: time.Millisecond}, {Seq: 101}, {Seq: 102, Received: true, Delta: -2 * time.Millisecond}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestUnmarshalRejects(t *testing.T) {
	pli, _ := Marshal(nil, &PLI{1, 2})
	cases := map[string][]byte{
		"short":   {0x80, 201, 0},
		"version": {0x40, 201, 0, 1, 0, 0, 0, 0},
		"length":  {0x80, 201, 0, 5, 0, 0, 0, 0},
		"padding": {0xA0, 201, 0, 1, 0, 0, 0, 9},
	}
	for name, b := range cases {
		if err := Unmarshal(b, func(Packet) {}); err == nil || !errors.Is(err, rtc.ErrCorrupt) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var many []byte
	for i := 0; i < MaxCompoundPackets+1; i++ {
		many = append(many, pli...)
	}
	n := 0
	if err := Unmarshal(many, func(Packet) { n++ }); !errors.Is(err, rtc.ErrTooLarge) || n != MaxCompoundPackets {
		t.Fatalf("count cap: %v after %d", err, n)
	}
	// A malformed known packet is skipped; the next one still parses.
	bad := []byte{0x81, 200, 0, 1, 0, 0, 0, 1} // SR with RC=1 but no body
	n = 0
	err := Unmarshal(append(bad, pli...), func(Packet) { n++ })
	if err == nil || n != 1 {
		t.Fatalf("skip: %v %d", err, n)
	}
	// Unknown types (APP) are skipped silently.
	app := []byte{0x80, 204, 0, 2, 0, 0, 0, 1, 'n', 'a', 'm', 'e'}
	n = 0
	if err := Unmarshal(append(app, pli...), func(Packet) { n++ }); err != nil || n != 1 {
		t.Fatalf("app: %v %d", err, n)
	}
}

func TestIsRTCP(t *testing.T) {
	pli, _ := Marshal(nil, &PLI{1, 2})
	if !IsRTCP(pli) || IsRTCP([]byte{0x80, 96, 0, 1}) || IsRTCP([]byte{0x80, 111 | 0x80, 0, 0}) {
		t.Fatal("IsRTCP")
	}
}

func FuzzRTCPCompound(f *testing.F) {
	rr := []ReceptionReport{{SSRC: 9, FractionLost: 12}}
	rrtr := uint64(1)
	seed, _ := Marshal(nil,
		&SenderReport{SSRC: 1, Reports: rr}, &SDES{Chunks: []SDESChunk{{Source: 1, Items: []SDESItem{{1, "c"}}}}},
		&XR{SSRC: 4, RRTR: &rrtr, DLRR: []DLRRItem{{SSRC: 5}}}, &Nack{SenderSSRC: 1, MediaSSRC: 2, Seqs: []uint16{1, 5}},
		&FIR{SenderSSRC: 1, Entries: []FIREntry{{2, 3}}}, &REMB{Bitrate: 100000, SSRCs: []uint32{1}}, &Bye{Sources: []uint32{1}, Reason: "x"},
		&CCFB{Blocks: []CCFBBlock{{SSRC: 1, Reports: []CCFBReport{{Received: true}}}}})
	f.Add(seed)
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			var pkts []Packet
			_ = Unmarshal(b, func(p Packet) { pkts = append(pkts, p) })
			if len(pkts) > MaxCompoundPackets {
				t.Fatal("over the packet cap")
			}
			// Everything parsed re-marshals (or reports a field error) and
			// re-parses to the same packet count.
			out, err := Marshal(nil, pkts...)
			if err != nil {
				return
			}
			n := 0
			if len(out) > 0 {
				if err := Unmarshal(out, func(Packet) { n++ }); err != nil {
					t.Fatalf("re-parse: %v", err)
				}
			}
			if n != len(pkts) {
				t.Fatalf("re-parse count %d want %d", n, len(pkts))
			}
		}, b)
	})
}

func FuzzTransportCC(f *testing.F) {
	fb := &TransportCC{BaseSeq: 1, ReferenceTime: TCCRefTick}
	for i := 0; i < 30; i++ {
		fb.Received = append(fb.Received, TransportCCPacket{Seq: uint16(1 + i), Received: i%4 != 0, Delta: time.Duration(i*i) * TCCDeltaTick})
	}
	b, _ := Marshal(nil, fb)
	f.Add(b[4:])
	f.Fuzz(func(t *testing.T, body []byte) {
		fuzzcheck.Run(t, func() {
			p, err := parseTransportCC(body)
			if err != nil {
				return
			}
			fb := p.(*TransportCC)
			if len(fb.Received) > MaxTCCPackets {
				t.Fatal("over the status cap")
			}
			out, err := Marshal(nil, fb)
			if err != nil {
				t.Fatalf("re-marshal: %v", err)
			}
			var g *TransportCC
			if err := Unmarshal(out, func(p Packet) { g = p.(*TransportCC) }); err != nil || g == nil {
				t.Fatalf("re-parse: %v", err)
			}
			if !reflect.DeepEqual(g, fb) {
				t.Fatalf("round trip mismatch")
			}
		}, body)
	})
}

func TestMarshalBufferSmall(t *testing.T) {
	var buf [8]byte
	for _, p := range []Packet{&SenderReport{}, &ReceiverReport{Reports: make([]ReceptionReport, 1)}, &PLI{}, &REMB{}} {
		if _, err := p.MarshalTo(buf[:]); err == nil && !bytes.Equal(buf[:], make([]byte, 8)) {
			t.Errorf("%T: marshalled into a short buffer", p)
		}
	}
}

// TestTransportCCCompoundBudget: one compound packet expands to at most
// MaxTCCPackets transport-cc statuses in total, however many run-length
// "all lost" feedbacks it packs.
func TestTransportCCCompoundBudget(t *testing.T) {
	one := func() []byte {
		b := make([]byte, 28)
		b[0] = 0x80 | FmtTransportCC
		b[1] = TypeRTPFB
		binary.BigEndian.PutUint16(b[2:], uint16(len(b)/4-1))
		binary.BigEndian.PutUint16(b[4+8+2:], MaxTCCPackets) // packet status count
		// three run-length chunks of "not received": 8191 + 8191 + 2
		binary.BigEndian.PutUint16(b[20:], 0x1FFF)
		binary.BigEndian.PutUint16(b[22:], 0x1FFF)
		binary.BigEndian.PutUint16(b[24:], 0x0002)
		return b
	}
	var compound []byte
	for i := 0; i < MaxCompoundPackets; i++ {
		compound = append(compound, one()...)
	}
	total, fbs := 0, 0
	Unmarshal(compound, func(p Packet) {
		if fb, ok := p.(*TransportCC); ok {
			fbs++
			total += len(fb.Received)
		}
	})
	if fbs == 0 || total > MaxTCCPackets {
		t.Fatalf("%d feedbacks, %d statuses from %d bytes", fbs, total, len(compound))
	}
}
