package jpx

import (
	"math/rand"
	"runtime"
	"testing"
)

// TestNarrowTallDWTAlloc: a 1-pixel-wide, very tall image used to make
// the inverse DWT allocate a vertical strip buffer dwtStrip (32) columns
// wide for every row: 32× amplification over the image (1×65329 took
// 17 MiB under MaxPixels 131072; 1×64M would take 8 GiB within the
// default MaxPixels). The strip stride now follows the band width.
func TestNarrowTallDWTAlloc(t *testing.T) {
	const h = 1 << 18
	rng := rand.New(rand.NewSource(7))
	p := &encParams{x1: 1, y1: h, levels: 3}
	p.comps = []encComp{randComp(rng, 1, h, 8, false, true)}
	cs := roundTrip(t, "1xN", p)
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	if _, err := Decode(cs, Options{}); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&m1)
	// image buffers: a few int32/byte planes of h samples (~1 MiB each);
	// the old strip buffer alone was 32·4·h = 32 MiB
	if d := m1.TotalAlloc - m0.TotalAlloc; d > 12<<20 {
		t.Errorf("decoding a 1x%d image allocated %d MiB", h, d>>20)
	}
}
