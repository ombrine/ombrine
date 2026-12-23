package vp8enc

import (
	"fmt"
	"math"
	"testing"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/vp8"
)

// synthFrame renders a deterministic moving test picture: a gradient
// background, a textured square moving diagonally, a scrolling stripe
// band and mild noise.
func synthFrame(w, h, n int) *video.Frame {
	cw, ch := (w+1)/2, (h+1)/2
	f := &video.Frame{Width: w, Height: h, BitDepth: 8, ChromaShiftX: 1, ChromaShiftY: 1,
		Y: make([]byte, w*h), U: make([]byte, cw*ch), V: make([]byte, cw*ch), YStride: w, UVStride: cw}
	seed := uint32(n*7919 + 1)
	rnd := func() int {
		seed = seed*1664525 + 1013904223
		return int(seed>>24) & 7
	}
	bx, by := (n*3)%max(1, w), (n*2)%max(1, h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := (x*255/max(1, w) + y*128/max(1, h)) / 2
			if x >= bx && x < bx+w/4+4 && y >= by && y < by+h/4+4 {
				v = 60 + ((x-bx)*(y-by))%150
			}
			if y > h/2 && y < h/2+h/8+2 {
				v = 128 + 100*int(math.Sin(float64(x+n*5)/6))/2
			}
			f.Y[y*w+x] = byte(max(0, min(255, v+rnd()-3)))
		}
	}
	for y := 0; y < ch; y++ {
		for x := 0; x < cw; x++ {
			f.U[y*cw+x] = byte(100 + (x+n)%40)
			f.V[y*cw+x] = byte(140 - (y+n)%50)
		}
	}
	f.PTS = 0
	return f
}

// checkRecon compares a decoded frame with the encoder's reconstruction
// over the whole macroblock-aligned area.
func checkRecon(t *testing.T, e *Encoder, d *video.Frame, label string) {
	t.Helper()
	rec := e.fe.rec
	cmp := func(name string, p *plane, pix []byte, stride int) {
		for y := 0; y < p.h; y++ {
			a := p.pix[p.off(0, y) : p.off(0, y)+p.w]
			b := pix[y*stride : y*stride+p.w]
			for x := range a {
				if a[x] != b[x] {
					t.Fatalf("%s: %s mismatch at (%d,%d): enc %d dec %d", label, name, x, y, a[x], b[x])
				}
			}
		}
	}
	cmp("Y", &rec.y, d.Y, d.YStride)
	cmp("U", &rec.u, d.U, d.UVStride)
	cmp("V", &rec.v, d.V, d.UVStride)
}

func encodeDecode(t *testing.T, cfg video.EncoderConfig, frames int, setup func(e *Encoder), each func(i int, e *Encoder) bool) (bytes int) {
	t.Helper()
	e := New()
	if setup != nil {
		setup(e)
	}
	if err := e.Configure(cfg); err != nil {
		t.Fatal(err)
	}
	d := vp8.New(video.Options{Threads: 1})
	defer d.Close()
	for i := 0; i < frames; i++ {
		force := false
		if each != nil {
			force = each(i, e)
		}
		ef, err := e.Encode(synthFrame(cfg.Width, cfg.Height, i), force)
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if ef == nil {
			continue
		}
		bytes += len(ef.Data)
		out, err := d.Decode(media.Sample{Data: ef.Data})
		if err != nil {
			t.Fatalf("frame %d (key=%v): decode: %v", i, ef.Key, err)
		}
		if len(out) != 1 {
			t.Fatalf("frame %d: %d frames decoded", i, len(out))
		}
		checkRecon(t, e, out[0], fmt.Sprintf("frame %d", i))
		out[0].Release()
	}
	return bytes
}

func TestRoundTripBitExact(t *testing.T) {
	for _, sz := range [][2]int{{64, 48}, {37, 21}, {176, 144}, {1, 1}, {17, 33}} {
		for _, th := range []int{1, 3} {
			for _, sp := range []int{0, 2, 3} {
				cfg := video.EncoderConfig{Width: sz[0], Height: sz[1], FPS: 30, StartBitrate: 200000, Threads: th}
				encodeDecode(t, cfg, 12, func(e *Encoder) { e.SetSpeed(sp) }, nil)
			}
		}
	}
}

func TestFixedQRange(t *testing.T) {
	for _, q := range []int{0, 1, 10, 40, 80, 127} {
		cfg := video.EncoderConfig{Width: 96, Height: 64, FPS: 30}
		encodeDecode(t, cfg, 6, func(e *Encoder) { e.SetFixedQ(q) }, nil)
	}
}

