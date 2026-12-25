package pdf

import (
	"bytes"
	"compress/zlib"
	"image/color"
	"io"
	"runtime"
	"testing"

	"browser/gfx"
	"browser/internal/geom"
)

// buildAmplifyingCIDCFF constructs a valid ~1 MiB CID-keyed CFF font whose
// FDArray has nFD Font DICTs all referencing the SAME ~1 MiB Local Subrs INDEX.
func buildAmplifyingCIDCFF(nFD, subrPayload int) []byte {
	hdr := []byte{1, 0, 4, 4}
	nameIx := writeCFFIndex([][]byte{[]byte("AmpFont")})
	strIx := writeCFFIndex(nil)
	gsubrIx := writeCFFIndex(nil)
	// 1 glyph (.notdef) charstring = endchar (14)
	csIx := writeCFFIndex([][]byte{{14}})
	// Charset: format 0 (empty for 1 glyph)
	charset := []byte{0}
	// FDSelect: format 3, 1 range [0..1) -> fd 0
	fdsel := []byte{3, 0, 1, 0, 0, 0, 0, 1}
	// Shared Private DICT + huge Local Subrs INDEX
	subrIx := writeCFFIndex([][]byte{make([]byte, subrPayload)})
	// Private DICT: op 19 (Subrs) offset = len(privDict) = 6 bytes (5-byte int + op 19)
	privDict := append(dictInt(6), 19)

	// Build layout with placeholder offsets first to compute exact offsets.
	buildTop := func(charsetOff, csOff, faOff, fdselOff int) []byte {
		var b []byte
		// ROS (12 30): Adobe(391? use 0,0,0 -> standard SIDs)
		b = append(b, dictInt(0)...)
		b = append(b, dictInt(0)...)
		b = append(b, dictInt(0)...)
		b = append(b, 12, 30)
		b = append(b, dictInt(charsetOff)...)
		b = append(b, 15)
		b = append(b, dictInt(csOff)...)
		b = append(b, 17)
		b = append(b, dictInt(faOff)...)
		b = append(b, 12, 36)
		b = append(b, dictInt(fdselOff)...)
		b = append(b, 12, 37)
		return b
	}
	buildFD := func(privOff int) []byte {
		var b []byte
		b = append(b, dictInt(len(privDict))...)
		b = append(b, dictInt(privOff)...)
		b = append(b, 18)
		return b
	}

	top0 := writeCFFIndex([][]byte{buildTop(0, 0, 0, 0)})
	fds0 := make([][]byte, nFD)
	for i := range fds0 {
		fds0[i] = buildFD(0)
	}
	fa0 := writeCFFIndex(fds0)

	pos := len(hdr) + len(nameIx) + len(top0) + len(strIx) + len(gsubrIx)
	charsetOff := pos
	pos += len(charset)
	fdselOff := pos
	pos += len(fdsel)
	csOff := pos
	pos += len(csIx)
	faOff := pos
	pos += len(fa0)
	privOff := pos

	top := writeCFFIndex([][]byte{buildTop(charsetOff, csOff, faOff, fdselOff)})
	fds := make([][]byte, nFD)
	for i := range fds {
		fds[i] = buildFD(privOff)
	}
	fa := writeCFFIndex(fds)

	var out []byte
	out = append(out, hdr...)
	out = append(out, nameIx...)
	out = append(out, top...)
	out = append(out, strIx...)
	out = append(out, gsubrIx...)
	out = append(out, charset...)
	out = append(out, fdsel...)
	out = append(out, csIx...)
	out = append(out, fa...)
	out = append(out, privDict...)
	out = append(out, subrIx...)
	return out
}

// PRT-1 [High]: SubsetCFF must not amplify a shared Private DICT/Local Subrs
// across 200 CID Font DICTs before enforcing maxFontProgram.
func TestSec4SubsetCFFSharedPrivateAmplification(t *testing.T) {
	cff := buildAmplifyingCIDCFF(200, 1<<20) // 1 MiB input -> 200 MiB if duplicated per FD
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	_, _ = SubsetCFF(cff, map[uint16]bool{0: true})
	runtime.ReadMemStats(&m2)
	allocMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
	t.Logf("SubsetCFF (200 FDs sharing 1 MiB Subrs) allocated %d MiB", allocMiB)
	if allocMiB > 96 {
		t.Errorf("SubsetCFF amplified shared Private DICT: allocated %d MiB (> 96 MiB)", allocMiB)
	}
}

// PRT-2 [High]: Off-page / repeated shadows in gfx/pdf must not allocate
// unbounded full-page rasters bypassing imageMem.
func TestSec4ShadowRasterBudgeted(t *testing.T) {
	var buf bytes.Buffer
	doc := New(&buf, Options{RasterDPI: 96})
	pg := doc.BeginPage(2000*0.75, 2000*0.75)
	c := pg.Canvas()
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	// 30 rects with off-page shadows (each full-page 2000x2000 raster = 16 MiB -> 480 MiB).
	c.SetShadow(gfx.Shadow{OffsetX: 50000, OffsetY: 0, Blur: 4, Color: color.NRGBA{0, 0, 0, 128}})
	for i := 0; i < 30; i++ {
		c.FillRect(geom.RectXYWH(10, 10, 20, 20), gfx.Solid{R: 255, A: 255})
	}
	_ = pg.End()
	_ = doc.Close()
	runtime.ReadMemStats(&m2)
	allocMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
	t.Logf("30 off-page shadows on 2000x2000 PDF page allocated %d MiB", allocMiB)
	if allocMiB > 64 {
		t.Errorf("off-page shadows allocated %d MiB (> 64 MiB)", allocMiB)
	}
}

