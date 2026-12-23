package jpx

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestTestdata compares against reference decodes of the samples in
// testdata. The samples were generated for this package from synthetic
// images with Pillow 11.1 / OpenJPEG 2.5.3 (encoder options in the names:
// tiles and offsets, precincts, progression orders, layers, 16-bit, alpha,
// raw codestream); the .ref files are OpenJPEG's decodes as raw samples
// (16-bit little-endian for mode I;16), at the reduction in meta.json.
// Lossless files must match exactly, lossy ones within rounding.
func TestTestdata(t *testing.T) { compareDir(t, "testdata") }

// TestRefDir runs the same comparison on a development directory
// (JPX_REFDIR) with more samples.
func TestRefDir(t *testing.T) {
	dir := os.Getenv("JPX_REFDIR")
	if dir == "" {
		t.Skip("JPX_REFDIR not set")
	}
	compareDir(t, dir)
}

func compareDir(t *testing.T, dir string) {
	mb, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]struct {
		Mode   string
		W, H   int
		Reduce int
		Lossy  bool
	}
	if err := json.Unmarshal(mb, &meta); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(meta))
	for n := range meta {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		m := meta[name]
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			base := name[:len(name)-len(filepath.Ext(name))]
			ref, err := os.ReadFile(filepath.Join(dir, base+".ref"))
			if err != nil {
				t.Fatal(err)
			}
			img, err := Decode(data, Options{Reduce: m.Reduce})
			if err != nil {
				t.Fatal(err)
			}
			if img.Width != m.W || img.Height != m.H {
				t.Fatalf("size %dx%d, want %dx%d", img.Width, img.Height, m.W, m.H)
			}
			var want []byte
			switch m.Mode {
			case "I;16":
				want = make([]byte, len(ref)/2)
				for i := range want {
					want[i] = ref[2*i+1]
				}
			default:
				want = ref
			}
			if len(want) != len(img.Data) {
				t.Fatalf("len %d, want %d (comps %d, mode %s)", len(img.Data), len(want), img.NumComps, m.Mode)
			}
			maxd, sum, ndiff := 0, 0, 0
			for i := range want {
				d := int(want[i]) - int(img.Data[i])
				if d < 0 {
					d = -d
				}
				if d > 0 {
					ndiff++
				}
				sum += d
				maxd = max(maxd, d)
			}
			t.Logf("%s: %dx%d comps=%d cs=%v alpha=%d maxdiff=%d mean=%.4f ndiff=%d", name, img.Width, img.Height, img.NumComps, img.ColorSpace, img.AlphaComp, maxd, float64(sum)/float64(len(want)), ndiff)
			if maxd > 2 || !m.Lossy && maxd > 0 {
				t.Errorf("maxdiff %d (lossy %v)", maxd, m.Lossy)
			}
		})
	}
}

// TestCorpusTiming decodes every file of a Go fuzz corpus directory
// (JPX_CORPUS, dev-only) and reports slow inputs.
func TestCorpusTiming(t *testing.T) {
	dir := os.Getenv("JPX_CORPUS")
	if dir == "" {
		t.Skip("JPX_CORPUS not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	for _, fn := range files {
		b, err := os.ReadFile(fn)
		if err != nil {
			continue
		}
		data := b
		if s := string(b); strings.HasPrefix(s, "go test fuzz v1\n") {
			line := strings.TrimSpace(strings.SplitN(s, "\n", 2)[1])
			line = strings.TrimSuffix(strings.TrimPrefix(line, "[]byte("), ")")
			u, err := strconv.Unquote(line)
			if err != nil {
				t.Errorf("%s: %v", fn, err)
				continue
			}
			data = []byte(u)
		}
		start := time.Now()
		img, err := Decode(data, Options{MaxPixels: 1 << 20})
		el := time.Since(start)
		if el > 50*time.Millisecond || testing.Verbose() {
			sz := ""
			if img != nil {
				sz = fmt.Sprintf("%dx%dx%d", img.Width, img.Height, img.NumComps)
			}
			t.Logf("%s: %v %s err=%v", filepath.Base(fn), el, sz, err)
		}
	}
}
