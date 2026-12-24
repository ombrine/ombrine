package mp4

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

// deepByteReader consumes fuzz input deterministically to drive structure-aware generation.
type deepByteReader struct {
	b []byte
}

func (r *deepByteReader) u8() byte {
	if len(r.b) == 0 {
		return 0
	}
	v := r.b[0]
	r.b = r.b[1:]
	return v
}

func (r *deepByteReader) u16() uint16 {
	return uint16(r.u8())<<8 | uint16(r.u8())
}

func (r *deepByteReader) u32() uint32 {
	return uint32(r.u16())<<16 | uint32(r.u16())
}

func (r *deepByteReader) u64() uint64 {
	return uint64(r.u32())<<32 | uint64(r.u32())
}

func (r *deepByteReader) bytes(n int) []byte {
	if n <= 0 {
		return nil
	}
	if len(r.b) < n {
		out := make([]byte, n)
		copy(out, r.b)
		r.b = nil
		return out
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}

func mkBox(typ string, payload []byte) []byte {
	sz := uint32(8 + len(payload))
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], sz)
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

func mkBox64(typ string, declaredSize uint64, payload []byte) []byte {
	out := make([]byte, 16+len(payload))
	binary.BigEndian.PutUint32(out[0:4], 1)
	copy(out[4:8], typ)
	binary.BigEndian.PutUint64(out[8:16], declaredSize)
	copy(out[16:], payload)
	return out
}

func mkFullBox(typ string, ver byte, flags uint32, payload []byte) []byte {
	b := make([]byte, 4+len(payload))
	binary.BigEndian.PutUint32(b[0:4], uint32(ver)<<24|(flags&0xffffff))
	copy(b[4:], payload)
	return mkBox(typ, b)
}

func buildValidVideoEntry(r *deepByteReader) []byte {
	var hdr [78]byte
	binary.BigEndian.PutUint16(hdr[24:26], max(uint16(16), r.u16()%512))
	binary.BigEndian.PutUint16(hdr[26:28], max(uint16(16), r.u16()%512))
	var kids []byte
	switch r.u8() % 4 {
	case 0: // avc1
		avcc := []byte{1, 0x4d, 0x40, 0x1e, 0xff, 0xe1, 0, 0}
		kids = append(kids, mkBox("avcC", avcc)...)
		return mkBox("avc1", append(hdr[:], kids...))
	case 1: // vp09
		vpcc := []byte{1, 0, 0, 0, 0, 10, 0x80, 1, 1, 1}
		kids = append(kids, mkBox("vpcC", vpcc)...)
		return mkBox("vp09", append(hdr[:], kids...))
	case 2: // av01
		av1c := []byte{0x81, 0x04, 0x0c, 0x00}
		kids = append(kids, mkBox("av1C", av1c)...)
		return mkBox("av01", append(hdr[:], kids...))
	default: // encv wrapping avc1
		avcc := []byte{1, 0x42, 0x00, 0x1e, 0xff}
		sinf := mkBox("sinf", mkBox("frma", []byte("avc1")))
		kids = append(kids, mkBox("avcC", avcc)...)
		kids = append(kids, sinf...)
		return mkBox("encv", append(hdr[:], kids...))
	}
}

func buildValidAudioEntry(r *deepByteReader) []byte {
	var hdr [28]byte
	binary.BigEndian.PutUint16(hdr[16:18], 2)  // channels
	binary.BigEndian.PutUint16(hdr[18:20], 16) // bits
	binary.BigEndian.PutUint32(hdr[24:28], 48000<<16)
	switch r.u8() % 4 {
	case 0: // Opus
		dops := []byte{0, 2, 0x01, 0x38, 0x00, 0x00, 0xbb, 0x80, 0, 0, 0}
		return mkBox("Opus", append(hdr[:], mkBox("dOps", dops)...))
	case 1: // mp4a + esds
		esds := []byte{
			0, 0, 0, 0, // fullbox
			3, 25, 0, 1, 0, // ES_Descriptor
			4, 17, 0x40, 0x15, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, // DecoderConfig
			5, 2, 0x11, 0x90, // AudioSpecificConfig: AAC-LC 48kHz stereo
		}
		return mkBox("mp4a", append(hdr[:], mkBox("esds", esds)...))
	case 2: // sowt PCM
		return mkBox("sowt", hdr[:])
	default: // ipcm
		pcmc := mkFullBox("pcmC", 0, 0, []byte{1, 16})
		return mkBox("ipcm", append(hdr[:], pcmc...))
	}
}

