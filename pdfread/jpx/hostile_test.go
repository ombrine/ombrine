package jpx

import (
	"math/rand"
	"runtime"
	"testing"
	"time"
)

// hostileStream builds a codestream with the given geometry and random
// tile data.
func hostileStream(rng *rand.Rand, w, h, tw, th, nc, levels int, xcb, ycb uint, layers, order int, precincts []byte, tileBytes int) []byte {
	var b []byte
	b = put16(b, mSOC)
	s := put16(nil, 0)
	for _, v := range []int{w, h, 0, 0, tw, th, 0, 0} {
		s = put32(s, v)
	}
	s = put16(s, nc)
	for c := 0; c < nc; c++ {
		s = append(s, 7, 1, 1)
	}
	b = marker(b, mSIZ, s)
	scod := byte(0)
	if precincts != nil {
		scod = 1
	}
	cod := []byte{scod, byte(order)}
	cod = put16(cod, layers)
	cod = append(cod, 0, byte(levels), byte(xcb-2), byte(ycb-2), 0, 1)
	cod = append(cod, precincts...)
	b = marker(b, mCOD, cod)
	b = marker(b, mQCD, qcdBody(levels, 9))
	ntx, nty := (w+tw-1)/tw, (h+th-1)/th
	for t := 0; t < ntx*nty; t++ {
		data := make([]byte, tileBytes)
		for i := range data {
			data[i] = byte(rng.Intn(256))
			if data[i] == 0xff {
				data[i] = 0xfe
			}
		}
		b = put16(b, mSOT)
		b = put16(b, 10)
		b = put16(b, t)
		b = put32(b, 14+len(data))
		b = append(b, 0, 1)
		b = put16(b, mSOD)
		b = append(b, data...)
	}
	return put16(b, mEOC)
}

func TestHostileHeaders(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	rng := rand.New(rand.NewSource(12))
	pp := func(n int, v byte) []byte {
		p := make([]byte, n)
		for i := range p {
			p[i] = v
		}
		return p
	}
	cases := []struct {
		name string
		data []byte
	}{
		{"huge image, 4x4 blocks, one precinct", hostileStream(rng, 4096, 4096, 4096, 4096, 1, 5, 2, 2, 1, 0, nil, 4096)},
		{"65535 layers", hostileStream(rng, 2048, 2048, 2048, 2048, 3, 5, 2, 2, 65535, 0, nil, 20000)},
		{"tiny precincts RPCL", hostileStream(rng, 2048, 2048, 2048, 2048, 2, 5, 2, 2, 50, progRPCL, append([]byte{0}, pp(5, 0x11)...), 20000)},
		{"tiny precincts PCRL", hostileStream(rng, 2048, 2048, 2048, 2048, 2, 5, 2, 2, 50, progPCRL, append([]byte{0}, pp(5, 0x11)...), 20000)},
		{"many tiles", hostileStream(rng, 2560, 1600, 10, 10, 3, 3, 2, 2, 100, progCPRL, nil, 16)},
		{"many comps and levels", hostileStream(rng, 300, 300, 30, 30, 150, 32, 2, 2, 1000, progLRCP, nil, 40)},
	}
	for _, c := range cases {
		var ms0, ms1 runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&ms0)
		start := time.Now()
		img, err := Decode(c.data, Options{MaxPixels: 1 << 24})
		el := time.Since(start)
		runtime.ReadMemStats(&ms1)
		alloc := (ms1.TotalAlloc - ms0.TotalAlloc) >> 20
		if img != nil {
			t.Logf("%s: %d bytes in, %v, %d MiB allocated, %dx%dx%d, err %v", c.name, len(c.data), el, alloc, img.Width, img.Height, img.NumComps, err)
		} else {
			t.Logf("%s: %d bytes in, %v, %d MiB allocated, err %v", c.name, len(c.data), el, alloc, err)
		}
		if el > 10*time.Second || alloc > 1500 {
			t.Errorf("%s: too expensive", c.name)
		}
	}
}
