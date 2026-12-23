package jbig2

import "fmt"

// Pattern dictionaries (6.7, 7.4.4) and halftone regions (6.6, 7.4.5).

func (d *decoder) patternDictSeg(s *segment) error {
	data := s.data
	if len(data) < 7 {
		return errTruncated
	}
	mmr := data[0]&1 != 0
	template := int(data[0]>>1) & 3
	pw, ph := int(data[1]), int(data[2])
	grayMax := int64(be32(data[3:]))
	if pw == 0 || ph == 0 {
		return fmt.Errorf("%w: empty patterns", ErrFormat)
	}
	n := grayMax + 1
	if n > maxPatterns || n*int64(pw) > maxDim {
		return fmt.Errorf("%w: %d patterns", ErrTooLarge, n)
	}
	w := int(n) * pw
	var coll *bitmap
	var err error
	if mmr {
		coll, _, err = d.decodeMMR(data[7:], w, ph)
		if coll == nil {
			return err
		}
	} else {
		if coll, err = d.alloc(w, ph); err != nil {
			return err
		}
		p := genericParams{w: w, h: ph, template: template,
			at: [4]atPixel{{-pw, 0}, {-3, -1}, {2, -2}, {-2, -2}}}
		cx, err := d.contexts(genericContextSize[template])
		if err != nil {
			return err
		}
		decodeGenericArith(newMQ(data[7:]), cx, &p, coll)
	}
	pats := make([]*bitmap, n)
	for i := range pats {
		b, aerr := d.alloc(pw, ph)
		if aerr != nil {
			return aerr
		}
		coll.subInto(b, i*pw, 0)
		if cerr := d.charge(int64(ph) * int64(b.stride+2)); cerr != nil {
			return cerr
		}
		pats[i] = b
	}
	s.patterns = pats
	return err
}

func (d *decoder) halftoneRegionSeg(s *segment) error {
	ri, err := parseRegionInfo(s.data)
	if err != nil {
		return err
	}
	data := s.data[17:]
	if len(data) < 21 {
		return errTruncated
	}
	flags := data[0]
	mmr := flags&1 != 0
	template := int(flags>>1) & 3
	enableSkip := flags&8 != 0
	combOp := int(flags>>4) & 7
	defPixel := int(flags>>7) & 1
	gw, gh := int64(be32(data[1:])), int64(be32(data[5:]))
	gx, gy := int64(int32(be32(data[9:]))), int64(int32(be32(data[13:])))
	rx, ry := int64(be16(data[17:])), int64(be16(data[19:]))
	pos := 21
	var pats []*bitmap
	for _, r := range s.refs {
		if rs := d.lookup(r); rs != nil && rs.typ == segPatternDict {
			pats = append(pats, rs.patterns...)
			if len(pats) > maxPatterns {
				return fmt.Errorf("%w: too many patterns", ErrTooLarge)
			}
		}
	}
	if len(pats) == 0 {
		return fmt.Errorf("%w: halftone region without patterns", ErrFormat)
	}
	// Empty grids still loop over their other dimension.
	cells := max(gw, 1) * max(gh, 1)
	if gw > maxDim || gh > maxDim || cells > d.maxPixels {
		return fmt.Errorf("%w: halftone grid %dx%d", ErrTooLarge, gw, gh)
	}
	if err := d.charge(cells); err != nil {
		return err
	}
	hbpp := ceilLog2(len(pats))
	pw, ph := int64(pats[0].w), int64(pats[0].h)
	region, err := d.alloc(ri.w, ri.h)
	if err != nil {
		return err
	}
	if defPixel != 0 {
		region.fill(1)
	}
	cellPos := func(mg, ng int64) (int64, int64) {
		return (gx + mg*ry + ng*rx) >> 8, (gy + mg*rx - ng*ry) >> 8
	}
	var skip *bitmap
	if enableSkip && !mmr {
		if skip, err = d.alloc(int(gw), int(gh)); err != nil {
			return err
		}
		for mg := int64(0); mg < gh; mg++ {
			for ng := int64(0); ng < gw; ng++ {
				x, y := cellPos(mg, ng)
				if x+pw <= 0 || x >= int64(ri.w) || y+ph <= 0 || y >= int64(ri.h) {
					skip.set(int(ng), int(mg))
				}
			}
		}
	}
	// Gray-scale image decoding (C.5).
	var vals []uint32
	var derr error
	if hbpp > 0 {
		// The gray values cost 32 bits per cell of pixel budget.
		if 32*gw*gh > d.pixLeft {
			return fmt.Errorf("%w: pixel budget exhausted", ErrTooLarge)
		}
		d.pixLeft -= 32 * gw * gh
		vals = make([]uint32, gw*gh)
		var prev *bitmap
		var m *mq
		var cx []byte
		if !mmr {
			m = newMQ(data[pos:])
			if cx, err = d.contexts(genericContextSize[template]); err != nil {
				return err
			}
		}
		ax := 3
		if template >= 2 {
			ax = 2
		}
		for j := hbpp - 1; j >= 0; j-- {
			var plane *bitmap
			if mmr {
				var n int
				plane, n, derr = d.decodeMMR(data[pos:], int(gw), int(gh))
				if plane == nil {
					return derr
				}
				pos += n
				if pos > len(data) {
					pos = len(data)
				}
			} else {
				if plane, err = d.alloc(int(gw), int(gh)); err != nil {
					return err
				}
				p := genericParams{w: int(gw), h: int(gh), template: template, skip: skip,
					at: [4]atPixel{{ax, -1}, {-3, -1}, {2, -2}, {-2, -2}}}
				decodeGenericArith(m, cx, &p, plane)
			}
			if prev != nil {
				for i := range plane.data {
					plane.data[i] ^= prev.data[i]
				}
			}
			prev = plane
			for y := 0; y < int(gh); y++ {
				row := plane.row(y)
				base := y * int(gw)
				for x := 0; x < int(gw); x++ {
					if row[x>>3]&(0x80>>uint(x&7)) != 0 {
						vals[base+x] |= 1 << uint(j)
					}
				}
			}
			if derr != nil {
				break
			}
		}
	}
	// Render the grid (6.6.5.2).
	last := uint32(len(pats) - 1)
	for mg := int64(0); mg < gh; mg++ {
		for ng := int64(0); ng < gw; ng++ {
			var v uint32
			if vals != nil {
				v = vals[mg*gw+ng]
			}
			if v > last {
				v = last
			}
			x, y := cellPos(mg, ng)
			if err := d.charge(compose(region, pats[v], clampCoord(x), clampCoord(y), combOp)); err != nil {
				return err
			}
		}
	}
	if err := d.placeRegion(s, ri, region, isImmediate(s.typ)); err != nil {
		return err
	}
	return derr
}
