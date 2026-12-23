package vorbis

import (
	"encoding/binary"
	"math"
	"runtime"
	"testing"
	"time"

	"browser/media"
)

// buildVorbisID constructs a syntactically valid 30-byte Vorbis identification
// header from fuzz control bytes.
func buildVorbisID(ch, rateSel, bsByte byte) []byte {
	id := make([]byte, 30)
	id[0] = 1
	copy(id[1:7], "vorbis")
	// version = 0 (bytes 7..10)
	channels := 1 + int(ch)%8
	id[11] = byte(channels)
	rates := []uint32{8000, 11025, 22050, 44100, 48000, 96000, 192000, 768000}
	binary.LittleEndian.PutUint32(id[12:], rates[int(rateSel)%len(rates)])
	b0 := 6 + (bsByte & 7) // 6..13
	b1 := b0 + ((bsByte >> 3) % (14 - b0))
	id[28] = b0 | (b1 << 4)
	id[29] = 1 // framing bit
	return id
}

// buildVorbisComment builds a minimal valid Vorbis comment header.
func buildVorbisComment() []byte {
	b := []byte{3, 'v', 'o', 'r', 'b', 'i', 's', 0, 0, 0, 0, 0, 0, 0, 0, 1}
	return b
}

// lsbWriter writes LSB-first Vorbis bitstreams for synthetic setup headers.
type lsbWriter struct {
	b   []byte
	cur uint64
	nb  uint
}

func (w *lsbWriter) put(v uint32, bits uint) {
	w.cur |= uint64(v&(1<<bits-1)) << w.nb
	w.nb += bits
	for w.nb >= 8 {
		w.b = append(w.b, byte(w.cur))
		w.cur >>= 8
		w.nb -= 8
	}
}

func (w *lsbWriter) bytes() []byte {
	out := append([]byte(nil), w.b...)
	if w.nb > 0 {
		out = append(out, byte(w.cur))
	}
	return out
}

// buildVorbisFloor0Setup constructs a valid Vorbis setup header using floor 0
// (which none of the testdata/*.ogg files use) so fuzzing exercises floor0Map,
// decodeFloor0, applyFloor0, and residue types 0/1/2 with floor 0.
func buildVorbisFloor0Setup(resType uint32) []byte {
	var w lsbWriter
	// Header prefix: 5 + "vorbis"
	w.put(5, 8)
	for _, c := range []byte("vorbis") {
		w.put(uint32(c), 8)
	}
	// 2 codebooks (nb = 1 -> 2 books):
	// Book 0: dim=2, entries=2, unordered non-sparse lengths [1, 1], lookup=1 (VQ values for floor0 & residue)
	// Book 1: dim=1, entries=2, unordered non-sparse lengths [1, 1], lookup=0 (classbook)
	w.put(1, 8) // 2 codebooks
	// Book 0 (with VQ lookup type 1)
	w.put(0x564342, 24)
	w.put(2, 16) // dim=2
	w.put(2, 24) // entries=2
	w.put(0, 1)  // unordered
	w.put(0, 1)  // non-sparse
	w.put(0, 5)  // len = 1 for entry 0
	w.put(0, 5)  // len = 1 for entry 1
	w.put(1, 4)  // lookup=1
	w.put(0, 32) // minV = 0
	w.put(0x3f800000, 32)
	w.put(3, 4) // valueBits = 4
	w.put(0, 1) // seq = false
	// lookup1Values(2, 2) = 1
	w.put(1, 4)
	// Book 1 (classbook, dim=1, entries=2, lookup=0)
	w.put(0x564342, 24)
	w.put(1, 16) // dim=1
	w.put(2, 24) // entries=2
	w.put(0, 1)  // unordered
	w.put(0, 1)  // non-sparse
	w.put(0, 5)  // len = 1
	w.put(0, 5)  // len = 1
	w.put(0, 4)  // lookup=0

	// Time domain transforms: 1 placeholder (0)
	w.put(0, 6)
	w.put(0, 16)

	// Floors: 1 floor of type 0!
	w.put(0, 6)  // 1 floor
	w.put(0, 16) // floor type 0
	w.put(8, 8)  // order = 8
	w.put(44100, 16)
	w.put(128, 16) // barkMapSize = 128
	w.put(6, 6)    // ampBits = 6
	w.put(60, 8)   // ampOffset = 60
	w.put(0, 4)    // 1 book
	w.put(0, 8)    // book 0 (has VQ!)

	// Residues: 1 residue of resType (0, 1, or 2)
	w.put(0, 6)
	w.put(resType, 16)
	w.put(0, 24)   // begin
	w.put(128, 24) // end
	w.put(15, 24)  // partSize = 16
	w.put(1, 6)    // classifications = 2
	w.put(1, 8)    // classbook = 1
	// cascade for class 0 and class 1: pass 0 active
	w.put(1, 3)
	w.put(0, 1)
	w.put(1, 3)
	w.put(0, 1)
	// books for class 0 pass 0, class 1 pass 0
	w.put(0, 8)
	w.put(0, 8)

	// Mappings: 1 mapping
	w.put(0, 6)  // 1 mapping
	w.put(0, 16) // mapping type 0
	w.put(0, 1)  // submaps = 1
	w.put(0, 1)  // no coupling
	w.put(0, 2)  // reserved
	w.put(0, 8)  // time placeholder
	w.put(0, 8)  // subFloor = 0
	w.put(0, 8)  // subResidue = 0

	// Modes: 2 modes (short + long)
	w.put(1, 6)  // 2 modes
	w.put(0, 1)  // blockflag = false
	w.put(0, 16) // windowtype
	w.put(0, 16) // transformtype
	w.put(0, 8)  // mapping = 0
	w.put(1, 1)  // blockflag = true
	w.put(0, 16)
	w.put(0, 16)
	w.put(0, 8)

	// Framing bit
	w.put(1, 1)
	return w.bytes()
}

