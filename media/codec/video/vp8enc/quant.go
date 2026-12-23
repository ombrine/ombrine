package vp8enc

// Quantisation. The step sizes are the decoder's dequantisation factors
// (decoder setupDequant: libvpx vp8cx_init_de_quantizer); the dead zone,
// rounding and zero-run boost follow libvpx vp8cx_init_quantizer and
// vp8_regular_quantize_b.

// Block kinds.
const (
	qY1 = 0
	qY2 = 1
	qUV = 2
)

// maxLevel bounds coded levels (libvpx DCT_MAX_VALUE).
const maxLevel = 2047

type blockQuant struct {
	step  [2]int32  // dequantisation factor [dc, ac]
	zbin  [2]int32  // dead zone
	round [2]int32  // rounding added before the division
	iq    [2]uint32 // (1<<17)/step, rounded up
	boost [16]int32 // zero-run dead zone boost (per run length)
}

// quantizer holds the factors of one quantizer index.
type quantizer struct {
	qi int
	b  [3]blockQuant
}

var zbinBoost = [16]int32{0, 0, 8, 10, 12, 14, 16, 20, 24, 28, 32, 36, 40, 44, 44, 44}

func clampQ(i int) int { return max(0, min(127, i)) }

// quantizers[qi] are computed once (all deltas zero).
var quantizers [128]quantizer

func init() {
	for qi := range quantizers {
		q := &quantizers[qi]
		q.qi = qi
		var steps [3][2]int32
		steps[qY1] = [2]int32{dcQLookup[qi], acQLookup[qi]}
		y2ac := acQLookup[qi] * 101581 >> 16
		if y2ac < 8 {
			y2ac = 8
		}
		steps[qY2] = [2]int32{dcQLookup[qi] * 2, y2ac}
		uvdc := dcQLookup[qi]
		if uvdc > 132 {
			uvdc = 132
		}
		steps[qUV] = [2]int32{uvdc, acQLookup[qi]}
		zf := int32(80)
		if qi < 48 {
			zf = 84
		}
		for k := 0; k < 3; k++ {
			b := &q.b[k]
			for i := 0; i < 2; i++ {
				s := steps[k][i]
				b.step[i] = s
				b.zbin[i] = (s*zf + 64) >> 7
				b.round[i] = (s * 48) >> 7
				b.iq[i] = uint32((1<<17 + s - 1) / s)
			}
			for i := range b.boost {
				b.boost[i] = (b.step[1] * zbinBoost[i]) >> 7
			}
		}
	}
}

// quantizeBlock quantises the transform coefficients coef (natural
// order) from zigzag position first. It writes the levels (natural order)
// to lv and the dequantised values the decoder will see to dq, and
// returns the zigzag position after the last non-zero level (0 when the
// block is empty from first on) and whether an AC level is non-zero.
func quantizeBlock(coef *[16]int16, b *blockQuant, first int, lv, dq *[16]int16) (eob int, hasAC bool) {
	*lv = [16]int16{}
	*dq = [16]int16{}
	run := 0
	for i := first; i < 16; i++ {
		rc := zigzag[i]
		k := 1
		if rc == 0 {
			k = 0
		}
		x := int32(coef[rc])
		a := abs(x)
		z := b.zbin[k] + b.boost[min(run, 15)]
		if a < z {
			run++
			continue
		}
		l := int32((uint32(a+b.round[k]) * b.iq[k]) >> 17)
		if l == 0 {
			run++
			continue
		}
		if l > maxLevel {
			l = maxLevel
		}
		if x < 0 {
			l = -l
		}
		lv[rc] = int16(l)
		dq[rc] = int16(l * b.step[k])
		eob = i + 1
		if rc != 0 {
			hasAC = true
		}
		run = 0
	}
	return eob, hasAC
}
