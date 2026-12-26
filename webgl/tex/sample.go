package tex

import (
	"math"
	"math/bits"

	"browser/webgl/sir"
)

// MaxLodBias is MAX_TEXTURE_LOD_BIAS: shader LOD bias is clamped to it.
const MaxLodBias = 16

// Bound is a texture unit as the shader back end sees it: a texture plus
// the sampler state in effect, prepared once per draw. It implements
// sir.Texture. Build it with Bind (or Set on a reused value) after the
// texture and sampler are final for the draw; the texture must not be
// modified while the draw runs. A nil texture or an incomplete one samples
// as (0, 0, 0, 1); out-of-range texelFetch returns 0. Safe for concurrent
// Sample calls.
type Bound struct {
	Texture *Texture
	Sampler Sampler // the state in effect (copied)

	complete  bool
	target    Target
	base, q   int
	qFetch    int                  // last level texelFetch sees (base..q of the chain, whatever the filter)
	levels    [6][MaxLevels]*Image // levels[face][level-base]
	f         *Format
	magLinear bool
	minLinear bool
	mip       bool
	mipLinear bool
	minLod    float32
	maxLod    float32
	compare   bool
	fixedRef  bool          // clamp the shadow reference to [0,1]
	rgba8     bool          // RGBA8 or SRGB8_ALPHA8: 4-byte texels decoded through lut
	lut       *[256]float32 // colour channel decode (u8f, or srgbToLin for sRGB); alpha uses u8f
	k8        uint8         // byte-per-channel unorm layout for texel's fast decode
	needLod   bool
	w, h, d   float32 // base level size
}

// Bind prepares a texture unit for a draw: s is the bound sampler object's
// state, or nil to use the texture's own parameters.
func Bind(t *Texture, s *Sampler, c Caps) *Bound {
	b := &Bound{}
	b.Set(t, s, c)
	return b
}

// Set re-prepares b (same arguments as Bind), avoiding an allocation.
func (b *Bound) Set(t *Texture, s *Sampler, c Caps) {
	*b = Bound{Texture: t}
	if t == nil {
		return
	}
	if s != nil {
		b.Sampler = *s
	} else {
		b.Sampler = t.Params
	}
	sp := &b.Sampler
	b.target = t.Target
	b.base, _ = t.levelRange()
	b.q = t.lastLevel()
	if t.immutable > 0 {
		b.q = min(b.q, t.immutable-1)
	}
	b.complete = t.Complete(c, sp)
	if !b.complete {
		return
	}
	for fc := 0; fc < t.Faces(); fc++ {
		for l := b.base; l <= b.q; l++ {
			b.levels[fc][l-b.base] = t.faces[fc][l]
		}
	}
	b.qFetch = b.q
	b0 := b.levels[0][0]
	b.f = b0.Fmt
	b.w, b.h, b.d = float32(b0.W), float32(b0.H), float32(b0.D)
	b.mip = mipmapped(sp.MinFilter)
	if !b.mip {
		b.q = b.base
	} else {
		// Mipmap levels must exist (Complete checked mutable chains).
		for l := b.base; l <= b.q; l++ {
			if b.levels[0][l-b.base] == nil {
				b.q = l - 1
				break
			}
		}
	}
	b.magLinear = sp.MagFilter == LINEAR
	b.minLinear = sp.MinFilter == LINEAR || sp.MinFilter == LINEAR_MIPMAP_NEAREST || sp.MinFilter == LINEAR_MIPMAP_LINEAR
	b.mipLinear = sp.MinFilter == NEAREST_MIPMAP_LINEAR || sp.MinFilter == LINEAR_MIPMAP_LINEAR
	b.minLod, b.maxLod = sp.MinLod, sp.MaxLod
	b.compare = sp.CompareMode == COMPARE_REF_TO_TEXTURE && b.f.HasDepth()
	b.fixedRef = b.f.Internal == DEPTH_COMPONENT16 || b.f.Internal == DEPTH_COMPONENT24 || b.f.Internal == DEPTH24_STENCIL8
	b.rgba8 = b.f.Internal == RGBA8 || b.f.Internal == SRGB8_ALPHA8
	b.lut = &u8f
	if b.f.Internal == SRGB8_ALPHA8 {
		b.lut = &srgbToLin
	}
	b.k8 = k8Of(b.f.Internal)
	b.needLod = b.mip || b.magLinear != b.minLinear
	if b.f.IsInteger() {
		b.magLinear, b.minLinear, b.mipLinear = false, false, false
	}
}

// Complete reports whether the unit samples real texels.
func (b *Bound) Complete() bool { return b.complete }

func isIntSampler(t sir.Type) bool {
	switch t {
	case sir.TISampler2D, sir.TISampler3D, sir.TISamplerCube, sir.TISampler2DArray,
		sir.TUSampler2D, sir.TUSampler3D, sir.TUSamplerCube, sir.TUSampler2DArray:
		return true
	}
	return false
}

