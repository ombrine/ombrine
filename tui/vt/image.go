package vt

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"image"
	"image/png"
	"strconv"
)

// Inline images. The encoders turn pixels into the escape sequences of a
// graphics protocol; the result is an ImageSeq, which only these encoders
// make, so that Screen.WriteImages can never write anything but image
// data generated here (no page-derived bytes reach the terminal raw).

// MaxImagePixels bounds the images the encoders take (width x height);
// larger ones give an empty ImageSeq.
const MaxImagePixels = 4 << 20

// ImageSeq is an encoded image (or image command) for Screen.WriteImages.
type ImageSeq struct{ b []byte }

// Len returns the size of the encoded sequence in bytes.
func (s ImageSeq) Len() int { return len(s.b) }

// Empty reports whether there is nothing to write.
func (s ImageSeq) Empty() bool { return len(s.b) == 0 }

// ImagePlacement is an image to draw with its top-left corner at cell
// (X, Y).
type ImagePlacement struct {
	X, Y int
	Seq  ImageSeq
}

func okSize(img image.Image) (w, h int, ok bool) {
	if img == nil {
		return 0, 0, false
	}
	b := img.Bounds()
	w, h = b.Dx(), b.Dy()
	return w, h, w > 0 && h > 0 && w <= 1<<14 && h <= 1<<14 && w*h <= MaxImagePixels
}

// sixel palette: a 6x6x6 colour cube.
const sixelLevels = 6

func sixelIndex(r, g, b uint8) int {
	q := func(v uint8) int { return (int(v)*(sixelLevels-1) + 127) / 255 }
	return (q(r)*sixelLevels+q(g))*sixelLevels + q(b)
}

// EncodeSixel encodes img as a DEC sixel image (DCS q ... ST) with 1:1
// pixels and a 216-colour palette; mostly transparent pixels (alpha <
// 50%) are left unset. The height is cut to a multiple of 6 (a sixel band)
// so that the image never reaches into the row below its cells.
func EncodeSixel(img image.Image) ImageSeq {
	w, h, ok := okSize(img)
	if !ok {
		return ImageSeq{}
	}
	if h >= 6 {
		h -= h % 6
	}
	b0 := img.Bounds().Min
	idx := make([]int16, w*h) // palette index, -1 transparent
	var used [sixelLevels * sixelLevels * sixelLevels]bool
	rgba, _ := img.(*image.RGBA)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var r, g, b, a uint8
			if rgba != nil {
				o := rgba.PixOffset(b0.X+x, b0.Y+y)
				r, g, b, a = rgba.Pix[o], rgba.Pix[o+1], rgba.Pix[o+2], rgba.Pix[o+3]
			} else {
				cr, cg, cb, ca := img.At(b0.X+x, b0.Y+y).RGBA()
				r, g, b, a = uint8(cr>>8), uint8(cg>>8), uint8(cb>>8), uint8(ca>>8)
			}
			if a < 128 {
				idx[y*w+x] = -1
				continue
			}
			if a < 255 { // premultiplied: undo against black
				r, g, b = unpremul(r, a), unpremul(g, a), unpremul(b, a)
			}
			i := sixelIndex(r, g, b)
			idx[y*w+x] = int16(i)
			used[i] = true
		}
	}
	var out bytes.Buffer
	out.WriteString("\x1bP0;1;0q\"1;1;")
	out.WriteString(strconv.Itoa(w))
	out.WriteByte(';')
	out.WriteString(strconv.Itoa(h))
	for i, u := range used {
		if !u {
			continue
		}
		r, g, b := i/(sixelLevels*sixelLevels), i/sixelLevels%sixelLevels, i%sixelLevels
		pct := func(v int) string { return strconv.Itoa(v * 100 / (sixelLevels - 1)) }
		out.WriteString("#" + strconv.Itoa(i) + ";2;" + pct(r) + ";" + pct(g) + ";" + pct(b))
	}
	row := make([]byte, w)
	for y0 := 0; y0 < h; y0 += 6 {
		// the colours present in this band
		var inBand [sixelLevels * sixelLevels * sixelLevels]bool
		for y := y0; y < min(y0+6, h); y++ {
			for _, i := range idx[y*w : (y+1)*w] {
				if i >= 0 {
					inBand[i] = true
				}
			}
		}
		first := true
		for c, in := range inBand {
			if !in {
				continue
			}
			for x := range row {
				var bits byte
				for k := 0; k < 6 && y0+k < h; k++ {
					if idx[(y0+k)*w+x] == int16(c) {
						bits |= 1 << k
					}
				}
				row[x] = 63 + bits
			}
			if !first {
				out.WriteByte('$')
			}
			first = false
			out.WriteString("#" + strconv.Itoa(c))
			writeSixelRLE(&out, row)
		}
		if y0+6 < h {
			out.WriteByte('-')
		}
	}
	out.WriteString("\x1b\\")
	return ImageSeq{out.Bytes()}
}

