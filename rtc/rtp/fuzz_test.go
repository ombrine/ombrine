package rtp

import (
	"bytes"
	"testing"

	"browser/internal/fuzzcheck"
)

// splitInput turns fuzz bytes into a packet sequence: each packet is
// prefixed by a length byte and a flags byte (bit 0: marker, bit 1:
// sequence gap, bit 2: new timestamp).
func splitInput(b []byte, fn func(h *Header, payload []byte)) {
	var seq uint16 = 1000
	var ts uint32 = 90000
	for len(b) >= 2 {
		n := int(b[0])
		fl := b[1]
		b = b[2:]
		if n > len(b) {
			n = len(b)
		}
		if fl&2 != 0 {
			seq += 3
		}
		if fl&4 != 0 {
			ts += 3000
		}
		h := &Header{SequenceNumber: seq, Timestamp: ts, Marker: fl&1 != 0, SSRC: 1}
		fn(h, b[:n])
		seq++
		b = b[n:]
	}
}

func FuzzRTPHeader(f *testing.F) {
	h := Header{Marker: true, PayloadType: 96, SequenceNumber: 1, CSRC: []uint32{1}, PaddingLen: 2}
	_ = h.SetExtension(1, []byte{1, 2, 3})
	p, _ := AppendPacket(nil, &h, []byte("x"))
	f.Add(p)
	h.ExtProfile = ProfileTwoByte
	_ = h.SetExtension(77, nil)
	p, _ = AppendPacket(nil, &h, []byte("y"))
	f.Add(p)
	f.Add([]byte{0x90, 0x60, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1, 0xBE, 0xDE, 0, 1, 0x10, 0xFF, 0, 0})
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			var h Header
			if h.Unmarshal(b) != nil {
				return
			}
			if h.PayloadOffset > len(b)-h.PaddingLen {
				t.Fatalf("payload offset %d beyond %d", h.PayloadOffset, len(b)-h.PaddingLen)
			}
			payload := h.Payload(b)
			// Extension value parsers never panic on any value.
			for _, e := range h.Ext {
				ParseAbsSendTime(e.Value)
				ParseTransportSeq(e.Value)
				ParseAudioLevel(e.Value)
				ParseTOffset(e.Value)
				ParseVideoOrientation(e.Value)
				ParsePlayoutDelay(e.Value)
				ParseAbsCaptureTime(e.Value)
				ValidRID(e.Value)
				ValidMID(TrimSDES(e.Value))
				ParseVideoLayersAllocation(e.Value)
				ParseDependencyDescriptor(e.Value, nil)
			}
			// Round trip: re-marshal and re-parse gives the same fields.
			c := h.Clone()
			out, err := AppendPacket(nil, &c, payload)
			if err != nil {
				return // e.g. extensions not representable in one profile
			}
			var g Header
			if err := g.Unmarshal(out); err != nil {
				t.Fatalf("re-parse: %v", err)
			}
			if g.SequenceNumber != h.SequenceNumber || g.SSRC != h.SSRC || g.Marker != h.Marker ||
				len(g.Ext) != len(h.Ext) || len(g.CSRC) != len(h.CSRC) || !bytes.Equal(g.Payload(out), payload) {
				t.Fatalf("round trip mismatch\n%+v\n%+v", h, g)
			}
		}, b)
	})
}

func fuzzDepacketize(f *testing.F, codec string, seeds ...[]byte) {
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			d, err := NewDepacketizerLimits(codec, nil, Limits{MaxFrameBytes: 1 << 16})
			if err != nil {
				t.Fatal(err)
			}
			total := 0
			splitInput(b, func(h *Header, payload []byte) {
				info, err := d.Push(h, payload)
				if err != nil {
					return
				}
				if len(info.Payload) > 1<<16 {
					t.Fatalf("payload %d over the limit", len(info.Payload))
				}
				total += len(info.Payload)
			})
			if total > 8*len(b)+1024 {
				t.Fatalf("output %d bytes from %d input bytes", total, len(b))
			}
		}, b)
	})
}