func isShadowSampler(t sir.Type) bool {
	return t == sir.TSampler2DShadow || t == sir.TSamplerCubeShadow || t == sir.TSampler2DArrayShadow
}

func putF(q *sir.TexQuery, i int, v [4]float32) {
	for k := 0; k < 4; k++ {
		if o := q.Out[k]; i < len(o) {
			o[i] = v[k]
		}
	}
}

func putI(q *sir.TexQuery, i int, v [4]int32) {
	for k := 0; k < 4; k++ {
		if o := q.OutI[k]; i < len(o) {
			o[i] = v[k]
		}
	}
}

func coord(s []float32, i int) float32 {
	if i < len(s) {
		return s[i]
	}
	return 0
}

func icoord(s []int32, i int) int32 {
	if i < len(s) {
		return s[i]
	}
	return 0
}

// Sample implements sir.Texture.
func (b *Bound) Sample(q *sir.TexQuery) {
	if q == nil {
		return
	}
	n := q.N
	if n > 64 {
		n = 64
	}
	switch q.Kind {
	case sir.TexSize:
		b.texSize(q, n)
		return
	case sir.TexFetch:
		b.texFetch(q, n)
		return
	}
	intS := isIntSampler(q.Type)
	if !b.complete || intS != b.f.IsInteger() {
		b.fillIncomplete(q, n, intS)
		return
	}
	shadow := isShadowSampler(q.Type) && b.compare
	if !intS && !shadow && b.target == Target2D && b.rgba8 && !q.HasOff {
		if !b.needLod && b.magLinear {
			b.fastBilinear(q, n)
			return
		}
		if b.mip && b.magLinear && b.minLinear {
			b.fastMipLinear(q, n)
			return
		}
	}
	for i := 0; i < n; i++ {
		if q.Active&(1<<uint(i)) == 0 {
			continue
		}
		var lambda float32
		if b.needLod || q.Kind == sir.TexSampleLod || q.Kind == sir.TexSampleBias {
			lambda = b.lambda(q, i)
		}
		if intS {
			putI(q, i, b.sampleI(q, i, lambda))
		} else {
			putF(q, i, b.sampleF(q, i, lambda, shadow))
		}
	}
}

func (b *Bound) fillIncomplete(q *sir.TexQuery, n int, intS bool) {
	for i := 0; i < n; i++ {
		if q.Active&(1<<uint(i)) == 0 {
			continue
		}
		if intS {
			putI(q, i, [4]int32{0, 0, 0, 1})
		} else {
			putF(q, i, [4]float32{0, 0, 0, 1})
		}
	}
}

// lambda computes the level of detail (ES 3.0 3.8.11) for lane i before
// the min/max LOD clamp.
func (b *Bound) lambda(q *sir.TexQuery, i int) float32 {
	if q.Kind == sir.TexSampleLod {
		return coord(q.Lod, i)
	}
	var l float32
	if !q.Vertex {
		var rx, ry float32 // squared lengths
		if b.target == TargetCube {
			rx, ry = b.cubeDeriv(q, i)
		} else {
			sz := [3]float32{b.w, b.h, b.d}
			nc := 2
			if b.target == Target3D {
				nc = 3
			}
			for k := 0; k < nc; k++ {
				dx := float32(coord(q.DPdx[k], i) * sz[k])
				dy := float32(coord(q.DPdy[k], i) * sz[k])
				rx = float32(rx + float32(dx*dx))
				ry = float32(ry + float32(dy*dy))
			}
		}
		m := max(rx, ry)
		if m > 0 && m < float32(math.Inf(1)) {
			l = 0.5 * fastLog2(m)
		} else if m == 0 {
			l = -1000
		} else {
			l = 1000
		}
	}
	if q.Kind == sir.TexSampleBias {
		bias := coord(q.Lod, i)
		if !(bias > -MaxLodBias) {
			bias = -MaxLodBias
		} else if bias > MaxLodBias {
			bias = MaxLodBias
		}
		l += bias
	}
	return l
}

// cubeDeriv returns the squared texel-space derivative lengths of a cube
// lookup, projecting the direction derivatives onto the selected face.
func (b *Bound) cubeDeriv(q *sir.TexQuery, i int) (float32, float32) {
	x, y, z := coord(q.Coord[0], i), coord(q.Coord[1], i), coord(q.Coord[2], i)
	face, sc, tc, ma := cubeFace(x, y, z)
	if ma == 0 {
		return 0, 0
	}
	proj := func(d [3]float32) (float32, float32) {
		dsc, dtc, dma := cubeComps(face, d[0], d[1], d[2])
		ds := float32(float32(dsc*ma)-float32(sc*dma)) / float32(ma*ma) * 0.5
		dt := float32(float32(dtc*ma)-float32(tc*dma)) / float32(ma*ma) * 0.5
		return ds * b.w, dt * b.w
	}
	ax, ay := proj([3]float32{coord(q.DPdx[0], i), coord(q.DPdx[1], i), coord(q.DPdx[2], i)})
	bx, by := proj([3]float32{coord(q.DPdy[0], i), coord(q.DPdy[1], i), coord(q.DPdy[2], i)})
	return float32(ax*ax) + float32(ay*ay), float32(bx*bx) + float32(by*by)
}

