package css

import (
	"math"
	"strings"

	"browser/internal/geom"
)

// TransformKind identifies a transform function.
type TransformKind uint8

const (
	TfMatrix TransformKind = iota
	TfTranslate
	TfTranslateX
	TfTranslateY
	TfTranslateZ
	TfTranslate3d
	TfScale
	TfScaleX
	TfScaleY
	TfScaleZ
	TfScale3d
	TfRotate
	TfRotateX
	TfRotateY
	TfRotateZ
	TfRotate3d
	TfSkew
	TfSkewX
	TfSkewY
	TfMatrix3d
	TfPerspective
)

var transformNames = map[string]TransformKind{
	"matrix": TfMatrix, "translate": TfTranslate, "translatex": TfTranslateX, "translatey": TfTranslateY,
	"translatez": TfTranslateZ, "translate3d": TfTranslate3d, "scale": TfScale, "scalex": TfScaleX,
	"scaley": TfScaleY, "scalez": TfScaleZ, "scale3d": TfScale3d, "rotate": TfRotate, "rotatex": TfRotateX,
	"rotatey": TfRotateY, "rotatez": TfRotateZ, "rotate3d": TfRotate3d, "skew": TfSkew, "skewx": TfSkewX,
	"skewy": TfSkewY, "matrix3d": TfMatrix3d, "perspective": TfPerspective,
}

var transformStrings = []string{"matrix", "translate", "translateX", "translateY", "translateZ", "translate3d",
	"scale", "scaleX", "scaleY", "scaleZ", "scale3d", "rotate", "rotateX", "rotateY", "rotateZ", "rotate3d",
	"skew", "skewX", "skewY", "matrix3d", "perspective"}

// TransformFunc is one transform function. Translation (and perspective)
// arguments are in L; numeric arguments (scale factors, angles in degrees,
// matrix entries, rotate3d axis) in N.
type TransformFunc struct {
	Kind TransformKind
	L    [3]Length
	N    []float64
}

// TransformList is a computed transform (nil = none).
type TransformList []TransformFunc

func (t TransformList) String() string {
	if len(t) == 0 {
		return "none"
	}
	parts := make([]string, len(t))
	for i, f := range t {
		parts[i] = f.String()
	}
	return strings.Join(parts, " ")
}

func (f TransformFunc) String() string {
	var args []string
	switch f.Kind {
	case TfTranslate:
		args = []string{f.L[0].String(), f.L[1].String()}
	case TfTranslateX, TfTranslateY, TfTranslateZ, TfPerspective:
		args = []string{f.L[0].String()}
	case TfTranslate3d:
		args = []string{f.L[0].String(), f.L[1].String(), f.L[2].String()}
	case TfRotate, TfRotateX, TfRotateY, TfRotateZ, TfSkewX, TfSkewY:
		args = []string{FormatNumber(f.N[0]) + "deg"}
	case TfSkew:
		args = []string{FormatNumber(f.N[0]) + "deg", FormatNumber(f.N[1]) + "deg"}
	case TfRotate3d:
		args = []string{FormatNumber(f.N[0]), FormatNumber(f.N[1]), FormatNumber(f.N[2]), FormatNumber(f.N[3]) + "deg"}
	default:
		for _, n := range f.N {
			args = append(args, FormatNumber(n))
		}
	}
	return transformStrings[f.Kind] + "(" + strings.Join(args, ", ") + ")"
}

// Matrix flattens the transform to a 2D affine matrix for a reference box
// of size w×h (percentages in translations resolve against it). 3D
// functions are projected orthographically (z dropped).
func (t TransformList) Matrix(w, h float64) geom.Matrix {
	m := geom.Identity
	for _, f := range t {
		m = m.Mul(f.Matrix(w, h))
	}
	return m
}

func rad(deg float64) float64 { return deg * math.Pi / 180 }

