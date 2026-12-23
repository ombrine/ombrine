package mp3

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"runtime"
	"testing"
	"time"

	"browser/media"
	mp3dec "browser/media/codec/audio/mp3"
)

type mp3Gen struct {
	b []byte
}

func (g *mp3Gen) u8() byte {
	if len(g.b) == 0 {
		return 0
	}
	v := g.b[0]
	g.b = g.b[1:]
	return v
}

func (g *mp3Gen) u16() uint16 { return uint16(g.u8())<<8 | uint16(g.u8()) }
func (g *mp3Gen) u32() uint32 { return uint32(g.u16())<<16 | uint32(g.u16()) }
func (g *mp3Gen) bytes(n int) []byte {
	if n <= 0 {
		return nil
	}
	if len(g.b) < n {
		out := make([]byte, n)
		copy(out, g.b)
		g.b = nil
		return out
	}
	out := g.b[:n]
	g.b = g.b[n:]
	return out
}

func mkMP3FrameHeader(verBits, layerBits, brIdx, srIdx, pad, mode byte) [4]byte {
	var h [4]byte
	h[0] = 0xFF
	h[1] = 0xE0 | (verBits&3)<<3 | (layerBits&3)<<1 | 1 // no CRC
	h[2] = (brIdx&15)<<4 | (srIdx&3)<<2 | (pad&1)<<1
	h[3] = (mode & 3) << 6
	return h
}

func buildStructuredMP3(raw []byte) []byte {
	g := &mp3Gen{b: raw}
	var out bytes.Buffer

	// Optional ID3v2
	if g.u8()&3 == 0 {
		sz := int(g.u8() % 32)
		out.Write(id3v2(sz, g.u8()&1 != 0))
	}

	ver := []byte{3, 2, 0}[g.u8()%3]   // MPEG1, MPEG2, MPEG2.5
	layer := []byte{1, 2, 3}[g.u8()%3] // Layer III (1), II (2), I (3)
	srIdx := g.u8() % 3
	mode := g.u8() % 4
	freeFmt := g.u8()&0x1f == 0x1f

	// Optional VBR header frame (Xing/Info+LAME or VBRI)
	vbrMode := g.u8() % 3
	if layer == 1 && !freeFmt && vbrMode > 0 {
		hdr := mkMP3FrameHeader(ver, layer, 9, srIdx, 0, mode)
		if ph, ok := mp3dec.ParseHeader(hdr[:]); ok && ph.FrameSize >= 200 {
			fr := make([]byte, ph.FrameSize)
			copy(fr[:4], hdr[:])
			if vbrMode == 1 { // Xing + LAME
				xo := 4 + mp3dec.SideInfoSize(ph)
				if xo+140 < len(fr) {
					copy(fr[xo:xo+4], "Xing")
					binary.BigEndian.PutUint32(fr[xo+4:xo+8], 0x0f)
					binary.BigEndian.PutUint32(fr[xo+8:xo+12], g.u32())
					binary.BigEndian.PutUint32(fr[xo+12:xo+16], g.u32())
					for i := 0; i < 100; i++ {
						fr[xo+16+i] = byte(i * 2)
					}
					q := xo + 120
					copy(fr[q:q+9], "LAME3.100")
					fr[q+21] = g.u8()
					fr[q+22] = g.u8()
					fr[q+23] = g.u8()
				}
			} else { // VBRI (can trigger huge cumulative TOC offsets -> int64 overflow!)
				vo := 4 + 32
				if vo+26 < len(fr) {
					copy(fr[vo:vo+4], "VBRI")
					binary.BigEndian.PutUint32(fr[vo+10:vo+14], g.u32())
					binary.BigEndian.PutUint32(fr[vo+14:vo+18], g.u32())
					entries := uint16(1 + g.u8()%32)
					scale := g.u16()
					esize := uint16(1 + g.u8()%4)
					per := uint16(1 + g.u8()%16)
					if g.u8()&7 == 0 {
						// craft huge VBRI TOC entries to test int64 overflow!
						entries = 34000
						scale = 0xFFFF
						esize = 4
						per = 1
					}
					binary.BigEndian.PutUint16(fr[vo+18:vo+20], entries)
					binary.BigEndian.PutUint16(fr[vo+20:vo+22], scale)
					binary.BigEndian.PutUint16(fr[vo+22:vo+24], esize)
					binary.BigEndian.PutUint16(fr[vo+24:vo+26], per)
					tocLen := int(entries) * int(esize)
					if vo+26+tocLen <= len(fr) {
						for i := 0; i < tocLen; i++ {
							fr[vo+26+i] = 0xFF
						}
					} else {
						// Fill remainder of VBRI frame with 0xFF and emit valid
						// high-bitrate MP3 frames filled with 0xFF so chainAt
						// accepts the VBRI frame and parseVBR reads the full TOC.
						for i := vo + 26; i < len(fr); i++ {
							fr[i] = 0xFF
						}
						out.Write(fr)
						ah := mkMP3FrameHeader(ver, layer, 14, srIdx, 0, mode)
						if aph, ok := mp3dec.ParseHeader(ah[:]); ok && aph.FrameSize >= 16 {
							need := tocLen + 4*aph.FrameSize
							for written := 0; written < need; written += aph.FrameSize {
								af := bytes.Repeat([]byte{0xFF}, aph.FrameSize)
								copy(af[:4], ah[:])
								out.Write(af)
							}
						}
						goto audioFrames
					}
				}
			}
			out.Write(fr)
		}
	}

audioFrames:
	nFrames := 3 + int(g.u8()%8)
	freeLen := 48 + int(g.u8()%64)
	for i := 0; i < nFrames; i++ {
		brIdx := byte(1 + g.u8()%14)
		if freeFmt {
			brIdx = 0
		}
		pad := g.u8() & 1
		hdr := mkMP3FrameHeader(ver, layer, brIdx, srIdx, pad, mode)
		ph, ok := mp3dec.ParseHeader(hdr[:])
		if !ok {
			continue
		}
		sz := ph.FrameSize
		if freeFmt {
			sz = freeLen
			if pad != 0 {
				if ph.Layer == 1 {
					sz += 4
				} else {
					sz++
				}
			}
		}
		if sz < 4 {
			continue
		}
		fr := make([]byte, sz)
		copy(fr[:4], hdr[:])
		copy(fr[4:], g.bytes(min(sz-4, 32)))
		out.Write(fr)
		if g.u8()&7 == 0 {
			// garbage to trigger resync
			out.Write(g.bytes(1 + int(g.u8()%16)))
		}
	}
	if g.u8()&3 == 0 {
		out.WriteString("TAG")
		out.Write(make([]byte, 125))
	}
	return out.Bytes()
}

