//go:build ignore

// gen.go writes transforms_gen.go: straight-line versions of the inverse DCT
// (sizes 4..64) and inverse ADST (sizes 8 and 16) of the AV1 specification,
// section 7.13.2. The butterfly steps are executed symbolically, exactly as
// the specification lists them, and every B() and H() call becomes one or
// two Go statements on local variables; the array permutations become
// renamings. Variants for blocks whose trailing inputs are known to be zero
// are produced by propagating the zeros through the same steps (B and H with
// a zero operand are simplified algebraically, the results are identical).
//
// Run with: go run gen.go (from this directory).
package main

import (
	"bytes"
	"fmt"
	"go/format"
	"log"
	"os"
	"strings"
)

// Cos128_Lookup from spec section 7.13.2.1.
var cos128Lookup = [65]int{
	4096, 4095, 4091, 4085, 4076, 4065, 4052, 4036,
	4017, 3996, 3973, 3948, 3920, 3889, 3857, 3822,
	3784, 3745, 3703, 3659, 3612, 3564, 3513, 3461,
	3406, 3349, 3290, 3229, 3166, 3102, 3035, 2967,
	2896, 2824, 2751, 2675, 2598, 2520, 2440, 2359,
	2276, 2191, 2106, 2019, 1931, 1842, 1751, 1660,
	1567, 1474, 1380, 1285, 1189, 1092, 995, 897,
	799, 700, 601, 501, 401, 301, 201, 101, 0,
}

func cos128(angle int) int {
	a := angle & 255
	switch {
	case a <= 64:
		return cos128Lookup[a]
	case a <= 128:
		return -cos128Lookup[128-a]
	case a <= 192:
		return -cos128Lookup[a-128]
	default:
		return cos128Lookup[256-a]
	}
}

func sin128(angle int) int { return cos128(angle - 64) }

func brev(numBits, x int) int {
	t := 0
	for i := 0; i < numBits; i++ {
		bit := (x >> i) & 1
		t += bit << (numBits - 1 - i)
	}
	return t
}

// gen holds the symbolic state of the array T: name[i] is the Go variable
// currently holding T[i] ("" means the value is known to be zero) and neg[i]
// says the stored value must be negated (used by the ADST output permutation).
type gen struct {
	out  *bytes.Buffer
	name []string
	neg  []bool
	nv   int
}

func (g *gen) fresh() string {
	g.nv++
	return fmt.Sprintf("x%d", g.nv)
}

func (g *gen) emit(format string, args ...any) {
	fmt.Fprintf(g.out, "\t"+format+"\n", args...)
}

// lin returns the expression a*ca + b*cb, where an empty name is zero.
func lin(a string, ca int, b string, cb int) string {
	if a == "" || ca == 0 {
		a, ca = "", 0
	}
	if b == "" || cb == 0 {
		b, cb = "", 0
	}
	switch {
	case a == "" && b == "":
		return ""
	case a == "":
		return fmt.Sprintf("%s*%d", b, cb)
	case b == "":
		return fmt.Sprintf("%s*%d", a, ca)
	case ca == cb:
		return fmt.Sprintf("(%s+%s)*%d", a, b, ca)
	case ca == -cb:
		return fmt.Sprintf("(%s-%s)*%d", a, b, ca)
	case cb < 0:
		return fmt.Sprintf("%s*%d-%s*%d", a, ca, b, -cb)
	default:
		return fmt.Sprintf("%s*%d+%s*%d", a, ca, b, cb)
	}
}

// B implements the butterfly rotation B( a, b, angle, flip, r ) of spec
// section 7.13.2.1.
func (g *gen) B(a, b, angle, flip int) {
	c, s := cos128(angle), sin128(angle)
	ta, tb := g.name[a], g.name[b]
	na, nb := "", ""
	if x := lin(ta, c, tb, -s); x != "" {
		na = g.fresh()
		g.emit("%s := (%s + 2048) >> 12", na, x)
	}
	if y := lin(ta, s, tb, c); y != "" {
		nb = g.fresh()
		g.emit("%s := (%s + 2048) >> 12", nb, y)
	}
	if flip != 0 {
		na, nb = nb, na
	}
	g.name[a], g.name[b] = na, nb
}

