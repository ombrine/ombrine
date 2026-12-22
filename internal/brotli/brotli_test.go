package brotli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/internal/fuzzcheck"
)

func loadVectors(t testing.TB) map[string][]byte {
	files, err := filepath.Glob("testdata/*.br")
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

func rawFor(t testing.TB, brPath string) []byte {
	base := filepath.Base(brPath)
	name := base[:strings.Index(base, ".")]
	b, err := os.ReadFile(filepath.Join("testdata", name+".raw"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestVectors(t *testing.T) {
	for path, comp := range loadVectors(t) {
		want := rawFor(t, path)
		got, err := Decode(comp, 1<<24)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: mismatch (got %d bytes, want %d)", path, len(got), len(want))
		}
	}
}

func TestTruncated(t *testing.T) {
	for path, comp := range loadVectors(t) {
		if len(comp) < 4 {
			continue
		}
		for _, cut := range []int{1, len(comp) / 2, len(comp) - 1} {
			if _, err := Decode(comp[:cut], 1<<24); err == nil {
				// A prefix can only succeed if it still decodes to the full output,
				// which cannot happen for a strict prefix of a minimal stream
				// except when the cut lands in trailing padding.
				got, _ := Decode(comp[:cut], 1<<24)
				if !bytes.Equal(got, rawFor(t, path)) {
					t.Errorf("%s cut %d: expected error", path, cut)
				}
			}
		}
	}
}

func TestMaxSize(t *testing.T) {
	for path, comp := range loadVectors(t) {
		want := rawFor(t, path)
		if len(want) < 2 {
			continue
		}
		_, err := Decode(comp, len(want)-1)
		if !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s: got %v, want ErrTooLarge", path, err)
		}
		if _, err := Decode(comp, len(want)); err != nil {
			t.Errorf("%s: exact limit: %v", path, err)
		}
	}
}

func TestDictionaryTransforms(t *testing.T) {
	if len(transforms) != 121 {
		t.Fatal("transform count")
	}
	// "time" is dictionary word 0 of length 4.
	w := dictionary[dictOffsets[4] : dictOffsets[4]+4]
	if string(w) != "time" {
		t.Fatalf("first word %q", w)
	}
	got := applyTransform(nil, w, &transforms[44]) // UppercaseAll
	if string(got) != "TIME" {
		t.Fatalf("uppercase all: %q", got)
	}
	got = applyTransform(nil, w, &transforms[5]) // "" ident " the "
	if string(got) != "time the " {
		t.Fatalf("got %q", got)
	}
}

func TestGarbage(t *testing.T) {
	inputs := [][]byte{nil, {0xff}, {0x00}, bytes.Repeat([]byte{0xff}, 100), bytes.Repeat([]byte{0x5a}, 1000)}
	for _, in := range inputs {
		Decode(in, 1<<20) // must not panic or hang
	}
}

func FuzzDecode(f *testing.F) {
	for _, comp := range loadVectors(f) {
		if len(comp) <= 64<<10 {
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

// FuzzDecodeLimit checks that maxSize is honoured exactly: a stream that
// decodes under a cap decodes to the same bytes with the cap set to its
// output size, and fails one byte below it.
func FuzzDecodeLimit(f *testing.F) {
	for _, comp := range loadVectors(f) {
		if len(comp) <= 16<<10 {
			f.Add(comp, uint32(1<<20))
		}
	}
	for _, comp := range loadVectors(f) {
		if len(comp) <= 512 {
			f.Add(comp, uint32(len(comp)))
		}
	}
	f.Fuzz(func(t *testing.T, data []byte, maxSize uint32) {
		fuzzcheck.Run(t, func() {
			max := int(maxSize % (1<<20 + 1))
			out, err := Decode(data, max)
			if err != nil {
				if strings.Contains(err.Error(), "internal:") {
					t.Fatalf("recovered panic: %v", err)
				}
				return
			}
			if len(out) > max {
				t.Fatalf("cap %d exceeded: %d", max, len(out))
			}
			if out2, err := Decode(data, len(out)); err != nil || !bytes.Equal(out, out2) {
				t.Fatalf("cap = output size (%d): %v", len(out), err)
			}
			if len(out) > 0 {
				if _, err := Decode(data, len(out)-1); err == nil {
					t.Fatalf("accepted %d bytes with cap %d", len(out), len(out)-1)
				}
			}
		}, data, maxSize)
	})
}
