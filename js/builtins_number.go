package js

import (
	"math"
	"math/big"
	"math/bits"
	"strconv"
	"strings"
)

func (rt *Runtime) thisNumber(v Value, method string) (float64, error) {
	if v.kind == KindNumber {
		return v.num, nil
	}
	if v.kind == KindObject && v.obj().class == classNumber {
		return v.obj().prim().num, nil
	}
	return 0, rt.typeError("Number.prototype.%s requires that 'this' be a Number", method)
}

func (rt *Runtime) initNumber() {
	np := rt.numberProto
	ctor := rt.newNativeCtor("Number", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		n := 0.0
		if len(args) > 0 {
			p, err := rt.toNumeric(args[0])
			if err != nil {
				return Undefined, err
			}
			if p.kind == KindBigInt {
				f, _ := new(big.Float).SetInt(p.big()).Float64()
				n = f
			} else {
				n = p.num
			}
		}
		if nt == nil {
			return Number(n), nil
		}
		o, err := rt.ordinaryCreateFromCtor(nt, rt.numberProto, classNumber)
		if err != nil {
			return Undefined, err
		}
		o.ext().primitive = Number(n)
		return o.Value(), nil
	}, np)
	rt.numberCtor = ctor
	rt.setGlobal("Number", ctor.Value())
	consts := map[string]float64{
		"EPSILON":           math.Nextafter(1, 2) - 1,
		"MAX_SAFE_INTEGER":  maxSafeInt,
		"MIN_SAFE_INTEGER":  -maxSafeInt,
		"MAX_VALUE":         math.MaxFloat64,
		"MIN_VALUE":         5e-324,
		"NaN":               math.NaN(),
		"NEGATIVE_INFINITY": math.Inf(-1),
		"POSITIVE_INFINITY": math.Inf(1),
	}
	for _, k := range []string{"EPSILON", "MAX_SAFE_INTEGER", "MIN_SAFE_INTEGER", "MAX_VALUE", "MIN_VALUE", "NaN", "NEGATIVE_INFINITY", "POSITIVE_INFINITY"} {
		ctor.setOwn(wkey(k), Number(consts[k]), 0)
	}
	isInt := func(v Value) bool {
		return v.kind == KindNumber && !math.IsInf(v.num, 0) && v.num == math.Trunc(v.num)
	}
	rt.defineMethod(ctor, "isFinite", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		v := arg(args, 0)
		return Bool(v.kind == KindNumber && !math.IsInf(v.num, 0) && v.num == v.num), nil
	})
	rt.defineMethod(ctor, "isInteger", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return Bool(isInt(arg(args, 0))), nil
	})
	rt.defineMethod(ctor, "isNaN", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		v := arg(args, 0)
		return Bool(v.kind == KindNumber && v.num != v.num), nil
	})
	rt.defineMethod(ctor, "isSafeInteger", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		v := arg(args, 0)
		return Bool(isInt(v) && math.Abs(v.num) <= maxSafeInt), nil
	})

	rt.defineMethod(np, "toString", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		x, err := rt.thisNumber(this, "toString")
		if err != nil {
			return Undefined, err
		}
		radix := 10.0
		if r := arg(args, 0); r.kind != KindUndefined {
			radix, err = rt.toIntegerOrInfinity(r)
			if err != nil {
				return Undefined, err
			}
		}
		if radix < 2 || radix > 36 {
			return Undefined, rt.rangeError("toString() radix must be between 2 and 36")
		}
		if radix == 10 {
			return strVal(numberToJSString(x)), nil
		}
		return strVal(newFlatString(numberToStringRadix(x, int(radix)))), nil
	})
	rt.defineMethod(np, "toLocaleString", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		x, err := rt.thisNumber(this, "toLocaleString")
		if err != nil {
			return Undefined, err
		}
		nf, err := rt.numberFormatFor(arg(args, 0), arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		return String(nf.formatFloat(x)), nil
	})
	rt.defineMethod(np, "valueOf", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		x, err := rt.thisNumber(this, "valueOf")
		return Number(x), err
	})
	rt.defineMethod(np, "toFixed", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		x, err := rt.thisNumber(this, "toFixed")
		if err != nil {
			return Undefined, err
		}
		f, err := rt.toIntegerOrInfinity(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		if f < 0 || f > 100 || math.IsInf(f, 0) {
			return Undefined, rt.rangeError("toFixed() digits argument must be between 0 and 100")
		}
		if x != x {
			return strVal(strNaN), nil
		}
		if math.IsInf(x, 0) {
			return strVal(numberToJSString(x)), nil
		}
		return strVal(newFlatString(formatFixed(x, int(f)))), nil
	})
	rt.defineMethod(np, "toExponential", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		x, err := rt.thisNumber(this, "toExponential")
		if err != nil {
			return Undefined, err
		}
		fv := arg(args, 0)
		f, err := rt.toIntegerOrInfinity(fv)
		if err != nil {
			return Undefined, err
		}
		if x != x || math.IsInf(x, 0) {
			return strVal(numberToJSString(x)), nil
		}
		if f < 0 || f > 100 || math.IsInf(f, 0) {
			return Undefined, rt.rangeError("toExponential() argument must be between 0 and 100")
		}
		return strVal(newFlatString(formatExponential(x, int(f), fv.kind == KindUndefined))), nil
	})
	rt.defineMethod(np, "toPrecision", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		x, err := rt.thisNumber(this, "toPrecision")
		if err != nil {
			return Undefined, err
		}
		pv := arg(args, 0)
		if pv.kind == KindUndefined {
			return strVal(numberToJSString(x)), nil
		}
		p, err := rt.toIntegerOrInfinity(pv)
		if err != nil {
			return Undefined, err
		}
		if x != x || math.IsInf(x, 0) {
			return strVal(numberToJSString(x)), nil
		}
		if p < 1 || p > 100 {
			return Undefined, rt.rangeError("toPrecision() argument must be between 1 and 100")
		}
		return strVal(newFlatString(formatPrecision(x, int(p)))), nil
	})
}

