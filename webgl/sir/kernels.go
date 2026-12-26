package sir

import "math"

// Vector kernels: one loop per opcode over contiguous lane rows. These
// loops are the replacement points for a SIMD back end (8-wide float32
// operations): every kernel reads whole rows and writes one row, rows are
// MaxLanes-aligned, and the lane count is a multiple of 8.

func (m *Machine) fr(o int32) []float32 { return m.vf[o : o+int32(m.nl)] }
func (m *Machine) ir(o int32) []int32   { return m.vi[o : o+int32(m.nl)] }

func mapF1(d, a []float32, f func(float32) float32) {
	a = a[:len(d)]
	for i := range d {
		d[i] = f(a[i])
	}
}

func mapF2(d, a, b []float32, f func(float32, float32) float32) {
	a, b = a[:len(d)], b[:len(d)]
	for i := range d {
		d[i] = f(a[i], b[i])
	}
}

func mapI2(d, a, b []int32, f func(int32, int32) int32) {
	a, b = a[:len(d)], b[:len(d)]
	for i := range d {
		d[i] = f(a[i], b[i])
	}
}

func intRow(op Op, d, a, b []int32) {
	a, b = a[:len(d)], b[:len(d)]
	switch op {
	case IAdd:
		for i := range d {
			d[i] = a[i] + b[i]
		}
	case ISub:
		for i := range d {
			d[i] = a[i] - b[i]
		}
	case IMul:
		for i := range d {
			d[i] = a[i] * b[i]
		}
	case IAnd:
		for i := range d {
			d[i] = a[i] & b[i]
		}
	case IOr:
		for i := range d {
			d[i] = a[i] | b[i]
		}
	case IXor:
		for i := range d {
			d[i] = a[i] ^ b[i]
		}
	case IShl:
		for i := range d {
			d[i] = a[i] << (uint32(b[i]) & 31)
		}
	case IShr:
		for i := range d {
			d[i] = a[i] >> (uint32(b[i]) & 31)
		}
	case UShr:
		for i := range d {
			d[i] = int32(uint32(a[i]) >> (uint32(b[i]) & 31))
		}
	case IEq:
		for i := range d {
			d[i] = b2i(a[i] == b[i])
		}
	case INe:
		for i := range d {
			d[i] = b2i(a[i] != b[i])
		}
	case ILt:
		for i := range d {
			d[i] = b2i(a[i] < b[i])
		}
	case ILe:
		for i := range d {
			d[i] = b2i(a[i] <= b[i])
		}
	case IGt:
		for i := range d {
			d[i] = b2i(a[i] > b[i])
		}
	case IGe:
		for i := range d {
			d[i] = b2i(a[i] >= b[i])
		}
	default:
		for i := range d {
			d[i] = binaryI(op, a[i], b[i])
		}
	}
}

func (m *Machine) derivRow(op Op, d, a []float32) {
	a = a[:len(d)]
	for q := 0; q+3 < len(d); q += 4 {
		v0, v1, v2, v3 := a[q], a[q+1], a[q+2], a[q+3]
		dx0, dx1 := v1-v0, v3-v2
		dy0, dy1 := v2-v0, v3-v1
		switch op {
		case FDdx:
			d[q], d[q+1], d[q+2], d[q+3] = dx0, dx0, dx1, dx1
		case FDdy:
			d[q], d[q+1], d[q+2], d[q+3] = dy0, dy1, dy0, dy1
		default:
			ax0, ax1 := abs32(dx0), abs32(dx1)
			ay0, ay1 := abs32(dy0), abs32(dy1)
			d[q], d[q+1], d[q+2], d[q+3] = ax0+ay0, ax0+ay1, ax1+ay0, ax1+ay1
		}
	}
}

func abs32(x float32) float32 { return math.Float32frombits(math.Float32bits(x) &^ (1 << 31)) }

