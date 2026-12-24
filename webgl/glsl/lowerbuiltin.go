package glsl

import (
	"math"

	"browser/webgl/sir"
)

var unaryFloatOps = map[string]sir.Op{
	"sin": sir.FSin, "cos": sir.FCos, "tan": sir.FTan, "asin": sir.FAsin, "acos": sir.FAcos,
	"exp": sir.FExp, "log": sir.FLog, "exp2": sir.FExp2, "log2": sir.FLog2, "sqrt": sir.FSqrt,
	"inversesqrt": sir.FInvSqrt, "floor": sir.FFloor, "ceil": sir.FCeil, "fract": sir.FFract,
	"sinh": sir.FSinh, "cosh": sir.FCosh, "tanh": sir.FTanh, "asinh": sir.FAsinh, "acosh": sir.FAcosh,
	"atanh": sir.FAtanh, "trunc": sir.FTrunc, "round": sir.FRound, "roundEven": sir.FRoundEven,
	"dFdx": sir.FDdx, "dFdy": sir.FDdy, "fwidth": sir.FFwidth,
	"isnan": sir.FIsNan, "isinf": sir.FIsInf, "floatBitsToInt": sir.FBits, "floatBitsToUint": sir.FBits,
}

func (l *lowerer) builtin(e *expr) val {
	b := e.bi
	if b.tex {
		return l.texture(e)
	}
	args := make([]val, len(e.args))
	for i, a := range e.args {
		if b.out[i] {
			continue
		}
		args[i] = l.expr(a)
	}
	n := e.t.components()
	if len(e.args) > 0 && e.args[0].t.components() > n {
		n = e.args[0].t.components()
	}
	bl := l.b
	map1 := func(f func(x slot) slot, v val) val {
		out := l.mkval(len(v))
		for i := range v {
			out[i] = f(v[i])
		}
		return out
	}
	mapN := func(f func(xs ...slot) slot, vs ...val) val {
		m := 0
		for _, v := range vs {
			if len(v) > m {
				m = len(v)
			}
		}
		out := l.mkval(m)
		for i := 0; i < m; i++ {
			xs := make([]slot, len(vs))
			for j, v := range vs {
				xs[j] = broadcast(v, m)[i]
			}
			out[i] = f(xs...)
		}
		return out
	}
	base := tFloat
	if len(e.args) > 0 {
		base = e.args[0].t.base
	}
	opFor := func(fop, iop, uop sir.Op) sir.Op {
		switch base {
		case tInt:
			return iop
		case tUint:
			return uop
		}
		return fop
	}
	if op, ok := unaryFloatOps[b.name]; ok {
		if b.deriv {
			l.prog.UsesDerivatives = true
		}
		return map1(func(x slot) slot { return bl.op(op, x) }, args[0])
	}
	switch b.name {
	case "radians":
		return map1(func(x slot) slot { return bl.fmul(x, kF(float32(math.Pi/180))) }, args[0])
	case "degrees":
		return map1(func(x slot) slot { return bl.fmul(x, kF(float32(180/math.Pi))) }, args[0])
	case "atan":
		if len(args) == 2 {
			return mapN(func(xs ...slot) slot { return bl.op(sir.FAtan2, xs[0], xs[1]) }, args[0], args[1])
		}
		return map1(func(x slot) slot { return bl.op(sir.FAtan, x) }, args[0])
	case "abs":
		op := opFor(sir.FAbs, sir.IAbs, sir.IAbs)
		return map1(func(x slot) slot { return bl.op(op, x) }, args[0])
	case "sign":
		op := opFor(sir.FSign, sir.ISign, sir.ISign)
		return map1(func(x slot) slot { return bl.op(op, x) }, args[0])
	case "pow":
		return mapN(func(xs ...slot) slot { return bl.op(sir.FPow, xs[0], xs[1]) }, args[0], args[1])
	case "mod":
		return mapN(func(xs ...slot) slot { return bl.op(sir.FMod, xs[0], xs[1]) }, args[0], args[1])
	case "min":
		op := opFor(sir.FMin, sir.IMin, sir.UMin)
		return mapN(func(xs ...slot) slot { return bl.op(op, xs[0], xs[1]) }, args[0], args[1])
	case "max":
		op := opFor(sir.FMax, sir.IMax, sir.UMax)
		return mapN(func(xs ...slot) slot { return bl.op(op, xs[0], xs[1]) }, args[0], args[1])
	case "clamp":
		op := opFor(sir.FClamp, sir.IClamp, sir.UClamp)
		return mapN(func(xs ...slot) slot { return bl.op(op, xs[0], xs[1], xs[2]) }, args[0], args[1], args[2])
	case "mix":
		if e.args[2].t.base == tBool {
			return mapN(func(xs ...slot) slot { return bl.op(sir.FSel, xs[2], xs[1], xs[0]) }, args[0], args[1], args[2])
		}
		return mapN(func(xs ...slot) slot { return bl.op(sir.FMix, xs[0], xs[1], xs[2]) }, args[0], args[1], args[2])
	case "step":
		return mapN(func(xs ...slot) slot { return bl.op(sir.FStep, xs[0], xs[1]) }, args[0], args[1])
	case "smoothstep":
		return mapN(func(xs ...slot) slot { return bl.op(sir.FSmoothstep, xs[0], xs[1], xs[2]) }, args[0], args[1], args[2])
	case "length":
		return val{bl.op(sir.FSqrt, l.dotSlots(args[0], args[0]))}
	case "distance":
		d := mapN(func(xs ...slot) slot { return bl.fsub(xs[0], xs[1]) }, args[0], args[1])
		return val{bl.op(sir.FSqrt, l.dotSlots(d, d))}
	case "dot":
		return val{l.dotSlots(args[0], args[1])}
	case "cross":
		x, y := args[0], args[1]
		c := func(i, j int) slot { return bl.fsub(bl.fmul(x[i], y[j]), bl.fmul(y[i], x[j])) }
		return val{c(1, 2), c(2, 0), c(0, 1)}
	case "normalize":
		inv := bl.op(sir.FInvSqrt, l.dotSlots(args[0], args[0]))
		return map1(func(x slot) slot { return bl.fmul(x, inv) }, args[0])
	case "faceforward":
		d := l.dotSlots(args[2], args[1])
		neg := bl.op(sir.FLt, d, kF(0))
		return map1(func(x slot) slot { return bl.op(sir.FSel, neg, x, bl.op(sir.FNeg, x)) }, args[0])
	case "reflect":
		i, nn := args[0], args[1]
		d := l.dotSlots(nn, i)
		d2 := bl.fmul(kF(2), d)
		out := l.mkval(len(i))
		for k := range i {
			out[k] = bl.fsub(i[k], bl.fmul(d2, nn[k]))
		}
		return out
	case "refract":
		i, nn, eta := args[0], args[1], args[2][0]
		d := l.dotSlots(nn, i)
		k := bl.fsub(kF(1), bl.fmul(bl.fmul(eta, eta), bl.fsub(kF(1), bl.fmul(d, d))))
		neg := bl.op(sir.FLt, k, kF(0))
		s := bl.fadd(bl.fmul(eta, d), bl.op(sir.FSqrt, k))
		out := l.mkval(len(i))
		for j := range i {
			v := bl.fsub(bl.fmul(eta, i[j]), bl.fmul(s, nn[j]))
			out[j] = bl.op(sir.FSel, neg, kF(0), v)
		}
		return out
	case "matrixCompMult":
		return mapN(func(xs ...slot) slot { return bl.fmul(xs[0], xs[1]) }, args[0], args[1])
	case "outerProduct":
		c, r := args[0], args[1]
		rows := len(c)
		out := l.mkval(rows * len(r))
		for j := range r {
			for i := range c {
				out[j*rows+i] = bl.fmul(c[i], r[j])
			}
		}
		return out
	case "transpose":
		t := e.args[0].t
		C, R := int(t.cols), int(t.rows)
		out := l.mkval(C * R)
		for c := 0; c < C; c++ {
			for r := 0; r < R; r++ {
				out[r*C+c] = args[0][c*R+r]
			}
		}
		return out
	case "determinant":
		return val{l.det(args[0], int(e.args[0].t.cols))}
	case "inverse":
		return l.inverse(args[0], int(e.args[0].t.cols))
	case "lessThan", "lessThanEqual", "greaterThan", "greaterThanEqual", "equal", "notEqual":
		op := map[string]string{"lessThan": "<", "lessThanEqual": "<=", "greaterThan": ">", "greaterThanEqual": ">=", "equal": "==", "notEqual": "!="}[b.name]
		return mapN(func(xs ...slot) slot { return l.compare(op, base, xs[0], xs[1]) }, args[0], args[1])
	case "any":
		acc := args[0][0]
		for _, x := range args[0][1:] {
			acc = bl.op(sir.IOr, acc, x)
		}
		return val{acc}
	case "all":
		acc := args[0][0]
		for _, x := range args[0][1:] {
			acc = bl.op(sir.IAnd, acc, x)
		}
		return val{acc}
	case "not":
		return map1(func(x slot) slot { return bl.op(sir.BNot, x) }, args[0])
	case "intBitsToFloat", "uintBitsToFloat":
		return map1(func(x slot) slot { return bl.op(sir.BitsF, x) }, args[0])
	case "modf":
		whole := map1(func(x slot) slot { return bl.op(sir.FTrunc, x) }, args[0])
		frac := mapN(func(xs ...slot) slot { return bl.fsub(xs[0], xs[1]) }, args[0], whole)
		frac = l.stable(frac)
		l.write(l.access(e.args[1]), whole)
		return frac
	case "packSnorm2x16":
		return val{bl.op(sir.PackSnorm2x16, args[0][0], args[0][1])}
	case "packUnorm2x16":
		return val{bl.op(sir.PackUnorm2x16, args[0][0], args[0][1])}
	case "packHalf2x16":
		return val{bl.op(sir.PackHalf2x16, args[0][0], args[0][1])}
	case "unpackSnorm2x16":
		return val{bl.opImm(sir.UnpackSnorm2x16, 0, args[0][0]), bl.opImm(sir.UnpackSnorm2x16, 1, args[0][0])}
	case "unpackUnorm2x16":
		return val{bl.opImm(sir.UnpackUnorm2x16, 0, args[0][0]), bl.opImm(sir.UnpackUnorm2x16, 1, args[0][0])}
	case "unpackHalf2x16":
		return val{bl.opImm(sir.UnpackHalf2x16, 0, args[0][0]), bl.opImm(sir.UnpackHalf2x16, 1, args[0][0])}
	}
	panic(linkErr{"internal error: unknown built-in " + b.name})
}

