// Package xcursor loads themed ARGB cursors the way libXcursor does, in
// pure Go: the Xcursor file format, the theme search path with its
// Inherits= chains, the size and theme settings, and the names CSS cursor
// keywords go by in cursor themes. It is shared by the X11 backend (which
// uploads the images with RENDER) and the Wayland backend (wl_shm
// buffers when the compositor has no cursor-shape-v1).
//
// Cursor files come from the user's disk, not from the network, but they
// are still parsed defensively: every count and size is bounded before it
// is used, nothing panics, and a malformed file is an error.
package xcursor

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Limits. libXcursor accepts up to 0x10000 table entries and 0x7fff
// pixel images; real themes stay far below (Adwaita's animated "wait":
// 360 entries; the largest images on common systems are 96 or 128 px).
// MaxTOC is above 256 because those 360-entry files are common.
const (
	MaxTOC      = 1024     // table of contents entries
	MaxDim      = 256      // image width and height, as libXcursor's cursors in practice
	MaxFrames   = 128      // frames of one animated cursor kept
	MaxFileSize = 32 << 20 // bytes; the largest stock files are about 5 MB
	// maxPixels bounds the pixels of all frames returned at once.
	maxPixels = 4 << 20
)

const (
	fileMagic     = 0x72756358 // "Xcur" little-endian
	fileHeaderLen = 16
	tocEntryLen   = 12
	imageType     = 0xfffd0002
	imageHeadLen  = 36
	imageVersion  = 1
)

// Image is one cursor frame. Pix holds Width*Height pixels, row by row,
// as premultiplied ARGB words (0xAARRGGBB), as in Xcursor files.
type Image struct {
	Width, Height int
	XHot, YHot    int
	Delay         int // milliseconds until the next frame (animated cursors)
	Pix           []uint32
}

// Cursor is a cursor at one nominal size: one frame, or several for an
// animated cursor.
type Cursor struct {
	Size   int // the nominal size chosen from the file
	Frames []Image
}

// Animated reports whether the cursor has several frames.
func (c *Cursor) Animated() bool { return c != nil && len(c.Frames) > 1 }

var (
	// ErrFormat is returned for data that is not a valid Xcursor file.
	ErrFormat = errors.New("xcursor: not an Xcursor file")
	// ErrNoImage is returned for a valid file without image entries.
	ErrNoImage = errors.New("xcursor: no image in file")
)

type tocEntry struct{ typ, subtype, pos uint32 }

// DecodeBytes is Decode over a byte slice.
func DecodeBytes(b []byte, size int) (*Cursor, error) {
	return Decode(bytes.NewReader(b), int64(len(b)), size)
}

// Decode reads the frames of the nominal size closest to size from an
// Xcursor file of n bytes (libXcursor's choice: the first size in table
// order whose distance to size is smallest; all images of that size, in
// table order, are the animation frames). Only the header, the table and
// the chosen images are read.
func Decode(r io.ReaderAt, n int64, size int) (*Cursor, error) {
	if n < fileHeaderLen || n > MaxFileSize {
		return nil, ErrFormat
	}
	var hdr [fileHeaderLen]byte
	if _, err := r.ReadAt(hdr[:], 0); err != nil {
		return nil, ErrFormat
	}
	le := binary.LittleEndian
	if le.Uint32(hdr[0:]) != fileMagic {
		return nil, ErrFormat
	}
	headLen, ntoc := le.Uint32(hdr[4:]), le.Uint32(hdr[12:])
	if headLen < fileHeaderLen || int64(headLen) > n {
		return nil, ErrFormat
	}
	if ntoc == 0 || ntoc > MaxTOC {
		return nil, fmt.Errorf("%w: %d table entries", ErrFormat, ntoc)
	}
	tocBytes := int64(ntoc) * tocEntryLen
	if int64(headLen)+tocBytes > n {
		return nil, ErrFormat
	}
	tb := make([]byte, tocBytes)
	if _, err := r.ReadAt(tb, int64(headLen)); err != nil {
		return nil, ErrFormat
	}
	toc := make([]tocEntry, ntoc)
	for i := range toc {
		e := tb[i*tocEntryLen:]
		toc[i] = tocEntry{le.Uint32(e), le.Uint32(e[4:]), le.Uint32(e[8:])}
	}
	best, ok := bestSize(toc, size)
	if !ok {
		return nil, ErrNoImage
	}
	cur := &Cursor{Size: int(best)}
	total := 0
	for _, e := range toc {
		if e.typ != imageType || e.subtype != best {
			continue
		}
		if len(cur.Frames) == MaxFrames {
			break
		}
		img, err := readImage(r, n, e)
		if err != nil {
			return nil, err
		}
		total += img.Width * img.Height
		if total > maxPixels {
			break
		}
		cur.Frames = append(cur.Frames, img)
	}
	if len(cur.Frames) == 0 {
		return nil, ErrNoImage
	}
	return cur, nil
}

