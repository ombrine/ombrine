package otcolor

import (
	"fmt"
	"io"
)

// Bitmap is an embedded bitmap glyph (PNG data) with its metrics in
// strike pixels (y up: BearingY is the distance from the baseline to the
// top edge of the image).
type Bitmap struct {
	PNG           []byte // shares the font data; do not modify
	Width, Height int
	BearingX      int
	BearingY      int
	Advance       int
	PPEM          int // strike pixels per em
}

// CBDT holds parsed CBLC/CBDT tables.
type CBDT struct {
	cblc, cbdt []byte
	lazy       *lazySource // CBDT in a file (ParseCBDTAt); cbdt is nil then
	strikes    []cbStrike
}

type cbStrike struct {
	listOff      int64 // IndexSubtableList offset within CBLC
	numSubtables int
	start, end   uint16
	ppemX, ppemY int
	bitDepth     int
}

const maxStrikes = 256

// ParseCBDT parses the CBLC index and keeps the CBDT data for lookups.
func ParseCBDT(cblc, cbdt []byte) (t *CBDT, err error) {
	return parseCBDT(cblc, cbdt, nil)
}

// ParseCBDTAt is ParseCBDT for a CBDT table of size bytes read through r
// (table-relative): bitmap records are read from r when looked up.
func ParseCBDTAt(cblc []byte, r io.ReaderAt, size int64) (*CBDT, error) {
	if r == nil {
		return nil, ErrMalformed
	}
	return parseCBDT(cblc, nil, &lazySource{r: r, size: size})
}

func parseCBDT(cblc, cbdt []byte, lazy *lazySource) (t *CBDT, err error) {
	defer func() {
		if r := recover(); r != nil {
			t, err = nil, fmt.Errorf("otcolor: CBLC panic: %v", r)
		}
	}()
	c := &cursor{b: cblc}
	major := c.u16()
	c.u16()
	n := int(c.u32())
	dataLen := int64(len(cbdt))
	if lazy != nil {
		dataLen = lazy.size
	}
	if c.bad || (major != 2 && major != 3) || dataLen < 4 {
		return nil, ErrMalformed
	}
	if n > maxStrikes {
		n = maxStrikes
	}
	t = &CBDT{cblc: cblc, cbdt: cbdt, lazy: lazy}
	for i := 0; i < n; i++ {
		o := 8 + 48*i
		rec := subLen(cblc, int64(o), 48)
		if rec == nil {
			break
		}
		rc := &cursor{b: rec}
		s := cbStrike{}
		s.listOff = int64(rc.u32())
		rc.u32() // list size
		s.numSubtables = int(rc.u32())
		rc.off = 40
		s.start = rc.u16()
		s.end = rc.u16()
		s.ppemX = int(rc.u8())
		s.ppemY = int(rc.u8())
		s.bitDepth = int(rc.u8())
		if s.ppemY == 0 || s.numSubtables <= 0 || subLen(cblc, s.listOff, int64(s.numSubtables)*8) == nil {
			continue
		}
		t.strikes = append(t.strikes, s)
	}
	if len(t.strikes) == 0 {
		return nil, ErrMalformed
	}
	return t, nil
}

// Strikes returns the available strike sizes (ppem).
func (t *CBDT) Strikes() []int {
	if t == nil {
		return nil
	}
	out := make([]int, len(t.strikes))
	for i, s := range t.strikes {
		out[i] = s.ppemY
	}
	return out
}

// pickStrikes returns strike indices in preference order for ppem: the
// nearest strike ≥ ppem, then larger ones ascending, then smaller ones
// descending.
func pickOrder(sizes []int, ppem float64) []int {
	idx := make([]int, len(sizes))
	for i := range idx {
		idx[i] = i
	}
	// simple insertion sort with the preference comparator
	less := func(a, b int) bool {
		sa, sb := float64(sizes[a]), float64(sizes[b])
		ga, gb := sa >= ppem, sb >= ppem
		if ga != gb {
			return ga
		}
		if ga {
			return sa < sb
		}
		return sa > sb
	}
	for i := 1; i < len(idx); i++ {
		for j := i; j > 0 && less(idx[j], idx[j-1]); j-- {
			idx[j], idx[j-1] = idx[j-1], idx[j]
		}
	}
	return idx
}

// Has reports whether gid has a bitmap in any strike.
func (t *CBDT) Has(gid uint16) bool {
	if t == nil {
		return false
	}
	for i := range t.strikes {
		if _, _, ok := t.locate(i, gid); ok {
			return true
		}
	}
	return false
}

// Glyph returns the bitmap of gid from the best strike for ppem (the
// nearest strike ≥ ppem, else the largest). ok=false when no strike has a
// PNG bitmap for gid.
func (t *CBDT) Glyph(gid uint16, ppem float64) (bm Bitmap, ok bool) {
	if t == nil {
		return Bitmap{}, false
	}
	defer func() {
		if recover() != nil {
			bm, ok = Bitmap{}, false
		}
	}()
	sizes := t.Strikes()
	for _, si := range pickOrder(sizes, ppem) {
		if bm, ok := t.glyphInStrike(si, gid); ok {
			return bm, true
		}
	}
	return Bitmap{}, false
}