// H implements the Hadamard rotation H( a, b, flip, r ) of spec section
// 7.13.2.1, with clamping to [lo, hi].
func (g *gen) H(a, b, flip int) {
	if flip != 0 {
		a, b = b, a
	}
	ta, tb := g.name[a], g.name[b]
	na, nb := "", ""
	switch {
	case ta == "" && tb == "":
	case tb == "":
		na = g.fresh()
		g.emit("%s := min(max(%s, lo), hi)", na, ta)
		nb = na
	case ta == "":
		na, nb = g.fresh(), g.fresh()
		g.emit("%s := min(max(%s, lo), hi)", na, tb)
		g.emit("%s := min(max(-%s, lo), hi)", nb, tb)
	default:
		na, nb = g.fresh(), g.fresh()
		g.emit("%s := min(max(%s+%s, lo), hi)", na, ta, tb)
		g.emit("%s := min(max(%s-%s, lo), hi)", nb, ta, tb)
	}
	g.name[a], g.name[b] = na, nb
}

func (g *gen) load(n, k int, perm func(i int) int) {
	g.name = make([]string, n)
	g.neg = make([]bool, n)
	used := make([]bool, n)
	for i := 0; i < n; i++ {
		if src := perm(i); src < k {
			g.name[i] = fmt.Sprintf("i%d", src)
			used[src] = true
		}
	}
	for i := 0; i < k; i++ {
		if used[i] {
			g.emit("i%d := int64(t[%d])", i, i)
		}
	}
}

func (g *gen) store() {
	for i, nm := range g.name {
		switch {
		case nm == "":
			g.emit("t[%d] = 0", i)
		case g.neg[i]:
			g.emit("t[%d] = int32(-%s)", i, nm)
		default:
			g.emit("t[%d] = int32(%s)", i, nm)
		}
	}
}

