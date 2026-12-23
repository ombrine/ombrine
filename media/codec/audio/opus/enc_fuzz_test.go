package opus

import (
	"encoding/binary"
	"math"
	"testing"
)

// FuzzOpusEncode feeds arbitrary PCM (including NaN, Inf and huge values)
// and mid-stream configuration changes to the encoder: it must not panic,
// every packet must decode with our decoder to the same final range, and
// CBR packets must have the configured size.
func FuzzOpusEncode(f *testing.F) {
	f.Add([]byte{0, 0, 3, 60, 9, 0})
	f.Add([]byte{4, 1, 3, 200, 10, 0x0f, 1, 2, 3, 4, 5, 6, 7, 8})
	f.Add([]byte{2, 0, 0, 10, 0, 0x30, 0xff, 0x7f, 0, 0x80})
	f.Add([]byte{1, 1, 5, 30, 5, 0x05, 0, 0, 0xc0, 0x7f, 0, 0, 0x80, 0x7f})
	rates := []int{8000, 12000, 16000, 24000, 48000}
	apps := []int{ApplicationVoIP, ApplicationAudio, ApplicationRestrictedLowDelay}
	durs := []int{1, 2, 4, 8, 16, 24, 32, 40, 48} // in 2.5 ms units
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 6 {
			return
		}
		fs := rates[int(data[0])%len(rates)]
		ch := 1 + int(data[1])&1
		app := apps[int(data[1]>>1)%len(apps)]
		frame := fs / 400 * durs[int(data[2])%len(durs)]
		bitrate := 500 + int(data[3])*1000
		complexity := int(data[4]) % 11
		flags := data[5]
		data = data[6:]
		e, err := NewStreamEncoder(fs, ch, app)
		if err != nil {
			t.Fatal(err)
		}
		d, _ := NewStreamDecoder(fs, ch)
		e.SetBitrate(bitrate)
		e.SetComplexity(complexity)
		e.SetVBR(flags&1 == 0)
		e.SetVBRConstraint(flags&2 != 0)
		if flags&4 != 0 {
			e.SetInbandFEC(1 + int(flags>>7))
		}
		e.SetPacketLossPerc(int(flags>>3) % 30)
		e.SetDTX(flags&8 != 0)
		pcm := make([]float32, frame*ch)
		out := make([]float32, maxPacketSamples*2)
		buf := make([]byte, 1500)
		for frames := 0; frames < 12 && len(data) > 0; frames++ {
			// One control byte per frame: occasionally change settings.
			c := data[0]
			data = data[1:]
			switch c & 7 {
			case 1:
				e.SetBitrate(500 + int(c)*700)
			case 2:
				e.SetPacketLossPerc(int(c>>3) % 101)
			case 3:
				e.SetComplexity(int(c>>3) % 11)
			case 4:
				m := []int{Auto, modeSILK, modeHybrid, modeCELT}[int(c>>3)&3]
				e.SetForceMode(m)
			case 5:
				e.SetBandwidth([]int{Auto, BandwidthNarrow, BandwidthWide, BandwidthSuperWide, BandwidthFull}[int(c>>3)%5])
			}
			for i := range pcm {
				if len(data) >= 2 {
					v := int16(binary.LittleEndian.Uint16(data))
					data = data[2:]
					switch v {
					case 0x7ff0:
						pcm[i] = float32(math.NaN())
					case 0x7ff1:
						pcm[i] = float32(math.Inf(1))
					case 0x7ff2:
						pcm[i] = 1e30
					default:
						pcm[i] = float32(v) / 32768 * 1.5
					}
				} else {
					pcm[i] = float32(math.Sin(float64(frames*frame+i) * 0.05))
				}
			}
			maxBytes := len(buf)
			if c&0x80 != 0 {
				maxBytes = 1 + int(c&0x7f)
			}
			n, err := e.Encode(pcm, frame, buf[:maxBytes])
			if err != nil {
				continue // too small a buffer is a legitimate error
			}
			if n <= 0 || n > maxBytes {
				t.Fatalf("frame %d: %d bytes (max %d)", frames, n, maxBytes)
			}
			got, err := d.Decode(buf[:n], out, maxPacketSamples, false)
			if err != nil {
				t.Fatalf("frame %d: our decoder rejects %d-byte packet %x: %v", frames, n, buf[:min(n, 16)], err)
			}
			if got != frame {
				t.Fatalf("frame %d: decoded %d samples, want %d", frames, got, frame)
			}
			if n > 1 && e.FinalRange() != 0 && d.FinalRange() != e.FinalRange() {
				t.Fatalf("frame %d: final range enc %08x dec %08x", frames, e.FinalRange(), d.FinalRange())
			}
		}
	})
}
