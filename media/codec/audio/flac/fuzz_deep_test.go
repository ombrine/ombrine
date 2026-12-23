package flac_test

import (
	"encoding/binary"
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio/flac"
)

// flacBitWriter builds MSB-first bitstreams for structure-aware FLAC frames.
type flacBitWriter struct {
	b   []byte
	cur byte
	nb  uint
}

func (w *flacBitWriter) write(v uint64, bits uint) {
	for i := int(bits) - 1; i >= 0; i-- {
		w.cur = w.cur<<1 | byte((v>>uint(i))&1)
		w.nb++
		if w.nb == 8 {
			w.b = append(w.b, w.cur)
			w.cur, w.nb = 0, 0
		}
	}
}

func (w *flacBitWriter) align() {
	if w.nb > 0 {
		w.b = append(w.b, w.cur<<(8-w.nb))
		w.cur, w.nb = 0, 0
	}
}

// buildFLACFrame constructs a structurally valid FLAC frame (with valid sync,
// header CRC-8, structured subframes, and trailing CRC-16) driven by fuzz bytes.
func buildFLACFrame(ctrl []byte, payload []byte) []byte {
	if len(ctrl) < 4 {
		return nil
	}
	var w flacBitWriter
	// Sync 0xFFF8 (fixed) or 0xFFF9 (variable).
	w.write(0x3FFE, 14)
	w.write(0, 1)
	varBS := uint64(ctrl[0] & 1)
	w.write(varBS, 1)

	bsCode := uint64(1 + (ctrl[0]>>1)%15) // 1..15
	srCode := uint64(ctrl[1] % 15)        // 0..14
	chCode := uint64(ctrl[2] % 11)        // 0..10 (1..8 indep, L/S, S/R, M/S)
	ssCodes := [7]uint64{0, 1, 2, 4, 5, 6, 7}
	ssCode := ssCodes[int(ctrl[3])%len(ssCodes)]

	w.write(bsCode, 4)
	w.write(srCode, 4)
	w.write(chCode, 4)
	w.write(ssCode, 3)
	w.write(0, 1) // reserved

	// UTF-8 coded frame/sample number (1 byte 0..127).
	num := uint64(ctrl[3] >> 1 & 0x7f)
	w.write(num, 8)

	// Extra blocksize bytes.
	if bsCode == 6 {
		b := uint64(15)
		if len(ctrl) > 4 {
			b = uint64(ctrl[4])
		}
		w.write(b, 8)
	} else if bsCode == 7 {
		b := uint64(255)
		if len(ctrl) > 5 {
			b = uint64(binary.BigEndian.Uint16(ctrl[4:6]))
		}
		w.write(b, 16)
	}

	// Extra sample rate bytes.
	switch srCode {
	case 12:
		sr := uint64(44)
		if len(ctrl) > 6 && ctrl[6] > 0 {
			sr = uint64(ctrl[6])
		}
		w.write(sr, 8)
	case 13, 14:
		sr := uint64(44100)
		if len(ctrl) > 7 {
			sr = uint64(binary.BigEndian.Uint16(ctrl[6:8]))
			if sr == 0 {
				sr = 4410
			}
		}
		w.write(sr, 16)
	}

	w.align()
	// Append valid header CRC-8!
	w.b = append(w.b, flac.CRC8(w.b))

	// Append fuzzed subframe payload.
	w.b = append(w.b, payload...)

	// Append valid frame CRC-16!
	crc16 := flac.CRC16(w.b)
	w.b = append(w.b, byte(crc16>>8), byte(crc16))
	return w.b
}

