//go:build ignore

// gen.go writes transforms_gen.go: straight-line versions of the VP9 inverse
// DCT (sizes 4..32) and inverse ADST (sizes 4..16) of the VP9 specification,
// section 8.7.1, which are bit-exact with libvpx's vpx_highbd_idct*_c /
// vpx_highbd_iadst*_c for inputs below libvpx's validity limit (2^25).
//
// The butterfly steps are executed symbolically, exactly as the
// specification lists them. Every value is a linear expression over the
// transform inputs; each Round2 and Hadamard step becomes one Go statement on
// a local variable and the array permutations become renamings. Variants for
// rows/columns whose trailing inputs are known to be zero are produced by
// propagating the zeros through the same steps (terms with a zero operand are
// dropped, which leaves every intermediate value unchanged).
//
// The generator also tracks, for every intermediate value, its exact linear
// dependence on the inputs plus a bound on the accumulated rounding error.
// From that it proves (and fails loudly otherwise) that with inputs of
// magnitude < 2^25 no intermediate value reaches 2^31, so the int64 Go code
// equals libvpx's int32/int64 C arithmetic, and it derives fastLimit: the
// power-of-two input bound below which the row outputs stay below 2^25, so
// the column pass needs no validity check (see itx.go).
//
// Run with: go run gen.go (from this directory).
package main

import (
	"bytes"
	"fmt"
	"go/format"
	"log"
	"math"
	"os"
	"sort"
	"strings"
)

var cos64Lookup = [33]int{
	16384, 16364, 16305, 16207, 16069, 15893, 15679, 15426,
	15137, 14811, 14449, 14053, 13623, 13160, 12665, 12140,
	11585, 11003, 10394, 9760, 9102, 8423, 7723, 7005,
	6270, 5520, 4756, 3981, 3196, 2404, 1606, 804,
	0,
}

func cos64(angle int) int {
	a := angle & 127
	switch {
	case a <= 32:
		return cos64Lookup[a]
	case a <= 64:
		return -cos64Lookup[64-a]
	case a <= 96:
		return -cos64Lookup[a-64]
	default:
		return cos64Lookup[128-a]
	}
}

func sin64(angle int) int { return cos64(angle - 32) }

const (
	sinpi19 = 5283
	sinpi29 = 9929
	sinpi39 = 13377
	sinpi49 = 15212
)

func brev(numBits, x int) int {
	t := 0
	for i := 0; i < numBits; i++ {
		t |= ((x >> i) & 1) << (numBits - 1 - i)
	}
	return t
}

// term is coef * variable.
type term struct {
	c int
	v int // variable index
}

// expr is a linear expression sum(c_i * var_i); empty means zero.
type expr []term

// variable is a materialised Go local.
type variable struct {
	name string
	dep  []float64 // exact linear dependence on the n inputs
	err  float64   // bound on the accumulated rounding error
}

type gen struct {
	out  *bytes.Buffer
	n    int
	vars []variable
	T    []expr
	S    []expr
	// maxRel is the largest L1 norm (relative to the input bound) seen on a
	// value libvpx keeps in 32 bits; maxErr the matching rounding slop.
	maxBound func(in float64) float64
	checks   []func(in float64) float64
}

func (g *gen) emit(format string, args ...any) {
	fmt.Fprintf(g.out, "\t"+format+"\n", args...)
}

// dep returns the dependence vector and error bound of an expression.
func (g *gen) dep(e expr) ([]float64, float64) {
	d := make([]float64, g.n)
	er := 0.0
	for _, t := range e {
		v := g.vars[t.v]
		for i := range d {
			d[i] += float64(t.c) * v.dep[i]
		}
		er += math.Abs(float64(t.c)) * v.err
	}
	return d, er
}

func l1(d []float64) float64 {
	s := 0.0
	for _, x := range d {
		s += math.Abs(x)
	}
	return s
}

