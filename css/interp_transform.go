package css

import (
	"math"

	"browser/internal/geom"
)

// Transform interpolation and accumulation (CSS Transforms 2 §16-17).
//
// Two lists are padded to the same length with identity functions, then
// interpolated function by function while the functions at the same
// position share a primitive (translate*, scale*, rotate about the same
// axis, skew*, perspective, matrix); the remaining functions are
// interpolated as matrices (2D decomposition when both are 2D, 3D
// decomposition with quaternions otherwise). When a remaining part has
// percentages the matrix interpolation is deferred to the time the
// reference box is known (TfInterp).

// TransformInterp is a deferred matrix interpolation between two lists
// whose matrices depend on the reference box (percentages).
type TransformInterp struct {
	From, To TransformList
	T        float64
}

// maxTransformFuncs bounds the lists an interpolation works on.
const maxTransformFuncs = 256

// InterpolateTransformList interpolates two computed transform lists at
// progress t (CSS Transforms 2 §16-17). Pure and safe to call off the
// style/layout goroutine on immutable lists.
func InterpolateTransformList(a, b TransformList, t float64) (TransformList, bool) {
	return interpTransformList(a, b, t)
}

// CloneTransformList returns a deep copy of l so callers on another
// goroutine cannot share mutable backing slices with ComputedStyle.
func CloneTransformList(l TransformList) TransformList {
	return cloneTransformListDepth(l, 0)
}

func cloneTransformListDepth(l TransformList, depth int) TransformList {
	if len(l) == 0 || depth > 16 {
		return nil
	}
	if len(l) > maxTransformFuncs {
		l = l[:maxTransformFuncs]
	}
	out := make(TransformList, len(l))
	for i, f := range l {
		if len(f.N) > 0 {
			f.N = append([]float64(nil), f.N...)
		}
		if f.Interp != nil {
			f.Interp = &TransformInterp{
				From: cloneTransformListDepth(f.Interp.From, depth+1),
				To:   cloneTransformListDepth(f.Interp.To, depth+1),
				T:    f.Interp.T,
			}
		}
		out[i] = f
	}
	return out
}

// interpTransformList interpolates two computed transform lists.
func interpTransformList(a, b TransformList, t float64) (TransformList, bool) {
	if len(a) == 0 && len(b) == 0 {
		return nil, true
	}
	if len(a) > maxTransformFuncs || len(b) > maxTransformFuncs {
		return nil, false
	}
	a, b = padTransforms(a, b)
	out := make(TransformList, 0, len(a))
	for i := range a {
		f, ok := interpTransformFunc(a[i], b[i], t)
		if !ok {
			rest, ok := interpMatrices(a[i:], b[i:], t)
			if !ok {
				return nil, false
			}
			return append(out, rest), true
		}
		out = append(out, f)
	}
	return out, true
}

// padTransforms pads the shorter list (none included) with identity
// functions matching the longer one's trailing functions.
func padTransforms(a, b TransformList) (TransformList, TransformList) {
	switch {
	case len(a) < len(b):
		a = append(append(TransformList(nil), a...), identityLike(b[len(a):])...)
	case len(b) < len(a):
		b = append(append(TransformList(nil), b...), identityLike(a[len(b):])...)
	}
	return a, b
}

func identityLike(l TransformList) TransformList {
	out := make(TransformList, len(l))
	for i, f := range l {
		out[i] = identityOf(f)
	}
	return out
}

func identityOf(f TransformFunc) TransformFunc {
	g := TransformFunc{Kind: f.Kind}
	for k := range g.L {
		g.L[k] = Px(0)
	}
	switch f.Kind {
	case TfScale, TfScaleX, TfScaleY, TfScaleZ, TfScale3d:
		g.N = make([]float64, len(f.N))
		for k := range g.N {
			g.N[k] = 1
		}
	case TfMatrix:
		g.N = []float64{1, 0, 0, 1, 0, 0}
	case TfMatrix3d:
		g.N = append([]float64(nil), Identity4[:]...)
	case TfRotate3d:
		if len(f.N) >= 3 {
			g.N = []float64{f.N[0], f.N[1], f.N[2], 0}
		} else {
			g.N = []float64{0, 0, 1, 0}
		}
	case TfPerspective:
		g.L[0] = LengthNone
	case TfInterp:
		g.Kind = TfMatrix
		g.N = []float64{1, 0, 0, 1, 0, 0}
	default:
		g.N = make([]float64, len(f.N))
	}
	return g
}

func tfN(f TransformFunc, i int, def float64) float64 {
	if i < len(f.N) {
		return f.N[i]
	}
	return def
}

func tfIs3D(f TransformFunc) bool {
	switch f.Kind {
	case TfTranslateZ, TfTranslate3d, TfScaleZ, TfScale3d, TfRotateX, TfRotateY, TfRotate3d, TfMatrix3d, TfPerspective:
		return true
	case TfInterp:
		return f.Interp != nil && (f.Interp.From.Has3D() || f.Interp.To.Has3D())
	}
	return false
}

