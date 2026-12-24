package sir

import "math"

// Fast deterministic pow, exp2, exp, log2 and log for float32 operands.
//
// The results are computed in float64 with range-reduced polynomial
// kernels and rounded once to float32. The kernels' float64 error (about
// 1e-14 relative) is far below a float32 ulp (6e-8), so the result is the
// correctly rounded one except when the exact value lies within about
// 1e-11 (relative) of a float32 rounding boundary. There it may differ
// from float32(math.Pow(...)) by 1 ulp (rare: see TestPowAccuracy). Every
// product is explicitly rounded (float64(...)) so no FMA fusion can occur,
// and no assembly is used: the results are identical on every
// architecture and every run. Special operands (zero, negative, infinite,
// NaN) use the math package, so their results match math.Pow and friends.

const (
	ln2Const   = 0.693147180559945309417232121458176568075500134360255254120680009
	log2eConst = 1.442695040888963407359924681001892137426645954152985934135449407
)

// exp2 Taylor coefficients ln2^k / k! (exact constant arithmetic, rounded
// once to float64).
const (
	e2c1 = ln2Const
	e2c2 = e2c1 * ln2Const / 2
	e2c3 = e2c2 * ln2Const / 3
	e2c4 = e2c3 * ln2Const / 4
	e2c5 = e2c4 * ln2Const / 5
)

// exp2Tab[j] = 2^(j/64), from 40-digit decimal values rounded once by
// the compiler.
var exp2Tab = [64]float64{
	1.0000000000000000000000000000000000000000, // 2^(0/64)
	1.0108892860517004600204097905618605243881, // 2^(1/64)
	1.0218971486541166782344801347832994397821, // 2^(2/64)
	1.0330248790212284225001082839704609180865, // 2^(3/64)
	1.0442737824274138403219664787399290087846, // 2^(4/64)
	1.0556451783605571588083413251529386521599, // 2^(5/64)
	1.0671404006768236181695211209928091626069, // 2^(6/64)
	1.0787607977571197937406800374384829584909, // 2^(7/64)
	1.0905077326652576592070106557607079789927, // 2^(8/64)
	1.1023825833078409435564142094256468575111, // 2^(9/64)
	1.1143867425958925363088129569196030678005, // 2^(10/64)
	1.1265216186082418997947986437870347776337, // 2^(11/64)
	1.1387886347566916537038302838415112547202, // 2^(12/64)
	1.1511892299529827058177596352019825361201, // 2^(13/64)
	1.1637248587775775138135735990921853123431, // 2^(14/64)
	1.1763969916502812762846457284838486410530, // 2^(15/64)
	1.1892071150027210667174999705604759152930, // 2^(16/64)
	1.2021567314527031420963969574977658760005, // 2^(17/64)
	1.2152473599804688781165202513387984576238, // 2^(18/64)
	1.2284805361068700056940089577927818403626, // 2^(19/64)
	1.2418578120734840485936774687265956055110, // 2^(20/64)
	1.2553807570246910895793906574423011945979, // 2^(21/64)
	1.2690509571917332225544190810323380047153, // 2^(22/64)
	1.2828700160787782807266697810215140511108, // 2^(23/64)
	1.2968395546510096659337541177924511598353, // 2^(24/64)
	1.3109612115247643419229917863307558493658, // 2^(25/64)
	1.3252366431597412946295370954987216741131, // 2^(26/64)
	1.3396675240533030053600306697243525760231, // 2^(27/64)
	1.3542555469368927282980147401407028043433, // 2^(28/64)
	1.3690024229745906119296011329821928321674, // 2^(29/64)
	1.3839098819638319548726595272651928180023, // 2^(30/64)
	1.3989796725383111402095281367151949692060, // 2^(31/64)
	1.4142135623730950488016887242096980785697, // 2^(32/64)
	1.4296133383919700112350657782751399060872, // 2^(33/64)
	1.4451808069770466200370062414716709056784, // 2^(34/64)
	1.4609177941806469886513028903106215331542, // 2^(35/64)
	1.4768261459394993113869074803740499239236, // 2^(36/64)
	1.4929077282912648492006435314866735416745, // 2^(37/64)
	1.5091644275934227397660195510331935314197, // 2^(38/64)
	1.5255981507445383068512536895169409546095, // 2^(39/64)
	1.5422108254079408236122918620907348413068, // 2^(40/64)
	1.5590044002378369670337280894748578814914, // 2^(41/64)
	1.5759808451078864864552701601819050089056, // 2^(42/64)
	1.5931421513422668979372486431190687358684, // 2^(43/64)
	1.6104903319492543081795206673574005834594, // 2^(44/64)
	1.6280274218573477668482185220140146772288, // 2^(45/64)
	1.6457554781539648445187567247258224456673, // 2^(46/64)
	1.6636765803267364350463364569763904452741, // 2^(47/64)
	1.6817928305074290860622509524664297900801, // 2^(48/64)
	1.7001063537185234695013625734975023350887, // 2^(49/64)
	1.7186192981224779156293443764563125045162, // 2^(50/64)
	1.7373338352737062489942020818721667602488, // 2^(51/64)
	1.7562521603732994831121606193753132212943, // 2^(52/64)
	1.7753764925265212525505592001993232077588, // 2^(53/64)
	1.7947090750031071864277032421277818143544, // 2^(54/64)
	1.8142521755003987562498346003623403424659, // 2^(55/64)
	1.8340080864093424634870831895882888560773, // 2^(56/64)
	1.8539791250833855683924530703376966395216, // 2^(57/64)
	1.8741676341102999013299989499544465344394, // 2^(58/64)
	1.8945759815869656413402186534269246147525, // 2^(59/64)
	1.9152065613971472938726112702958308878503, // 2^(60/64)
	1.9360617934922944505980559045666915248364, // 2^(61/64)
	1.9571441241754002690183222516268714911902, // 2^(62/64)
	1.9784560263879509682582499181311673355493, // 2^(63/64)
}