// check32 records that the value of e is held in 32 bits by libvpx.
func (g *gen) check32(e expr) {
	d, er := g.dep(e)
	n := l1(d)
	g.checks = append(g.checks, func(in float64) float64 { return in*n + er })
}

func add(a, b expr) expr {
	r := append(expr{}, a...)
outer:
	for _, t := range b {
		for i := range r {
			if r[i].v == t.v {
				r[i].c += t.c
				continue outer
			}
		}
		r = append(r, t)
	}
	// drop zero coefficients
	k := 0
	for _, t := range r {
		if t.c != 0 {
			r[k] = t
			k++
		}
	}
	return r[:k]
}

func scale(a expr, c int) expr {
	if c == 0 {
		return nil
	}
	r := make(expr, len(a))
	for i, t := range a {
		r[i] = term{t.c * c, t.v}
	}
	return r
}

func neg(a expr) expr { return scale(a, -1) }

// str formats an expression as Go source.
func (g *gen) str(e expr) string {
	// group terms with equal |coef| as (a+b)*c when that saves a multiply
	var sb strings.Builder
	type grp struct {
		c   int
		pos []string
		neg []string
	}
	var groups []*grp
	for _, t := range e {
		c := t.c
		sign := 1
		if c < 0 {
			c, sign = -c, -1
		}
		var gp *grp
		for _, x := range groups {
			if x.c == c {
				gp = x
			}
		}
		if gp == nil {
			gp = &grp{c: c}
			groups = append(groups, gp)
		}
		if sign > 0 {
			gp.pos = append(gp.pos, g.vars[t.v].name)
		} else {
			gp.neg = append(gp.neg, g.vars[t.v].name)
		}
	}
	for i, gp := range groups {
		inner := ""
		sign := "+"
		pos, ng := gp.pos, gp.neg
		if len(pos) == 0 {
			pos, ng = ng, pos
			sign = "-"
		}
		inner = strings.Join(pos, "+")
		for _, x := range ng {
			inner += "-" + x
		}
		mul := ""
		if gp.c != 1 {
			mul = fmt.Sprintf("*%d", gp.c)
		}
		single := len(pos)+len(ng) == 1
		if !single && mul != "" {
			inner = "(" + inner + ")"
		}
		if i == 0 {
			if sign == "-" {
				if single || mul != "" {
					sb.WriteString("-" + inner + mul)
				} else {
					sb.WriteString("-(" + inner + ")")
				}
			} else {
				sb.WriteString(inner + mul)
			}
		} else {
			if !single && mul == "" {
				inner = "(" + inner + ")"
			}
			sb.WriteString(" " + sign + " " + inner + mul)
		}
	}
	return sb.String()
}

func (g *gen) newVar(d []float64, er float64) int {
	g.vars = append(g.vars, variable{name: fmt.Sprintf("x%d", len(g.vars)), dep: d, err: er})
	return len(g.vars) - 1
}

// mat materialises e as a variable (a plain sum, no rounding).
func (g *gen) mat(e expr) expr {
	if len(e) == 0 {
		return nil
	}
	if len(e) == 1 && e[0].c == 1 {
		return e
	}
	if len(e) == 1 && e[0].c == -1 {
		return e // keep negation symbolic
	}
	d, er := g.dep(e)
	v := g.newVar(d, er)
	g.emit("%s := %s", g.vars[v].name, g.str(e))
	g.check32(expr{{1, v}})
	return expr{{1, v}}
}

// round14 materialises Round2(e, 14).
func (g *gen) round14(e expr) expr {
	if len(e) == 0 {
		return nil
	}
	d, er := g.dep(e)
	for i := range d {
		d[i] /= 16384
	}
	v := g.newVar(d, er/16384+0.5)
	g.emit("%s := (%s + 8192) >> 14", g.vars[v].name, g.str(e))
	g.check32(expr{{1, v}})
	return expr{{1, v}}
}