// translate3dOf returns the translation of a translate* function.
func translate3dOf(f TransformFunc) (x, y, z Length, ok bool) {
	zero := Px(0)
	switch f.Kind {
	case TfTranslate:
		return f.L[0], f.L[1], zero, true
	case TfTranslateX:
		return f.L[0], zero, zero, true
	case TfTranslateY:
		return zero, f.L[0], zero, true
	case TfTranslateZ:
		return zero, zero, f.L[0], true
	case TfTranslate3d:
		return f.L[0], f.L[1], f.L[2], true
	}
	return zero, zero, zero, false
}

func scale3dOf(f TransformFunc) (x, y, z float64, ok bool) {
	switch f.Kind {
	case TfScale:
		return tfN(f, 0, 1), tfN(f, 1, tfN(f, 0, 1)), 1, true
	case TfScaleX:
		return tfN(f, 0, 1), 1, 1, true
	case TfScaleY:
		return 1, tfN(f, 0, 1), 1, true
	case TfScaleZ:
		return 1, 1, tfN(f, 0, 1), true
	case TfScale3d:
		return tfN(f, 0, 1), tfN(f, 1, 1), tfN(f, 2, 1), true
	}
	return 1, 1, 1, false
}

// rotationOf returns the axis and angle (degrees) of a rotate* function.
func rotationOf(f TransformFunc) (x, y, z, ang float64, ok bool) {
	switch f.Kind {
	case TfRotate, TfRotateZ:
		return 0, 0, 1, tfN(f, 0, 0), true
	case TfRotateX:
		return 1, 0, 0, tfN(f, 0, 0), true
	case TfRotateY:
		return 0, 1, 0, tfN(f, 0, 0), true
	case TfRotate3d:
		return tfN(f, 0, 0), tfN(f, 1, 0), tfN(f, 2, 1), tfN(f, 3, 0), true
	}
	return 0, 0, 1, 0, false
}

func skewOf(f TransformFunc) (x, y float64, ok bool) {
	switch f.Kind {
	case TfSkew:
		return tfN(f, 0, 0), tfN(f, 1, 0), true
	case TfSkewX:
		return tfN(f, 0, 0), 0, true
	case TfSkewY:
		return 0, tfN(f, 0, 0), true
	}
	return 0, 0, false
}

func normAxis(x, y, z float64) (float64, float64, float64, bool) {
	l := math.Sqrt(x*x + y*y + z*z)
	if !(l > 0) || math.IsInf(l, 0) {
		return 0, 0, 1, false
	}
	return x / l, y / l, z / l, true
}

func sameAxis(ax, ay, az, bx, by, bz float64) bool {
	ax, ay, az, ok1 := normAxis(ax, ay, az)
	bx, by, bz, ok2 := normAxis(bx, by, bz)
	const eps = 1e-9
	return ok1 && ok2 && math.Abs(ax-bx) < eps && math.Abs(ay-by) < eps && math.Abs(az-bz) < eps
}