// PRT-12: Page.Canvas() in vector mode must not allocate an unused full RGBA page buffer.
func TestSec4PageCanvasNoFullAlloc(t *testing.T) {
	var buf bytes.Buffer
	doc := New(&buf, Options{})
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	for i := 0; i < 10; i++ {
		pg := doc.BeginPage(2048*0.75, 2048*0.75)
		_ = pg.Canvas()
		_ = pg.End()
	}
	_ = doc.Close()
	runtime.ReadMemStats(&m2)
	allocMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
	t.Logf("10 2048x2048 vector pages allocated %d MiB", allocMiB)
	if allocMiB > 16 {
		t.Errorf("Page.Canvas() allocated %d MiB of unused RGBA buffers (> 16 MiB)", allocMiB)
	}
}

// Review finding #3a: standard A4/Letter pages must crop shadows tightly rather
// than allocating full-page 2x rasters that exhaust maxDocRasterPixels after 18 shadows.
func TestSec4A4ManyShadowsNotExhausted(t *testing.T) {
	var buf bytes.Buffer
	doc := New(&buf, Options{}) // default RasterDPI = 300 -> k = 2
	// Standard A4 page: 595.28 x 841.89 pt (794 x 1123 CSS px < 1<<20).
	pg := doc.BeginPage(595.28, 841.89)
	c := pg.Canvas()
	const nShadows = 30
	for i := 0; i < nShadows; i++ {
		c.SetShadow(gfx.Shadow{OffsetX: 2, OffsetY: 2, Blur: 4, Color: color.NRGBA{uint8(10 + i*7), 20, 40, 180}})
		x := float64(20 + (i%5)*140)
		y := float64(20 + (i/5)*140)
		c.FillRect(geom.RectXYWH(x, y, 20, 20), gfx.SolidRGBA(uint8(i+1), 50, 50, 255))
	}
	if err := pg.End(); err != nil {
		t.Fatalf("pg.End: %v", err)
	}
	if err := doc.Close(); err != nil {
		t.Fatalf("doc.Close: %v", err)
	}
	t.Logf("30 small shadows on A4 used rasterPixels=%d (cap=%d)", doc.rasterPixels, maxDocRasterPixels)
	if doc.rasterPixels > maxDocRasterPixels/8 {
		t.Errorf("A4 shadows were not cropped: rasterPixels=%d (> %d)", doc.rasterPixels, maxDocRasterPixels/8)
	}
	// Verify every shadow emitted an RGB image XObject (none dropped).
	if got := bytes.Count(buf.Bytes(), []byte("/ColorSpace/DeviceRGB")); got < nShadows {
		t.Errorf("emitted only %d RGB shadow XObjects for %d shadowed elements (shadows dropped)", got, nShadows)
	}
}

// Review finding #3b: cropped shadows with large negative OffsetX must shift
// the foreground shape past shapeBounds.Max.X so the shape never paints into the shadow bitmap.
func TestSec4ShadowNegativeOffsetXNoForeground(t *testing.T) {
	var buf bytes.Buffer
	doc := New(&buf, Options{RasterDPI: 96})
	pg := doc.BeginPage(2000*0.75, 2000*0.75)
	c := pg.Canvas()
	// Red foreground rect at x=[1050,1150], pure blue shadow shifted left by -1050 to x=[0,100].
	c.SetShadow(gfx.Shadow{OffsetX: -1050, OffsetY: 0, Blur: 0, Color: color.NRGBA{0, 0, 255, 255}})
	c.FillRect(geom.RectXYWH(1050, 100, 100, 100), gfx.SolidRGBA(255, 0, 0, 255))
	if err := pg.End(); err != nil {
		t.Fatalf("pg.End: %v", err)
	}
	if err := doc.Close(); err != nil {
		t.Fatalf("doc.Close: %v", err)
	}
	// Find the RGB image XObject stream (the shadow bitmap, not its /DeviceGray SMask).
	pdfBytes := buf.Bytes()
	idx := bytes.Index(pdfBytes, []byte("/Subtype/Image"))
	foundRGB := false
	for idx >= 0 {
		endObj := bytes.Index(pdfBytes[idx:], []byte("endobj"))
		if endObj < 0 {
			break
		}
		chunk := pdfBytes[idx : idx+endObj]
		if bytes.Contains(chunk, []byte("/ColorSpace/DeviceRGB")) {
			foundRGB = true
			sStart := bytes.Index(chunk, []byte("stream\n"))
			sEnd := bytes.Index(chunk, []byte("\nendstream"))
			if sStart < 0 || sEnd < 0 || sEnd <= sStart+7 {
				t.Fatalf("malformed image stream")
			}
			zr, err := zlib.NewReader(bytes.NewReader(chunk[sStart+7 : sEnd]))
			if err != nil {
				t.Fatalf("zlib.NewReader: %v", err)
			}
			rgb, err := io.ReadAll(zr)
			zr.Close()
			if err != nil {
				t.Fatalf("zlib read: %v", err)
			}
			redPix, bluePix := 0, 0
			for i := 0; i+2 < len(rgb); i += 3 {
				if rgb[i] > 10 {
					redPix++
				}
				if rgb[i+2] > 200 {
					bluePix++
				}
			}
			if bluePix == 0 {
				t.Errorf("shadow bitmap has no blue shadow pixels")
			}
			if redPix > 0 {
				t.Errorf("foreground red shape leaked into negative-OffsetX shadow bitmap (%d red pixels)", redPix)
			}
		}
		next := bytes.Index(pdfBytes[idx+14:], []byte("/Subtype/Image"))
		if next < 0 {
			break
		}
		idx = idx + 14 + next
	}
	if !foundRGB {
		t.Fatalf("no RGB shadow image XObject found in generated PDF")
	}
}