// cubeFace selects the face of a direction (ES 3.0 table 3.21) and returns
// sc, tc and |ma|.
func cubeFace(x, y, z float32) (face int, sc, tc, ma float32) {
	ax, ay, az := abs32(x), abs32(y), abs32(z)
	switch {
	case ax >= ay && ax >= az:
		if x >= 0 {
			return 0, -z, -y, ax
		}
		return 1, z, -y, ax
	case ay >= az:
		if y >= 0 {
			return 2, x, z, ay
		}
		return 3, x, -z, ay
	default:
		if z >= 0 {
			return 4, x, -y, az
		}
		return 5, -x, -y, az
	}
}

// cubeComps returns (sc, tc, ma) of a vector for a fixed face (signed ma).
func cubeComps(face int, x, y, z float32) (float32, float32, float32) {
	switch face {
	case 0:
		return -z, -y, x
	case 1:
		return z, -y, -x
	case 2:
		return x, z, y
	case 3:
		return x, -z, -y
	case 4:
		return x, -y, z
	}
	return -x, -y, -z
}

func abs32(f float32) float32 {
	if f < 0 {
		return -f
	}
	return f
}

// floorI floors f to an int, robust against NaN and huge values.
func floorI(f float32) int {
	if f != f {
		return 0
	}
	if f > 1<<24 {
		f = 1 << 24
	} else if f < -(1 << 24) {
		f = -(1 << 24)
	}
	i := int(f)
	if float32(i) > f {
		i--
	}
	return i
}

func wrapIdx(i, n int, mode uint32) int {
	if uint(i) < uint(n) {
		return i
	}
	switch mode {
	case REPEAT:
		i %= n
		if i < 0 {
			i += n
		}
	case MIRRORED_REPEAT:
		p := 2 * n
		i %= p
		if i < 0 {
			i += p
		}
		if i >= n {
			i = p - 1 - i
		}
	default:
		if i < 0 {
			i = 0
		} else if i >= n {
			i = n - 1
		}
	}
	return i
}

// levelsFor picks the level(s) and filter for a lambda: (level0, level1,
// weight of level1, linear).
func (b *Bound) levelsFor(lambda float32) (int, int, float32, bool) {
	if lambda < b.minLod {
		lambda = b.minLod
	}
	if lambda > b.maxLod {
		lambda = b.maxLod
	}
	if !(lambda > 0) || lambda != lambda {
		return b.base, b.base, 0, b.magLinear
	}
	if !b.mip {
		return b.base, b.base, 0, b.minLinear
	}
	if lambda > 100 {
		lambda = 100
	}
	if !b.mipLinear {
		d := b.base
		if lambda > 0.5 {
			// ceil(lambda + 0.5) - 1 for lambda in (0.5, 100]
			c := lambda + 0.5
			ci := int(c)
			if float32(ci) < c {
				ci++
			}
			d = b.base + ci - 1
		}
		d = min(d, b.q)
		return d, d, 0, b.minLinear
	}
	fl := float32(int(lambda)) // lambda in (0, 100]: truncation is floor
	d1 := b.base + int(fl)
	if d1 >= b.q {
		return b.q, b.q, 0, b.minLinear
	}
	return d1, d1 + 1, lambda - fl, b.minLinear
}

// texel returns a decoded texel (linear for sRGB; depth as (d, 0, 0, 1)).
func (b *Bound) texel(m *Image, x, y, z int) [4]float32 {
	o := m.Offset(x, y, z)
	if b.rgba8 && m.Fmt == b.f {
		p := m.Data[o : o+4 : o+4]
		l := b.lut
		return [4]float32{l[p[0]], l[p[1]], l[p[2]], u8f[p[3]]}
	}
	f := m.Fmt
	switch b.k8 {
	case k8R:
		return [4]float32{u8f[m.Data[o]], 0, 0, 1}
	case k8A:
		return [4]float32{0, 0, 0, u8f[m.Data[o]]}
	case k8L:
		v := u8f[m.Data[o]]
		return [4]float32{v, v, v, 1}
	case k8LA:
		p := m.Data[o : o+2 : o+2]
		v := u8f[p[0]]
		return [4]float32{v, v, v, u8f[p[1]]}
	case k8RG:
		p := m.Data[o : o+2 : o+2]
		return [4]float32{u8f[p[0]], u8f[p[1]], 0, 1}
	case k8RGB:
		p := m.Data[o : o+3 : o+3]
		return [4]float32{u8f[p[0]], u8f[p[1]], u8f[p[2]], 1}
	case k8SRGB:
		p := m.Data[o : o+3 : o+3]
		return [4]float32{srgbToLin[p[0]], srgbToLin[p[1]], srgbToLin[p[2]], 1}
	}
	if f.HasDepth() {
		return [4]float32{f.LoadDepth(m.Data[o : o+f.Bytes]), 0, 0, 1}
	}
	return f.LoadLinear(m.Data[o : o+f.Bytes])
}

