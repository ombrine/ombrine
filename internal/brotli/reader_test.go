package brotli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"browser/internal/fuzzcheck"
)

// readAllChunks reads z with reads of size n.
func readAllChunks(z io.Reader, n int) ([]byte, error) {
	var out []byte
	buf := make([]byte, n)
	for {
		k, err := z.Read(buf)
		out = append(out, buf[:k]...)
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		if len(out) > 64<<20 {
			return out, errors.New("runaway")
		}
	}
}

func TestReaderVectors(t *testing.T) {
	for path, comp := range loadVectors(t) {
		want := rawFor(t, path)
		srcs := map[string]func() io.Reader{
			"whole":   func() io.Reader { return bytes.NewReader(comp) },
			"onebyte": func() io.Reader { return iotest.OneByteReader(bytes.NewReader(comp)) },
			"half":    func() io.Reader { return iotest.HalfReader(bytes.NewReader(comp)) },
			"dataerr": func() io.Reader { return iotest.DataErrReader(bytes.NewReader(comp)) },
		}
		for name, src := range srcs {
			for _, rs := range []int{1, 7, 4096, 1 << 20} {
				if rs == 1 && len(want) > 300<<10 {
					continue
				}
				got, err := readAllChunks(NewReader(src(), 1<<24), rs)
				if err != nil {
					t.Errorf("%s %s/%d: %v", path, name, rs, err)
					continue
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s %s/%d: mismatch (got %d bytes, want %d)", path, name, rs, len(got), len(want))
				}
			}
		}
	}
}

func TestReaderTruncated(t *testing.T) {
	for path, comp := range loadVectors(t) {
		want := rawFor(t, path)
		for _, cut := range []int{0, 1, len(comp) / 3, len(comp) / 2, len(comp) - 1} {
			if cut >= len(comp) {
				continue
			}
			got, err := readAllChunks(NewReader(bytes.NewReader(comp[:cut]), 1<<24), 4096)
			if err == nil {
				if !bytes.Equal(got, want) {
					t.Errorf("%s cut %d: no error", path, cut)
				}
				continue
			}
			if !bytes.HasPrefix(want, got) {
				t.Errorf("%s cut %d: output is not a prefix", path, cut)
			}
			if errors.Is(err, ErrTruncated) && !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf("%s cut %d: truncation error %v does not match io.ErrUnexpectedEOF", path, cut, err)
			}
		}
	}
}

func TestReaderMaxSize(t *testing.T) {
	for path, comp := range loadVectors(t) {
		want := rawFor(t, path)
		if len(want) < 2 {
			continue
		}
		got, err := readAllChunks(NewReader(bytes.NewReader(comp), int64(len(want)-1)), 4096)
		if !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s: got %v, want ErrTooLarge", path, err)
		}
		if len(got) > len(want)-1 {
			t.Errorf("%s: %d bytes past a cap of %d", path, len(got), len(want)-1)
		}
		if _, err := readAllChunks(NewReader(bytes.NewReader(comp), int64(len(want))), 4096); err != nil {
			t.Errorf("%s: exact limit: %v", path, err)
		}
	}
}

