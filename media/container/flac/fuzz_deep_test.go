package flac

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
)

type flacGen struct {
	b []byte
}

func (g *flacGen) u8() byte {
	if len(g.b) == 0 {
		return 0
	}
	v := g.b[0]
	g.b = g.b[1:]
	return v
}

func (g *flacGen) u16() uint16 { return uint16(g.u8())<<8 | uint16(g.u8()) }
func (g *flacGen) u32() uint32 { return uint32(g.u16())<<16 | uint32(g.u16()) }
func (g *flacGen) u64() uint64 { return uint64(g.u32())<<32 | uint64(g.u32()) }
func (g *flacGen) bytes(n int) []byte {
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

func flacCRC8(b []byte) byte {
	var c byte
	for _, v := range b {
		c ^= v
		for i := 0; i < 8; i++ {
			if c&0x80 != 0 {
				c = c<<1 ^ 0x07
			} else {
				c <<= 1
			}
		}
	}
	return c
}

func flacCRC16(b []byte) uint16 {
	var c uint16
	for _, v := range b {
		c = c<<8 ^ crc16Table(byte(c>>8)^v)
	}
	return c
}

func encodeUTF8Num(v uint64) []byte {
	if v < 0x80 {
		return []byte{byte(v)}
	}
	var n int
	switch {
	case v < 1<<11:
		n = 2
	case v < 1<<16:
		n = 3
	case v < 1<<21:
		n = 4
	case v < 1<<26:
		n = 5
	case v < 1<<31:
		n = 6
	default:
		n = 7
		v &= (1 << 36) - 1
	}
	out := make([]byte, n)
	for i := n - 1; i > 0; i-- {
		out[i] = 0x80 | byte(v&0x3f)
		v >>= 6
	}
	out[0] = byte(0xff<<(8-n)) | byte(v)
	return out
}

func buildStructuredFLAC(raw []byte) []byte {
	g := &flacGen{b: raw}
	var out bytes.Buffer

	// Optional ID3v2 header
	if g.u8()&3 == 0 {
		sz := int(g.u8() % 32)
		out.Write([]byte{'I', 'D', '3', 4, 0, 0, 0, 0, 0, byte(sz)})
		out.Write(make([]byte, sz))
	}
	out.WriteString("fLaC")

	rates := []int{8000, 16000, 22050, 44100, 48000, 96000, 1}
	rateIdx := int(g.u8()) % len(rates)
	rate := rates[rateIdx]
	ch := 1 + int(g.u8()%2)
	bps := 16
	totalSamples := uint64(g.u16()) * 1024
	if g.u8()&7 == 0 {
		totalSamples = 0 // trigger tail duration scan
	} else if g.u8()&0x1f == 0x1f {
		totalSamples = (1 << 36) - 1 // max 36-bit TotalSamples
	}

	// STREAMINFO
	var si [34]byte
	bs := uint16(4096)
	if g.u8()&1 != 0 {
		bs = 1152
	}
	binary.BigEndian.PutUint16(si[0:2], bs)
	binary.BigEndian.PutUint16(si[2:4], bs)
	si[10] = byte(rate >> 12)
	si[11] = byte(rate >> 4)
	si[12] = byte(rate<<4) | byte((ch-1)<<1) | byte((bps-1)>>4)
	si[13] = byte((bps-1)<<4) | byte((totalSamples>>32)&0x0f)
	binary.BigEndian.PutUint32(si[14:18], uint32(totalSamples))

	hasSeek := g.u8()&1 != 0
	hdrByte := byte(0)
	if !hasSeek {
		hdrByte |= 0x80
	}
	out.Write([]byte{hdrByte, 0, 0, 34})
	out.Write(si[:])

	if hasSeek {
		nPts := 1 + int(g.u8()%8)
		var st bytes.Buffer
		for i := 0; i < nPts; i++ {
			s := uint64(i) * uint64(bs)
			o := uint64(i) * 32
			if g.u8()&3 == 0 {
				s = g.u64()
				o = g.u64()
			}
			binary.Write(&st, binary.BigEndian, s)
			binary.Write(&st, binary.BigEndian, o)
			binary.Write(&st, binary.BigEndian, bs)
		}
		sb := st.Bytes()
		out.Write([]byte{0x83, byte(len(sb) >> 16), byte(len(sb) >> 8), byte(len(sb))})
		out.Write(sb)
	}

	// Frames with valid CRC-8 and CRC-16
	varBlock := g.u8()&1 != 0
	nFrames := 1 + int(g.u8()%8)
	baseNum := uint64(0)
	if g.u8()&7 == 0 {
		baseNum = g.u64() & ((1 << 36) - 1) // huge frame/sample number!
	}
	for i := 0; i < nFrames; i++ {
		var fr bytes.Buffer
		b1 := byte(0xf8)
		if varBlock {
			b1 = 0xf9
		}
		fr.Write([]byte{0xff, b1})
		// block size code 7 (16-bit - 1) or fixed code 0x0c (4096)
		bsCode := byte(0x0c)
		if g.u8()&3 == 0 {
			bsCode = 0x07
		}
		srCode := byte(0x00) // from STREAMINFO
		fr.WriteByte(bsCode<<4 | srCode)
		chCode := byte(ch - 1)
		bpsCode := byte(0x04) // 16-bit
		fr.WriteByte(chCode<<4 | bpsCode<<1)
		num := baseNum + uint64(i)
		if varBlock {
			num = baseNum + uint64(i)*uint64(bs)
		}
		fr.Write(encodeUTF8Num(num))
		if bsCode == 0x07 {
			binary.Write(&fr, binary.BigEndian, uint16(max(15, int(g.u16()))))
		}
		fr.WriteByte(flacCRC8(fr.Bytes()))
		fr.Write(g.bytes(4 + int(g.u8()%32)))
		crc := flacCRC16(fr.Bytes())
		if g.u8()&0x0f == 0 {
			crc ^= 1 // occasional corrupt CRC
		}
		binary.Write(&fr, binary.BigEndian, crc)
		out.Write(fr.Bytes())
	}

	if g.u8()&3 == 0 {
		out.WriteString("TAG")
		out.Write(make([]byte, 125))
	}
	return out.Bytes()
}

// FuzzDeepStructured tests structure-aware FLAC streams (valid CRC-8/CRC-16,
// hostile SEEKTABLE, 36-bit frame numbers, low sample rates, trailing tags)
// with sample-byte bounds, memory bounds, non-negative timing, and wall-clock limits.
func FuzzDeepStructured(f *testing.F) {
	f.Add([]byte{0, 0, 6, 0, 0x1f, 0x1f, 1, 1, 7, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	f.Add(append([]byte{1}, testdata(f, "flac16_ms.flac")...))
	f.Add(append([]byte{1}, testdata(f, "flac24_6ch.flac")...))

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) == 0 || len(raw) > 512<<10 {
			return
		}
		var data []byte
		if raw[0]&3 == 1 {
			data = raw[1:]
		} else {
			data = buildStructuredFLAC(raw[1:])
		}
		if len(data) == 0 || len(data) > 2<<20 {
			return
		}

		timer := time.AfterFunc(10*time.Second, func() {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			panic("flac FuzzDeepStructured hang:\n" + string(buf[:n]))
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
			if i&31 == 31 && time.Since(start) > 3*time.Second {
				t.Fatalf("ReadSample too slow (%v after %d samples)", time.Since(start), i)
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
			if s.PTS < 0 || s.Duration < 0 {
				t.Fatalf("negative sample timing: PTS=%v Dur=%v", s.PTS, s.Duration)
			}
			if len(s.Data) > media.MaxSampleSize {
				t.Fatalf("oversized sample %d", len(s.Data))
			}
			totalBytes += int64(len(s.Data))
			if totalBytes > int64(len(data)) {
				t.Fatalf("demuxed sample bytes (%d) exceed input size (%d)", totalBytes, len(data))
			}
			if i > len(data)+1024 {
				t.Fatalf("unbounded sample count %d from %d bytes", i, len(data))
			}
		}

		for _, target := range []time.Duration{-time.Second, 0, time.Second, d.Duration() / 2, math.MaxInt64 / 2} {
			if d.Seek(target) == nil {
				for j := 0; j < 8; j++ {
					if _, err := d.ReadSample(); err != nil {
						break
					}
				}
			}
		}

		runtime.ReadMemStats(&msAfter)
		limit := uint64(4<<20) + 64*uint64(max(len(data), 1))
		if delta := msAfter.TotalAlloc - msBefore.TotalAlloc; delta > limit {
			t.Fatalf("memory amplification: %d bytes for %d input (limit %d)", delta, len(data), limit)
		}
	})
}