// Byte-per-channel unorm layouts decoded inline by texel.
const (
	k8None uint8 = iota
	k8R
	k8A
	k8L
	k8LA
	k8RG
	k8RGB
	k8SRGB
)

func k8Of(internal uint32) uint8 {
	switch internal {
	case R8:
		return k8R
	case A8:
		return k8A
	case L8:
		return k8L
	case LA8:
		return k8LA
	case RG8:
		return k8RG
	case RGB8:
		return k8RGB
	case SRGB8:
		return k8SRGB
	}
	return k8None
}

func cmpDepth(fn uint32, ref, d float32) float32 {
	var r bool
	switch fn {
	case NEVER:
	case LESS:
		r = ref < d
	case EQUAL:
		r = ref == d
	case LEQUAL:
		r = ref <= d
	case GREATER:
		r = ref > d
	case NOTEQUAL:
		r = ref != d
	case GEQUAL:
		r = ref >= d
	case ALWAYS:
		r = true
	}
	if r {
		return 1
	}
	return 0
}

// tap fetches one texel, applying the shadow comparison when cmp.
func (b *Bound) tap(m *Image, x, y, z int, cmp bool, ref float32) [4]float32 {
	v := b.texel(m, x, y, z)
	if cmp {
		r := cmpDepth(b.Sampler.CompareFunc, ref, v[0])
		return [4]float32{r, 0, 0, 1}
	}
	return v
}

func lerp4(a, c [4]float32, t float32) [4]float32 {
	u := 1 - t
	return [4]float32{float32(a[0]*u) + float32(c[0]*t), float32(a[1]*u) + float32(c[1]*t),
		float32(a[2]*u) + float32(c[2]*t), float32(a[3]*u) + float32(c[3]*t)}
}

func (b *Bound) sampleF(q *sir.TexQuery, i int, lambda float32, shadow bool) [4]float32 {
	s, t, r := coord(q.Coord[0], i), coord(q.Coord[1], i), coord(q.Coord[2], i)
	var ref float32
	if shadow {
		ref = coord(q.Ref, i)
		if b.fixedRef {
			ref = clamp01(ref)
		}
	}
	l0, l1, wt, linear := b.levelsFor(lambda)
	v := b.sampleLevel(q, l0, s, t, r, linear, shadow, ref)
	if wt > 0 && l1 != l0 {
		v2 := b.sampleLevel(q, l1, s, t, r, linear, shadow, ref)
		v = lerp4(v, v2, wt)
	}
	if shadow {
		v[1], v[2], v[3] = 0, 0, 1
	}
	return v
}

