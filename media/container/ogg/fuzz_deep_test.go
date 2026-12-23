package ogg

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"browser/media"
)

type oggGen struct {
	b []byte
}

func (g *oggGen) u8() byte {
	if len(g.b) == 0 {
		return 0
	}
	v := g.b[0]
	g.b = g.b[1:]
	return v
}

func (g *oggGen) u16() uint16 { return uint16(g.u8())<<8 | uint16(g.u8()) }
func (g *oggGen) u32() uint32 { return uint32(g.u16())<<16 | uint32(g.u16()) }
func (g *oggGen) u64() uint64 { return uint64(g.u32())<<32 | uint64(g.u32()) }
func (g *oggGen) bytes(n int) []byte {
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

// mkOggPage builds a CRC-valid Ogg page from packets/segments.
func mkOggPage(flags byte, granule int64, serial, seq uint32, segs []byte, body []byte) []byte {
	p := make([]byte, headerSize+len(segs)+len(body))
	copy(p[0:4], "OggS")
	p[4] = 0
	p[5] = flags
	binary.LittleEndian.PutUint64(p[6:14], uint64(granule))
	binary.LittleEndian.PutUint32(p[14:18], serial)
	binary.LittleEndian.PutUint32(p[18:22], seq)
	p[26] = byte(len(segs))
	copy(p[headerSize:], segs)
	copy(p[headerSize+len(segs):], body)
	binary.LittleEndian.PutUint32(p[22:26], pageCRC(p))
	return p
}

func packetPage(flags byte, granule int64, serial, seq uint32, pkts ...[]byte) []byte {
	var segs, body []byte
	for _, pk := range pkts {
		rem := pk
		for len(rem) >= 255 {
			if len(segs) >= 255 {
				break
			}
			segs = append(segs, 255)
			body = append(body, rem[:255]...)
			rem = rem[255:]
		}
		if len(segs) < 255 {
			segs = append(segs, byte(len(rem)))
			body = append(body, rem...)
		}
	}
	return mkOggPage(flags, granule, serial, seq, segs, body)
}

func buildOpusHead(ch byte, preSkip uint16) []byte {
	h := make([]byte, 19)
	copy(h, "OpusHead")
	h[8] = 1
	h[9] = ch
	binary.LittleEndian.PutUint16(h[10:12], preSkip)
	binary.LittleEndian.PutUint32(h[12:16], 48000)
	return h
}

func buildFLACMapping(rate, ch, bps int, numHeaders uint16) []byte {
	m := make([]byte, 51)
	m[0] = 0x7f
	copy(m[1:5], "FLAC")
	m[5] = 1
	m[6] = 0
	binary.BigEndian.PutUint16(m[7:9], numHeaders)
	copy(m[9:13], "fLaC")
	m[13] = 0x80 // last metadata block + STREAMINFO
	m[16] = 34
	// STREAMINFO at m[17:51]
	binary.BigEndian.PutUint16(m[17:19], 4096)
	binary.BigEndian.PutUint16(m[19:21], 4096)
	m[27] = byte(rate >> 12)
	m[28] = byte(rate >> 4)
	m[29] = byte(rate<<4) | byte((ch-1)<<1) | byte((bps-1)>>4)
	m[30] = byte((bps - 1) << 4)
	return m
}

func buildStructuredOgg(raw []byte) []byte {
	g := &oggGen{b: raw}
	var out bytes.Buffer

	nLinks := 1 + int(g.u8()%3)
	for link := 0; link < nLinks; link++ {
		nStreams := 1 + int(g.u8()%3)
		if link == 0 && g.u8()&0x1f == 0x1f {
			nStreams = 66 // test > MaxTracks
		}
		type stInfo struct {
			serial uint32
			kind   int // 0=opus, 1=flac
			seq    uint32
		}
		var sts []stInfo
		for s := 0; s < nStreams; s++ {
			ser := uint32(link*1000 + s + 1)
			kind := int(g.u8() % 2)
			sts = append(sts, stInfo{serial: ser, kind: kind})
			var bos []byte
			if kind == 0 {
				bos = buildOpusHead(byte(1+g.u8()%2), g.u16())
			} else {
				bos = buildFLACMapping(44100, 2, 16, uint16(g.u8()%3))
			}
			out.Write(packetPage(flagBOS, 0, ser, 0, bos))
			sts[s].seq = 1
		}
		// Header pages
		for s := range sts {
			if sts[s].kind == 0 {
				out.Write(packetPage(0, 0, sts[s].serial, sts[s].seq, append([]byte("OpusTags"), make([]byte, 8)...)))
				sts[s].seq++
			}
		}
		// Multi-page spanning packet + data pages
		nPages := 1 + int(g.u8()%8)
		for p := 0; p < nPages; p++ {
			idx := int(g.u8()) % len(sts)
			st := &sts[idx]
			if g.u8()&7 == 0 {
				// Emit a multi-page packet (lacing 255 on page 1, flagCont on page 2)
				seg1 := []byte{255, 255}
				body1 := g.bytes(510)
				out.Write(mkOggPage(0, -1, st.serial, st.seq, seg1, body1))
				st.seq++
				seg2 := []byte{16}
				body2 := g.bytes(16)
				out.Write(mkOggPage(flagCont, int64(p+1)*960, st.serial, st.seq, seg2, body2))
				st.seq++
				continue
			}
			flags := byte(0)
			if g.u8()&7 == 0 {
				flags |= flagCont
			}
			if p == nPages-1 {
				flags |= flagEOS
			}
			var gran int64
			switch g.u8() % 5 {
			case 0:
				gran = int64(p+1) * 960
			case 1:
				gran = -1
			case 2:
				gran = int64(g.u64())
			case 3:
				gran = maxGranule + int64(g.u16())
			case 4:
				gran = int64(g.u16())
			}
			nPkts := 1 + int(g.u8()%4)
			var pkts [][]byte
			for k := 0; k < nPkts; k++ {
				var pk []byte
				if st.kind == 0 {
					pk = append([]byte{g.u8()}, g.bytes(1+int(g.u8()%16))...)
				} else {
					pk = append([]byte{0xff, 0xf8, g.u8(), g.u8(), g.u8()}, g.bytes(1+int(g.u8()%16))...)
				}
				pkts = append(pkts, pk)
			}
			seq := st.seq
			if g.u8()&0x0f == 0 {
				seq += uint32(g.u8() % 4) // sequence gap
			}
			st.seq = seq + 1
			out.Write(packetPage(flags, gran, st.serial, seq, pkts...))
		}
		// Mark all streams EOS if chaining
		if link+1 < nLinks {
			for s := range sts {
				out.Write(packetPage(flagEOS, int64(nPages+1)*960, sts[s].serial, sts[s].seq, []byte{0x00, 0x01}))
			}
		}
	}
	return out.Bytes()
}

// FuzzDeepStructured builds CRC-valid Ogg streams (Opus/FLAC/multi-stream/chained)
// and also mutates testdata seeds, verifying sample-byte bounds, memory bounds,
// non-negative durations, and seek termination.
func FuzzDeepStructured(f *testing.F) {
	f.Add([]byte{0, 0, 1, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10})
	f.Add([]byte{0, 2, 0x1f, 0, 0, 2, 3, 4, 5, 6, 7, 8, 9, 10})
	files, _ := filepath.Glob("testdata/*.ogg")
	for _, p := range files {
		if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
			f.Add(append([]byte{1}, b...))
		}
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) == 0 || len(raw) > 512<<10 {
			return
		}
		var data []byte
		if raw[0]&3 == 1 {
			data = raw[1:]
		} else {
			data = buildStructuredOgg(raw[1:])
		}
		if len(data) == 0 || len(data) > 2<<20 {
			return
		}

		timer := time.AfterFunc(10*time.Second, func() {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			panic("ogg FuzzDeepStructured hang:\n" + string(buf[:n]))
		})
		defer timer.Stop()

		var msBefore, msAfter runtime.MemStats
		runtime.ReadMemStats(&msBefore)
		start := time.Now()

		d, err := Open(newMem(data))
		if err != nil {
			runtime.ReadMemStats(&msAfter)
			limit := uint64(4<<20) + 64*uint64(max(len(data), 1))
			if delta := msAfter.TotalAlloc - msBefore.TotalAlloc; delta > limit {
				t.Fatalf("memory amplification in Open error: %d bytes for %d input", delta, len(data))
			}
			return
		}
		tr := d.Tracks()
		if len(tr) == 0 || len(tr) > media.MaxTracks {
			t.Fatalf("invalid track count %d", len(tr))
		}
		if dur := d.Duration(); dur < 0 {
			t.Fatalf("negative duration %v", dur)
		}

		var totalBytes int64
		for i := 0; ; i++ {
			if i&63 == 63 && time.Since(start) > 3*time.Second {
				t.Fatalf("ReadSample too slow (%v after %d samples)", time.Since(start), i)
			}
			s, err := d.ReadSample()
			if errors.Is(err, io.EOF) {
				break
			}
			if errors.Is(err, media.ErrNeedMore) {
				t.Fatalf("ErrNeedMore on complete source")
			}
			if err != nil {
				t.Fatalf("ReadSample error: %v", err)
			}
			if s.Duration < 0 || s.DiscardPadding < 0 {
				t.Fatalf("negative duration/padding: %+v", s)
			}
			if len(s.Data) > media.MaxSampleSize {
				t.Fatalf("oversized sample %d", len(s.Data))
			}
			totalBytes += int64(len(s.Data))
			if totalBytes > int64(len(data)) {
				t.Fatalf("demuxed sample bytes (%d) exceed input size (%d)", totalBytes, len(data))
			}
			if i > 4*len(data)+16 {
				t.Fatalf("unbounded sample count %d from %d bytes", i, len(data))
			}
		}

		for _, target := range []time.Duration{-time.Second, 0, time.Second, d.Duration() / 2, math.MaxInt64 / 2} {
			if err := d.Seek(target); err != nil {
				t.Fatalf("Seek(%v): %v", target, err)
			}
			for j := 0; j < 16; j++ {
				if _, err := d.ReadSample(); err != nil {
					break
				}
			}
		}

		runtime.ReadMemStats(&msAfter)
		limit := uint64(4<<20) + 64*uint64(max(len(data), 1))
		if delta := msAfter.TotalAlloc - msBefore.TotalAlloc; delta > limit {
			t.Fatalf("memory amplification in Open+Demux+Seek: %d bytes for %d input (limit %d)", delta, len(data), limit)
		}
	})
}
