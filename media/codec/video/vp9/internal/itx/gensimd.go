//go:build ignore

// gensimd.go writes simd_tx_amd64.go: AVX2 (simd/archsimd, GOEXPERIMENT=simd)
// versions of the 8-, 16- and 32-point row and column transforms of
// transforms_gen.go, eight rows or columns per call (one Int32x8 lane
// each), translated statement by statement from the scalar functions.
//
// Exactness. The scalar code computes in int64; the vector code in int32
// lanes with wrapping arithmetic. Additions, subtractions and
// multiplications are ring operations, so every lane holds the scalar value
// mod 2^32; the only non-ring operation is the arithmetic right shift,
// which is exact when the true value of its operand fits in int32. The
// generator bounds every shift operand by the triangle inequality on the
// expression tree (|a+b| <= |a|+|b|, |c*a| = |c||a|, |a>>k| <= |a|/2^k + 1)
// for inputs of magnitude <= M, and emits colVLim / rowVLim: the largest
// power of two M for which every shift operand stays below 2^31. With that,
// the final int32 outputs equal the scalar ones (which also truncate to
// int32). Callers check the inputs against these bounds before using the
// plain ("V") code. The "W" variants compute every Round2(., 14) exactly
// from operands split into high and low parts (see wideRound14); they are
// exact whenever all intermediates fit in int32, which gen.go proves for
// inputs of magnitude < 2^25.
//
// Row functions process 8 rows at once on transposed buffers (element k of
// the 8 rows at in[8k:8k+8]); column functions 8 adjacent columns in place.
//
// Run with: go run gensimd.go (from this directory), after gen.go.
package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"log"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// bound is a*M + b.
type bound struct{ a, b float64 }

func (x bound) add(y bound) bound   { return bound{x.a + y.a, x.b + y.b} }
func (x bound) mul(c float64) bound { return bound{x.a * c, x.b * c} }
func (x bound) shr(k uint) bound    { d := float64(uint(1) << k); return bound{x.a / d, x.b/d + 1} }
func (x bound) maxM(lim float64) float64 { // largest M with a*M+b <= lim
	if x.a == 0 {
		if x.b <= lim {
			return math.Inf(1)
		}
		return 0
	}
	return (lim - x.b) / x.a
}

type fn struct {
	out    bytes.Buffer
	pre    bytes.Buffer // statements needed by the current one (wide mode)
	consts map[int64]bool
	vars   map[string]bound
	maxM   float64
	wide   bool
	split  map[string]bool
}

type lterm struct {
	v string
	c int64
}

// flatten returns e as a linear combination of variables plus a constant.
func flatten(e ast.Expr, scale int64, terms *[]lterm, k *int64) {
	switch x := e.(type) {
	case *ast.Ident:
		for i := range *terms {
			if (*terms)[i].v == x.Name {
				(*terms)[i].c += scale
				return
			}
		}
		*terms = append(*terms, lterm{x.Name, scale})
	case *ast.BasicLit:
		v, _ := lit(x)
		*k += scale * v
	case *ast.ParenExpr:
		flatten(x.X, scale, terms, k)
	case *ast.UnaryExpr:
		if x.Op != token.SUB {
			log.Fatalf("unexpected unary %v", x.Op)
		}
		flatten(x.X, -scale, terms, k)
	case *ast.BinaryExpr:
		switch x.Op {
		case token.ADD:
			flatten(x.X, scale, terms, k)
			flatten(x.Y, scale, terms, k)
		case token.SUB:
			flatten(x.X, scale, terms, k)
			flatten(x.Y, -scale, terms, k)
		case token.MUL:
			c, ok := lit(x.Y)
			if !ok {
				log.Fatalf("non-constant multiply")
			}
			flatten(x.X, scale*c, terms, k)
		default:
			log.Fatalf("cannot flatten %v", x.Op)
		}
	default:
		log.Fatalf("cannot flatten %T", e)
	}
}

