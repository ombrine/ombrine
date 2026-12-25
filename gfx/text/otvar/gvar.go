package otvar

// gvar: glyph variations for TrueType outlines.

const (
	maxSharedTuples = 4096
	maxTuples       = 4095 // 12-bit count field
)

type gvarTable struct {
	axisCount int
	shared    [][]float64
	b         []byte
	dataOff   int // glyphVariationDataArrayOffset
	glyphs    int
	long      bool
}

func parseGvar(b []byte, axisCount int) (*gvarTable, error) {
	if len(b) < 20 || be16(b, 0) != 1 {
		return nil, errBad
	}
	if int(be16(b, 4)) != axisCount {
		return nil, errBad
	}
	sc := int(be16(b, 6))
	so := int(be32(b, 8))
	gc := int(be16(b, 12))
	flags := be16(b, 14)
	do := int(be32(b, 16))
	g := &gvarTable{axisCount: axisCount, b: b, dataOff: do, glyphs: gc, long: flags&1 != 0}
	osz := 2
	if g.long {
		osz = 4
	}
	if !has(b, 20, (gc+1)*osz) || do < 0 || do > len(b) {
		return nil, errBad
	}
	if sc > maxSharedTuples || !has(b, so, sc*axisCount*2) {
		return nil, errBad
	}
	g.shared = make([][]float64, sc)
	flat := make([]float64, sc*axisCount)
	for i := 0; i < sc; i++ {
		t := flat[i*axisCount : (i+1)*axisCount : (i+1)*axisCount]
		for a := range t {
			t[a] = f2dot14(be16(b, so+2*(i*axisCount+a)))
		}
		g.shared[i] = t
	}
	return g, nil
}

// glyphData returns the GlyphVariationData of gid (nil if none).
func (g *gvarTable) glyphData(gid int) []byte {
	if g == nil || gid < 0 || gid >= g.glyphs {
		return nil
	}
	var s, e int
	if g.long {
		s, e = int(be32(g.b, 20+4*gid)), int(be32(g.b, 24+4*gid))
	} else {
		s, e = 2*int(be16(g.b, 20+2*gid)), 2*int(be16(g.b, 22+2*gid))
	}
	// Check s against the space after dataOff before adding: on 32-bit
	// platforms be32 offsets can be negative ints.
	rest := len(g.b) - g.dataOff
	if s < 0 || e <= s || s > rest || e-s > rest-s {
		return nil
	}
	return g.b[g.dataOff+s : g.dataOff+e]
}

// readPoints decodes packed point numbers at b[pos:]. all=true means
// "all points of the glyph".
func readPoints(b []byte, pos int) (pts []uint16, all bool, np int, err error) {
	if pos >= len(b) {
		return nil, false, pos, errBad
	}
	c := int(b[pos])
	pos++
	if c == 0 {
		return nil, true, pos, nil
	}
	if c&0x80 != 0 {
		if pos >= len(b) {
			return nil, false, pos, errBad
		}
		c = (c&0x7F)<<8 | int(b[pos])
		pos++
	}
	if c > len(b)-pos { // every point needs at least one byte
		return nil, false, pos, errBad
	}
	pts = make([]uint16, 0, c)
	acc := 0
	for len(pts) < c {
		if pos >= len(b) {
			return nil, false, pos, errBad
		}
		ctl := b[pos]
		pos++
		run := int(ctl&0x7F) + 1
		words := ctl&0x80 != 0
		for j := 0; j < run && len(pts) < c; j++ {
			if words {
				if pos+2 > len(b) {
					return nil, false, pos, errBad
				}
				acc += int(be16(b, pos))
				pos += 2
			} else {
				if pos >= len(b) {
					return nil, false, pos, errBad
				}
				acc += int(b[pos])
				pos++
			}
			pts = append(pts, uint16(acc))
		}
	}
	return pts, false, pos, nil
}