// interpTransformFunc interpolates two functions sharing a primitive; ok
// is false when they don't.
func interpTransformFunc(a, b TransformFunc, t float64) (TransformFunc, bool) {
	if a.Kind == TfInterp || b.Kind == TfInterp {
		return TransformFunc{}, false
	}
	if ax, ay, az, ok := translate3dOf(a); ok {
		bx, by, bz, ok := translate3dOf(b)
		if !ok {
			return TransformFunc{}, false
		}
		x, ok1 := interpLength(ax, bx, t)
		y, ok2 := interpLength(ay, by, t)
		z, ok3 := interpLength(az, bz, t)
		if !ok1 || !ok2 || !ok3 {
			return TransformFunc{}, false
		}
		if a.Kind == b.Kind {
			f := TransformFunc{Kind: a.Kind}
			switch a.Kind {
			case TfTranslateX:
				f.L[0] = x
			case TfTranslateY:
				f.L[0] = y
			case TfTranslateZ:
				f.L[0] = z
			default:
				f.L = [3]Length{x, y, z}
			}
			return f, true
		}
		if tfIs3D(a) || tfIs3D(b) {
			return TransformFunc{Kind: TfTranslate3d, L: [3]Length{x, y, z}}, true
		}
		return TransformFunc{Kind: TfTranslate, L: [3]Length{x, y, Px(0)}}, true
	}
	if ax, ay, az, ok := scale3dOf(a); ok {
		bx, by, bz, ok := scale3dOf(b)
		if !ok {
			return TransformFunc{}, false
		}
		x, y, z := lerp(ax, bx, t), lerp(ay, by, t), lerp(az, bz, t)
		if a.Kind == b.Kind {
			switch a.Kind {
			case TfScaleX:
				return TransformFunc{Kind: a.Kind, N: []float64{x}}, true
			case TfScaleY:
				return TransformFunc{Kind: a.Kind, N: []float64{y}}, true
			case TfScaleZ:
				return TransformFunc{Kind: a.Kind, N: []float64{z}}, true
			}
		}
		if tfIs3D(a) || tfIs3D(b) {
			return TransformFunc{Kind: TfScale3d, N: []float64{x, y, z}}, true
		}
		return TransformFunc{Kind: TfScale, N: []float64{x, y}}, true
	}
	if ax, ay, az, aa, ok := rotationOf(a); ok {
		bx, by, bz, ba, ok := rotationOf(b)
		if !ok {
			return TransformFunc{}, false
		}
		if a.Kind == b.Kind && a.Kind != TfRotate3d {
			return TransformFunc{Kind: a.Kind, N: []float64{lerp(aa, ba, t)}}, true
		}
		if !tfIs3D(a) && !tfIs3D(b) {
			return TransformFunc{Kind: TfRotate, N: []float64{lerp(aa, ba, t)}}, true
		}
		switch {
		case sameAxis(ax, ay, az, bx, by, bz):
		case aa == 0:
			ax, ay, az = bx, by, bz
		case ba == 0:
			bx, by, bz = ax, ay, az
		default:
			x, y, z, ang, ok := slerpRotations(ax, ay, az, aa, bx, by, bz, ba, t)
			if !ok {
				return TransformFunc{}, false
			}
			return TransformFunc{Kind: TfRotate3d, N: []float64{x, y, z, ang}}, true
		}
		x, y, z, _ := normAxis(ax, ay, az)
		return TransformFunc{Kind: TfRotate3d, N: []float64{x, y, z, lerp(aa, ba, t)}}, true
	}
	if ax, ay, ok := skewOf(a); ok {
		// skewX(), skewY() and skew() only match themselves (they are not
		// derived from a common primitive)
		bx, by, _ := skewOf(b)
		if a.Kind != b.Kind {
			return TransformFunc{}, false
		}
		x, y := lerp(ax, bx, t), lerp(ay, by, t)
		switch a.Kind {
		case TfSkewX:
			return TransformFunc{Kind: a.Kind, N: []float64{x}}, true
		case TfSkewY:
			return TransformFunc{Kind: a.Kind, N: []float64{y}}, true
		}
		return TransformFunc{Kind: TfSkew, N: []float64{x, y}}, true
	}
	if (a.Kind == TfMatrix || a.Kind == TfMatrix3d) && (b.Kind == TfMatrix || b.Kind == TfMatrix3d) {
		// matched matrix functions interpolate on their own (they don't
		// collapse the functions after them)
		is3D := a.Kind == TfMatrix3d || b.Kind == TfMatrix3d
		m, ok := blendMatrices(a.Matrix4(0, 0), b.Matrix4(0, 0), t, is3D)
		if !ok {
			return TransformFunc{}, false
		}
		f := matrixFunc(m)
		if is3D && f.Kind == TfMatrix {
			f = TransformFunc{Kind: TfMatrix3d, N: append([]float64(nil), m[:]...)}
		}
		return f, true
	}
	if a.Kind == TfPerspective && b.Kind == TfPerspective {
		inv := func(l Length) float64 {
			if l.Unit != UnitPx {
				return 0 // none
			}
			return 1 / math.Max(l.Value, 1)
		}
		p := lerp(inv(a.L[0]), inv(b.L[0]), t)
		f := TransformFunc{Kind: TfPerspective, L: [3]Length{LengthNone, Px(0), Px(0)}}
		if p > 0 && !math.IsInf(p, 0) && p == p {
			f.L[0] = Px(1 / p)
		}
		return f, true
	}
	return TransformFunc{}, false
}

// slerpRotations interpolates two axis-angle rotations as quaternions.
func slerpRotations(ax, ay, az, aa, bx, by, bz, ba, t float64) (x, y, z, ang float64, ok bool) {
	qa := quatOf(ax, ay, az, aa)
	qb := quatOf(bx, by, bz, ba)
	q := slerp(qa, qb, t)
	w := math.Max(-1, math.Min(1, q[3]))
	ang = 2 * math.Acos(w) * 180 / math.Pi
	s := math.Sqrt(1 - w*w)
	if s < 1e-12 {
		return 0, 0, 1, 0, true
	}
	return q[0] / s, q[1] / s, q[2] / s, ang, true
}

type quat [4]float64 // x, y, z, w

func quatOf(x, y, z, deg float64) quat {
	x, y, z, _ = normAxis(x, y, z)
	h := deg * math.Pi / 360
	s := math.Sin(h)
	return quat{x * s, y * s, z * s, math.Cos(h)}
}

// slerp is the spherical interpolation of CSS Transforms 2 §17.4, taking
// the shortest path (q and -q are the same rotation) as browsers do.
func slerp(a, b quat, t float64) quat {
	dot := a[0]*b[0] + a[1]*b[1] + a[2]*b[2] + a[3]*b[3]
	if dot < 0 {
		a = quat{-a[0], -a[1], -a[2], -a[3]}
		dot = -dot
	}
	dot = math.Min(1, dot)
	if math.Abs(dot) >= 1-1e-15 {
		return a
	}
	theta := math.Acos(dot)
	w := math.Sin(t*theta) / math.Sqrt(1-dot*dot)
	s := math.Cos(t*theta) - dot*w
	var q quat
	for i := range q {
		q[i] = a[i]*s + b[i]*w
	}
	return q
}

