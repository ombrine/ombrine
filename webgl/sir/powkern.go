// log2 / exp2 cores, mechanically expanded from one statement list into a
// scalar and an interleaved 4-lane version that compute bit-identical
// results. Edit every copy of a statement together (TestPow4MatchesScalar
// checks them against each other).

package sir

import "math"

// log2Core returns log2(x) for a positive, finite, normal float64 x.
func log2Core(x float64) float64 {
	b := math.Float64bits(x)
	adj := uint64(0)
	if b&mantMask > sqrt2Mant {
		adj = 1
	}
	e := float64(int64(b>>52) - 1023 + int64(adj))
	m := math.Float64frombits(b&mantMask | (1023-adj)<<52)
	s := (m - 1) / (m + 1)
	s2 := float64(s * s)
	s4 := float64(s2 * s2)
	s8 := float64(s4 * s4)
	s16 := float64(s8 * s8)
	a01 := float64(l2c1*s2) + 1
	a23 := float64(l2c3*s2) + l2c2
	a45 := float64(l2c5*s2) + l2c4
	a67 := float64(l2c7*s2) + l2c6
	a89 := float64(l2c9*s2) + l2c8
	b03 := float64(a23*s4) + a01
	b47 := float64(a67*s4) + a45
	c07 := float64(b47*s8) + b03
	q := float64(a89*s16) + c07
	L := e + float64(float64(l2k*s)*q)
	return L
}

// exp2Core returns 2^t for t in [-160, 130].
func exp2Core(t float64) float64 {
	kd := t + exp2Shifter
	k := int64(math.Float64bits(kd) - exp2ShifterBits)
	f := t - (kd - exp2Shifter)
	f2 := float64(f * f)
	f4 := float64(f2 * f2)
	p01 := float64(e2c1*f) + 1
	p23 := float64(e2c3*f) + e2c2
	p45 := float64(e2c5*f) + e2c4
	p03 := float64(p23*f2) + p01
	p := float64(p45*f4) + p03
	r := float64(exp2Tab[k&63]*p) * math.Float64frombits(uint64((k>>6)+1023)<<52)
	return r
}