func formatExponential(x float64, f int, auto bool) string {
	neg := x < 0
	if neg {
		x = -x
	}
	var digits string
	var e int
	if x == 0 {
		if auto {
			f = 0
		}
		digits = strings.Repeat("0", f+1)
		e = 0
	} else if auto {
		s := strconv.FormatFloat(x, 'e', -1, 64)
		mant, es, _ := strings.Cut(s, "e")
		digits = strings.Replace(mant, ".", "", 1)
		e, _ = strconv.Atoi(es)
	} else {
		digits, e = exactDigits(x, f+1)
	}
	out := digits[:1]
	if len(digits) > 1 {
		out += "." + digits[1:]
	}
	sign := "+"
	if e < 0 {
		sign = "-"
		e = -e
	}
	out += "e" + sign + strconv.Itoa(e)
	if neg {
		out = "-" + out
	}
	return out
}

func formatPrecision(x float64, p int) string {
	neg := x < 0
	if neg {
		x = -x
	}
	var digits string
	var e int
	if x == 0 {
		digits = strings.Repeat("0", p)
		e = 0
	} else {
		digits, e = exactDigits(x, p)
	}
	var out string
	if e < -6 || e >= p {
		out = digits[:1]
		if p > 1 {
			out += "." + digits[1:]
		}
		sign := "+"
		if e < 0 {
			sign = "-"
			e = -e
		}
		out += "e" + sign + strconv.Itoa(e)
	} else if e == p-1 {
		out = digits
	} else if e >= 0 {
		out = digits[:e+1] + "." + digits[e+1:]
	} else {
		out = "0." + strings.Repeat("0", -(e+1)) + digits
	}
	if neg {
		out = "-" + out
	}
	return out
}

// ---- BigInt ----

func (rt *Runtime) toBigInt(v Value) (*big.Int, error) {
	p, err := rt.toPrimitive(v, "number")
	if err != nil {
		return nil, err
	}
	switch p.kind {
	case KindBigInt:
		return p.big(), nil
	case KindBool:
		if p.num != 0 {
			return big.NewInt(1), nil
		}
		return big.NewInt(0), nil
	case KindString:
		b, ok := stringToBigInt(p.str().GoString())
		if !ok && b == bigTooLarge {
			return nil, rt.rangeError("Maximum BigInt size exceeded")
		}
		if !ok {
			return nil, rt.NewError(SyntaxErrorKind, "Cannot convert %s to a BigInt", p.str().GoString())
		}
		return b, nil
	}
	return nil, rt.typeError("Cannot convert %s to a BigInt", rt.describeValue(p))
}

