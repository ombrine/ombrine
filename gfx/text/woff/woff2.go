package woff

import (
	"context"
	"encoding/binary"
	"fmt"

	"browser/gfx/text/internal/brotli"
)

var knownTags = [63]string{
	"cmap", "head", "hhea", "hmtx", "maxp", "name", "OS/2", "post", "cvt ",
	"fpgm", "glyf", "loca", "prep", "CFF ", "VORG", "EBDT", "EBLC", "gasp",
	"hdmx", "kern", "LTSH", "PCLT", "VDMX", "vhea", "vmtx", "BASE", "GDEF",
	"GPOS", "GSUB", "EBSC", "JSTF", "MATH", "CBDT", "CBLC", "COLR", "CPAL",
	"SVG ", "sbix", "acnt", "avar", "bdat", "bloc", "bsln", "cvar", "fdsc",
	"feat", "fmtx", "fvar", "gvar", "hsty", "just", "lcar", "mort", "morx",
	"opbd", "prop", "trak", "Zapf", "Silf", "Glat", "Gloc", "Feat", "Sill",
}

func tagValue(s string) uint32 { return be32([]byte(s)) }

// reader is a bounds-checked big-endian cursor. After any out-of-range
// read, err is set and all further reads return zero.
type reader struct {
	b   []byte
	p   int
	err bool
}

func (r *reader) need(n int) bool {
	if r.err || n < 0 || r.p+n > len(r.b) || r.p+n < r.p {
		r.err = true
		return false
	}
	return true
}

func (r *reader) u8() uint8 {
	if !r.need(1) {
		return 0
	}
	v := r.b[r.p]
	r.p++
	return v
}

func (r *reader) u16() uint16 {
	if !r.need(2) {
		return 0
	}
	v := be16(r.b[r.p:])
	r.p += 2
	return v
}

func (r *reader) u32() uint32 {
	if !r.need(4) {
		return 0
	}
	v := be32(r.b[r.p:])
	r.p += 4
	return v
}

func (r *reader) bytes(n int) []byte {
	if !r.need(n) {
		return nil
	}
	v := r.b[r.p : r.p+n]
	r.p += n
	return v
}

// base128 reads a UIntBase128 value.
func (r *reader) base128() uint32 {
	var acc uint32
	for i := 0; i < 5; i++ {
		b := r.u8()
		if r.err {
			return 0
		}
		if i == 0 && b == 0x80 {
			r.err = true // leading zeros
			return 0
		}
		if acc&0xFE000000 != 0 {
			r.err = true // overflow
			return 0
		}
		acc = acc<<7 | uint32(b&0x7f)
		if b&0x80 == 0 {
			return acc
		}
	}
	r.err = true
	return 0
}

// u255 reads a 255UInt16 value.
func (r *reader) u255() uint16 {
	c := r.u8()
	switch c {
	case 253:
		return r.u16()
	case 255:
		return uint16(r.u8()) + 253
	case 254:
		return uint16(r.u8()) + 506
	}
	return uint16(c)
}

type w2entry struct {
	tag         uint32
	origLen     uint32
	streamLen   uint32
	transformed bool
	off         int // offset within the decompressed stream
}