// FuzzVorbisDeep performs structure-aware header + audio packet fuzzing with
// noGuard=true (panics fail directly), checking:
//   - all three SplitHeaders encodings (XiphLace, 16-bit BE length prefix, raw concat)
//     plus in-band chained stream header packets;
//   - PacketSizer.BlockSize differential consistency with decoded frame counts;
//   - DiscardPadding (including extreme int64 durations);
//   - all output samples finite (no NaN/Inf);
//   - bounded allocations and execution time.
func FuzzVorbisDeep(f *testing.F) {
	noGuard = true
	for _, name := range []string{"st44q5.ogg", "mono8kq0.ogg", "ch6q-1.ogg"} {
		pkts, _ := oggPackets(readTestdata(f, name))
		if len(pkts) < 6 {
			continue
		}
		f.Add(uint8(0), pkts[0], pkts[2], pkts[3], pkts[4], int64(0))
		f.Add(uint8(1), pkts[0], pkts[2], pkts[3], pkts[4], int64(time.Hour))
		f.Add(uint8(2), pkts[0], pkts[2], pkts[4], pkts[5], int64(time.Second))
		f.Add(uint8(3), pkts[0], pkts[2], pkts[3], pkts[5], int64(0))
	}
	// Floor 0 seeds (residue types 0, 1, 2) so decodeFloor0/applyFloor0 are fuzzed!
	f0ID := buildVorbisID(1, 3, 0x10)
	for rt := uint32(0); rt <= 2; rt++ {
		f.Add(uint8(0), f0ID, buildVorbisFloor0Setup(rt), []byte{0x00, 0xff, 0x55, 0xaa, 0x33, 0xcc, 0x0f, 0xf0}, []byte{0x02, 0xfe, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66}, int64(0))
	}

	f.Fuzz(func(t *testing.T, mode uint8, idPkt, setupPkt, p1, p2 []byte, discardNS int64) {
		noGuard = true
		if len(setupPkt) > 65536 {
			setupPkt = setupPkt[:65536]
		}
		if len(p1) > 16384 {
			p1 = p1[:16384]
		}
		if len(p2) > 16384 {
			p2 = p2[:16384]
		}

		// Optionally construct a valid ID header from fuzz bytes so mutations
		// don't immediately die in ParseIdentification.
		if mode&0x10 != 0 && len(idPkt) >= 3 {
			idPkt = buildVorbisID(idPkt[0], idPkt[1], idPkt[2])
		}
		commentPkt := buildVorbisComment()

		t0 := time.Now()

		d := NewDecoder()
		var cfg []byte
		switch mode & 3 {
		case 0: // XiphLace
			cfg = XiphLace(idPkt, commentPkt, setupPkt)
		case 1: // 16-bit BE length-prefixed (when idPkt is 30 bytes)
			if len(idPkt) == 30 && len(setupPkt) < 65535 {
				cfg = binary.BigEndian.AppendUint16(cfg, uint16(len(idPkt)))
				cfg = append(cfg, idPkt...)
				cfg = binary.BigEndian.AppendUint16(cfg, uint16(len(commentPkt)))
				cfg = append(cfg, commentPkt...)
				cfg = binary.BigEndian.AppendUint16(cfg, uint16(len(setupPkt)))
				cfg = append(cfg, setupPkt...)
			} else {
				cfg = XiphLace(idPkt, commentPkt, setupPkt)
			}
		case 2: // Plain concatenation (id + setup, no comment)
			cfg = append(append([]byte(nil), idPkt...), setupPkt...)
		case 3: // In-band header packets
			if err := d.Configure(nil, 0, 0); err != nil {
				t.Fatal(err)
			}
			if _, err := d.Decode(media.Sample{Data: idPkt}); err != nil {
				return
			}
			_, _ = d.Decode(media.Sample{Data: commentPkt})
			if _, err := d.Decode(media.Sample{Data: setupPkt}); err != nil {
				return
			}
		}
		if mode&3 != 3 {
			if err := d.Configure(cfg, 0, 0); err != nil {
				return
			}
		}
		if d.Info().Channels == 0 {
			return
		}

		// Build PacketSizer for differential block-size verification.
		var ps *PacketSizer
		if mode&3 == 3 {
			var psErr error
			ps, psErr = NewPacketSizer(idPkt, setupPkt)
			if psErr != nil {
				t.Fatalf("Configure succeeded but NewPacketSizer failed: %v", psErr)
			}
		} else if sid, _, ssp, serr := SplitHeaders(cfg); serr == nil {
			var psErr error
			ps, psErr = NewPacketSizer(sid, ssp)
			if psErr != nil {
				t.Fatalf("Configure succeeded but NewPacketSizer failed: %v", psErr)
			}
		}
		if ps == nil {
			return
		}

		info := d.Info()
		pkts := [][]byte{p1, p2, p1}
		prevBS := 0
		for i, p := range pkts {
			if len(p) > 0 && p[0]&1 != 0 {
				// Header packet: skip BlockSize differential check.
				_, _ = d.Decode(media.Sample{Data: p})
				prevBS = 0
				continue
			}
			curBS := ps.BlockSize(p)
			dp := time.Duration(0)
			if i == 1 {
				dp = time.Duration(discardNS)
			}
			buf, err := d.Decode(media.Sample{
				PTS:            time.Duration(i) * 10 * time.Millisecond,
				Data:           p,
				DiscardPadding: dp,
			})
			if err != nil {
				continue
			}
			if buf != nil {
				if buf.Channels != info.Channels || buf.SampleRate != info.SampleRate {
					t.Fatalf("buffer format (%d ch %d Hz) != info (%d ch %d Hz)",
						buf.Channels, buf.SampleRate, info.Channels, info.SampleRate)
				}
				if len(buf.Data)%buf.Channels != 0 {
					t.Fatalf("len(Data)=%d not divisible by ch=%d", len(buf.Data), buf.Channels)
				}
				if prevBS > 0 && curBS > 0 {
					maxFrames := prevBS/4 + curBS/4
					if buf.Frames() > maxFrames {
						t.Fatalf("frames %d > prevBS/4+curBS/4 = %d (discard=%d)", buf.Frames(), maxFrames, dp)
					}
					if dp <= 0 && buf.Frames() != maxFrames {
						t.Fatalf("untrimmed frames %d != PacketSizer expected %d", buf.Frames(), maxFrames)
					}
				}
				for j, v := range buf.Data {
					if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
						t.Fatalf("non-finite output %v at %d", v, j)
					}
				}
			}
			if curBS > 0 {
				prevBS = curBS
			}
		}
		d.Flush()
		d.Close()

		if elapsed := time.Since(t0); elapsed > 2*time.Second {
			t.Fatalf("Vorbis decode took %v", elapsed)
		}
		if time.Since(t0) > 20*time.Millisecond {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			if ms.Alloc > 256<<20 {
				t.Fatalf("excessive heap alloc: %d MB", ms.Alloc>>20)
			}
		}
	})
}