func (rt *Runtime) thisBigInt(v Value, method string) (*big.Int, error) {
	if v.kind == KindBigInt {
		return v.big(), nil
	}
	if v.kind == KindObject && v.obj().class == classBigInt {
		return v.obj().prim().big(), nil
	}
	return nil, rt.typeError("BigInt.prototype.%s requires that 'this' be a BigInt", method)
}

func (rt *Runtime) initBigInt() {
	bp := rt.bigintProto
	ctor := rt.newNativeCtor("BigInt", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt != nil {
			return Undefined, rt.typeError("BigInt is not a constructor")
		}
		p, err := rt.toPrimitive(arg(args, 0), "number")
		if err != nil {
			return Undefined, err
		}
		if p.kind == KindNumber {
			if p.num != math.Trunc(p.num) || math.IsInf(p.num, 0) {
				return Undefined, rt.rangeError("The number %s cannot be converted to a BigInt because it is not an integer", numberToString(p.num))
			}
			b, _ := new(big.Float).SetFloat64(p.num).Int(nil)
			return bigVal(b), nil
		}
		b, err := rt.toBigInt(p)
		if err != nil {
			return Undefined, err
		}
		return bigVal(b), nil
	}, bp)
	rt.setGlobal("BigInt", ctor.Value())
	asN := func(name string, signed bool) {
		rt.defineMethod(ctor, name, 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			bitsN, err := rt.toIndex(arg(args, 0))
			if err != nil {
				return Undefined, err
			}
			b, err := rt.toBigInt(arg(args, 1))
			if err != nil {
				return Undefined, err
			}
			if bitsN > maxBigIntBits {
				if !signed && b.Sign() < 0 {
					return Undefined, rt.rangeError("Maximum BigInt size exceeded")
				}
				return bigVal(b), nil
			}
			mod := new(big.Int).Lsh(big.NewInt(1), uint(bitsN))
			r := new(big.Int).Mod(b, mod)
			if signed && bitsN > 0 && r.Cmp(new(big.Int).Rsh(mod, 1)) >= 0 {
				r.Sub(r, mod)
			}
			if signed && bitsN == 0 {
				r.SetInt64(0)
			}
			return bigVal(r), nil
		})
	}
	asN("asIntN", true)
	asN("asUintN", false)
	rt.defineMethod(bp, "toString", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		b, err := rt.thisBigInt(this, "toString")
		if err != nil {
			return Undefined, err
		}
		radix := 10.0
		if r := arg(args, 0); r.kind != KindUndefined {
			radix, err = rt.toIntegerOrInfinity(r)
			if err != nil {
				return Undefined, err
			}
		}
		if radix < 2 || radix > 36 {
			return Undefined, rt.rangeError("toString() radix must be between 2 and 36")
		}
		return strVal(newFlatString(b.Text(int(radix)))), nil
	})
	rt.defineMethod(bp, "toLocaleString", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		b, err := rt.thisBigInt(this, "toLocaleString")
		if err != nil {
			return Undefined, err
		}
		nf, err := rt.numberFormatFor(arg(args, 0), arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		return String(nf.format(bigToIntlNum(b))), nil
	})
	rt.defineMethod(bp, "valueOf", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		b, err := rt.thisBigInt(this, "valueOf")
		if err != nil {
			return Undefined, err
		}
		return bigVal(b), nil
	})
	bp.setOwn(SymKey(SymToStringTag), strVal(newFlatString("BigInt")), pConfigurable)
}

// ---- Math ----

func (rt *Runtime) random() float64 {
	// xorshift64*
	x := rt.randState
	x ^= x >> 12
	x ^= x << 25
	x ^= x >> 27
	rt.randState = x
	return float64((x*2685821657736338717)>>11) / (1 << 53)
}