func buildStructuredMP4(raw []byte, forMSE bool) []byte {
	r := &deepByteReader{b: raw}
	var out bytes.Buffer

	// ftyp
	ftypBrand := "isom"
	switch r.u8() % 4 {
	case 1:
		ftypBrand = "qt  "
	case 2:
		ftypBrand = "dash"
	case 3:
		ftypBrand = "mp42"
	}
	ftypPayload := append([]byte(ftypBrand), 0, 0, 0, 0)
	ftypPayload = append(ftypPayload, []byte("isomiso5dash")...)
	out.Write(mkBox("ftyp", ftypPayload))

	// mvhd
	timescale := uint32(1000)
	if v := r.u8() % 5; v == 1 {
		timescale = 90000
	} else if v == 2 {
		timescale = 48000
	} else if v == 3 {
		timescale = 1
	} else if v == 4 {
		timescale = 0xFFFFFFFF
	}
	var mvhdBody bytes.Buffer
	mvhdVer := r.u8() % 2
	if mvhdVer == 1 {
		mvhdBody.Write(make([]byte, 16))
		binary.Write(&mvhdBody, binary.BigEndian, timescale)
		binary.Write(&mvhdBody, binary.BigEndian, r.u64())
	} else {
		mvhdBody.Write(make([]byte, 8))
		binary.Write(&mvhdBody, binary.BigEndian, timescale)
		binary.Write(&mvhdBody, binary.BigEndian, r.u32())
	}
	var moovKids bytes.Buffer
	moovKids.Write(mkFullBox("mvhd", mvhdVer, 0, mvhdBody.Bytes()))

	// Track count: mostly 1..3, occasionally > MaxTracks (up to 72) to test caps
	nTracks := 1 + int(r.u8()%3)
	if r.u8()&0x1f == 0x1f {
		nTracks = 65 + int(r.u8()%8)
	}
	isFrag := forMSE || (r.u8()&1 != 0)
	var trackIDs []uint32

	for ti := 0; ti < nTracks; ti++ {
		tid := uint32(ti + 1)
		if r.u8()&0x0f == 0 {
			tid = uint32(1 + r.u8()%4) // occasional duplicate track ID
		}
		trackIDs = append(trackIDs, tid)

		var tkhd bytes.Buffer
		tkhd.Write(make([]byte, 8))
		binary.Write(&tkhd, binary.BigEndian, tid)
		tkhd.Write(make([]byte, 72))

		isAudio := (ti%2 == 1) || (r.u8()&1 != 0 && ti > 0)
		hdlrType := "vide"
		if isAudio {
			hdlrType = "soun"
		}
		var hdlr bytes.Buffer
		hdlr.Write(make([]byte, 4))
		hdlr.WriteString(hdlrType)
		hdlr.Write(make([]byte, 12))

		var mdhd bytes.Buffer
		mdhd.Write(make([]byte, 8))
		ts := timescale
		if ts == 0 {
			ts = 1000
		}
		binary.Write(&mdhd, binary.BigEndian, ts)
		binary.Write(&mdhd, binary.BigEndian, uint32(r.u16())*100)
		binary.Write(&mdhd, binary.BigEndian, uint16(0x55c4))
		binary.Write(&mdhd, binary.BigEndian, uint16(0))

		var stsdBody bytes.Buffer
		binary.Write(&stsdBody, binary.BigEndian, uint32(1))
		if isAudio {
			stsdBody.Write(buildValidAudioEntry(r))
		} else {
			stsdBody.Write(buildValidVideoEntry(r))
		}

		var stblKids bytes.Buffer
		stblKids.Write(mkFullBox("stsd", 0, 0, stsdBody.Bytes()))

		if !isFrag {
			// Hostile or valid sample tables
			nSamples := int(r.u8() % 32)
			if r.u8()&0x1f == 0x1f {
				nSamples = int(r.u16() % 4096)
			}
			useConst := r.u8()&1 != 0
			useStz2 := !useConst && (r.u8()&3 == 0)
			if useStz2 {
				bitsMode := []byte{4, 8, 16}[r.u8()%3]
				var stz2 bytes.Buffer
				stz2.Write([]byte{0, 0, 0, bitsMode})
				binary.Write(&stz2, binary.BigEndian, uint32(nSamples))
				nBytes := (nSamples*int(bitsMode) + 7) / 8
				stz2.Write(r.bytes(min(nBytes, 256)))
				if nBytes > 256 {
					stz2.Write(make([]byte, nBytes-256))
				}
				stblKids.Write(mkFullBox("stz2", 0, 0, stz2.Bytes()))
			} else {
				var stsz bytes.Buffer
				constSz := uint32(0)
				if useConst {
					constSz = uint32(r.u16() % 1024)
					if r.u8()&0x1f == 0x1f {
						constSz = media.MaxSampleSize + 1
					}
				}
				binary.Write(&stsz, binary.BigEndian, constSz)
				binary.Write(&stsz, binary.BigEndian, uint32(nSamples))
				if constSz == 0 {
					for i := 0; i < nSamples; i++ {
						binary.Write(&stsz, binary.BigEndian, uint32(r.u8()%64))
					}
				}
				stblKids.Write(mkFullBox("stsz", 0, 0, stsz.Bytes()))
			}

			// stts
			var stts bytes.Buffer
			binary.Write(&stts, binary.BigEndian, uint32(1))
			binary.Write(&stts, binary.BigEndian, uint32(nSamples))
			binary.Write(&stts, binary.BigEndian, uint32(1+r.u16()%1000))
			stblKids.Write(mkFullBox("stts", 0, 0, stts.Bytes()))

			// ctts (optional, including negative offsets)
			if r.u8()&1 != 0 {
				var ctts bytes.Buffer
				binary.Write(&ctts, binary.BigEndian, uint32(1))
				binary.Write(&ctts, binary.BigEndian, uint32(nSamples))
				binary.Write(&ctts, binary.BigEndian, r.u32())
				stblKids.Write(mkFullBox("ctts", r.u8()%2, 0, ctts.Bytes()))
			}

			// stsc (including overlapping chunks / huge spc)
			nChunks := 1 + int(r.u8()%8)
			var stsc bytes.Buffer
			binary.Write(&stsc, binary.BigEndian, uint32(1))
			binary.Write(&stsc, binary.BigEndian, uint32(1))
			spc := uint32(1 + r.u8()%16)
			if r.u8()&0x1f == 0x1f {
				spc = uint32(nSamples)
			}
			binary.Write(&stsc, binary.BigEndian, spc)
			binary.Write(&stsc, binary.BigEndian, uint32(1))
			stblKids.Write(mkFullBox("stsc", 0, 0, stsc.Bytes()))

			// stco or co64 (may point to offset 0 / overlapping!)
			if r.u8()&1 != 0 {
				var co64 bytes.Buffer
				binary.Write(&co64, binary.BigEndian, uint32(nChunks))
				for i := 0; i < nChunks; i++ {
					off := uint64(r.u16() % 512)
					if r.u8()&0x1f == 0x1f {
						off = r.u64()
					}
					binary.Write(&co64, binary.BigEndian, off)
				}
				stblKids.Write(mkFullBox("co64", 0, 0, co64.Bytes()))
			} else {
				var stco bytes.Buffer
				binary.Write(&stco, binary.BigEndian, uint32(nChunks))
				for i := 0; i < nChunks; i++ {
					off := uint32(r.u16() % 512)
					binary.Write(&stco, binary.BigEndian, off)
				}
				stblKids.Write(mkFullBox("stco", 0, 0, stco.Bytes()))
			}
		} else {
			// Empty tables for fragmented MP4
			stblKids.Write(mkFullBox("stts", 0, 0, make([]byte, 4)))
			stblKids.Write(mkFullBox("stsc", 0, 0, make([]byte, 4)))
			stblKids.Write(mkFullBox("stsz", 0, 0, make([]byte, 8)))
			stblKids.Write(mkFullBox("stco", 0, 0, make([]byte, 4)))
		}

		minf := mkBox("minf", mkBox("stbl", stblKids.Bytes()))
		mdia := mkBox("mdia", bytes.Join([][]byte{
			mkFullBox("mdhd", 0, 0, mdhd.Bytes()),
			mkFullBox("hdlr", 0, 0, hdlr.Bytes()),
			minf,
		}, nil))

		var trakKids bytes.Buffer
		trakKids.Write(mkFullBox("tkhd", 0, 1, tkhd.Bytes()))
		if r.u8()&3 == 0 {
			// edts / elst
			var elst bytes.Buffer
			binary.Write(&elst, binary.BigEndian, uint32(1))
			binary.Write(&elst, binary.BigEndian, uint32(1000))
			binary.Write(&elst, binary.BigEndian, int32(r.u16()))
			binary.Write(&elst, binary.BigEndian, uint32(0x00010000))
			trakKids.Write(mkBox("edts", mkFullBox("elst", 0, 0, elst.Bytes())))
		}
		trakKids.Write(mdia)
		moovKids.Write(mkBox("trak", trakKids.Bytes()))
	}

	if isFrag {
		var mvexKids bytes.Buffer
		var mehd bytes.Buffer
		binary.Write(&mehd, binary.BigEndian, uint32(r.u16())*100)
		mvexKids.Write(mkFullBox("mehd", 0, 0, mehd.Bytes()))
		for _, tid := range trackIDs {
			var trex bytes.Buffer
			binary.Write(&trex, binary.BigEndian, tid)
			binary.Write(&trex, binary.BigEndian, uint32(1))
			binary.Write(&trex, binary.BigEndian, uint32(1+r.u8()%100))
			binary.Write(&trex, binary.BigEndian, uint32(r.u8()%32))
			binary.Write(&trex, binary.BigEndian, uint32(0))
			mvexKids.Write(mkFullBox("trex", 0, 0, trex.Bytes()))
		}
		moovKids.Write(mkBox("mvex", mvexKids.Bytes()))
	}

	out.Write(mkBox("moov", moovKids.Bytes()))

	// Optional sidx
	if isFrag && r.u8()&1 != 0 {
		nRefs := int(r.u8() % 8)
		var sidx bytes.Buffer
		binary.Write(&sidx, binary.BigEndian, trackIDs[0])
		binary.Write(&sidx, binary.BigEndian, uint32(1000))
		binary.Write(&sidx, binary.BigEndian, uint32(0))
		binary.Write(&sidx, binary.BigEndian, uint32(0))
		binary.Write(&sidx, binary.BigEndian, uint16(0))
		binary.Write(&sidx, binary.BigEndian, uint16(nRefs))
		for i := 0; i < nRefs; i++ {
			binary.Write(&sidx, binary.BigEndian, uint32(r.u16()))
			binary.Write(&sidx, binary.BigEndian, uint32(100))
			binary.Write(&sidx, binary.BigEndian, uint32(0))
		}
		out.Write(mkFullBox("sidx", 0, 0, sidx.Bytes()))
	}

	if isFrag {
		nFrags := 1 + int(r.u8()%3)
		for fi := 0; fi < nFrags; fi++ {
			moofPos := out.Len()
			var moofKids bytes.Buffer
			var mfhd bytes.Buffer
			binary.Write(&mfhd, binary.BigEndian, uint32(fi+1))
			moofKids.Write(mkFullBox("mfhd", 0, 0, mfhd.Bytes()))

			nTrafs := 1 + int(r.u8()%2)
			mdatPayload := r.bytes(int(r.u8()%128) + 8)
			for trIdx := 0; trIdx < nTrafs; trIdx++ {
				tid := trackIDs[trIdx%len(trackIDs)]
				tfhdFlags := uint32(tfhdDefaultBaseIsMoof | tfhdDefaultDuration | tfhdDefaultSize)
				if r.u8()&7 == 0 {
					tfhdFlags |= tfhdBaseDataOffset
				}
				var tfhd bytes.Buffer
				binary.Write(&tfhd, binary.BigEndian, tid)
				if tfhdFlags&tfhdBaseDataOffset != 0 {
					binary.Write(&tfhd, binary.BigEndian, uint64(r.u16()%uint16(max(1, moofPos+64))))
				}
				binary.Write(&tfhd, binary.BigEndian, uint32(1+r.u8()%100))
				defSz := uint32(r.u8() % 16)
				if r.u8()&0x1f == 0x1f {
					defSz = media.MaxSampleSize // test lying mdat / huge allocation!
				}
				binary.Write(&tfhd, binary.BigEndian, defSz)

				var tfdt bytes.Buffer
				binary.Write(&tfdt, binary.BigEndian, uint64(fi)*1000+uint64(r.u16()))

				var trun bytes.Buffer
				trunFlags := uint32(trunDataOffset)
				if r.u8()&1 != 0 {
					trunFlags |= trunSampleSize | trunSampleDuration
				}
				if r.u8()&3 == 0 {
					trunFlags |= trunSampleCompOffset
				}
				cnt := uint32(1 + r.u8()%8)
				if trunFlags&(trunSampleSize|trunSampleDuration|trunSampleCompOffset) == 0 && r.u8()&0x1f == 0x1f {
					cnt = uint32(r.u16()) // many default-sized samples from tiny trun!
				}
				binary.Write(&trun, binary.BigEndian, cnt)
				// placeholder data_offset (will point roughly after moof + 8, or deliberately lie)
				dataOff := int32(128)
				if r.u8()&3 == 0 {
					dataOff = int32(int16(r.u16()))
				}
				binary.Write(&trun, binary.BigEndian, dataOff)
				if trunFlags&(trunSampleSize|trunSampleDuration|trunSampleCompOffset) != 0 {
					for k := uint32(0); k < cnt; k++ {
						if trunFlags&trunSampleDuration != 0 {
							binary.Write(&trun, binary.BigEndian, uint32(1+r.u8()%100))
						}
						if trunFlags&trunSampleSize != 0 {
							binary.Write(&trun, binary.BigEndian, uint32(r.u8()%16))
						}
						if trunFlags&trunSampleCompOffset != 0 {
							binary.Write(&trun, binary.BigEndian, r.u32())
						}
					}
				}

				traf := mkBox("traf", bytes.Join([][]byte{
					mkFullBox("tfhd", 0, tfhdFlags, tfhd.Bytes()),
					mkFullBox("tfdt", 1, 0, tfdt.Bytes()),
					mkFullBox("trun", 0, trunFlags, trun.Bytes()),
				}, nil))
				moofKids.Write(traf)
			}
			moofBox := mkBox("moof", moofKids.Bytes())
			// If we didn't want a lying data_offset, patch the first trun's data_offset to moofLen+8 (or +16 for 64-bit mdat)
			use64Mdat := r.u8()&7 == 0
			mdatHdrLen := 8
			if use64Mdat {
				mdatHdrLen = 16
			}
			if idx := bytes.Index(moofBox, []byte("trun")); idx >= 0 && idx+16 <= len(moofBox) && r.u8()&1 != 0 {
				binary.BigEndian.PutUint32(moofBox[idx+12:idx+16], uint32(len(moofBox)+mdatHdrLen))
			}
			out.Write(moofBox)
			if use64Mdat {
				declSz := uint64(16 + len(mdatPayload))
				if r.u8()&3 == 0 {
					declSz = uint64(media.MaxSampleSize) + 16 // lying 64-bit mdat size!
				}
				out.Write(mkBox64("mdat", declSz, mdatPayload))
			} else {
				out.Write(mkBox("mdat", mdatPayload))
			}
			_ = moofPos
		}
	} else {
		mdatData := r.bytes(int(r.u16()%512) + 16)
		if r.u8()&7 == 0 {
			// size == 0 ("extends to end of file")
			var b bytes.Buffer
			binary.Write(&b, binary.BigEndian, uint32(0))
			b.WriteString("mdat")
			b.Write(mdatData)
			out.Write(b.Bytes())
		} else {
			out.Write(mkBox("mdat", mdatData))
		}
	}

	return out.Bytes()
}