// exp2 range reduction: adding exp2Shifter (1.5 * 2^46, whose ulp is
// 1/64) rounds t to the nearest multiple of 1/64 (ties to even).
const (
	exp2Shifter     = 0x1.8p46
	exp2ShifterBits = 0x42D8000000000000
)

// exp2k returns 2^t for a float64 t (not NaN), saturating to +Inf above
// 130 and 0 below -160 (beyond the float32 range either way). t = n + j/64
// + f with |f| <= 1/128: 2^t = 2^n * exp2Tab[j] * 2^f, with 2^f by its
// Taylor series to degree 5 (truncation error < 1e-16), evaluated in
// Estrin form.
func exp2k(t float64) float64 {
	if t > 130 {
		return math.Inf(1)
	}
	if t < -160 {
		return 0
	}
	return exp2Core(t)
}

// log2 series coefficients: log2(m) = (2/ln2) * s * sum s^(2k)/(2k+1),
// s = (m-1)/(m+1).
const (
	l2k  = 2 / ln2Const
	l2c1 = 1.0 / 3
	l2c2 = 1.0 / 5
	l2c3 = 1.0 / 7
	l2c4 = 1.0 / 9
	l2c5 = 1.0 / 11
	l2c6 = 1.0 / 13
	l2c7 = 1.0 / 15
	l2c8 = 1.0 / 17
	l2c9 = 1.0 / 19

	mantMask  = 1<<52 - 1
	sqrt2Mant = 0x6A09E667F3BCD // mantissa bits of float64(Sqrt2)
)

// log2k returns log2(x) for a positive, finite, normal float64 x (every
// positive finite float32 is one). x = 2^e * m with m in (sqrt(1/2),
// sqrt(2)] (chosen without branches); |s| < 0.172, series to s^19
// (truncation error < 1e-15) in Estrin form.
func log2k(x float64) float64 { return log2Core(x) }