// locate finds the index subtable entry of gid in strike si, returning the
// subtable offset (within CBLC) and the glyph's index within it.
func (t *CBDT) locate(si int, gid uint16) (subOff int64, first uint16, ok bool) {
	s := t.strikes[si]
	if gid < s.start || gid > s.end {
		return 0, 0, false
	}
	// IndexSubtableRecords are sorted by glyph range: binary search.
	list := sub(t.cblc, s.listOff)
	lo, hi := 0, s.numSubtables
	for lo < hi {
		i := int(uint(lo+hi) >> 1)
		f, ok1 := u16(list, 8*i)
		l, ok2 := u16(list, 8*i+2)
		o, ok3 := u32(list, 8*i+4)
		if !ok1 || !ok2 || !ok3 {
			return 0, 0, false
		}
		switch {
		case gid < f:
			hi = i
		case gid > l:
			lo = i + 1
		default:
			return s.listOff + int64(o), f, true
		}
	}
	return 0, 0, false
}

func (t *CBDT) glyphInStrike(si int, gid uint16) (Bitmap, bool) {
	subOff, first, ok := t.locate(si, gid)
	if !ok {
		return Bitmap{}, false
	}
	st := t.strikes[si]
	ist := sub(t.cblc, subOff)
	c := &cursor{b: ist}
	indexFormat := c.u16()
	imageFormat := c.u16()
	imageDataOff := int64(c.u32())
	if c.bad {
		return Bitmap{}, false
	}
	k := int64(gid - first)
	var off, length int64
	var big *Bitmap // metrics from CBLC (formats 2, 5)
	switch indexFormat {
	case 1:
		a, ok1 := u32(ist, 8+4*int(k))
		b, ok2 := u32(ist, 8+4*int(k+1))
		if !ok1 || !ok2 || b <= a {
			return Bitmap{}, false
		}
		off, length = imageDataOff+int64(a), int64(b-a)
	case 3:
		a, ok1 := u16(ist, 8+2*int(k))
		b, ok2 := u16(ist, 8+2*int(k+1))
		if !ok1 || !ok2 || b <= a {
			return Bitmap{}, false
		}
		off, length = imageDataOff+int64(a), int64(b-a)
	case 2, 5:
		size := int64(c.u32())
		m := readBigMetrics(c)
		big = &m
		if c.bad || size <= 0 {
			return Bitmap{}, false
		}
		if indexFormat == 5 {
			n := int(c.u32())
			if c.bad || n > 1<<16 {
				return Bitmap{}, false
			}
			found := -1
			lo, hi := 0, n
			for lo < hi { // glyphIdArray is sorted
				mid := int(uint(lo+hi) >> 1)
				g, ok := u16(ist, c.off+2*mid)
				if !ok {
					return Bitmap{}, false
				}
				switch {
				case g < gid:
					lo = mid + 1
				case g > gid:
					hi = mid
				default:
					found = mid
					lo = hi
				}
			}
			if found < 0 {
				return Bitmap{}, false
			}
			k = int64(found)
		}
		off, length = imageDataOff+k*size, size
	case 4:
		n := int(c.u32())
		if c.bad || n > 1<<16 {
			return Bitmap{}, false
		}
		found := -1
		lo, hi := 0, n
		for lo < hi {
			mid := int(uint(lo+hi) >> 1)
			g, ok := u16(ist, 12+4*mid)
			if !ok {
				return Bitmap{}, false
			}
			switch {
			case g < gid:
				lo = mid + 1
			case g > gid:
				hi = mid
			default:
				found = mid
				lo = hi
			}
		}
		if found < 0 {
			return Bitmap{}, false
		}
		a, ok1 := u16(ist, 12+4*found+2)
		b, ok2 := u16(ist, 12+4*(found+1)+2)
		if !ok1 || !ok2 || b <= a {
			return Bitmap{}, false
		}
		off, length = imageDataOff+int64(a), int64(b-a)
	default:
		return Bitmap{}, false
	}
	var data []byte
	if t.lazy != nil {
		data = t.lazy.read(off, length)
	} else {
		data = subLen(t.cbdt, off, length)
	}
	if data == nil {
		return Bitmap{}, false
	}
	dc := &cursor{b: data}
	var bm Bitmap
	switch imageFormat {
	case 17:
		bm.Height = int(dc.u8())
		bm.Width = int(dc.u8())
		bm.BearingX = int(int8(dc.u8()))
		bm.BearingY = int(int8(dc.u8()))
		bm.Advance = int(dc.u8())
	case 18:
		m := readBigMetrics(dc)
		bm = m
	case 19:
		if big == nil {
			return Bitmap{}, false
		}
		bm = *big
	default:
		return Bitmap{}, false // non-PNG formats unsupported
	}
	n := int64(dc.u32())
	if dc.bad {
		return Bitmap{}, false
	}
	png := subLen(data, int64(dc.off), n)
	if png == nil || n < 8 {
		return Bitmap{}, false
	}
	bm.PNG = png
	bm.PPEM = st.ppemY
	if w, h, ok := PNGSize(png); ok && (bm.Width == 0 || bm.Height == 0) {
		bm.Width, bm.Height = w, h
	}
	return bm, true
}

func readBigMetrics(c *cursor) Bitmap {
	var m Bitmap
	m.Height = int(c.u8())
	m.Width = int(c.u8())
	m.BearingX = int(int8(c.u8()))
	m.BearingY = int(int8(c.u8()))
	m.Advance = int(c.u8())
	c.u8() // vertBearingX
	c.u8() // vertBearingY
	c.u8() // vertAdvance
	return m
}

// PNGSize returns the dimensions from a PNG IHDR chunk.
func PNGSize(b []byte) (w, h int, ok bool) {
	if len(b) < 24 || string(b[:8]) != "\x89PNG\r\n\x1a\n" || string(b[12:16]) != "IHDR" {
		return 0, 0, false
	}
	wu, _ := u32(b, 16)
	hu, _ := u32(b, 20)
	if wu == 0 || hu == 0 || wu > 1<<15 || hu > 1<<15 {
		return 0, 0, false
	}
	return int(wu), int(hu), true
}