// snapshot copies the encoder's reconstruction (aligned planes).
func snapshot(e *Encoder) *frame {
	r := e.fe.rec
	s := newFrame(r.aw, r.ah)
	copy(s.y.pix, r.y.pix)
	copy(s.u.pix, r.u.pix)
	copy(s.v.pix, r.v.pix)
	return s
}

func sameAsFrame(t *testing.T, want *frame, d *video.Frame, label string) {
	t.Helper()
	e := &Encoder{}
	e.fe.rec = want
	checkRecon(t, e, d, label)
}

func TestTemporalLayers(t *testing.T) {
	for _, layers := range []int{2, 3} {
		e := New()
		if err := e.Configure(video.EncoderConfig{Width: 96, Height: 80, FPS: 30, StartBitrate: 300000, TemporalLayers: layers}); err != nil {
			t.Fatal(err)
		}
		e.gfPeriod = 5 // exercise golden refreshes
		// One decoder per maximum layer it receives.
		decs := make([]*vp8.Decoder, layers)
		for i := range decs {
			decs[i] = vp8.New(video.Options{Threads: 1})
			defer decs[i].Close()
		}
		wantTID := map[int][]int{2: {0, 1}, 3: {0, 2, 1, 2}}[layers]
		for i := 0; i < 24; i++ {
			ef, err := e.Encode(synthFrame(96, 80, i), i == 13)
			if err != nil {
				t.Fatal(err)
			}
			if ef == nil {
				t.Fatalf("frame %d dropped", i)
			}
			if !ef.Key && i < 13 && ef.TemporalID != wantTID[i%len(wantTID)] {
				t.Fatalf("L1T%d frame %d: tid %d, want %d", layers, i, ef.TemporalID, wantTID[i%len(wantTID)])
			}
			if ef.Droppable != (ef.TemporalID == layers-1 && !ef.Key) {
				t.Fatalf("L1T%d frame %d: droppable %v tid %d", layers, i, ef.Droppable, ef.TemporalID)
			}
			want := snapshot(e)
			for maxT, d := range decs {
				if ef.TemporalID > maxT {
					continue
				}
				out, err := d.Decode(media.Sample{Data: ef.Data})
				if err != nil || len(out) != 1 {
					t.Fatalf("L1T%d frame %d tid %d at decoder T%d: %v", layers, i, ef.TemporalID, maxT, err)
				}
				sameAsFrame(t, want, out[0], fmt.Sprintf("L1T%d frame %d decoder T%d", layers, i, maxT))
				out[0].Release()
			}
		}
	}
}

func TestRecoveryFromGolden(t *testing.T) {
	e := New()
	if err := e.Configure(video.EncoderConfig{Width: 64, Height: 64, FPS: 30, StartBitrate: 200000}); err != nil {
		t.Fatal(err)
	}
	d := vp8.New(video.Options{Threads: 1})
	defer d.Close()
	for i := 0; i < 16; i++ {
		if i == 10 {
			e.RequestRecovery()
		}
		ef, err := e.Encode(synthFrame(64, 64, i), false)
		if err != nil || ef == nil {
			t.Fatal(err)
		}
		if i >= 3 && i < 10 {
			continue // lost
		}
		out, err := d.Decode(media.Sample{Data: ef.Data})
		if err != nil || len(out) != 1 {
			t.Fatal(err)
		}
		if i < 3 || i >= 10 {
			checkRecon(t, e, out[0], fmt.Sprintf("frame %d", i))
		}
		out[0].Release()
	}
}

func TestResolutionChange(t *testing.T) {
	e := New()
	d := vp8.New(video.Options{Threads: 1})
	defer d.Close()
	n := 0
	for _, sz := range [][2]int{{64, 48}, {32, 32}, {99, 61}, {64, 48}} {
		if err := e.Configure(video.EncoderConfig{Width: sz[0], Height: sz[1], FPS: 30, StartBitrate: 150000}); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 5; i++ {
			ef, err := e.Encode(synthFrame(sz[0], sz[1], n), false)
			n++
			if err != nil || ef == nil {
				t.Fatal(err)
			}
			if ef.Key != (i == 0) || ef.Width != sz[0] || ef.Height != sz[1] {
				t.Fatalf("size %v frame %d: key %v %dx%d", sz, i, ef.Key, ef.Width, ef.Height)
			}
			out, err := d.Decode(media.Sample{Data: ef.Data})
			if err != nil || len(out) != 1 {
				t.Fatal(err)
			}
			checkRecon(t, e, out[0], fmt.Sprintf("size %v frame %d", sz, i))
			out[0].Release()
		}
	}
}

