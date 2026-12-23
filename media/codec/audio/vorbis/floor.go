package vorbis

import "math"

// floorState is the per-channel result of floor decode: the floor 1 Y
// values or the floor 0 coefficients and amplitude.
type floorState struct {
	used bool
	y    [maxFloor1Values]int // floor 1 raw Y, then final Y
	step [maxFloor1Values]bool
	// floor 0
	amp  float32
	coef []float32
}

// decodeFloor1 reads the floor 1 Y values (spec 7.2.3). It returns false
// ("unused") at end of packet.
func (s *setup) decodeFloor1(br *bitReader, f *floor1, st *floorState) bool {
	if !br.readBool() || br.eop {
		return false
	}
	st.y[0] = int(br.read(f.ybits))
	st.y[1] = int(br.read(f.ybits))
	off := 2
	for _, c := range f.partClass {
		cdim := f.classDim[c]
		cbits := f.classSub[c]
		csub := 1<<cbits - 1
		cval := 0
		if cbits > 0 {
			cval = s.books[f.classBook[c]].decode(br)
			if cval < 0 {
				return false
			}
		}
		for j := 0; j < cdim; j++ {
			b := f.subBook[c][cval&csub]
			cval >>= cbits
			v := 0
			if b >= 0 {
				v = s.books[b].decode(br)
				if v < 0 {
					return false
				}
			}
			st.y[off+j] = v
		}
		off += cdim
	}
	return !br.eop
}

func renderPoint(x0, y0, x1, y1, x int) int {
	dy := y1 - y0
	adx := x1 - x0
	ady := dy
	if ady < 0 {
		ady = -ady
	}
	off := ady * (x - x0) / adx
	if dy < 0 {
		return y0 - off
	}
	return y0 + off
}

func clampY(y int) int {
	if y < 0 {
		return 0
	}
	if y > 255 {
		return 255
	}
	return y
}

// renderLine multiplies v[x0:x1) (clipped to len(v)) by the floor line
// (spec 9.2.6, as libvorbis' render_line).
func renderLine(x0, y0, x1, y1 int, v []float32) {
	dy := y1 - y0
	adx := x1 - x0
	ady := dy
	if ady < 0 {
		ady = -ady
	}
	base := dy / adx
	sy := base + 1
	if dy < 0 {
		sy = base - 1
	}
	ab := base
	if ab < 0 {
		ab = -ab
	}
	ady -= ab * adx
	n := len(v)
	if x1 > n {
		x1 = n
	}
	x, y, err := x0, y0, 0
	if x < x1 {
		v[x] *= inverseDB[clampY(y)]
	}
	for x++; x < x1; x++ {
		err += ady
		if err >= adx {
			err -= adx
			y += sy
		} else {
			y += base
		}
		v[x] *= inverseDB[y&255] // y stays between the clamped end points
	}
}

// applyFloor1 computes the floor 1 curve (spec 7.2.4) and multiplies it
// into v (n/2 spectral lines).
func applyFloor1(f *floor1, st *floorState, v []float32) {
	nv := len(f.x)
	rng := f.rangeValue
	st.step[0], st.step[1] = true, true
	for i := 2; i < nv; i++ {
		lo, hi := f.low[i], f.high[i]
		pred := renderPoint(f.x[lo], st.y[lo], f.x[hi], st.y[hi], f.x[i])
		val := st.y[i]
		highroom := rng - pred
		lowroom := pred
		room := highroom
		if lowroom < room {
			room = lowroom
		}
		room *= 2
		if val != 0 {
			st.step[lo], st.step[hi], st.step[i] = true, true, true
			if val >= room {
				if highroom > lowroom {
					st.y[i] = val - lowroom + pred
				} else {
					st.y[i] = pred - val + highroom - 1
				}
			} else if val&1 != 0 {
				st.y[i] = pred - (val+1)/2
			} else {
				st.y[i] = pred + val/2
			}
		} else {
			st.step[i] = false
			st.y[i] = pred
		}
	}
	hx, lx := 0, 0
	ly := clampY(st.y[0] * f.mult)
	for _, idx := range f.sorted[1:] {
		if !st.step[idx] {
			continue
		}
		hy := clampY(st.y[idx] * f.mult)
		hx = f.x[idx]
		renderLine(lx, ly, hx, hy, v)
		lx, ly = hx, hy
	}
	if hx < len(v) {
		g := inverseDB[ly]
		for i := hx; i < len(v); i++ {
			v[i] *= g
		}
	}
}

