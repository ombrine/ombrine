package otcolor

import (
	"fmt"
	"io"
)

// Sbix holds a parsed sbix table.
type Sbix struct {
	data      []byte      // the whole table (nil when lazy)
	lazy      *lazySource // the table in a file (ParseSbixAt)
	numGlyphs int
	strikes   []sbixStrike
}

type sbixStrike struct {
	off  int64 // strike offset within the table
	ppem int
	offs []byte // lazy tables: the strike header and glyph offset array
}

// maxDupe bounds 'dupe' indirections.
const maxDupe = 4

// ParseSbix parses an sbix table; numGlyphs comes from maxp.
func ParseSbix(b []byte, numGlyphs int) (t *Sbix, err error) {
	defer func() {
		if r := recover(); r != nil {
			t, err = nil, fmt.Errorf("otcolor: sbix panic: %v", r)
		}
	}()
	if numGlyphs <= 0 || numGlyphs > 65536 {
		return nil, ErrMalformed
	}
	c := &cursor{b: b}
	version := c.u16()
	c.u16() // flags
	n := int(c.u32())
	if c.bad || version != 1 {
		return nil, ErrMalformed
	}
	if n > maxStrikes {
		n = maxStrikes
	}
	t = &Sbix{data: b, numGlyphs: numGlyphs}
	for i := 0; i < n; i++ {
		o := int64(c.u32())
		if c.bad {
			break
		}
		ppem, ok := u16(b, int(o))
		if !ok || o <= 0 || ppem == 0 || subLen(b, o, 4+4*int64(numGlyphs+1)) == nil {
			continue
		}
		t.strikes = append(t.strikes, sbixStrike{off: o, ppem: int(ppem)})
	}
	if len(t.strikes) == 0 {
		return nil, ErrMalformed
	}
	return t, nil
}

// Strikes returns the available strike sizes (ppem).
func (t *Sbix) Strikes() []int {
	if t == nil {
		return nil
	}
	out := make([]int, len(t.strikes))
	for i, s := range t.strikes {
		out[i] = s.ppem
	}
	return out
}

// Has reports whether gid has a PNG graphic in any strike.
func (t *Sbix) Has(gid uint16) bool {
	if t == nil {
		return false
	}
	for i := range t.strikes {
		if _, ok := t.glyphInStrike(i, gid, false); ok {
			return true
		}
	}
	return false
}

// Glyph returns the PNG bitmap of gid from the best strike for ppem.
// Metrics: BearingX = originOffsetX, BearingY = originOffsetY + height;
// Advance is 0 (use hmtx).
func (t *Sbix) Glyph(gid uint16, ppem float64) (bm Bitmap, ok bool) {
	if t == nil {
		return Bitmap{}, false
	}
	defer func() {
		if recover() != nil {
			bm, ok = Bitmap{}, false
		}
	}()
	for _, si := range pickOrder(t.Strikes(), ppem) {
		if bm, ok := t.glyphInStrike(si, gid, true); ok {
			return bm, true
		}
	}
	return Bitmap{}, false
}

// glyphOffsets returns the [a, b) range of gid's glyph record in strike
// s, relative to the strike.
func (t *Sbix) glyphOffsets(s *sbixStrike, gid uint16) (a, b uint32, ok bool) {
	if s.offs != nil {
		a, ok1 := u32(s.offs, 4+4*int(gid))
		b, ok2 := u32(s.offs, 4+4*(int(gid)+1))
		return a, b, ok1 && ok2
	}
	a, ok1 := u32(t.data, int(s.off)+4+4*int(gid))
	b, ok2 := u32(t.data, int(s.off)+4+4*(int(gid)+1))
	return a, b, ok1 && ok2
}

// record returns n bytes of the table at off (nil when out of range).
func (t *Sbix) record(off, n int64) []byte {
	if t.lazy != nil {
		return t.lazy.read(off, n)
	}
	return subLen(t.data, off, n)
}

// sbixHead is the part of a glyph record Has needs: originOffsetX/Y,
// graphicType, then the dupe glyph id or the PNG signature and IHDR size.
const sbixHead = 8 + 24

// glyphInStrike resolves gid in strike si. With full false only the
// record's head is read (enough to validate it and size the PNG, which is
// all Has needs): the returned Bitmap then has a truncated PNG.
func (t *Sbix) glyphInStrike(si int, gid uint16, full bool) (Bitmap, bool) {
	s := &t.strikes[si]
	for hop := 0; hop <= maxDupe; hop++ {
		if int(gid) >= t.numGlyphs {
			return Bitmap{}, false
		}
		a, b, ok := t.glyphOffsets(s, gid)
		if !ok || b <= a || b-a < 8 {
			return Bitmap{}, false
		}
		n := int64(b - a)
		if !full && t.lazy != nil && n > sbixHead {
			n = sbixHead
		}
		g := t.record(s.off+int64(a), n)
		if g == nil {
			return Bitmap{}, false
		}
		ox, _ := i16(g, 0)
		oy, _ := i16(g, 2)
		switch string(g[4:8]) {
		case "png ":
			png := g[8:]
			w, h, ok := PNGSize(png)
			if !ok {
				return Bitmap{}, false
			}
			return Bitmap{PNG: png, Width: w, Height: h, BearingX: int(ox), BearingY: int(oy) + h, PPEM: s.ppem}, true
		case "dupe":
			ng, ok := u16(g, 8)
			if !ok {
				return Bitmap{}, false
			}
			gid = ng
		default:
			return Bitmap{}, false // jpg, tiff, pdf, mask: unsupported
		}
	}
	return Bitmap{}, false
}

// ParseSbixAt parses an sbix table of size bytes read through r (a
// table-relative reader, e.g. an io.SectionReader over the font file),
// keeping only the strike offset arrays in memory; glyph records are read
// from r when looked up. numGlyphs comes from maxp.
func ParseSbixAt(r io.ReaderAt, size int64, numGlyphs int) (t *Sbix, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			t, err = nil, fmt.Errorf("otcolor: sbix panic: %v", rec)
		}
	}()
	if r == nil || numGlyphs <= 0 || numGlyphs > 65536 {
		return nil, ErrMalformed
	}
	src := &lazySource{r: r, size: size}
	h := src.read(0, 8)
	if h == nil {
		return nil, ErrMalformed
	}
	c := &cursor{b: h}
	version := c.u16()
	c.u16() // flags
	n := int(c.u32())
	if c.bad || version != 1 {
		return nil, ErrMalformed
	}
	if n > maxStrikes {
		n = maxStrikes
	}
	offs := src.read(8, 4*int64(n))
	if offs == nil {
		return nil, ErrMalformed
	}
	t = &Sbix{lazy: src, numGlyphs: numGlyphs}
	arr := 4 + 4*int64(numGlyphs+1)
	for i := 0; i < n && len(t.strikes) < maxLazyStrikes; i++ {
		o, _ := u32(offs, 4*i)
		if o == 0 {
			continue
		}
		sb := src.read(int64(o), arr)
		if sb == nil {
			continue
		}
		ppem, _ := u16(sb, 0)
		if ppem == 0 {
			continue
		}
		t.strikes = append(t.strikes, sbixStrike{off: int64(o), ppem: int(ppem), offs: sb})
	}
	if len(t.strikes) == 0 {
		return nil, ErrMalformed
	}
	return t, nil
}