// Sizes lists the distinct nominal image sizes of a file in table order.
func Sizes(b []byte) ([]int, error) {
	if len(b) < fileHeaderLen || len(b) > MaxFileSize {
		return nil, ErrFormat
	}
	le := binary.LittleEndian
	if le.Uint32(b) != fileMagic {
		return nil, ErrFormat
	}
	headLen, ntoc := le.Uint32(b[4:]), le.Uint32(b[12:])
	if headLen < fileHeaderLen || ntoc == 0 || ntoc > MaxTOC || int64(headLen)+int64(ntoc)*tocEntryLen > int64(len(b)) {
		return nil, ErrFormat
	}
	var out []int
	seen := map[uint32]bool{}
	for i := 0; i < int(ntoc); i++ {
		e := b[int(headLen)+i*tocEntryLen:]
		if le.Uint32(e) != imageType || seen[le.Uint32(e[4:])] {
			continue
		}
		seen[le.Uint32(e[4:])] = true
		out = append(out, int(le.Uint32(e[4:])))
	}
	return out, nil
}

// bestSize is libXcursor's _XcursorFindBestSize.
func bestSize(toc []tocEntry, size int) (uint32, bool) {
	var best uint32
	found := false
	dist := func(a uint32) int64 {
		d := int64(a) - int64(size)
		if d < 0 {
			d = -d
		}
		return d
	}
	for _, e := range toc {
		if e.typ != imageType || e.subtype == 0 {
			continue
		}
		if !found || dist(e.subtype) < dist(best) {
			best, found = e.subtype, true
		}
	}
	return best, found
}

// readImage reads and checks one image chunk.
func readImage(r io.ReaderAt, n int64, e tocEntry) (Image, error) {
	if int64(e.pos)+imageHeadLen > n {
		return Image{}, ErrFormat
	}
	var h [imageHeadLen]byte
	if _, err := r.ReadAt(h[:], int64(e.pos)); err != nil {
		return Image{}, ErrFormat
	}
	le := binary.LittleEndian
	headLen := le.Uint32(h[0:])
	if headLen < imageHeadLen || le.Uint32(h[4:]) != e.typ || le.Uint32(h[8:]) != e.subtype ||
		le.Uint32(h[12:]) < imageVersion {
		return Image{}, ErrFormat
	}
	w, ht := le.Uint32(h[16:]), le.Uint32(h[20:])
	xhot, yhot, delay := le.Uint32(h[24:]), le.Uint32(h[28:]), le.Uint32(h[32:])
	if w == 0 || ht == 0 || w > MaxDim || ht > MaxDim || xhot > w || yhot > ht {
		return Image{}, fmt.Errorf("%w: bad image %dx%d hotspot %d,%d", ErrFormat, w, ht, xhot, yhot)
	}
	npix := int(w) * int(ht)
	start := int64(e.pos) + int64(headLen)
	if start+int64(npix)*4 > n {
		return Image{}, ErrFormat
	}
	raw := make([]byte, npix*4)
	if _, err := r.ReadAt(raw, start); err != nil {
		return Image{}, ErrFormat
	}
	pix := make([]uint32, npix)
	for i := range pix {
		pix[i] = le.Uint32(raw[i*4:])
	}
	// A hotspot on the far edge (allowed by libXcursor) is moved inside:
	// RENDER rejects one outside the picture.
	img := Image{Width: int(w), Height: int(ht), XHot: min(int(xhot), int(w)-1), YHot: min(int(yhot), int(ht)-1),
		Delay: int(min(delay, 60000)), Pix: pix}
	return img, nil
}

// Encode writes images as an Xcursor file, each with its nominal size
// (sizes[i] for images[i]). It is meant for tests and tools.
func Encode(images []Image, sizes []int) []byte {
	le := binary.LittleEndian
	var b []byte
	b = le.AppendUint32(b, fileMagic)
	b = le.AppendUint32(b, fileHeaderLen)
	b = le.AppendUint32(b, 0x10000)
	b = le.AppendUint32(b, uint32(len(images)))
	pos := fileHeaderLen + tocEntryLen*len(images)
	for i, img := range images {
		b = le.AppendUint32(b, imageType)
		b = le.AppendUint32(b, uint32(sizes[i]))
		b = le.AppendUint32(b, uint32(pos))
		pos += imageHeadLen + 4*img.Width*img.Height
	}
	for i, img := range images {
		b = le.AppendUint32(b, imageHeadLen)
		b = le.AppendUint32(b, imageType)
		b = le.AppendUint32(b, uint32(sizes[i]))
		b = le.AppendUint32(b, imageVersion)
		b = le.AppendUint32(b, uint32(img.Width))
		b = le.AppendUint32(b, uint32(img.Height))
		b = le.AppendUint32(b, uint32(img.XHot))
		b = le.AppendUint32(b, uint32(img.YHot))
		b = le.AppendUint32(b, uint32(img.Delay))
		for j := 0; j < img.Width*img.Height; j++ {
			var p uint32
			if j < len(img.Pix) {
				p = img.Pix[j]
			}
			b = le.AppendUint32(b, p)
		}
	}
	return b
}
