package js

import (
	"math"
	"math/big"
	"math/bits"
	"strconv"
	"strings"
)

// numberToString implements Number::toString(x) with radix 10.
func numberToString(x float64) string {
	if x != x {
		return "NaN"
	}
	if x == 0 {
		return "0"
	}
	if math.IsInf(x, 1) {
		return "Infinity"
	}
	if math.IsInf(x, -1) {
		return "-Infinity"
	}
	if x == math.Trunc(x) && math.Abs(x) < 1e15 {
		return strconv.FormatInt(int64(x), 10)
	}
	neg := x < 0
	if neg {
		x = -x
	}
	// shortest round-trip digits: d[.dddd]e±XX
	var ebuf [32]byte
	eb := strconv.AppendFloat(ebuf[:0], x, 'e', -1, 64)
	ei := 0
	for ei < len(eb) && eb[ei] != 'e' {
		ei++
	}
	var dbuf [24]byte
	k := 0
	for i := 0; i < ei; i++ {
		if eb[i] != '.' {
			dbuf[k] = eb[i]
			k++
		}
	}
	digits := dbuf[:k]
	exp := parseSmallExp(eb[ei+1:])
	n := exp + 1 // value = 0.digits * 10^n
	var out [40]byte
	b := out[:0]
	if neg {
		b = append(b, '-')
	}
	switch {
	case k <= n && n <= 21:
		b = append(b, digits...)
		for i := 0; i < n-k; i++ {
			b = append(b, '0')
		}
	case 0 < n && n <= 21:
		b = append(b, digits[:n]...)
		b = append(b, '.')
		b = append(b, digits[n:]...)
	case -6 < n && n <= 0:
		b = append(b, '0', '.')
		for i := 0; i < -n; i++ {
			b = append(b, '0')
		}
		b = append(b, digits...)
	default:
		b = append(b, digits[0])
		if k > 1 {
			b = append(b, '.')
			b = append(b, digits[1:]...)
		}
		b = append(b, 'e')
		if n-1 >= 0 {
			b = append(b, '+')
		}
		b = strconv.AppendInt(b, int64(n-1), 10)
	}
	return string(b)
}

func parseSmallExp(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	neg := false
	i := 0
	if b[0] == '-' {
		neg = true
		i = 1
	} else if b[0] == '+' {
		i = 1
	}
	v := 0
	for ; i < len(b); i++ {
		v = v*10 + int(b[i]-'0')
	}
	if neg {
		return -v
	}
	return v
}

// numberToStringRadix implements Number.prototype.toString(radix) for radix != 10.
func numberToStringRadix(x float64, radix int) string {
	if x != x {
		return "NaN"
	}
	if math.IsInf(x, 1) {
		return "Infinity"
	}
	if math.IsInf(x, -1) {
		return "-Infinity"
	}
	if x == 0 {
		return "0"
	}
	neg := x < 0
	if neg {
		x = -x
	}
	const chars = "0123456789abcdefghijklmnopqrstuvwxyz"
	intPart := math.Floor(x)
	frac := x - intPart
	var intBuf [64]byte
	intDigits := intBuf[:0]
	if intPart < 1<<53 {
		n := uint64(intPart)
		if n == 0 {
			intDigits = append(intDigits, '0')
		}
		for n > 0 {
			intDigits = append(intDigits, chars[n%uint64(radix)])
			n /= uint64(radix)
		}
	} else {
		// V8's DoubleToRadixCString: digits below the double's precision
		// are emitted as zeros.
		integer := intPart
		r := float64(radix)
		for integer/r >= 1<<53 {
			integer /= r
			intDigits = append(intDigits, '0')
		}
		for {
			rem := math.Mod(integer, r)
			intDigits = append(intDigits, chars[int(rem)])
			integer = (integer - rem) / r
			if integer <= 0 {
				break
			}
		}
	}
	for i, j := 0, len(intDigits)-1; i < j; i, j = i+1, j-1 {
		intDigits[i], intDigits[j] = intDigits[j], intDigits[i]
	}
	var outBuf [128]byte
	out := outBuf[:0]
	if neg {
		out = append(out, '-')
	}
	out = append(out, intDigits...)
	if frac > 0 {
		out = append(out, '.')
		// V8-style: emit digits until the remaining value is below precision
		delta := 0.5 * (math.Nextafter(x, math.Inf(1)) - x)
		delta = math.Max(math.Nextafter(0, 1), delta)
		if frac >= delta {
			fracStart := len(out)
			for {
				// The float64 conversions round each product, so the
				// compiler cannot fuse it with the subtraction and
				// addition below (arm64, ppc64 and s390x have FMA).
				frac = float64(frac * float64(radix))
				delta = float64(delta * float64(radix))
				d := int(math.Floor(frac))
				out = append(out, chars[d])
				frac -= float64(d)
				if frac > 0.5 || (frac == 0.5 && d&1 == 1) {
					if frac+delta > 1 {
						// round up
						for {
							i := len(out) - 1
							if i < fracStart {
								break
							}
							c := strings.IndexByte(chars, out[i])
							if c+1 < radix {
								out[i] = chars[c+1]
								break
							}
							out = out[:i]
						}
						break
					}
				}
				if frac < delta || len(out)-fracStart > 1100 {
					break
				}
			}
		}
	}
	return string(out)
}

