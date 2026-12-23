package zstd

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"browser/internal/fuzzcheck"
)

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
	n := 0
	for path, comp := range loadVectors(t) {
		want, ok := rawFor(t, path)
		if !ok {
			continue
		}
		srcs := map[string]func() io.Reader{
			"whole":   func() io.Reader { return bytes.NewReader(comp) },
			"onebyte": func() io.Reader { return iotest.OneByteReader(bytes.NewReader(comp)) },
			"half":    func() io.Reader { return iotest.HalfReader(bytes.NewReader(comp)) },
			"dataerr": func() io.Reader { return iotest.DataErrReader(bytes.NewReader(comp)) },
		}
		for name, src := range srcs {
			for _, rs := range []int{1, 4096, 1 << 20} {
				if rs == 1 && len(want) > 300<<10 {
					continue
				}
				got, err := readAllChunks(NewReader(src(), Options{MaxOutput: 1 << 26}), rs)
				if err != nil {
					t.Errorf("%s %s/%d: %v", path, name, rs, err)
					continue
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s %s/%d: mismatch (%d vs %d bytes)", path, name, rs, len(got), len(want))
				}
				n++
			}
		}
	}
	if n == 0 {
		t.Fatal("no vectors")
	}
}

// genText regenerates the raw content of testdata/smallwindow.stream.zsts
// (compressed once with the reference CLI: -19 --zstd=wlog=15, from
// stdin, so no content size and a 32 KiB window).
func genText() []byte {
	r := rand.New(rand.NewPCG(1, 2))
	words := []string{"dentifrice", "brosse", "sourire", "menthe", "fluor", "blanc", "gencives", "émail", "frais", "doux", "tube", "famille"}
	var b []byte
	for i := 0; len(b) < 600<<10; i++ {
		b = fmt.Appendf(b, "<li>%s %s %s %d</li>\n", words[r.IntN(len(words))], words[r.IntN(len(words))], words[r.IntN(len(words))], r.IntN(1000))
	}
	return b
}

// TestReaderSmallWindow: matches reach back across history compactions,
// and the history stays near the window.
func TestReaderSmallWindow(t *testing.T) {
	comp := mustRead(t, "smallwindow.stream.zsts")
	want := genText()
	z := NewReader(bytes.NewReader(comp), Options{MaxOutput: 1 << 24})
	got, err := readAllChunks(z, 3000)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("mismatch: %d vs %d bytes", len(got), len(want))
	}
	if z.d.base == 0 {
		t.Fatal("history was never compacted")
	}
	if c := cap(z.d.out); c > 2*(32<<10+compactMin+maxBlockSize) {
		t.Fatalf("history buffer grew to %d bytes", c)
	}
}

func TestReaderFrames(t *testing.T) {
	a, b := mustRead(t, "html.l3.zst"), mustRead(t, "words.l19.zst")
	skip := make([]byte, 8+5)
	binary.LittleEndian.PutUint32(skip, 0x184D2A5A)
	binary.LittleEndian.PutUint32(skip[4:], 5)
	in := append(append(append(append([]byte(nil), skip...), a...), skip...), b...)
	got, err := readAllChunks(NewReader(iotest.HalfReader(bytes.NewReader(in)), Options{MaxOutput: 1 << 24}), 999)
	if err != nil {
		t.Fatal(err)
	}
	want := append(mustRead(t, "html.raw"), mustRead(t, "words.raw")...)
	if !bytes.Equal(got, want) {
		t.Fatal("concatenated frames mismatch")
	}
	if got, err := readAllChunks(NewReader(bytes.NewReader(skip), Options{MaxOutput: 10}), 10); err != nil || len(got) != 0 {
		t.Fatalf("skippable only: %q %v", got, err)
	}
	bad := append([]byte(nil), skip...)
	binary.LittleEndian.PutUint32(bad[4:], 1<<31)
	if _, err := readAllChunks(NewReader(bytes.NewReader(bad), Options{MaxOutput: 10}), 10); !errors.Is(err, ErrTruncated) {
		t.Fatalf("lying skippable size: %v", err)
	}
	if _, err := readAllChunks(NewReader(bytes.NewReader(nil), Options{MaxOutput: 10}), 10); !errors.Is(err, ErrTruncated) {
		t.Fatalf("empty input: %v", err)
	}
}

func TestReaderTruncated(t *testing.T) {
	for _, name := range []string{"html.l19.zst", "multi.l3.zst", "zeros.l1.zst", "random.l3.zst"} {
		comp := mustRead(t, name)
		full, err := Decode(comp, 1<<26)
		if err != nil {
			t.Fatal(err)
		}
		for _, cut := range []int{1, 3, 4, 5, 7, len(comp) / 2, len(comp) - 4, len(comp) - 1} {
			if cut <= 0 || cut >= len(comp) {
				continue
			}
			got, err := readAllChunks(NewReader(bytes.NewReader(comp[:cut]), Options{MaxOutput: 1 << 26}), 4096)
			if err == nil {
				t.Errorf("%s cut at %d: no error", name, cut)
				continue
			}
			if !bytes.HasPrefix(full, got) {
				t.Errorf("%s cut at %d: output is not a prefix", name, cut)
			}
			if errors.Is(err, ErrTruncated) != errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf("%s cut at %d: %v", name, cut, err)
			}
		}
	}
}

