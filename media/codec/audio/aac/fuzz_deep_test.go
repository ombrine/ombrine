package aac

import (
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"browser/media"
)

// buildStructuredADTS wraps a raw_data_block payload in a valid ADTS header
// (with exact FrameLength, selectable MPEG-2/4, CRC, rateIndex, chCfg, RawBlocks).
func buildStructuredADTS(ctrl byte, payload []byte) []byte {
	mpeg2 := (ctrl & 1) != 0
	noCRC := (ctrl & 2) != 0
	rateIdx := int(ctrl>>2) % len(sampleRates)
	chCfg := int(ctrl>>6) & 7 // 0..7
	rawBlocks := 1
	if ctrl&0x20 != 0 && len(payload) >= 4 {
		rawBlocks = 2
	}
	hdrLen := 7
	if !noCRC {
		hdrLen = 9
		if rawBlocks > 1 {
			hdrLen += 2 * (rawBlocks - 1)
		}
	}
	if len(payload) == 0 {
		payload = []byte{0xE0} // END element
	}
	frameLen := hdrLen + len(payload)
	if frameLen > 0x1fff {
		payload = payload[:0x1fff-hdrLen]
		frameLen = hdrLen + len(payload)
	}
	out := make([]byte, frameLen)
	out[0] = 0xFF
	out[1] = 0xF0
	if mpeg2 {
		out[1] |= 0x08
	}
	if noCRC {
		out[1] |= 0x01
	}
	// profile = LC (1)
	out[2] = (1 << 6) | byte(rateIdx<<2) | byte((chCfg>>2)&1)
	out[3] = byte((chCfg&3)<<6) | byte((frameLen>>11)&3)
	out[4] = byte(frameLen >> 3)
	out[5] = byte((frameLen&7)<<5) | 0x1F
	out[6] = 0xFC | byte(rawBlocks-1)
	copy(out[hdrLen:], payload)
	return out
}

// buildStructuredASC builds a valid AudioSpecificConfig covering LC, explicit
// SBR (AOT 5), explicit PS (AOT 29), downsampled SBR, 960/1024 frames, custom
// 24-bit rates, and backward-compatible 0x2b7/0x548 extensions.
func buildStructuredASC(c0, c1, c2 byte) []byte {
	var w bitWriter
	mode := c0 % 6
	srIdx := int(c1) % 13
	chCfg := 1 + int(c1>>4)%7 // 1..7
	fl960 := (c2 & 1) != 0

	switch mode {
	case 0: // Plain LC
		w.put(AOTLC, 5)
		w.put(uint32(srIdx), 4)
		w.put(uint32(chCfg), 4)
		if fl960 {
			w.put(1, 1)
		} else {
			w.put(0, 1)
		}
		w.put(0, 2)
	case 1: // Explicit AOT 5 (SBR) dual-rate
		if srIdx < 3 {
			srIdx = 6 // 24000 -> 48000
		}
		extRate := sampleRates[srIdx] * 2
		if extRate > 96000 {
			srIdx = 6
			extRate = 48000
		}
		w.put(AOTSBR, 5)
		w.put(uint32(srIdx), 4)
		w.put(uint32(chCfg), 4)
		w.put(15, 4)
		w.put(uint32(extRate), 24)
		w.put(AOTLC, 5)
		w.put(0, 3)
	case 2: // Explicit AOT 29 (PS, mono -> stereo)
		if srIdx < 3 {
			srIdx = 7 // 22050 -> 44100
		}
		extRate := sampleRates[srIdx] * 2
		if extRate > 96000 {
			srIdx = 7
			extRate = 44100
		}
		w.put(AOTPS, 5)
		w.put(uint32(srIdx), 4)
		w.put(1, 4) // mono core
		w.put(15, 4)
		w.put(uint32(extRate), 24)
		w.put(AOTLC, 5)
		w.put(0, 3)
	case 3: // Explicit AOT 5 downsampled (single-rate) SBR
		if srIdx < 3 {
			srIdx = 6
		}
		w.put(AOTSBR, 5)
		w.put(uint32(srIdx), 4)
		w.put(uint32(chCfg), 4)
		w.put(uint32(srIdx), 4)
		w.put(AOTLC, 5)
		w.put(0, 3)
	case 4: // Backward-compatible 0x2b7 SBR + 0x548 PS
		if srIdx < 3 {
			srIdx = 7
		}
		extRate := sampleRates[srIdx] * 2
		if extRate > 96000 {
			srIdx = 7
			extRate = 44100
		}
		w.put(AOTLC, 5)
		w.put(uint32(srIdx), 4)
		w.put(1, 4)
		w.put(0, 3)
		w.put(0x2b7, 11)
		w.put(AOTSBR, 5)
		w.put(1, 1) // sbrPresent
		w.put(15, 4)
		w.put(uint32(extRate), 24)
		w.put(0x548, 11)
		w.put(1, 1) // psPresent
	case 5: // Custom 24-bit sample rate (e.g. 1000..48000 Hz)
		customRate := 1000 + uint32(c2)*180
		w.put(AOTLC, 5)
		w.put(15, 4)
		w.put(customRate, 24)
		w.put(uint32(chCfg), 4)
		w.put(0, 3)
	}
	return w.b
}