// FuzzFLACDeep uses structure-aware STREAMINFO + CRC-valid FLAC frames to
// bypass CRC-8/CRC-16 rejection, checks DecodeFrame vs Decode differential
// consistency, StreamInfo round-trip, extreme CodecDelay/DiscardPadding,
// finite output, and resource bounds.
func FuzzFLACDeep(f *testing.F) {
	for _, name := range []string{"flac16_ms.flac", "flac24_6ch.flac"} {
		tr, smp := frames(f, readTestdata(f, name))
		for i, s := range smp {
			if i >= 4 {
				break
			}
			f.Add(uint8(0), tr.Config, s.Data, int64(0), int64(time.Hour))
		}
	}
	// Structured valid frames exercising CONSTANT, FIXED, LPC subframes.
	f.Add(uint8(1), flac.StreamInfo{MinBlockSize: 16, MaxBlockSize: 4096, SampleRate: 44100, Channels: 2, BitsPerSample: 16}.Bytes(),
		[]byte{0x02, 0x09, 0x0a, 0x04, 0x0f, 0x00, 0x00, 0x00, 0x00, 0x12, 0x34, 0x00, 0x56, 0x78}, int64(0), int64(time.Millisecond))
	f.Add(uint8(1), flac.StreamInfo{MinBlockSize: 16, MaxBlockSize: 65535, SampleRate: 48000, Channels: 6, BitsPerSample: 24}.Bytes(),
		[]byte{0x0e, 0x0a, 0x05, 0x05, 0x00, 0x40, 0x00, 0x00, 0x40, 0x01, 0x02, 0x03, 0x04, 0x05}, int64(time.Millisecond), int64(0))

	f.Fuzz(func(t *testing.T, mode uint8, cfg, raw []byte, delayNS, discardNS int64) {
		if len(raw) > 32768 {
			raw = raw[:32768]
		}
		// Test StreamInfo Bytes() round-trip when cfg parses cleanly.
		if si, err := flac.ParseConfig(cfg); err == nil {
			b := si.Bytes()
			si2, err2 := flac.ParseStreamInfo(b)
			if err2 != nil {
				t.Fatalf("ParseStreamInfo(si.Bytes()) failed: %v (si=%+v)", err2, si)
			}
			if si2 != si {
				t.Fatalf("StreamInfo round-trip mismatch: got %+v, want %+v", si2, si)
			}
		}

		// Wrap cfg in alternative container forms: raw, fLaC+meta, dfLa.
		dec := flac.NewDecoder()
		switch mode & 3 {
		case 0:
			if dec.Configure(cfg, 44100, 2) != nil {
				_ = dec.Configure(nil, 44100, 2)
			}
		case 1:
			if len(cfg) == flac.StreamInfoSize {
				wrapped := append([]byte{'f', 'L', 'a', 'C', 0x80, 0, 0, flac.StreamInfoSize}, cfg...)
				if dec.Configure(wrapped, 0, 0) != nil {
					_ = dec.Configure(nil, 48000, 2)
				}
			} else {
				_ = dec.Configure(nil, 48000, 2)
			}
		case 2:
			if len(cfg) == flac.StreamInfoSize {
				wrapped := append([]byte{0, 0, 0, 0, 0x80, 0, 0, flac.StreamInfoSize}, cfg...)
				if dec.Configure(wrapped, 0, 0) != nil {
					_ = dec.Configure(nil, 48000, 2)
				}
			} else {
				_ = dec.Configure(nil, 48000, 2)
			}
		default:
			_ = dec.Configure(nil, 44100, 2)
		}

		// Build either raw frame or structure-aware CRC-valid frame.
		frame := raw
		if mode&4 != 0 && len(raw) >= 8 {
			if built := buildFLACFrame(raw[:8], raw[8:]); len(built) > 0 {
				frame = built
			}
		}

		t0 := time.Now()

		// 1. Untrimmed DecodeFrame vs Decode differential check.
		fr, ferr := dec.DecodeFrame(frame)
		if ferr != nil && strings.Contains(ferr.Error(), "internal error") {
			t.Fatalf("DecodeFrame hit Guard: %v", ferr)
		}
		buf, berr := dec.Decode(media.Sample{Data: frame})
		if berr != nil && strings.Contains(berr.Error(), "internal error") {
			t.Fatalf("Decode hit Guard: %v", berr)
		}
		if ferr == nil && len(frame) > 0 {
			if berr != nil || buf == nil {
				t.Fatalf("DecodeFrame succeeded (%d samples, %d ch) but Decode failed: %v", fr.Header.BlockSize, fr.Header.Channels, berr)
			}
			if buf.Channels != fr.Header.Channels || buf.SampleRate != fr.SampleRate || buf.Frames() != fr.Header.BlockSize {
				t.Fatalf("Decode mismatch vs DecodeFrame: buf=(%d ch %d Hz %d fr) vs frame=(%d ch %d Hz %d fr)",
					buf.Channels, buf.SampleRate, buf.Frames(), fr.Header.Channels, fr.SampleRate, fr.Header.BlockSize)
			}
			for i, v := range buf.Data {
				if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
					t.Fatalf("non-finite output %v at %d", v, i)
				}
			}
		}

		// 2. Test SetCodecDelay and DiscardPadding (including huge values).
		dec.SetCodecDelay(time.Duration(delayNS))
		dec.Flush()
		b2, err2 := dec.Decode(media.Sample{
			PTS:            time.Second,
			Data:           frame,
			DiscardPadding: time.Duration(discardNS),
		})
		if err2 != nil && strings.Contains(err2.Error(), "internal error") {
			t.Fatalf("Decode with delay=%d discard=%d hit Guard: %v", delayNS, discardNS, err2)
		}
		if err2 == nil && b2 != nil {
			if b2.Channels < 1 || b2.Channels > 8 || len(b2.Data)%b2.Channels != 0 {
				t.Fatalf("bad trimmed buffer: %+v", b2)
			}
			for i, v := range b2.Data {
				if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
					t.Fatalf("non-finite trimmed sample %v at %d", v, i)
				}
			}
		}
		dec.Close()

		if d := time.Since(t0); d > 2*time.Second {
			t.Fatalf("FLAC decode took %v on %d bytes", d, len(frame))
		}
		if time.Since(t0) > 20*time.Millisecond {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			if ms.Alloc > 128<<20 {
				t.Fatalf("excessive heap alloc: %d MB on %d bytes", ms.Alloc>>20, len(frame))
			}
		}
	})
}
