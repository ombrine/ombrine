package audioproc

import (
	"encoding/binary"
	"math"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
)

// FuzzAudioProc drives a processor with arbitrary configurations, frames
// (NaN, infinities, denormals, DC, full scale, random) and configuration
// changes; the output must stay finite and within [-1, 1].
func FuzzAudioProc(f *testing.F) {
	f.Add([]byte{0, 1, 0xff, 3, 7, 1, 2, 3, 4, 5, 6, 7, 8, 9})
	f.Add([]byte{4, 0x0f, 1, 1, 1, 1, 6, 6, 6, 6, 2, 2, 5, 5, 0, 0, 0})
	f.Add([]byte{2, 0xf0, 9, 8, 7, 6, 5, 4, 3, 2, 1, 0, 0xff, 0xfe})
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() { fuzzAudioProc(t, data) }, data)
	})
}

var fuzzRates = [...]int{8000, 16000, 24000, 32000, 48000}

func fuzzConfig(b0, b1 byte) Config {
	return Config{
		SampleRate:       fuzzRates[int(b0)%len(fuzzRates)],
		CaptureChannels:  1 + int(b1>>4)%3,
		RenderChannels:   1 + int(b1>>6)%2,
		EchoCancellation: b1&1 != 0,
		NoiseSuppression: b1&2 != 0,
		AutoGainControl:  b1&4 != 0,
		HighPass:         b1&8 != 0,
		OS:               OSProcessing{EchoCancelled: b0&0x80 != 0},
	}
}

func fuzzSample(kind byte, x uint32) float32 {
	switch kind % 8 {
	case 0:
		return float32(math.NaN())
	case 1:
		return float32(math.Inf(1 - 2*int(x&1)))
	case 2:
		return math.Float32frombits(x & 0x007fffff) // denormal
	case 3:
		return 0.999
	case 4:
		return -1
	case 5:
		return math.Float32frombits(x) // anything
	case 6:
		return float32(int32(x)) / (1 << 31)
	}
	return 0.25
}

func fuzzAudioProc(t *testing.T, data []byte) {
	if len(data) < 2 {
		return
	}
	p, err := New(fuzzConfig(data[0], data[1]))
	if err != nil {
		t.Fatal(err)
	}
	data = data[2:]
	var render, capture []float32
	// Up to 600 frames (6 s) per input; ops cycle through the data.
	for op := 0; op < 600 && len(data) > 0; op++ {
		b := data[op%len(data)]
		x := binary.LittleEndian.Uint32(append(data[op%len(data):], 0, 0, 0, 0)[:4]) * 2654435761
		cfg := p.c.cfg
		n := cfg.SampleRate / 100
		if len(render) != n*cfg.RenderChannels {
			render = make([]float32, n*cfg.RenderChannels)
		}
		if len(capture) != n*cfg.CaptureChannels {
			capture = make([]float32, n*cfg.CaptureChannels)
		}
		switch b % 16 {
		case 0: // configuration change
			_ = p.SetConfig(fuzzConfig(byte(x), byte(x>>8)))
			continue
		case 1: // render burst without capture
			p.AnalyzeRender(render)
			continue
		case 2: // capture without render
		case 3: // odd-sized frames
			p.AnalyzeRender(render[:len(render)/2])
			p.ProcessCapture(capture[:len(capture)/2+1], 0)
			continue
		default:
			p.AnalyzeRender(render)
		}
		for i := range render {
			x = x*1664525 + 1013904223
			render[i] = fuzzSample(byte(x>>24)^b, x)
		}
		for i := range capture {
			x = x*1664525 + 1013904223
			if b&0x40 != 0 {
				capture[i] = 0.3 * render[(i/cfg.CaptureChannels*cfg.RenderChannels)%len(render)]
			} else {
				capture[i] = fuzzSample(byte(x>>24)^b, x)
			}
		}
		delay := time.Duration(int64(int32(x))) * time.Microsecond
		p.ProcessCapture(capture, delay)
		for i, v := range capture {
			if v != v || v > 1 || v < -1 {
				t.Fatalf("op %d: output sample %d = %v", op, i, v)
			}
		}
		st := p.Stats()
		for _, v := range []float64{st.ERL, st.ERLE, st.LinearERLE, st.GainDB, st.SpeechLevelDBFS, st.NoiseLevelDBFS} {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				t.Fatalf("op %d: non-finite stats %+v", op, st)
			}
		}
	}
}