func (b *Bound) sampleLevel(q *sir.TexQuery, level int, s, t, r float32, linear, cmp bool, ref float32) [4]float32 {
	li := level - b.base
	sp := &b.Sampler
	switch b.target {
	case TargetCube:
		return b.sampleCube(li, s, t, r, linear, cmp, ref)
	case Target3D:
		m := b.levels[0][li]
		if m == nil {
			return [4]float32{0, 0, 0, 1}
		}
		ox, oy, oz := 0, 0, 0
		if q.HasOff {
			ox, oy, oz = int(q.Offset[0]), int(q.Offset[1]), int(q.Offset[2])
		}
		s, t, r = prewrap(s, sp.WrapS), prewrap(t, sp.WrapT), prewrap(r, sp.WrapR)
		if !linear {
			x := wrapIdx(floorI(s*float32(m.W))+ox, m.W, sp.WrapS)
			y := wrapIdx(floorI(t*float32(m.H))+oy, m.H, sp.WrapT)
			z := wrapIdx(floorI(r*float32(m.D))+oz, m.D, sp.WrapR)
			return b.tap(m, x, y, z, cmp, ref)
		}
		u, v, w := s*float32(m.W)-0.5, t*float32(m.H)-0.5, r*float32(m.D)-0.5
		i0, j0, k0 := floorI(u), floorI(v), floorI(w)
		a, bb, c := frac(u, i0), frac(v, j0), frac(w, k0)
		x0, x1 := wrapIdx(i0+ox, m.W, sp.WrapS), wrapIdx(i0+1+ox, m.W, sp.WrapS)
		y0, y1 := wrapIdx(j0+oy, m.H, sp.WrapT), wrapIdx(j0+1+oy, m.H, sp.WrapT)
		z0, z1 := wrapIdx(k0+oz, m.D, sp.WrapR), wrapIdx(k0+1+oz, m.D, sp.WrapR)
		p0 := lerp4(lerp4(b.tap(m, x0, y0, z0, cmp, ref), b.tap(m, x1, y0, z0, cmp, ref), a),
			lerp4(b.tap(m, x0, y1, z0, cmp, ref), b.tap(m, x1, y1, z0, cmp, ref), a), bb)
		p1 := lerp4(lerp4(b.tap(m, x0, y0, z1, cmp, ref), b.tap(m, x1, y0, z1, cmp, ref), a),
			lerp4(b.tap(m, x0, y1, z1, cmp, ref), b.tap(m, x1, y1, z1, cmp, ref), a), bb)
		return lerp4(p0, p1, c)
	}
	m := b.levels[0][li]
	if m == nil {
		return [4]float32{0, 0, 0, 1}
	}
	layer := 0
	if b.target == Target2DArray {
		layer = floorI(r + 0.5)
		if layer < 0 {
			layer = 0
		} else if layer >= m.D {
			layer = m.D - 1
		}
	}
	ox, oy := 0, 0
	if q.HasOff {
		ox, oy = int(q.Offset[0]), int(q.Offset[1])
	}
	if b.rgba8 && !cmp {
		if linear {
			return bilin8(m, b.lut, layer, s, t, sp.WrapS, sp.WrapT, ox, oy)
		}
		return near8(m, b.lut, layer, s, t, sp.WrapS, sp.WrapT, ox, oy)
	}
	s, t = prewrap(s, sp.WrapS), prewrap(t, sp.WrapT)
	if !linear {
		x := wrapIdx(floorI(s*float32(m.W))+ox, m.W, sp.WrapS)
		y := wrapIdx(floorI(t*float32(m.H))+oy, m.H, sp.WrapT)
		return b.tap(m, x, y, layer, cmp, ref)
	}
	u, v := s*float32(m.W)-0.5, t*float32(m.H)-0.5
	i0, j0 := floorI(u), floorI(v)
	a, bb := frac(u, i0), frac(v, j0)
	x0, x1 := wrapIdx(i0+ox, m.W, sp.WrapS), wrapIdx(i0+1+ox, m.W, sp.WrapS)
	y0, y1 := wrapIdx(j0+oy, m.H, sp.WrapT), wrapIdx(j0+1+oy, m.H, sp.WrapT)
	return lerp4(lerp4(b.tap(m, x0, y0, layer, cmp, ref), b.tap(m, x1, y0, layer, cmp, ref), a),
		lerp4(b.tap(m, x0, y1, layer, cmp, ref), b.tap(m, x1, y1, layer, cmp, ref), a), bb)
}

// fract returns s - floor(s) in [0,1) (0 for NaN, Inf and |s| >= 2^23,
// which have no fraction).
func fract(s float32) float32 {
	if !(s > -8388608 && s < 8388608) {
		return 0
	}
	f := s - float32(int32(s))
	if f < 0 {
		f++
		if f >= 1 {
			f = 0
		}
	}
	return f
}

// prewrap reduces a REPEAT / MIRRORED_REPEAT coordinate to [0,1) / [0,2)
// so texel indices stay near the image (no modulo per tap).
func prewrap(s float32, mode uint32) float32 {
	if mode == REPEAT {
		return fract(s)
	}
	if mode == MIRRORED_REPEAT {
		return 2 * fract(s*0.5)
	}
	return s
}

// fastLog2 is a deterministic float32 log2 approximation (error < 1e-4),
// good enough for LOD selection.
func fastLog2(x float32) float32 {
	b := math.Float32bits(x)
	e := float32(int32(b>>23&255) - 127)
	m := math.Float32frombits(b&0x007FFFFF | 0x3F800000) // [1,2)
	p := float32(float32(-0.056570851*m) + 0.44717955)
	p = float32(float32(p*m) + -1.4699568)
	p = float32(float32(p*m) + 2.8212026)
	p = float32(float32(p*m) + -1.7417939)
	return e + p
}