// dct follows spec section 7.13.2.3 for size 1<<n with only the first k
// inputs possibly non-zero.
func (g *gen) dct(n, k int) {
	g.load(1<<n, k, func(i int) int { return brev(n, i) })
	if n == 6 {
		for i := 0; i < 16; i++ {
			g.B(32+i, 63-i, 63-4*brev(4, i), 0)
		}
	}
	if n >= 5 {
		for i := 0; i < 8; i++ {
			g.B(16+i, 31-i, 6+(brev(3, 7-i)<<3), 0)
		}
	}
	if n == 6 {
		for i := 0; i < 16; i++ {
			g.H(32+i*2, 33+i*2, i&1)
		}
	}
	if n >= 4 {
		for i := 0; i < 4; i++ {
			g.B(8+i, 15-i, 12+(brev(2, 3-i)<<4), 0)
		}
	}
	if n >= 5 {
		for i := 0; i < 8; i++ {
			g.H(16+2*i, 17+2*i, i&1)
		}
	}
	if n == 6 {
		for i := 0; i < 4; i++ {
			for j := 0; j < 2; j++ {
				g.B(62-i*4-j, 33+i*4+j, 60-16*brev(2, i)+64*j, 1)
			}
		}
	}
	if n >= 3 {
		for i := 0; i < 2; i++ {
			g.B(4+i, 7-i, 56-32*i, 0)
		}
	}
	if n >= 4 {
		for i := 0; i < 4; i++ {
			g.H(8+2*i, 9+2*i, i&1)
		}
	}
	if n >= 5 {
		for i := 0; i < 2; i++ {
			for j := 0; j < 2; j++ {
				g.B(30-4*i-j, 17+4*i+j, 24+(j<<6)+((1-i)<<5), 1)
			}
		}
	}
	if n == 6 {
		for i := 0; i < 8; i++ {
			for j := 0; j < 2; j++ {
				g.H(32+i*4+j, 35+i*4-j, i&1)
			}
		}
	}
	for i := 0; i < 2; i++ {
		g.B(2*i, 2*i+1, 32+16*i, 1-i)
	}
	if n >= 3 {
		for i := 0; i < 2; i++ {
			g.H(4+2*i, 5+2*i, i)
		}
	}
	if n >= 4 {
		for i := 0; i < 2; i++ {
			g.B(14-i, 9+i, 48+64*i, 1)
		}
	}
	if n >= 5 {
		for i := 0; i < 4; i++ {
			for j := 0; j < 2; j++ {
				g.H(16+4*i+j, 19+4*i-j, i&1)
			}
		}
	}
	if n == 6 {
		for i := 0; i < 2; i++ {
			for j := 0; j < 4; j++ {
				g.B(61-i*8-j, 34+i*8+j, 56-i*32+(j>>1)*64, 1)
			}
		}
	}
	for i := 0; i < 2; i++ {
		g.H(i, 3-i, 0)
	}
	if n >= 3 {
		g.B(6, 5, 32, 1)
	}
	if n >= 4 {
		for i := 0; i < 2; i++ {
			for j := 0; j < 2; j++ {
				g.H(8+4*i+j, 11+4*i-j, i)
			}
		}
	}
	if n >= 5 {
		for i := 0; i < 4; i++ {
			g.B(29-i, 18+i, 48+(i>>1)*64, 1)
		}
	}
	if n == 6 {
		for i := 0; i < 4; i++ {
			for j := 0; j < 4; j++ {
				g.H(32+8*i+j, 39+8*i-j, i&1)
			}
		}
	}
	if n >= 3 {
		for i := 0; i < 4; i++ {
			g.H(i, 7-i, 0)
		}
	}
	if n >= 4 {
		for i := 0; i < 2; i++ {
			g.B(13-i, 10+i, 32, 1)
		}
	}
	if n >= 5 {
		for i := 0; i < 2; i++ {
			for j := 0; j < 4; j++ {
				g.H(16+i*8+j, 23+i*8-j, i)
			}
		}
	}
	if n == 6 {
		for i := 0; i < 8; i++ {
			a := 112
			if i < 4 {
				a = 48
			}
			g.B(59-i, 36+i, a, 1)
		}
	}
	if n >= 4 {
		for i := 0; i < 8; i++ {
			g.H(i, 15-i, 0)
		}
	}
	if n >= 5 {
		for i := 0; i < 4; i++ {
			g.B(27-i, 20+i, 32, 1)
		}
	}
	if n == 6 {
		for i := 0; i < 8; i++ {
			g.H(32+i, 47-i, 0)
			g.H(48+i, 63-i, 1)
		}
	}
	if n >= 5 {
		for i := 0; i < 16; i++ {
			g.H(i, 31-i, 0)
		}
	}
	if n == 6 {
		for i := 0; i < 8; i++ {
			g.B(55-i, 40+i, 32, 1)
		}
	}
	if n == 6 {
		for i := 0; i < 32; i++ {
			g.H(i, 63-i, 0)
		}
	}
	g.store()
}

// adstOutPerm applies the inverse ADST output array permutation of spec
// section 7.13.2.5 to the symbolic state.
func (g *gen) adstOutPerm(n int) {
	n0 := 1 << n
	cn := append([]string(nil), g.name...)
	cg := append([]bool(nil), g.neg...)
	for i := 0; i < n0; i++ {
		a := (i >> 3) & 1
		b := ((i >> 2) & 1) ^ ((i >> 3) & 1)
		c := ((i >> 1) & 1) ^ ((i >> 2) & 1)
		d := (i & 1) ^ ((i >> 1) & 1)
		idx := ((d << 3) | (c << 2) | (b << 1) | a) >> (4 - n)
		g.name[i] = cn[idx]
		g.neg[i] = cg[idx] != (i&1 == 1)
	}
}

// adstInPerm is the input permutation of spec section 7.13.2.4.
func adstInPerm(n int) func(int) int {
	n0 := 1 << n
	return func(i int) int {
		if i&1 != 0 {
			return i - 1
		}
		return n0 - i - 1
	}
}

