package mp3_test

import (
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio/mp3"
	mp3c "browser/media/container/mp3"
)

// buildMPEGHeader synthesizes a valid 4-byte MPEG-1/2/2.5 Layer I/II/III
// frame header from 3 control bytes so fuzz inputs reliably pass ParseHeader
// and reach Layer I, II, III sideinfo, Huffman, stereo, IMDCT, and QMF paths.
func buildMPEGHeader(c0, c1, c2 byte) [4]byte {
	// Version bits (b1 bits 4..3): 00=MPEG2.5, 10=MPEG2, 11=MPEG1.
	verBits := [3]byte{0x00, 0x10, 0x18}[c0%3]
	// Layer bits (b1 bits 2..1): 01=L3, 10=L2, 11=L1.
	layerBits := [3]byte{0x02, 0x04, 0x06}[(c0>>2)%3]
	// Protection bit (b1 bit 0): 0=CRC, 1=no CRC.
	protBit := (c0 >> 4) & 1
	b1 := 0xE0 | verBits | layerBits | protBit
	if verBits == 0x00 {
		// MPEG-2.5 sync requires 0xFFE2/0xFFE3 (layer III only in hdrValid: b1&0xFE == 0xE2).
		b1 = 0xE2 | protBit
	}
	// Bitrate index 0..14 (0 = free format), sample rate index 0..2, padding 0..1.
	brIdx := c1 % 15
	srIdx := (c1 >> 4) % 3
	pad := (c1 >> 7) & 1
	b2 := (brIdx << 4) | (srIdx << 2) | (pad << 1)
	// Mode (stereo/joint/dual/mono), modeExt (MS/IS flags), rest.
	b3 := c2
	return [4]byte{0xFF, b1, b2, b3}
}

