package ipp

import (
	"bufio"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"math"
)

// PWG Raster (PWG 5102.4) writer, the document format every IPP
// Everywhere printer takes: the "RaS2" sync word, then per page a
// 1796-byte big-endian header and the page bitmap compressed line by
// line (a line repeat count, then PackBits-like runs of whole pixels).

// FormatPWGRaster is the PWG Raster MIME type.
const FormatPWGRaster = "image/pwg-raster"

const (
	pwgHeaderLen = 1796
	pwgMaxWidth  = 1 << 15
	pwgMaxHeight = 1 << 15
	csSGray      = 18
	csSRGB       = 19
)

// Header field offsets (the cups_page_header2_t layout PWG 5102.4 uses).
const (
	offPwgRaster       = 0
	offMediaType       = 128
	offDuplex          = 272
	offHWResolution    = 276
	offNumCopies       = 340
	offPageSize        = 352
	offTumble          = 368
	offWidth           = 372
	offHeight          = 376
	offBitsPerColor    = 384
	offBitsPerPixel    = 388
	offBytesPerLine    = 392
	offColorOrder      = 396
	offColorSpace      = 400
	offNumColors       = 420
	offTotalPageCount  = 452
	offCrossFeed       = 456
	offFeed            = 460
	offImageBoxLeft    = 464
	offImageBoxTop     = 468
	offImageBoxRight   = 472
	offImageBoxBottom  = 476
	offPrintQuality    = 484
	offRenderingIntent = 1668
	offPageSizeName    = 1732
)

// PWGPage describes one page of a PWG Raster document.
type PWGPage struct {
	DPI        int     // square resolution of the bitmap
	Color      bool    // sRGB 24 bit; false: sGray 8 bit
	WPt, HPt   float64 // page size in points (0: from the bitmap and DPI)
	MediaName  string  // PWG media name (PageSizeName), optional
	Duplex     bool
	Tumble     bool // two-sided-short-edge
	TotalPages int  // 0: unknown
	Quality    string
	// Back marks the back side of a duplex sheet: it is transformed as
	// the printer's pwg-raster-document-sheet-back asks (see BackSide).
	Back      bool
	SheetBack string
}

// BackTransform returns the cross-feed and feed transforms (1 or -1) a
// back side needs for sheetBack, as libcups' cupsRasterInitHeader does.
func BackTransform(sheetBack string, tumble bool) (crossFeed, feed int) {
	crossFeed, feed = 1, 1
	switch sheetBack {
	case "flipped":
		if tumble {
			crossFeed = -1
		} else {
			feed = -1
		}
	case "manual-tumble":
		if tumble {
			crossFeed, feed = -1, -1
		}
	case "rotated":
		if !tumble {
			crossFeed, feed = -1, -1
		}
	}
	return
}

// PWGWriter writes a PWG Raster document page by page.
type PWGWriter struct {
	w       *bufio.Writer
	started bool
	err     error
	line    []byte // current line, packed pixels
	prev    []byte
	out     []byte
}

// NewPWGWriter returns a writer of a PWG Raster stream to w.
func NewPWGWriter(w io.Writer) *PWGWriter {
	return &PWGWriter{w: bufio.NewWriterSize(w, 64<<10)}
}

// Flush writes any buffered data.
func (pw *PWGWriter) Flush() error {
	if pw.err != nil {
		return pw.err
	}
	if !pw.started {
		pw.started = true
		pw.w.WriteString("RaS2")
	}
	pw.err = pw.w.Flush()
	return pw.err
}

func putStr(h []byte, off int, s string) {
	if len(s) > 63 {
		s = s[:63]
	}
	copy(h[off:off+63], s)
}

func pwgHeader(img *image.RGBA, pg PWGPage, crossFeed, feed int) []byte {
	h := make([]byte, pwgHeaderLen)
	be := binary.BigEndian
	w, ht := img.Rect.Dx(), img.Rect.Dy()
	putStr(h, offPwgRaster, "PwgRaster")
	putStr(h, offRenderingIntent, "perceptual")
	if validKeyword(pg.MediaName) {
		putStr(h, offPageSizeName, pg.MediaName)
	}
	putU := func(off int, v uint32) { be.PutUint32(h[off:], v) }
	if pg.Duplex {
		putU(offDuplex, 1)
		if pg.Tumble {
			putU(offTumble, 1)
		}
	}
	putU(offHWResolution, uint32(pg.DPI))
	putU(offHWResolution+4, uint32(pg.DPI))
	putU(offNumCopies, 1)
	wpt, hpt := pg.WPt, pg.HPt
	if !(wpt > 0) || !(hpt > 0) || wpt > 1e5 || hpt > 1e5 {
		wpt, hpt = float64(w)*72/float64(pg.DPI), float64(ht)*72/float64(pg.DPI)
	}
	putU(offPageSize, uint32(math.Round(wpt)))
	putU(offPageSize+4, uint32(math.Round(hpt)))
	putU(offWidth, uint32(w))
	putU(offHeight, uint32(ht))
	putU(offBitsPerColor, 8)
	bpp := 8
	cs, nc := uint32(csSGray), uint32(1)
	if pg.Color {
		bpp, cs, nc = 24, csSRGB, 3
	}
	putU(offBitsPerPixel, uint32(bpp))
	putU(offBytesPerLine, uint32(w*bpp/8))
	putU(offColorOrder, 0) // chunky
	putU(offColorSpace, cs)
	putU(offNumColors, nc)
	if pg.TotalPages > 0 {
		putU(offTotalPageCount, uint32(pg.TotalPages))
	}
	putU(offCrossFeed, uint32(int32(crossFeed)))
	putU(offFeed, uint32(int32(feed)))
	putU(offImageBoxRight, uint32(w))
	putU(offImageBoxBottom, uint32(ht))
	if q, ok := qualityEnums[pg.Quality]; ok {
		putU(offPrintQuality, uint32(q))
	}
	return h
}

