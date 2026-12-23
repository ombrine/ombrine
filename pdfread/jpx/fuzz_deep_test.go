package jpx

import (
	"runtime/metrics"
	"strings"
	"testing"
	"time"
)

func jpxHeapAllocs() uint64 {
	var s [1]metrics.Sample
	s[0].Name = "/gc/heap/allocs:bytes"
	metrics.Read(s[:])
	return s[0].Value.Uint64()
}

type jpxCursor struct{ b []byte }

func (c *jpxCursor) u8() byte {
	if len(c.b) == 0 {
		return 0
	}
	v := c.b[0]
	c.b = c.b[1:]
	return v
}

func (c *jpxCursor) u16() uint16 { return uint16(c.u8())<<8 | uint16(c.u8()) }

func (c *jpxCursor) take(maxLen int) []byte {
	n := int(c.u8())
	if n > maxLen {
		n = maxLen
	}
	if n > len(c.b) {
		n = len(c.b)
	}
	out := c.b[:n]
	c.b = c.b[n:]
	return out
}

func checkJPXErr(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), "internal error") {
		t.Fatalf("%s recovered panic: %v", what, err)
	}
}

// buildStructuredJPX builds a valid-header J2K codestream (optionally wrapped
// in JP2 boxes with colr/pclr/cmap/cdef) from fuzz bytes, exploring extreme
// aspect ratios (1xN, Nx1), subsampling, multi-tile, COC/QCC/RGN/POC/PPT/PPM,
// and reversible/irreversible transforms.
func buildStructuredJPX(raw []byte) []byte {
	c := &jpxCursor{b: raw}
	flags := c.u8()
	geomMode := c.u8() % 5

	var w, h int
	switch geomMode {
	case 0:
		w = int(c.u8()%64) + 1
		h = int(c.u8()%64) + 1
	case 1:
		// Very thin & tall: stresses vertical DWT strip buffers
		w = int(c.u8()%4) + 1
		h = int(c.u16()) + 1
	case 2:
		// Very wide & short
		w = int(c.u16()) + 1
		h = int(c.u8()%4) + 1
	case 3:
		w = int(c.u16()%512) + 1
		h = int(c.u16()%512) + 1
	default:
		w = int(c.u8()%16) + 1
		h = int(c.u8()%16) + 1
	}

	x0 := int(c.u8() % 16)
	y0 := int(c.u8() % 16)
	x1, y1 := x0+w, y0+h
	tw := max(1, int(c.u8()%64)+1)
	th := max(1, int(c.u8()%64)+1)
	if geomMode == 1 || geomMode == 2 {
		tw, th = w, h // single tile so DWT runs on full strip
	}
	tx0 := max(0, x0-int(c.u8()%4))
	ty0 := max(0, y0-int(c.u8()%4))
	if tx0+tw <= x0 {
		tw = x0 - tx0 + 1
	}
	if ty0+th <= y0 {
		th = y0 - ty0 + 1
	}
	nc := int(c.u8()%4) + 1

	// SOC + SIZ
	var cs []byte
	cs = put16(cs, mSOC)
	var siz []byte
	siz = put16(siz, 0) // Rsiz
	siz = put32(siz, x1)
	siz = put32(siz, y1)
	siz = put32(siz, x0)
	siz = put32(siz, y0)
	siz = put32(siz, tw)
	siz = put32(siz, th)
	siz = put32(siz, tx0)
	siz = put32(siz, ty0)
	siz = put16(siz, nc)
	for i := 0; i < nc; i++ {
		prec := int(c.u8()%16) + 1 // 1..16 bits
		signed := (c.u8() & 1) << 7
		dx := byte(c.u8()%2 + 1)
		dy := byte(c.u8()%2 + 1)
		if geomMode == 1 || geomMode == 2 {
			dx, dy = 1, 1
		}
		siz = append(siz, byte(prec-1)|signed, dx, dy)
	}
	cs = marker(cs, mSIZ, siz)

	// COD
	levels := int(c.u8() % 6)
	if geomMode == 1 && levels == 0 {
		levels = 1 // ensure DWT executes
	}
	order := c.u8() % 5
	layers := int(c.u8()%3) + 1
	mct := byte(0)
	if nc >= 3 && flags&1 != 0 {
		mct = 1
	}
	scod := byte(0)
	if flags&2 != 0 {
		scod |= 1 // user precincts
	}
	if flags&4 != 0 {
		scod |= 2 // SOP
	}
	if flags&8 != 0 {
		scod |= 4 // EPH
	}
	xcb := c.u8() % 5 // +2 => 2..6
	ycb := c.u8() % 5
	cbStyle := c.u8() & 0x3f // valid Part-1 flags (no HT bit 0x40)
	wavelet := c.u8() % 2    // 0 = 9/7 irrev, 1 = 5/3 rev

	var cod []byte
	cod = append(cod, scod, order)
	cod = put16(cod, layers)
	cod = append(cod, mct, byte(levels), xcb, ycb, cbStyle, wavelet)
	if scod&1 != 0 {
		for r := 0; r <= levels; r++ {
			cod = append(cod, c.u8()|0x11)
		}
	}
	cs = marker(cs, mCOD, cod)

	// QCD
	qstyle := c.u8() % 3
	guard := (c.u8() & 7) << 5
	var qcd []byte
	qcd = append(qcd, guard|qstyle)
	nbands := 1 + 3*levels
	if qstyle == 0 {
		for i := 0; i < nbands; i++ {
			qcd = append(qcd, (c.u8()%24+4)<<3)
		}
	} else {
		cnt := nbands
		if qstyle == 1 {
			cnt = 1
		}
		for i := 0; i < cnt; i++ {
			exp := int(c.u8()%24) + 4
			mant := int(c.u16() & 0x7ff)
			qcd = put16(qcd, exp<<11|mant)
		}
	}
	cs = marker(cs, mQCD, qcd)

	// Optional RGN
	if flags&16 != 0 {
		cs = marker(cs, mRGN, []byte{c.u8() % byte(nc), 0, c.u8() % 16})
	}
	// Optional POC
	if flags&32 != 0 {
		poc := []byte{
			c.u8() % byte(levels+1),
			c.u8() % byte(nc),
			0, byte(layers),
			byte(levels + 1),
			byte(nc),
			c.u8() % 5,
		}
		cs = marker(cs, mPOC, poc)
	}
	// Optional PPM
	usePPM := flags&64 != 0
	if usePPM {
		pktHdr := c.take(64)
		var ppm []byte
		ppm = append(ppm, 0) // Zppm
		ppm = put32(ppm, len(pktHdr))
		ppm = append(ppm, pktHdr...)
		cs = marker(cs, mPPM, ppm)
	}

	// Tile-part 0 (and optionally 1)
	nTiles := int(c.u8()%2) + 1
	for ti := 0; ti < nTiles; ti++ {
		var thdr []byte
		if !usePPM && c.u8()&1 != 0 {
			ppt := append([]byte{0}, c.take(48)...)
			thdr = marker(thdr, mPPT, ppt)
		}
		body := c.take(128)
		psot := 12 + len(thdr) + 2 + len(body)
		var sot []byte
		sot = put16(sot, ti)
		sot = put32(sot, psot)
		sot = append(sot, 0, 1)
		cs = marker(cs, mSOT, sot)
		cs = append(cs, thdr...)
		cs = put16(cs, mSOD)
		cs = append(cs, body...)
	}
	cs = put16(cs, mEOC)

	// Optionally wrap in JP2 boxes
	if flags&128 != 0 {
		ecsList := []int{ecsSRGB, ecsGray, ecsSYCC, ecsCMYK, ecsYCCK, ecsLab}
		opts := jp2Opts{enumCS: ecsList[int(c.u8())%len(ecsList)]}
		if c.u8()&1 != 0 && nc == 1 {
			// Add palette + cmap
			ne := 4
			npc := 3
			pclr := []byte{0, byte(ne), byte(npc), 7, 7, 7}
			for i := 0; i < ne*npc; i++ {
				pclr = append(pclr, c.u8())
			}
			opts.pclr = pclr
			opts.cmap = []byte{0, 0, 1, 0, 0, 0, 1, 1, 0, 0, 1, 2}
		}
		if c.u8()&2 != 0 && nc >= 2 {
			// cdef with alpha
			opts.cdef = []byte{0, 2, 0, 0, 0, 0, 0, 1, 0, 1, 0, 1, 0, 0}
		}
		return wrapJP2(cs, w, h, nc, opts)
	}
	return cs
}

