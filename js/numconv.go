package js

import (
	"math"
	"math/big"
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
	// shortest round-trip digits
	e := strconv.FormatFloat(x, 'e', -1, 64) // d.ddddde±XX
	mant, expS, _ := strings.Cut(e, "e")
	digits := strings.Replace(mant, ".", "", 1)
	exp, _ := strconv.Atoi(expS)
	k := len(digits)
	n := exp + 1 // value = 0.digits * 10^n
	var sb strings.Builder
	if neg {
		sb.WriteByte('-')
	}
	switch {
	case k <= n && n <= 21:
		sb.WriteString(digits)
		for i := 0; i < n-k; i++ {
			sb.WriteByte('0')
		}
	case 0 < n && n <= 21:
		sb.WriteString(digits[:n])
		sb.WriteByte('.')
		sb.WriteString(digits[n:])
	case -6 < n && n <= 0:
		sb.WriteString("0.")
		for i := 0; i < -n; i++ {
			sb.WriteByte('0')
		}
		sb.WriteString(digits)
	default:
		sb.WriteByte(digits[0])
		if k > 1 {
			sb.WriteByte('.')
			sb.WriteString(digits[1:])
		}
		sb.WriteByte('e')
		if n-1 >= 0 {
			sb.WriteByte('+')
		}
		sb.WriteString(strconv.Itoa(n - 1))
	}
	return sb.String()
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
	var intDigits []byte
	if intPart < 1<<53 {
		n := uint64(intPart)
		if n == 0 {
			intDigits = []byte{'0'}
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
	var sb strings.Builder
	if neg {
		sb.WriteByte('-')
	}
	sb.Write(intDigits)
	if frac > 0 {
		sb.WriteByte('.')
		// V8-style: emit digits until the remaining value is below precision
		delta := 0.5 * (math.Nextafter(x, math.Inf(1)) - x)
		delta = math.Max(math.Nextafter(0, 1), delta)
		if frac >= delta {
			var fd []byte
			for {
				// The float64 conversions round each product, so the
				// compiler cannot fuse it with the subtraction and
				// addition below (arm64, ppc64 and s390x have FMA).
				frac = float64(frac * float64(radix))
				delta = float64(delta * float64(radix))
				d := int(math.Floor(frac))
				fd = append(fd, chars[d])
				frac -= float64(d)
				if frac > 0.5 || (frac == 0.5 && d&1 == 1) {
					if frac+delta > 1 {
						// round up
						for {
							i := len(fd) - 1
							if i < 0 {
								break
							}
							c := strings.IndexByte(chars, fd[i])
							if c+1 < radix {
								fd[i] = chars[c+1]
								break
							}
							fd = fd[:i]
						}
						break
					}
				}
				if frac < delta || len(fd) > 1100 {
					break
				}
			}
			sb.Write(fd)
		}
	}
	return sb.String()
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

func formatFixed(x float64, digits int) string {
	if math.Abs(x) >= 1e21 {
		return numberToString(x)
	}
	// use big.Float for exact decimal rounding (round-half-up on exact value)
	s := exactDecimal(x, digits)
	return s
}

// exactDecimal formats x with exactly `digits` fraction digits, rounding the
// exact binary value half-up (as required by toFixed).
func exactDecimal(x float64, digits int) string {
	neg := x < 0
	if neg {
		x = -x
	}
	bf := new(big.Float).SetPrec(2000).SetFloat64(x)
	// multiply by 10^digits, add 0.5, floor
	scale := new(big.Float).SetPrec(2000).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(digits)), nil))
	bf.Mul(bf, scale)
	bf.Add(bf, new(big.Float).SetFloat64(0.5))
	n, _ := bf.Int(nil)
	s := n.String()
	if digits > 0 {
		for len(s) <= digits {
			s = "0" + s
		}
		s = s[:len(s)-digits] + "." + s[len(s)-digits:]
	}
	if neg {
		s = "-" + s
	}
	return s
}

// exactDigits returns `prec` significant decimal digits of x (x > 0) and
// the exponent e such that x ≈ 0.d1d2... × 10^(e+1) i.e. d1.d2... × 10^e,
// rounding half-up on the exact value.
func exactDigits(x float64, prec int) (string, int) {
	bf := new(big.Float).SetPrec(4000).SetFloat64(x)
	// estimate the exponent (math.Log10 is far off for subnormals; the
	// correctly rounded 17-digit form is off by at most one)
	e := int(math.Floor(math.Log10(x)))
	if x < 0x1p-1022 {
		_, expS, _ := strings.Cut(strconv.FormatFloat(x, 'e', 16, 64), "e")
		e, _ = strconv.Atoi(expS)
	}
	for attempt := 0; attempt < 3; attempt++ {
		// scaled = x * 10^(prec-1-e)
		p := prec - 1 - e
		scaled := new(big.Float).SetPrec(4000).Set(bf)
		ten := new(big.Float).SetPrec(4000).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(absInt(p))), nil))
		if p >= 0 {
			scaled.Mul(scaled, ten)
		} else {
			scaled.Quo(scaled, ten)
		}
		trunc, _ := scaled.Int(nil)
		ts := trunc.String()
		if trunc.Sign() == 0 {
			ts = "" // fewer than prec digits ("0" has none)
		}
		if len(ts) != prec {
			// exponent estimate off by one
			if len(ts) > prec {
				e++
			} else {
				e--
			}
			continue
		}
		scaled.Add(scaled, new(big.Float).SetFloat64(0.5)) // ties round up
		n, _ := scaled.Int(nil)
		s := n.String()
		if len(s) > prec {
			// rounded up to the next power of ten
			return s[:prec], e + 1
		}
		return s, e
	}
	s := strconv.FormatFloat(x, 'e', prec-1, 64)
	mant, expS, _ := strings.Cut(s, "e")
	ee, _ := strconv.Atoi(expS)
	return strings.Replace(mant, ".", "", 1), ee
}

func absInt(i int) int {
	if i < 0 {
		return -i
	}
	return i
}