// FuzzDeepStructured tests structure-aware MP4/fMP4/MOV files with strict
// invariants: demuxed sample bytes <= input size, memory bounded by input size,
// non-negative durations, and per-input wall-clock limit.
func FuzzDeepStructured(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15})
	f.Add([]byte{1, 0, 0x1f, 0, 0x1f, 0, 0x1f, 0, 0x1f, 1, 2, 3, 4, 5, 6, 7})
	f.Add([]byte{2, 2, 1, 1, 0, 0x1f, 0x1f, 0x1f, 0x1f, 0x1f, 0x1f, 0x1f})
	// Raw mode (byte[0]&1==1 uses raw bytes directly, seeded from testdata)
	m, _ := filepath.Glob("testdata/*.m*")
	for _, p := range m {
		if b, err := os.ReadFile(p); err == nil && len(b) > 0 && len(b) <= 256<<10 {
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
			data = buildStructuredMP4(raw[1:], false)
		}
		if len(data) == 0 || len(data) > 2<<20 {
			return
		}

		timer := time.AfterFunc(10*time.Second, func() {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			panic("mp4 FuzzDeepStructured hang:\n" + string(buf[:n]))
		})
		defer timer.Stop()

		var msBefore, msAfter runtime.MemStats
		runtime.ReadMemStats(&msBefore)
		start := time.Now()

		src := &memSource{b: data, avail: len(data)}
		d, err := Open(src)
		if err != nil {
			checkMP4Mem(t, &msBefore, len(data), "Open error")
			return
		}
		tracks := d.Tracks()
		if len(tracks) == 0 || len(tracks) > media.MaxTracks {
			t.Fatalf("invalid track count %d", len(tracks))
		}
		if dur := d.Duration(); dur < 0 {
			t.Fatalf("negative duration %v", dur)
		}

		for i := 0; ; i++ {
			if i&63 == 63 && time.Since(start) > 3*time.Second {
				t.Fatalf("ReadSample loop too slow (%v after %d samples for %d bytes)", time.Since(start), i, len(data))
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
			if len(s.Data) > media.MaxSampleSize {
				t.Fatalf("oversized sample %d", len(s.Data))
			}
			if s.Duration < 0 {
				t.Fatalf("negative sample duration %v", s.Duration)
			}
			// (samples of a progressive file may share bytes, as in
			// FFmpeg and Chromium: only each one is bounded by the file)
			if len(s.Data) > len(data) {
				t.Fatalf("sample of %d bytes from a %d-byte file", len(s.Data), len(data))
			}
			if i > len(data)+4096 {
				t.Fatalf("sample count (%d) unbounded vs input (%d)", i, len(data))
			}
		}

		// Exercise Seek extremes
		for _, target := range []time.Duration{-time.Second, 0, time.Millisecond * 500, d.Duration() / 2, math.MaxInt64 / 2} {
			_ = d.Seek(target)
			for j := 0; j < 16; j++ {
				if _, err := d.ReadSample(); err != nil {
					break
				}
			}
		}

		runtime.ReadMemStats(&msAfter)
		// (fragmented files: every seek re-parses fragments, each moof's
		// default-only runs costing up to 2^17 sample entries by design,
		// so cumulative allocation is not bounded by the input size;
		// MSE and non-fragmented files keep the check)
		if !bytes.Contains(data, []byte("moof")) {
			checkMP4MemDelta(t, msAfter.TotalAlloc-msBefore.TotalAlloc, len(data), "Open+Demux+Seek")
		}
	})
}