// matrix helpers (column-major slots m[c*n+r])

func (l *lowerer) det(m val, n int) slot {
	at := func(c, r int) slot { return m[c*n+r] }
	bl := l.b
	switch n {
	case 2:
		return bl.fsub(bl.fmul(at(0, 0), at(1, 1)), bl.fmul(at(1, 0), at(0, 1)))
	case 3:
		return l.det3(func(c, r int) slot { return at(c, r) })
	}
	// 4x4: Laplace expansion along column 0
	var acc slot
	for r := 0; r < 4; r++ {
		minor := func(c, rr int) slot {
			sr := rr
			if rr >= r {
				sr = rr + 1
			}
			return at(c+1, sr)
		}
		d := bl.fmul(at(0, r), l.det3(minor))
		switch {
		case r == 0:
			acc = d
		case r%2 == 1:
			acc = bl.fsub(acc, d)
		default:
			acc = bl.fadd(acc, d)
		}
	}
	return acc
}

func (l *lowerer) det3(at func(c, r int) slot) slot {
	bl := l.b
	a := bl.fmul(at(0, 0), bl.fsub(bl.fmul(at(1, 1), at(2, 2)), bl.fmul(at(2, 1), at(1, 2))))
	b := bl.fmul(at(1, 0), bl.fsub(bl.fmul(at(0, 1), at(2, 2)), bl.fmul(at(2, 1), at(0, 2))))
	c := bl.fmul(at(2, 0), bl.fsub(bl.fmul(at(0, 1), at(1, 2)), bl.fmul(at(1, 1), at(0, 2))))
	return bl.fadd(bl.fsub(a, b), c)
}