// B is the butterfly rotation B( a, b, angle, flip ) of spec 8.7.1.1.
func (g *gen) B(a, b, angle, flip int) {
	c, s := cos64(angle), sin64(angle)
	ta, tb := g.T[a], g.T[b]
	if (angle-16)%32 == 0 {
		// libvpx computes (T[a] +- T[b]) in 32 bits first.
		var v, w expr
		if angle&32 != 0 {
			v, w = add(ta, tb), add(neg(ta), tb)
		} else {
			v, w = add(ta, neg(tb)), add(ta, tb)
		}
		g.check32(v)
		g.check32(w)
	}
	x := add(scale(ta, c), scale(tb, -s))
	y := add(scale(ta, s), scale(tb, c))
	na, nb := g.round14(x), g.round14(y)
	if flip != 0 {
		na, nb = nb, na
	}
	g.T[a], g.T[b] = na, nb
}

// H is the Hadamard rotation H( a, b, flip ).
func (g *gen) H(a, b, flip int) {
	if flip != 0 {
		a, b = b, a
	}
	x, y := g.T[a], g.T[b]
	g.T[a], g.T[b] = g.mat(add(x, y)), g.mat(add(x, neg(y)))
}

// SB is the rotation into the high-precision array S.
func (g *gen) SB(a, b, angle, flip int) {
	c, s := cos64(angle), sin64(angle)
	ta, tb := g.T[a], g.T[b]
	sa := add(scale(ta, c), scale(tb, -s))
	sbv := add(scale(ta, s), scale(tb, c))
	if flip != 0 {
		sa, sbv = sbv, sa
	}
	g.S[a], g.S[b] = sa, sbv
}

// SH is the Hadamard rotation with rounding from S into T.
func (g *gen) SH(a, b int) {
	sa, sbv := g.S[a], g.S[b]
	g.T[a], g.T[b] = g.round14(add(sa, sbv)), g.round14(add(sa, neg(sbv)))
}

func (g *gen) idctProcess(n int) {
	n0, n1, n2, n3 := 1<<n, 1<<(n-1), 1<<(n-2), 0
	if n >= 3 {
		n3 = 1 << (n - 3)
	}
	// step 1
	if n == 2 {
		g.B(0, 1, 16, 1)
	} else {
		g.idctProcess(n - 1)
	}
	// step 2
	for i := 0; i < n2; i++ {
		g.B(n1+i, n0-1-i, 32-brev(5, n1+i), 0)
	}
	// step 3
	if n >= 3 {
		for i := 0; i < n3; i++ {
			for j := 0; j < 2; j++ {
				g.H(n1+4*i+2*j, n1+1+4*i+2*j, j)
			}
		}
	}
	// step 4
	if n == 5 {
		for i := 0; i < 2; i++ {
			for j := 0; j < 2; j++ {
				g.B(n0-n+3-n2*j-4*i, n1+n-4+n2*j+4*i, 28-16*i+56*j, 1)
			}
		}
		for i := 0; i < 2; i++ {
			for j := 0; j < 4; j++ {
				g.H(n1+n3*j+i, n1+n2-5+n3*j-i, j&1)
			}
		}
	}
	// step 5
	if n >= 4 {
		ni := 0
		if n == 5 {
			ni = 1
		}
		for i := 0; i <= ni; i++ {
			for j := 0; j < 2; j++ {
				g.B(n0-n+2-i-n2*j, n1+n-3+i+n2*j, 24+48*j, 1)
			}
		}
		for i := 0; i <= 2*n-7; i++ {
			for j := 0; j < 2; j++ {
				g.H(n1+n2*j+i, n1+n2-1+n2*j-i, j&1)
			}
		}
	}
	// step 6
	if n >= 3 {
		for i := 0; i < n3; i++ {
			g.B(n0-n3-1-i, n1+n3+i, 16, 1)
		}
	}
	// step 7
	for i := 0; i < n1; i++ {
		g.H(i, n0-1-i, 0)
	}
}