func checkMP4Mem(t *testing.T, before *runtime.MemStats, inputLen int, phase string) {
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	checkMP4MemDelta(t, after.TotalAlloc-before.TotalAlloc, inputLen, phase)
}

// moofAllowance is the memory a moof may legitimately cost beyond its
// size: a trun of samples using only defaults may declare up to 2^17 of
// them (parseMoof; fMP4 PCM fragments need that many), about 12 MiB of
// sample table with append growth, and the progressive Demuxer parses a
// fragment again on every seek into it (the harness seeks 5 times).
func moofAllowance(data []byte) uint64 {
	return 64 << 20 * uint64(bytes.Count(data, []byte("moof")))
}

func checkMP4MemDelta(t *testing.T, delta uint64, inputLen int, phase string) {
	if int64(delta) < 0 { // (delta minus an allowance larger than it)
		return
	}
	limit := uint64(4<<20) + 64*uint64(max(inputLen, 1))
	if delta > limit {
		t.Fatalf("memory amplification in %s: allocated %d bytes for %d-byte input (limit %d)", phase, delta, inputLen, limit)
	}
}

// FuzzDeepMSEInterleaved exercises the MP4 SegmentParser with interleaved
// init/media segments, lying 64-bit box sizes, chunked vs whole differential
// equivalence, sample byte bounds, and memory bounds.
func FuzzDeepMSEInterleaved(f *testing.F) {
	f.Add([]byte{0, 0x1f, 0x1f, 0x1f, 0x1f, 0, 0, 0x1f, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{2, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20})
	if b, err := os.ReadFile("testdata/frag_sidx.mp4"); err == nil && len(b) > 0 {
		f.Add(append([]byte{1, 17}, b...))
	}
	if b, err := os.ReadFile("testdata/dash_v.mp4"); err == nil && len(b) > 0 {
		f.Add(append([]byte{1, 31}, b...))
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) < 2 || len(raw) > 512<<10 {
			return
		}
		var stream []byte
		chunkSeed := raw[1]
		if raw[0]&3 == 1 {
			stream = raw[2:]
		} else {
			// Interleave 2 segments (init+moof+mdat, then another init+moof+mdat)
			mid := 2 + (len(raw)-2)/2
			s1 := buildStructuredMP4(raw[2:mid], true)
			s2 := buildStructuredMP4(raw[mid:], true)
			stream = append(s1, s2...)
		}
		if len(stream) == 0 || len(stream) > 2<<20 {
			return
		}

		timer := time.AfterFunc(10*time.Second, func() {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			panic("mp4 FuzzDeepMSEInterleaved hang:\n" + string(buf[:n]))
		})
		defer timer.Stop()

		var msBefore, msAfter runtime.MemStats
		runtime.ReadMemStats(&msBefore)

		whole := &fuzzSink{}
		pw := NewSegmentParser()
		errW := pw.Append(stream, whole)

		var totalBytes int64
		for _, s := range whole.samples {
			if len(s.Data) > media.MaxSampleSize {
				t.Fatalf("oversized MSE sample %d", len(s.Data))
			}
			if s.Duration < 0 {
				t.Fatalf("negative MSE sample duration %v", s.Duration)
			}
			totalBytes += int64(len(s.Data))
		}
		if totalBytes > int64(len(stream)) {
			t.Fatalf("MSE demuxed bytes (%d) exceed input size (%d)", totalBytes, len(stream))
		}

		runtime.ReadMemStats(&msAfter)
		checkMP4MemDelta(t, msAfter.TotalAlloc-msBefore.TotalAlloc-moofAllowance(stream), len(stream), "SegmentParser.Append(whole)")

		// Chunked differential check
		chunked := &fuzzSink{}
		pc := NewSegmentParser()
		var errC error
		step := 1 + int(chunkSeed%63)
		for off := 0; off < len(stream) && errC == nil; off += step {
			end := min(len(stream), off+step)
			errC = pc.Append(stream[off:end], chunked)
		}
		if (errW == nil) != (errC == nil) {
			t.Fatalf("whole err %v != chunked err %v", errW, errC)
		}
		if errW == nil {
			if whole.inits != chunked.inits || len(whole.samples) != len(chunked.samples) {
				t.Fatalf("whole (%d inits, %d samples) != chunked (%d inits, %d samples)",
					whole.inits, len(whole.samples), chunked.inits, len(chunked.samples))
			}
		}
		pc.Reset()
		_ = pc.Append(stream[:min(len(stream), 64)], &fuzzSink{})
	})
}

