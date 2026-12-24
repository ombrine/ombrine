package sir

import "math"

// Scalar semantics of the pure opcodes. The vector kernels (interp.go)
// use the same helpers so constant folding, the uniform prologue and the
// per-lane code agree bit for bit. Every float result is rounded to
// float32 after each operation (explicit float32 conversions block FMA
// fusion); transcendental functions go through float64 math.

func f32(x float64) float32 { return float32(x) }

func fminG(a, b float32) float32 {
	if b < a {
		return b
	}
	return a
}

func fmaxG(a, b float32) float32 {
	if a < b {
		return b
	}
	return a
}

func fclampG(x, lo, hi float32) float32 { return fminG(fmaxG(x, lo), hi) }

func fmodG(a, b float32) float32 {
	q := a / b
	fl := float32(math.Floor(float64(q)))
	return a - float32(b*fl)
}

func fstepG(edge, x float32) float32 {
	if x < edge {
		return 0
	}
	return 1
}

func fsignG(x float32) float32 {
	if x > 0 {
		return 1
	}
	if x < 0 {
		return -1
	}
	return x
}

func ffractG(x float32) float32 { return x - float32(math.Floor(float64(x))) }

func fmadG(a, b, c float32) float32 { return float32(a*b) + c }

func fmixG(a, b, t float32) float32 {
	return float32(a*float32(1-t)) + float32(b*t)
}

func fsmoothG(e0, e1, x float32) float32 {
	t := fclampG((x-e0)/(e1-e0), 0, 1)
	return float32(t*t) * float32(3-float32(2*t))
}

func finvsqrtG(x float32) float32 { return float32(1 / math.Sqrt(float64(x))) }

func isInf32(x float32) bool { return x > math.MaxFloat32 || x < -math.MaxFloat32 }