// wideRound14 emits Round2(sum c_i*v_i + k, 14) exactly in 32-bit lanes for
// any v_i that fit in int32: with v = h*2^14 + l (h = v>>14, l = v&16383),
// (sum c*v + k) >> 14 == sum c*h + ((sum c*l + k) >> 14), where the low sum
// is bounded (checked here) and the high sum only needs ring arithmetic.
func (f *fn) wideRound14(e ast.Expr) string {
	var terms []lterm
	var k int64
	flatten(e, 1, &terms, &k)
	lo := float64(k)
	if lo < 0 {
		lo = -lo
	}
	var hs, ls []string
	for _, t := range terms {
		if t.c == 0 {
			continue
		}
		if !f.split[t.v] {
			f.split[t.v] = true
			f.constName(16383)
			fmt.Fprintf(&f.pre, "\t%sh := %s.ShiftAllRight(14)\n\t%sl := %s.And(k16383)\n", t.v, t.v, t.v, t.v)
		}
		lo += 16383 * math.Abs(float64(t.c))
		if t.c == 1 {
			hs = append(hs, t.v+"h")
			ls = append(ls, t.v+"l")
			continue
		}
		c := f.constName(t.c)
		hs = append(hs, t.v+"h.Mul("+c+")")
		ls = append(ls, t.v+"l.Mul("+c+")")
	}
	if lo >= math.MaxInt32 {
		log.Fatalf("wide low sum may overflow: %v", lo)
	}
	sum := func(xs []string) string {
		r := xs[0]
		for _, x := range xs[1:] {
			r += ".Add(" + x + ")"
		}
		return r
	}
	low := sum(ls)
	if k != 0 {
		low += ".Add(" + f.constName(k) + ")"
	}
	return sum(hs) + ".Add(" + low + ".ShiftAllRight(14))"
}

func (f *fn) constName(c int64) string {
	f.consts[c] = true
	if c < 0 {
		return fmt.Sprintf("kn%d", -c)
	}
	return fmt.Sprintf("k%d", c)
}

func lit(e ast.Expr) (int64, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		v, err := strconv.ParseInt(x.Value, 0, 64)
		return v, err == nil
	case *ast.ParenExpr:
		return lit(x.X)
	case *ast.UnaryExpr:
		if x.Op == token.SUB {
			v, ok := lit(x.X)
			return -v, ok
		}
	}
	return 0, false
}

// tr translates a scalar int64 expression into an Int32x8 expression.
func (f *fn) tr(e ast.Expr) (string, bound) {
	switch x := e.(type) {
	case *ast.Ident:
		b, ok := f.vars[x.Name]
		if !ok {
			log.Fatalf("unknown variable %s", x.Name)
		}
		return x.Name, b
	case *ast.ParenExpr:
		return f.tr(x.X)
	case *ast.CallExpr:
		id, ok := x.Fun.(*ast.Ident)
		if !ok || (id.Name != "int64" && id.Name != "int32") || len(x.Args) != 1 {
			log.Fatalf("unexpected call %#v", x)
		}
		return f.tr(x.Args[0])
	case *ast.UnaryExpr:
		if x.Op != token.SUB {
			log.Fatalf("unexpected unary %v", x.Op)
		}
		s, b := f.tr(x.X)
		return "zero.Sub(" + s + ")", b
	case *ast.BinaryExpr:
		switch x.Op {
		case token.ADD, token.SUB:
			op := "Add"
			if x.Op == token.SUB {
				op = "Sub"
			}
			l, lb := f.tr(x.X)
			if c, ok := lit(x.Y); ok {
				return l + "." + op + "(" + f.constName(c) + ")", lb.add(bound{0, math.Abs(float64(c))})
			}
			// -a + b: write as b - a
			if u, ok := x.X.(*ast.UnaryExpr); ok && u.Op == token.SUB && x.Op == token.ADD {
				a, ab := f.tr(u.X)
				r, rb := f.tr(x.Y)
				return r + ".Sub(" + a + ")", ab.add(rb)
			}
			r, rb := f.tr(x.Y)
			return l + "." + op + "(" + r + ")", lb.add(rb)
		case token.MUL:
			c, ok := lit(x.Y)
			if !ok {
				log.Fatalf("non-constant multiply")
			}
			// (-a)*c: a*(-c)
			if u, ok := x.X.(*ast.UnaryExpr); ok && u.Op == token.SUB {
				a, ab := f.tr(u.X)
				return a + ".Mul(" + f.constName(-c) + ")", ab.mul(math.Abs(float64(c)))
			}
			l, lb := f.tr(x.X)
			return l + ".Mul(" + f.constName(c) + ")", lb.mul(math.Abs(float64(c)))
		case token.SHR:
			k, ok := lit(x.Y)
			if !ok {
				log.Fatalf("non-constant shift")
			}
			if f.wide && k == 14 {
				return f.wideRound14(x.X), bound{}
			}
			l, lb := f.tr(x.X)
			if m := lb.maxM(math.MaxInt32); m < f.maxM {
				f.maxM = m
			}
			return l + ".ShiftAllRight(" + strconv.Itoa(int(k)) + ")", lb.shr(uint(k))
		}
	}
	log.Fatalf("unexpected expression %T", e)
	return "", bound{}
}