func decodeWOFF2(j *job, data []byte) ([]byte, error) {
	r := &reader{b: data}
	if r.u32() != tagWOFF2 {
		return nil, ErrFormat
	}
	flavor := r.u32()
	length := r.u32()
	numTables := int(r.u16())
	r.u16() // reserved
	totalSfnt := r.u32()
	totalComp := r.u32()
	r.bytes(2 + 2 + 4*5) // version, metadata, private
	if r.err || int64(length) != int64(len(data)) {
		return nil, fmt.Errorf("%w: bad header", ErrFormat)
	}
	if numTables == 0 || numTables > maxTables {
		return nil, fmt.Errorf("%w: bad table count", ErrFormat)
	}
	if int64(totalSfnt) > int64(MaxDecodedSize) {
		return nil, ErrTooLarge
	}
	ents := make([]w2entry, numTables)
	var streamTotal, origTotal int64
	for i := range ents {
		flags := r.u8()
		var tag uint32
		if flags&63 == 63 {
			tag = r.u32()
		} else {
			tag = tagValue(knownTags[flags&63])
		}
		ver := flags >> 6
		e := &ents[i]
		e.tag = tag
		e.origLen = r.base128()
		switch tag {
		case tagGlyf, tagLoca:
			switch ver {
			case 0:
				e.transformed = true
			case 3:
			default:
				return nil, fmt.Errorf("%w: bad transform version", ErrFormat)
			}
		case tagHmtx:
			switch ver {
			case 0:
			case 1:
				e.transformed = true
			default:
				return nil, fmt.Errorf("%w: bad transform version", ErrFormat)
			}
		default:
			if ver != 0 {
				return nil, fmt.Errorf("%w: bad transform version", ErrFormat)
			}
		}
		e.streamLen = e.origLen
		if e.transformed {
			e.streamLen = r.base128()
			if tag == tagLoca && e.streamLen != 0 {
				return nil, fmt.Errorf("%w: transformed loca must be empty", ErrFormat)
			}
		}
		if r.err {
			return nil, fmt.Errorf("%w: bad table directory", ErrFormat)
		}
		e.off = int(streamTotal)
		streamTotal += int64(e.streamLen)
		origTotal += int64(e.origLen) + 3
		if streamTotal > int64(MaxDecodedSize) || origTotal > int64(MaxDecodedSize) {
			return nil, ErrTooLarge
		}
	}
	var fonts []fontDef
	tags := make([]uint32, numTables)
	collection := flavor == tagTTCF
	if collection {
		r.u32() // ttc version
		numFonts := int(r.u255())
		if numFonts == 0 || numFonts > maxCollectionFonts || r.err {
			return nil, fmt.Errorf("%w: bad collection header", ErrFormat)
		}
		for i := 0; i < numFonts; i++ {
			nt := int(r.u255())
			fl := r.u32()
			if r.err || nt == 0 || nt > numTables {
				return nil, fmt.Errorf("%w: bad collection font", ErrFormat)
			}
			f := fontDef{flavor: fl, tables: make([]int, nt)}
			for k := range f.tables {
				idx := int(r.u255())
				if idx >= numTables {
					return nil, fmt.Errorf("%w: bad table index", ErrFormat)
				}
				f.tables[k] = idx
				tags[k] = ents[idx].tag
			}
			if r.err {
				return nil, fmt.Errorf("%w: bad collection font", ErrFormat)
			}
			// A repeated index or tag would make buildFonts list (and
			// formerly checksum) one table many times.
			if err := checkUniqueTags(tags[:nt]); err != nil {
				return nil, err
			}
			if err := j.charge(int64(nt)); err != nil {
				return nil, err
			}
			fonts = append(fonts, f)
		}
	} else {
		for i := range ents {
			tags[i] = ents[i].tag
		}
		if err := checkUniqueTags(tags); err != nil {
			return nil, err
		}
		fonts = []fontDef{{flavor: flavor, tables: seq(numTables)}}
	}
	if int64(r.p)+int64(totalComp) > int64(len(data)) {
		return nil, fmt.Errorf("%w: compressed data out of range", ErrFormat)
	}
	if err := j.charge(streamTotal); err != nil {
		return nil, err
	}
	var ctx context.Context
	if j != nil {
		ctx = j.ctx
	}
	stream, err := brotli.DecodeContext(ctx, data[r.p:r.p+int(totalComp)], int(streamTotal))
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("woff2: %w", err)
	}
	if int64(len(stream)) != streamTotal {
		return nil, fmt.Errorf("%w: decompressed size mismatch", ErrFormat)
	}

	// budget is what remains of MaxDecodedSize for the output: the sfnt
	// directories, every table (plus padding) and the reconstruction
	// scratch that outlives one table (xMin arrays). Reconstructed tables
	// are charged before they are allocated, so a collection of many
	// transformed tables, each tiny in the stream but large once rebuilt,
	// fails as soon as the total passes the cap.
	budget := int64(MaxDecodedSize) - sfntDirSize(fonts, collection)
	out := make([]table, numTables)
	done := make([]bool, numTables)
	for i, e := range ents {
		out[i].tag = e.tag
		if !e.transformed {
			out[i].data = stream[e.off : e.off+int(e.streamLen)]
			done[i] = true
			budget -= int64(e.streamLen) + 3
		}
	}
	if budget < 0 {
		return nil, ErrTooLarge
	}
	// xMins of plain glyf/loca tables, computed once per (glyf, loca, head)
	// triple however many collection fonts share them.
	plainXMins := map[[3]int][]int16{}
	for _, f := range fonts {
		find := func(tag uint32) int {
			for _, ti := range f.tables {
				if ents[ti].tag == tag {
					return ti
				}
			}
			return -1
		}
		gi, li, hi := find(tagGlyf), find(tagLoca), find(tagHmtx)
		if (gi >= 0) != (li >= 0) || (gi >= 0 && ents[gi].transformed != ents[li].transformed) {
			return nil, fmt.Errorf("%w: glyf/loca mismatch", ErrFormat)
		}
		var xMins []int16
		if gi >= 0 && ents[gi].transformed && !done[gi] {
			e := ents[gi]
			glyf, loca, longLoca, mins, err := reconstructGlyfJob(j, stream[e.off:e.off+int(e.streamLen)], int(budget))
			if err != nil {
				return nil, err
			}
			budget -= int64(len(glyf)+3) + int64(glyfScratch(len(mins)))
			if budget < 0 {
				return nil, ErrTooLarge
			}
			out[gi].data, out[li].data = glyf, loca
			done[gi], done[li] = true, true
			xMins = mins
			if hd := find(tagHead); hd >= 0 && done[hd] && len(out[hd].data) >= 54 {
				v := uint16(0)
				if longLoca {
					v = 1
				}
				if binary.BigEndian.Uint16(out[hd].data[50:]) != v {
					if err := j.charge(int64(len(out[hd].data))); err != nil {
						return nil, err
					}
					h := append([]byte(nil), out[hd].data...)
					binary.BigEndian.PutUint16(h[50:], v)
					out[hd].data = h
				}
			}
		}
		if hi >= 0 && ents[hi].transformed && !done[hi] {
			if xMins == nil && gi >= 0 && li >= 0 && done[gi] && done[li] {
				if hd := find(tagHead); hd >= 0 && done[hd] {
					key := [3]int{gi, li, hd}
					var ok bool
					if xMins, ok = plainXMins[key]; !ok {
						if err := j.charge(int64(len(out[li].data))); err != nil {
							return nil, err
						}
						xMins = xMinsFromGlyf(out[gi].data, out[li].data, out[hd].data, int(budget))
						budget -= 2 * int64(len(xMins))
						plainXMins[key] = xMins
					}
				}
			}
			hh, mx := find(tagHhea), find(tagMaxp)
			if xMins == nil || hh < 0 || mx < 0 {
				return nil, fmt.Errorf("%w: hmtx transform without glyf", ErrFormat)
			}
			e := ents[hi]
			if err := j.charge(4 * int64(len(xMins))); err != nil {
				return nil, err
			}
			hm, err := reconstructHmtx(stream[e.off:e.off+int(e.streamLen)], out[hh].data, out[mx].data, xMins, int(budget))
			if err != nil {
				return nil, err
			}
			budget -= int64(len(hm)) + 3
			out[hi].data = hm
			done[hi] = true
		}
	}
	for i := range done {
		if !done[i] {
			return nil, fmt.Errorf("%w: unresolved transformed table", ErrFormat)
		}
	}
	return buildFonts(j, fonts, out, collection)
}