func writeSixelRLE(out *bytes.Buffer, row []byte) {
	// trailing empty sixels need not be written
	end := len(row)
	for end > 0 && row[end-1] == 63 {
		end--
	}
	for i := 0; i < end; {
		j := i + 1
		for j < end && row[j] == row[i] {
			j++
		}
		if n := j - i; n > 3 {
			out.WriteByte('!')
			out.WriteString(strconv.Itoa(n))
			out.WriteByte(row[i])
		} else {
			for k := 0; k < n; k++ {
				out.WriteByte(row[i])
			}
		}
		i = j
	}
}

// toRGBA returns the pixels of img as non-premultiplied RGBA rows.
func toNRGBA(img image.Image, w, h int) []byte {
	b0 := img.Bounds().Min
	pix := make([]byte, 0, 4*w*h)
	rgba, _ := img.(*image.RGBA)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var r, g, b, a uint8
			if rgba != nil {
				o := rgba.PixOffset(b0.X+x, b0.Y+y)
				r, g, b, a = rgba.Pix[o], rgba.Pix[o+1], rgba.Pix[o+2], rgba.Pix[o+3]
			} else {
				cr, cg, cb, ca := img.At(b0.X+x, b0.Y+y).RGBA()
				r, g, b, a = uint8(cr>>8), uint8(cg>>8), uint8(cb>>8), uint8(ca>>8)
			}
			if a > 0 && a < 255 {
				r, g, b = unpremul(r, a), unpremul(g, a), unpremul(b, a)
			}
			pix = append(pix, r, g, b, a)
		}
	}
	return pix
}

// kittyChunk is the payload size of one kitty graphics escape (the
// protocol's limit is 4096 base64 bytes).
const kittyChunk = 4096

// KittyTransmit encodes img for the kitty graphics protocol: stored by the
// terminal as image id (not displayed; see KittyPlace), zlib-compressed
// RGBA, sent in chunks, with the terminal's replies suppressed (q=2).
func KittyTransmit(id uint32, img image.Image) ImageSeq {
	w, h, ok := okSize(img)
	if !ok || id == 0 {
		return ImageSeq{}
	}
	var z bytes.Buffer
	zw, _ := zlib.NewWriterLevel(&z, zlib.BestSpeed)
	zw.Write(toNRGBA(img, w, h))
	zw.Close()
	enc := base64.StdEncoding.EncodeToString(z.Bytes())
	var out bytes.Buffer
	for i := 0; i < len(enc) || i == 0; i += kittyChunk {
		chunk := enc[i:min(i+kittyChunk, len(enc))]
		more := "1"
		if i+kittyChunk >= len(enc) {
			more = "0"
		}
		out.WriteString("\x1b_G")
		if i == 0 {
			out.WriteString("a=t,f=32,o=z,q=2,i=" + strconv.FormatUint(uint64(id), 10) +
				",s=" + strconv.Itoa(w) + ",v=" + strconv.Itoa(h) + ",")
		}
		out.WriteString("m=" + more + ";")
		out.WriteString(chunk)
		out.WriteString("\x1b\\")
	}
	return ImageSeq{out.Bytes()}
}

