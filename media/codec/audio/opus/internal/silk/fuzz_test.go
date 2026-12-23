package silk

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"browser/media/codec/audio/opus/internal/ec"
)

// FuzzDecode drives the SILK decoder with arbitrary control values, lost
// flags and frame data. Each 3-byte header selects the call parameters
// for the following chunk. It must never panic.
func FuzzDecode(f *testing.F) {
	f.Add([]byte{0, 1, 20, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10})
	f.Add([]byte{0x55, 0x92, 40, 0xff, 0x00, 0x80, 0x7f, 0x11, 0x22})
	if dir := os.Getenv("BROWSERGO_AUDIO_VECTORS"); dir != "" {
		for _, v := range []string{"02", "04"} {
			data, err := os.ReadFile(filepath.Join(dir, "opus", "testvector"+v+".bit"))
			if err != nil {
				continue
			}
			for k := 0; k < 40 && len(data) >= 8; k++ {
				n := int(binary.BigEndian.Uint32(data))
				data = data[8:]
				if n > len(data) || n < 1 {
					break
				}
				p := data[:n]
				data = data[n:]
				cfg := p[0] >> 3
				if cfg >= 12 {
					continue
				}
				hdr := []byte{cfg&3 | (cfg>>2)<<2 | (p[0]>>2&1)<<4, 0x9, byte(len(p) - 1)}
				f.Add(append(hdr, p[1:]...))
			}
		}
	}
	rates := []int{8000, 12000, 16000, 24000, 48000}
	out := make([]int16, 2*MaxFrameSamples)
	f.Fuzz(func(t *testing.T, in []byte) {
		var d Decoder
		d.Init()
		for calls := 0; len(in) >= 3 && calls < 64; calls++ {
			h0, h1, n := in[0], in[1], int(in[2])
			in = in[3:]
			if n > len(in) {
				n = len(in)
			}
			frame := in[:n]
			in = in[n:]
			ms := []int{10, 20, 40, 60, 0, 10, 20, 30}[h0&7]
			ctl := DecControl{
				PayloadSizeMs:      ms,
				InternalSampleRate: []int{8000, 12000, 16000, 16000}[h0>>3&3],
				ChannelsInternal:   1 + int(h0>>4&1),
				ChannelsAPI:        1 + int(h0>>5&1),
				APISampleRate:      rates[int(h1&7)%len(rates)],
			}
			lost := int(h1>>3) % 3
			var rd ec.Decoder
			rd.Init(frame)
			nf := max(1, ms/20)
			for i := 0; i < nf; i++ {
				k, err := d.Decode(&ctl, lost, i == 0, &rd, out)
				if err != nil {
					break
				}
				if k < 0 || k*ctl.ChannelsAPI > len(out) {
					t.Fatalf("bad sample count %d", k)
				}
			}
		}
	})
}