// sfntDirSize returns the size of the sfnt header(s) and table
// directories buildFonts will write.
func sfntDirSize(fonts []fontDef, collection bool) int64 {
	var n int64
	if collection {
		n = 12 + 4*int64(len(fonts))
	}
	for _, f := range fonts {
		n += 12 + 16*int64(len(f.tables))
	}
	return n
}

// xMinsFromGlyf extracts per-glyph xMin values from plain glyf/loca tables.
// It returns nil if the tables are unusable or the array (2 bytes per
// glyph) would exceed limit bytes.
func xMinsFromGlyf(glyf, loca, head []byte, limit int) []int16 {
	if len(head) < 54 {
		return nil
	}
	long := be16(head[50:]) != 0
	var n int
	if long {
		n = len(loca)/4 - 1
	} else {
		n = len(loca)/2 - 1
	}
	if n < 0 || n > limit/2 {
		return nil
	}
	mins := make([]int16, n)
	for i := 0; i < n; i++ {
		// int64: long offsets above 2^31 are negative ints on 32-bit.
		var a, b int64
		if long {
			a, b = int64(be32(loca[4*i:])), int64(be32(loca[4*i+4:]))
		} else {
			a, b = 2*int64(be16(loca[2*i:])), 2*int64(be16(loca[2*i+2:]))
		}
		if b > a && a+10 <= int64(len(glyf)) {
			mins[i] = int16(be16(glyf[a+2:]))
		}
	}
	return mins
}

