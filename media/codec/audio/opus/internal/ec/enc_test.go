package ec

import (
	"math/rand"
	"testing"
)

// TestEncodeDecodeRoundTrip codes random symbols with every primitive and
// checks the decoder reads them back with the same final range.
func TestEncodeDecodeRoundTrip(t *testing.T) {
	icdf := []uint8{200, 150, 90, 40, 10, 0}
	icdf16 := []uint16{60000, 40000, 20000, 5000, 0}
	for iter := 0; iter < 2000; iter++ {
		r := rand.New(rand.NewSource(int64(iter)))
		n := 1 + r.Intn(300)
		type op struct {
			kind int
			a, b uint32
			v    int
		}
		ops := make([]op, n)
		for i := range ops {
			o := op{kind: r.Intn(7)}
			switch o.kind {
			case 0: // Encode
				o.b = 2 + uint32(r.Intn(1000))
				o.a = uint32(r.Intn(int(o.b)))
			case 1: // BitLogp
				o.b = 1 + uint32(r.Intn(15))
				o.v = r.Intn(2)
			case 2:
				o.v = r.Intn(len(icdf))
			case 3:
				o.v = r.Intn(len(icdf16))
			case 4: // Uint
				o.b = 2 + uint32(r.Intn(1<<20))
				o.a = uint32(r.Intn(int(o.b)))
			case 5: // Bits
				o.b = 1 + uint32(r.Intn(25))
				o.a = uint32(r.Int63()) & (1<<o.b - 1)
			case 6: // Laplace
				o.v = int(r.NormFloat64() * 6)
				o.a = uint32(1000 + r.Intn(20000))
				o.b = uint32(r.Intn(11456))
			}
			ops[i] = o
		}
		buf := make([]byte, 4000)
		var e Encoder
		e.Init(buf)
		for i := range ops {
			o := &ops[i]
			switch o.kind {
			case 0:
				e.Encode(o.a, o.a+1, o.b)
			case 1:
				e.BitLogp(o.v == 1, uint(o.b))
			case 2:
				e.ICDF(o.v, icdf, 8)
			case 3:
				e.ICDF16(o.v, icdf16, 16)
			case 4:
				e.Uint(o.a, o.b)
			case 5:
				e.Bits(o.a, uint(o.b))
			case 6:
				o.v = e.Laplace(o.v, o.a, int(o.b))
			}
		}
		tell := e.Tell()
		e.Done()
		if e.Err() {
			t.Fatalf("iter %d: encoder error", iter)
		}
		nbytes := (tell + 7) / 8
		var d Decoder
		d.Init(buf[:e.Storage()])
		for i, o := range ops {
			var got, want int
			switch o.kind {
			case 0:
				s := d.Decode(o.b)
				d.Update(s, s+1, o.b)
				got, want = int(s), int(o.a)
			case 1:
				got, want = b2i(d.BitLogp(uint(o.b))), o.v
			case 2:
				got, want = d.ICDF(icdf, 8), o.v
			case 3:
				got, want = d.ICDF16(icdf16, 16), o.v
			case 4:
				got, want = int(d.Uint(o.b)), int(o.a)
			case 5:
				got, want = int(d.Bits(uint(o.b))), int(o.a)
			case 6:
				got, want = d.Laplace(o.a, int(o.b)), o.v
			}
			if got != want {
				t.Fatalf("iter %d op %d kind %d: got %d want %d", iter, i, o.kind, got, want)
			}
		}
		if d.Tell() != tell {
			t.Fatalf("iter %d: tell %d vs %d", iter, d.Tell(), tell)
		}
		if d.Rng() != e.Rng() {
			t.Fatalf("iter %d: final range %08x vs %08x", iter, d.Rng(), e.Rng())
		}
		_ = nbytes
	}
}

// TestEncoderShrink checks Shrink keeps raw end bits decodable.
func TestEncoderShrink(t *testing.T) {
	buf := make([]byte, 100)
	var e Encoder
	e.Init(buf)
	for i := 0; i < 20; i++ {
		e.Encode(uint32(i%7), uint32(i%7)+1, 7)
		e.Bits(uint32(i&15), 4)
	}
	n := uint32((e.Tell() + 7) / 8)
	e.Shrink(n)
	e.Done()
	if e.Err() {
		t.Fatal("error")
	}
	var d Decoder
	d.Init(buf[:n])
	for i := 0; i < 20; i++ {
		s := d.Decode(7)
		d.Update(s, s+1, 7)
		if int(s) != i%7 || int(d.Bits(4)) != i&15 {
			t.Fatalf("symbol %d mismatch", i)
		}
	}
	if d.Rng() != e.Rng() {
		t.Fatal("final range mismatch")
	}
}

// TestEncoderOverflow never panics when the buffer is too small.
func TestEncoderOverflow(t *testing.T) {
	buf := make([]byte, 3)
	var e Encoder
	e.Init(buf)
	for i := 0; i < 100; i++ {
		e.Encode(3, 4, 9)
		e.Bits(5, 3)
	}
	e.Done()
	if !e.Err() {
		t.Fatal("expected overflow error")
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
