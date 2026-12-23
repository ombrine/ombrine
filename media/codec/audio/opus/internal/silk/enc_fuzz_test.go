package silk

import (
	"testing"

	"browser/media/codec/audio/opus/internal/ec"
)

// FuzzSilkEncode feeds arbitrary PCM and control changes to the encoder:
// it must never panic, reject invalid controls with an error, and every
// packet it produces must decode with a matching final range.
func FuzzSilkEncode(f *testing.F) {
	f.Add([]byte{0, 0, 10, 20, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9})
	f.Add([]byte{4, 1, 3, 40, 255, 128, 0, 127, 1, 254, 0x80, 0x7f, 0, 0, 0, 0})
	f.Add(make([]byte, 64))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 4 {
			return
		}
		apis := [5]int{48000, 24000, 16000, 12000, 8000}
		rates := [3]int{8000, 12000, 16000}
		mss := [4]int{10, 20, 40, 60}
		api := apis[int(data[0])%5]
		ch := 1 + int(data[1]&1)
		pcmBytes := data[4:]
		var e Encoder
		var ctl EncControl
		if err := e.Init(&ctl); err != nil {
			t.Fatal(err)
		}
		var d Decoder
		d.Init()
		buf := make([]byte, 1275)
		in := make([]int16, 2*2880)
		out := make([]int16, 2*MaxFrameSamples)
		pos := 0
		next := func() byte {
			if len(pcmBytes) == 0 {
				return 0
			}
			b := pcmBytes[pos%len(pcmBytes)]
			pos++
			return b
		}
		for p := 0; p < 12; p++ {
			c0, c1, c2 := next(), next(), next()
			ctl.NChannelsAPI = ch
			ctl.NChannelsInternal = 1 + int(c0&1)%ch
			ctl.APISampleRate = api
			ctl.MaxInternalSampleRate = 16000
			ctl.MinInternalSampleRate = 8000
			ctl.DesiredInternalSampleRate = rates[int(c0>>1)%3]
			ctl.PayloadSizeMs = mss[int(c0>>3)%4]
			ctl.BitRate = 5000 + int(c1)*150
			ctl.Complexity = int(c1) % 11
			ctl.PacketLossPercentage = int(c2) % 50
			ctl.UseInBandFEC = c2&0x40 != 0
			ctl.LBRRCoded = ctl.UseInBandFEC
			ctl.UseDTX = c2&0x80 != 0
			ctl.UseCBR = c0&0x20 != 0
			ctl.OpusCanSwitch = c0&0x40 != 0
			ctl.ToMono = c2&0x20 != 0
			maxBytes := 1275
			if c0&0x80 != 0 {
				maxBytes = 20 + int(c1)
			}
			ctl.MaxBits = 8 * maxBytes
			if c2&0x10 != 0 && p%3 == 2 {
				// Invalid control: must fail cleanly.
				bad := ctl
				bad.DesiredInternalSampleRate = 11025
				nb := 0
				if err := e.Encode(&bad, in, 0, nil, &nb, 1, 1); err == nil {
					t.Fatal("invalid control accepted")
				}
			}
			n := ctl.PayloadSizeMs * api / 1000
			for i := 0; i < n*ch; i++ {
				in[i] = int16(uint16(next()) | uint16(next())<<8)
			}
			if c2&0x08 != 0 {
				nb := 0
				if err := e.Encode(&ctl, in[:api/100*ch], api/100, nil, &nb, 1+int(c1&1), ActivityNoDecision); err != nil {
					t.Fatalf("prefill: %v", err)
				}
			}
			var enc ec.Encoder
			enc.Init(buf[:maxBytes])
			nb := maxBytes
			if err := e.Encode(&ctl, in[:n*ch], n, &enc, &nb, 0, int(c1%3)-1); err != nil {
				t.Fatalf("encode: %v", err)
			}
			if nb == 0 {
				continue
			}
			enc.Done()
			if enc.Err() {
				// As in libopus, a budget too small for the frame shows
				// up as a range coder error (the Opus layer checks it).
				continue
			}
			// nBytesOut is (ec_tell+7)>>3 taken before ec_enc_done, which
			// can round one byte past the budget the coder then fits in.
			if nb > maxBytes+1 {
				t.Fatalf("%d bytes > max %d without coder error", nb, maxBytes)
			}
			nb = min(nb, maxBytes)
			dctl := DecControl{ChannelsAPI: ch, ChannelsInternal: ctl.NChannelsInternal, APISampleRate: api,
				InternalSampleRate: ctl.InternalSampleRate, PayloadSizeMs: ctl.PayloadSizeMs}
			var rd ec.Decoder
			rd.Init(buf[:nb])
			for fr := 0; fr < max(ctl.PayloadSizeMs/20, 1); fr++ {
				if _, err := d.Decode(&dctl, DecodeNormal, fr == 0, &rd, out); err != nil {
					t.Fatalf("decode: %v", err)
				}
			}
			if rd.Rng() != enc.Rng() {
				t.Fatalf("packet %d: final range %08x, encoder %08x", p, rd.Rng(), enc.Rng())
			}
		}
	})
}

// BenchmarkSilkEncode measures 20 ms mono frames at 48 kHz API rate
// (16 kHz internal), complexity 10, 20 kb/s.
func BenchmarkSilkEncode(b *testing.B) {
	for _, cx := range []int{2, 5, 10} {
		b.Run("c"+string(rune('0'+cx/10))+string(rune('0'+cx%10)), func(b *testing.B) {
			pcm := genSynth(48000, 1, 4*48000)
			var e Encoder
			var ctl EncControl
			e.Init(&ctl)
			ctl = EncControl{NChannelsAPI: 1, NChannelsInternal: 1, APISampleRate: 48000,
				MaxInternalSampleRate: 16000, MinInternalSampleRate: 8000, DesiredInternalSampleRate: 16000,
				PayloadSizeMs: 20, BitRate: 20000, Complexity: cx, MaxBits: 1275 * 8}
			buf := make([]byte, 1275)
			var enc ec.Encoder
			b.ReportAllocs()
			b.ResetTimer()
			off := 0
			for i := 0; i < b.N; i++ {
				if off+960 > len(pcm) {
					off = 0
				}
				enc.Init(buf)
				nb := 0
				if err := e.Encode(&ctl, pcm[off:off+960], 960, &enc, &nb, 0, ActivityActive); err != nil {
					b.Fatal(err)
				}
				off += 960
			}
		})
	}
}