func (rt *Runtime) initMath() {
	m := rt.NewObject()
	rt.setGlobal("Math", m.Value())
	m.setOwn(SymKey(SymToStringTag), strVal(newFlatString("Math")), pConfigurable)
	for k, v := range map[string]float64{"E": math.E, "LN10": math.Ln10, "LN2": math.Ln2, "LOG10E": math.Log10E, "LOG2E": math.Log2E, "PI": math.Pi, "SQRT1_2": math.Sqrt2 / 2, "SQRT2": math.Sqrt2} {
		m.setOwn(wkey(k), Number(v), 0)
	}
	f1 := func(name string, f func(float64) float64) {
		rt.defineMethod(m, name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			a := arg(args, 0)
			x := a.num
			if a.kind != KindNumber {
				var err error
				x, err = rt.ToNumber(a)
				if err != nil {
					return Undefined, err
				}
			}
			return Number(f(x)), nil
		})
	}
	f1("abs", math.Abs)
	f1("acos", math.Acos)
	f1("acosh", math.Acosh)
	f1("asin", math.Asin)
	f1("asinh", math.Asinh)
	f1("atan", math.Atan)
	f1("atanh", math.Atanh)
	f1("cbrt", math.Cbrt)
	f1("ceil", math.Ceil)
	f1("cos", math.Cos)
	f1("cosh", math.Cosh)
	f1("exp", math.Exp)
	f1("expm1", math.Expm1)
	f1("floor", math.Floor)
	f1("fround", func(x float64) float64 { return float64(float32(x)) })
	f1("f16round", func(x float64) float64 { return taF16ToF64(taF64ToF16(x)) })
	f1("log", math.Log)
	f1("log1p", math.Log1p)
	f1("log10", math.Log10)
	f1("log2", math.Log2)
	f1("round", func(x float64) float64 {
		if x != x || math.IsInf(x, 0) || math.Abs(x) >= 1<<52 {
			return x
		}
		if x == 0 {
			return x
		}
		if x > 0 && x < 0.5 {
			return 0
		}
		if x < 0 && x >= -0.5 {
			return math.Copysign(0, -1)
		}
		return math.Floor(x + 0.5)
	})
	f1("sign", func(x float64) float64 {
		switch {
		case x > 0:
			return 1
		case x < 0:
			return -1
		}
		return x
	})
	f1("sin", math.Sin)
	f1("sinh", math.Sinh)
	f1("sqrt", math.Sqrt)
	f1("tan", math.Tan)
	f1("tanh", math.Tanh)
	f1("trunc", math.Trunc)
	f1("clz32", func(x float64) float64 { return float64(bits.LeadingZeros32(toUint32(x))) })
	rt.defineMethod(m, "atan2", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		y, err := rt.ToNumber(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		x, err := rt.ToNumber(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		return Number(math.Atan2(y, x)), nil
	})
	rt.defineMethod(m, "pow", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		x, err := rt.ToNumber(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		y, err := rt.ToNumber(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		return Number(jsPow(x, y)), nil
	})
	rt.defineMethod(m, "imul", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		a, err := rt.toInt32(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		b, err := rt.toInt32(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		return Number(float64(a * b)), nil
	})
	rt.defineMethod(m, "random", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return Number(rt.random()), nil
	})
	minmax := func(name string, isMax bool) {
		rt.defineMethod(m, name, 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			r := math.Inf(1)
			if isMax {
				r = math.Inf(-1)
			}
			nan := false
			for _, a := range args {
				x := a.num
				if a.kind != KindNumber {
					var err error
					x, err = rt.ToNumber(a)
					if err != nil {
						return Undefined, err
					}
				}
				if x != x {
					nan = true
				}
				if isMax {
					if x > r || (x == 0 && r == 0 && !math.Signbit(x)) {
						r = x
					}
				} else if x < r || (x == 0 && r == 0 && math.Signbit(x)) {
					r = x
				}
			}
			if nan {
				return valNaN, nil
			}
			return Number(r), nil
		})
	}
	minmax("max", true)
	minmax("min", false)
	rt.defineMethod(m, "hypot", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		var nums []float64
		for _, a := range args {
			x, err := rt.ToNumber(a)
			if err != nil {
				return Undefined, err
			}
			nums = append(nums, x)
		}
		inf, nan := false, false
		for _, x := range nums {
			if math.IsInf(x, 0) {
				inf = true
			}
			if x != x {
				nan = true
			}
		}
		if inf {
			return Number(math.Inf(1)), nil
		}
		if nan {
			return valNaN, nil
		}
		big := 0.0
		for _, x := range nums {
			big = math.Max(big, math.Abs(x))
		}
		if big == 0 {
			return Number(0), nil
		}
		sum := 0.0
		for _, x := range nums {
			r := x / big
			sum += r * r
		}
		return Number(big * math.Sqrt(sum)), nil
	})
}