// TestReaderBomb: 40 MiB of zeros from 67 bytes. The cap stops it early,
// and decoding it whole keeps memory at the window, not the output.
func TestReaderBomb(t *testing.T) {
	comp, err := os.ReadFile("testdata/zeros40m.brbomb")
	if err != nil {
		t.Fatal(err)
	}
	got, err := readAllChunks(NewReader(bytes.NewReader(comp), 1<<20), 32<<10)
	if !errors.Is(err, ErrTooLarge) || len(got) > 1<<20 {
		t.Fatalf("1 MiB cap: %d bytes, %v", len(got), err)
	}
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	z := NewReader(bytes.NewReader(comp), 40<<20)
	buf := make([]byte, 32<<10)
	n := 0
	for {
		k, err := z.Read(buf)
		for _, b := range buf[:k] {
			if b != 0 {
				t.Fatal("non-zero byte")
			}
		}
		n += k
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	runtime.ReadMemStats(&m1)
	if n != 40<<20 {
		t.Fatalf("decoded %d bytes", n)
	}
	if len(z.ring) > z.ringMax {
		t.Fatalf("ring %d > max %d", len(z.ring), z.ringMax)
	}
	if alloc := m1.TotalAlloc - m0.TotalAlloc; alloc > uint64(2*z.ringMax+(4<<20)) {
		t.Fatalf("allocated %d bytes for a window of %d", alloc, z.ringMax)
	}
}

// TestReaderIncremental: the part of a stream a server flushed decodes
// before the rest of the input arrives.
func TestReaderIncremental(t *testing.T) {
	read := func(name string) []byte {
		b, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	p1, p2 := read("flush.part1.brs"), read("flush.part2.brs")
	head, rest := read("flush.head.txt"), read("flush.rest.txt")
	pr, pw := io.Pipe()
	z := NewReader(pr, 1<<24)
	go pw.Write(p1)
	got := make([]byte, 0, len(head))
	done := make(chan error, 1)
	go func() {
		buf := make([]byte, 4096)
		for len(got) < len(head) {
			k, err := z.Read(buf)
			got = append(got, buf[:k]...)
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the flushed prefix did not decode before the rest arrived")
	}
	if !bytes.Equal(got, head) {
		t.Fatalf("prefix mismatch: %q", got)
	}
	go func() {
		pw.Write(p2)
		pw.Close()
	}()
	tail, err := readAllChunks(z, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(tail, rest) {
		t.Fatalf("rest mismatch: %d bytes, want %d", len(tail), len(rest))
	}
}

// TestReaderSourceError: a read error of the input is reported as is.
func TestReaderSourceError(t *testing.T) {
	boom := errors.New("boom")
	for path, comp := range loadVectors(t) {
		if len(comp) < 8 {
			continue
		}
		r := io.MultiReader(bytes.NewReader(comp[:len(comp)/2]), iotest.ErrReader(boom))
		_, err := readAllChunks(NewReader(r, 1<<24), 4096)
		if err == nil {
			continue // the first half held the whole output (padding)
		}
		if !errors.Is(err, boom) && !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v", path, err)
		}
	}
}

func TestReaderGarbage(t *testing.T) {
	inputs := [][]byte{nil, {0xff}, {0x00}, bytes.Repeat([]byte{0xff}, 100), bytes.Repeat([]byte{0x5a}, 1000)}
	for _, in := range inputs {
		readAllChunks(NewReader(bytes.NewReader(in), 1<<20), 512) // must not panic or hang
	}
}

// FuzzReader checks the streaming decoder against Decode: same output
// for streams Decode accepts, an error for streams it rejects, whatever
// the input chunking and read sizes, and never more than the cap.
func FuzzReader(f *testing.F) {
	for _, comp := range loadVectors(f) {
		if len(comp) <= 16<<10 {
			f.Add(comp, uint32(1<<20), uint8(0), uint16(4096))
		}
	}
	f.Add([]byte{0x0c, 0x00}, uint32(100), uint8(1), uint16(1))
	f.Fuzz(func(t *testing.T, data []byte, maxSize uint32, chunk uint8, rsize uint16) {
		fuzzcheck.Run(t, func() {
			max := int(maxSize % (1<<20 + 1))
			want, werr := Decode(data, max)
			var src io.Reader = bytes.NewReader(data)
			switch chunk % 3 {
			case 1:
				src = iotest.OneByteReader(src)
			case 2:
				src = iotest.HalfReader(src)
			}
			got, err := readAllChunks(NewReader(src, int64(max)), int(rsize%8192)+1)
			if err != nil && strings.Contains(err.Error(), "internal:") {
				t.Fatalf("recovered panic: %v", err)
			}
			if len(got) > max {
				t.Fatalf("cap %d exceeded: %d", max, len(got))
			}
			switch {
			case werr == nil && err != nil:
				t.Fatalf("Decode accepted, Reader failed: %v", err)
			case werr == nil && !bytes.Equal(got, want):
				t.Fatalf("output differs: %d vs %d bytes", len(got), len(want))
			case werr != nil && err == nil:
				t.Fatalf("Decode failed (%v), Reader accepted %d bytes", werr, len(got))
			}
		}, data, maxSize, chunk, rsize)
	})
}

func benchVector(b *testing.B) ([]byte, int) {
	comp, err := os.ReadFile("testdata/html.q11.w22.br")
	if err != nil {
		b.Fatal(err)
	}
	raw, _ := os.ReadFile("testdata/html.raw")
	return comp, len(raw)
}

func BenchmarkDecode(b *testing.B) {
	comp, n := benchVector(b)
	b.SetBytes(int64(n))
	for b.Loop() {
		if _, err := Decode(comp, 1<<24); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReader(b *testing.B) {
	comp, n := benchVector(b)
	b.SetBytes(int64(n))
	buf := make([]byte, 32<<10)
	for b.Loop() {
		z := NewReader(bytes.NewReader(comp), 1<<24)
		for {
			_, err := z.Read(buf)
			if err == io.EOF {
				break
			}
			if err != nil {
				b.Fatal(err)
			}
		}
	}
}