func TestReaderLimits(t *testing.T) {
	comp := mustRead(t, "zeros40m.stream.zst")
	got, err := readAllChunks(NewReader(bytes.NewReader(comp), Options{MaxOutput: 1 << 20}), 32<<10)
	if !errors.Is(err, ErrTooLarge) || len(got) > 1<<20 {
		t.Fatalf("40 MiB zeros with 1 MiB cap: %d %v", len(got), err)
	}
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	z := NewReader(bytes.NewReader(comp), Options{MaxOutput: 41943040})
	buf := make([]byte, 32<<10)
	total := 0
	for {
		k, err := z.Read(buf)
		if bytes.IndexFunc(buf[:k], func(r rune) bool { return r != 0 }) >= 0 {
			t.Fatal("non-zero output")
		}
		total += k
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	runtime.ReadMemStats(&m1)
	if total != 41943040 {
		t.Fatalf("decoded %d bytes", total)
	}
	if alloc := m1.TotalAlloc - m0.TotalAlloc; alloc > uint64(3*z.d.window+(4<<20)) {
		t.Fatalf("allocated %d bytes for a window of %d", alloc, z.d.window)
	}
	if _, err := readAllChunks(NewReader(bytes.NewReader(mustRead(t, "bigwindow.zst")), Options{MaxOutput: 1 << 20}), 4096); !errors.Is(err, ErrWindowTooLarge) {
		t.Fatalf("16 MiB window: %v", err)
	}
	if _, err := readAllChunks(NewReader(bytes.NewReader(mustRead(t, "html.l3.zst")), Options{MaxOutput: 100}), 4096); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("small cap: %v", err)
	}
	c := append([]byte(nil), mustRead(t, "html.l3.zst")...)
	c[len(c)-1] ^= 0x55
	if _, err := readAllChunks(NewReader(bytes.NewReader(c), Options{MaxOutput: 1 << 24}), 4096); !errors.Is(err, ErrChecksum) {
		t.Fatalf("corrupted checksum: %v", err)
	}
}

// TestReaderIncremental: blocks decode as their input arrives.
func TestReaderIncremental(t *testing.T) {
	comp := mustRead(t, "smallwindow.stream.zsts")
	pr, pw := io.Pipe()
	z := NewReader(pr, Options{MaxOutput: 1 << 24})
	half := len(comp) / 2
	go pw.Write(comp[:half])
	got := make(chan int, 1)
	go func() {
		buf := make([]byte, 4096)
		n, err := z.Read(buf)
		if err != nil {
			n = -1
		}
		got <- n
	}()
	select {
	case n := <-got:
		if n <= 0 {
			t.Fatal("no output from the first half")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no output before the rest of the input arrived")
	}
	go func() {
		pw.Write(comp[half:])
		pw.Close()
	}()
	if _, err := readAllChunks(z, 8192); err != nil {
		t.Fatal(err)
	}
}

func TestReaderSourceError(t *testing.T) {
	boom := errors.New("boom")
	comp := mustRead(t, "html.l19.zst")
	r := io.MultiReader(bytes.NewReader(comp[:len(comp)/2]), iotest.ErrReader(boom))
	if _, err := readAllChunks(NewReader(r, Options{MaxOutput: 1 << 24}), 4096); !errors.Is(err, boom) {
		t.Fatalf("got %v, want the source error", err)
	}
}

func TestXXH64Incremental(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for _, n := range []int{0, 1, 3, 4, 7, 8, 31, 32, 33, 63, 64, 100, 1000, 4097} {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(r.IntN(256))
		}
		var x xxh64
		x.reset()
		for rest := b; len(rest) > 0; {
			k := min(len(rest), 1+r.IntN(40))
			x.write(rest[:k])
			rest = rest[k:]
		}
		if x.sum64() != xxhash64(b) {
			t.Fatalf("n=%d: incremental hash differs", n)
		}
	}
}

// FuzzReader checks the streaming decoder against DecodeOptions: the
// same output for inputs it accepts, an error for inputs it rejects,
// whatever the chunking, and never more than the cap.
func FuzzReader(f *testing.F) {
	for path, comp := range loadVectors(f) {
		if len(comp) <= 16<<10 && !strings.Contains(path, "40m") {
			f.Add(comp, uint32(1<<20), uint32(0), uint8(0), uint16(4096))
		}
	}
	f.Add(readVector(f, "html.l1.zst"), uint32(100), uint32(1<<10), uint8(1), uint16(7))
	f.Fuzz(func(t *testing.T, data []byte, maxOut, maxWindow uint32, chunk uint8, rsize uint16) {
		fuzzcheck.Run(t, func() {
			o := Options{MaxOutput: int(maxOut % (1<<20 + 1)), MaxWindow: int(maxWindow % (1<<24 + 1))}
			want, werr := DecodeOptions(data, o)
			var src io.Reader = bytes.NewReader(data)
			switch chunk % 3 {
			case 1:
				src = iotest.OneByteReader(src)
			case 2:
				src = iotest.HalfReader(src)
			}
			got, err := readAllChunks(NewReader(src, o), int(rsize%8192)+1)
			if err != nil && strings.Contains(err.Error(), "internal:") {
				t.Fatalf("recovered panic: %v", err)
			}
			if len(got) > o.MaxOutput {
				t.Fatalf("cap %d exceeded: %d", o.MaxOutput, len(got))
			}
			switch {
			case werr == nil && err != nil:
				t.Fatalf("DecodeOptions accepted, Reader failed: %v", err)
			case werr == nil && !bytes.Equal(got, want):
				t.Fatalf("output differs: %d vs %d bytes", len(got), len(want))
			case werr != nil && err == nil:
				t.Fatalf("DecodeOptions failed (%v), Reader accepted %d bytes", werr, len(got))
			}
		}, data, maxOut, maxWindow, chunk, rsize)
	})
}
