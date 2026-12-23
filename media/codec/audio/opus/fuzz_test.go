package opus

import (
	"encoding/binary"
	"testing"
	"time"

	"browser/media"
)

// splitPackets splits fuzz input into packets with 2-byte length prefixes.
func splitPackets(b []byte, max int) [][]byte {
	var pk [][]byte
	for len(b) >= 2 && len(pk) < max {
		n := int(binary.LittleEndian.Uint16(b)) % 1500
		b = b[2:]
		n = min(n, len(b))
		pk = append(pk, b[:n])
		b = b[n:]
	}
	return pk
}

func joinPackets(pk [][]byte) []byte {
	var b []byte
	for _, p := range pk {
		b = binary.LittleEndian.AppendUint16(b, uint16(len(p)))
		b = append(b, p...)
	}
	return b
}

func addSeeds(f *testing.F, prefix []byte) {
	for _, file := range []string{"silk_nb_mono.opus", "hybrid_stereo.opus", "celt_stereo.opus", "surround51.opus"} {
		_, pk := loadTestPackets(f, file)
		for i := 0; i+4 <= len(pk) && i < 16; i += 4 {
			f.Add(append(append([]byte(nil), prefix...), joinPackets(pk[i:i+4])...))
		}
	}
}

// FuzzStreamDecode feeds arbitrary packets to the single-stream decoder at
// every output rate, with FEC and concealment calls mixed in.
func FuzzStreamDecode(f *testing.F) {
	addSeeds(f, []byte{0x09})
	rates := []int{48000, 24000, 16000, 12000, 8000}
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) < 1 {
			return
		}
		mode := b[0]
		fs := rates[int(mode&7)%len(rates)]
		ch := 1 + int(mode>>3&1)
		d, err := NewStreamDecoder(fs, ch)
		if err != nil {
			t.Fatal(err)
		}
		pcm := make([]float32, fs/25*3*ch)
		for i, p := range splitPackets(b[1:], 64) {
			switch {
			case mode&0x40 != 0 && i%5 == 3:
				d.Decode(nil, pcm, fs/50, false)
			case mode&0x20 != 0 && i%3 == 1:
				d.Decode(p, pcm, fs/25*3, true)
			default:
				d.Decode(p, pcm, fs/25*3, false)
			}
			for _, v := range pcm {
				if v != v {
					t.Fatal("NaN output")
				}
			}
		}
	})
}

// FuzzHead parses arbitrary OpusHead data and decodes a few packets with
// the resulting configuration.
func FuzzHead(f *testing.F) {
	f.Add(head(2, 0, 0, 0))
	f.Add(head(6, 1, 4, 2, 0, 4, 1, 2, 3, 5))
	f.Add(head(8, 1, 5, 3, 0, 6, 1, 2, 3, 4, 5, 7))
	f.Add(head(3, 255, 2, 1, 0, 1, 255))
	_, pk := loadTestPackets(f, "celt_stereo.opus")
	f.Fuzz(func(t *testing.T, b []byte) {
		h, err := ParseHead(b)
		d := NewDecoder()
		if cerr := d.Configure(b, 48000, 2); (err == nil) != (cerr == nil) && err == nil {
			t.Fatalf("ParseHead ok but Configure failed: %v", cerr)
		}
		if err != nil {
			return
		}
		if h.Channels < 1 || h.Channels > 8 || len(h.Mapping) != h.Channels {
			t.Fatalf("bad head accepted: %+v", h)
		}
		for _, p := range pk[:3] {
			d.Decode(media.Sample{Data: p})
		}
		d.Conceal(10 * time.Millisecond)
	})
}

// FuzzMultistream decodes arbitrary multistream packets for a few fixed
// layouts selected by the first byte.
func FuzzMultistream(f *testing.F) {
	heads := [][]byte{
		head(6, 1, 4, 2, 0, 4, 1, 2, 3, 5),
		head(2, 0, 0, 0),
		head(3, 1, 2, 1, 0, 2, 1),
		head(8, 1, 5, 3, 0, 6, 1, 2, 3, 4, 5, 7),
		head(4, 255, 3, 1, 0, 255, 2, 3),
	}
	_, pk := loadTestPackets(f, "surround51.opus")
	for i := 0; i+3 <= len(pk) && i < 12; i += 3 {
		f.Add(append([]byte{0}, joinPackets(pk[i:i+3])...))
	}
	addSeeds(f, []byte{1})
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) < 1 {
			return
		}
		d := NewDecoder()
		if err := d.Configure(heads[int(b[0])%len(heads)], 48000, 0); err != nil {
			t.Fatal(err)
		}
		pts := time.Duration(0)
		for i, p := range splitPackets(b[1:], 48) {
			if b[0]&0x80 != 0 && i%4 == 2 {
				d.Conceal(25 * time.Millisecond)
				continue
			}
			if b[0]&0x40 != 0 && i%5 == 4 {
				d.ConcealFEC(media.Sample{Data: p}, time.Duration(i)*5*time.Millisecond)
			}
			buf, err := d.Decode(media.Sample{PTS: pts, Data: p, DiscardPadding: time.Duration(i%3) * time.Millisecond})
			if err == nil && buf != nil {
				if buf.Channels != d.Head().Channels || len(buf.Data)%buf.Channels != 0 {
					t.Fatalf("bad buffer %+v", buf)
				}
				pts += buf.Duration()
			}
			if i%7 == 6 {
				d.Flush()
			}
		}
	})
}
