package glsl

import (
	"math"

	"browser/webgl/sir"
)

// Scalar evaluation of sir operations on constants, used for constant
// folding. It follows the semantics documented in webgl/sir/ir.go.

func f32bits(f float32) uint32 { return math.Float32bits(f) }
func bitsf(u uint32) float32   { return math.Float32frombits(u) }

type opSig struct {
	dst   sir.File
	args  []sir.File
	pure  bool // foldable
	known bool // the entry is set
}

var opSigs [sir.NumOps]opSig

func init() {
	F, I := sir.FileF, sir.FileI
	set := func(dst sir.File, args []sir.File, pure bool, ops ...sir.Op) {
		for _, o := range ops {
			opSigs[o] = opSig{dst: dst, args: args, pure: pure, known: true}
		}
	}
	set(F, []sir.File{F}, true, sir.FMov)
	set(I, []sir.File{I}, true, sir.IMov)
	set(F, []sir.File{I, F, F}, true, sir.FSel)
	set(I, []sir.File{I, I, I}, true, sir.ISel)
	set(F, []sir.File{F, F}, true, sir.FAdd, sir.FSub, sir.FMul, sir.FDiv, sir.FMin, sir.FMax, sir.FMod, sir.FPow, sir.FAtan2, sir.FStep)
	set(F, []sir.File{F}, true, sir.FNeg, sir.FAbs, sir.FSign, sir.FFloor, sir.FCeil, sir.FFract, sir.FTrunc, sir.FRound, sir.FRoundEven,
		sir.FSqrt, sir.FInvSqrt, sir.FExp, sir.FExp2, sir.FLog, sir.FLog2, sir.FSin, sir.FCos, sir.FTan, sir.FAsin, sir.FAcos, sir.FAtan,
		sir.FSinh, sir.FCosh, sir.FTanh, sir.FAsinh, sir.FAcosh, sir.FAtanh)
	set(F, []sir.File{F, F, F}, true, sir.FMad, sir.FClamp, sir.FMix, sir.FSmoothstep)
	set(F, []sir.File{F}, false, sir.FDdx, sir.FDdy, sir.FFwidth)
	set(I, []sir.File{F, F}, true, sir.FEq, sir.FNe, sir.FLt, sir.FLe, sir.FGt, sir.FGe)
	set(I, []sir.File{F}, true, sir.FIsNan, sir.FIsInf)
	set(I, []sir.File{I, I}, true, sir.IAdd, sir.ISub, sir.IMul, sir.IDiv, sir.UDiv, sir.IMod, sir.UMod, sir.IMin, sir.IMax, sir.UMin, sir.UMax,
		sir.IAnd, sir.IOr, sir.IXor, sir.IShl, sir.IShr, sir.UShr,
		sir.IEq, sir.INe, sir.ILt, sir.ILe, sir.IGt, sir.IGe, sir.ULt, sir.ULe, sir.UGt, sir.UGe)
	set(I, []sir.File{I}, true, sir.INeg, sir.IAbs, sir.ISign, sir.INot, sir.BNot)
	set(I, []sir.File{I, I, I}, true, sir.IClamp, sir.UClamp)
	set(F, []sir.File{I}, true, sir.IToF, sir.UToF, sir.BitsF)
	set(I, []sir.File{F}, true, sir.FToI, sir.FToU, sir.FBits)
	set(I, []sir.File{F, F}, true, sir.PackSnorm2x16, sir.PackUnorm2x16, sir.PackHalf2x16)
	set(F, []sir.File{I}, true, sir.UnpackSnorm2x16, sir.UnpackUnorm2x16, sir.UnpackHalf2x16)
	set(F, []sir.File{I}, false, sir.FLoadA)
	set(I, []sir.File{I}, false, sir.ILoadA)
}

func r32(x float64) float32 { return float32(x) }