func TestRateControlFollowsTarget(t *testing.T) {
	const w, h, fps = 160, 128, 30.0
	e := New()
	if err := e.Configure(video.EncoderConfig{Width: w, Height: h, FPS: fps, StartBitrate: 400000}); err != nil {
		t.Fatal(err)
	}
	measure := func(from, to int) float64 {
		bits := 0
		for i := from; i < to; i++ {
			ef, err := e.Encode(synthFrame(w, h, i), false)
			if err != nil {
				t.Fatal(err)
			}
			if ef != nil {
				bits += 8 * len(ef.Data)
			}
		}
		return float64(bits) / (float64(to-from) / fps)
	}
	measure(0, 30) // warm-up incl. key frame
	if got := measure(30, 120); got > 400000*1.15 || got < 400000*0.6 {
		t.Errorf("400 kb/s target: got %.0f", got)
	}
	e.SetRates(150000, fps)
	measure(120, 150)
	if got := measure(150, 240); got > 150000*1.15 || got < 150000*0.6 {
		t.Errorf("150 kb/s target: got %.0f", got)
	}
}

func TestEncodeErrors(t *testing.T) {
	e := New()
	if _, err := e.Encode(synthFrame(16, 16, 0), false); err == nil {
		t.Fatal("encode before configure")
	}
	for _, c := range []video.EncoderConfig{{Width: 0, Height: 10}, {Width: 20000, Height: 10}, {Width: 16, Height: 16, TemporalLayers: 4}, {Width: 16, Height: 16, FPS: -1}} {
		if err := e.Configure(c); err == nil {
			t.Fatalf("config %+v accepted", c)
		}
	}
	if err := e.Configure(video.EncoderConfig{Width: 32, Height: 32}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Encode(synthFrame(16, 16, 0), false); err == nil {
		t.Fatal("wrong size accepted")
	}
	short := synthFrame(32, 32, 0)
	short.Y = short.Y[:100]
	if _, err := e.Encode(short, false); err == nil {
		t.Fatal("short plane accepted")
	}
	e.Close()
	if _, err := e.Encode(synthFrame(32, 32, 0), false); err == nil {
		t.Fatal("encode after close")
	}
}

func TestFirstPartitionOverflow(t *testing.T) {
	old := maxFirstPartition
	defer func() { maxFirstPartition = old }()
	// Noise makes B_PRED attractive; a limit just below the normal first
	// partition size forces the retry without B_PRED, which must decode
	// (or the encoder reports an error, never a broken frame).
	r := &fuzzReader{b: []byte{0, 1, 7, 9}}
	f := fuzzFrame(r, 64, 64)
	firstSize := func(d []byte) int { return (int(d[0]) | int(d[1])<<8 | int(d[2])<<16) >> 5 }
	countBPred := func(e *Encoder) (n int) {
		for i := range e.mbs {
			if e.mbs[i].yMode == modeBPred {
				n++
			}
		}
		return n
	}
	e := New()
	e.SetFixedQ(20)
	if err := e.Configure(video.EncoderConfig{Width: 64, Height: 64}); err != nil {
		t.Fatal(err)
	}
	ef, err := e.Encode(f, true)
	if err != nil {
		t.Fatal(err)
	}
	if countBPred(e) == 0 {
		t.Fatal("test frame does not use B_PRED")
	}
	maxFirstPartition = firstSize(ef.Data) - 1
	ef, err = e.Encode(f, true)
	if err != nil {
		t.Fatalf("fallback failed: %v", err)
	}
	if n := countBPred(e); n != 0 {
		t.Fatalf("%d B_PRED macroblocks in fallback frame", n)
	}
	d := vp8.New(video.Options{Threads: 1})
	defer d.Close()
	out, derr := d.Decode(media.Sample{Data: ef.Data})
	if derr != nil || len(out) != 1 {
		t.Fatalf("fallback frame does not decode: %v", derr)
	}
	checkRecon(t, e, out[0], "fallback")
	maxFirstPartition = 10
	if _, err := e.Encode(f, true); err != errFrameTooLarge {
		t.Fatalf("got %v, want errFrameTooLarge", err)
	}
}