func (g *gen) adst4() {
	t := g.T
	s0 := scale(t[0], sinpi19)
	s1 := scale(t[0], sinpi29)
	s2 := scale(t[1], sinpi39)
	s3 := scale(t[2], sinpi49)
	s4 := scale(t[2], sinpi19)
	s5 := scale(t[3], sinpi29)
	s6 := scale(t[3], sinpi49)
	v := add(add(t[0], neg(t[2])), t[3])
	v = g.mat(v)
	g.check32(v)
	s7 := scale(v, sinpi39)
	x0 := add(add(s0, s3), s5)
	x1 := add(add(s1, neg(s4)), neg(s6))
	x2 := s7
	x3 := s2
	o0 := add(x0, x3)
	o1 := add(x1, x3)
	o2 := x2
	o3 := add(add(x0, x1), neg(x3))
	g.T[0], g.T[1], g.T[2], g.T[3] = g.round14(o0), g.round14(o1), g.round14(o2), g.round14(o3)
}

func (g *gen) adstInPerm(n int) {
	n0, n1 := 1<<n, 1<<(n-1)
	c := append([]expr{}, g.T...)
	for i := 0; i < n1; i++ {
		g.T[2*i] = c[n0-1-2*i]
		g.T[2*i+1] = c[2*i]
	}
}

func (g *gen) adstOutPerm(n int) {
	c := append([]expr{}, g.T...)
	if n == 4 {
		for a := 0; a < 2; a++ {
			for b := 0; b < 2; b++ {
				for cc := 0; cc < 2; cc++ {
					for d := 0; d < 2; d++ {
						g.T[8*a+4*b+2*cc+d] = c[8*(d^cc)+4*(cc^b)+2*(b^a)+a]
					}
				}
			}
		}
		return
	}
	for a := 0; a < 2; a++ {
		for b := 0; b < 2; b++ {
			for cc := 0; cc < 2; cc++ {
				g.T[4*a+2*b+cc] = c[4*(cc^b)+2*(b^a)+a]
			}
		}
	}
}

func (g *gen) adst8() {
	g.adstInPerm(3)
	for i := 0; i < 4; i++ {
		g.SB(2*i, 1+2*i, 30-8*i, 1)
	}
	for i := 0; i < 4; i++ {
		g.SH(i, 4+i)
	}
	for i := 0; i < 2; i++ {
		g.SB(4+3*i, 5+i, 24-16*i, 1)
	}
	for i := 0; i < 2; i++ {
		g.SH(4+i, 6+i)
	}
	for i := 0; i < 2; i++ {
		g.H(i, 2+i, 0)
	}
	for i := 0; i < 2; i++ {
		g.B(2+4*i, 3+4*i, 16, 1)
	}
	g.adstOutPerm(3)
	for i := 0; i < 4; i++ {
		g.T[1+2*i] = neg(g.T[1+2*i])
	}
}

func (g *gen) adst16() {
	g.adstInPerm(4)
	for i := 0; i < 8; i++ {
		g.SB(2*i, 1+2*i, 31-4*i, 1)
	}
	for i := 0; i < 8; i++ {
		g.SH(i, 8+i)
	}
	for i := 0; i < 4; i++ {
		g.SB(8+2*i, 9+2*i, 28-16*i, 1)
	}
	for i := 0; i < 4; i++ {
		g.SH(8+i, 12+i)
	}
	for i := 0; i < 4; i++ {
		g.H(i, 4+i, 0)
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			g.SB(4+8*i+3*j, 5+8*i+j, 24-16*j, 1)
		}
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			g.SH(4+8*j+i, 6+8*j+i)
		}
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			g.H(8*j+i, 2+8*j+i, 0)
		}
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			g.B(2+4*j+8*i, 3+4*j+8*i, 48+64*(i^j), 0)
		}
	}
	g.adstOutPerm(4)
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			g.T[1+12*j+2*i] = neg(g.T[1+12*j+2*i])
		}
	}
}