// Matrix returns the 2D affine matrix of one function.
func (f TransformFunc) Matrix(w, h float64) geom.Matrix {
	n := func(i int) float64 {
		if i < len(f.N) {
			return f.N[i]
		}
		return 0
	}
	switch f.Kind {
	case TfMatrix:
		return geom.Matrix{A: n(0), B: n(1), C: n(2), D: n(3), E: n(4), F: n(5)}
	case TfMatrix3d:
		return geom.Matrix{A: n(0), B: n(1), C: n(4), D: n(5), E: n(12), F: n(13)}
	case TfTranslate, TfTranslate3d:
		return geom.Translate(f.L[0].ResolvePx(w), f.L[1].ResolvePx(h))
	case TfTranslateX:
		return geom.Translate(f.L[0].ResolvePx(w), 0)
	case TfTranslateY:
		return geom.Translate(0, f.L[0].ResolvePx(h))
	case TfScale, TfScale3d:
		return geom.Scale(n(0), n(1))
	case TfScaleX:
		return geom.Scale(n(0), 1)
	case TfScaleY:
		return geom.Scale(1, n(0))
	case TfRotate, TfRotateZ:
		return geom.Rotate(rad(n(0)))
	case TfRotateX:
		return geom.Scale(1, math.Cos(rad(n(0))))
	case TfRotateY:
		return geom.Scale(math.Cos(rad(n(0))), 1)
	case TfRotate3d:
		x, y, z, a := n(0), n(1), n(2), rad(n(3))
		l := math.Sqrt(x*x + y*y + z*z)
		if l == 0 {
			return geom.Identity
		}
		x, y, z = x/l, y/l, z/l
		s, c := math.Sin(a), math.Cos(a)
		// upper-left 2x2 of the 3D rotation matrix (column-major as CSS)
		return geom.Matrix{
			A: c + x*x*(1-c), B: y*x*(1-c) + z*s,
			C: x*y*(1-c) - z*s, D: c + y*y*(1-c),
		}
	case TfSkew:
		return geom.Matrix{A: 1, B: math.Tan(rad(n(1))), C: math.Tan(rad(n(0))), D: 1}
	case TfSkewX:
		return geom.SkewX(rad(n(0)))
	case TfSkewY:
		return geom.SkewY(rad(n(0)))
	}
	return geom.Identity
}

// Has3D reports whether the list uses 3D functions.
func (t TransformList) Has3D() bool {
	for _, f := range t {
		switch f.Kind {
		case TfTranslateZ, TfTranslate3d, TfScaleZ, TfScale3d, TfRotateX, TfRotateY, TfRotate3d, TfMatrix3d, TfPerspective:
			return true
		}
	}
	return false
}