// FuzzMP3Deep builds multi-frame MPEG-1/2/2.5 Layer I/II/III streams
// (including free format, CRC, MS/IS joint stereo, mono<->stereo switching,
// reservoir carry-over, truncated frames, CodecDelay, and huge DiscardPadding),
// checking panic-freedom, finite output, channel/length invariants, and resource limits.
func FuzzMP3Deep(f *testing.F) {
	for _, name := range []string{"sine_44k_st.mp3", "sine_22k_mono.mp3", "sine_8k_mono.mp3", "sine_44k_st.mp2"} {
		data := testdata(f, name)
		dmx, err := mp3c.Open(memSource(data))
		if err != nil {
			f.Fatal(err)
		}
		var frames []byte
		for i := 0; i < 6; i++ {
			s, err := dmx.ReadSample()
			if err != nil {
				break
			}
			frames = append(frames, s.Data...)
		}
		f.Add(uint8(0), int64(0), int64(0), frames)
		f.Add(uint8(2), int64(time.Millisecond), int64(time.Hour), frames)
	}
	// Synthetic Layer I, II, III and free-format seeds.
	f.Add(uint8(0x80), int64(0), int64(0), []byte{0, 0x24, 0x60, 0x00, 0x10, 0x20, 0x30, 0x40, 0x50, 0x60, 0x70, 0x80})
	f.Add(uint8(0x81), int64(0), int64(time.Millisecond), []byte{0x04, 0x19, 0x40, 0xff, 0x55, 0xaa, 0x11, 0x22, 0x33})
	f.Add(uint8(0x82), int64(time.Millisecond), int64(0), []byte{0x08, 0x00, 0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08})

	f.Fuzz(func(t *testing.T, mode uint8, delayNS, discardNS int64, raw []byte) {
		if len(raw) > 32768 {
			raw = raw[:32768]
		}
		t0 := time.Now()

		dec := mp3.NewDecoder()
		outChCfg := int(mode & 3) // 0=auto, 1=mono, 2=stereo, 3=invalid->auto
		_ = dec.Configure(nil, 44100, outChCfg)
		dec.SetCodecDelay(time.Duration(delayNS))

		checkBuf := func(b *media.Sample, out []float32, ch int) {
			if ch < 1 || ch > 2 {
				t.Fatalf("bad channel count %d", ch)
			}
			if len(out)%ch != 0 || len(out)/ch > mp3.MaxFrameSamples {
				t.Fatalf("bad output length %d for %d ch", len(out), ch)
			}
			for i, v := range out {
				if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
					t.Fatalf("non-finite sample %v at %d", v, i)
				}
			}
		}

		// Mode bit 7: synthesize structured frames from fuzz bytes.
		if mode&0x80 != 0 {
			pos := 0
			for fr := 0; pos+4 <= len(raw) && fr < 24; fr++ {
				hdr := buildMPEGHeader(raw[pos], raw[pos+1], raw[pos+2])
				pos += 3
				h, ok := mp3.ParseHeader(hdr[:])
				if !ok {
					continue
				}
				payloadLen := h.FrameSize - mp3.HeaderSize
				if h.FrameSize == 0 {
					// Free format: take 16..512 bytes.
					payloadLen = 16 + int(raw[pos])%256
					pos++
				}
				if payloadLen < 0 {
					payloadLen = 0
				}
				if payloadLen > 4096 {
					payloadLen = 4096
				}
				frame := make([]byte, mp3.HeaderSize+payloadLen)
				copy(frame[:4], hdr[:])
				avail := min(payloadLen, len(raw)-pos)
				copy(frame[4:], raw[pos:pos+avail])
				pos += avail
				if fr%5 == 4 && len(frame) > 8 {
					// Truncate every 5th frame to test padding/truncation handling.
					frame = frame[:len(frame)/2]
				}
				dp := time.Duration(0)
				if fr == 0 {
					dp = time.Duration(discardNS)
				}
				smp := media.Sample{PTS: time.Duration(fr) * 26 * time.Millisecond, Data: frame, DiscardPadding: dp}
				out, err := dec.Decode(smp)
				if err != nil && strings.Contains(err.Error(), "internal error") {
					t.Fatalf("Decode hit Guard (hdr=%x discard=%d): %v", hdr, dp, err)
				}
				if err == nil && out != nil {
					checkBuf(&smp, out.Data, out.Channels)
				}
				if fr%7 == 6 {
					dec.Flush()
				}
			}
		} else {
			// Scan raw bytes for valid MPEG frames (plus full raw slice).
			smp0 := media.Sample{Data: raw, DiscardPadding: time.Duration(discardNS)}
			out0, err0 := dec.Decode(smp0)
			if err0 != nil && strings.Contains(err0.Error(), "internal error") {
				t.Fatalf("Decode(raw) hit Guard: %v", err0)
			}
			if err0 == nil && out0 != nil {
				checkBuf(&smp0, out0.Data, out0.Channels)
			}
			dec.Flush()
			for p, cnt := 0, 0; p+4 <= len(raw) && cnt < 32; {
				h, ok := mp3.ParseHeader(raw[p:])
				if !ok {
					p++
					continue
				}
				n := h.FrameSize
				if n == 0 {
					n = min(len(raw)-p, 512)
				}
				if n < 4 {
					p++
					continue
				}
				chunk := raw[p:min(len(raw), p+n)]
				// Also verify DecodeFrame directly.
				pcm, _, ferr := dec.DecodeFrame(chunk)
				if ferr != nil && strings.Contains(ferr.Error(), "internal error") {
					t.Fatalf("DecodeFrame hit Guard: %v", ferr)
				}
				if ferr == nil {
					checkBuf(nil, pcm, h.Channels)
				}
				smp := media.Sample{Data: chunk, DiscardPadding: time.Duration(discardNS)}
				out, err := dec.Decode(smp)
				if err != nil && strings.Contains(err.Error(), "internal error") {
					t.Fatalf("Decode hit Guard (discard=%d): %v", discardNS, err)
				}
				if err == nil && out != nil {
					checkBuf(&smp, out.Data, out.Channels)
				}
				p += n
				cnt++
			}
		}
		dec.Close()

		if d := time.Since(t0); d > 2*time.Second {
			t.Fatalf("MP3 decode took %v on %d bytes", d, len(raw))
		}
		if time.Since(t0) > 20*time.Millisecond {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			if ms.Alloc > 128<<20 {
				t.Fatalf("excessive heap alloc: %d MB on %d bytes", ms.Alloc>>20, len(raw))
			}
		}
	})
}
