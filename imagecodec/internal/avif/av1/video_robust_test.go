package av1

import (
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// TestVideoCorruptVectors decodes damaged copies of the conformance
// vectors in $AV1_VECTORS (random byte flips, truncations and dropped
// temporal units in the inter frames): nothing may panic or hang, and
// every returned frame must be well formed. AV1_CORRUPT_ROUNDS sets the
// number of damaged copies per vector (default 4).
func TestVideoCorruptVectors(t *testing.T) {
	dir := os.Getenv("AV1_VECTORS")
	if dir == "" {
		t.Skip("AV1_VECTORS not set")
	}
	rounds := 4
	if s := os.Getenv("AV1_CORRUPT_ROUNDS"); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			rounds = n
		}
	}
	rng := rand.New(rand.NewSource(1))
	for _, name := range videoVectorNames(t, dir) {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		tus, err := readIVF(data)
		if err != nil || len(tus) == 0 {
			continue
		}
		for round := 0; round < rounds; round++ {
			bad := make([][]byte, 0, len(tus))
			for i, tu := range tus {
				tu = append([]byte(nil), tu...)
				if i > 0 && len(tu) > 0 {
					switch rng.Intn(8) {
					case 0, 1, 2:
						for k := 0; k < 1+rng.Intn(4); k++ {
							tu[rng.Intn(len(tu))] ^= byte(1 << rng.Intn(8))
						}
					case 3:
						tu = tu[:rng.Intn(len(tu))]
					case 4:
						continue // drop the unit
					case 5:
						tu[rng.Intn(len(tu))] = byte(rng.Intn(256))
					}
				}
				bad = append(bad, tu)
			}
			threads := 1 + round%3
			func() {
				defer watchdog(data).Stop()
				v := NewVideoDecoder(VideoOptions{Threads: threads})
				defer v.Close()
				for i, tu := range bad {
					frs, _ := v.Decode(tu)
					for _, fr := range frs {
						checkFrameLayout(t, fr)
						fr.Release()
					}
					if round == 3 && i == len(bad)/2 {
						v.Reset()
					}
				}
			}()
		}
	}
}

// checkFrameLayout checks that fr's planes cover its size.
func checkFrameLayout(t *testing.T, fr *Frame) {
	t.Helper()
	if fr.Width <= 0 || fr.Height <= 0 {
		t.Fatalf("bad frame size %dx%d", fr.Width, fr.Height)
	}
	np := 3
	if fr.Mono {
		np = 1
	}
	for p := 0; p < np; p++ {
		w, h := fr.PlaneWidth(p), fr.PlaneHeight(p)
		if fr.Stride[p] < w || len(fr.Planes[p]) < (h-1)*fr.Stride[p]+w {
			t.Fatalf("plane %d too small: %d < %dx%d stride %d", p, len(fr.Planes[p]), w, h, fr.Stride[p])
		}
	}
}