func isJSWhitespace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xA0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

func trimJSSpace(s string) string {
	return strings.TrimFunc(s, isJSWhitespace)
}

// stringToNumber implements ToNumber applied to a string (Go UTF-8/WTF-8).
func stringToNumber(s string) float64 {
	s = trimJSSpace(s)
	if s == "" {
		return 0
	}
	if len(s) > 2 && s[0] == '0' {
		base := 0
		switch s[1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 0 {
			return parseIntDigits(s[2:], base, true)
		}
	}
	switch s {
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	if !isStrDecimal(s) {
		return math.NaN()
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
			return f
		}
		return math.NaN()
	}
	return f
}

// isStrDecimal validates StrDecimalLiteral (without Infinity).
func isStrDecimal(s string) bool {
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	digits := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
		digits++
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
			digits++
		}
	}
	if digits == 0 {
		return false
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		ed := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
			ed++
		}
		if ed == 0 {
			return false
		}
	}
	return i == len(s)
}

// parseIntDigits parses digits in base; if strict, any invalid char yields NaN,
// otherwise parsing stops at the first invalid char.
func parseIntDigits(s string, base int, strict bool) float64 {
	end := 0
	for end < len(s) {
		d := digitVal(s[end])
		if d < 0 || d >= base {
			break
		}
		end++
	}
	if end == 0 || (strict && end != len(s)) {
		return math.NaN()
	}
	s = s[:end]
	if base == 10 {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
				return f
			}
		}
		return f
	}
	if len(s) <= 10 {
		v, _ := strconv.ParseUint(s, base, 64)
		return float64(v)
	}
	// Anything with more than 1100 significant bits overflows a float64;
	// do not hand unbounded digit strings to big.Int (its conversion is
	// quadratic for radices that are not powers of two).
	if sig := strings.TrimLeft(s, "0"); len(sig) > 1100 {
		return math.Inf(1)
	} else if sig == "" {
		return 0
	}
	bi, ok := new(big.Int).SetString(s, base)
	if !ok {
		return math.NaN()
	}
	if base&(base-1) == 0 {
		f, _ := new(big.Float).SetInt(bi).Float64()
		return f
	}
	f, _ := new(big.Float).SetInt(bi).Float64()
	return f
}

func digitVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'z':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'Z':
		return int(c-'A') + 10
	}
	return 99
}

// toInt32 implements ToInt32 on a float.
func toInt32(f float64) int32 {
	if f >= -2147483648 && f <= 2147483647 {
		return int32(f)
	}
	return int32(toUint32Slow(f))
}

// toUint32 implements ToUint32 on a float.
func toUint32(f float64) uint32 {
	if f >= 0 && f <= 4294967295 {
		return uint32(f)
	}
	return toUint32Slow(f)
}

func toUint32Slow(f float64) uint32 {
	if f > -9.2e18 && f < 9.2e18 {
		// int64(f) is exact (truncated toward zero), and its low 32 bits
		// are the result modulo 2^32
		return uint32(int64(f))
	}
	if f != f || math.IsInf(f, 0) {
		return 0
	}
	f = math.Trunc(f)
	f = math.Mod(f, 4294967296)
	if f < 0 {
		f += 4294967296
	}
	return uint32(f)
}

func toUint16f(f float64) uint16 { return uint16(toUint32(f)) }

