package vorbis

import (
	"testing"

	"browser/media"
)

// FuzzHeaders feeds arbitrary codec configurations (and a packet decoded
// with them) to the header parser. The recover guard is off, so a panic
// fails the fuzz run.
func FuzzHeaders(f *testing.F) {
	noGuard = true
	for _, name := range []string{"st44q5.ogg", "mono8kq0.ogg", "ch6q-1.ogg"} {
		pkts, _ := oggPackets(readTestdata(f, name))
		f.Add(XiphLace(pkts[0], pkts[1], pkts[2]), pkts[4])
		f.Add(append(append([]byte(nil), pkts[0]...), pkts[2]...), pkts[3])
	}
	f.Fuzz(func(t *testing.T, cfg, pkt []byte) {
		d := NewDecoder()
		if d.Configure(cfg, 0, 0) != nil {
			return
		}
		d.Decode(media.Sample{Data: pkt})
		d.Decode(media.Sample{Data: pkt})
		id, _, setupPkt, err := SplitHeaders(cfg)
		if err == nil {
			if ps, err := NewPacketSizer(id, setupPkt); err == nil {
				ps.BlockSize(pkt)
			}
		}
	})
}

// FuzzDecode feeds arbitrary packets to configured decoders.
func FuzzDecode(f *testing.F) {
	noGuard = true
	var cfgs [][]byte
	for _, name := range []string{"st44q5.ogg", "mono8kq0.ogg", "ch6q-1.ogg"} {
		pkts, _ := oggPackets(readTestdata(f, name))
		cfgs = append(cfgs, XiphLace(pkts[0], pkts[1], pkts[2]))
		for i := 3; i < len(pkts) && i < 12; i++ {
			f.Add(uint8(len(cfgs)-1), pkts[i], pkts[i+1])
		}
	}
	decs := make([]*Decoder, len(cfgs))
	for i, c := range cfgs {
		decs[i] = NewDecoder()
		if err := decs[i].Configure(c, 0, 0); err != nil {
			f.Fatal(err)
		}
	}
	f.Fuzz(func(t *testing.T, which uint8, p1, p2 []byte) {
		i := int(which) % len(cfgs)
		d := decs[i]
		if (len(p1) > 0 && p1[0]&1 != 0) || (len(p2) > 0 && p2[0]&1 != 0) {
			// In-band header packets reconfigure: use a fresh decoder.
			d = NewDecoder()
			if err := d.Configure(cfgs[i], 0, 0); err != nil {
				t.Fatal(err)
			}
		}
		d.Flush()
		d.Decode(media.Sample{Data: p1})
		d.Decode(media.Sample{Data: p2, DiscardPadding: 1000})
		d.Decode(media.Sample{Data: p1})
	})
}