// FuzzDeepStructured exercises MP3 demuxing with structure-aware MPEG1/2/2.5
// streams, Xing/LAME/VBRI TOCs (including extreme scales/entries), free-format
// frames, resync over garbage, and strict invariants: sample bytes <= input,
// memory bounded, non-negative durations, seek safety, wall-clock bound.
func FuzzDeepStructured(f *testing.F) {
	f.Add([]byte{0, 1, 0, 0, 0, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	for _, n := range []string{"sine_44k_st.mp3", "sine_22k_mono.mp3", "sine_8k_mono.mp3", "sine_44k_st.mp2"} {
		b := testdata(f, n)
		f.Add(append([]byte{1}, b[:min(len(b), 4096)]...))
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) == 0 || len(raw) > 512<<10 {
			return
		}
		var data []byte
		if raw[0]&3 == 1 {
			data = raw[1:]
		} else {
			data = buildStructuredMP3(raw[1:])
		}
		if len(data) == 0 || len(data) > 2<<20 {
			return
		}

		timer := time.AfterFunc(10*time.Second, func() {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			panic("mp3 FuzzDeepStructured hang:\n" + string(buf[:n]))
		})
		defer timer.Stop()

		var msBefore, msAfter runtime.MemStats
		runtime.ReadMemStats(&msBefore)
		start := time.Now()

		d, err := Open(newSrc(data))
		if err != nil {
			runtime.ReadMemStats(&msAfter)
			limit := uint64(4<<20) + 64*uint64(max(len(data), 1))
			if delta := msAfter.TotalAlloc - msBefore.TotalAlloc; delta > limit {
				t.Fatalf("memory amplification in Open error: %d bytes for %d input", delta, len(data))
			}
			return
		}
		if dur := d.Duration(); dur < 0 {
			t.Fatalf("negative Duration %v", dur)
		}

		var totalBytes int64
		for i := 0; ; i++ {
			if i&63 == 63 && time.Since(start) > 3*time.Second {
				t.Fatalf("ReadSample too slow (%v)", time.Since(start))
			}
			s, err := d.ReadSample()
			if err == io.EOF {
				break
			}
			if errors.Is(err, media.ErrNeedMore) {
				t.Fatalf("ErrNeedMore on complete source")
			}
			if err != nil {
				break
			}
			if s.Duration < 0 || s.DiscardPadding < 0 {
				t.Fatalf("negative duration/padding: dur=%v pad=%v", s.Duration, s.DiscardPadding)
			}
			totalBytes += int64(len(s.Data))
			if totalBytes > int64(len(data)) {
				t.Fatalf("demuxed bytes (%d) exceed input size (%d)", totalBytes, len(data))
			}
			if i > len(data)+1024 {
				t.Fatalf("unbounded sample count %d", i)
			}
		}

		for _, target := range []time.Duration{-time.Second, 0, time.Second, time.Hour, math.MaxInt64 / 2} {
			if err := d.Seek(target); err != nil {
				t.Fatalf("Seek(%v) failed: %v", target, err)
			}
			_, _ = d.ReadSample()
		}

		runtime.ReadMemStats(&msAfter)
		limit := uint64(4<<20) + 64*uint64(max(len(data), 1))
		if delta := msAfter.TotalAlloc - msBefore.TotalAlloc; delta > limit {
			t.Fatalf("memory amplification: %d bytes for %d input (limit %d)", delta, len(data), limit)
		}
	})
}