// pow4 computes pow for 4 lanes whose bases are positive and finite and
// whose y*log2(x) lies in [-160, 130] (checked; otherwise ok is false
// and nothing is written). The 4 independent chains are interleaved.
func pow4(d *[4]float32, a *[4]float32, y float64) (ok bool) {
	x0 := float64(a[0])
	x1 := float64(a[1])
	x2 := float64(a[2])
	x3 := float64(a[3])
	b0 := math.Float64bits(x0)
	b1 := math.Float64bits(x1)
	b2 := math.Float64bits(x2)
	b3 := math.Float64bits(x3)
	adj0 := uint64(0)
	adj1 := uint64(0)
	adj2 := uint64(0)
	adj3 := uint64(0)
	if b0&mantMask > sqrt2Mant {
		adj0 = 1
	}
	if b1&mantMask > sqrt2Mant {
		adj1 = 1
	}
	if b2&mantMask > sqrt2Mant {
		adj2 = 1
	}
	if b3&mantMask > sqrt2Mant {
		adj3 = 1
	}
	e0 := float64(int64(b0>>52) - 1023 + int64(adj0))
	e1 := float64(int64(b1>>52) - 1023 + int64(adj1))
	e2 := float64(int64(b2>>52) - 1023 + int64(adj2))
	e3 := float64(int64(b3>>52) - 1023 + int64(adj3))
	m0 := math.Float64frombits(b0&mantMask | (1023-adj0)<<52)
	m1 := math.Float64frombits(b1&mantMask | (1023-adj1)<<52)
	m2 := math.Float64frombits(b2&mantMask | (1023-adj2)<<52)
	m3 := math.Float64frombits(b3&mantMask | (1023-adj3)<<52)
	s0 := (m0 - 1) / (m0 + 1)
	s1 := (m1 - 1) / (m1 + 1)
	s2 := (m2 - 1) / (m2 + 1)
	s3 := (m3 - 1) / (m3 + 1)
	s20 := float64(s0 * s0)
	s21 := float64(s1 * s1)
	s22 := float64(s2 * s2)
	s23 := float64(s3 * s3)
	s40 := float64(s20 * s20)
	s41 := float64(s21 * s21)
	s42 := float64(s22 * s22)
	s43 := float64(s23 * s23)
	s80 := float64(s40 * s40)
	s81 := float64(s41 * s41)
	s82 := float64(s42 * s42)
	s83 := float64(s43 * s43)
	s160 := float64(s80 * s80)
	s161 := float64(s81 * s81)
	s162 := float64(s82 * s82)
	s163 := float64(s83 * s83)
	a010 := float64(l2c1*s20) + 1
	a011 := float64(l2c1*s21) + 1
	a012 := float64(l2c1*s22) + 1
	a013 := float64(l2c1*s23) + 1
	a230 := float64(l2c3*s20) + l2c2
	a231 := float64(l2c3*s21) + l2c2
	a232 := float64(l2c3*s22) + l2c2
	a233 := float64(l2c3*s23) + l2c2
	a450 := float64(l2c5*s20) + l2c4
	a451 := float64(l2c5*s21) + l2c4
	a452 := float64(l2c5*s22) + l2c4
	a453 := float64(l2c5*s23) + l2c4
	a670 := float64(l2c7*s20) + l2c6
	a671 := float64(l2c7*s21) + l2c6
	a672 := float64(l2c7*s22) + l2c6
	a673 := float64(l2c7*s23) + l2c6
	a890 := float64(l2c9*s20) + l2c8
	a891 := float64(l2c9*s21) + l2c8
	a892 := float64(l2c9*s22) + l2c8
	a893 := float64(l2c9*s23) + l2c8
	b030 := float64(a230*s40) + a010
	b031 := float64(a231*s41) + a011
	b032 := float64(a232*s42) + a012
	b033 := float64(a233*s43) + a013
	b470 := float64(a670*s40) + a450
	b471 := float64(a671*s41) + a451
	b472 := float64(a672*s42) + a452
	b473 := float64(a673*s43) + a453
	c070 := float64(b470*s80) + b030
	c071 := float64(b471*s81) + b031
	c072 := float64(b472*s82) + b032
	c073 := float64(b473*s83) + b033
	q0 := float64(a890*s160) + c070
	q1 := float64(a891*s161) + c071
	q2 := float64(a892*s162) + c072
	q3 := float64(a893*s163) + c073
	L0 := e0 + float64(float64(l2k*s0)*q0)
	L1 := e1 + float64(float64(l2k*s1)*q1)
	L2 := e2 + float64(float64(l2k*s2)*q2)
	L3 := e3 + float64(float64(l2k*s3)*q3)
	t0 := float64(y * L0)
	t1 := float64(y * L1)
	t2 := float64(y * L2)
	t3 := float64(y * L3)
	if !(t0 >= -160 && t0 <= 130 && t1 >= -160 && t1 <= 130 && t2 >= -160 && t2 <= 130 && t3 >= -160 && t3 <= 130) {
		return false
	}
	kd0 := t0 + exp2Shifter
	kd1 := t1 + exp2Shifter
	kd2 := t2 + exp2Shifter
	kd3 := t3 + exp2Shifter
	k0 := int64(math.Float64bits(kd0) - exp2ShifterBits)
	k1 := int64(math.Float64bits(kd1) - exp2ShifterBits)
	k2 := int64(math.Float64bits(kd2) - exp2ShifterBits)
	k3 := int64(math.Float64bits(kd3) - exp2ShifterBits)
	f0 := t0 - (kd0 - exp2Shifter)
	f1 := t1 - (kd1 - exp2Shifter)
	f2 := t2 - (kd2 - exp2Shifter)
	f3 := t3 - (kd3 - exp2Shifter)
	f20 := float64(f0 * f0)
	f21 := float64(f1 * f1)
	f22 := float64(f2 * f2)
	f23 := float64(f3 * f3)
	f40 := float64(f20 * f20)
	f41 := float64(f21 * f21)
	f42 := float64(f22 * f22)
	f43 := float64(f23 * f23)
	p010 := float64(e2c1*f0) + 1
	p011 := float64(e2c1*f1) + 1
	p012 := float64(e2c1*f2) + 1
	p013 := float64(e2c1*f3) + 1
	p230 := float64(e2c3*f0) + e2c2
	p231 := float64(e2c3*f1) + e2c2
	p232 := float64(e2c3*f2) + e2c2
	p233 := float64(e2c3*f3) + e2c2
	p450 := float64(e2c5*f0) + e2c4
	p451 := float64(e2c5*f1) + e2c4
	p452 := float64(e2c5*f2) + e2c4
	p453 := float64(e2c5*f3) + e2c4
	p030 := float64(p230*f20) + p010
	p031 := float64(p231*f21) + p011
	p032 := float64(p232*f22) + p012
	p033 := float64(p233*f23) + p013
	p0 := float64(p450*f40) + p030
	p1 := float64(p451*f41) + p031
	p2 := float64(p452*f42) + p032
	p3 := float64(p453*f43) + p033
	r0 := float64(exp2Tab[k0&63]*p0) * math.Float64frombits(uint64((k0>>6)+1023)<<52)
	r1 := float64(exp2Tab[k1&63]*p1) * math.Float64frombits(uint64((k1>>6)+1023)<<52)
	r2 := float64(exp2Tab[k2&63]*p2) * math.Float64frombits(uint64((k2>>6)+1023)<<52)
	r3 := float64(exp2Tab[k3&63]*p3) * math.Float64frombits(uint64((k3>>6)+1023)<<52)
	d[0] = float32(r0)
	d[1] = float32(r1)
	d[2] = float32(r2)
	d[3] = float32(r3)
	return true
}