func (l *lowerer) inverse(m val, n int) val {
	bl := l.b
	d := l.det(m, n)
	inv := bl.op(sir.FDiv, kF(1), d)
	out := l.mkval(n * n)
	for c := 0; c < n; c++ {
		for r := 0; r < n; r++ {
			// cofactor of element (row c, col r) of m -> adjugate[c][r] = cof(r, c)
			cof := l.cofactor(m, n, r, c)
			out[c*n+r] = bl.fmul(cof, inv)
		}
	}
	return out
}

// cofactor returns the cofactor of element at column col, row row.
func (l *lowerer) cofactor(m val, n, col, row int) slot {
	sub := make(val, 0, (n-1)*(n-1))
	for c := 0; c < n; c++ {
		if c == col {
			continue
		}
		for r := 0; r < n; r++ {
			if r == row {
				continue
			}
			sub = append(sub, m[c*n+r])
		}
	}
	var d slot
	if n == 2 {
		d = sub[0]
	} else {
		d = l.det(sub, n-1)
	}
	if (col+row)%2 == 1 {
		d = l.b.op(sir.FNeg, d)
	}
	return d
}

// ---- textures ----

func (l *lowerer) texture(e *expr) val {
	b := e.bi
	sr := l.access(e.args[0])
	l.forceStatic(sr)
	vs := sr.vs
	if vs.kind != skUniform || vs.sbase < 0 {
		panic(linkErr{"internal error: sampler is not a uniform"})
	}
	leaves, sel := l.selected(sr)
	lf := leaves[sel[0]]
	op := sir.TexOp{Kind: b.tk, Sampler: vs.sbase, SampIdx: sir.NoReg, Ref: sir.NoReg, Lod: sir.NoReg, Proj: b.proj}
	static := sr.s + lf.s
	if len(sr.dyn) > 0 {
		idx := l.b.iadd(kI(int32(static)), l.dynSum(sr, 3))
		op.SampIdx = l.b.rr(idx)
		op.SampCnt = vs.scnt
	} else {
		op.Sampler = vs.sbase + static
	}
	samp := e.args[0].t.base
	dim, res, shadow := samplerInfo(samp)
	nd := 2
	if dim != 2 {
		nd = 3
	}
	args := make([]val, len(e.args))
	for i := 1; i < len(e.args); i++ {
		args[i] = l.expr(e.args[i])
	}
	coord := args[1]
	ai := 2
	switch b.tk {
	case sir.TexSize:
		op.Lod = l.b.rr(args[1][0])
		op.Kind = sir.TexSize
	case sir.TexFetch:
		for k := 0; k < nd; k++ {
			op.Coord = append(op.Coord, l.b.rr(coord[k]))
		}
		op.Lod = l.b.rr(args[2][0])
		ai = 3
	default:
		if b.proj {
			for k := 0; k < nd; k++ {
				op.Coord = append(op.Coord, l.b.rr(coord[k]))
			}
			if shadow {
				op.Ref = l.b.rr(coord[2])
			}
			op.Coord = append(op.Coord, l.b.rr(coord[len(coord)-1]))
		} else {
			for k := 0; k < nd; k++ {
				op.Coord = append(op.Coord, l.b.rr(coord[k]))
			}
			if shadow {
				op.Ref = l.b.rr(coord[nd])
			}
		}
		switch b.tk {
		case sir.TexSampleLod:
			op.Lod = l.b.rr(args[2][0])
			ai = 3
		case sir.TexSampleGrad:
			for _, s := range args[2] {
				op.DPdx = append(op.DPdx, l.b.rr(s))
			}
			for _, s := range args[3] {
				op.DPdy = append(op.DPdy, l.b.rr(s))
			}
			ai = 4
		}
	}
	if b.offset {
		off := e.args[ai]
		op.HasOff = true
		for k, v := range off.cv {
			if k < 3 {
				op.Offset[k] = int8(int32(v))
			}
		}
		ai++
	}
	if b.bias {
		op.Lod = l.b.rr(args[len(args)-1][0])
		op.Kind = sir.TexSampleBias
	}
	op.DstF = sir.FileF
	if res != tFloat || b.tk == sir.TexSize {
		op.DstF = sir.FileI
	}
	ncomp := e.t.components()
	out := l.mkval(ncomp)
	for k := 0; k < 4; k++ {
		if k < ncomp {
			r := l.b.reg(op.DstF)
			op.Dst[k] = r
			out[k] = slot{f: op.DstF, r: r}
		} else {
			op.Dst[k] = sir.NoReg
		}
	}
	if len(l.prog.TexOps) >= 4096 {
		panic(linkErr{"too many texture operations"})
	}
	l.prog.TexOps = append(l.prog.TexOps, op)
	l.b.emit(sir.Inst{Op: sir.Tex, Dst: sir.NoReg, A: sir.NoReg, B: sir.NoReg, C: sir.NoReg, Imm: uint32(len(l.prog.TexOps) - 1)})
	return out
}
