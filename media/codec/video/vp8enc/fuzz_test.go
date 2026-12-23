package vp8enc

import (
	"fmt"
	"testing"

	"browser/internal/fuzzcheck"
	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/vp8"
)

// fuzzReader hands out bytes of the fuzz input (zeros when exhausted).
type fuzzReader struct {
	b []byte
	i int
}

func (r *fuzzReader) byte() int {
	if r.i >= len(r.b) {
		r.i++
		return 0
	}
	v := r.b[r.i]
	r.i++
	return int(v)
}

func (r *fuzzReader) u16() int { return r.byte() | r.byte()<<8 }

// FuzzEncode drives the encoder with hostile frames and controls: sizes
// 1x1 to 96x96, extreme rate changes, forced key frames, recovery
// requests, layer and thread changes, resolution changes, and pixel
// content from the input. Every frame must decode bit-exactly to the
// encoder's reconstruction.
func FuzzEncode(f *testing.F) {
	f.Add([]byte{16, 16, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9})
	f.Add([]byte{1, 1, 255, 255, 255, 0, 0})
	f.Add([]byte{95, 3, 7, 200, 13, 0, 9, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10})
	f.Add([]byte{33, 47, 0x81, 0x42, 0xff, 0x00, 0x10, 0x20, 0x30, 0x40, 0x50, 0x60, 0x70, 0x80, 0x90, 0xa0})
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			fuzzEncodeOne(t, data)
		}, data)
	})
}

func fuzzEncodeOne(t *testing.T, data []byte) {
	r := &fuzzReader{b: data}
	w, h := 1+r.byte()%96, 1+r.byte()%96
	ctl := r.byte()
	cfg := video.EncoderConfig{Width: w, Height: h, FPS: float64(1 + r.byte()%60),
		StartBitrate: 1000 * (1 + r.u16()), TemporalLayers: 1 + ctl%3, Threads: 1 + (ctl>>2)%3}
	e := New()
	e.SetSpeed(int(ctl>>4) % 4)
	if ctl&0x40 != 0 {
		e.SetFixedQ(r.byte() % 128)
	}
	if err := e.Configure(cfg); err != nil {
		t.Fatalf("configure %+v: %v", cfg, err)
	}
	d := vp8.New(video.Options{Threads: 1})
	defer d.Close()
	frames := 1 + r.byte()%8
	for i := 0; i < frames; i++ {
		op := r.byte()
		switch op % 8 {
		case 1:
			e.SetRates(1000*(1+r.u16()*40), float64(r.byte()%120))
		case 2:
			e.RequestRecovery()
		case 3:
			nc := cfg
			nc.Width, nc.Height = 1+r.byte()%96, 1+r.byte()%96
			nc.TemporalLayers = 1 + r.byte()%3
			nc.Threads = 1 + r.byte()%4
			if err := e.Configure(nc); err != nil {
				t.Fatalf("reconfigure %+v: %v", nc, err)
			}
			cfg = nc
		}
		fr := fuzzFrame(r, cfg.Width, cfg.Height)
		ef, err := e.Encode(fr, op&0x80 != 0)
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if ef == nil {
			continue
		}
		out, err := d.Decode(media.Sample{Data: ef.Data})
		if err != nil || len(out) != 1 {
			t.Fatalf("frame %d (key %v): decode: %v", i, ef.Key, err)
		}
		checkRecon(t, e, out[0], fmt.Sprintf("frame %d", i))
		out[0].Release()
	}
}

// fuzzFrame builds a w x h frame from the input: a few bytes select a
// pattern (flat, noise, gradient, checker) and its parameters.
func fuzzFrame(r *fuzzReader, w, h int) *video.Frame {
	cw, ch := (w+1)/2, (h+1)/2
	pad := r.byte() % 5
	f := &video.Frame{Width: w, Height: h, BitDepth: 8, ChromaShiftX: 1, ChromaShiftY: 1,
		YStride: w + pad, UVStride: cw + pad}
	f.Y = make([]byte, f.YStride*h)
	f.U = make([]byte, f.UVStride*ch)
	f.V = make([]byte, f.UVStride*ch)
	kind, a, b := r.byte()%4, r.byte(), r.byte()
	seed := uint32(a<<8|b) + 1
	fill := func(p []byte, stride, pw, ph int) {
		for y := 0; y < ph; y++ {
			for x := 0; x < pw; x++ {
				var v int
				switch kind {
				case 0:
					v = a
				case 1:
					seed = seed*1664525 + 1013904223
					v = int(seed >> 24)
				case 2:
					v = (x*a + y*b) & 255
				default:
					if (x/(1+a%8)+y/(1+b%8))&1 == 0 {
						v = 255
					}
				}
				p[y*stride+x] = byte(v)
			}
		}
	}
	fill(f.Y, f.YStride, w, h)
	fill(f.U, f.UVStride, cw, ch)
	fill(f.V, f.UVStride, cw, ch)
	return f
}