// KittyPlace displays the src part (pixels) of stored image id over cols x
// rows cells from the cursor, without moving the cursor.
func KittyPlace(id uint32, src image.Rectangle, cols, rows int) ImageSeq {
	if id == 0 || cols <= 0 || rows <= 0 || src.Empty() || src.Min.X < 0 || src.Min.Y < 0 {
		return ImageSeq{}
	}
	itoa := strconv.Itoa
	return ImageSeq{[]byte("\x1b_Ga=p,q=2,C=1,i=" + strconv.FormatUint(uint64(id), 10) +
		",x=" + itoa(src.Min.X) + ",y=" + itoa(src.Min.Y) + ",w=" + itoa(src.Dx()) + ",h=" + itoa(src.Dy()) +
		",c=" + itoa(cols) + ",r=" + itoa(rows) + "\x1b\\")}
}

// KittyClear removes every kitty image placement (the stored images
// stay); KittyFree also deletes the stored images.
func KittyClear() ImageSeq { return ImageSeq{[]byte("\x1b_Ga=d,d=a,q=2\x1b\\")} }

// KittyFree deletes all kitty images and their data.
func KittyFree() ImageSeq { return ImageSeq{[]byte("\x1b_Ga=d,d=A,q=2\x1b\\")} }

// EncodeITerm2 encodes img as an iTerm2 inline image (OSC 1337 File, PNG)
// scaled by the terminal to cols x rows cells, cursor left in place.
func EncodeITerm2(img image.Image, cols, rows int) ImageSeq {
	w, h, ok := okSize(img)
	if !ok || cols <= 0 || rows <= 0 {
		return ImageSeq{}
	}
	nrgba := &image.NRGBA{Pix: toNRGBA(img, w, h), Stride: 4 * w, Rect: image.Rect(0, 0, w, h)}
	var p bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if enc.Encode(&p, nrgba) != nil {
		return ImageSeq{}
	}
	var out bytes.Buffer
	out.WriteString("\x1b]1337;File=inline=1;size=" + strconv.Itoa(p.Len()) +
		";width=" + strconv.Itoa(cols) + ";height=" + strconv.Itoa(rows) +
		";preserveAspectRatio=0;doNotMoveCursor=1:")
	out.WriteString(base64.StdEncoding.EncodeToString(p.Bytes()))
	out.WriteByte('\a')
	return ImageSeq{out.Bytes()}
}

// WriteImages draws images over the cells written by the last Flush (call
// it right after Flush) and writes cmds (e.g. KittyClear) before them, in
// one synchronized update. The cursor is put back where Flush left it.
// Cells under an image should be blank in the back buffer: a later Flush
// rewrites only changed cells, so an image stays until its cells change
// (sixel and iTerm2 images are then partly overwritten; repaint with
// Invalidate, Flush and WriteImages).
func (s *Screen) WriteImages(cmds []ImageSeq, ims []ImagePlacement) error {
	var b []byte
	for _, c := range cmds {
		b = append(b, c.b...)
	}
	for _, im := range ims {
		if im.Seq.Empty() || im.X < 0 || im.Y < 0 || im.X >= s.cols || im.Y >= s.rows {
			continue
		}
		b = appendCUP(b, im.X, im.Y)
		b = append(b, im.Seq.b...)
	}
	if len(b) == 0 {
		return nil
	}
	out := append([]byte("\x1b[?2026h"), b...)
	if s.termCursor == 1 {
		out = appendCUP(out, s.termCX, s.termCY)
	}
	out = append(out, "\x1b[?2026l"...)
	s.curX = -1
	if _, err := s.w.Write(out); err != nil {
		s.valid = false
		s.termCursor = -1
		return err
	}
	return nil
}

// unpremul undoes premultiplied alpha, clamped: a malformed RGBA image
// (colour above alpha) must not wrap around to dark colours.
func unpremul(c, a uint8) uint8 {
	if a == 0 {
		return 0
	}
	return uint8(min(int(c)*255/int(a), 255))
}