func hasPercentTransforms(l TransformList) bool {
	for _, f := range l {
		if f.Kind == TfInterp {
			if f.Interp != nil && (hasPercentTransforms(f.Interp.From) || hasPercentTransforms(f.Interp.To)) {
				return true
			}
			continue
		}
		for _, x := range f.L {
			if x.HasPercent() {
				return true
			}
		}
	}
	return false
}

// interpMatrices interpolates the remaining parts of two lists as
// matrices (deferred when they depend on the reference box).
func interpMatrices(a, b TransformList, t float64) (TransformFunc, bool) {
	if hasPercentTransforms(a) || hasPercentTransforms(b) {
		// the decomposition must succeed for some box: check with a
		// nominal one
		if _, ok := blendMatrices(a.Matrix4(100, 100), b.Matrix4(100, 100), t, a.Has3D() || b.Has3D()); !ok {
			return TransformFunc{}, false
		}
		return TransformFunc{Kind: TfInterp, Interp: &TransformInterp{From: a, To: b, T: t}}, true
	}
	m, ok := blendMatrices(a.Matrix4(0, 0), b.Matrix4(0, 0), t, a.Has3D() || b.Has3D())
	if !ok {
		return TransformFunc{}, false
	}
	return matrixFunc(m), true
}

func matrixFunc(m Matrix4) TransformFunc {
	if m.IsAffine() {
		return TransformFunc{Kind: TfMatrix, N: []float64{m[0], m[1], m[4], m[5], m[12], m[13]}}
	}
	return TransformFunc{Kind: TfMatrix3d, N: append([]float64(nil), m[:]...)}
}

// blendMatrices interpolates two matrices by decomposition.
func blendMatrices(a, b Matrix4, t float64, is3D bool) (Matrix4, bool) {
	da, ok1 := decomposeMatrix(a, is3D)
	db, ok2 := decomposeMatrix(b, is3D)
	if !ok1 || !ok2 {
		return Matrix4{}, false
	}
	var d decomp3D
	for i := 0; i < 3; i++ {
		d.translate[i] = lerp(da.translate[i], db.translate[i], t)
		d.scale[i] = lerp(da.scale[i], db.scale[i], t)
		d.skew[i] = lerp(da.skew[i], db.skew[i], t)
	}
	for i := 0; i < 4; i++ {
		d.perspective[i] = lerp(da.perspective[i], db.perspective[i], t)
	}
	d.quat = slerp(da.quat, db.quat, t)
	return recompose3D(d), true
}

// decomposeMatrix decomposes a 2D affine matrix with the 2D algorithm
// (translate · rotate · skewX · scale) unless the interpolation is 3D.
func decomposeMatrix(m Matrix4, is3D bool) (decomp3D, bool) {
	if is3D || !m.IsAffine() {
		return decompose3D(m)
	}
	return decompose2D(m.affine())
}

// affine returns the 2D part of an affine matrix.
func (m Matrix4) affine() geom.Matrix {
	return geom.Matrix{A: m[0], B: m[1], C: m[4], D: m[5], E: m[12], F: m[13]}
}

// decompose2D decomposes a 2D affine matrix as translate · rotate ·
// skewX · scale (CSS Transforms 1 §decomposing a 2D matrix, in the form
// browsers use: the rotation becomes a quaternion about z, so 2D and 3D
// decompositions blend alike).
func decompose2D(g geom.Matrix) (decomp3D, bool) {
	d := decomp3D{scale: [3]float64{1, 1, 1}, perspective: [4]float64{0, 0, 0, 1}}
	m11, m12, m21, m22 := g.A, g.B, g.C, g.D
	det := m11*m22 - m12*m21
	if det == 0 || math.IsNaN(det) || math.IsInf(det, 0) {
		return d, false
	}
	d.translate = [3]float64{g.E, g.F, 0}
	if det < 0 {
		if m11 < m22 {
			d.scale[0] = -1
		} else {
			d.scale[1] = -1
		}
	}
	d.scale[0] *= math.Sqrt(m11*m11 + m12*m12)
	m11 /= d.scale[0]
	m12 /= d.scale[0]
	shear := m11*m21 + m12*m22
	m21 -= m11 * shear
	m22 -= m12 * shear
	d.scale[1] *= math.Sqrt(m21*m21 + m22*m22)
	m21 /= d.scale[1]
	m22 /= d.scale[1]
	d.skew[0] = shear / d.scale[1]
	angle := math.Atan2(m12, m11)
	d.quat = quat{0, 0, math.Sin(angle / 2), math.Cos(angle / 2)}
	return d, true
}

type decomp3D struct {
	translate, scale, skew [3]float64
	perspective            [4]float64
	quat                   quat
}