// fnInfo describes one generated function.
type fnInfo struct {
	name      string
	kind      string // "dct" or "adst"
	n, k      int
	col       bool
	outBounds []func(in float64) float64
	checks    []func(in float64) float64
}

// genFn writes one 1-D transform of size 1<<log2n with only the first k
// inputs possibly non-zero. Row variants read in[0..k-1] and write out[0..n-1]
// as int32. Column variants read in[0], in[n], ... (stride n, the row-pass
// buffer) and write Round2(result, shift) into out[0..n-1].
func genFn(buf *bytes.Buffer, kind string, log2n, k int, col bool) fnInfo {
	n := 1 << log2n
	g := &gen{out: buf, n: n}
	suffix := "r"
	if col {
		suffix = "c"
	}
	name := fmt.Sprintf("%s%d_%d%s", kind, n, k, suffix)
	is, os := 1, 1
	if col {
		// columns read the row-pass buffer and write the transposed
		// result buffer, both with stride n
		is, os = n, n
		fmt.Fprintf(buf, "\nfunc %s(in, out []int32) {\n", name)
	} else {
		fmt.Fprintf(buf, "\n// %s returns the OR of its inputs (nz) and of their\n// x^(x>>31) (mg); it writes nothing when all inputs are zero.\nfunc %s(in, out []int32) (nz, mg int32) {\n", name, name)
	}
	g.emit("_ = in[%d]", (k-1)*is)
	if !col {
		for i := 0; i < k; i++ {
			g.emit("v%d := in[%d]", i, i)
		}
		var a, b []string
		for i := 0; i < k; i++ {
			a = append(a, fmt.Sprintf("v%d", i))
			b = append(b, fmt.Sprintf("(v%d ^ (v%d >> 31))", i, i))
		}
		g.emit("nz = %s", strings.Join(a, " | "))
		g.emit("mg = %s", strings.Join(b, " | "))
		g.emit("if nz == 0 {\n\t\treturn\n\t}")
	}
	g.emit("_ = out[%d]", (n-1)*os)
	g.T = make([]expr, n)
	g.S = make([]expr, n)
	inVar := make([]expr, n)
	for i := 0; i < k; i++ {
		d := make([]float64, n)
		d[i] = 1
		v := g.newVar(d, 0)
		g.vars[v].name = fmt.Sprintf("i%d", i)
		inVar[i] = expr{{1, v}}
	}
	// load only the used inputs
	for i := 0; i < k; i++ {
		if col {
			g.emit("i%d := int64(in[%d])", i, i*is)
		} else {
			g.emit("i%d := int64(v%d)", i, i)
		}
	}
	switch kind {
	case "dct":
		for i := 0; i < n; i++ {
			g.T[i] = inVar[brev(log2n, i)]
		}
		g.idctProcess(log2n)
	case "adst":
		copy(g.T, inVar)
		switch n {
		case 4:
			g.adst4()
		case 8:
			g.adst8()
		case 16:
			g.adst16()
		}
	}
	shift := 0
	if col {
		shift = min(6, log2n+2)
	}
	var ob []func(float64) float64
	for i := 0; i < n; i++ {
		e := g.T[i]
		d, er := g.dep(e)
		nn := l1(d)
		ob = append(ob, func(in float64) float64 { return in*nn + er })
		if len(e) == 0 {
			g.emit("out[%d] = 0", i*os)
			continue
		}
		s := g.str(e)
		if shift == 0 {
			g.emit("out[%d] = int32(%s)", i*os, s)
		} else {
			// libvpx: ROUND_POWER_OF_TWO(temp_out[j], shift) on the int32.
			g.emit("out[%d] = int32((%s + %d) >> %d)", i*os, s, 1<<(shift-1), shift)
			g.checks = append(g.checks, func(in float64) float64 { return in*nn + er + float64(int(1)<<(shift-1)) })
		}
	}
	if !col {
		g.emit("return")
	}
	fmt.Fprintf(buf, "}\n")
	return fnInfo{name: name, kind: kind, n: n, k: k, col: col, outBounds: ob, checks: g.checks}
}