func idx(e ast.Expr) (string, int64) {
	ix, ok := e.(*ast.IndexExpr)
	if !ok {
		log.Fatalf("expected index expression")
	}
	name := ix.X.(*ast.Ident).Name
	v, ok := lit(ix.Index)
	if !ok {
		log.Fatalf("non-constant index")
	}
	return name, v
}

func main() {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "transforms_gen.go", nil, 0)
	if err != nil {
		log.Fatal(err)
	}
	re := regexp.MustCompile(`^(dct|adst)(\d+)_(\d+)([rc])$`)
	type entry struct {
		name  string
		t, ki int
		lim   int64
	}
	entries := map[string][]entry{}
	var body bytes.Buffer
	for _, d := range file.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		m := re.FindStringSubmatch(fd.Name.Name)
		if m == nil {
			continue
		}
		size, _ := strconv.Atoi(m[2])
		cnt, _ := strconv.Atoi(m[3])
		if size < 8 {
			continue // 4-point transforms are narrower than a vector
		}
		t := map[int]int{4: 0, 8: 1, 16: 2, 32: 3}[size]
		if m[1] == "adst" {
			t += 4
		}
		ki := 0
		for 1<<ki < cnt {
			ki++
		}
		kind := map[string]string{"r": "row", "c": "col"}[m[4]]
		for _, wide := range []bool{false, true} {
			lim := genFunc(&body, fd, wide, kind == "row")
			if !wide {
				entries[kind] = append(entries[kind], entry{fd.Name.Name, t, ki, lim})
			}
		}
	}
	var out bytes.Buffer
	out.WriteString("// Code generated by gensimd.go; DO NOT EDIT.\n\n//go:build goexperiment.simd && amd64\n\npackage itx\n\nimport \"simd/archsimd\"\n\n")
	out.Write(body.Bytes())
	for _, kind := range []string{"row", "col"} {
		for _, sfx := range []string{"V", "W"} {
			fmt.Fprintf(&out, "// %s%s runs the %s-variant vector %s transform t (see txCode in gen.go)\n// with 1<<ki possibly non-zero inputs.\nfunc %s%s(t, ki int, in, out []int32) {\n\tswitch t*8 + ki {\n", kind, sfx, sfx, kind, kind, sfx)
			for _, e := range entries[kind] {
				fmt.Fprintf(&out, "\tcase %d:\n\t\t%s%s(in, out)\n", e.t*8+e.ki, e.name, sfx)
			}
			out.WriteString("\t}\n}\n\n")
		}
		fmt.Fprintf(&out, "// %sVLim[t*8+ki] is the input magnitude bound of %sV (0: not available):\n// with every input in [-lim, lim] all shift operands fit in int32.\nvar %sVLim = [64]int32{\n", kind, kind, kind)
		for _, e := range entries[kind] {
			fmt.Fprintf(&out, "\t%d: %d, // %sV\n", e.t*8+e.ki, e.lim, e.name)
		}
		out.WriteString("}\n\n")
	}
	src, err := format.Source(out.Bytes())
	if err != nil {
		os.WriteFile("simd_tx_amd64.go", out.Bytes(), 0o644)
		log.Fatal(err)
	}
	if err := os.WriteFile("simd_tx_amd64.go", src, 0o644); err != nil {
		log.Fatal(err)
	}
}