// decompose3D follows CSS Transforms 2 §17.2 "Decomposing a 3D matrix".
// m is column-major: m[c*4+r].
func decompose3D(m Matrix4) (decomp3D, bool) {
	var d decomp3D
	if m[15] == 0 || math.IsNaN(m[15]) {
		return d, false
	}
	for i := range m {
		m[i] /= m[15]
	}
	// perspective matrix: m with the last row cleared
	pm := m
	pm[3], pm[7], pm[11], pm[15] = 0, 0, 0, 1
	inv, ok := pm.inverse()
	if !ok {
		return d, false
	}
	if m[3] != 0 || m[7] != 0 || m[11] != 0 {
		// p = lastRow(m) · inverse(pm)
		row := [4]float64{m[3], m[7], m[11], m[15]}
		for c := 0; c < 4; c++ {
			s := 0.0
			for k := 0; k < 4; k++ {
				s += row[k] * inv[c*4+k]
			}
			d.perspective[c] = s
		}
	} else {
		d.perspective = [4]float64{0, 0, 0, 1}
	}
	d.translate = [3]float64{m[12], m[13], m[14]}
	var row [3][3]float64
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			row[i][j] = m[i*4+j]
		}
	}
	length := func(v [3]float64) float64 { return math.Sqrt(v[0]*v[0] + v[1]*v[1] + v[2]*v[2]) }
	normalize := func(v [3]float64) [3]float64 {
		l := length(v)
		if l == 0 {
			return v
		}
		return [3]float64{v[0] / l, v[1] / l, v[2] / l}
	}
	dot := func(a, b [3]float64) float64 { return a[0]*b[0] + a[1]*b[1] + a[2]*b[2] }
	combine := func(a, b [3]float64, as, bs float64) [3]float64 {
		return [3]float64{a[0]*as + b[0]*bs, a[1]*as + b[1]*bs, a[2]*as + b[2]*bs}
	}
	d.scale[0] = length(row[0])
	row[0] = normalize(row[0])
	d.skew[0] = dot(row[0], row[1])
	row[1] = combine(row[1], row[0], 1, -d.skew[0])
	d.scale[1] = length(row[1])
	row[1] = normalize(row[1])
	if d.scale[1] != 0 {
		d.skew[0] /= d.scale[1]
	}
	d.skew[1] = dot(row[0], row[2])
	row[2] = combine(row[2], row[0], 1, -d.skew[1])
	d.skew[2] = dot(row[1], row[2])
	row[2] = combine(row[2], row[1], 1, -d.skew[2])
	d.scale[2] = length(row[2])
	row[2] = normalize(row[2])
	if d.scale[2] != 0 {
		d.skew[1] /= d.scale[2]
		d.skew[2] /= d.scale[2]
	}
	cross := [3]float64{
		row[1][1]*row[2][2] - row[1][2]*row[2][1],
		row[1][2]*row[2][0] - row[1][0]*row[2][2],
		row[1][0]*row[2][1] - row[1][1]*row[2][0],
	}
	if dot(row[0], cross) < 0 {
		for i := 0; i < 3; i++ {
			d.scale[i] = -d.scale[i]
			for j := 0; j < 3; j++ {
				row[i][j] = -row[i][j]
			}
		}
	}
	// rotation matrix R[r][c] = row[c][r]
	d.quat = quat{
		0.5 * math.Sqrt(math.Max(1+row[0][0]-row[1][1]-row[2][2], 0)),
		0.5 * math.Sqrt(math.Max(1-row[0][0]+row[1][1]-row[2][2], 0)),
		0.5 * math.Sqrt(math.Max(1-row[0][0]-row[1][1]+row[2][2], 0)),
		0.5 * math.Sqrt(math.Max(1+row[0][0]+row[1][1]+row[2][2], 0)),
	}
	if row[2][1] > row[1][2] {
		d.quat[0] = -d.quat[0]
	}
	if row[0][2] > row[2][0] {
		d.quat[1] = -d.quat[1]
	}
	if row[1][0] > row[0][1] {
		d.quat[2] = -d.quat[2]
	}
	for _, v := range d.scale {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return d, false
		}
	}
	return d, true
}

// recompose3D follows CSS Transforms 2 §17.5: perspective · translate ·
// rotate · skew · scale.
func recompose3D(d decomp3D) Matrix4 {
	p := Identity4
	p[3], p[7], p[11], p[15] = d.perspective[0], d.perspective[1], d.perspective[2], d.perspective[3]
	tr := Identity4
	tr[12], tr[13], tr[14] = d.translate[0], d.translate[1], d.translate[2]
	x, y, z, w := d.quat[0], d.quat[1], d.quat[2], d.quat[3]
	r := Identity4
	// R[row][col] stored at r[col*4+row]
	r[0] = 1 - 2*(y*y+z*z)
	r[1] = 2 * (x*y + z*w)
	r[2] = 2 * (x*z - y*w)
	r[4] = 2 * (x*y - z*w)
	r[5] = 1 - 2*(x*x+z*z)
	r[6] = 2 * (y*z + x*w)
	r[8] = 2 * (x*z + y*w)
	r[9] = 2 * (y*z - x*w)
	r[10] = 1 - 2*(x*x+y*y)
	k := Identity4
	k[4] = d.skew[0] // row 0, col 1
	k[8] = d.skew[1] // row 0, col 2
	k[9] = d.skew[2] // row 1, col 2
	s := Identity4
	s[0], s[5], s[10] = d.scale[0], d.scale[1], d.scale[2]
	return p.Mul(tr).Mul(r).Mul(k).Mul(s)
}