// run1D applies the 1-D transform to the input expressions (zero-length for
// zero inputs) and returns the output expressions.
func (g *gen) run1D(kind string, log2n int, in []expr) []expr {
	n := 1 << log2n
	g.T = make([]expr, n)
	g.S = make([]expr, n)
	switch kind {
	case "dct":
		for i := 0; i < n; i++ {
			g.T[i] = in[brev(log2n, i)]
		}
		g.idctProcess(log2n)
	default:
		copy(g.T, in)
		switch n {
		case 4:
			g.adst4()
		case 8:
			g.adst8()
		default:
			g.adst16()
		}
	}
	return append([]expr(nil), g.T...)
}

// gen4x4 writes the whole 4x4 inverse transform for one type: rows, then
// columns on local variables, into res. The 1-D steps are the ones of the
// standalone 4-point functions (whose bounds main checks).
func gen4x4(buf *bytes.Buffer, rowKind, colKind string) {
	name := fmt.Sprintf("tx4x4%s%s", strings.Title(rowKind), strings.Title(colKind))
	fmt.Fprintf(buf, "\n// %s is the 4x4 inverse transform (rows %s, columns %s) of c\n// into res (after the final Round2 by 4). It returns false without\n// writing when some |c[i]| reaches lim (the caller then takes the checked\n// path).\nfunc %s(c []int32, res *[16]int32, lim int32) bool {\n", name, rowKind, colKind, name)
	g := &gen{out: buf, n: 16}
	g.emit("_ = c[15]")
	var mg []string
	for i := 0; i < 16; i++ {
		g.emit("v%d := c[%d]", i, i)
		mg = append(mg, fmt.Sprintf("(v%d ^ (v%d >> 31))", i, i))
	}
	g.emit("if %s >= lim {\n\t\treturn false\n\t}", strings.Join(mg, " | "))
	var rows [4][]expr
	for r := 0; r < 4; r++ {
		in := make([]expr, 4)
		for j := 0; j < 4; j++ {
			d := make([]float64, 16)
			d[r*4+j] = 1
			v := g.newVar(d, 0)
			g.vars[v].name = fmt.Sprintf("i%d", r*4+j)
			g.emit("i%d := int64(v%d)", r*4+j, r*4+j)
			in[j] = expr{{1, v}}
		}
		rows[r] = g.run1D(rowKind, 2, in)
		for j := range rows[r] {
			rows[r][j] = g.matNamed(rows[r][j])
		}
	}
	for j := 0; j < 4; j++ {
		in := make([]expr, 4)
		for r := 0; r < 4; r++ {
			in[r] = rows[r][j]
		}
		out := g.run1D(colKind, 2, in)
		for i, e := range out {
			if len(e) == 0 {
				g.emit("res[%d] = 0", i*4+j)
				continue
			}
			g.emit("res[%d] = int32((%s + 8) >> 4)", i*4+j, g.str(e))
		}
	}
	g.emit("return true")
	fmt.Fprintf(buf, "}\n")
}

// matNamed materialises e unless it is a single variable (row outputs are
// libvpx's int32 row-pass buffer values).
func (g *gen) matNamed(e expr) expr {
	if len(e) == 0 || len(e) == 1 && (e[0].c == 1 || e[0].c == -1) {
		return e
	}
	return g.mat(e)
}

// txCode numbers the 1-D transforms for the dispatchers: kind (0 DCT,
// 1 ADST) * 4 + log2n - 2.
func txCode(kind string, log2n int) int {
	c := log2n - 2
	if kind == "adst" {
		c += 4
	}
	return c
}

