package zstd

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/internal/fuzzcheck"
)

// The testdata/*.zst vectors were produced once, at development time, by
// the reference zstd CLI (v1.5.7) from the *.raw files: levels 1, 3, 9,
// 19 and --ultra -22, --no-check, --long, and stdin streams (no content
// size, unshrunk window). Tests never run external tools.

func loadVectors(t testing.TB) map[string][]byte {
	files, err := filepath.Glob("testdata/*.zst")
	if err != nil || len(files) == 0 {
		t.Fatalf("no test vectors: %v", err)
	}
	m := map[string][]byte{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		m[f] = b
	}
	return m
}

func rawFor(t testing.TB, zPath string) ([]byte, bool) {
	base := filepath.Base(zPath)
	name := base[:strings.Index(base, ".")]
	b, err := os.ReadFile(filepath.Join("testdata", name+".raw"))
	if err != nil {
		return nil, false
	}
	return b, true
}

func TestVectors(t *testing.T) {
	n := 0
	for path, comp := range loadVectors(t) {
		want, ok := rawFor(t, path)
		if !ok {
			continue
		}
		got, err := Decode(comp, 1<<24)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: output mismatch (%d vs %d bytes)", path, len(got), len(want))
		}
		n++
	}
	if n < 50 {
		t.Errorf("only %d vectors checked", n)
	}
}

func TestXXHash64(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want uint64
	}{
		{"", 0xEF46DB3751D8E999},
		{"abc", 0x44BC2CF5AD770999},
	} {
		if got := xxhash64([]byte(tc.in)); got != tc.want {
			t.Errorf("xxhash64(%q) = %#x, want %#x", tc.in, got, tc.want)
		}
	}
}

func mustRead(t testing.TB, name string) []byte {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMultipleAndSkippableFrames(t *testing.T) {
	a, b := mustRead(t, "html.l3.zst"), mustRead(t, "words.l19.zst")
	skip := make([]byte, 8+5)
	binary.LittleEndian.PutUint32(skip, 0x184D2A5A)
	binary.LittleEndian.PutUint32(skip[4:], 5)
	var in []byte
	in = append(in, skip...)
	in = append(in, a...)
	in = append(in, skip...)
	in = append(in, b...)
	got, err := Decode(in, 1<<24)
	if err != nil {
		t.Fatal(err)
	}
	want := append(mustRead(t, "html.raw"), mustRead(t, "words.raw")...)
	if !bytes.Equal(got, want) {
		t.Fatal("concatenated frames mismatch")
	}
	// Only a skippable frame: empty output.
	if got, err := Decode(skip, 10); err != nil || len(got) != 0 {
		t.Fatalf("skippable only: %q %v", got, err)
	}
	// Skippable frame with a lying size.
	bad := append([]byte(nil), skip...)
	binary.LittleEndian.PutUint32(bad[4:], 1<<31)
	if _, err := Decode(bad, 10); !errors.Is(err, ErrTruncated) {
		t.Fatalf("lying skippable size: %v", err)
	}
}

func TestTruncated(t *testing.T) {
	for _, name := range []string{"html.l19.zst", "multi.l3.zst", "zeros.l1.zst", "random.l3.zst"} {
		comp := mustRead(t, name)
		for _, cut := range []int{1, 3, 4, 5, 7, len(comp) / 2, len(comp) - 4, len(comp) - 1} {
			if cut <= 0 || cut >= len(comp) {
				continue
			}
			if _, err := Decode(comp[:cut], 1<<24); err == nil {
				t.Errorf("%s cut at %d: no error", name, cut)
			}
		}
	}
	if _, err := Decode(nil, 10); !errors.Is(err, ErrTruncated) {
		t.Errorf("empty input: %v", err)
	}
}

func TestChecksum(t *testing.T) {
	comp := append([]byte(nil), mustRead(t, "html.l3.zst")...)
	comp[len(comp)-1] ^= 0x55
	if _, err := Decode(comp, 1<<24); !errors.Is(err, ErrChecksum) {
		t.Fatalf("corrupted checksum: %v", err)
	}
	// Flipping a raw-block byte is caught by the checksum too.
	r := append([]byte(nil), mustRead(t, "random.l3.zst")...)
	r[len(r)/2] ^= 1
	if _, err := Decode(r, 1<<24); err == nil {
		t.Fatal("corrupted random data accepted")
	}
}

func TestMaxSize(t *testing.T) {
	comp := mustRead(t, "zeros40m.stream.zst")
	if _, err := Decode(comp, 1<<20); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("40 MiB zeros with 1 MiB cap: %v", err)
	}
	out, err := Decode(comp, 41943040)
	if err != nil || len(out) != 41943040 || bytes.IndexFunc(out, func(r rune) bool { return r != 0 }) >= 0 {
		t.Fatalf("40 MiB zeros: %d %v", len(out), err)
	}
	// A declared content size larger than the cap is refused up front.
	html := mustRead(t, "html.l3.zst")
	if _, err := Decode(html, 100); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("small cap: %v", err)
	}
}