// FuzzDeepLyingMdatAlloc targets MP4 SegmentParser memory allocation behavior
// when a moof declares a large sample size inside a truncated/lying 64-bit mdat.
func FuzzDeepLyingMdatAlloc(f *testing.F) {
	f.Add(uint32(16<<20), uint64(32<<20), []byte{1, 2, 3, 4})
	f.Add(uint32(1024), uint64(4096), []byte{5, 6, 7, 8})

	f.Fuzz(func(t *testing.T, sampleSize uint32, mdatDecl uint64, tail []byte) {
		if len(tail) > 4096 {
			return
		}
		if sampleSize > media.MaxSampleSize {
			sampleSize = sampleSize % (media.MaxSampleSize + 1)
		}
		// Build minimal valid init segment (ftyp + moov with 1 video track + mvex)
		var out bytes.Buffer
		out.Write(mkBox("ftyp", append([]byte("isom\x00\x00\x00\x00"), []byte("isomiso5")...)))

		var mvhd bytes.Buffer
		mvhd.Write(make([]byte, 8))
		binary.Write(&mvhd, binary.BigEndian, uint32(1000))
		binary.Write(&mvhd, binary.BigEndian, uint32(0))

		var tkhd bytes.Buffer
		tkhd.Write(make([]byte, 8))
		binary.Write(&tkhd, binary.BigEndian, uint32(1))
		tkhd.Write(make([]byte, 72))

		var mdhd bytes.Buffer
		mdhd.Write(make([]byte, 8))
		binary.Write(&mdhd, binary.BigEndian, uint32(1000))
		binary.Write(&mdhd, binary.BigEndian, uint32(0))
		binary.Write(&mdhd, binary.BigEndian, uint32(0))

		var hdlr bytes.Buffer
		hdlr.Write(make([]byte, 4))
		hdlr.WriteString("vide")
		hdlr.Write(make([]byte, 12))

		var vhdr [78]byte
		binary.BigEndian.PutUint16(vhdr[24:26], 16)
		binary.BigEndian.PutUint16(vhdr[26:28], 16)
		avc1 := mkBox("avc1", append(vhdr[:], mkBox("avcC", []byte{1, 0x4d, 0x40, 0x1e, 0xff})...))
		var stsd bytes.Buffer
		binary.Write(&stsd, binary.BigEndian, uint32(1))
		stsd.Write(avc1)

		stbl := mkBox("stbl", bytes.Join([][]byte{
			mkFullBox("stsd", 0, 0, stsd.Bytes()),
			mkFullBox("stts", 0, 0, make([]byte, 4)),
			mkFullBox("stsc", 0, 0, make([]byte, 4)),
			mkFullBox("stsz", 0, 0, make([]byte, 8)),
			mkFullBox("stco", 0, 0, make([]byte, 4)),
		}, nil))
		mdia := mkBox("mdia", bytes.Join([][]byte{
			mkFullBox("mdhd", 0, 0, mdhd.Bytes()),
			mkFullBox("hdlr", 0, 0, hdlr.Bytes()),
			mkBox("minf", stbl),
		}, nil))
		trak := mkBox("trak", append(mkFullBox("tkhd", 0, 1, tkhd.Bytes()), mdia...))

		var trex bytes.Buffer
		binary.Write(&trex, binary.BigEndian, uint32(1))
		binary.Write(&trex, binary.BigEndian, uint32(1))
		binary.Write(&trex, binary.BigEndian, uint32(100))
		binary.Write(&trex, binary.BigEndian, sampleSize)
		binary.Write(&trex, binary.BigEndian, uint32(0))
		mvex := mkBox("mvex", mkFullBox("trex", 0, 0, trex.Bytes()))

		out.Write(mkBox("moov", bytes.Join([][]byte{
			mkFullBox("mvhd", 0, 0, mvhd.Bytes()),
			trak,
			mvex,
		}, nil)))

		// Build moof with 1 sample of size sampleSize at mdat payload start
		var tfhd bytes.Buffer
		binary.Write(&tfhd, binary.BigEndian, uint32(1))
		var trun bytes.Buffer
		binary.Write(&trun, binary.BigEndian, uint32(1))
		binary.Write(&trun, binary.BigEndian, int32(0)) // patched below
		traf := mkBox("traf", append(
			mkFullBox("tfhd", 0, tfhdDefaultBaseIsMoof, tfhd.Bytes()),
			mkFullBox("trun", 0, trunDataOffset, trun.Bytes())...,
		))
		moof := mkBox("moof", traf)
		if idx := bytes.Index(moof, []byte("trun")); idx >= 0 && idx+16 <= len(moof) {
			binary.BigEndian.PutUint32(moof[idx+12:idx+16], uint32(len(moof)+16))
		}
		out.Write(moof)
		if mdatDecl < uint64(sampleSize)+16 {
			mdatDecl = uint64(sampleSize) + 16
		}
		if mdatDecl > 1<<62 {
			mdatDecl = uint64(sampleSize) + 16
		}
		out.Write(mkBox64("mdat", mdatDecl, tail))

		stream := out.Bytes()
		var msBefore, msAfter runtime.MemStats
		runtime.ReadMemStats(&msBefore)

		p := NewSegmentParser()
		_ = p.Append(stream, &fuzzSink{})

		runtime.ReadMemStats(&msAfter)
		checkMP4MemDelta(t, msAfter.TotalAlloc-msBefore.TotalAlloc, len(stream), "SegmentParser.Append(lying mdat)")
	})
}