// inverse returns the inverse of m (general 4×4, cofactor expansion).
func (m Matrix4) inverse() (Matrix4, bool) {
	var inv Matrix4
	inv[0] = m[5]*m[10]*m[15] - m[5]*m[11]*m[14] - m[9]*m[6]*m[15] + m[9]*m[7]*m[14] + m[13]*m[6]*m[11] - m[13]*m[7]*m[10]
	inv[4] = -m[4]*m[10]*m[15] + m[4]*m[11]*m[14] + m[8]*m[6]*m[15] - m[8]*m[7]*m[14] - m[12]*m[6]*m[11] + m[12]*m[7]*m[10]
	inv[8] = m[4]*m[9]*m[15] - m[4]*m[11]*m[13] - m[8]*m[5]*m[15] + m[8]*m[7]*m[13] + m[12]*m[5]*m[11] - m[12]*m[7]*m[9]
	inv[12] = -m[4]*m[9]*m[14] + m[4]*m[10]*m[13] + m[8]*m[5]*m[14] - m[8]*m[6]*m[13] - m[12]*m[5]*m[10] + m[12]*m[6]*m[9]
	inv[1] = -m[1]*m[10]*m[15] + m[1]*m[11]*m[14] + m[9]*m[2]*m[15] - m[9]*m[3]*m[14] - m[13]*m[2]*m[11] + m[13]*m[3]*m[10]
	inv[5] = m[0]*m[10]*m[15] - m[0]*m[11]*m[14] - m[8]*m[2]*m[15] + m[8]*m[3]*m[14] + m[12]*m[2]*m[11] - m[12]*m[3]*m[10]
	inv[9] = -m[0]*m[9]*m[15] + m[0]*m[11]*m[13] + m[8]*m[1]*m[15] - m[8]*m[3]*m[13] - m[12]*m[1]*m[11] + m[12]*m[3]*m[9]
	inv[13] = m[0]*m[9]*m[14] - m[0]*m[10]*m[13] - m[8]*m[1]*m[14] + m[8]*m[2]*m[13] + m[12]*m[1]*m[10] - m[12]*m[2]*m[9]
	inv[2] = m[1]*m[6]*m[15] - m[1]*m[7]*m[14] - m[5]*m[2]*m[15] + m[5]*m[3]*m[14] + m[13]*m[2]*m[7] - m[13]*m[3]*m[6]
	inv[6] = -m[0]*m[6]*m[15] + m[0]*m[7]*m[14] + m[4]*m[2]*m[15] - m[4]*m[3]*m[14] - m[12]*m[2]*m[7] + m[12]*m[3]*m[6]
	inv[10] = m[0]*m[5]*m[15] - m[0]*m[7]*m[13] - m[4]*m[1]*m[15] + m[4]*m[3]*m[13] + m[12]*m[1]*m[7] - m[12]*m[3]*m[5]
	inv[14] = -m[0]*m[5]*m[14] + m[0]*m[6]*m[13] + m[4]*m[1]*m[14] - m[4]*m[2]*m[13] - m[12]*m[1]*m[6] + m[12]*m[2]*m[5]
	inv[3] = -m[1]*m[6]*m[11] + m[1]*m[7]*m[10] + m[5]*m[2]*m[11] - m[5]*m[3]*m[10] - m[9]*m[2]*m[7] + m[9]*m[3]*m[6]
	inv[7] = m[0]*m[6]*m[11] - m[0]*m[7]*m[10] - m[4]*m[2]*m[11] + m[4]*m[3]*m[10] + m[8]*m[2]*m[7] - m[8]*m[3]*m[6]
	inv[11] = -m[0]*m[5]*m[11] + m[0]*m[7]*m[9] + m[4]*m[1]*m[11] - m[4]*m[3]*m[9] - m[8]*m[1]*m[7] + m[8]*m[3]*m[5]
	inv[15] = m[0]*m[5]*m[10] - m[0]*m[6]*m[9] - m[4]*m[1]*m[10] + m[4]*m[2]*m[9] + m[8]*m[1]*m[6] - m[8]*m[2]*m[5]
	det := m[0]*inv[0] + m[1]*inv[4] + m[2]*inv[8] + m[3]*inv[12]
	if det == 0 || math.IsNaN(det) || math.IsInf(det, 0) {
		return Matrix4{}, false
	}
	for i := range inv {
		inv[i] /= det
	}
	return inv, true
}

// interpMatrix4 resolves a deferred interpolation for a w×h box.
func (ti *TransformInterp) matrix4(w, h float64, depth int) Matrix4 {
	if ti == nil || depth > 8 {
		return Identity4
	}
	a, b := ti.From.matrix4d(w, h, depth+1), ti.To.matrix4d(w, h, depth+1)
	m, ok := blendMatrices(a, b, ti.T, ti.From.Has3D() || ti.To.Has3D())
	if !ok {
		if ti.T < 0.5 {
			return a
		}
		return b
	}
	return m
}

// ---------------------------------------------------------------------------
// individual transform properties (CSS Transforms 2 §5)

