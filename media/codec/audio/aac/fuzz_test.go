package aac

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/media"
)

func FuzzParseConfig(f *testing.F) {
	for _, s := range [][]byte{
		{0x12, 0x10}, {0x11, 0x94}, {0x2b, 0x92, 0x08, 0x00}, {0xeb, 0x8a, 0x08, 0x00},
		{0x13, 0x88, 0x56, 0xe5, 0xa5, 0x48, 0x80}, {0x11, 0x80, 0x44, 0xc8, 0x05, 0x00, 0x01, 0x08, 0x80, 0x00},
		{0xf8, 0xff, 0xff, 0xff},
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		c, err := ParseConfig(b)
		if err != nil {
			return
		}
		_ = c.String()
		if lay, err := c.layout(); err == nil && (lay.channels <= 0 || lay.channels > 8) {
			t.Fatalf("%d channels", lay.channels)
		}
		d := NewDecoder()
		d.noGuard = true
		if d.Configure(b, 0, 0) == nil {
			d.Decode(media.Sample{Data: []byte{0x21, 0x10, 0x05, 0x00, 0xa0, 0x19, 0x33, 0x87, 0xc0}})
		}
	})
}

// fuzzConfigs are the stream configurations FuzzDecode selects from with
// its first input byte.
var fuzzConfigs = [][]byte{
	nil,                      // ADTS
	{0x12, 0x10},             // LC 44100 stereo
	{0x11, 0xb0},             // LC 48000 5.1
	{0x13, 0x88},             // LC 22050 mono (implicit SBR/PS)
	{0x13, 0x90},             // LC 22050 stereo (implicit SBR)
	{0x2b, 0x92, 0x08, 0x00}, // AOT 5 22050 -> 44100 stereo
	{0xeb, 0x8a, 0x08, 0x00}, // AOT 29 22050 mono -> PS
	{0x13, 0x88, 0x56, 0xe5, 0xa5, 0x48, 0x80}, // 0x2b7 SBR + 0x548 PS
	{0x11, 0x94}, // LC 48000 stereo 960
	{0x11, 0x80, 0x44, 0xc8, 0x05, 0x00, 0x01, 0x08, 0x80, 0x00}, // PCE
	{0x2b, 0x13, 0x08, 0x00}, // AOT 5 single-rate (downsampled) 24000 stereo
	{0x13, 0x80},             // LC 22050 chcfg 0 without PCE
}

// fuzzFrames splits fuzz input into frames with 2-byte length prefixes.
func fuzzFrames(b []byte) [][]byte {
	var out [][]byte
	for len(b) >= 2 && len(out) < 32 {
		n := (int(b[0])<<8 | int(b[1])) & 0x1fff
		b = b[2:]
		n = min(n, len(b))
		out = append(out, b[:n])
		b = b[n:]
	}
	return out
}

func fuzzInput(cfg byte, frames [][]byte) []byte {
	out := []byte{cfg}
	for _, f := range frames {
		out = append(out, byte(len(f)>>8), byte(len(f)))
		out = append(out, f...)
	}
	return out
}

func FuzzDecode(f *testing.F) {
	for _, name := range []string{"sine_44k_st.aac", "sine_48k_51.aac", "sine_8k_mono.aac", "sine_48k_3ch_pce.aac"} {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			f.Fatal(err)
		}
		fr := splitADTS(b)
		f.Add(fuzzInput(0, fr[:min(len(fr), 6)]))
		var raw [][]byte
		for _, x := range fr[:min(len(fr), 6)] {
			var h ADTSHeader
			h.Parse(x)
			raw = append(raw, x[h.HeaderLength:])
		}
		f.Add(fuzzInput(1, raw))
		f.Add(fuzzInput(2, raw))
	}
	// HE-AAC seeds from the external vectors when available.
	if dir := os.Getenv("BROWSERGO_AUDIO_VECTORS"); dir != "" {
		for i, name := range []string{"somafm_groovesalad-64-aac.aac", "radioparadise_aac-32.aac", "fip_lofi.aac"} {
			b, err := os.ReadFile(filepath.Join(dir, "aac-files", name))
			if err != nil {
				continue
			}
			fr := splitADTS(b)
			fr = fr[min(len(fr), 100):min(len(fr), 108)]
			var raw [][]byte
			for _, x := range fr {
				var h ADTSHeader
				h.Parse(x)
				raw = append(raw, x[h.HeaderLength:])
			}
			f.Add(fuzzInput(0, fr))
			if i == 0 {
				f.Add(fuzzInput(4, raw))
				f.Add(fuzzInput(5, raw))
			} else {
				f.Add(fuzzInput(3, raw))
				f.Add(fuzzInput(6, raw))
				f.Add(fuzzInput(7, raw))
			}
		}
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) == 0 {
			return
		}
		cfg := fuzzConfigs[int(b[0])%len(fuzzConfigs)]
		d := NewDecoder()
		d.noGuard = true
		rate, ch := 0, 0
		if cfg != nil {
			rate, ch = 44100, 2
		}
		if err := d.Configure(cfg, rate, ch); err != nil {
			t.Fatalf("config %x: %v", cfg, err)
		}
		d.SetCodecDelay(time.Millisecond)
		frames := fuzzFrames(b[1:])
		for pass := 0; pass < 2; pass++ {
			for i, fr := range frames {
				s := media.Sample{Data: fr, PTS: time.Duration(i) * 20 * time.Millisecond}
				if i == len(frames)-1 {
					s.DiscardPadding = 5 * time.Millisecond
				}
				buf, err := d.Decode(s)
				if err != nil || buf == nil {
					continue
				}
				if buf.Channels <= 0 || buf.Channels > 8 || buf.SampleRate <= 0 ||
					len(buf.Data)%buf.Channels != 0 || len(buf.Data) > 4*8*2*1024 {
					t.Fatalf("bad buffer: %d ch %d Hz %d samples", buf.Channels, buf.SampleRate, len(buf.Data))
				}
				for _, v := range buf.Data {
					if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
						t.Fatalf("non-finite output %v", v)
					}
				}
			}
			d.Flush()
		}
	})
}
