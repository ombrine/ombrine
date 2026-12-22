package inflate

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"errors"
	"io"
	"math/rand"
	"testing"

	"browser/internal/fuzzcheck"
)

func testInputs() [][]byte {
	r := rand.New(rand.NewSource(1))
	var ins [][]byte
	ins = append(ins, nil, []byte{0}, []byte("a"), bytes.Repeat([]byte("ab"), 1000))
	for _, n := range []int{10, 100, 1000, 65535, 65536, 70000, 300000} {
		b := make([]byte, n)
		r.Read(b)
		ins = append(ins, b)
		t := make([]byte, n)
		for i := range t {
			t[i] = byte(r.Intn(4)) + 'a'
		}
		ins = append(ins, t)
		u := make([]byte, n)
		for i := range u {
			u[i] = byte(i / 50)
		}
		ins = append(ins, u)
	}
	return ins
}

func deflate(t testing.TB, b []byte, level int) []byte {
	var buf bytes.Buffer
	w, err := flate.NewWriter(&buf, level)
	if err != nil {
		t.Fatal(err)
	}
	w.Write(b)
	w.Close()
	return buf.Bytes()
}

func TestRoundTrip(t *testing.T) {
	for i, in := range testInputs() {
		for _, lvl := range []int{flate.NoCompression, flate.BestSpeed, flate.DefaultCompression, flate.BestCompression, flate.HuffmanOnly} {
			c := deflate(t, in, lvl)
			out, n, err := Inflate(c, len(in))
			if err != nil {
				t.Fatalf("input %d level %d: %v", i, lvl, err)
			}
			if !bytes.Equal(out, in) {
				t.Fatalf("input %d level %d: mismatch", i, lvl)
			}
			if n != len(c) {
				t.Fatalf("input %d level %d: consumed %d of %d", i, lvl, n, len(c))
			}
		}
	}
}

func TestZlib(t *testing.T) {
	for i, in := range testInputs() {
		var buf bytes.Buffer
		w := zlib.NewWriter(&buf)
		w.Write(in)
		w.Close()
		c := buf.Bytes()
		out, err := Zlib(c, len(in), true, 0)
		if err != nil || !bytes.Equal(out, in) {
			t.Fatalf("input %d: err=%v eq=%v", i, err, bytes.Equal(out, in))
		}
		// Corrupt checksum.
		bad := append([]byte(nil), c...)
		bad[len(bad)-1] ^= 1
		if _, err := Zlib(bad, len(in), true, 0); !errors.Is(err, ErrChecksum) {
			t.Fatalf("input %d: want checksum error, got %v", i, err)
		}
		// Missing trailer.
		if _, err := Zlib(c[:len(c)-4], len(in), true, len(in)); !errors.Is(err, ErrTruncated) {
			t.Fatalf("input %d: want truncated, got %v", i, err)
		}
	}
}

func TestLimitAndTruncation(t *testing.T) {
	in := bytes.Repeat([]byte("hello world "), 10000)
	c := deflate(t, in, 6)
	out, _, err := Inflate(c, 1000)
	if !errors.Is(err, ErrTooLarge) || len(out) != 1000 || !bytes.Equal(out, in[:1000]) {
		t.Fatalf("limit: err=%v len=%d", err, len(out))
	}
	for cut := 0; cut < len(c); cut += 7 {
		out, _, err := Inflate(c[:cut], len(in))
		if err == nil {
			t.Fatalf("cut %d: no error", cut)
		}
		if !errors.Is(err, ErrTruncated) {
			t.Fatalf("cut %d: err=%v", cut, err)
		}
		if !bytes.Equal(out, in[:len(out)]) {
			t.Fatalf("cut %d: partial output differs", cut)
		}
	}
	// Stored blocks truncated.
	c0 := deflate(t, in, flate.NoCompression)
	out, _, err = Inflate(c0[:len(c0)/2], len(in))
	if !errors.Is(err, ErrTruncated) || len(out) == 0 || !bytes.Equal(out, in[:len(out)]) {
		t.Fatalf("stored trunc: err=%v len=%d", err, len(out))
	}
}

func TestCorrupt(t *testing.T) {
	cases := [][]byte{
		{0x07},                               // block type 3
		{0x01, 0x00, 0x00},                   // stored, LEN/NLEN mismatch
		{0x05, 0xe0, 0xff, 0xff, 0xff, 0xff}, // dynamic, oversubscribed garbage
	}
	for i, c := range cases {
		if _, _, err := Inflate(c, 1<<20); err == nil {
			t.Errorf("case %d: expected error", i)
		}
	}
	// Distance too far back: fixed block, literal 'a', then length 3 dist 2.
	// Build with a bit writer.
	var bw bitWriter
	bw.write(1, 1) // final
	bw.write(1, 2) // fixed
	bw.writeCode(0x30+'a', 8)
	bw.writeCode(1, 7) // length code 257 -> len 3 (7-bit code 0000001)
	bw.writeCode(1, 5) // dist code 1 -> dist 2
	bw.writeCode(0, 7) // EOB
	if _, _, err := Inflate(bw.bytes(), 100); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("far distance: %v", err)
	}
}

type bitWriter struct {
	buf  []byte
	bits uint64
	n    uint
}

func (w *bitWriter) write(v uint64, n uint) {
	w.bits |= v << w.n
	w.n += n
	for w.n >= 8 {
		w.buf = append(w.buf, byte(w.bits))
		w.bits >>= 8
		w.n -= 8
	}
}

// writeCode writes a Huffman code MSB-first.
func (w *bitWriter) writeCode(c uint64, n uint) {
	w.write(uint64(reverse(uint16(c), n)), n)
}

func (w *bitWriter) bytes() []byte {
	b := w.buf
	if w.n > 0 {
		b = append(b, byte(w.bits))
	}
	return b
}

func FuzzInflate(f *testing.F) {
	for _, in := range testInputs()[:8] {
		f.Add(deflate(f, in, 6))
		f.Add(deflate(f, in, 0))
		f.Add(deflate(f, in, -2))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			out, _, err := Inflate(data, 1<<20)
			if len(out) > 1<<20 {
				t.Fatal("output exceeds limit")
			}
			// Cross-check with compress/flate on success.
			if err == nil {
				ref, rerr := io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(data)), 1<<20+1))
				if rerr == nil && !bytes.Equal(ref, out) {
					t.Fatalf("mismatch with compress/flate")
				}
			}
			Zlib(data, 1<<16, true, 100)
		}, data)
	})
}

func BenchmarkInflate(b *testing.B) {
	in := make([]byte, 16<<20)
	r := rand.New(rand.NewSource(2))
	for i := range in {
		in[i] = byte(i/7) ^ byte(r.Intn(3))
	}
	c := deflate(b, in, 6)
	b.SetBytes(int64(len(in)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := Inflate(c, len(in)); err != nil {
			b.Fatal(err)
		}
	}
}