// reconstructHmtx rebuilds an hmtx table from its WOFF2 transform; the
// result may not exceed limit bytes.
func reconstructHmtx(src, hhea, maxp []byte, xMins []int16, limit int) ([]byte, error) {
	if len(hhea) < 36 || len(maxp) < 6 {
		return nil, ErrFormat
	}
	numH := int(be16(hhea[34:]))
	numGlyphs := int(be16(maxp[4:]))
	if numH < 1 || numH > numGlyphs || numGlyphs > len(xMins) {
		return nil, fmt.Errorf("%w: bad hmtx counts", ErrFormat)
	}
	r := &reader{b: src}
	flags := r.u8()
	if flags&^3 != 0 {
		return nil, fmt.Errorf("%w: bad hmtx flags", ErrFormat)
	}
	adv := r.bytes(2 * numH)
	var lsb, lsb2 []byte
	if flags&1 == 0 {
		lsb = r.bytes(2 * numH)
	}
	if flags&2 == 0 {
		lsb2 = r.bytes(2 * (numGlyphs - numH))
	}
	if r.err {
		return nil, fmt.Errorf("%w: truncated hmtx", ErrFormat)
	}
	size := 4*numH + 2*(numGlyphs-numH)
	if size > limit {
		return nil, ErrTooLarge
	}
	out := make([]byte, size)
	for i := 0; i < numH; i++ {
		copy(out[4*i:], adv[2*i:2*i+2])
		if lsb != nil {
			copy(out[4*i+2:], lsb[2*i:2*i+2])
		} else {
			binary.BigEndian.PutUint16(out[4*i+2:], uint16(xMins[i]))
		}
	}
	for i := numH; i < numGlyphs; i++ {
		o := 4*numH + 2*(i-numH)
		if lsb2 != nil {
			copy(out[o:], lsb2[2*(i-numH):2*(i-numH)+2])
		} else {
			binary.BigEndian.PutUint16(out[o:], uint16(xMins[i]))
		}
	}
	return out, nil
}

// reconstructGlyf rebuilds glyf and loca tables from the WOFF2 transformed
// glyf table. It returns per-glyph xMin values for hmtx reconstruction.
// glyf, loca and xMins together may not exceed limit bytes.
func reconstructGlyf(src []byte, limit int) (glyf, loca []byte, longLoca bool, xMins []int16, err error) {
	return reconstructGlyfJob(nil, src, limit)
}