// FuzzJPXStructured generates structured J2K/JP2 images (including extreme
// aspect ratios, subsampling, multi-tile, JP2 boxes, and Reduce levels) and
// asserts no recovered panics, DecodeConfig/Decode consistency, strict
// MaxPixels bounds, and bounded heap allocations.
func FuzzJPXStructured(f *testing.F) {
	f.Add([]byte{0x01, 0, 16, 16, 0, 0, 16, 16, 0, 0, 2, 7, 0, 0, 0, 7, 0, 0, 0, 7, 0, 0, 0, 2, 0, 0, 0, 0, 0, 1})
	f.Add([]byte{0x00, 1, 0, 0xff, 0xff, 0, 0, 1, 1, 0, 0, 0, 7, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 1}) // 1x65536 thin tall DWT test
	f.Add([]byte{0xff, 3, 0, 32, 0, 32, 2, 3, 16, 16, 1, 1, 3, 11, 1, 1, 1, 7, 0, 0, 0, 7, 0, 0, 0, 7, 0, 0, 0, 3, 2, 1})

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 2048 {
			return
		}
		data := buildStructuredJPX(raw)
		const maxPix = 1 << 17 // 131072 pixels

		start := time.Now()
		before := jpxHeapAllocs()

		cw, ch, cn, errCfg := DecodeConfig(data)
		checkJPXErr(t, "DecodeConfig", errCfg)

		img, err := Decode(data, Options{MaxPixels: maxPix, Reduce: 0})
		checkJPXErr(t, "Decode(Reduce=0)", err)
		if err == nil {
			if errCfg != nil {
				t.Fatalf("DecodeConfig failed (%v) but Decode succeeded", errCfg)
			}
			if img.Width != cw || img.Height != ch || img.NumComps != cn {
				t.Fatalf("config %dx%dx%d != decoded %dx%dx%d", cw, ch, cn, img.Width, img.Height, img.NumComps)
			}
			if int64(img.Width)*int64(img.Height) > maxPix {
				t.Fatalf("decoded %dx%d exceeds MaxPixels %d", img.Width, img.Height, maxPix)
			}
			if len(img.Data) != img.Width*img.Height*img.NumComps {
				t.Fatalf("data len %d != %dx%dx%d", len(img.Data), img.Width, img.Height, img.NumComps)
			}
			if img.AlphaComp < -1 || img.AlphaComp >= img.NumComps {
				t.Fatalf("AlphaComp %d out of range for %d comps", img.AlphaComp, img.NumComps)
			}
		}

		// Also exercise Reduce > 0
		for _, red := range []int{1, 3} {
			imgR, errR := Decode(data, Options{MaxPixels: maxPix, Reduce: red})
			checkJPXErr(t, "Decode(Reduce)", errR)
			if errR == nil {
				if int64(imgR.Width)*int64(imgR.Height) > maxPix {
					t.Fatalf("reduced decoded %dx%d exceeds MaxPixels %d", imgR.Width, imgR.Height, maxPix)
				}
				if len(imgR.Data) != imgR.Width*imgR.Height*imgR.NumComps {
					t.Fatalf("reduced data len %d != %dx%dx%d", len(imgR.Data), imgR.Width, imgR.Height, imgR.NumComps)
				}
			}
		}

		allocDelta := jpxHeapAllocs() - before
		if allocDelta > 16<<20 {
			t.Fatalf("excessive allocation %d bytes for MaxPixels=%d (cfg %dx%dx%d)", allocDelta, maxPix, cw, ch, cn)
		}
		if el := time.Since(start); el > 2*time.Second {
			t.Fatalf("slow JPX input: %v", el)
		}
	})
}