func toBark(x float64) float64 {
	return 13.1*math.Atan(.00074*x) + 2.24*math.Atan(x*x*1.85e-8) + 1e-4*x
}

// floor0Map computes the bark map of a floor 0 for n spectral lines (as
// libvorbis' floor0_map_lazy_init), terminated by -1.
func floor0Map(f *floor0, n int) []int32 {
	m := make([]int32, n+1)
	scale := float32(f.barkMapSize) / float32(toBark(float64(f.rate)/2))
	for j := 0; j < n; j++ {
		val := int(math.Floor(float64(float32(toBark(float64(f.rate)/2/float64(n)*float64(j))) * scale)))
		if val >= f.barkMapSize {
			val = f.barkMapSize - 1
		}
		m[j] = int32(val)
	}
	m[n] = -1
	return m
}

// decodeFloor0 reads floor 0 amplitude and coefficients (spec 6.2.2).
func (s *setup) decodeFloor0(br *bitReader, f *floor0, st *floorState) bool {
	amp := int(br.read(uint(f.ampBits)))
	if amp <= 0 || br.eop {
		return false
	}
	bn := int(br.read(ilog(len(f.books))))
	if br.eop || bn >= len(f.books) {
		return false
	}
	cb := s.books[f.books[bn]]
	if cap(st.coef) < f.order+cb.dim {
		st.coef = make([]float32, 0, f.order+maxBookDims)
	}
	st.coef = st.coef[:0]
	last := float32(0)
	for len(st.coef) < f.order {
		v := cb.decodeVQ(br)
		if v == nil {
			return false
		}
		for _, x := range v {
			st.coef = append(st.coef, x+last)
		}
		last = st.coef[len(st.coef)-1]
	}
	maxv := float32(int(1)<<uint(f.ampBits) - 1)
	st.amp = float32(amp) / maxv * float32(f.ampOffset)
	return true
}

// applyFloor0 computes the floor 0 curve and multiplies it into v.
func applyFloor0(f *floor0, st *floorState, blockflag int, v []float32) {
	mp := f.maps[blockflag]
	n := len(v)
	if len(mp) < n+1 {
		return
	}
	order := f.order
	lsp := st.coef[:order]
	wdel := math.Pi / float64(f.barkMapSize)
	// Cosines of the LSP coefficients (2cos).
	var cosBuf [256]float32
	cs := cosBuf[:order]
	for i, c := range lsp {
		cs[i] = float32(2 * math.Cos(float64(c)))
	}
	ampOff := float32(f.ampOffset)
	for i := 0; i < n; {
		k := mp[i]
		p, q := float32(0.5), float32(0.5)
		w := float32(2 * math.Cos(wdel*float64(k)))
		j := 1
		for ; j < order; j += 2 {
			q *= w - cs[j-1]
			p *= w - cs[j]
		}
		if j == order {
			q *= w - cs[j-1]
			p *= p * (4 - w*w)
			q *= q
		} else {
			p *= p * (2 - w)
			q *= q * (2 + w)
		}
		g := float32(math.Exp(float64(st.amp/float32(math.Sqrt(float64(p+q)))-ampOff) * .11512925))
		if !(g < 1e15) {
			g = 0 // p+q == 0 or NaN coefficients (hostile streams only)
		}
		v[i] *= g
		for i++; i < n && mp[i] == k; i++ {
			v[i] *= g
		}
	}
}
