package jpx

// Inverse discrete wavelet transforms (Annex F): 5/3 reversible on int32,
// 9/7 irreversible on float32. Each level reconstructs resolution r from
// the Mallat layout (LL of r-1 top-left, HL right, LH below, HH
// bottom-right) in place: rows first (HOR_SR), then columns (VER_SR), with
// periodic symmetric extension and the parity of the resolution origin
// handled as in F.3.

const (
	dwtStrip = 32 // columns per vertical strip
	pad53    = 2
	pad97    = 4

	alpha97 = -1.586134342059924
	beta97  = -0.052980118572961
	gamma97 = 0.882911075530934
	delta97 = 0.443506852043971
	k97     = 1.230174104914001
)

// reflect maps an extended index into [0, n) by whole-sample symmetric
// extension (F.3.7, PSE).
func reflect(i, n int) int {
	if n == 1 {
		return 0
	}
	p := 2 * (n - 1)
	i %= p
	if i < 0 {
		i += p
	}
	if i >= n {
		i = p - i
	}
	return i
}

type level struct {
	rw, rh, casx, casy int
}

func (tc *tileComp) levels() []level {
	var lv []level
	for r := 1; r < tc.dres; r++ {
		res := &tc.res[r]
		lv = append(lv, level{int(res.x1 - res.x0), int(res.y1 - res.y0), int(res.x0 & 1), int(res.y0 & 1)})
	}
	return lv
}

func (d *decoder) idwt53(tc *tileComp) {
	buf, bw := tc.ibuf, tc.bw
	for _, lv := range tc.levels() {
		if lv.rw == 0 || lv.rh == 0 {
			continue
		}
		// strip stride is min(dwtStrip, rw): a narrow, tall band must not
		// allocate dwtStrip columns per row (1×N images: 32× amplification)
		need := max(lv.rw+2*pad53, (lv.rh+2*pad53)*min(dwtStrip, lv.rw))
		if cap(d.dwtI) < need {
			d.dwtI = make([]int32, need)
		}
		tmp := d.dwtI[:need]
		for y := 0; y < lv.rh; y++ {
			lift53(buf[y*bw:y*bw+lv.rw], lv.casx, tmp)
		}
		for x0 := 0; x0 < lv.rw; x0 += dwtStrip {
			vert53(buf, bw, x0, min(dwtStrip, lv.rw-x0), lv.rh, lv.casy, tmp)
		}
	}
}

func lift53(row []int32, cas int, tmp []int32) {
	n := len(row)
	if n == 1 {
		if cas == 1 {
			row[0] /= 2
		}
		return
	}
	const P = pad53
	x := tmp[:n+2*P]
	nl := (n + 1 - cas) / 2
	for k := 0; k < nl; k++ {
		x[P+2*k+cas] = row[k]
	}
	for k := 0; k < n-nl; k++ {
		x[P+2*k+1-cas] = row[nl+k]
	}
	for k := 1; k <= P; k++ {
		x[P-k] = x[P+reflect(-k, n)]
		x[P+n-1+k] = x[P+reflect(n-1+k, n)]
	}
	// low samples sit at local indices i with (i+cas) even
	for i := -cas; i < n+1; i += 2 {
		j := P + i
		x[j] -= (x[j-1] + x[j+1] + 2) >> 2
	}
	for i := 1 - cas; i < n; i += 2 {
		j := P + i
		x[j] += (x[j-1] + x[j+1]) >> 1
	}
	copy(row, x[P:P+n])
}

func vert53(buf []int32, bw, x0, sw, n, cas int, tmp []int32) {
	if n == 1 {
		if cas == 1 {
			for x := x0; x < x0+sw; x++ {
				buf[x] /= 2
			}
		}
		return
	}
	const P = pad53
	S := sw // row stride of tmp (sw <= dwtStrip)
	nl := (n + 1 - cas) / 2
	for k := 0; k < n; k++ {
		var dst int
		if k < nl {
			dst = 2*k + cas
		} else {
			dst = 2*(k-nl) + 1 - cas
		}
		copy(tmp[(P+dst)*S:(P+dst)*S+sw], buf[k*bw+x0:k*bw+x0+sw])
	}
	for k := 1; k <= P; k++ {
		s := P + reflect(-k, n)
		copy(tmp[(P-k)*S:(P-k)*S+sw], tmp[s*S:s*S+sw])
		s = P + reflect(n-1+k, n)
		copy(tmp[(P+n-1+k)*S:(P+n-1+k)*S+sw], tmp[s*S:s*S+sw])
	}
	for i := -cas; i < n+1; i += 2 {
		j := (P + i) * S
		a, c, b := tmp[j-S:j-S+sw], tmp[j:j+sw], tmp[j+S:j+S+sw]
		for x := range c {
			c[x] -= (a[x] + b[x] + 2) >> 2
		}
	}
	for i := 1 - cas; i < n; i += 2 {
		j := (P + i) * S
		a, c, b := tmp[j-S:j-S+sw], tmp[j:j+sw], tmp[j+S:j+S+sw]
		for x := range c {
			c[x] += (a[x] + b[x]) >> 1
		}
	}
	for k := 0; k < n; k++ {
		copy(buf[k*bw+x0:k*bw+x0+sw], tmp[(P+k)*S:(P+k)*S+sw])
	}
}