// reconstructGlyfJob is reconstructGlyf charging j for each glyph rebuilt
// (its output bytes and points).
func reconstructGlyfJob(j *job, src []byte, limit int) (glyf, loca []byte, longLoca bool, xMins []int16, err error) {
	h := &reader{b: src}
	h.u16() // reserved
	options := h.u16()
	numGlyphs := int(h.u16())
	indexFormat := h.u16()
	var sizes [7]uint32
	for i := range sizes {
		sizes[i] = h.u32()
	}
	if h.err {
		return nil, nil, false, nil, fmt.Errorf("%w: truncated glyf header", ErrFormat)
	}
	var streams [7]*reader
	p := int64(h.p)
	for i, s := range sizes {
		if p+int64(s) > int64(len(src)) {
			return nil, nil, false, nil, fmt.Errorf("%w: glyf stream out of range", ErrFormat)
		}
		streams[i] = &reader{b: src[p : p+int64(s)]}
		p += int64(s)
	}
	nContourS, nPointsS, flagS, glyphS, compS, bboxS, instrS := streams[0], streams[1], streams[2], streams[3], streams[4], streams[5], streams[6]
	var overlap []byte
	if options&1 != 0 {
		n := (numGlyphs + 7) / 8
		if p+int64(n) > int64(len(src)) {
			return nil, nil, false, nil, fmt.Errorf("%w: overlap bitmap out of range", ErrFormat)
		}
		overlap = src[p : p+int64(n)]
	}
	if len(nContourS.b) < 2*numGlyphs {
		return nil, nil, false, nil, fmt.Errorf("%w: short nContour stream", ErrFormat)
	}
	bboxBitmap := bboxS.bytes(4 * ((numGlyphs + 31) / 32))
	if bboxS.err {
		return nil, nil, false, nil, fmt.Errorf("%w: short bbox stream", ErrFormat)
	}

	// Charge the per-glyph arrays (see glyfScratch) before allocating
	// anything; what is left bounds glyf.
	limit -= glyfScratch(numGlyphs)
	if limit < 0 {
		return nil, nil, false, nil, ErrTooLarge
	}
	offsets := make([]uint32, numGlyphs+1)
	xMins = make([]int16, numGlyphs)
	// Size the glyf buffer from the streams that carry glyph data (not the
	// contour counts, bbox bitmap or trailing bytes), capped by the budget
	// and a fixed ceiling; append grows it for larger fonts.
	if numGlyphs > 0 {
		est := p - int64(h.p) - int64(sizes[0])
		glyf = make([]byte, 0, min(est+est/2, int64(limit), 16<<20))
	}
	var endPts []uint16
	var xs, ys []int32
	var onCurve []bool

	for g := 0; g < numGlyphs; g++ {
		before, pts := len(glyf), 0
		offsets[g] = uint32(before)
		nc := int16(nContourS.u16())
		hasBBox := bboxBitmap[g>>3]&(0x80>>uint(g&7)) != 0
		switch {
		case nc == 0:
			if hasBBox {
				return nil, nil, false, nil, fmt.Errorf("%w: bbox on empty glyph", ErrFormat)
			}
		case nc > 0:
			endPts = endPts[:0]
			total := 0
			for c := 0; c < int(nc); c++ {
				total += int(nPointsS.u255())
				if total > 0xFFFF {
					return nil, nil, false, nil, fmt.Errorf("%w: too many points", ErrFormat)
				}
				endPts = append(endPts, uint16(total-1))
			}
			if nPointsS.err {
				return nil, nil, false, nil, fmt.Errorf("%w: short nPoints stream", ErrFormat)
			}
			pts = total
			flags := flagS.bytes(total)
			if flagS.err {
				return nil, nil, false, nil, fmt.Errorf("%w: short flag stream", ErrFormat)
			}
			xs, ys, onCurve = xs[:0], ys[:0], onCurve[:0]
			var x, y int32
			for _, f := range flags {
				on := f&0x80 == 0
				f &= 0x7f
				var dx, dy int32
				switch {
				case f < 10:
					b0 := int32(glyphS.u8())
					dy = withSign(f, int32(f&14)<<7+b0)
				case f < 20:
					b0 := int32(glyphS.u8())
					dx = withSign(f, int32((f-10)&14)<<7+b0)
				case f < 84:
					b0 := int32(f - 20)
					b1 := int32(glyphS.u8())
					dx = withSign(f, 1+(b0&0x30)+(b1>>4))
					dy = withSign(f>>1, 1+((b0&0x0c)<<2)+(b1&0x0f))
				case f < 120:
					b0 := int32(f - 84)
					d0, d1 := int32(glyphS.u8()), int32(glyphS.u8())
					dx = withSign(f, 1+((b0/12)<<8)+d0)
					dy = withSign(f>>1, 1+(((b0%12)>>2)<<8)+d1)
				case f < 124:
					d0, d1, d2 := int32(glyphS.u8()), int32(glyphS.u8()), int32(glyphS.u8())
					dx = withSign(f, (d0<<4)+(d1>>4))
					dy = withSign(f>>1, ((d1&0x0f)<<8)+d2)
				default:
					d0, d1, d2, d3 := int32(glyphS.u8()), int32(glyphS.u8()), int32(glyphS.u8()), int32(glyphS.u8())
					dx = withSign(f, (d0<<8)+d1)
					dy = withSign(f>>1, (d2<<8)+d3)
				}
				x += dx
				y += dy
				xs = append(xs, x)
				ys = append(ys, y)
				onCurve = append(onCurve, on)
			}
			if glyphS.err {
				return nil, nil, false, nil, fmt.Errorf("%w: short glyph stream", ErrFormat)
			}
			ilen := int(glyphS.u255())
			instr := instrS.bytes(ilen)
			if glyphS.err || instrS.err {
				return nil, nil, false, nil, fmt.Errorf("%w: short instruction stream", ErrFormat)
			}
			var bb [4]int16
			if hasBBox {
				for k := range bb {
					bb[k] = int16(bboxS.u16())
				}
				if bboxS.err {
					return nil, nil, false, nil, fmt.Errorf("%w: short bbox stream", ErrFormat)
				}
			} else if len(xs) > 0 {
				x0, y0, x1, y1 := xs[0], ys[0], xs[0], ys[0]
				for k := range xs {
					x0, x1 = min(x0, xs[k]), max(x1, xs[k])
					y0, y1 = min(y0, ys[k]), max(y1, ys[k])
				}
				bb = [4]int16{int16(x0), int16(y0), int16(x1), int16(y1)}
			}
			xMins[g] = bb[0]
			ov := overlap != nil && overlap[g>>3]&(0x80>>uint(g&7)) != 0
			glyf = writeSimple(glyf, nc, bb, endPts, instr, xs, ys, onCurve, ov)
		case nc == -1:
			if !hasBBox {
				return nil, nil, false, nil, fmt.Errorf("%w: composite without bbox", ErrFormat)
			}
			start := compS.p
			haveInstr := false
			for {
				fl := compS.u16()
				n := 2
				if fl&1 != 0 {
					n += 4
				} else {
					n += 2
				}
				switch {
				case fl&0x08 != 0:
					n += 2
				case fl&0x40 != 0:
					n += 4
				case fl&0x80 != 0:
					n += 8
				}
				compS.bytes(n)
				if compS.err {
					return nil, nil, false, nil, fmt.Errorf("%w: short composite stream", ErrFormat)
				}
				if fl&0x100 != 0 {
					haveInstr = true
				}
				if fl&0x20 == 0 {
					break
				}
			}
			comp := compS.b[start:compS.p]
			var bb [4]int16
			for k := range bb {
				bb[k] = int16(bboxS.u16())
			}
			var instr []byte
			ilen := 0
			if haveInstr {
				ilen = int(glyphS.u255())
				instr = instrS.bytes(ilen)
			}
			if bboxS.err || glyphS.err || instrS.err {
				return nil, nil, false, nil, fmt.Errorf("%w: short stream", ErrFormat)
			}
			xMins[g] = bb[0]
			glyf = append16(glyf, 0xFFFF)
			for _, v := range bb {
				glyf = append16(glyf, uint16(v))
			}
			glyf = append(glyf, comp...)
			if haveInstr {
				glyf = append16(glyf, uint16(ilen))
				glyf = append(glyf, instr...)
			}
		default:
			return nil, nil, false, nil, fmt.Errorf("%w: bad contour count", ErrFormat)
		}
		for len(glyf)&3 != 0 {
			glyf = append(glyf, 0)
		}
		if len(glyf) > limit {
			return nil, nil, false, nil, ErrTooLarge
		}
		if err := j.charge(int64(len(glyf)-before) + 8*int64(pts) + 16); err != nil {
			return nil, nil, false, nil, err
		}
	}
	offsets[numGlyphs] = uint32(len(glyf))
	longLoca = indexFormat != 0 || len(glyf)/2 > 0xFFFF
	if longLoca {
		loca = make([]byte, 4*(numGlyphs+1))
		for i, o := range offsets {
			binary.BigEndian.PutUint32(loca[4*i:], o)
		}
	} else {
		loca = make([]byte, 2*(numGlyphs+1))
		for i, o := range offsets {
			binary.BigEndian.PutUint16(loca[2*i:], uint16(o/2))
		}
	}
	return glyf, loca, longLoca, xMins, nil
}