// readDeltas decodes n packed deltas at b[pos:] into out (len(out) >= n).
func readDeltas(b []byte, pos, n int, out []float64) (int, error) {
	i := 0
	for i < n {
		if pos >= len(b) {
			return pos, errBad
		}
		ctl := b[pos]
		pos++
		run := int(ctl&0x3F) + 1
		if run > n-i {
			return pos, errBad
		}
		switch ctl & 0xC0 {
		case 0x80: // zeros
			for j := 0; j < run; j++ {
				out[i] = 0
				i++
			}
		case 0x40: // int16
			if !has(b, pos, 2*run) {
				return pos, errBad
			}
			for j := 0; j < run; j++ {
				out[i] = float64(int16(be16(b, pos)))
				pos += 2
				i++
			}
		case 0xC0: // int32 (DELTAS_ARE_LONGS)
			if !has(b, pos, 4*run) {
				return pos, errBad
			}
			for j := 0; j < run; j++ {
				out[i] = float64(int32(be32(b, pos)))
				pos += 4
				i++
			}
		default: // int8
			if !has(b, pos, run) {
				return pos, errBad
			}
			for j := 0; j < run; j++ {
				out[i] = float64(int8(b[pos]))
				pos++
				i++
			}
		}
	}
	return pos, nil
}

// tupleScalar computes the scalar of a tuple variation at coords.
func tupleScalar(peak, start, end []float64, coords []float64) float64 {
	sc := 1.0
	for i, p := range peak {
		if p == 0 {
			continue
		}
		v := 0.0
		if i < len(coords) {
			v = coords[i]
		}
		if v == p {
			continue
		}
		var s, e float64
		if start != nil {
			s, e = start[i], end[i]
			if s > p || p > e || (s < 0 && e > 0) {
				continue
			}
		} else {
			s, e = min(0, p), max(0, p)
		}
		if v <= s || v >= e {
			return 0
		}
		if v < p {
			sc *= (v - s) / (p - s)
		} else {
			sc *= (e - v) / (e - p)
		}
	}
	return sc
}