// powFast is pow for x > 0 finite and y finite.
func powFast(x, y float64) float32 {
	return float32(exp2k(float64(y * log2k(x))))
}

// fpowG is GLSL pow, shared by every evaluator. Integer exponents up to
// 64 in magnitude use repeated squaring in float64, y == 0.5 uses sqrt
// (both correctly rounded); other finite exponents of a positive finite
// base use the fast kernels; the remaining special operands use math.Pow.
func fpowG(a, b float32) float32 {
	if b >= -64 && b <= 64 {
		if n := int32(b); float32(n) == b {
			return powInt(a, n)
		}
		if b == 0.5 && a > 0 {
			return float32(math.Sqrt(float64(a)))
		}
		if a > 0 && a <= math.MaxFloat32 {
			return powFast(float64(a), float64(b))
		}
	} else if a > 0 && a <= math.MaxFloat32 && b-b == 0 {
		return powFast(float64(a), float64(b))
	}
	return float32(math.Pow(float64(a), float64(b)))
}

// powInt is a^n by repeated squaring in float64 (|n| <= 64).
func powInt(a float32, n int32) float32 {
	neg := n < 0
	if neg {
		n = -n
	}
	x, r := float64(a), 1.0
	for n > 0 {
		if n&1 != 0 {
			r *= x
		}
		x *= x
		n >>= 1
	}
	if neg {
		r = 1 / r
	}
	return float32(r)
}

func fexp2G(x float32) float32 {
	if x != x {
		return x
	}
	return float32(exp2k(float64(x)))
}

func fexpG(x float32) float32 {
	if x != x {
		return x
	}
	return float32(exp2k(float64(float64(x) * log2eConst)))
}

func flog2G(x float32) float32 {
	if x > 0 && x <= math.MaxFloat32 {
		return float32(log2k(float64(x)))
	}
	return float32(math.Log2(float64(x)))
}

func flogG(x float32) float32 {
	if x > 0 && x <= math.MaxFloat32 {
		return float32(float64(log2k(float64(x)) * ln2Const))
	}
	return float32(math.Log(float64(x)))
}

// kFPowVS is pow with a lane-invariant exponent: the exponent is
// classified once per row. It must match fpowG lane by lane.
func kFPowVS(d, a []float32, y float32) {
	a = a[:len(d)]
	if n := int32(y); float32(n) == y && y >= -64 && y <= 64 {
		for i := range d {
			d[i] = powInt(a[i], n)
		}
		return
	}
	if y-y != 0 || y == 0.5 { // NaN/Inf exponent, or sqrt: rare, per lane
		for i := range d {
			d[i] = fpowG(a[i], y)
		}
		return
	}
	// General exponent: 4 interleaved lanes at a time. Special bases (0,
	// negative, Inf, NaN) are replaced by 1 for the 4-lane core and patched
	// afterwards; a group with an out-of-range result goes lane by lane.
	// d may alias a: the inputs are copied first.
	yf := float64(y)
	for len(d) >= 4 && len(a) >= 4 {
		dd := (*[4]float32)(d)
		orig := *(*[4]float32)(a)
		xs, special := orig, false
		for i, x := range xs {
			if !powBase(x) {
				xs[i], special = 1, true
			}
		}
		if pow4(dd, &xs, yf) {
			if special {
				for i, x := range orig {
					if !powBase(x) {
						dd[i] = fpowG(x, y)
					}
				}
			}
		} else {
			for i, x := range orig {
				dd[i] = fpowG(x, y)
			}
		}
		d, a = d[4:], a[4:]
	}
	for i := range d {
		d[i] = fpowG(a[i], y)
	}
}

// powBase reports whether x takes the fast pow path (positive, finite).
func powBase(x float32) bool { return x > 0 && x <= math.MaxFloat32 }