// seedPackets packetizes a unit and encodes it in splitInput's format.
func seedPackets(p Payloader, u *Unit, mtu int) []byte {
	var out []byte
	p.Payload(u, mtu, func(b []byte, m bool) {
		if len(b) > 255 {
			b = b[:255]
		}
		fl := byte(0)
		if m {
			fl = 1
		}
		out = append(out, byte(len(b)), fl)
		out = append(out, b...)
	})
	return out
}

func FuzzDepacketizeOpus(f *testing.F) {
	fuzzDepacketize(f, "opus", []byte{3, 1, 0xFC, 0xFF, 0xFE})
}

func FuzzDepacketizeVP8(f *testing.F) {
	p, _ := NewPayloader("vp8", nil)
	fuzzDepacketize(f, "vp8", seedPackets(p, &Unit{Data: bytes.Repeat([]byte{0x10, 2, 3}, 200), Key: true}, 200),
		seedPackets(p, &Unit{Data: bytes.Repeat([]byte{0x11, 2}, 100), TemporalID: 1}, 120))
}

func FuzzDepacketizeVP9(f *testing.F) {
	p, _ := NewPayloader("vp9", nil)
	fuzzDepacketize(f, "vp9", seedPackets(p, &Unit{Data: bytes.Repeat([]byte{0x82, 0x49}, 300), Key: true, Width: 640, Height: 360, SpatialLayers: 2}, 200),
		[]byte{8, 0, 0xFE, 0x85, 0x01, 0x23, 0xE3, 0x01, 0x02, 0xAA})
}

func FuzzDepacketizeH264(f *testing.F) {
	p, _ := NewPayloader("h264", nil)
	au := append([]byte{0, 0, 0, 1}, makeSPS(66, 40, 23, 4)...)
	au = append(au, 0, 0, 0, 1, 0x68, 0xCE, 0x3C, 0x80, 0, 0, 0, 1, 0x65)
	au = append(au, bytes.Repeat([]byte{0x88, 0x84}, 400)...)
	fuzzDepacketize(f, "h264", seedPackets(p, &Unit{Data: au, Key: true}, 200))
}

func FuzzDepacketizeAV1(f *testing.F) {
	p, _ := NewPayloader("av1", nil)
	tu := []byte{0x12, 0x00, 0x0A, 0x05, 0, 0, 0, 0x42, 0xAB, 0x32, 0x80, 0x03}
	tu = append(tu, bytes.Repeat([]byte{7}, 384)...)
	fuzzDepacketize(f, "av1", seedPackets(p, &Unit{Data: tu, Key: true}, 150))
}

func FuzzDependencyDescriptor(f *testing.F) {
	s := &DDStructure{DecodeTargets: 2, Chains: 1, ProtectedBy: []int{0, 0},
		Templates: []DDTemplate{
			{DTIs: []uint8{2, 2}, FDiffs: []int{2}, ChainDiffs: []int{2}},
			{TemporalID: 1, DTIs: []uint8{0, 1}, FDiffs: []int{1}, ChainDiffs: []int{1}},
		}}
	b, _ := AppendDependencyDescriptor(nil, &DependencyDescriptor{StartOfFrame: true, Structure: s}, nil)
	f.Add(b, []byte{0x41, 0x00, 0x05})
	f.Fuzz(func(t *testing.T, first, second []byte) {
		fuzzcheck.Run(t, func() {
			d, err := ParseDependencyDescriptor(first, nil)
			if err != nil {
				return
			}
			// Round trip through the writer when it accepts the result.
			if d.Structure != nil {
				if out, err := AppendDependencyDescriptor(nil, &d, nil); err == nil {
					if _, err := ParseDependencyDescriptor(out, nil); err != nil {
						t.Fatalf("re-parse of written descriptor: %v", err)
					}
				}
			}
			ParseDependencyDescriptor(second, d.Structure)
		}, first, second)
	})
}