// bilin8 samples one RGBA8 level (slice z) bilinearly.
func bilin8(m *Image, lut *[256]float32, z int, s, t float32, ws, wt uint32, ox, oy int) [4]float32 {
	W, H := m.W, m.H
	if ws == REPEAT {
		s = fract(s)
	} else if ws == MIRRORED_REPEAT {
		s = 2 * fract(s*0.5)
	}
	if wt == REPEAT {
		t = fract(t)
	} else if wt == MIRRORED_REPEAT {
		t = 2 * fract(t*0.5)
	}
	u := float32(s*float32(W)) - 0.5
	v := float32(t*float32(H)) - 0.5
	i0, j0 := floorI(u), floorI(v)
	a, c := frac(u, i0), frac(v, j0)
	i0 += ox
	j0 += oy
	var x0, x1, y0, y1 int
	if ws == REPEAT && ox == 0 {
		x0, x1 = i0, i0+1
		if x0 < 0 {
			x0 = W - 1
		}
		if x1 >= W {
			x1 = 0
		}
	} else {
		x0, x1 = wrapIdx(i0, W, ws), wrapIdx(i0+1, W, ws)
	}
	if wt == REPEAT && oy == 0 {
		y0, y1 = j0, j0+1
		if y0 < 0 {
			y0 = H - 1
		}
		if y1 >= H {
			y1 = 0
		}
	} else {
		y0, y1 = wrapIdx(j0, H, wt), wrapIdx(j0+1, H, wt)
	}
	stride := W * 4
	base := z * H * stride
	r0, r1 := base+y0*stride, base+y1*stride
	d := m.Data
	p00 := d[r0+4*x0 : r0+4*x0+4 : r0+4*x0+4]
	p10 := d[r0+4*x1 : r0+4*x1+4 : r0+4*x1+4]
	p01 := d[r1+4*x0 : r1+4*x0+4 : r1+4*x0+4]
	p11 := d[r1+4*x1 : r1+4*x1+4 : r1+4*x1+4]
	ia, ic := 1-a, 1-c
	w00, w10, w01, w11 := float32(ia*ic), float32(a*ic), float32(ia*c), float32(a*c)
	l := lut
	return [4]float32{
		float32(float32(float32(l[p00[0]]*w00)+float32(l[p10[0]]*w10))+float32(l[p01[0]]*w01)) + float32(l[p11[0]]*w11),
		float32(float32(float32(l[p00[1]]*w00)+float32(l[p10[1]]*w10))+float32(l[p01[1]]*w01)) + float32(l[p11[1]]*w11),
		float32(float32(float32(l[p00[2]]*w00)+float32(l[p10[2]]*w10))+float32(l[p01[2]]*w01)) + float32(l[p11[2]]*w11),
		float32(float32(float32(u8f[p00[3]]*w00)+float32(u8f[p10[3]]*w10))+float32(u8f[p01[3]]*w01)) + float32(u8f[p11[3]]*w11),
	}
}

// near8 samples one RGBA8 level (slice z) with NEAREST.
func near8(m *Image, lut *[256]float32, z int, s, t float32, ws, wt uint32, ox, oy int) [4]float32 {
	x := wrapIdx(floorI(prewrap(s, ws)*float32(m.W))+ox, m.W, ws)
	y := wrapIdx(floorI(prewrap(t, wt)*float32(m.H))+oy, m.H, wt)
	o := ((z*m.H+y)*m.W + x) * 4
	p := m.Data[o : o+4 : o+4]
	return [4]float32{lut[p[0]], lut[p[1]], lut[p[2]], u8f[p[3]]}
}

func frac(u float32, i int) float32 {
	f := u - float32(i)
	if !(f >= 0) {
		return 0
	}
	if f > 1 {
		return 1
	}
	return f
}

// cubeTexel maps a possibly out-of-face texel (i, j) of face to the texel
// of the adjacent face holding it (seamless cube maps, ES 3.0 3.8.9.1).
func cubeTexel(face, i, j, size int) (int, int, int) {
	if i >= 0 && i < size && j >= 0 && j < size {
		return face, i, j
	}
	if (i < 0 || i >= size) && (j < 0 || j >= size) {
		// corner: clamp one coordinate (approximates the 3-texel average)
		j = min(max(j, 0), size-1)
	}
	fs := float32(size)
	sc := 2*(float32(i)+0.5)/fs - 1
	tc := 2*(float32(j)+0.5)/fs - 1
	var x, y, z float32
	switch face {
	case 0:
		x, y, z = 1, -tc, -sc
	case 1:
		x, y, z = -1, -tc, sc
	case 2:
		x, y, z = sc, 1, tc
	case 3:
		x, y, z = sc, -1, -tc
	case 4:
		x, y, z = sc, -tc, 1
	default:
		x, y, z = -sc, -tc, -1
	}
	nf, nsc, ntc, ma := cubeFace(x, y, z)
	s := (nsc/ma + 1) * 0.5
	t := (ntc/ma + 1) * 0.5
	ni := min(max(floorI(s*fs), 0), size-1)
	nj := min(max(floorI(t*fs), 0), size-1)
	return nf, ni, nj
}