func interpTranslate(a, b Translate, t float64) (any, bool) {
	if a.None && b.None {
		return a, true
	}
	if a.None {
		a = Translate{X: Px(0), Y: Px(0)}
	}
	if b.None {
		b = Translate{X: Px(0), Y: Px(0)}
	}
	x, ok1 := interpLength(a.X, b.X, t)
	y, ok2 := interpLength(a.Y, b.Y, t)
	if !ok1 || !ok2 {
		return nil, false
	}
	return Translate{X: x, Y: y, Z: lerp(a.Z, b.Z, t)}, true
}

func interpScale(a, b Scale, t float64) (any, bool) {
	if a.None && b.None {
		return a, true
	}
	if a.None {
		a = Scale{X: 1, Y: 1, Z: 1}
	}
	if b.None {
		b = Scale{X: 1, Y: 1, Z: 1}
	}
	return Scale{X: lerp(a.X, b.X, t), Y: lerp(a.Y, b.Y, t), Z: lerp(a.Z, b.Z, t)}, true
}

func rotateAxis(r Rotate) (float64, float64, float64) {
	if r.X == 0 && r.Y == 0 {
		if r.Z < 0 {
			return 0, 0, -1
		}
		return 0, 0, 1
	}
	return r.X, r.Y, r.Z
}

func interpRotate(a, b Rotate, t float64) (any, bool) {
	if a.None && b.None {
		return a, true
	}
	if a.None {
		a = Rotate{X: b.X, Y: b.Y, Z: b.Z}
	}
	if b.None {
		b = Rotate{X: a.X, Y: a.Y, Z: a.Z}
	}
	ax, ay, az := rotateAxis(a)
	bx, by, bz := rotateAxis(b)
	// a zero rotation has any axis: use the other one's
	if a.Angle == 0 {
		ax, ay, az = bx, by, bz
	} else if b.Angle == 0 {
		bx, by, bz = ax, ay, az
	}
	if sameAxis(ax, ay, az, bx, by, bz) {
		x, y, z, _ := normAxis(ax, ay, az)
		return Rotate{X: x, Y: y, Z: z, Angle: lerp(a.Angle, b.Angle, t)}, true
	}
	x, y, z, ang, ok := slerpRotations(ax, ay, az, a.Angle, bx, by, bz, b.Angle, t)
	if !ok {
		return nil, false
	}
	return Rotate{X: x, Y: y, Z: z, Angle: ang}, true
}

// ---------------------------------------------------------------------------
// accumulation and addition

// addTransforms is transform addition (list concatenation).
func addTransforms(a, b TransformList) TransformList {
	if len(a)+len(b) > maxTransformFuncs {
		return b
	}
	return append(append(TransformList(nil), a...), b...)
}

// accumulateTransforms accumulates two lists function by function
// (CSS Transforms 2 §16.2); unmatched remainders accumulate as
// decomposed matrices.
// accumulateTransformsN returns value + n × last (iteration composite
// accumulate): per function when the lists match, otherwise on their
// decomposed matrices, where n × last scales each component.
func accumulateTransformsN(last, value TransformList, n float64) (TransformList, bool) {
	if len(last) > maxTransformFuncs || len(value) > maxTransformFuncs || n <= 0 {
		return nil, false
	}
	pl, pv := padTransforms(last, value)
	match := true
	for i := range pl {
		if _, ok := accumulateTransformFunc(pl[i], pv[i]); !ok {
			match = false
			break
		}
	}
	if match || len(last) == 0 || len(value) == 0 {
		scaled := last
		k := int(math.Min(n, 256))
		for i := 1; i < k; i++ {
			r, ok := accumulateTransforms(scaled, last)
			if !ok {
				return nil, false
			}
			scaled = r
		}
		return accumulateTransforms(scaled, value)
	}
	if hasPercentTransforms(last) || hasPercentTransforms(value) {
		return nil, false
	}
	dl, ok1 := decompose3D(last.Matrix4(0, 0))
	dv, ok2 := decompose3D(value.Matrix4(0, 0))
	if !ok1 || !ok2 {
		return nil, false
	}
	var d decomp3D
	for k := 0; k < 3; k++ {
		d.translate[k] = dv.translate[k] + n*dl.translate[k]
		d.scale[k] = dv.scale[k] + n*(dl.scale[k]-1)
		d.skew[k] = dv.skew[k] + n*dl.skew[k]
	}
	for k := 0; k < 3; k++ {
		d.perspective[k] = dv.perspective[k] + n*dl.perspective[k]
	}
	d.perspective[3] = dv.perspective[3] + n*(dl.perspective[3]-1)
	d.quat = quatMul(quatPow(dl.quat, n), dv.quat)
	return TransformList{matrixFunc(recompose3D(d))}, true
}

// quatPow returns the unit quaternion q raised to the power n (its
// rotation angle times n).
func quatPow(q quat, n float64) quat {
	w := math.Max(-1, math.Min(1, q[3]))
	th := math.Acos(w)
	s := math.Sin(th)
	if math.Abs(s) < 1e-12 {
		return quat{0, 0, 0, 1}
	}
	f := math.Sin(n*th) / s
	return quat{q[0] * f, q[1] * f, q[2] * f, math.Cos(n * th)}
}