func bitsBool(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

// evalOp evaluates a pure op on constant operands.
func evalOp(op sir.Op, imm uint32, a, b, c uint32) uint32 {
	fa, fb, fc := bitsf(a), bitsf(b), bitsf(c)
	ia, ib, ic := int32(a), int32(b), int32(c)
	F := func(f float32) uint32 { return f32bits(f) }
	switch op {
	case sir.FMov, sir.IMov:
		return a
	case sir.FSel, sir.ISel:
		if a != 0 {
			return b
		}
		return c
	case sir.FAdd:
		return F(fa + fb)
	case sir.FSub:
		return F(fa - fb)
	case sir.FMul:
		return F(fa * fb)
	case sir.FDiv:
		return F(fa / fb)
	case sir.FMin:
		if fb < fa {
			return b
		}
		return a
	case sir.FMax:
		if fa < fb {
			return b
		}
		return a
	case sir.FMod:
		q := float32(math.Floor(float64(float32(fa / fb))))
		return F(fa - float32(fb*q))
	case sir.FPow:
		return F(r32(math.Pow(float64(fa), float64(fb))))
	case sir.FAtan2:
		return F(r32(math.Atan2(float64(fa), float64(fb))))
	case sir.FStep:
		if fb < fa {
			return F(0)
		}
		return F(1)
	case sir.FNeg:
		return F(-fa)
	case sir.FAbs:
		return F(float32(math.Abs(float64(fa))))
	case sir.FSign:
		switch {
		case fa > 0:
			return F(1)
		case fa < 0:
			return F(-1)
		}
		return F(0) // also NaN -> 0? keep 0 for NaN
	case sir.FFloor:
		return F(r32(math.Floor(float64(fa))))
	case sir.FCeil:
		return F(r32(math.Ceil(float64(fa))))
	case sir.FFract:
		return F(fa - r32(math.Floor(float64(fa))))
	case sir.FTrunc:
		return F(r32(math.Trunc(float64(fa))))
	case sir.FRound:
		return F(r32(math.Round(float64(fa))))
	case sir.FRoundEven:
		return F(r32(math.RoundToEven(float64(fa))))
	case sir.FSqrt:
		return F(r32(math.Sqrt(float64(fa))))
	case sir.FInvSqrt:
		return F(r32(1 / math.Sqrt(float64(fa))))
	case sir.FExp:
		return F(r32(math.Exp(float64(fa))))
	case sir.FExp2:
		return F(r32(math.Exp2(float64(fa))))
	case sir.FLog:
		return F(r32(math.Log(float64(fa))))
	case sir.FLog2:
		return F(r32(math.Log2(float64(fa))))
	case sir.FSin:
		return F(r32(math.Sin(float64(fa))))
	case sir.FCos:
		return F(r32(math.Cos(float64(fa))))
	case sir.FTan:
		return F(r32(math.Tan(float64(fa))))
	case sir.FAsin:
		return F(r32(math.Asin(float64(fa))))
	case sir.FAcos:
		return F(r32(math.Acos(float64(fa))))
	case sir.FAtan:
		return F(r32(math.Atan(float64(fa))))
	case sir.FSinh:
		return F(r32(math.Sinh(float64(fa))))
	case sir.FCosh:
		return F(r32(math.Cosh(float64(fa))))
	case sir.FTanh:
		return F(r32(math.Tanh(float64(fa))))
	case sir.FAsinh:
		return F(r32(math.Asinh(float64(fa))))
	case sir.FAcosh:
		return F(r32(math.Acosh(float64(fa))))
	case sir.FAtanh:
		return F(r32(math.Atanh(float64(fa))))
	case sir.FMad:
		return F(float32(fa*fb) + fc)
	case sir.FClamp:
		x := fa
		if x < fb {
			x = fb
		}
		if fc < x {
			x = fc
		}
		return F(x)
	case sir.FMix:
		return F(float32(fa*float32(1-fc)) + float32(fb*fc))
	case sir.FSmoothstep:
		t := float32((fc - fa) / (fb - fa))
		if t < 0 {
			t = 0
		}
		if t > 1 {
			t = 1
		}
		return F(float32(t*t) * float32(3-float32(2*t)))
	case sir.FEq:
		return bitsBool(fa == fb)
	case sir.FNe:
		return bitsBool(fa != fb)
	case sir.FLt:
		return bitsBool(fa < fb)
	case sir.FLe:
		return bitsBool(fa <= fb)
	case sir.FGt:
		return bitsBool(fa > fb)
	case sir.FGe:
		return bitsBool(fa >= fb)
	case sir.FIsNan:
		return bitsBool(fa != fa)
	case sir.FIsInf:
		return bitsBool(math.IsInf(float64(fa), 0))
	case sir.IAdd:
		return uint32(ia + ib)
	case sir.ISub:
		return uint32(ia - ib)
	case sir.IMul:
		return uint32(ia * ib)
	case sir.IDiv:
		switch {
		case ib == 0:
			if ia == 0 {
				return 0
			}
			if ia > 0 {
				return 0x7FFFFFFF
			}
			return 0x80000000
		case ia == math.MinInt32 && ib == -1:
			return uint32(ia)
		}
		return uint32(ia / ib)
	case sir.UDiv:
		if b == 0 {
			return 0xFFFFFFFF
		}
		return a / b
	case sir.IMod:
		if ib == 0 || (ia == math.MinInt32 && ib == -1) {
			return 0
		}
		return uint32(ia % ib)
	case sir.UMod:
		if b == 0 {
			return 0
		}
		return a % b
	case sir.IMin:
		if ib < ia {
			return b
		}
		return a
	case sir.IMax:
		if ia < ib {
			return b
		}
		return a
	case sir.UMin:
		if b < a {
			return b
		}
		return a
	case sir.UMax:
		if a < b {
			return b
		}
		return a
	case sir.IAnd:
		return a & b
	case sir.IOr:
		return a | b
	case sir.IXor:
		return a ^ b
	case sir.IShl:
		return a << (b & 31)
	case sir.IShr:
		return uint32(ia >> (b & 31))
	case sir.UShr:
		return a >> (b & 31)
	case sir.INeg:
		return uint32(-ia)
	case sir.IAbs:
		if ia < 0 {
			return uint32(-ia)
		}
		return a
	case sir.ISign:
		switch {
		case ia > 0:
			return 1
		case ia < 0:
			return 0xFFFFFFFF
		}
		return 0
	case sir.INot:
		return ^a
	case sir.BNot:
		return bitsBool(a == 0)
	case sir.IClamp:
		x := ia
		if x < ib {
			x = ib
		}
		if ic < x {
			x = ic
		}
		return uint32(x)
	case sir.UClamp:
		x := a
		if x < b {
			x = b
		}
		if c < x {
			x = c
		}
		return x
	case sir.IEq:
		return bitsBool(a == b)
	case sir.INe:
		return bitsBool(a != b)
	case sir.ILt:
		return bitsBool(ia < ib)
	case sir.ILe:
		return bitsBool(ia <= ib)
	case sir.IGt:
		return bitsBool(ia > ib)
	case sir.IGe:
		return bitsBool(ia >= ib)
	case sir.ULt:
		return bitsBool(a < b)
	case sir.ULe:
		return bitsBool(a <= b)
	case sir.UGt:
		return bitsBool(a > b)
	case sir.UGe:
		return bitsBool(a >= b)
	case sir.IToF:
		return F(float32(ia))
	case sir.UToF:
		return F(float32(a))
	case sir.FToI:
		switch {
		case fa != fa:
			return 0
		case float64(fa) >= 2147483647:
			return 0x7FFFFFFF
		case float64(fa) <= -2147483648:
			return 0x80000000
		}
		return uint32(int32(fa))
	case sir.FToU:
		switch {
		case fa != fa || fa <= 0:
			return 0
		case float64(fa) >= 4294967295:
			return 0xFFFFFFFF
		}
		return uint32(fa)
	case sir.FBits, sir.BitsF:
		return a
	case sir.PackSnorm2x16:
		return packSnorm(fa) | packSnorm(fb)<<16
	case sir.PackUnorm2x16:
		return packUnorm(fa) | packUnorm(fb)<<16
	case sir.PackHalf2x16:
		return uint32(f32ToHalf(fa)) | uint32(f32ToHalf(fb))<<16
	case sir.UnpackSnorm2x16:
		h := int16(a >> (16 * (imm & 1)))
		v := float32(h) / 32767
		if v < -1 {
			v = -1
		}
		return F(v)
	case sir.UnpackUnorm2x16:
		h := uint16(a >> (16 * (imm & 1)))
		return F(float32(h) / 65535)
	case sir.UnpackHalf2x16:
		return F(halfToF32(uint16(a >> (16 * (imm & 1)))))
	}
	return 0
}

func packSnorm(f float32) uint32 {
	if f != f {
		f = 0
	}
	if f < -1 {
		f = -1
	}
	if f > 1 {
		f = 1
	}
	return uint32(uint16(int16(math.RoundToEven(float64(f) * 32767))))
}

func packUnorm(f float32) uint32 {
	if f != f {
		f = 0
	}
	if f < 0 {
		f = 0
	}
	if f > 1 {
		f = 1
	}
	return uint32(uint16(math.RoundToEven(float64(f) * 65535)))
}

func f32ToHalf(f float32) uint16 {
	b := math.Float32bits(f)
	sign := uint16(b>>16) & 0x8000
	exp := int((b >> 23) & 0xFF)
	man := b & 0x7FFFFF
	switch {
	case exp == 0xFF:
		if man != 0 {
			return sign | 0x7E00
		}
		return sign | 0x7C00
	case exp-127 > 15:
		return sign | 0x7C00
	case exp-127 < -24:
		return sign
	case exp-127 < -14:
		// subnormal half
		m := man | 0x800000
		shift := uint(-14 - (exp - 127) + 13)
		h := m >> shift
		// round to nearest even
		rem := m & ((1 << shift) - 1)
		half := uint32(1) << (shift - 1)
		if rem > half || (rem == half && h&1 == 1) {
			h++
		}
		return sign | uint16(h)
	}
	h := uint32(exp-127+15)<<10 | man>>13
	rem := man & 0x1FFF
	if rem > 0x1000 || (rem == 0x1000 && h&1 == 1) {
		h++
	}
	return sign | uint16(h)
}

func halfToF32(h uint16) float32 {
	sign := uint32(h&0x8000) << 16
	exp := uint32(h>>10) & 0x1F
	man := uint32(h & 0x3FF)
	switch {
	case exp == 0:
		if man == 0 {
			return math.Float32frombits(sign)
		}
		f := float32(man) / 1024 / 16384
		if sign != 0 {
			f = -f
		}
		return f
	case exp == 31:
		return math.Float32frombits(sign | 0x7F800000 | man<<13)
	}
	return math.Float32frombits(sign | (exp+112)<<23 | man<<13)
}