// genFunc writes the V (plain 32-bit) or W (wide: exact Round2(., 14) via
// split operands) vector version of the scalar function fd and returns the
// V input bound (0 for W). Column functions (in/out indexed with the
// block's stride) process 8 adjacent columns; row functions process 8 rows
// whose inputs and outputs are transposed: element k of the 8 rows is
// in[8k:8k+8] / out[8k:8k+8].
func genFunc(body *bytes.Buffer, fd *ast.FuncDecl, wide, row bool) int64 {
	f := &fn{consts: map[int64]bool{}, vars: map[string]bound{}, maxM: math.Inf(1), wide: wide, split: map[string]bool{}}
	scale := int64(1)
	if row {
		scale = 8
	}
	for _, st := range fd.Body.List {
		if _, ok := st.(*ast.IfStmt); ok && row {
			continue // nz == 0 early return: zero inputs give zero outputs
		}
		if _, ok := st.(*ast.ReturnStmt); ok && row {
			continue
		}
		as, ok := st.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
			log.Fatalf("%s: unexpected statement", fd.Name.Name)
		}
		lhs := as.Lhs[0]
		if id, ok := lhs.(*ast.Ident); ok && (id.Name == "nz" || id.Name == "mg") && row {
			continue // the caller computes these
		}
		if id, ok := lhs.(*ast.Ident); ok && id.Name == "_" {
			name, v := idx(as.Rhs[0])
			fmt.Fprintf(&f.out, "\t_ = %s[%d]\n", name, v*scale+7)
			continue
		}
		if id, ok := lhs.(*ast.Ident); ok {
			// vN := in[K] (rows), iN := int64(in[K]) (columns),
			// iN := int64(vN) (rows) or xN := expr
			if _, isIdx := as.Rhs[0].(*ast.IndexExpr); isIdx {
				_, v := idx(as.Rhs[0])
				fmt.Fprintf(&f.out, "\t%s := archsimd.LoadInt32x8Array((*[8]int32)(in[%d:]))\n", id.Name, v*scale)
				f.vars[id.Name] = bound{1, 0}
				continue
			}
			if call, ok := as.Rhs[0].(*ast.CallExpr); ok {
				if _, isIdx := call.Args[0].(*ast.IndexExpr); isIdx {
					_, v := idx(call.Args[0])
					fmt.Fprintf(&f.out, "\t%s := archsimd.LoadInt32x8Array((*[8]int32)(in[%d:]))\n", id.Name, v*scale)
					f.vars[id.Name] = bound{1, 0}
					continue
				}
				if a, isID := call.Args[0].(*ast.Ident); isID {
					fmt.Fprintf(&f.out, "\t%s := %s\n", id.Name, a.Name)
					f.vars[id.Name] = f.vars[a.Name]
					continue
				}
			}
			s, b := f.tr(as.Rhs[0])
			f.vars[id.Name] = b
			f.out.Write(f.pre.Bytes())
			f.pre.Reset()
			fmt.Fprintf(&f.out, "\t%s := %s\n", id.Name, s)
			continue
		}
		name, v := idx(lhs)
		if name != "out" {
			log.Fatalf("store to %s", name)
		}
		s, _ := f.tr(as.Rhs[0])
		f.out.Write(f.pre.Bytes())
		f.pre.Reset()
		fmt.Fprintf(&f.out, "\t%s.StoreArray((*[8]int32)(out[%d:]))\n", s, v*scale)
	}
	lim := int64(1)
	for float64(lim*2) <= f.maxM && lim < 1<<30 {
		lim *= 2
	}
	if float64(lim) > f.maxM {
		lim = 0
	}
	name := fd.Name.Name
	what := "8 adjacent columns"
	if row {
		what = "8 rows (transposed in/out)"
	}
	if wide {
		lim = 0
		fmt.Fprintf(body, "// %sW is %s for %s, exact for inputs of\n// magnitude < 2^25 (all intermediates then fit in int32, see gen.go).\n", name, name, what)
		fmt.Fprintf(body, "func %sW(in, out []int32) {\n", name)
	} else {
		fmt.Fprintf(body, "// %sV is %s for %s; inputs of magnitude <= %d.\n", name, name, what, lim)
		fmt.Fprintf(body, "func %sV(in, out []int32) {\n", name)
	}
	var cs []int64
	for c := range f.consts {
		cs = append(cs, c)
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i] < cs[j] })
	if strings.Contains(f.out.String(), "zero.") {
		body.WriteString("\tvar zero archsimd.Int32x8\n")
	}
	for _, c := range cs {
		fmt.Fprintf(body, "\t%s := archsimd.BroadcastInt32x8(%d)\n", f.constName(c), c)
	}
	body.Write(f.out.Bytes())
	body.WriteString("}\n\n")
	return lim
}
