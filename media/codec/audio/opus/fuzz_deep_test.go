package opus

import (
	"encoding/binary"
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

// buildStructuredOpusHead constructs a valid-looking OpusHead from fuzz bytes
// across mapping families 0, 1, 2, 255, channels 1..8, arbitrary preSkip &
// outputGain (including -32768..32767), and valid stream/coupled/mapping tables.
func buildStructuredOpusHead(ctrl []byte) []byte {
	if len(ctrl) < 8 {
		return head(2, 0, 0, 0)
	}
	ch := 1 + int(ctrl[0])%8
	fam := [4]byte{0, 1, 2, 255}[ctrl[1]&3]
	if fam == 0 && ch > 2 {
		ch = 1 + ch%2
	}
	preSkip := binary.LittleEndian.Uint16(ctrl[2:4])
	gain := binary.LittleEndian.Uint16(ctrl[4:6])
	ver := ctrl[6] & 0x0f // major version 0

	b := make([]byte, 0, 21+ch)
	b = append(b, "OpusHead"...)
	b = append(b, ver, byte(ch))
	b = binary.LittleEndian.AppendUint16(b, preSkip)
	b = binary.LittleEndian.AppendUint32(b, 48000)
	b = binary.LittleEndian.AppendUint16(b, gain)
	b = append(b, fam)
	if fam == 0 {
		return b
	}
	streams := 1 + int(ctrl[7])%min(8, ch+2)
	coupled := int(ctrl[7]>>4) % (streams + 1)
	if streams+coupled > 255 {
		coupled = 0
	}
	b = append(b, byte(streams), byte(coupled))
	totalCoded := streams + coupled
	for i := 0; i < ch; i++ {
		var m byte
		if 8+i < len(ctrl) {
			v := ctrl[8+i]
			if v&0x80 != 0 {
				m = 255 // silence channel
			} else {
				m = byte(int(v) % totalCoded)
			}
		} else {
			m = byte(i % totalCoded)
		}
		b = append(b, m)
	}
	return b
}

// buildOpusPacket builds a structurally valid single-stream Opus packet
// (code 0/1/2/3, optional padding, arbitrary TOC mode/bandwidth/channels)
// or multistream self-delimited packet.
func buildOpusPacket(toc byte, code byte, payload []byte, selfDelimited bool) []byte {
	toc = (toc &^ 3) | (code & 3)
	out := []byte{toc}
	switch code & 3 {
	case 0: // 1 frame
		if len(payload) > 1275 {
			payload = payload[:1275]
		}
		if selfDelimited {
			out = appendOpusSize(out, len(payload))
		}
		out = append(out, payload...)
	case 1: // 2 equal frames (CBR)
		n := min(len(payload)/2, 1275)
		if selfDelimited {
			out = appendOpusSize(out, n)
		}
		out = append(out, payload[:2*n]...)
	case 2: // 2 different frames (VBR)
		n1 := min(len(payload)/3, 1275)
		n2 := min(len(payload)-n1, 1275)
		out = appendOpusSize(out, n1)
		if selfDelimited {
			out = appendOpusSize(out, n2)
		}
		out = append(out, payload[:n1+n2]...)
	case 3: // arbitrary count (1..4 frames) + optional padding
		maxPerPkt := 5760 / max(1, SamplesPerFrame(toc, 48000))
		cnt := min(maxPerPkt, 1+int(toc>>4)%4)
		vbr := (toc & 8) != 0
		hasPad := (toc & 16) != 0
		ch := byte(cnt)
		if vbr {
			ch |= 0x80
		}
		if hasPad {
			ch |= 0x40
		}
		out = append(out, ch)
		pad := 0
		if hasPad {
			pad = 3
			out = append(out, byte(pad))
		}
		if vbr {
			rem := payload
			for i := 0; i < cnt-1; i++ {
				sz := min(len(rem)/(cnt-i), 200)
				out = appendOpusSize(out, sz)
				rem = rem[sz:]
			}
			last := min(len(rem), 200)
			if selfDelimited {
				out = appendOpusSize(out, last)
			}
			// Append exact total frame bytes.
			total := len(payload) - len(rem) + last
			out = append(out, payload[:total]...)
		} else {
			sz := min(len(payload)/cnt, 200)
			if selfDelimited {
				out = appendOpusSize(out, sz)
			}
			out = append(out, payload[:sz*cnt]...)
		}
		for i := 0; i < pad; i++ {
			out = append(out, 0)
		}
	}
	return out
}

func appendOpusSize(dst []byte, n int) []byte {
	if n < 252 {
		return append(dst, byte(n))
	}
	b0 := 252 + (n & 3)
	b1 := (n - b0) >> 2
	return append(dst, byte(b0), byte(b1))
}

// FuzzOpusDeep exercises structure-aware OpusHead + single/multistream packets
// across SILK/Hybrid/CELT mode transitions, redundancy, FEC, PLC (Conceal &
// ConcealFEC), SetCodecDelay, DiscardPadding (including huge durations), Flush,
// and all 5 StreamDecoder output rates, checking panic-freedom (no Guard hit),
// finite output (no NaN or Inf), buffer invariants, and allocation/time bounds.
func FuzzOpusDeep(f *testing.F) {
	for _, file := range []string{"silk_nb_mono.opus", "hybrid_stereo.opus", "celt_stereo.opus", "surround51.opus"} {
		h, pk := loadTestPackets(f, file)
		if len(pk) >= 4 {
			f.Add(uint8(0), h, joinPackets(pk[:4]), int64(0), int64(0))
			f.Add(uint8(1), h, joinPackets(pk[:4]), int64(time.Millisecond), int64(1<<50))
		}
	}
	// Structured mode transitions + high output gain.
	f.Add(uint8(0x80), []byte{2, 1, 0, 0, 0xff, 0x7f, 0, 0x12, 0, 1}, []byte{0x00, 0x05, 0x11, 0x22, 0x33, 0x44, 0x55, 0x80, 0x05, 0xaa, 0xbb, 0xcc, 0xdd, 0xee}, int64(0), int64(0))

	f.Fuzz(func(t *testing.T, mode uint8, headCtrl, body []byte, delayNS, discardNS int64) {
		if len(body) > 32768 {
			body = body[:32768]
		}
		t0 := time.Now()

		// 1. High-level audio.Decoder with structured or raw OpusHead.
		var hBytes []byte
		if mode&0x80 != 0 {
			hBytes = buildStructuredOpusHead(headCtrl)
		} else {
			hBytes = headCtrl
		}
		d := NewDecoder()
		d.SetCodecDelay(time.Duration(delayNS))
		if err := d.Configure(hBytes, 48000, 2); err != nil {
			// Fallback to structured head so packet decoding always runs.
			hBytes = buildStructuredOpusHead(headCtrl)
			if err := d.Configure(hBytes, 48000, 2); err != nil {
				return
			}
		}
		h := d.Head()
		checkBuf := func(buf *audio.Buffer, err error, ctx string) {
			if err != nil && strings.Contains(err.Error(), "internal error") {
				t.Fatalf("%s hit Guard: %v", ctx, err)
			}
			if err != nil || buf == nil {
				return
			}
			if buf.Channels != h.Channels || buf.SampleRate != 48000 || len(buf.Data)%buf.Channels != 0 {
				t.Fatalf("%s bad buffer: %d ch %d Hz %d samples", ctx, buf.Channels, buf.SampleRate, len(buf.Data))
			}
			if buf.Frames() > maxConceal {
				t.Fatalf("%s too many frames: %d", ctx, buf.Frames())
			}
			for i, v := range buf.Data {
				if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
					t.Fatalf("%s non-finite sample %v at %d", ctx, v, i)
				}
			}
		}

		pkts := splitPackets(body, 24)
		if mode&0x40 != 0 && len(body) >= 4 {
			// Synthesize structured single/multistream packets with mode transitions!
			pkts = nil
			pos := 0
			for k := 0; k < 12 && pos+3 <= len(body); k++ {
				var pkt []byte
				for s := 0; s < h.Streams && pos+2 <= len(body); s++ {
					toc := body[pos]
					code := body[pos+1] & 3
					sz := min(int(body[pos+1]>>2)*4, len(body)-(pos+2))
					pos += 2
					sub := buildOpusPacket(toc, code, body[pos:pos+sz], s != h.Streams-1)
					pos += sz
					pkt = append(pkt, sub...)
				}
				if len(pkt) > 0 {
					pkts = append(pkts, pkt)
				}
			}
		}

		pts := time.Duration(0)
		for i, p := range pkts {
			if mode&0x20 != 0 && i%4 == 2 {
				buf, err := d.Conceal(time.Duration(discardNS%int64(200*time.Millisecond) + int64(20*time.Millisecond)))
				checkBuf(buf, err, "Conceal")
				continue
			}
			if mode&0x10 != 0 && i%5 == 3 {
				buf, err := d.ConcealFEC(media.Sample{Data: p}, 20*time.Millisecond)
				checkBuf(buf, err, "ConcealFEC")
			}
			dp := time.Duration(0)
			if i == len(pkts)-1 {
				dp = time.Duration(discardNS)
			}
			buf, err := d.Decode(media.Sample{PTS: pts, Data: p, DiscardPadding: dp})
			checkBuf(buf, err, "Decode")
			if err == nil && buf != nil {
				pts += buf.Duration()
			}
			if i%7 == 6 {
				d.Flush()
			}
		}
		// Test huge Conceal duration (should cap cleanly at 1s).
		buf, err := d.Conceal(time.Duration(discardNS))
		checkBuf(buf, err, "Conceal(huge)")
		d.Close()

		// 2. Also test StreamDecoder at all 5 output rates with extreme SetGain!
		rates := []int{8000, 12000, 16000, 24000, 48000}
		fs := rates[int(mode)%len(rates)]
		ch := 1 + int(mode>>3&1)
		sd, err := NewStreamDecoder(fs, ch)
		if err != nil {
			t.Fatal(err)
		}
		if len(headCtrl) >= 6 {
			sd.SetGain(int(int16(binary.LittleEndian.Uint16(headCtrl[4:6]))))
		}
		pcm := make([]float32, fs/25*3*ch)
		for i, p := range pkts {
			if i >= 8 {
				break
			}
			n, err := sd.Decode(p, pcm, fs/25*3, i%4 == 1)
			if err == nil {
				if n < 0 || n*ch > len(pcm) {
					t.Fatalf("StreamDecoder bad n=%d", n)
				}
				for j, v := range pcm[:n*ch] {
					if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
						t.Fatalf("StreamDecoder non-finite %v at %d (fs=%d ch=%d)", v, j, fs, ch)
					}
				}
			}
		}

		if elapsed := time.Since(t0); elapsed > 2*time.Second {
			t.Fatalf("Opus decode took %v", elapsed)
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