// WritePage appends a page. img is an opaque bitmap (alpha is ignored)
// at pg.DPI.
func (pw *PWGWriter) WritePage(img *image.RGBA, pg PWGPage) error {
	if pw.err != nil {
		return pw.err
	}
	w, h := img.Rect.Dx(), img.Rect.Dy()
	if w < 1 || h < 1 || w > pwgMaxWidth || h > pwgMaxHeight || pg.DPI < 1 || pg.DPI > 9600 {
		return errors.New("ipp: bad raster page size")
	}
	if !pw.started {
		pw.started = true
		if _, err := pw.w.WriteString("RaS2"); err != nil {
			pw.err = err
			return err
		}
	}
	crossFeed, feed := 1, 1
	if pg.Duplex && pg.Back {
		crossFeed, feed = BackTransform(pg.SheetBack, pg.Tumble)
	}
	if _, err := pw.w.Write(pwgHeader(img, pg, crossFeed, feed)); err != nil {
		pw.err = err
		return err
	}
	bpp := 1
	if pg.Color {
		bpp = 3
	}
	n := w * bpp
	pw.line = growBytes(pw.line, n)
	pw.prev = growBytes(pw.prev, n)
	for y := 0; y < h; {
		pw.packLine(img, y, h, bpp, crossFeed, feed, pw.line)
		// count the following identical lines (at most 255 repeats)
		rep := 0
		for y+rep+1 < h && rep < 255 {
			pw.packLine(img, y+rep+1, h, bpp, crossFeed, feed, pw.prev)
			if string(pw.prev) != string(pw.line) {
				break
			}
			rep++
		}
		pw.out = append(pw.out[:0], byte(rep))
		pw.out = appendPackBits(pw.out, pw.line, bpp)
		if _, err := pw.w.Write(pw.out); err != nil {
			pw.err = err
			return err
		}
		y += rep + 1
	}
	return nil
}

func growBytes(b []byte, n int) []byte {
	if cap(b) < n {
		return make([]byte, n)
	}
	return b[:n]
}

// packLine writes output line y (after the back-side transform) of img
// as gray or RGB bytes into dst.
func (pw *PWGWriter) packLine(img *image.RGBA, y, h, bpp, crossFeed, feed int, dst []byte) {
	sy := y
	if feed < 0 {
		sy = h - 1 - y
	}
	w := img.Rect.Dx()
	row := img.Pix[sy*img.Stride : sy*img.Stride+w*4]
	for x := 0; x < w; x++ {
		sx := x
		if crossFeed < 0 {
			sx = w - 1 - x
		}
		p := row[sx*4 : sx*4+3]
		if bpp == 3 {
			copy(dst[x*3:x*3+3], p)
		} else {
			dst[x] = byte((299*int(p[0]) + 587*int(p[1]) + 114*int(p[2]) + 500) / 1000)
		}
	}
}

// appendPackBits compresses one line of pixels (bpp bytes each): a
// control byte 0-127 repeats the next pixel 1-128 times, 129-255 is
// followed by 257-c literal pixels (2-128).
func appendPackBits(out, line []byte, bpp int) []byte {
	n := len(line) / bpp
	px := func(i int) []byte { return line[i*bpp : i*bpp+bpp] }
	eq := func(i, j int) bool { return string(px(i)) == string(px(j)) }
	for i := 0; i < n; {
		j := i + 1
		for j < n && j-i < 128 && eq(i, j) {
			j++
		}
		if j-i >= 2 {
			out = append(out, byte(j-i-1))
			out = append(out, px(i)...)
			i = j
			continue
		}
		j = i + 1
		for j < n && j-i < 128 {
			if j+1 < n && eq(j, j+1) {
				break
			}
			j++
		}
		if c := j - i; c == 1 {
			out = append(out, 0)
		} else {
			out = append(out, byte(257-c))
		}
		out = append(out, line[i*bpp:j*bpp]...)
		i = j
	}
	return out
}