// adst8 follows spec section 7.13.2.7.
func (g *gen) adst8(k int) {
	g.load(8, k, adstInPerm(3))
	for i := 0; i < 4; i++ {
		g.B(2*i, 2*i+1, 60-16*i, 1)
	}
	for i := 0; i < 4; i++ {
		g.H(i, 4+i, 0)
	}
	for i := 0; i < 2; i++ {
		g.B(4+3*i, 5+i, 48-32*i, 1)
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			g.H(4*j+i, 2+4*j+i, 0)
		}
	}
	for i := 0; i < 2; i++ {
		g.B(2+4*i, 3+4*i, 32, 1)
	}
	g.adstOutPerm(3)
	g.store()
}

// adst16 follows spec section 7.13.2.8.
func (g *gen) adst16(k int) {
	g.load(16, k, adstInPerm(4))
	for i := 0; i < 8; i++ {
		g.B(2*i, 2*i+1, 62-8*i, 1)
	}
	for i := 0; i < 8; i++ {
		g.H(i, 8+i, 0)
	}
	for i := 0; i < 2; i++ {
		g.B(8+2*i, 9+2*i, 56-32*i, 1)
		g.B(13+2*i, 12+2*i, 8+32*i, 1)
	}
	for i := 0; i < 4; i++ {
		for j := 0; j < 2; j++ {
			g.H(8*j+i, 4+8*j+i, 0)
		}
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			g.B(4+8*j+3*i, 5+8*j+i, 48-32*i, 1)
		}
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 4; j++ {
			g.H(4*j+i, 2+4*j+i, 0)
		}
	}
	for i := 0; i < 4; i++ {
		g.B(2+4*i, 3+4*i, 32, 1)
	}
	g.adstOutPerm(4)
	g.store()
}

func main() {
	var out bytes.Buffer
	out.WriteString(`// Code generated by gen.go from the AV1 specification, section 7.13.2; DO NOT EDIT.

package itx

`)
	fn := func(name, doc string, body func(g *gen)) {
		var b bytes.Buffer
		g := &gen{out: &b}
		body(g)
		fmt.Fprintf(&out, "// %s %s\n", name, doc)
		fmt.Fprintf(&out, "func %s(t *[64]int32, lo, hi int64) {\n", name)
		if !strings.Contains(b.String(), "lo") {
			out.WriteString("\t_, _ = lo, hi\n")
		}
		out.Write(b.Bytes())
		out.WriteString("}\n\n")
	}
	// DCT variants: the full transform plus versions where only the first
	// k inputs can be non-zero.
	dctK := map[int][]int{
		2: {4},
		3: {1, 2, 4, 8},
		4: {1, 4, 8, 16},
		5: {1, 4, 8, 16, 32},
		6: {1, 4, 8, 16, 32},
	}
	for n := 2; n <= 6; n++ {
		for _, k := range dctK[n] {
			name := fmt.Sprintf("idct%d", 1<<n)
			doc := fmt.Sprintf("is the inverse DCT of size %d (spec 7.13.2.3).", 1<<n)
			if k < 1<<n {
				name = fmt.Sprintf("idct%dk%d", 1<<n, k)
				doc = fmt.Sprintf("is the inverse DCT of size %d for inputs where only t[0:%d] can be non-zero.", 1<<n, k)
			}
			if n == 6 && k == 64 {
				continue
			}
			fn(name, doc, func(g *gen) { g.dct(n, k) })
		}
	}
	fn("iadst8", "is the inverse ADST of size 8 (spec 7.13.2.7).", func(g *gen) { g.adst8(8) })
	fn("iadst16", "is the inverse ADST of size 16 (spec 7.13.2.8).", func(g *gen) { g.adst16(16) })

	src, err := format.Source(out.Bytes())
	if err != nil {
		os.Stderr.Write(out.Bytes())
		log.Fatal(err)
	}
	if err := os.WriteFile("transforms_gen.go", src, 0o644); err != nil {
		log.Fatal(err)
	}
}