func FuzzRED(f *testing.F) {
	p := NewREDPayloader(111, 2)
	var last []byte
	for i := 0; i < 3; i++ {
		p.Payload(&Unit{Data: []byte{byte(i), 1, 2}, Timestamp: uint32(960 * i)}, 1200, func(b []byte, _ bool) {
			last = append(last[:0], b...)
		})
	}
	f.Add(last)
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			total := 0
			_ = ParseRED(b, func(blk REDBlock) {
				total += len(blk.Data)
				if blk.TSOffset > 0x3FFF {
					t.Fatal("offset over 14 bits")
				}
			})
			if total > len(b) {
				t.Fatalf("blocks total %d > %d", total, len(b))
			}
		}, b)
	})
}

func FuzzFEC(f *testing.F) {
	var pkts [][]byte
	for i := 0; i < 3; i++ {
		h := Header{PayloadType: 96, SequenceNumber: uint16(i), SSRC: 9}
		b, _ := AppendPacket(nil, &h, bytes.Repeat([]byte{byte(i)}, 20+i))
		pkts = append(pkts, b)
	}
	fec, _ := ULPFECEncode(pkts)
	var seed []byte
	for i, p := range pkts[1:] {
		_ = i
		seed = append(seed, byte(len(p)), 0)
		seed = append(seed, p...)
	}
	seed = append(seed, byte(len(fec)), 1)
	seed = append(seed, fec...)
	f.Add(seed)
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			r := &FECReceiver{SSRC: 9}
			for len(b) >= 2 {
				n := int(b[0])
				kind := b[1]
				b = b[2:]
				if n > len(b) {
					n = len(b)
				}
				chunk := b[:n]
				b = b[n:]
				emit := func(pkt []byte) {
					var h Header
					if h.Unmarshal(pkt) != nil {
						t.Fatal("recovered packet does not parse")
					}
				}
				if kind&1 != 0 {
					_ = r.AddFEC(chunk, emit)
				} else {
					r.AddMedia(chunk, emit)
				}
				if len(r.pending) > fecMaxPending {
					t.Fatal("pending FEC over the cap")
				}
			}
		}, b)
	})
}

func FuzzVLA(f *testing.F) {
	v := VideoLayersAllocation{Streams: 2, Layers: []VLALayer{{Stream: 0, TargetKbps: []uint32{100}}, {Stream: 1, Spatial: 1, TargetKbps: []uint32{200, 300}}}}
	b, _ := AppendVideoLayersAllocation(nil, &v)
	f.Add(b)
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			v, err := ParseVideoLayersAllocation(b)
			if err != nil {
				return
			}
			out, err := AppendVideoLayersAllocation(nil, &v)
			if err != nil {
				return
			}
			g, err := ParseVideoLayersAllocation(out)
			if err != nil || len(g.Layers) != len(v.Layers) {
				t.Fatalf("round trip: %v %d/%d", err, len(g.Layers), len(v.Layers))
			}
		}, b)
	})
}

// FuzzPayloaders feeds arbitrary frames to every payloader and checks that
// packets respect the MTU (where the format can) and depacketize back.
func FuzzPayloaders(f *testing.F) {
	f.Add([]byte{0, 0, 0, 1, 0x65, 1, 2, 3}, uint16(100), uint8(0))
	f.Fuzz(func(t *testing.T, data []byte, mtu uint16, which uint8) {
		fuzzcheck.Run(t, func() {
			codecs := []string{"vp8", "vp9", "h264", "av1", "opus"}
			codec := codecs[int(which)%len(codecs)]
			m := int(mtu)%1400 + 16
			p, _ := NewPayloader(codec, nil)
			d, _ := NewDepacketizer(codec, nil)
			var seq uint16
			var got []byte
			p.Payload(&Unit{Data: data, Key: which&0x80 != 0, Width: 64, Height: 64}, m, func(b []byte, marker bool) {
				if codec != "opus" && codec != "h264" && len(b) > m {
					t.Fatalf("%s: packet %d > mtu %d", codec, len(b), m)
				}
				info, err := d.Push(&Header{SequenceNumber: seq, Marker: marker}, b)
				seq++
				if err == nil {
					got = append(got, info.Payload...)
				}
			})
			if (codec == "vp8" || codec == "vp9" || codec == "opus") && len(data) > 0 && !bytes.Equal(got, data) {
				t.Fatalf("%s: round trip mismatch", codec)
			}
		}, data, mtu, which)
	})
}