func b2i(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

func idivG(a, b int32) int32 {
	if b == 0 {
		switch {
		case a == 0:
			return 0
		case a > 0:
			return math.MaxInt32
		default:
			return math.MinInt32
		}
	}
	return a / b // MinInt32 / -1 == MinInt32 in Go (no panic)
}

func udivG(a, b int32) int32 {
	if b == 0 {
		return -1
	}
	return int32(uint32(a) / uint32(b))
}

func imodG(a, b int32) int32 {
	if b == 0 {
		return 0
	}
	return a % b
}

func umodG(a, b int32) int32 {
	if b == 0 {
		return 0
	}
	return int32(uint32(a) % uint32(b))
}

func iminG(a, b int32) int32 { return min(a, b) }
func imaxG(a, b int32) int32 { return max(a, b) }
func uminG(a, b int32) int32 { return int32(min(uint32(a), uint32(b))) }
func umaxG(a, b int32) int32 { return int32(max(uint32(a), uint32(b))) }

func iabsG(a int32) int32 {
	if a < 0 {
		return -a // MinInt32 stays MinInt32
	}
	return a
}

func isignG(a int32) int32 {
	if a > 0 {
		return 1
	}
	if a < 0 {
		return -1
	}
	return 0
}

func ftoiG(x float32) int32 {
	switch {
	case x != x:
		return 0
	case x >= 2147483648:
		return math.MaxInt32
	case x <= -2147483648:
		return math.MinInt32
	}
	return int32(x)
}

func ftouG(x float32) int32 {
	switch {
	case x != x || x <= 0:
		return 0
	case x >= 4294967296:
		return -1
	}
	return int32(uint32(x))
}

func roundHalfAway(x float64) float64 { return math.Round(x) }

func packSnorm16(x float32) uint32 {
	v := math.Round(float64(fclampG(x, -1, 1)) * 32767)
	return uint32(uint16(int16(v)))
}

func packUnorm16(x float32) uint32 {
	v := math.Round(float64(fclampG(x, 0, 1)) * 65535)
	return uint32(uint16(v))
}

// f32ToHalf converts with round-to-nearest-even; overflow gives Inf. Every
// NaN gives the canonical quiet NaN 0x7E00: the sign and payload of a NaN
// produced by arithmetic depend on operand order and CPU, so packHalf2x16
// would otherwise not be deterministic.
func f32ToHalf(f float32) uint32 {
	b := math.Float32bits(f)
	sign := (b >> 16) & 0x8000
	exp := int32((b >> 23) & 0xFF)
	man := b & 0x7FFFFF
	if exp == 0xFF {
		if man != 0 {
			return 0x7E00
		}
		return sign | 0x7C00
	}
	e := exp - 127 + 15
	if e >= 0x1F {
		return sign | 0x7C00
	}
	if e <= 0 {
		if e < -10 {
			return sign
		}
		man |= 0x800000
		shift := uint32(14 - e)
		h := man >> shift
		rem := man & (1<<shift - 1)
		half := uint32(1) << (shift - 1)
		if rem > half || (rem == half && h&1 != 0) {
			h++
		}
		return sign | h
	}
	h := uint32(e)<<10 | man>>13
	rem := man & 0x1FFF
	if rem > 0x1000 || (rem == 0x1000 && h&1 != 0) {
		h++ // may carry into the exponent, up to Inf: correct
	}
	return sign | h
}

func halfToF32(h uint32) float32 {
	h &= 0xFFFF
	sign := (h & 0x8000) << 16
	exp := (h >> 10) & 0x1F
	man := h & 0x3FF
	switch {
	case exp == 0x1F:
		return math.Float32frombits(sign | 0x7F800000 | man<<13)
	case exp == 0:
		if man == 0 {
			return math.Float32frombits(sign)
		}
		v := float32(man) / 16777216 // man * 2^-24
		if sign != 0 {
			return -v
		}
		return v
	}
	return math.Float32frombits(sign | (exp+112)<<23 | man<<13)
}

func half16(a uint32, comp uint32) uint32 {
	if comp != 0 {
		return a >> 16
	}
	return a & 0xFFFF
}

func unpackSnorm16(a uint32) float32 {
	v := float32(int16(uint16(a))) / 32767
	return fclampG(v, -1, 1)
}

func unpackUnorm16(a uint32) float32 { return float32(uint16(a)) / 65535 }

// unaryF evaluates a float -> float opcode.
func unaryF(op Op, x float32) float32 {
	d := float64(x)
	switch op {
	case FMov:
		return x
	case FNeg:
		return -x
	case FAbs:
		return float32(math.Abs(d))
	case FSign:
		return fsignG(x)
	case FFloor:
		return f32(math.Floor(d))
	case FCeil:
		return f32(math.Ceil(d))
	case FFract:
		return ffractG(x)
	case FTrunc:
		return f32(math.Trunc(d))
	case FRound:
		return f32(roundHalfAway(d))
	case FRoundEven:
		return f32(math.RoundToEven(d))
	case FSqrt:
		return f32(math.Sqrt(d))
	case FInvSqrt:
		return finvsqrtG(x)
	case FExp:
		return fexpG(x)
	case FExp2:
		return fexp2G(x)
	case FLog:
		return flogG(x)
	case FLog2:
		return flog2G(x)
	case FSin:
		return fsinG(x)
	case FCos:
		return fcosG(x)
	case FTan:
		return f32(math.Tan(d))
	case FAsin:
		return f32(math.Asin(d))
	case FAcos:
		return f32(math.Acos(d))
	case FAtan:
		return f32(math.Atan(d))
	case FSinh:
		return f32(math.Sinh(d))
	case FCosh:
		return f32(math.Cosh(d))
	case FTanh:
		return f32(math.Tanh(d))
	case FAsinh:
		return f32(math.Asinh(d))
	case FAcosh:
		return f32(math.Acosh(d))
	case FAtanh:
		return f32(math.Atanh(d))
	case FDdx, FDdy, FFwidth:
		return 0 // derivative of a lane-invariant value
	}
	return 0
}

// binaryF evaluates a float, float -> float opcode.
func binaryF(op Op, a, b float32) float32 {
	switch op {
	case FAdd:
		return a + b
	case FSub:
		return a - b
	case FMul:
		return a * b
	case FDiv:
		return a / b
	case FMin:
		return fminG(a, b)
	case FMax:
		return fmaxG(a, b)
	case FMod:
		return fmodG(a, b)
	case FPow:
		return fpowG(a, b)
	case FAtan2:
		return f32(math.Atan2(float64(a), float64(b)))
	case FStep:
		return fstepG(a, b)
	}
	return 0
}

func ternaryF(op Op, a, b, c float32) float32 {
	switch op {
	case FMad:
		return fmadG(a, b, c)
	case FClamp:
		return fclampG(a, b, c)
	case FMix:
		return fmixG(a, b, c)
	case FSmoothstep:
		return fsmoothG(a, b, c)
	}
	return 0
}

func cmpF(op Op, a, b float32) int32 {
	switch op {
	case FEq:
		return b2i(a == b)
	case FNe:
		return b2i(a != b)
	case FLt:
		return b2i(a < b)
	case FLe:
		return b2i(a <= b)
	case FGt:
		return b2i(a > b)
	case FGe:
		return b2i(a >= b)
	}
	return 0
}

func binaryI(op Op, a, b int32) int32 {
	switch op {
	case IAdd:
		return a + b
	case ISub:
		return a - b
	case IMul:
		return a * b
	case IDiv:
		return idivG(a, b)
	case UDiv:
		return udivG(a, b)
	case IMod:
		return imodG(a, b)
	case UMod:
		return umodG(a, b)
	case IMin:
		return iminG(a, b)
	case IMax:
		return imaxG(a, b)
	case UMin:
		return uminG(a, b)
	case UMax:
		return umaxG(a, b)
	case IAnd:
		return a & b
	case IOr:
		return a | b
	case IXor:
		return a ^ b
	case IShl:
		return a << (uint32(b) & 31)
	case IShr:
		return a >> (uint32(b) & 31)
	case UShr:
		return int32(uint32(a) >> (uint32(b) & 31))
	case IEq:
		return b2i(a == b)
	case INe:
		return b2i(a != b)
	case ILt:
		return b2i(a < b)
	case ILe:
		return b2i(a <= b)
	case IGt:
		return b2i(a > b)
	case IGe:
		return b2i(a >= b)
	case ULt:
		return b2i(uint32(a) < uint32(b))
	case ULe:
		return b2i(uint32(a) <= uint32(b))
	case UGt:
		return b2i(uint32(a) > uint32(b))
	case UGe:
		return b2i(uint32(a) >= uint32(b))
	}
	return 0
}

func unaryI(op Op, a int32) int32 {
	switch op {
	case IMov:
		return a
	case INeg:
		return -a
	case IAbs:
		return iabsG(a)
	case ISign:
		return isignG(a)
	case INot:
		return ^a
	case BNot:
		return b2i(a == 0)
	}
	return 0
}

// evalPure evaluates a pure opcode (kind kPure) on raw 32-bit operand
// values (float32 bits for F operands) and returns the raw result.
func evalPure(op Op, a, b, c, imm uint32) uint32 {
	fa, fb, fc := math.Float32frombits(a), math.Float32frombits(b), math.Float32frombits(c)
	ia, ib, ic := int32(a), int32(b), int32(c)
	fr := func(x float32) uint32 { return math.Float32bits(x) }
	switch op {
	case FMov, IMov:
		return a
	case FConst, IConst:
		return imm
	case FSel, ISel:
		if ia != 0 {
			return b
		}
		return c
	case FAdd, FSub, FMul, FDiv, FMin, FMax, FMod, FPow, FAtan2, FStep:
		return fr(binaryF(op, fa, fb))
	case FMad, FClamp, FMix, FSmoothstep:
		return fr(ternaryF(op, fa, fb, fc))
	case FEq, FNe, FLt, FLe, FGt, FGe:
		return uint32(cmpF(op, fa, fb))
	case FIsNan:
		return uint32(b2i(fa != fa))
	case FIsInf:
		return uint32(b2i(isInf32(fa)))
	case IClamp:
		return uint32(min(max(ia, ib), ic))
	case UClamp:
		return uint32(min(max(a, b), c))
	case INeg, IAbs, ISign, INot, BNot:
		return uint32(unaryI(op, ia))
	case IToF:
		return fr(float32(ia))
	case UToF:
		return fr(float32(a))
	case FToI:
		return uint32(ftoiG(fa))
	case FToU:
		return uint32(ftouG(fa))
	case FBits, BitsF:
		return a
	case PackSnorm2x16:
		return packSnorm16(fa) | packSnorm16(fb)<<16
	case PackUnorm2x16:
		return packUnorm16(fa) | packUnorm16(fb)<<16
	case PackHalf2x16:
		return f32ToHalf(fa) | f32ToHalf(fb)<<16
	case UnpackSnorm2x16:
		return fr(unpackSnorm16(half16(a, imm)))
	case UnpackUnorm2x16:
		return fr(unpackUnorm16(half16(a, imm)))
	case UnpackHalf2x16:
		return fr(halfToF32(half16(a, imm)))
	}
	if op < NumOps {
		s := &opSigs[op]
		switch {
		case s.dst == oF && s.a == oF && s.b == oN:
			return fr(unaryF(op, fa))
		case s.dst == oI && s.a == oI && s.b == oI && s.c == oN:
			return uint32(binaryI(op, ia, ib))
		}
	}
	return 0
}

func selF(c int32, a, b float32) float32 {
	if c != 0 {
		return a
	}
	return b
}

func selI(c int32, a, b int32) int32 {
	if c != 0 {
		return a
	}
	return b
}

// One function per transcendental op (pow, exp, exp2, log, log2 live in
// pow.go), shared by every evaluator (constant folding, scalar and vector
// paths); a SIMD back end replaces the row kernels built on them
// (kernels8.go) and must match these bit for bit.
func fsinG(x float32) float32  { return float32(math.Sin(float64(x))) }
func fcosG(x float32) float32  { return float32(math.Cos(float64(x))) }