// parseTransformList parses <transform-list> | none (returns nil list for none).
func parseTransformList(p *vcur) ([]specTransform, bool) {
	if _, ok := p.keyword("none"); ok {
		return nil, true
	}
	var out []specTransform
	for !p.done() {
		c := p.peek()
		if c.Type != FunctionToken {
			break
		}
		f, ok := parseTransformFunc(c)
		if !ok {
			return nil, false
		}
		p.i++
		out = append(out, f)
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

type specTransform struct {
	kind TransformKind
	l    [3]Length
	n    []float64
}

func (s specTransform) compute(cx *computeCtx) TransformFunc {
	f := TransformFunc{Kind: s.kind, N: s.n}
	for i := range s.l {
		f.L[i] = cx.length(s.l[i])
	}
	return f
}

func parseTransformFunc(c *ComponentValue) (specTransform, bool) {
	kind, ok := transformNames[asciiLower(c.Value)]
	if !ok {
		return specTransform{}, false
	}
	args := splitCommas(c.Children)
	var cvs []*ComponentValue
	for _, a := range args {
		a = trimWS(a)
		if len(a) != 1 {
			// scale(1 2) etc. without commas is invalid; empty args invalid
			return specTransform{}, false
		}
		x := a[0]
		cvs = append(cvs, &x)
	}
	if len(cvs) == 1 && len(trimWS(c.Children)) == 0 {
		return specTransform{}, false
	}
	nargs := len(cvs)
	f := specTransform{kind: kind}
	f.l = [3]Length{Px(0), Px(0), Px(0)}
	num := func(i int) (float64, bool) {
		return parseNumberOrPercentCV(cvs[i])
	}
	angle := func(i int) (float64, bool) { return parseAngleCV(cvs[i], true) }
	lenp := func(i int) (Length, bool) { return parseLengthCV(cvs[i], fNeg|fPct) }
	length := func(i int) (Length, bool) { return parseLengthCV(cvs[i], fNeg) }
	switch kind {
	case TfMatrix, TfMatrix3d:
		want := 6
		if kind == TfMatrix3d {
			want = 16
		}
		if nargs != want {
			return f, false
		}
		for i := 0; i < want; i++ {
			v, ok := parseNumberCV(cvs[i])
			if !ok {
				return f, false
			}
			f.n = append(f.n, v)
		}
	case TfTranslate:
		if nargs < 1 || nargs > 2 {
			return f, false
		}
		for i := 0; i < nargs; i++ {
			l, ok := lenp(i)
			if !ok {
				return f, false
			}
			f.l[i] = l
		}
	case TfTranslateX, TfTranslateY:
		if nargs != 1 {
			return f, false
		}
		l, ok := lenp(0)
		if !ok {
			return f, false
		}
		f.l[0] = l
	case TfTranslateZ:
		if nargs != 1 {
			return f, false
		}
		l, ok := length(0)
		if !ok {
			return f, false
		}
		f.l[0] = l
	case TfTranslate3d:
		if nargs != 3 {
			return f, false
		}
		for i := 0; i < 2; i++ {
			l, ok := lenp(i)
			if !ok {
				return f, false
			}
			f.l[i] = l
		}
		l, ok := length(2)
		if !ok {
			return f, false
		}
		f.l[2] = l
	case TfScale:
		if nargs < 1 || nargs > 2 {
			return f, false
		}
		x, ok := num(0)
		if !ok {
			return f, false
		}
		y := x
		if nargs == 2 {
			if y, ok = num(1); !ok {
				return f, false
			}
		}
		f.n = []float64{x, y}
	case TfScaleX, TfScaleY, TfScaleZ:
		if nargs != 1 {
			return f, false
		}
		x, ok := num(0)
		if !ok {
			return f, false
		}
		f.n = []float64{x}
	case TfScale3d:
		if nargs != 3 {
			return f, false
		}
		for i := 0; i < 3; i++ {
			v, ok := num(i)
			if !ok {
				return f, false
			}
			f.n = append(f.n, v)
		}
	case TfRotate, TfRotateX, TfRotateY, TfRotateZ, TfSkewX, TfSkewY:
		if nargs != 1 {
			return f, false
		}
		a, ok := angle(0)
		if !ok {
			return f, false
		}
		f.n = []float64{a}
	case TfSkew:
		if nargs < 1 || nargs > 2 {
			return f, false
		}
		a, ok := angle(0)
		if !ok {
			return f, false
		}
		b := 0.0
		if nargs == 2 {
			if b, ok = angle(1); !ok {
				return f, false
			}
		}
		f.n = []float64{a, b}
	case TfRotate3d:
		if nargs != 4 {
			return f, false
		}
		for i := 0; i < 3; i++ {
			v, ok := parseNumberCV(cvs[i])
			if !ok {
				return f, false
			}
			f.n = append(f.n, v)
		}
		a, ok := angle(3)
		if !ok {
			return f, false
		}
		f.n = append(f.n, a)
	case TfPerspective:
		if nargs != 1 {
			return f, false
		}
		if k := cvs[0]; k.Type == IdentToken && strings.EqualFold(k.Value, "none") {
			f.l[0] = LengthNone
			return f, true
		}
		l, ok := parseLengthCV(cvs[0], 0)
		if !ok {
			return f, false
		}
		f.l[0] = l
	}
	return f, true
}

// ---------------------------------------------------------------------------
// interpolation

// InterpolateTransform interpolates two computed transform lists for a box
// of size w×h. Matching function lists interpolate per function; otherwise
// the 2D matrices are decomposed and interpolated.
func InterpolateTransform(a, b TransformList, t, w, h float64) TransformList {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	// none <-> list: use identity functions
	if len(a) == 0 {
		a = identityLike(b)
	}
	if len(b) == 0 {
		b = identityLike(a)
	}
	if len(a) == len(b) {
		same := true
		for i := range a {
			if a[i].Kind != b[i].Kind {
				same = false
				break
			}
		}
		if same {
			out := make(TransformList, len(a))
			for i := range a {
				f := TransformFunc{Kind: a[i].Kind}
				for k := 0; k < 3; k++ {
					f.L[k] = InterpolateLength(a[i].L[k], b[i].L[k], t)
				}
				n := len(a[i].N)
				if len(b[i].N) < n {
					n = len(b[i].N)
				}
				f.N = make([]float64, n)
				for k := 0; k < n; k++ {
					f.N[k] = a[i].N[k] + (b[i].N[k]-a[i].N[k])*t
				}
				out[i] = f
			}
			return out
		}
	}
	ma, mb := a.Matrix(w, h), b.Matrix(w, h)
	da, db := decompose2D(ma), decompose2D(mb)
	m := recompose2D(interpDecomp(da, db, t))
	return TransformList{{Kind: TfMatrix, N: []float64{m.A, m.B, m.C, m.D, m.E, m.F}}}
}

func identityLike(l TransformList) TransformList {
	out := make(TransformList, len(l))
	for i, f := range l {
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
			g.N = []float64{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1}
		case TfRotate3d:
			g.N = []float64{f.N[0], f.N[1], f.N[2], 0}
		case TfPerspective:
			g.L[0] = LengthNone
		default:
			g.N = make([]float64, len(f.N))
		}
		out[i] = g
	}
	return out
}

type decomp2D struct{ tx, ty, sx, sy, angle, m11, m12, m21, m22 float64 }

// decompose2D follows the CSS Transforms 1 2D decomposition algorithm.
func decompose2D(m geom.Matrix) decomp2D {
	row0x, row0y := m.A, m.B
	row1x, row1y := m.C, m.D
	d := decomp2D{tx: m.E, ty: m.F}
	d.sx = math.Hypot(row0x, row0y)
	d.sy = math.Hypot(row1x, row1y)
	det := row0x*row1y - row0y*row1x
	if det < 0 {
		if row0x < row1y {
			d.sx = -d.sx
		} else {
			d.sy = -d.sy
		}
	}
	if d.sx != 0 {
		row0x /= d.sx
		row0y /= d.sx
	}
	if d.sy != 0 {
		row1x /= d.sy
		row1y /= d.sy
	}
	d.angle = math.Atan2(row0y, row0x)
	if d.angle != 0 {
		sn, cs := -row0y, row0x
		m11, m12 := row0x, row0y
		m21, m22 := row1x, row1y
		row0x = cs*m11 + sn*m21
		row0y = cs*m12 + sn*m22
		row1x = -sn*m11 + cs*m21
		row1y = -sn*m12 + cs*m22
	}
	d.m11, d.m12, d.m21, d.m22 = row0x, row0y, row1x, row1y
	return d
}

func interpDecomp(a, b decomp2D, t float64) decomp2D {
	if (a.sx < 0 && b.sy < 0) || (a.sy < 0 && b.sx < 0) {
		a.sx, a.sy = -a.sx, -a.sy
		if a.angle < 0 {
			a.angle += math.Pi
		} else {
			a.angle -= math.Pi
		}
	}
	if a.angle == 0 {
		a.angle = 2 * math.Pi
	}
	if b.angle == 0 {
		b.angle = 2 * math.Pi
	}
	if math.Abs(a.angle-b.angle) > math.Pi {
		if a.angle > b.angle {
			a.angle -= 2 * math.Pi
		} else {
			b.angle -= 2 * math.Pi
		}
	}
	l := func(x, y float64) float64 { return x + (y-x)*t }
	return decomp2D{l(a.tx, b.tx), l(a.ty, b.ty), l(a.sx, b.sx), l(a.sy, b.sy), l(a.angle, b.angle),
		l(a.m11, b.m11), l(a.m12, b.m12), l(a.m21, b.m21), l(a.m22, b.m22)}
}

func recompose2D(d decomp2D) geom.Matrix {
	m := geom.Matrix{A: d.m11, B: d.m12, C: d.m21, D: d.m22, E: d.tx, F: d.ty}
	// translate is in E/F; apply rotation then scale
	s, c := math.Sin(d.angle), math.Cos(d.angle)
	r := geom.Matrix{A: c, B: s, C: -s, D: c}
	inner := geom.Matrix{A: m.A, B: m.B, C: m.C, D: m.D}
	res := geom.Translate(d.tx, d.ty).Mul(r).Mul(inner).Mul(geom.Scale(d.sx, d.sy))
	return res
}

// Matrix4 is a 4×4 transform matrix in CSS matrix3d() order (column-major:
// M[c*4+r]).
type Matrix4 [16]float64

// Identity4 is the identity Matrix4.
var Identity4 = Matrix4{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1}

// Mul returns m×n (n is applied first).
func (m Matrix4) Mul(n Matrix4) Matrix4 {
	var out Matrix4
	for c := 0; c < 4; c++ {
		for r := 0; r < 4; r++ {
			s := 0.0
			for k := 0; k < 4; k++ {
				s += m[k*4+r] * n[c*4+k]
			}
			out[c*4+r] = s
		}
	}
	return out
}

// IsAffine reports whether m is a 2D affine transform (serializable as
// matrix()).
func (m Matrix4) IsAffine() bool {
	z := func(v float64) bool { return math.Abs(v) < 1e-12 }
	return z(m[2]) && z(m[3]) && z(m[6]) && z(m[7]) && z(m[8]) && z(m[9]) && z(m[11]) && z(m[14]) &&
		z(m[10]-1) && z(m[15]-1)
}

// Matrix4 returns the full 3D matrix of the list for a w×h reference box.
func (t TransformList) Matrix4(w, h float64) Matrix4 {
	m := Identity4
	for _, f := range t {
		m = m.Mul(f.Matrix4(w, h))
	}
	return m
}

func rotate4(x, y, z, deg float64) Matrix4 {
	l := math.Sqrt(x*x + y*y + z*z)
	if l == 0 || math.IsNaN(l) || math.IsInf(l, 0) {
		return Identity4
	}
	x, y, z = x/l, y/l, z/l
	a := rad(deg)
	s, c := math.Sin(a), math.Cos(a)
	return Matrix4{
		c + x*x*(1-c), y*x*(1-c) + z*s, z*x*(1-c) - y*s, 0,
		x*y*(1-c) - z*s, c + y*y*(1-c), z*y*(1-c) + x*s, 0,
		x*z*(1-c) + y*s, y*z*(1-c) - x*s, c + z*z*(1-c), 0,
		0, 0, 0, 1,
	}
}

// Matrix4 returns the 4×4 matrix of one function.
func (f TransformFunc) Matrix4(w, h float64) Matrix4 {
	n := func(i int) float64 {
		if i < len(f.N) {
			return f.N[i]
		}
		return 0
	}
	m := Identity4
	switch f.Kind {
	case TfMatrix:
		m[0], m[1], m[4], m[5], m[12], m[13] = n(0), n(1), n(2), n(3), n(4), n(5)
	case TfMatrix3d:
		for i := range m {
			m[i] = n(i)
		}
	case TfTranslate, TfTranslate3d:
		m[12], m[13], m[14] = f.L[0].ResolvePx(w), f.L[1].ResolvePx(h), f.L[2].ResolvePx(0)
		if f.Kind == TfTranslate {
			m[14] = 0
		}
	case TfTranslateX:
		m[12] = f.L[0].ResolvePx(w)
	case TfTranslateY:
		m[13] = f.L[0].ResolvePx(h)
	case TfTranslateZ:
		m[14] = f.L[0].ResolvePx(0)
	case TfScale:
		m[0], m[5] = n(0), n(1)
	case TfScale3d:
		m[0], m[5], m[10] = n(0), n(1), n(2)
	case TfScaleX:
		m[0] = n(0)
	case TfScaleY:
		m[5] = n(0)
	case TfScaleZ:
		m[10] = n(0)
	case TfRotate, TfRotateZ:
		return rotate4(0, 0, 1, n(0))
	case TfRotateX:
		return rotate4(1, 0, 0, n(0))
	case TfRotateY:
		return rotate4(0, 1, 0, n(0))
	case TfRotate3d:
		return rotate4(n(0), n(1), n(2), n(3))
	case TfSkew:
		m[4], m[1] = math.Tan(rad(n(0))), math.Tan(rad(n(1)))
	case TfSkewX:
		m[4] = math.Tan(rad(n(0)))
	case TfSkewY:
		m[1] = math.Tan(rad(n(0)))
	case TfPerspective:
		if l := f.L[0]; l.Unit == UnitPx {
			d := math.Max(l.Value, 1)
			m[11] = -1 / d
		}
	}
	return m
}

// cssString serializes m as matrix() when affine, else matrix3d().
func (m Matrix4) cssString() string {
	if m.IsAffine() {
		return "matrix(" + FormatNumber(m[0]) + ", " + FormatNumber(m[1]) + ", " + FormatNumber(m[4]) + ", " +
			FormatNumber(m[5]) + ", " + FormatNumber(m[12]) + ", " + FormatNumber(m[13]) + ")"
	}
	parts := make([]string, 16)
	for i, v := range m {
		parts[i] = FormatNumber(v)
	}
	return "matrix3d(" + strings.Join(parts, ", ") + ")"
}