// buildAACSBRPSFrame constructs a valid minimal AAC-LC core frame (SCE or CPE
// with max_sfb=0) followed by an idFIL element carrying extSBR/extSBRCRC +
// fuzzed SBR/PS payload + idEND, so the fuzzer directly exercises the
// extension payload handling (and the SBR/PS tool, when one is plugged in).
func buildAACSBRPSFrame(stereo bool, withCRC bool, sbrBytes []byte) []byte {
	var w bitWriter
	if !stereo {
		// idSCE (0), tag=0, globalGain=100, icsInfo(reserved=0, seq=0, shape=0, maxSfb=0, pred=0),
		// pulse=0, tns=0, gainCtrl=0.
		w.put(idSCE, 3)
		w.put(0, 4)
		w.put(100, 8)
		w.put(0, 1) // reserved
		w.put(0, 2) // onlyLong
		w.put(0, 1) // shape
		w.put(0, 6) // maxSfb=0
		w.put(0, 1) // pred=0
		w.put(0, 3) // pulse=0, tns=0, gainCtrl=0
	} else {
		// idCPE (1), tag=0, commonWindow=1, icsInfo(maxSfb=0), msPresent=0,
		// 2x ICS(globalGain=100, pulse=0, tns=0, gainCtrl=0).
		w.put(idCPE, 3)
		w.put(0, 4)
		w.put(1, 1) // common
		w.put(0, 1) // reserved
		w.put(0, 2) // onlyLong
		w.put(0, 1) // shape
		w.put(0, 6) // maxSfb=0
		w.put(0, 1) // pred=0
		w.put(0, 2) // msPresent=0
		for c := 0; c < 2; c++ {
			w.put(100, 8)
			w.put(0, 3)
		}
	}
	// idFIL (6) with extSBR (13) or extSBRCRC (14) + sbrBytes
	if len(sbrBytes) > 250 {
		sbrBytes = sbrBytes[:250]
	}
	cnt := 1 + len(sbrBytes)
	w.put(idFIL, 3)
	if cnt < 15 {
		w.put(uint32(cnt), 4)
	} else {
		w.put(15, 4)
		w.put(uint32(cnt-15+1), 8)
	}
	extType := uint32(extSBR)
	if withCRC {
		extType = extSBRCRC
	}
	w.put(extType, 4)
	w.put(1, 1) // bs_header_flag = 1
	// Pack sbrBytes (shifting by 3 remaining bits in first byte)
	if len(sbrBytes) > 0 {
		w.put(uint32(sbrBytes[0]&7), 3)
		for _, b := range sbrBytes[1:] {
			w.put(uint32(b), 8)
		}
	} else {
		w.put(0, 3)
	}
	w.put(idEND, 3)
	return w.b
}

