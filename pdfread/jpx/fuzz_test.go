package jpx

import (
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

func FuzzDecode(f *testing.F) {
	files, _ := filepath.Glob("testdata/*.j*")
	for _, fn := range files {
		if b, err := os.ReadFile(fn); err == nil && len(b) < 4096 {
			f.Add(b)
		}
	}
	rng := rand.New(rand.NewSource(11))
	for i, st := range []int{0, cbBypass | cbTermAll, cbReset | cbVSC | cbSegSym, cbBypass} {
		p := newParams(rng, 17+i, 13, 1+i%3, 8, true)
		p.style = st
		p.layers = 1 + i
		p.xcb, p.ycb = 3, 3
		p.levels = 2
		switch i {
		case 1:
			p.sop, p.eph, p.tw, p.th = true, true, 8, 8
		case 2:
			p.ppt, p.precincts, p.order = true, []uint8{0x22, 0x22, 0x33}, progRLCP
		case 3:
			p.ppm, p.roi = true, 5
			p.roiMask = func(c, x, y int) bool { return x < y }
		}
		if cs, err := encode(p); err == nil {
			f.Add(cs)
			if i == 1 {
				f.Add(wrapJP2(cs, 18, 13, 2, jp2Opts{enumCS: ecsSYCC, cdef: []byte{0, 2, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1}}))
			}
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		w, h, n, err := DecodeConfig(data)
		img, err2 := Decode(data, Options{MaxPixels: 1 << 18})
		if err2 != nil {
			return
		}
		if err != nil {
			t.Fatalf("DecodeConfig failed (%v) but Decode succeeded", err)
		}
		if img.Width != w || img.Height != h || len(img.Data) != img.Width*img.Height*img.NumComps || img.NumComps != n {
			t.Fatalf("inconsistent image %dx%dx%d (config %dx%dx%d), %d bytes", img.Width, img.Height, img.NumComps, w, h, n, len(img.Data))
		}
		Decode(data, Options{MaxPixels: 1 << 18, Reduce: 1})
	})
}