func accumulateTransforms(a, b TransformList) (TransformList, bool) {
	if len(a) == 0 {
		return b, true
	}
	if len(b) == 0 {
		return a, true
	}
	if len(a) > maxTransformFuncs || len(b) > maxTransformFuncs {
		return nil, false
	}
	a, b = padTransforms(a, b)
	out := make(TransformList, 0, len(a))
	for i := range a {
		f, ok := accumulateTransformFunc(a[i], b[i])
		if !ok {
			if hasPercentTransforms(a[i:]) || hasPercentTransforms(b[i:]) {
				return nil, false
			}
			da, ok1 := decompose3D(a[i:].Matrix4(0, 0))
			db, ok2 := decompose3D(b[i:].Matrix4(0, 0))
			if !ok1 || !ok2 {
				return nil, false
			}
			var d decomp3D
			for k := 0; k < 3; k++ {
				d.translate[k] = da.translate[k] + db.translate[k]
				d.scale[k] = da.scale[k] + db.scale[k] - 1
				d.skew[k] = da.skew[k] + db.skew[k]
			}
			for k := 0; k < 4; k++ {
				d.perspective[k] = da.perspective[k] + db.perspective[k]
			}
			d.perspective[3]--
			d.quat = quatMul(da.quat, db.quat)
			return append(out, matrixFunc(recompose3D(d))), true
		}
		out = append(out, f)
	}
	return out, true
}

func quatMul(a, b quat) quat {
	return quat{
		a[3]*b[0] + a[0]*b[3] + a[1]*b[2] - a[2]*b[1],
		a[3]*b[1] - a[0]*b[2] + a[1]*b[3] + a[2]*b[0],
		a[3]*b[2] + a[0]*b[1] - a[1]*b[0] + a[2]*b[3],
		a[3]*b[3] - a[0]*b[0] - a[1]*b[1] - a[2]*b[2],
	}
}

func accumulateTransformFunc(a, b TransformFunc) (TransformFunc, bool) {
	if a.Kind == TfInterp || b.Kind == TfInterp {
		return TransformFunc{}, false
	}
	if _, _, _, ok := translate3dOf(a); ok {
		if _, _, _, ok := translate3dOf(b); !ok {
			return TransformFunc{}, false
		}
		// a + b == lerp(a, b, ...) with weights 1, 1
		ax, ay, az, _ := translate3dOf(a)
		bx, by, bz, _ := translate3dOf(b)
		add := func(p, q Length) Length {
			if p.Unit == q.Unit && p.Unit != UnitCalc {
				return Length{Value: p.Value + q.Value, Unit: p.Unit}
			}
			return mixLengths(p, 1, q, 1)
		}
		f, _ := interpTransformFunc(a, b, 0)
		x, y, z := add(ax, bx), add(ay, by), add(az, bz)
		switch f.Kind {
		case TfTranslateX:
			f.L[0] = x
		case TfTranslateY:
			f.L[0] = y
		case TfTranslateZ:
			f.L[0] = z
		default:
			f.L = [3]Length{x, y, z}
		}
		return f, true
	}
	if ax, ay, az, ok := scale3dOf(a); ok {
		bx, by, bz, ok := scale3dOf(b)
		if !ok {
			return TransformFunc{}, false
		}
		f, _ := interpTransformFunc(a, b, 0)
		x, y, z := ax+bx-1, ay+by-1, az+bz-1
		switch f.Kind {
		case TfScaleX:
			f.N = []float64{x}
		case TfScaleY:
			f.N = []float64{y}
		case TfScaleZ:
			f.N = []float64{z}
		case TfScale:
			f.N = []float64{x, y}
		default:
			f.N = []float64{x, y, z}
		}
		return f, true
	}
	if ax, ay, az, aa, ok := rotationOf(a); ok {
		bx, by, bz, ba, ok := rotationOf(b)
		if !ok {
			return TransformFunc{}, false
		}
		if !tfIs3D(a) && !tfIs3D(b) {
			return TransformFunc{Kind: a.Kind, N: []float64{aa + ba}}, true
		}
		if sameAxis(ax, ay, az, bx, by, bz) {
			if a.Kind == b.Kind && a.Kind != TfRotate3d {
				return TransformFunc{Kind: a.Kind, N: []float64{aa + ba}}, true
			}
			x, y, z, _ := normAxis(ax, ay, az)
			return TransformFunc{Kind: TfRotate3d, N: []float64{x, y, z, aa + ba}}, true
		}
		return TransformFunc{}, false
	}
	if ax, ay, ok := skewOf(a); ok {
		bx, by, ok := skewOf(b)
		if !ok {
			return TransformFunc{}, false
		}
		f, _ := interpTransformFunc(a, b, 0)
		switch f.Kind {
		case TfSkewX:
			f.N = []float64{ax + bx}
		case TfSkewY:
			f.N = []float64{ay + by}
		default:
			f.N = []float64{ax + bx, ay + by}
		}
		return f, true
	}
	return TransformFunc{}, false
}