// vecOp runs vector instruction xi writing row offset do.
func (m *Machine) vecOp(xi *xinst, do int32) {
	nl := int32(m.nl)
	vf, vi := m.vf, m.vi // loaded once (m.fr / m.ir would reload per operand)
	fr := func(o int32) []float32 { return vf[o : o+nl] }
	ir := func(o int32) []int32 { return vi[o : o+nl] }
	switch xi.op {
	// ---- variants with scalar operands
	case xFBcast:
		kFBcast(fr(do), m.sf[xi.a])
	case xIBcast:
		kIBcast(ir(do), m.si[xi.a])
	case xFAddVS:
		kFAddVS(fr(do), fr(xi.a), m.sf[xi.b])
	case xFSubVS:
		kFSubVS(fr(do), fr(xi.a), m.sf[xi.b])
	case xFSubSV:
		kFSubSV(fr(do), m.sf[xi.a], fr(xi.b))
	case xFMulVS:
		kFMulVS(fr(do), fr(xi.a), m.sf[xi.b])
	case xFDivVS:
		kFDivVS(fr(do), fr(xi.a), m.sf[xi.b])
	case xFMadVSV:
		kFMadVSV(fr(do), fr(xi.a), m.sf[xi.b], fr(xi.c))
	case xFMadVVS:
		kFMadVVS(fr(do), fr(xi.a), fr(xi.b), m.sf[xi.c])
	case xFMadVSS:
		kFMadVSS(fr(do), fr(xi.a), m.sf[xi.b], m.sf[xi.c])
	case xFMinVS:
		kFMinVS(fr(do), fr(xi.a), m.sf[xi.b])
	case xFMinSV:
		kFMinSV(fr(do), m.sf[xi.a], fr(xi.b))
	case xFMaxVS:
		kFMaxVS(fr(do), fr(xi.a), m.sf[xi.b])
	case xFMaxSV:
		kFMaxSV(fr(do), m.sf[xi.a], fr(xi.b))
	case xFClampVSS:
		kFClampVSS(fr(do), fr(xi.a), m.sf[xi.b], m.sf[xi.c])
	case xFMixVVS:
		kFMixVVS(fr(do), fr(xi.a), fr(xi.b), m.sf[xi.c])
	case xFPowVS:
		kFPowVS(fr(do), fr(xi.a), m.sf[xi.b])
	case xFStepSV:
		kFStepSV(fr(do), m.sf[xi.a], fr(xi.b))
	case xFStepVS:
		kFStepVS(fr(do), fr(xi.a), m.sf[xi.b])
	case xFLtVS:
		kFLtVS(ir(do), fr(xi.a), m.sf[xi.b])
	case xFLeVS:
		kFLeVS(ir(do), fr(xi.a), m.sf[xi.b])
	case xFGtVS:
		kFGtVS(ir(do), fr(xi.a), m.sf[xi.b])
	case xFGeVS:
		kFGeVS(ir(do), fr(xi.a), m.sf[xi.b])
	case xFEqVS:
		kFEqVS(ir(do), fr(xi.a), m.sf[xi.b])
	case xFNeVS:
		kFNeVS(ir(do), fr(xi.a), m.sf[xi.b])
	case xIAddVS:
		kIAddVS(ir(do), ir(xi.a), m.si[xi.b])
	case xISubVS:
		kISubVS(ir(do), ir(xi.a), m.si[xi.b])
	case xIMulVS:
		kIMulVS(ir(do), ir(xi.a), m.si[xi.b])
	case xIAndVS:
		kIAndVS(ir(do), ir(xi.a), m.si[xi.b])
	case xIEqVS:
		kIEqVS(ir(do), ir(xi.a), m.si[xi.b])
	case xINeVS:
		kINeVS(ir(do), ir(xi.a), m.si[xi.b])
	case xILtVS:
		kILtVS(ir(do), ir(xi.a), m.si[xi.b])
	case xILeVS:
		kILeVS(ir(do), ir(xi.a), m.si[xi.b])
	case xIGtVS:
		kIGtVS(ir(do), ir(xi.a), m.si[xi.b])
	case xIGeVS:
		kIGeVS(ir(do), ir(xi.a), m.si[xi.b])
	case xULtVS:
		kULtVS(ir(do), ir(xi.a), m.si[xi.b])
	case xULeVS:
		kULeVS(ir(do), ir(xi.a), m.si[xi.b])
	case xUGtVS:
		kUGtVS(ir(do), ir(xi.a), m.si[xi.b])
	case xUGeVS:
		kUGeVS(ir(do), ir(xi.a), m.si[xi.b])

	// ---- moves and constants
	case xop(FMov):
		copy(fr(do), fr(xi.a))
	case xop(IMov):
		copy(ir(do), ir(xi.a))
	case xop(FConst):
		kFBcast(fr(do), math.Float32frombits(xi.imm))
	case xop(IConst):
		kIBcast(ir(do), int32(xi.imm))
	case xop(FSel):
		kFSel(fr(do), ir(xi.a), fr(xi.b), fr(xi.c))
	case xop(ISel):
		kISel(ir(do), ir(xi.a), ir(xi.b), ir(xi.c))

	// ---- float binary
	case xop(FAdd):
		kFAddVV(fr(do), fr(xi.a), fr(xi.b))
	case xop(FSub):
		kFSubVV(fr(do), fr(xi.a), fr(xi.b))
	case xop(FMul):
		kFMulVV(fr(do), fr(xi.a), fr(xi.b))
	case xop(FDiv):
		kFDivVV(fr(do), fr(xi.a), fr(xi.b))
	case xop(FMin):
		kFMinVV(fr(do), fr(xi.a), fr(xi.b))
	case xop(FMax):
		kFMaxVV(fr(do), fr(xi.a), fr(xi.b))
	case xop(FStep):
		kFStepVV(fr(do), fr(xi.a), fr(xi.b))
	case xop(FPow):
		kFPow(fr(do), fr(xi.a), fr(xi.b))
	case xop(FExp):
		kFExp(fr(do), fr(xi.a))
	case xop(FExp2):
		kFExp2(fr(do), fr(xi.a))
	case xop(FLog):
		kFLog(fr(do), fr(xi.a))
	case xop(FLog2):
		kFLog2(fr(do), fr(xi.a))
	case xop(FSin):
		kFSin(fr(do), fr(xi.a))
	case xop(FCos):
		kFCos(fr(do), fr(xi.a))
	case xop(FMod):
		mapF2(fr(do), fr(xi.a), fr(xi.b), fmodG)
	case xop(FAtan2):
		mapF2(fr(do), fr(xi.a), fr(xi.b), func(y, x float32) float32 {
			return float32(math.Atan2(float64(y), float64(x)))
		})

	// ---- float unary
	case xop(FNeg):
		kFNeg(fr(do), fr(xi.a))
	case xop(FAbs):
		kFAbs(fr(do), fr(xi.a))
	case xop(FFloor):
		kFFloor(fr(do), fr(xi.a))
	case xop(FFract):
		kFFract(fr(do), fr(xi.a))
	case xop(FSqrt):
		kFSqrt(fr(do), fr(xi.a))
	case xop(FInvSqrt):
		kFInvSqrt(fr(do), fr(xi.a))
	case xop(FSign), xop(FCeil), xop(FTrunc), xop(FRound), xop(FRoundEven), xop(FTan), xop(FAsin), xop(FAcos), xop(FAtan),
		xop(FSinh), xop(FCosh), xop(FTanh), xop(FAsinh), xop(FAcosh), xop(FAtanh):
		op := Op(xi.op)
		d, a := fr(do), fr(xi.a)
		a = a[:len(d)]
		for i := range d {
			d[i] = unaryF(op, a[i])
		}

	// ---- float ternary
	case xop(FMad):
		kFMadVVV(fr(do), fr(xi.a), fr(xi.b), fr(xi.c))
	case xop(FClamp):
		kFClampVVV(fr(do), fr(xi.a), fr(xi.b), fr(xi.c))
	case xop(FMix):
		kFMixVVV(fr(do), fr(xi.a), fr(xi.b), fr(xi.c))
	case xop(FSmoothstep):
		d, a, b, c := fr(do), fr(xi.a), fr(xi.b), fr(xi.c)
		a, b, c = a[:len(d)], b[:len(d)], c[:len(d)]
		for i := range d {
			d[i] = fsmoothG(a[i], b[i], c[i])
		}

	// ---- derivatives
	case xop(FDdx), xop(FDdy), xop(FFwidth):
		m.derivRow(Op(xi.op), fr(do), fr(xi.a))

	// ---- float comparisons
	case xop(FEq):
		kFEqVV(ir(do), fr(xi.a), fr(xi.b))
	case xop(FNe):
		kFNeVV(ir(do), fr(xi.a), fr(xi.b))
	case xop(FLt):
		kFLtVV(ir(do), fr(xi.a), fr(xi.b))
	case xop(FLe):
		kFLeVV(ir(do), fr(xi.a), fr(xi.b))
	case xop(FGt):
		kFGtVV(ir(do), fr(xi.a), fr(xi.b))
	case xop(FGe):
		kFGeVV(ir(do), fr(xi.a), fr(xi.b))
	case xop(FIsNan):
		d, a := ir(do), fr(xi.a)
		a = a[:len(d)]
		for i := range d {
			d[i] = b2i(a[i] != a[i])
		}
	case xop(FIsInf):
		d, a := ir(do), fr(xi.a)
		a = a[:len(d)]
		for i := range d {
			d[i] = b2i(isInf32(a[i]))
		}

	// ---- integer
	case xop(IAdd):
		kIAddVV(ir(do), ir(xi.a), ir(xi.b))
	case xop(ISub):
		kISubVV(ir(do), ir(xi.a), ir(xi.b))
	case xop(IMul):
		kIMulVV(ir(do), ir(xi.a), ir(xi.b))
	case xop(IAnd):
		kIAndVV(ir(do), ir(xi.a), ir(xi.b))
	case xop(IOr):
		kIOrVV(ir(do), ir(xi.a), ir(xi.b))
	case xop(IXor):
		kIXorVV(ir(do), ir(xi.a), ir(xi.b))
	case xop(IShl):
		kIShlVV(ir(do), ir(xi.a), ir(xi.b))
	case xop(IShr):
		kIShrVV(ir(do), ir(xi.a), ir(xi.b))
	case xop(UShr):
		kIUShrVV(ir(do), ir(xi.a), ir(xi.b))
	case xop(IEq):
		kIEqVV(ir(do), ir(xi.a), ir(xi.b))
	case xop(INe):
		kINeVV(ir(do), ir(xi.a), ir(xi.b))
	case xop(ILt):
		kILtVV(ir(do), ir(xi.a), ir(xi.b))
	case xop(ILe):
		kILeVV(ir(do), ir(xi.a), ir(xi.b))
	case xop(IGt):
		kIGtVV(ir(do), ir(xi.a), ir(xi.b))
	case xop(IGe):
		kIGeVV(ir(do), ir(xi.a), ir(xi.b))
	case xop(IDiv), xop(UDiv), xop(IMod), xop(UMod), xop(IMin), xop(IMax),
		xop(UMin), xop(UMax), xop(ULt), xop(ULe), xop(UGt), xop(UGe):
		intRow(Op(xi.op), ir(do), ir(xi.a), ir(xi.b))
	case xop(INeg), xop(IAbs), xop(ISign), xop(INot), xop(BNot):
		op := Op(xi.op)
		d, a := ir(do), ir(xi.a)
		a = a[:len(d)]
		for i := range d {
			d[i] = unaryI(op, a[i])
		}
	case xop(IClamp):
		d, a, b, c := ir(do), ir(xi.a), ir(xi.b), ir(xi.c)
		a, b, c = a[:len(d)], b[:len(d)], c[:len(d)]
		for i := range d {
			d[i] = min(max(a[i], b[i]), c[i])
		}
	case xop(UClamp):
		d, a, b, c := ir(do), ir(xi.a), ir(xi.b), ir(xi.c)
		a, b, c = a[:len(d)], b[:len(d)], c[:len(d)]
		for i := range d {
			d[i] = int32(min(max(uint32(a[i]), uint32(b[i])), uint32(c[i])))
		}

	// ---- conversions
	case xop(IToF):
		kIToF(fr(do), ir(xi.a))
	case xop(UToF):
		kUToF(fr(do), ir(xi.a))
	case xop(FToI):
		kFToI(ir(do), fr(xi.a))
	case xop(FToU):
		d, a := ir(do), fr(xi.a)
		a = a[:len(d)]
		for i := range d {
			d[i] = ftouG(a[i])
		}
	case xop(FBits):
		d, a := ir(do), fr(xi.a)
		a = a[:len(d)]
		for i := range d {
			d[i] = int32(math.Float32bits(a[i]))
		}
	case xop(BitsF):
		d, a := fr(do), ir(xi.a)
		a = a[:len(d)]
		for i := range d {
			d[i] = math.Float32frombits(uint32(a[i]))
		}
	case xop(PackSnorm2x16), xop(PackUnorm2x16), xop(PackHalf2x16):
		op := Op(xi.op)
		d, a, b := ir(do), fr(xi.a), fr(xi.b)
		a, b = a[:len(d)], b[:len(d)]
		for i := range d {
			d[i] = int32(evalPure(op, math.Float32bits(a[i]), math.Float32bits(b[i]), 0, 0))
		}
	case xop(UnpackSnorm2x16), xop(UnpackUnorm2x16), xop(UnpackHalf2x16):
		op := Op(xi.op)
		d, a := fr(do), ir(xi.a)
		a = a[:len(d)]
		for i := range d {
			d[i] = math.Float32frombits(evalPure(op, uint32(a[i]), 0, 0, xi.imm))
		}

	// ---- memory
	case xop(FLoadA):
		d, idx := fr(do), ir(xi.a)
		idx = idx[:len(d)]
		base, ln := int(xi.imm), xi.imm2
		vf := m.vf
		for i := range d {
			d[i] = vf[base+int(clampIdx(idx[i], ln))*MaxLanes+i]
		}
	case xop(ILoadA):
		d, idx := ir(do), ir(xi.a)
		idx = idx[:len(d)]
		base, ln := int(xi.imm), xi.imm2
		vi := m.vi
		for i := range d {
			d[i] = vi[base+int(clampIdx(idx[i], ln))*MaxLanes+i]
		}
	case xop(FLoadU):
		v := math.Float32frombits(m.uword(xi.imm))
		d := fr(do)
		for i := range d {
			d[i] = v
		}
	case xop(ILoadU):
		v := int32(m.uword(xi.imm))
		d := ir(do)
		for i := range d {
			d[i] = v
		}
	case xop(FLoadUX):
		d, idx := fr(do), ir(xi.a)
		idx = idx[:len(d)]
		for i := range d {
			d[i] = math.Float32frombits(m.uword(xi.imm + clampIdx(idx[i], xi.imm2)))
		}
	case xop(ILoadUX):
		d, idx := ir(do), ir(xi.a)
		idx = idx[:len(d)]
		for i := range d {
			d[i] = int32(m.uword(xi.imm + clampIdx(idx[i], xi.imm2)))
		}
	case xop(FLoadB), xop(ILoadB):
		var off []int32
		if xi.a >= 0 {
			off = ir(xi.a)
		}
		for i := int32(0); i < nl; i++ {
			o := int64(xi.imm2)
			if off != nil {
				o += int64(off[i])
			}
			v := m.blockWord(xi.imm, o)
			if xi.op == xop(FLoadB) {
				m.vf[do+i] = math.Float32frombits(v)
			} else {
				m.vi[do+i] = int32(v)
			}
		}
	}
}