// deltas computes the gvar deltas of glyph gid for the points orig (the
// glyph points followed by the 4 phantom points) at coords, adding them to
// dx/dy. ends are the contour end indices for IUP (nil for composite
// glyphs, which never infer deltas). Malformed data stops processing and
// leaves deltas accumulated so far discarded: the caller treats an error as
// "no variation".
func (g *gvarTable) deltas(gid int, coords []float64, orig []Point, ends []int, dx, dy []float64, budget *int) error {
	gd := g.glyphData(gid)
	if len(gd) < 4 {
		return nil
	}
	npts := len(orig)
	tc := be16(gd, 0)
	count := int(tc & 0x0FFF)
	sd := sub(gd, int(be16(gd, 2)))
	if sd == nil {
		return errBad
	}
	pos := 0
	var sharedPts []uint16
	sharedAll := true
	if tc&0x8000 != 0 {
		var err error
		sharedPts, sharedAll, pos, err = readPoints(sd, 0)
		if err != nil {
			return err
		}
		*budget -= len(sharedPts) + 1
		if *budget < 0 {
			return errBudget
		}
	}
	ac := g.axisCount
	peakBuf := make([]float64, ac)
	startBuf := make([]float64, ac)
	endBuf := make([]float64, ac)
	tx := make([]float64, npts)
	ty := make([]float64, npts)
	touched := make([]bool, npts)
	var rx, ry []float64
	hp := 4
	for t := 0; t < count; t++ {
		*budget -= ac + 1
		if *budget < 0 {
			return errBudget
		}
		if !has(gd, hp, 4) {
			return errBad
		}
		size := int(be16(gd, hp))
		tidx := be16(gd, hp+2)
		hp += 4
		var peak, start, end []float64
		if tidx&0x8000 != 0 {
			if !has(gd, hp, 2*ac) {
				return errBad
			}
			for a := 0; a < ac; a++ {
				peakBuf[a] = f2dot14(be16(gd, hp+2*a))
			}
			hp += 2 * ac
			peak = peakBuf
		} else {
			i := int(tidx & 0x0FFF)
			if i >= len(g.shared) {
				return errBad
			}
			peak = g.shared[i]
		}
		if tidx&0x4000 != 0 {
			if !has(gd, hp, 4*ac) {
				return errBad
			}
			for a := 0; a < ac; a++ {
				startBuf[a] = f2dot14(be16(gd, hp+2*a))
				endBuf[a] = f2dot14(be16(gd, hp+2*ac+2*a))
			}
			hp += 4 * ac
			start, end = startBuf, endBuf
		}
		if !has(sd, pos, size) {
			return errBad
		}
		td := sd[pos : pos+size]
		pos += size
		sc := tupleScalar(peak, start, end, coords)
		if sc == 0 {
			continue
		}
		pts, all := sharedPts, sharedAll
		q := 0
		if tidx&0x2000 != 0 {
			var err error
			pts, all, q, err = readPoints(td, 0)
			if err != nil {
				return err
			}
		}
		n := len(pts)
		if all {
			n = npts
		}
		*budget -= n + npts
		if *budget < 0 {
			return errBudget
		}
		if cap(rx) < n {
			rx = make([]float64, n)
			ry = make([]float64, n)
		}
		rx, ry = rx[:n], ry[:n]
		var err error
		if q, err = readDeltas(td, q, n, rx); err != nil {
			return err
		}
		if _, err = readDeltas(td, q, n, ry); err != nil {
			return err
		}
		if all {
			for i := 0; i < npts; i++ {
				dx[i] += sc * rx[i]
				dy[i] += sc * ry[i]
			}
			continue
		}
		clear(touched)
		nt := 0
		for k, p := range pts {
			if int(p) >= npts {
				continue
			}
			if !touched[p] {
				nt++
			}
			touched[p] = true
			tx[p], ty[p] = rx[k], ry[k]
		}
		if ends != nil && nt < npts {
			iup(orig, ends, touched, tx, ty)
		}
		for i := 0; i < npts; i++ {
			if touched[i] {
				dx[i] += sc * tx[i]
				dy[i] += sc * ty[i]
			}
		}
	}
	return nil
}

// iup infers deltas of untouched points per contour (marking them touched
// when inferred). Points past the last contour (phantoms) are untouched.
func iup(orig []Point, ends []int, touched []bool, dx, dy []float64) {
	s := 0
	for _, e := range ends {
		if e >= len(orig) || e < s {
			return
		}
		iupContour(orig, touched, dx, dy, s, e)
		s = e + 1
	}
}

func iupContour(orig []Point, touched []bool, dx, dy []float64, s, e int) {
	first := -1
	for i := s; i <= e; i++ {
		if touched[i] {
			first = i
			break
		}
	}
	if first < 0 {
		return
	}
	n := e - s + 1
	next := func(i int) int {
		if i == e {
			return s
		}
		return i + 1
	}
	i := first
	for {
		j := next(i)
		for j != first && !touched[j] {
			j = next(j)
		}
		// interpolate the untouched points strictly between i and j
		for k, c := next(i), 0; k != j && c < n; k, c = next(k), c+1 {
			if touched[k] && k != first {
				break
			}
			dx[k] = iup1(orig[k].X, orig[i].X, orig[j].X, dx[i], dx[j])
			dy[k] = iup1(orig[k].Y, orig[i].Y, orig[j].Y, dy[i], dy[j])
		}
		if j == first {
			break
		}
		i = j
	}
	for k := s; k <= e; k++ {
		touched[k] = true
	}
}

func iup1(p, a, b, da, db float64) float64 {
	if a == b {
		if da == db {
			return da
		}
		return 0
	}
	if a > b {
		a, b, da, db = b, a, db, da
	}
	if p <= a {
		return da
	}
	if p >= b {
		return db
	}
	return da + (p-a)*(db-da)/(b-a)
}