func (b *Bound) sampleCube(li int, x, y, z float32, linear, cmp bool, ref float32) [4]float32 {
	face, sc, tc, ma := cubeFace(x, y, z)
	if !(ma > 0) {
		face, sc, tc, ma = 0, 0, 0, 1
	}
	m := b.levels[face][li]
	if m == nil {
		return [4]float32{0, 0, 0, 1}
	}
	size := m.W
	s := (sc/ma + 1) * 0.5
	t := (tc/ma + 1) * 0.5
	fs := float32(size)
	if !linear {
		i := min(max(floorI(s*fs), 0), size-1)
		j := min(max(floorI(t*fs), 0), size-1)
		return b.tap(m, i, j, 0, cmp, ref)
	}
	u, v := s*fs-0.5, t*fs-0.5
	i0, j0 := floorI(u), floorI(v)
	a, bb := frac(u, i0), frac(v, j0)
	get := func(i, j int) [4]float32 {
		f, ii, jj := cubeTexel(face, i, j, size)
		mm := b.levels[f][li]
		if mm == nil || ii >= mm.W || jj >= mm.H {
			return [4]float32{0, 0, 0, 1}
		}
		return b.tap(mm, ii, jj, 0, cmp, ref)
	}
	outI0, outI1 := i0 < 0 || i0 >= size, i0+1 < 0 || i0+1 >= size
	outJ0, outJ1 := j0 < 0 || j0 >= size, j0+1 < 0 || j0+1 >= size
	// ES 3.0 3.8.9.1: at a cube corner (both coordinates off-face), the
	// corner tap is the average of the 3 adjacent texels meeting there.
	c00, c10, c01, c11 := outI0 && outJ0, outI1 && outJ0, outI0 && outJ1, outI1 && outJ1
	var t00, t10, t01, t11 [4]float32
	if !c00 {
		t00 = get(i0, j0)
	}
	if !c10 {
		t10 = get(i0+1, j0)
	}
	if !c01 {
		t01 = get(i0, j0+1)
	}
	if !c11 {
		t11 = get(i0+1, j0+1)
	}
	if c00 || c10 || c01 || c11 {
		avg3 := func(p, q, r [4]float32) [4]float32 {
			return [4]float32{(p[0] + q[0] + r[0]) / 3, (p[1] + q[1] + r[1]) / 3, (p[2] + q[2] + r[2]) / 3, (p[3] + q[3] + r[3]) / 3}
		}
		switch {
		case c00:
			t00 = avg3(t10, t01, t11)
		case c10:
			t10 = avg3(t00, t01, t11)
		case c01:
			t01 = avg3(t00, t10, t11)
		case c11:
			t11 = avg3(t00, t10, t01)
		}
	}
	return lerp4(lerp4(t00, t10, a), lerp4(t01, t11, a), bb)
}

// sampleI samples an integer texture (always NEAREST).
func (b *Bound) sampleI(q *sir.TexQuery, i int, lambda float32) [4]int32 {
	l0, _, _, _ := b.levelsFor(lambda)
	li := l0 - b.base
	s, t, r := coord(q.Coord[0], i), coord(q.Coord[1], i), coord(q.Coord[2], i)
	sp := &b.Sampler
	var m *Image
	x, y, z := 0, 0, 0
	switch b.target {
	case TargetCube:
		face, sc, tc, ma := cubeFace(s, t, r)
		if !(ma > 0) {
			face, sc, tc, ma = 0, 0, 0, 1
		}
		m = b.levels[face][li]
		if m == nil {
			return [4]int32{0, 0, 0, 1}
		}
		x = min(max(floorI((sc/ma+1)*0.5*float32(m.W)), 0), m.W-1)
		y = min(max(floorI((tc/ma+1)*0.5*float32(m.H)), 0), m.H-1)
	default:
		m = b.levels[0][li]
		if m == nil {
			return [4]int32{0, 0, 0, 1}
		}
		ox, oy, oz := 0, 0, 0
		if q.HasOff {
			ox, oy, oz = int(q.Offset[0]), int(q.Offset[1]), int(q.Offset[2])
		}
		x = wrapIdx(floorI(s*float32(m.W))+ox, m.W, sp.WrapS)
		y = wrapIdx(floorI(t*float32(m.H))+oy, m.H, sp.WrapT)
		switch b.target {
		case Target3D:
			z = wrapIdx(floorI(r*float32(m.D))+oz, m.D, sp.WrapR)
		case Target2DArray:
			z = min(max(floorI(r+0.5), 0), m.D-1)
		}
	}
	o := m.Offset(x, y, z)
	return m.Fmt.LoadI(m.Data[o : o+m.Fmt.Bytes])
}

// texFetch implements texelFetch: integer coordinates at level base+lod;
// anything out of range returns 0.
func (b *Bound) texFetch(q *sir.TexQuery, n int) {
	intS := isIntSampler(q.Type)
	for i := 0; i < n; i++ {
		if q.Active&(1<<uint(i)) == 0 {
			continue
		}
		if !b.complete || intS != b.f.IsInteger() {
			if intS {
				putI(q, i, [4]int32{0, 0, 0, 1})
			} else {
				putF(q, i, [4]float32{0, 0, 0, 1})
			}
			continue
		}
		lod := int(icoord(q.ILod, i))
		x, y, z := int(icoord(q.ICoord[0], i)), int(icoord(q.ICoord[1], i)), int(icoord(q.ICoord[2], i))
		if q.HasOff {
			x += int(q.Offset[0])
			y += int(q.Offset[1])
			if b.target == Target3D {
				z += int(q.Offset[2])
			}
		}
		if b.target == Target2D || b.target == TargetCube {
			z = 0
		}
		var m *Image
		if lod >= 0 && lod < MaxLevels && b.base+lod <= b.qFetch {
			m = b.levels[0][lod] // texelFetch ignores the filters (ES 3.0 3.8.14)
		}
		if m != nil && m.Fmt.IsInteger() != intS {
			m = nil
		}
		if m == nil || x < 0 || y < 0 || z < 0 || x >= m.W || y >= m.H || z >= m.D {
			if intS {
				putI(q, i, [4]int32{})
			} else {
				putF(q, i, [4]float32{})
			}
			continue
		}
		o := m.Offset(x, y, z)
		switch {
		case intS:
			putI(q, i, m.Fmt.LoadI(m.Data[o:o+m.Fmt.Bytes]))
		case m.Fmt == b.f:
			putF(q, i, b.texel(m, x, y, z))
		case m.Fmt.HasDepth():
			putF(q, i, [4]float32{m.Fmt.LoadDepth(m.Data[o : o+m.Fmt.Bytes]), 0, 0, 1})
		default:
			putF(q, i, m.Fmt.LoadLinear(m.Data[o:o+m.Fmt.Bytes]))
		}
	}
}