// FuzzAACDeep performs structure-aware ASC + ADTS + raw_data_block fuzzing
// with noGuard=true, exercising arbitrary AudioSpecificConfigs paired with
// multi-frame streams, structured ADTS frames (including multi-block & CRC),
// SBR/PS/PCE/CCE/DSE elements, extreme CodecDelay & DiscardPadding values,
// finite output checks, and allocation/time bounds.
func FuzzAACDeep(f *testing.F) {
	for _, name := range []string{"sine_44k_st.aac", "sine_48k_51.aac", "sine_8k_mono.aac", "sine_48k_3ch_pce.aac"} {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			f.Fatal(err)
		}
		fr := splitADTS(b)
		if len(fr) == 0 {
			continue
		}
		var h ADTSHeader
		_ = h.Parse(fr[0])
		raw := fr[0][h.HeaderLength:]
		f.Add(uint8(0), h.AudioSpecificConfig(), raw, int64(0), int64(0))
		f.Add(uint8(1), []byte(nil), fr[0], int64(time.Millisecond), int64(time.Hour))
		f.Add(uint8(2), []byte{0x2b, 0x92, 0x08, 0x00}, raw, int64(0), int64(0))
	}
	f.Add(uint8(3), []byte{0xeb, 0x8a, 0x08, 0x00}, []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0xe0}, int64(0), int64(0))
	// Structured SBR/PS seeds (mode bit 3 = wrap payload in valid SCE/CPE + FIL(extSBR))
	f.Add(uint8(0x0a), []byte{2, 7, 0}, []byte{0x05, 0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xf0, 0x11, 0x22, 0x33}, int64(0), int64(0))
	f.Add(uint8(0x4a), []byte{2, 7, 0}, []byte{0x05, 0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xf0, 0x11, 0x22, 0x33}, int64(0), int64(0))
	f.Add(uint8(0x1a), []byte{1, 6, 0}, []byte{0x03, 0x24, 0x48, 0x6c, 0x90, 0xb4, 0xd8, 0xfc, 0x00, 0xff, 0xaa, 0x55}, int64(0), int64(0))

	f.Fuzz(func(t *testing.T, mode uint8, asc, data []byte, delayNS, discardNS int64) {
		if len(asc) > 256 {
			asc = asc[:256]
		}
		if len(data) > 32768 {
			data = data[:32768]
		}

		t0 := time.Now()

		d := NewDecoder()
		d.noGuard = true
		// Mode bits 6-7 pick the SBR tool: the real one (clear), the
		// stand-in that exercises the plumbing (0x40) or none (0xc0:
		// HE-AAC decodes its core only).
		switch mode & 0xc0 {
		case 0x40:
			d.newSBR = func(p sbrParams) sbrTool { return &fakeSBR{p: p} }
		case 0xc0:
			d.newSBR = nil
		}

		switch mode & 3 {
		case 0: // Raw fuzzed ASC
			if d.Configure(asc, 44100, 2) != nil {
				if len(asc) >= 3 {
					cfg := buildStructuredASC(asc[0], asc[1], asc[2])
					if err := d.Configure(cfg, 0, 0); err != nil {
						return
					}
				} else {
					return
				}
			}
		case 1: // ADTS mode (nil ASC)
			if err := d.Configure(nil, 0, 0); err != nil {
				t.Fatal(err)
			}
		case 2: // Structured ASC (SBR/PS/custom rates/960)
			var c0, c1, c2 byte
			if len(asc) >= 3 {
				c0, c1, c2 = asc[0], asc[1], asc[2]
			}
			cfg := buildStructuredASC(c0, c1, c2)
			if err := d.Configure(cfg, 0, 0); err != nil {
				return
			}
		case 3: // Structured ADTS wrapper around fuzzed payload
			if err := d.Configure(nil, 0, 0); err != nil {
				t.Fatal(err)
			}
			var ctrl byte
			if len(asc) > 0 {
				ctrl = asc[0]
			}
			data = buildStructuredADTS(ctrl, data)
		}

		d.SetCodecDelay(time.Duration(delayNS))

		// Decode data as single sample, then also split into multiple frames if long.
		if mode&8 != 0 {
			stereo := (mode & 0x10) != 0
			withCRC := (mode & 0x20) != 0
			data = buildAACSBRPSFrame(stereo, withCRC, data)
		}
		samples := [][]byte{data}
		if len(data) > 16 && mode&4 != 0 {
			samples = append(samples, fuzzFrames(data)...)
		}
		for pass := 0; pass < 2; pass++ {
			for i, fr := range samples {
				dp := time.Duration(0)
				if i == len(samples)-1 {
					dp = time.Duration(discardNS)
				}
				buf, err := d.Decode(media.Sample{
					PTS:            time.Duration(i) * 21 * time.Millisecond,
					Data:           fr,
					DiscardPadding: dp,
				})
				if err != nil || buf == nil {
					continue
				}
				if buf.Channels < 1 || buf.Channels > 8 || buf.SampleRate <= 0 ||
					len(buf.Data)%buf.Channels != 0 || len(buf.Data) > 4*8*2*1024 {
					t.Fatalf("bad buffer: %d ch %d Hz %d samples", buf.Channels, buf.SampleRate, len(buf.Data))
				}
				for j, v := range buf.Data {
					if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
						t.Fatalf("non-finite output %v at %d", v, j)
					}
				}
			}
			d.Flush()
		}
		d.Close()

		if elapsed := time.Since(t0); elapsed > 2*time.Second {
			t.Fatalf("AAC decode took %v", elapsed)
		}
		if time.Since(t0) > 20*time.Millisecond {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			if ms.Alloc > 128<<20 {
				t.Fatalf("excessive heap alloc: %d MB", ms.Alloc>>20)
			}
		}
	})
}
