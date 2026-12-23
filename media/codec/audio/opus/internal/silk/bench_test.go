package silk

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/media/codec/audio/opus/internal/ec"
)

// BenchmarkDecode decodes the SILK-only test vector 04 (WB, mono/stereo,
// 10-60 ms) to 48 kHz stereo and reports the real-time factor.
func BenchmarkDecode(b *testing.B) {
	dir := os.Getenv("BROWSERGO_AUDIO_VECTORS")
	if dir == "" {
		b.Skip("BROWSERGO_AUDIO_VECTORS not set")
	}
	data, err := os.ReadFile(filepath.Join(dir, "opus", "testvector04.bit"))
	if err != nil {
		b.Skip(err)
	}
	type pkt struct {
		toc    byte
		frames [][]byte
	}
	var pkts []pkt
	for len(data) >= 8 {
		n := int(binary.BigEndian.Uint32(data))
		data = data[8:]
		if n > len(data) {
			break
		}
		toc, frames, ok := parseFrames(data[:n])
		data = data[n:]
		if ok && toc>>3 < 12 {
			pkts = append(pkts, pkt{toc, frames})
		}
	}
	out := make([]int16, 2*MaxFrameSamples)
	var d Decoder
	samples := 0
	b.ResetTimer()
	start := time.Now()
	for i := 0; i < b.N; i++ {
		d.Init()
		ctl := DecControl{ChannelsAPI: 2, APISampleRate: 48000}
		for _, p := range pkts {
			cfg := int(p.toc >> 3)
			ctl.InternalSampleRate = []int{8000, 12000, 16000}[cfg>>2]
			ms := []int{10, 20, 40, 60}[cfg&3]
			ctl.PayloadSizeMs = ms
			ctl.ChannelsInternal = 1 + int(p.toc>>2&1)
			for _, f := range p.frames {
				var rd ec.Decoder
				rd.Init(f)
				for done := 0; done < ms*48; {
					k, err := d.Decode(&ctl, DecodeNormal, done == 0, &rd, out)
					if err != nil {
						b.Fatal(err)
					}
					done += k
					samples += k
				}
			}
		}
	}
	el := time.Since(start).Seconds()
	b.ReportMetric(float64(samples)/48000/el, "RTF")
}