// glyfScratch is the worst-case size of the per-glyph arrays of
// reconstructGlyf: long loca and the offsets array (4 bytes per entry
// each) and xMins (2 bytes per glyph).
func glyfScratch(numGlyphs int) int {
	return 8*(numGlyphs+1) + 2*numGlyphs
}

func withSign(flag uint8, v int32) int32 {
	if flag&1 != 0 {
		return v
	}
	return -v
}

func append16(b []byte, v uint16) []byte { return append(b, byte(v>>8), byte(v)) }

// writeSimple encodes a simple TrueType glyph.
func writeSimple(out []byte, nc int16, bb [4]int16, endPts []uint16, instr []byte, xs, ys []int32, on []bool, overlap bool) []byte {
	out = append16(out, uint16(nc))
	for _, v := range bb {
		out = append16(out, uint16(v))
	}
	for _, e := range endPts {
		out = append16(out, e)
	}
	out = append16(out, uint16(len(instr)))
	out = append(out, instr...)

	n := len(xs)
	flags := make([]byte, n)
	var px, py int32
	for i := 0; i < n; i++ {
		dx, dy := xs[i]-px, ys[i]-py
		px, py = xs[i], ys[i]
		var f byte
		if on[i] {
			f |= 0x01
		}
		switch {
		case dx == 0:
			f |= 0x10
		case dx > -256 && dx < 256:
			f |= 0x02
			if dx > 0 {
				f |= 0x10
			}
		}
		switch {
		case dy == 0:
			f |= 0x20
		case dy > -256 && dy < 256:
			f |= 0x04
			if dy > 0 {
				f |= 0x20
			}
		}
		if i == 0 && overlap {
			f |= 0x40
		}
		flags[i] = f
	}
	// Flags with run-length compression.
	for i := 0; i < n; {
		f := flags[i]
		run := 0
		for i+1+run < n && flags[i+1+run] == f && run < 255 {
			run++
		}
		if run > 0 {
			out = append(out, f|0x08, byte(run))
		} else {
			out = append(out, f)
		}
		i += 1 + run
	}
	px = 0
	for i := 0; i < n; i++ {
		d := xs[i] - px
		px = xs[i]
		switch {
		case d == 0:
		case d > -256 && d < 256:
			if d < 0 {
				d = -d
			}
			out = append(out, byte(d))
		default:
			out = append16(out, uint16(int16(d)))
		}
	}
	py = 0
	for i := 0; i < n; i++ {
		d := ys[i] - py
		py = ys[i]
		switch {
		case d == 0:
		case d > -256 && d < 256:
			if d < 0 {
				d = -d
			}
			out = append(out, byte(d))
		default:
			out = append16(out, uint16(int16(d)))
		}
	}
	return out
}