func (d *decoder) idwt97(tc *tileComp) {
	buf, bw := tc.fbuf, tc.bw
	for _, lv := range tc.levels() {
		if lv.rw == 0 || lv.rh == 0 {
			continue
		}
		need := max(lv.rw+2*pad97, (lv.rh+2*pad97)*min(dwtStrip, lv.rw))
		if cap(d.dwtF) < need {
			d.dwtF = make([]float32, need)
		}
		tmp := d.dwtF[:need]
		for y := 0; y < lv.rh; y++ {
			lift97(buf[y*bw:y*bw+lv.rw], lv.casx, tmp)
		}
		for x0 := 0; x0 < lv.rw; x0 += dwtStrip {
			vert97(buf, bw, x0, min(dwtStrip, lv.rw-x0), lv.rh, lv.casy, tmp)
		}
	}
}

func lift97(row []float32, cas int, tmp []float32) {
	n := len(row)
	if n == 1 {
		if cas == 1 {
			row[0] *= 0.5
		}
		return
	}
	const P = pad97
	x := tmp[:n+2*P]
	nl := (n + 1 - cas) / 2
	for k := 0; k < nl; k++ {
		x[P+2*k+cas] = row[k]
	}
	for k := 0; k < n-nl; k++ {
		x[P+2*k+1-cas] = row[nl+k]
	}
	for k := 1; k <= P; k++ {
		x[P-k] = x[P+reflect(-k, n)]
		x[P+n-1+k] = x[P+reflect(n-1+k, n)]
	}
	// lo is the first extended index (>= 0) holding a low sample.
	lo := cas & 1 // (P + i + cas) even with P even  <=>  (j+cas) even
	for j := lo; j < n+2*P; j += 2 {
		x[j] *= k97
	}
	for j := lo ^ 1; j < n+2*P; j += 2 {
		x[j] *= 1 / k97
	}
	step97(x, P-3+parityFix(P-3, lo), n+P+3, delta97)
	step97(x, P-2+parityFix(P-2, lo^1), n+P+2, gamma97)
	step97(x, P-1+parityFix(P-1, lo), n+P+1, beta97)
	step97(x, P+parityFix(P, lo^1), n+P, alpha97)
	copy(row, x[P:P+n])
}

// parityFix returns 0 or 1 so that j+parityFix(j, par) has parity par.
func parityFix(j, par int) int { return (j ^ par) & 1 }

func step97(x []float32, from, to int, c float32) {
	for j := from; j < to; j += 2 {
		x[j] -= c * (x[j-1] + x[j+1])
	}
}

func vert97(buf []float32, bw, x0, sw, n, cas int, tmp []float32) {
	if n == 1 {
		if cas == 1 {
			for x := x0; x < x0+sw; x++ {
				buf[x] *= 0.5
			}
		}
		return
	}
	const P = pad97
	S := sw // row stride of tmp (sw <= dwtStrip)
	nl := (n + 1 - cas) / 2
	for k := 0; k < n; k++ {
		var dst int
		if k < nl {
			dst = 2*k + cas
		} else {
			dst = 2*(k-nl) + 1 - cas
		}
		copy(tmp[(P+dst)*S:(P+dst)*S+sw], buf[k*bw+x0:k*bw+x0+sw])
	}
	for k := 1; k <= P; k++ {
		s := P + reflect(-k, n)
		copy(tmp[(P-k)*S:(P-k)*S+sw], tmp[s*S:s*S+sw])
		s = P + reflect(n-1+k, n)
		copy(tmp[(P+n-1+k)*S:(P+n-1+k)*S+sw], tmp[s*S:s*S+sw])
	}
	lo := cas & 1
	for j := 0; j < n+2*P; j++ {
		f := float32(k97)
		if j&1 != lo {
			f = 1 / k97
		}
		r := tmp[j*S : j*S+sw]
		for x := range r {
			r[x] *= f
		}
	}
	vstep97(tmp, S, sw, P-3+parityFix(P-3, lo), n+P+3, delta97)
	vstep97(tmp, S, sw, P-2+parityFix(P-2, lo^1), n+P+2, gamma97)
	vstep97(tmp, S, sw, P-1+parityFix(P-1, lo), n+P+1, beta97)
	vstep97(tmp, S, sw, P+parityFix(P, lo^1), n+P, alpha97)
	for k := 0; k < n; k++ {
		copy(buf[k*bw+x0:k*bw+x0+sw], tmp[(P+k)*S:(P+k)*S+sw])
	}
}

func vstep97(tmp []float32, S, sw, from, to int, c float32) {
	for j := from; j < to; j += 2 {
		a, m, b := tmp[(j-1)*S:(j-1)*S+sw], tmp[j*S:j*S+sw], tmp[(j+1)*S:(j+1)*S+sw]
		for x := range m {
			m[x] -= c * (a[x] + b[x])
		}
	}
}