func TestWindowCap(t *testing.T) {
	comp := mustRead(t, "bigwindow.zst") // window 16 MiB
	if _, err := Decode(comp, 1<<20); !errors.Is(err, ErrWindowTooLarge) {
		t.Fatalf("16 MiB window: %v", err)
	}
	if out, err := DecodeOptions(comp, Options{MaxOutput: 1 << 20, MaxWindow: 16 << 20}); err != nil || len(out) != 4096 {
		t.Fatalf("raised window cap: %d %v", len(out), err)
	}
	// Window descriptor with the largest exponent.
	frame := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0xf8, 0x01, 0x00, 0x00}
	if _, err := Decode(frame, 1<<20); !errors.Is(err, ErrWindowTooLarge) {
		t.Fatalf("huge window: %v", err)
	}
}

func TestDictionaryRejected(t *testing.T) {
	// FHD: Dictionary_ID_flag = 1, single segment, FCS 1 byte.
	frame := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x21, 0x07, 0x03, 0x19, 0x00, 0x00, 'a', 'b', 'c'}
	if _, err := Decode(frame, 100); !errors.Is(err, ErrDictionary) {
		t.Fatalf("dictionary frame: %v", err)
	}
	// Dictionary ID 0 means "no dictionary".
	frame[5] = 0
	if out, err := Decode(frame, 100); err != nil || string(out) != "abc" {
		t.Fatalf("dict id 0: %q %v", out, err)
	}
}

// Hand-built frames exercise block types directly.
func TestHandBuiltBlocks(t *testing.T) {
	hdr := func(last bool, typ, size int) []byte {
		v := size<<3 | typ<<1
		if last {
			v |= 1
		}
		return []byte{byte(v), byte(v >> 8), byte(v >> 16)}
	}
	frame := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x00} // window 1 KiB, no FCS, no checksum
	frame = append(frame, hdr(false, 0, 3)...)
	frame = append(frame, "abc"...)
	frame = append(frame, hdr(false, 1, 5)...)
	frame = append(frame, 'z')
	frame = append(frame, hdr(true, 0, 0)...)
	out, err := Decode(frame, 100)
	if err != nil || string(out) != "abczzzzz" {
		t.Fatalf("raw+rle: %q %v", out, err)
	}
	// RLE block larger than the window-derived maximum block size.
	bad := append([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x00}, hdr(true, 1, 2000)...)
	bad = append(bad, 'q')
	if _, err := Decode(bad, 1<<20); !errors.Is(err, ErrFormat) {
		t.Fatalf("oversized block: %v", err)
	}
	// Reserved block type.
	bad = append([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x00}, hdr(true, 3, 0)...)
	if _, err := Decode(bad, 1<<20); !errors.Is(err, ErrFormat) {
		t.Fatalf("reserved block type: %v", err)
	}
	// RLE output respects the cap.
	big := append([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x50}, hdr(true, 1, 100000)...)
	big = append(big, 'q')
	if _, err := Decode(big, 1000); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("rle cap: %v", err)
	}
	// Content size mismatch.
	fcs := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x20, 0x04}
	fcs = append(fcs, hdr(true, 0, 3)...)
	fcs = append(fcs, "abc"...)
	if _, err := Decode(fcs, 100); !errors.Is(err, ErrFormat) {
		t.Fatalf("fcs mismatch: %v", err)
	}
}