// texSize implements textureSize at level base+lod (0 when undefined).
func (b *Bound) texSize(q *sir.TexQuery, n int) {
	t := b.Texture
	for i := 0; i < n; i++ {
		if q.Active&(1<<uint(i)) == 0 {
			continue
		}
		var v [4]int32
		lod := int(icoord(q.ILod, i))
		if t != nil && lod >= 0 && lod < MaxLevels {
			base, _ := t.levelRange()
			if m := t.Image(0, base+lod); m != nil {
				v[0], v[1] = int32(m.W), int32(m.H)
				if t.Target == Target3D || t.Target == Target2DArray {
					v[2] = int32(m.D)
				}
			}
		}
		putI(q, i, v)
	}
}

// fastMipLinear is the RGBA8 2D path for LINEAR magnification and
// LINEAR_MIPMAP_LINEAR / LINEAR_MIPMAP_NEAREST minification (trilinear):
// the same arithmetic as sampleF without its per-lane dispatch.
func (b *Bound) fastMipLinear(q *sir.TexQuery, n int) {
	ws, wt := b.Sampler.WrapS, b.Sampler.WrapT
	cs, ct := q.Coord[0], q.Coord[1]
	o0, o1, o2, o3 := q.Out[0], q.Out[1], q.Out[2], q.Out[3]
	act := q.Active
	if n < 64 {
		act &= 1<<uint(n) - 1
	}
	if len(cs) < n || len(ct) < n || len(o0) < n || len(o1) < n || len(o2) < n || len(o3) < n {
		for act != 0 {
			i := bits.TrailingZeros64(act)
			act &= act - 1
			putF(q, i, b.sampleF(q, i, b.lambda(q, i), false))
		}
		return
	}
	for act != 0 {
		i := bits.TrailingZeros64(act)
		act &= act - 1
		l0, l1, w, _ := b.levelsFor(b.lambda(q, i))
		m0, m1 := b.levels[0][l0-b.base], b.levels[0][l1-b.base]
		if m0 == nil || m1 == nil { // not reached: Set trims q to defined levels
			o0[i], o1[i], o2[i], o3[i] = 0, 0, 0, 1
			continue
		}
		v := bilin8(m0, b.lut, 0, cs[i], ct[i], ws, wt, 0, 0)
		if w > 0 && l1 != l0 {
			v = lerp4(v, bilin8(m1, b.lut, 0, cs[i], ct[i], ws, wt, 0, 0), w)
		}
		o0[i], o1[i], o2[i], o3[i] = v[0], v[1], v[2], v[3]
	}
}

// fastBilinear is the RGBA8 2D LINEAR (no mipmaps) path: the common case
// for maps and three.js textures.
func (b *Bound) fastBilinear(q *sir.TexQuery, n int) {
	m := b.levels[0][0]
	ws, wt := b.Sampler.WrapS, b.Sampler.WrapT
	cs, ct := q.Coord[0], q.Coord[1]
	o0, o1, o2, o3 := q.Out[0], q.Out[1], q.Out[2], q.Out[3]
	if len(cs) < n || len(ct) < n || len(o0) < n || len(o1) < n || len(o2) < n || len(o3) < n {
		for i := 0; i < n; i++ {
			if q.Active&(1<<uint(i)) != 0 {
				putF(q, i, b.sampleF(q, i, 0, false))
			}
		}
		return
	}
	act := q.Active
	if n < 64 {
		act &= 1<<uint(n) - 1
	}
	for act != 0 {
		i := bits.TrailingZeros64(act)
		act &= act - 1
		v := bilin8(m, b.lut, 0, cs[i], ct[i], ws, wt, 0, 0)
		o0[i], o1[i], o2[i], o3[i] = v[0], v[1], v[2], v[3]
	}
}

func clampI(i, n int) int {
	if i < 0 {
		return 0
	}
	if i >= n {
		return n - 1
	}
	return i
}