func main() {
	var buf bytes.Buffer
	buf.WriteString("// Code generated by gen.go; DO NOT EDIT.\n\npackage itx\n")
	const limit = 1 << 25 // libvpx HIGHBD_VALID_TXFM_MAGNITUDE_RANGE
	type key struct {
		kind string
		n    int
	}
	fastLimit := map[key]int{}
	dispatch := map[string][]string{}
	for _, kind := range []string{"dct", "adst"} {
		for log2n := 2; log2n <= 5; log2n++ {
			if kind == "adst" && log2n == 5 {
				continue
			}
			n := 1 << log2n
			var rowNames, colNames []string
			for k := 1; k <= n; k *= 2 {
				for _, col := range []bool{false, true} {
					fi := genFn(&buf, kind, log2n, k, col)
					// libvpx keeps these values in 32 bits: they must not
					// overflow for any valid (< 2^25) input.
					for _, c := range fi.checks {
						if b := c(limit - 1); b >= 1<<31-1 {
							log.Fatalf("%s: intermediate bound %.0f overflows int32", fi.name, b)
						}
					}
					if col {
						colNames = append(colNames, fi.name)
						continue
					}
					rowNames = append(rowNames, fi.name)
					if k == n {
						// largest power of two p with row outputs < 2^25 for inputs <= p
						p := 1
						for {
							ok := true
							for _, ob := range fi.outBounds {
								if ob(float64(2*p)) >= limit-1 {
									ok = false
								}
							}
							if !ok {
								break
							}
							p *= 2
						}
						fastLimit[key{kind, n}] = p
					}
				}
			}
			for _, x := range []struct {
				pass  string
				names []string
			}{{"row", rowNames}, {"col", colNames}} {
				for ki, nm := range x.names {
					call := "%s(in, out)"
					if x.pass == "row" {
						call = "return %s(in, out)"
					}
					dispatch[x.pass] = append(dispatch[x.pass], fmt.Sprintf("\tcase %d:\n\t\t"+call+"\n", txCode(kind, log2n)*8+ki, nm))
				}
			}
		}
	}
	for _, rk := range []string{"dct", "adst"} {
		for _, ck := range []string{"dct", "adst"} {
			gen4x4(&buf, rk, ck)
		}
	}
	for _, pass := range []string{"row", "col"} {
		ret := ""
		if pass == "row" {
			ret = " (nz, mg int32)"
		}
		fmt.Fprintf(&buf, "\n// %s1D runs the %s transform t (see txCode) with 1<<ki possibly\n// non-zero inputs. Direct calls keep the buffers on the caller's stack.\nfunc %s1D(t, ki int, in, out []int32)%s {\n\tswitch t*8 + ki {\n", pass, pass, pass, ret)
		for _, c := range dispatch[pass] {
			buf.WriteString(c)
		}
		buf.WriteString("\t}\n")
		if pass == "row" {
			buf.WriteString("\treturn 0, 0\n")
		}
		buf.WriteString("}\n")
	}
	var keys []key
	for k := range fastLimit {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].kind != keys[j].kind {
			return keys[i].kind < keys[j].kind
		}
		return keys[i].n < keys[j].n
	})
	buf.WriteString("\n// Row-pass input bounds (powers of two) below which every row output\n// has magnitude < 2^25, so the column pass needs no validity check.\nconst (\n")
	for _, k := range keys {
		fmt.Fprintf(&buf, "\tfastLimit%s%d = %d\n", strings.ToUpper(k.kind[:1])+k.kind[1:], k.n, fastLimit[k])
	}
	buf.WriteString(")\n")
	src, err := format.Source(buf.Bytes())
	if err != nil {
		os.Stdout.Write(buf.Bytes())
		log.Fatal(err)
	}
	if err := os.WriteFile("transforms_gen.go", src, 0o644); err != nil {
		log.Fatal(err)
	}
}