func TestGarbage(t *testing.T) {
	inputs := [][]byte{{0xff}, {0x28, 0xb5, 0x2f, 0xfd}, bytes.Repeat([]byte{0xff}, 100),
		append([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x00, 0x05, 0x00, 0x00}, bytes.Repeat([]byte{0xa5}, 64)...)}
	for _, in := range inputs {
		if _, err := Decode(in, 1<<20); err == nil {
			t.Errorf("garbage %x accepted", in)
		}
	}
	// Bit flips in valid compressed streams must not panic.
	for _, name := range []string{"html.l19.zst", "multi.l22.zst", "words.l3.zst"} {
		comp := mustRead(t, name)
		step := max(len(comp)/400, 7)
		for i := 0; i < len(comp); i += step {
			c := append([]byte(nil), comp...)
			c[i] ^= 1 << (i % 8)
			if _, err := Decode(c, 1<<20); err != nil && strings.Contains(err.Error(), "internal:") {
				t.Fatalf("%s flip at %d: recovered panic: %v", name, i, err)
			}
		}
	}
}

func FuzzDecode(f *testing.F) {
	for path, comp := range loadVectors(f) {
		if len(comp) <= 64<<10 && !strings.Contains(path, "40m") {
			f.Add(comp)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			out, err := Decode(data, 1<<20)
			if err != nil && strings.Contains(err.Error(), "internal:") {
				t.Fatalf("recovered panic: %v", err)
			}
			if len(out) > 1<<20 {
				t.Fatalf("cap exceeded: %d", len(out))
			}
		}, data)
	})
}

// FuzzDecodeLimits checks that MaxOutput and MaxWindow are honoured
// exactly: a stream that decodes under a cap decodes to the same bytes
// with the cap set to its output size, and fails one byte below it.
func FuzzDecodeLimits(f *testing.F) {
	for path, comp := range loadVectors(f) {
		if len(comp) <= 16<<10 && !strings.Contains(path, "40m") {
			f.Add(comp, uint32(1<<20), uint32(0))
		}
	}
	f.Add(readVector(f, "html.l1.zst"), uint32(100), uint32(1<<10))
	f.Add(readVector(f, "zeros.l1.zst"), uint32(40000), uint32(1<<10))
	f.Fuzz(func(t *testing.T, data []byte, maxOut, maxWindow uint32) {
		fuzzcheck.Run(t, func() {
			o := Options{MaxOutput: int(maxOut % (1<<20 + 1)), MaxWindow: int(maxWindow % (1<<24 + 1))}
			out, err := DecodeOptions(data, o)
			if err != nil {
				if strings.Contains(err.Error(), "internal:") {
					t.Fatalf("recovered panic: %v", err)
				}
				return
			}
			if len(out) > o.MaxOutput {
				t.Fatalf("cap %d exceeded: %d", o.MaxOutput, len(out))
			}
			exact := o
			exact.MaxOutput = len(out)
			if out2, err := DecodeOptions(data, exact); err != nil || !bytes.Equal(out, out2) {
				t.Fatalf("cap = output size (%d): %v", len(out), err)
			}
			if len(out) > 0 {
				below := o
				below.MaxOutput = len(out) - 1
				if _, err := DecodeOptions(data, below); err == nil {
					t.Fatalf("accepted %d bytes with cap %d", len(out), below.MaxOutput)
				}
			}
			wide := exact
			wide.MaxWindow = 1 << 27
			if out3, err := DecodeOptions(data, wide); err != nil || !bytes.Equal(out, out3) {
				t.Fatalf("larger window changed the result: %v", err)
			}
		}, data, maxOut, maxWindow)
	})
}

func readVector(t testing.TB, name string) []byte {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestExternalCorpus decodes every *.zst in $ZSTD_CORPUS_DIR and compares
// it with the matching *.raw (name.raw for name.<anything>.zst). It is a
// development-time differential check against the reference encoder and
// is skipped unless the variable is set.
func TestExternalCorpus(t *testing.T) {
	dir := os.Getenv("ZSTD_CORPUS_DIR")
	if dir == "" {
		t.Skip("ZSTD_CORPUS_DIR not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.zst"))
	for _, f := range files {
		comp, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		base := filepath.Base(f)
		want, err := os.ReadFile(filepath.Join(dir, base[:strings.Index(base, ".")]+".raw"))
		if err != nil {
			continue
		}
		got, err := DecodeOptions(comp, Options{MaxOutput: 1 << 30, MaxWindow: 1 << 30})
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: %v (%d vs %d bytes)", base, err, len(got), len(want))
		}
	}
	t.Logf("%d files checked", len(files))
}