// toIntegerOrInfinity on a float.
func toIntegerOrInfinity(f float64) float64 {
	if f != f {
		return 0
	}
	if math.IsInf(f, 0) {
		return f
	}
	t := math.Trunc(f)
	if t == 0 {
		return 0
	}
	return t
}

// numberToFixed etc. helpers

// pow5Table holds 5^0 .. 5^22 (all powers of 5 that fit in a 53-bit
// float64 significand; 5^23 > 2^53).
var pow5Table = [23]uint64{
	1,
	5,
	25,
	125,
	625,
	3125,
	15625,
	78125,
	390625,
	1953125,
	9765625,
	48828125,
	244140625,
	1220703125,
	6103515625,
	30517578125,
	152587890625,
	762939453125,
	3814697265625,
	19073486328125,
	95367431640625,
	476837158203125,
	2384185791015625,
}

// floatParts decomposes a finite positive float64 x into an odd integer m
// and binary exponent e such that x = m * 2^e.
func floatParts(x float64) (m uint64, e int) {
	b := math.Float64bits(x)
	exp := int((b >> 52) & 0x7ff)
	frac := b & ((1 << 52) - 1)
	if exp == 0 {
		m = frac
		e = -1074
	} else {
		m = (1 << 52) | frac
		e = exp - 1075
	}
	tz := bits.TrailingZeros64(m)
	m >>= uint(tz)
	e += tz
	return m, e
}

func formatFixed(x float64, digits int) string {
	if math.Abs(x) >= 1e21 {
		return numberToString(x)
	}
	return exactDecimal(x, digits)
}

// exactDecimal formats x (|x| < 1e21, 0 <= digits <= 100) with exactly
// `digits` fraction digits, rounding the exact binary value half away
// from zero (as required by Number.prototype.toFixed).
func exactDecimal(x float64, digits int) string {
	if x == 0 {
		if digits == 0 {
			return "0"
		}
		var buf [104]byte
		buf[0] = '0'
		buf[1] = '.'
		for i := 0; i < digits; i++ {
			buf[2+i] = '0'
		}
		return string(buf[:2+digits])
	}
	neg := x < 0
	if neg {
		x = -x
	}
	// strconv.AppendFloat computes exact decimal rounding using
	// round-half-to-even. With x = m * 2^e (m odd), x * 10^digits =
	// (m * 5^digits) * 2^(e + digits) is an exact halfway tie k + 0.5 iff
	// e + digits == -1; since 5^digits == 1 (mod 4), k is even iff m&3 == 1.
	// In that case round-half-to-even rounded down to an even last digit,
	// so incrementing the last digit matches round-half-away-from-zero
	// without ever carrying.
	var buf [128]byte
	out := buf[:0]
	if neg {
		out = append(out, '-')
	}
	out = strconv.AppendFloat(out, x, 'f', digits, 64)
	m, e := floatParts(x)
	if e+digits == -1 && m&3 == 1 {
		out[len(out)-1]++
	}
	return string(out)
}

// exactDigits returns `prec` significant decimal digits of x (x > 0,
// 1 <= prec <= 100) and the exponent e such that x ≈ d1.d2... × 10^e,
// rounding half away from zero on the exact binary value.
func exactDigits(x float64, prec int) (string, int) {
	var buf [128]byte
	b := strconv.AppendFloat(buf[:0], x, 'e', prec-1, 64)
	ei := 0
	for ei < len(b) && b[ei] != 'e' {
		ei++
	}
	exp := parseSmallExp(b[ei+1:])
	var digits []byte
	if prec > 1 {
		copy(b[1:prec], b[2:ei])
		digits = b[:prec]
	} else {
		digits = b[:1]
	}
	// Adjust exact halfway ties x * 10^p = k + 0.5 where k is even (the
	// only case where round-half-to-even differs from round-half-up, and
	// since it rounded down, exp is unchanged).
	p := prec - 1 - exp
	m, e := floatParts(x)
	if e+p == -1 && m&3 == 1 {
		if p >= 0 {
			digits[len(digits)-1]++
		} else if q := -p; q < len(pow5Table) && m%pow5Table[q] == 0 {
			digits[len(digits)-1]++
		}
	}
	return string(digits), exp
}

func absInt(i int) int {
	if i < 0 {
		return -i
	}
	return i
}
