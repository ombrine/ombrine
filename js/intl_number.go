package js

import (
	"math"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/feature/plural"
	"golang.org/x/text/language"
)

// Intl.NumberFormat and Intl.PluralRules.

// ---- exact decimal values ----

// intlNum is an Intl mathematical value: ±0.d × 10^e (d without leading or
// trailing zeros; empty d is zero), or NaN / ±Infinity.
type intlNum struct {
	neg, nan, inf bool
	d             []byte
	e             int
}

// maxIntlExp bounds exponents of string inputs: beyond it a value is
// formatted as Infinity or 0 (the output would be absurdly long).
const maxIntlExp = 100000

func (x intlNum) isZero() bool { return !x.nan && !x.inf && len(x.d) == 0 }

func floatToIntlNum(f float64) intlNum {
	switch {
	case math.IsNaN(f):
		return intlNum{nan: true}
	case math.IsInf(f, 0):
		return intlNum{inf: true, neg: f < 0}
	}
	x := intlNum{neg: math.Signbit(f)}
	if f == 0 {
		return x
	}
	s := strconv.FormatFloat(math.Abs(f), 'e', -1, 64) // d.ddde±XX
	ei := strings.IndexByte(s, 'e')
	exp, _ := strconv.Atoi(s[ei+1:])
	mant := strings.Replace(s[:ei], ".", "", 1)
	x.d = []byte(strings.TrimRight(mant, "0"))
	x.e = exp + 1
	return x
}

func bigToIntlNum(b *big.Int) intlNum {
	s := b.String()
	x := intlNum{}
	if strings.HasPrefix(s, "-") {
		x.neg = true
		s = s[1:]
	}
	if s == "0" {
		return x
	}
	x.e = len(s)
	x.d = []byte(strings.TrimRight(s, "0"))
	return x
}

// stringToIntlNum parses a StringNumericLiteral exactly.
func stringToIntlNum(s string) intlNum {
	s = strings.TrimFunc(s, isJSSpace)
	if s == "" {
		return intlNum{}
	}
	if len(s) > 2 && s[0] == '0' && strings.ContainsRune("xXoObB", rune(s[1])) {
		base := map[byte]int{'x': 16, 'X': 16, 'o': 8, 'O': 8, 'b': 2, 'B': 2}[s[1]]
		body := s[2:]
		if len(body) == 0 {
			return intlNum{nan: true}
		}
		// Validate every digit in O(len) and trim leading zeros before big.Int
		// so huge hex/oct/bin strings cannot trigger unbounded O(N^2) decimal conversion.
		firstNonZero := -1
		for i := 0; i < len(body); i++ {
			c := body[i]
			var d int
			switch {
			case c >= '0' && c <= '9':
				d = int(c - '0')
			case c >= 'a' && c <= 'f':
				d = int(c-'a') + 10
			case c >= 'A' && c <= 'F':
				d = int(c-'A') + 10
			default:
				return intlNum{nan: true}
			}
			if d >= base {
				return intlNum{nan: true}
			}
			if d != 0 && firstNonZero < 0 {
				firstNonZero = i
			}
		}
		if firstNonZero < 0 {
			return intlNum{}
		}
		sig := body[firstNonZero:]
		maxDigs := maxIntlExp * 3322 / 1000
		if base == 8 {
			maxDigs = maxIntlExp * 1108 / 1000
		} else if base == 16 {
			maxDigs = maxIntlExp * 831 / 1000
		}
		if len(sig) > maxDigs {
			return intlNum{inf: true}
		}
		b, ok := new(big.Int).SetString(sig, base)
		if !ok {
			return intlNum{nan: true}
		}
		return bigToIntlNum(b)
	}
	x := intlNum{}
	i := 0
	if s[0] == '+' || s[0] == '-' {
		x.neg = s[0] == '-'
		i++
	}
	if s[i:] == "Infinity" {
		x.inf = true
		return x
	}
	var digits []byte
	pointPos := -1
	nd := 0
	for ; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			digits = append(digits, c)
			nd++
		} else if c == '.' && pointPos < 0 {
			pointPos = len(digits)
		} else {
			break
		}
	}
	if nd == 0 {
		return intlNum{nan: true}
	}
	if pointPos < 0 {
		pointPos = len(digits)
	}
	exp := 0
	if i < len(s) {
		if s[i] != 'e' && s[i] != 'E' {
			return intlNum{nan: true}
		}
		i++
		eneg := false
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			eneg = s[i] == '-'
			i++
		}
		if i >= len(s) {
			return intlNum{nan: true}
		}
		for ; i < len(s); i++ {
			c := s[i]
			if c < '0' || c > '9' {
				return intlNum{nan: true}
			}
			if exp < 1e8 {
				exp = exp*10 + int(c-'0')
			}
		}
		if eneg {
			exp = -exp
		}
	}
	// strip leading zeros
	lead := 0
	for lead < len(digits) && digits[lead] == '0' {
		lead++
	}
	digits = digits[lead:]
	pointPos -= lead
	digits = []byte(strings.TrimRight(string(digits), "0"))
	if len(digits) == 0 {
		return x
	}
	x.d = digits
	x.e = pointPos + exp
	if x.e > maxIntlExp {
		x.inf = true
		x.d = nil
	} else if x.e < -maxIntlExp {
		x.d = nil
		x.e = 0
	}
	return x
}

func isJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

func (x intlNum) cmpAbs(y intlNum) int {
	if x.isZero() || y.isZero() {
		switch {
		case x.isZero() && y.isZero():
			return 0
		case x.isZero():
			return -1
		}
		return 1
	}
	if x.e != y.e {
		if x.e < y.e {
			return -1
		}
		return 1
	}
	return strings.Compare(string(x.d), string(y.d))
}

// cmp compares two finite or infinite non-NaN values.
func (x intlNum) cmp(y intlNum) int {
	sx, sy := x.sign(), y.sign()
	if sx != sy {
		if sx < sy {
			return -1
		}
		return 1
	}
	if x.inf || y.inf {
		if x.inf && y.inf {
			return 0
		}
		if x.inf {
			return sx
		}
		return -sy
	}
	return sx * x.cmpAbs(y)
}

func (x intlNum) sign() int {
	if x.isZero() {
		return 0
	}
	if x.neg {
		return -1
	}
	return 1
}

// round rounds x to a multiple of incr × 10^-p.
func (x intlNum) round(p, incr int, mode string) intlNum {
	if x.nan || x.inf || x.isZero() {
		return x
	}
	k := x.e + p // digits kept
	if incr <= 1 {
		if k >= len(x.d) {
			return x
		}
		var kept []byte
		var cmpHalf int // rest vs half a unit
		if k < 0 {
			cmpHalf = -1
		} else {
			kept = append([]byte(nil), x.d[:k]...)
			r := x.d[k]
			switch {
			case r > '5':
				cmpHalf = 1
			case r == '5' && len(x.d) > k+1:
				cmpHalf = 1
			case r == '5':
				cmpHalf = 0
			default:
				cmpHalf = -1
			}
		}
		odd := len(kept) > 0 && (kept[len(kept)-1]-'0')%2 == 1
		up := roundUp(mode, x.neg, cmpHalf, odd)
		r := intlNum{neg: x.neg}
		if !up {
			r.d = []byte(strings.TrimRight(string(kept), "0"))
			r.e = x.e
			if len(r.d) == 0 {
				r.e = 0
			}
			return r
		}
		if k <= 0 {
			r.d = []byte{'1'}
			r.e = -p + 1
			return r
		}
		i := len(kept) - 1
		for i >= 0 && kept[i] == '9' {
			kept[i] = '0'
			i--
		}
		r.e = x.e
		if i < 0 {
			kept = append([]byte{'1'}, kept...)
			r.e++
		} else {
			kept[i]++
		}
		r.d = []byte(strings.TrimRight(string(kept), "0"))
		return r
	}
	// rounding increment: N = integer part of x×10^p, r = N mod incr.
	// Every valid ECMAScript roundingIncrement divides 10000, so for large k
	// both r = N mod incr and parity of floor(N/incr) depend only on the
	// trailing 5 decimal digits of N — avoiding O(k^2) big.Int conversion.
	if k > 8 && 10000%incr == 0 {
		var rest []byte
		if k < len(x.d) {
			rest = x.d[k:]
		}
		// Read the last 5 decimal digits of N (digit positions k-5 .. k-1).
		tail5 := 0
		for pos := k - 5; pos < k; pos++ {
			d := 0
			if pos >= 0 && pos < len(x.d) {
				d = int(x.d[pos] - '0')
			}
			tail5 = tail5*10 + d
		}
		r := tail5 % incr
		if r == 0 && len(rest) == 0 {
			return x
		}
		var cmpHalf int
		h := incr - 2*r
		switch {
		case h < 0:
			cmpHalf = 1
		case h == 0:
			if len(rest) > 0 {
				cmpHalf = 1
			}
		case h == 1:
			if len(rest) == 0 {
				cmpHalf = -1
			} else {
				switch {
				case rest[0] > '5' || rest[0] == '5' && len(rest) > 1:
					cmpHalf = 1
				case rest[0] == '5':
					cmpHalf = 0
				default:
					cmpHalf = -1
				}
			}
		default:
			cmpHalf = -1
		}
		odd := ((tail5 / incr) & 1) == 1
		up := roundUp(mode, x.neg, cmpHalf, odd)
		// Compute delta to apply to the integer N: either -r (down) or +(incr-r) (up).
		// Only digits up to k are kept; materialize kept digits cleanly.
		keptLen := min(k, len(x.d))
		// If we need to modify trailing zero digits past len(x.d), delta is 0 because
		// k - len(x.d) >= 5 implies tail5 == 0 and r == 0 (already handled if rest empty).
		if k-len(x.d) >= 5 {
			// tail5 == 0, rest is empty (since k > len(x.d)), so r == 0 handled above!
			return x
		}
		kept := make([]byte, k)
		copy(kept, x.d[:keptLen])
		for i := keptLen; i < k; i++ {
			kept[i] = '0'
		}
		e := x.e
		if up {
			add := incr - r
			for i := k - 1; i >= 0 && add > 0; i-- {
				s := int(kept[i]-'0') + add
				kept[i] = byte('0' + s%10)
				add = s / 10
			}
			for add > 0 {
				kept = append([]byte{byte('0' + add%10)}, kept...)
				add /= 10
				e++
			}
		} else {
			sub := r
			for i := k - 1; i >= 0 && sub > 0; i-- {
				v := int(kept[i]-'0') - sub%10
				sub /= 10
				if v < 0 {
					v += 10
					sub++
				}
				kept[i] = byte('0' + v)
			}
			// Trim leading zeros if any.
			lz := 0
			for lz < len(kept) && kept[lz] == '0' {
				lz++
			}
			kept = kept[lz:]
			e -= lz
		}
		trimmed := strings.TrimRight(string(kept), "0")
		if trimmed == "" {
			return intlNum{neg: x.neg}
		}
		return intlNum{neg: x.neg, d: []byte(trimmed), e: e}
	}
	// rounding increment: N = integer part of x×10^p, r = N mod incr
	var n big.Int
	var rest []byte
	if k > 0 {
		digs := string(x.d)
		if k <= len(digs) {
			rest = x.d[k:]
			digs = digs[:k]
		} else {
			digs += strings.Repeat("0", k-len(digs))
		}
		n.SetString(digs, 10)
	} else {
		rest = x.d // value below 10^-p
	}
	var rm big.Int
	bi := big.NewInt(int64(incr))
	n.DivMod(&n, bi, &rm) // n = quotient
	r := int(rm.Int64())
	if r == 0 && len(rest) == 0 {
		return x
	}
	var cmpHalf int
	h := incr - 2*r
	switch {
	case h < 0:
		cmpHalf = 1
	case h == 0:
		if len(rest) > 0 {
			cmpHalf = 1
		}
	case h == 1:
		if len(rest) == 0 || k < 0 {
			cmpHalf = -1
		} else {
			switch {
			case rest[0] > '5' || rest[0] == '5' && len(rest) > 1:
				cmpHalf = 1
			case rest[0] == '5':
				cmpHalf = 0
			default:
				cmpHalf = -1
			}
		}
	default:
		cmpHalf = -1
	}
	q := new(big.Int).Set(&n)
	odd := q.Bit(0) == 1
	if roundUp(mode, x.neg, cmpHalf, odd) {
		q.Add(q, big.NewInt(1))
	}
	q.Mul(q, bi)
	res := bigToIntlNum(q)
	res.neg = x.neg
	if !res.isZero() {
		res.e -= p
	}
	return res
}

func roundUp(mode string, neg bool, cmpHalf int, odd bool) bool {
	switch mode {
	case "ceil":
		return !neg
	case "floor":
		return neg
	case "expand":
		return true
	case "trunc":
		return false
	}
	if cmpHalf != 0 {
		return cmpHalf > 0
	}
	switch mode {
	case "halfCeil":
		return !neg
	case "halfFloor":
		return neg
	case "halfTrunc":
		return false
	case "halfEven":
		return odd
	}
	return true // halfExpand
}

// digitStrings returns the integer and fraction digit strings of x.
func (x intlNum) digitStrings() (string, string) {
	if x.isZero() {
		return "0", ""
	}
	d := string(x.d)
	if x.e <= 0 {
		return "0", strings.Repeat("0", -x.e) + d
	}
	if x.e >= len(d) {
		return d + strings.Repeat("0", x.e-len(d)), ""
	}
	return d[:x.e], d[x.e:]
}

// ---- NumberFormat ----

const (
	rtFraction = iota
	rtSignificant
	rtMore
	rtLess
)

type numberFormat struct {
	locale, base, nu                                    string
	style, currency, currencyDisplay, currencySign      string
	unit, unitDisplay                                   string
	minInt, minFD, maxFD, minSD, maxSD                  int
	roundingType                                        int
	roundingIncrement                                   int
	roundingMode, roundingPriority, trailingZeroDisplay string
	notation, compactDisplay, useGrouping, signDisplay  string
	boundFormat                                         *Object
}

type nfPart struct {
	typ, val string
	src      string // formatRange source
}

var roundingIncrements = map[int]bool{1: true, 2: true, 5: true, 10: true, 20: true, 25: true, 50: true, 100: true, 200: true, 250: true, 500: true, 1000: true, 2000: true, 2500: true, 5000: true}

var roundingModes = []string{"ceil", "floor", "expand", "trunc", "halfCeil", "halfFloor", "halfExpand", "halfTrunc", "halfEven"}

// setDigitOptions implements SetNumberFormatDigitOptions.
func (rt *Runtime) setDigitOptions(nf *numberFormat, o *Object, mnfdDefault, mxfdDefault int, notation string) error {
	mnid, err := rt.getNumberOption(o, "minimumIntegerDigits", 1, 21, 1)
	if err != nil {
		return err
	}
	get := func(n string) (Value, error) { return o.get(rt, wkey(n), o.Value()) }
	mnfd, err := get("minimumFractionDigits")
	if err != nil {
		return err
	}
	mxfd, err := get("maximumFractionDigits")
	if err != nil {
		return err
	}
	mnsd, err := get("minimumSignificantDigits")
	if err != nil {
		return err
	}
	mxsd, err := get("maximumSignificantDigits")
	if err != nil {
		return err
	}
	nf.minInt = mnid
	inc, err := rt.getNumberOption(o, "roundingIncrement", 1, 5000, 1)
	if err != nil {
		return err
	}
	if !roundingIncrements[inc] {
		return rt.rangeError("roundingIncrement value is out of range.")
	}
	mode, err := rt.getStringOption(o, "roundingMode", roundingModes, "halfExpand")
	if err != nil {
		return err
	}
	prio, err := rt.getStringOption(o, "roundingPriority", []string{"auto", "morePrecision", "lessPrecision"}, "auto")
	if err != nil {
		return err
	}
	tzd, err := rt.getStringOption(o, "trailingZeroDisplay", []string{"auto", "stripIfInteger"}, "auto")
	if err != nil {
		return err
	}
	if inc != 1 {
		mxfdDefault = mnfdDefault
	}
	nf.roundingIncrement, nf.roundingMode, nf.trailingZeroDisplay = inc, mode, tzd
	hasSd := mnsd.kind != KindUndefined || mxsd.kind != KindUndefined
	hasFd := mnfd.kind != KindUndefined || mxfd.kind != KindUndefined
	needSd, needFd := true, true
	if prio == "auto" {
		needSd = hasSd
		if needSd || (!hasFd && notation == "compact") {
			needFd = false
		}
	}
	if needSd {
		if hasSd {
			a, err := rt.defaultNumberOption(mnsd, 1, 21, 1, "minimumSignificantDigits")
			if err != nil {
				return err
			}
			b, err := rt.defaultNumberOption(mxsd, a, 21, 21, "maximumSignificantDigits")
			if err != nil {
				return err
			}
			nf.minSD, nf.maxSD = a, b
		} else {
			nf.minSD, nf.maxSD = 1, 21
		}
	}
	if needFd {
		if hasFd {
			a, err := rt.defaultNumberOption(mnfd, 0, 100, -1, "minimumFractionDigits")
			if err != nil {
				return err
			}
			b, err := rt.defaultNumberOption(mxfd, 0, 100, -1, "maximumFractionDigits")
			if err != nil {
				return err
			}
			switch {
			case a < 0:
				a = min(mnfdDefault, b)
			case b < 0:
				b = max(mxfdDefault, a)
			case a > b:
				return rt.rangeError("maximumFractionDigits value is out of range.")
			}
			nf.minFD, nf.maxFD = a, b
		} else {
			nf.minFD, nf.maxFD = mnfdDefault, mxfdDefault
		}
	}
	switch {
	case !needSd && !needFd:
		nf.minFD, nf.maxFD, nf.minSD, nf.maxSD = 0, 0, 1, 2
		nf.roundingType = rtMore
		nf.roundingPriority = "morePrecision"
	case prio == "auto":
		if hasSd {
			nf.roundingType = rtSignificant
		} else {
			nf.roundingType = rtFraction
		}
		nf.roundingPriority = "auto"
	case prio == "morePrecision":
		nf.roundingType = rtMore
		nf.roundingPriority = prio
	default:
		nf.roundingType = rtLess
		nf.roundingPriority = prio
	}
	if inc != 1 {
		if nf.roundingType != rtFraction {
			return rt.typeError("roundingIncrement requires fraction digit rounding")
		}
		if nf.maxFD != nf.minFD {
			return rt.rangeError("maximumFractionDigits must equal minimumFractionDigits with roundingIncrement")
		}
	}
	return nil
}

func isWellFormedCurrency(s string) bool {
	if len(s) != 3 {
		return false
	}
	for i := 0; i < 3; i++ {
		c := s[i] | 0x20
		if c < 'a' || c > 'z' {
			return false
		}
	}
	return true
}

func isSanctionedUnit(s string) bool {
	_, ok := intlUnits[s]
	return ok
}

func isWellFormedUnit(s string) bool {
	if isSanctionedUnit(s) {
		return true
	}
	if i := strings.Index(s, "-per-"); i > 0 {
		return isSanctionedUnit(s[:i]) && isSanctionedUnit(s[i+5:])
	}
	return false
}

// newNumberFormat implements InitializeNumberFormat.
func (rt *Runtime) newNumberFormat(locales, options Value) (*numberFormat, error) {
	req, err := rt.canonicalizeLocaleList(locales)
	if err != nil {
		return nil, err
	}
	o, err := rt.coerceOptions(options)
	if err != nil {
		return nil, err
	}
	if _, err := rt.getStringOption(o, "localeMatcher", []string{"lookup", "best fit"}, "best fit"); err != nil {
		return nil, err
	}
	nu, err := rt.getStringOption(o, "numberingSystem", nil, "")
	if err != nil {
		return nil, err
	}
	if nu != "" && !isWellFormedTypeSequence(nu) {
		return nil, rt.rangeError("Invalid numberingSystem : %s", nu)
	}
	res := rt.resolveLocale(req, []string{"nu"}, map[string]string{"nu": nu}, validNu)
	nf := &numberFormat{locale: res.locale, base: res.key, nu: res.ext["nu"]}
	if nf.nu == "" {
		nf.nu = res.data.nu
	}
	// unit options
	if nf.style, err = rt.getStringOption(o, "style", []string{"decimal", "percent", "currency", "unit"}, "decimal"); err != nil {
		return nil, err
	}
	cur, err := rt.getStringOption(o, "currency", nil, "")
	if err != nil {
		return nil, err
	}
	if cur != "" && !isWellFormedCurrency(cur) {
		return nil, rt.rangeError("Invalid currency code : %s", cur)
	}
	if cur == "" && nf.style == "currency" {
		return nil, rt.typeError("Currency code is required with currency style.")
	}
	if nf.currencyDisplay, err = rt.getStringOption(o, "currencyDisplay", []string{"code", "symbol", "narrowSymbol", "name"}, "symbol"); err != nil {
		return nil, err
	}
	if nf.currencySign, err = rt.getStringOption(o, "currencySign", []string{"standard", "accounting"}, "standard"); err != nil {
		return nil, err
	}
	unit, err := rt.getStringOption(o, "unit", nil, "")
	if err != nil {
		return nil, err
	}
	if unit != "" && !isWellFormedUnit(unit) {
		return nil, rt.rangeError("Invalid unit argument for Intl.NumberFormat() '%s'", unit)
	}
	if unit == "" && nf.style == "unit" {
		return nil, rt.typeError("Unit is required with unit style.")
	}
	if nf.unitDisplay, err = rt.getStringOption(o, "unitDisplay", []string{"short", "narrow", "long"}, "short"); err != nil {
		return nil, err
	}
	if nf.style == "currency" {
		nf.currency = strings.ToUpper(cur)
	}
	if nf.style == "unit" {
		nf.unit = unit
	}
	if nf.notation, err = rt.getStringOption(o, "notation", []string{"standard", "scientific", "engineering", "compact"}, "standard"); err != nil {
		return nil, err
	}
	// ECMA-402 InitializeNumberFormat: currency digits are the default
	// only in standard notation
	mnfd, mxfd := 0, 3
	switch {
	case nf.style == "currency" && nf.notation == "standard":
		cd := 2
		if d, ok := intlCurrencyDigits[nf.currency]; ok {
			cd = d
		}
		mnfd, mxfd = cd, cd
	case nf.style == "percent":
		mxfd = 0
	}
	if err := rt.setDigitOptions(nf, o, mnfd, mxfd, nf.notation); err != nil {
		return nil, err
	}
	cd, err := rt.getStringOption(o, "compactDisplay", []string{"short", "long"}, "short")
	if err != nil {
		return nil, err
	}
	defGrouping := "auto"
	if nf.notation == "compact" {
		nf.compactDisplay = cd
		defGrouping = "min2"
	}
	if nf.useGrouping, err = rt.getGroupingOption(o, defGrouping); err != nil {
		return nil, err
	}
	if nf.signDisplay, err = rt.getStringOption(o, "signDisplay", []string{"auto", "never", "always", "exceptZero", "negative"}, "auto"); err != nil {
		return nil, err
	}
	return nf, nil
}

func validNu(key, val string, d *intlLocale) bool {
	_, ok := intlNumberingSystems[val]
	return ok
}

// getGroupingOption implements GetBooleanOrStringNumberFormatOption for
// useGrouping ("" means false).
func (rt *Runtime) getGroupingOption(o *Object, def string) (string, error) {
	v, err := o.get(rt, wkey("useGrouping"), o.Value())
	if err != nil {
		return "", err
	}
	if v.kind == KindUndefined {
		return def, nil
	}
	if v.kind == KindBool && v.BoolValue() {
		return "always", nil
	}
	if !toBoolean(v) {
		return "", nil
	}
	s, err := rt.toString(v)
	if err != nil {
		return "", err
	}
	switch str := s.GoString(); str {
	case "true", "false":
		return def, nil
	case "min2", "auto", "always":
		return str, nil
	default:
		return "", rt.rangeError("Value %s out of range for Intl.NumberFormat options property useGrouping", str)
	}
}

// toIntlNum implements ToIntlMathematicalValue.
func (rt *Runtime) toIntlNum(v Value) (intlNum, error) {
	p, err := rt.toPrimitive(v, "number")
	if err != nil {
		return intlNum{}, err
	}
	switch p.kind {
	case KindBigInt:
		return bigToIntlNum(p.big()), nil
	case KindString:
		return stringToIntlNum(p.str().GoString()), nil
	}
	f, err := rt.ToNumber(p)
	if err != nil {
		return intlNum{}, err
	}
	return floatToIntlNum(f), nil
}

// roundDigits implements FormatNumericToString's rounding: it returns the
// rounded value and its integer / fraction digit strings.
func (nf *numberFormat) roundDigits(x intlNum) (intlNum, string, string) {
	sig := func() (intlNum, int, int) { // value, rounding position, min frac digits
		p := nf.maxSD - x.e
		if x.isZero() {
			p = nf.maxSD - 1
		}
		r := x.round(p, 1, nf.roundingMode)
		e := r.e
		if r.isZero() {
			e = 1
		}
		return r, p, nf.minSD - e
	}
	frac := func() (intlNum, int, int) {
		return x.round(nf.maxFD, nf.roundingIncrement, nf.roundingMode), nf.maxFD, nf.minFD
	}
	var r intlNum
	var minFrac int
	switch nf.roundingType {
	case rtSignificant:
		r, _, minFrac = sig()
	case rtFraction:
		r, _, minFrac = frac()
	default:
		sr, sp, smf := sig()
		fr, fp, fmf := frac()
		pickSig := sp >= fp
		if nf.roundingType == rtLess {
			pickSig = sp <= fp
		}
		if nf.roundingType == rtMore && sp == fp {
			pickSig = true
		}
		if pickSig {
			r, minFrac = sr, smf
		} else {
			r, minFrac = fr, fmf
		}
	}
	ip, fp := r.digitStrings()
	if minFrac < 0 {
		minFrac = 0
	}
	if nf.trailingZeroDisplay == "stripIfInteger" && strings.TrimRight(fp, "0") == "" {
		fp, minFrac = "", 0
	}
	if len(fp) < minFrac {
		fp += strings.Repeat("0", minFrac-len(fp))
	}
	if len(ip) < nf.minInt {
		ip = strings.Repeat("0", nf.minInt-len(ip)) + ip
	}
	return r, ip, fp
}

// compactPattern returns the compact pattern for a magnitude.
func (nf *numberFormat) compactPattern(d *intlLocale, mag int) string {
	if mag < 3 {
		return ""
	}
	if mag > 14 {
		mag = 14
	}
	if nf.compactDisplay == "long" && d.compactLong[mag-3] != "" {
		return d.compactLong[mag-3]
	}
	if d.compactLong[mag-3] == "" && nf.compactDisplay == "long" && d.compactShort[mag-3] == "" {
		return ""
	}
	return d.compactShort[mag-3]
}

func (nf *numberFormat) exponentFor(d *intlLocale, mag int) int {
	switch nf.notation {
	case "scientific":
		return mag
	case "engineering":
		return int(math.Floor(float64(mag)/3)) * 3
	case "compact":
		pat := nf.compactPattern(d, mag)
		if strings.Trim(pat, "0") == "" {
			return 0
		}
		zeros := strings.Count(pat, "0")
		if mag > 14 {
			mag = 14
		}
		return mag - zeros + 1
	}
	return 0
}

// partition implements PartitionNumberPattern.
func (nf *numberFormat) partition(x intlNum) []nfPart {
	d := ldata(nf.base)
	var parts []nfPart
	add := func(t, v string) { parts = append(parts, nfPart{typ: t, val: v}) }
	digits := intlNumberingSystems[nf.nu]
	if digits == "" {
		digits = "0123456789"
	}
	loc := func(s string) string {
		if nf.nu == "latn" {
			return s
		}
		ds := []rune(digits)
		var b strings.Builder
		for _, c := range s {
			if c >= '0' && c <= '9' {
				b.WriteRune(ds[c-'0'])
			} else {
				b.WriteRune(c)
			}
		}
		return b.String()
	}
	exponent, cmag := 0, 0
	var rounded intlNum
	var ip, fp string
	if !x.nan && !x.inf {
		if nf.style == "percent" && !x.isZero() {
			x.e += 2
		}
		if !x.isZero() && nf.notation != "standard" {
			mag := x.e - 1
			cmag = mag
			exponent = nf.exponentFor(d, mag)
			y := x
			y.e -= exponent
			r, _, _ := nf.roundDigits(y)
			if !r.isZero() && r.e-1 != mag-exponent {
				cmag = mag + 1
				exponent = nf.exponentFor(d, mag+1)
			}
		}
		y := x
		if !y.isZero() {
			y.e -= exponent
		}
		rounded, ip, fp = nf.roundDigits(y)
	}
	// sign
	neg := x.neg
	zero := !x.nan && !x.inf && rounded.isZero()
	sign := ""
	switch nf.signDisplay {
	case "auto":
		if neg && !x.nan {
			sign = "-"
		}
	case "always":
		if !x.nan {
			if neg {
				sign = "-"
			} else {
				sign = "+"
			}
		}
	case "exceptZero":
		if !x.nan && !zero {
			if neg {
				sign = "-"
			} else {
				sign = "+"
			}
		}
	case "negative":
		if neg && !zero && !x.nan {
			sign = "-"
		}
	}
	accounting := nf.style == "currency" && nf.currencySign == "accounting" && sign == "-"
	// the number itself
	var num []nfPart
	nadd := func(t, v string) { num = append(num, nfPart{typ: t, val: v}) }
	switch {
	case x.nan:
		nadd("nan", d.nan)
	case x.inf:
		nadd("infinity", d.infinity)
	default:
		groups := groupDigits(ip, nf.useGrouping, d.minGrp, d.grp2)
		grp := d.grp
		if nf.style == "currency" && d.curGrp != "" {
			grp = d.curGrp
		}
		for i, g := range groups {
			if i > 0 {
				nadd("group", grp)
			}
			nadd("integer", loc(g))
		}
		if fp != "" {
			if nf.style == "currency" && d.curDec != "" {
				nadd("decimal", d.curDec)
			} else {
				nadd("decimal", d.dec)
			}
			nadd("fraction", loc(fp))
		}
		if nf.notation == "scientific" || nf.notation == "engineering" {
			nadd("exponentSeparator", d.exp)
			if exponent < 0 {
				if d.signMark != "" {
					nadd("literal", d.signMark)
				}
				nadd("exponentMinusSign", "-")
			}
			nadd("exponentInteger", loc(strconv.Itoa(absInt(exponent))))
		}
	}
	if nf.notation == "compact" && exponent > 0 && !x.nan && !x.inf {
		pat := nf.compactPattern(d, cmag)
		if pat != "" {
			pre, post := splitCompact(pat)
			var wrapped []nfPart
			if pre != "" {
				wrapped = append(wrapped, compactAffix(pre, true)...)
			}
			wrapped = append(wrapped, num...)
			if post != "" {
				wrapped = append(wrapped, compactAffix(post, false)...)
			}
			num = wrapped
		}
	}
	signParts := func() {
		if sign == "" {
			return
		}
		if d.signMark != "" {
			add("literal", d.signMark)
		}
		if sign == "-" {
			add("minusSign", "-")
		} else {
			add("plusSign", "+")
		}
	}
	switch nf.style {
	case "percent":
		signParts()
		expandPattern(d.pct, num, func(c rune) nfPart {
			if c == '%' {
				if d.pctSym != "" {
					return nfPart{typ: "percentSign", val: d.pctSym}
				}
				return nfPart{typ: "percentSign", val: "%"}
			}
			return nfPart{typ: "literal", val: string(c)}
		}, &parts)
	case "currency":
		pat := d.cur
		if nf.currencyDisplay == "code" {
			pat = d.curCode
		}
		var curStr string
		switch nf.currencyDisplay {
		case "code":
			curStr = nf.currency
		case "symbol", "narrowSymbol":
			curStr = currencySymbol(d, nf.currency, nf.currencyDisplay == "narrowSymbol")
		case "name":
			cat := nf.pluralOf(x, ip, fp, exponent)
			pat := ""
			if t := unitTableFor(d.key); t != nil {
				pat = t.currencyName(nf.currency, cat)
			}
			if pat == "" {
				name := nf.currency
				if n, ok := intlCurrencyNamesEn[nf.currency]; ok && d.lang == "en" {
					name = n[1]
					if cat == "one" {
						name = n[0]
					}
				}
				pat = "{0} " + name
			}
			pre, post, _ := strings.Cut(pat, "{0}")
			parts = append(parts, outerParts(affixParts(pre, "currency", true))...)
			signParts()
			parts = append(parts, num...)
			parts = append(parts, outerParts(affixParts(post, "currency", false))...)
			return parts
		}
		signFirst := true
		if accounting && d.acc != "" && strings.HasPrefix(d.acc, "(") {
			pat, signFirst = d.acc, false
		} else if sign == "-" && d.curNeg != "" {
			pat, signFirst = d.curNeg, false
			if nf.currencyDisplay == "code" && d.curCode != d.cur {
				signFirst = true // code patterns have no own negative form
				pat = d.curCode
			}
		}
		if signFirst {
			signParts()
		}
		// currency spacing (CLDR currencySpacing): a no-break space between
		// a digit and an adjacent symbol end that is not a symbol character
		if r := []rune(curStr); len(r) > 0 {
			if isLetterRune(r[len(r)-1]) {
				pat = strings.Replace(pat, "¤{0}", "¤\u00a0{0}", 1)
			}
			if isLetterRune(r[0]) {
				pat = strings.Replace(pat, "{0}¤", "{0}\u00a0¤", 1)
			}
		}
		var signed []nfPart
		if !signFirst && strings.Contains(pat, "-") {
			// the pattern places the sign itself
			saved := parts
			parts = nil
			signParts()
			signed, parts = parts, saved
		}
		expandPattern(pat, num, func(c rune) nfPart {
			if c == '¤' {
				return nfPart{typ: "currency", val: curStr}
			}
			if c == '-' && signed != nil {
				return nfPart{typ: "sign"}
			}
			return nfPart{typ: "literal", val: string(c)}
		}, &parts)
		if signed != nil {
			for i, p := range parts {
				if p.typ == "sign" {
					parts = append(parts[:i], append(signed, parts[i+1:]...)...)
					break
				}
			}
		}
	case "unit":
		cat := nf.pluralOf(x, ip, fp, exponent)
		pat := ""
		if t := unitTableFor(d.key); t != nil {
			pat = t.pattern(nf.unit, nf.unitDisplay, cat)
		}
		if nf.unit == "percent" && nf.unitDisplay != "long" && d.pctSym != "" {
			pat = d.pct // arab-digit locales use their percent sign
		}
		if pat == "" {
			signParts()
			pre, unitStr, post := unitPattern(nf.unit, nf.unitDisplay, cat)
			if pre != "" {
				add("unit", pre)
				add("literal", " ")
			}
			parts = append(parts, num...)
			if post != "" {
				add("literal", post)
			}
			if unitStr != "" {
				add("unit", unitStr)
			}
			break
		}
		pre, post, hasNum := strings.Cut(pat, "{0}")
		if !hasNum {
			// a form without the number (ar "لتر" for one liter)
			add("unit", pat)
			parts[len(parts)-1].src = srcOuter
			break
		}
		if nf.unit == "percent" && d.pctSym != "" && nf.unitDisplay != "long" {
			pre, post = strings.ReplaceAll(pre, "%", d.pctSym), strings.ReplaceAll(post, "%", d.pctSym)
		}
		parts = append(parts, outerParts(affixParts(pre, "unit", true))...)
		signParts()
		parts = append(parts, num...)
		parts = append(parts, outerParts(affixParts(post, "unit", false))...)
	default:
		signParts()
		parts = append(parts, num...)
	}
	return parts
}

// isLetterRune reports whether a currency symbol end needs spacing from
// digits ([[:^S:]&[:^Z:]] in CLDR's currencySpacing).
func isLetterRune(r rune) bool {
	return !unicode.IsSymbol(r) && !unicode.IsSpace(r) && !unicode.Is(unicode.Zs, r) && !unicode.IsMark(r) && r != '\u200f' && r != '\u200e' && r != '\u061c'
}

func expandPattern(pat string, num []nfPart, lit func(rune) nfPart, out *[]nfPart) {
	for i := 0; i < len(pat); {
		if strings.HasPrefix(pat[i:], "{0}") {
			*out = append(*out, num...)
			i += 3
			continue
		}
		r, sz := []rune(pat[i:])[0], len(string([]rune(pat[i:])[0]))
		p := lit(r)
		if n := len(*out); p.typ == "literal" && n > 0 && (*out)[n-1].typ == "literal" {
			(*out)[n-1].val += p.val
		} else {
			*out = append(*out, p)
		}
		i += sz
	}
}

func splitCompact(pat string) (string, string) {
	i := strings.IndexByte(pat, '0')
	j := strings.LastIndexByte(pat, '0')
	if i < 0 {
		return pat, ""
	}
	return strings.ReplaceAll(pat[:i], "'", ""), strings.ReplaceAll(pat[j+1:], "'", "")
}

// compactAffix splits spaces off a compact affix into literal parts.
func compactAffix(s string, prefix bool) []nfPart {
	t := strings.TrimFunc(s, func(r rune) bool { return r == ' ' || r == '\u00a0' })
	if t == "" {
		return []nfPart{{typ: "literal", val: s}}
	}
	i := strings.Index(s, t)
	var out []nfPart
	if i > 0 {
		out = append(out, nfPart{typ: "literal", val: s[:i]})
	}
	out = append(out, nfPart{typ: "compact", val: t})
	if rest := s[i+len(t):]; rest != "" {
		out = append(out, nfPart{typ: "literal", val: rest})
	}
	return out
}

// groupDigits splits an integer digit string into groups of three.
func groupDigits(ip, mode string, minGrp, grp2 int) []string {
	n := len(ip)
	switch mode {
	case "":
		return []string{ip}
	case "min2":
		if n < 5 {
			return []string{ip}
		}
	case "auto":
		if n < 3+minGrp {
			return []string{ip}
		}
	default: // always
		if n < 4 {
			return []string{ip}
		}
	}
	var out []string
	if grp2 > 0 && grp2 != 3 {
		// primary group of 3, then groups of grp2 (en-IN: 12,34,567)
		head := ip[:n-3]
		first := len(head) % grp2
		if first == 0 {
			first = grp2
		}
		out = append(out, head[:first])
		for i := first; i < len(head); i += grp2 {
			out = append(out, head[i:i+grp2])
		}
		return append(out, ip[n-3:])
	}
	first := n % 3
	if first == 0 {
		first = 3
	}
	out = append(out, ip[:first])
	for i := first; i < n; i += 3 {
		out = append(out, ip[i:i+3])
	}
	return out
}

func currencySymbol(d *intlLocale, code string, narrow bool) string {
	for _, k := range [2]string{d.key, d.lang} {
		if s, ok := intlCurrencySymbolsLoc[k][code]; ok {
			if narrow {
				return s[1]
			}
			return s[0]
		}
	}
	if s, ok := intlCurrencySymbols[code]; ok {
		if narrow {
			return s[1]
		}
		return s[0]
	}
	return code
}

// unitPattern returns (prefix unit, unit, separator) for a unit display.
func unitPattern(unit, display, cat string) (string, string, string) {
	name := func(u string) [4]string { return intlUnits[u] }
	if i := strings.Index(unit, "-per-"); i > 0 {
		a, b := name(unit[:i]), name(unit[i+5:])
		switch display {
		case "long":
			n := a[3]
			if cat == "one" {
				n = a[2]
			}
			return "", n + " per " + b[2], " "
		case "narrow":
			if unit == "kilometer-per-hour" {
				return "", "km/h", ""
			}
			return "", a[1] + "/" + b[1], ""
		default:
			if unit == "kilometer-per-hour" {
				return "", "km/h", " "
			}
			if unit == "mile-per-hour" {
				return "", "mph", " "
			}
			return "", a[0] + "/" + b[0], " "
		}
	}
	u := name(unit)
	switch display {
	case "long":
		if cat == "one" {
			return "", u[2], " "
		}
		return "", u[3], " "
	case "narrow":
		return "", u[1], ""
	}
	switch unit {
	case "percent":
		return "", u[0], ""
	case "day", "hour", "week", "month", "year":
		if cat != "one" {
			plurals := map[string]string{"day": "days", "hour": "hr", "week": "wks", "month": "mths", "year": "yrs"}
			return "", plurals[unit], " "
		}
	case "celsius", "fahrenheit":
		return "", u[0], ""
	}
	return "", u[0], " "
}

func (nf *numberFormat) pluralOf(x intlNum, ip, fp string, exponent int) string {
	if x.nan || x.inf {
		return "other"
	}
	if exponent != 0 {
		// scientific, engineering and compact notation: the plural
		// operands are those of the whole value (1E4 is 10000: "bits")
		ip, fp = shiftDecimal(ip, fp, exponent)
	}
	return pluralCategory(nf.base, ip, fp, false)
}

// shiftDecimal moves the decimal point of ip.fp by exp places (|exp| is
// bounded by maxIntlExp; pluralCategory reads at most 9 digits of each
// part, so longer runs of zeros are cut).
func shiftDecimal(ip, fp string, exp int) (string, string) {
	const keep = 18
	if exp > 0 {
		if exp <= len(fp) {
			return ip + fp[:exp], fp[exp:]
		}
		z := min(exp-len(fp), keep)
		return ip + fp + strings.Repeat("0", z), ""
	}
	n := -exp
	ip = strings.TrimLeft(ip, "0")
	if n <= len(ip) {
		return ip[:len(ip)-n], ip[len(ip)-n:] + fp
	}
	z := min(n-len(ip), keep)
	return "", strings.Repeat("0", z) + ip + fp
}

// pluralCategory returns the CLDR plural category of a formatted number.
func pluralCategory(base, ip, fp string, ordinal bool) string {
	t, err := language.Parse(base)
	if err != nil {
		t = language.English
	}
	ival := 0
	ip = strings.TrimLeft(ip, "0")
	if len(ip) > 9 {
		ival, _ = strconv.Atoi(ip[len(ip)-9:])
		ival += 1e9
	} else if ip != "" {
		ival, _ = strconv.Atoi(ip)
	}
	if len(fp) > 9 {
		fp = fp[:9]
	}
	v := len(fp)
	fv := 0
	if fp != "" {
		fv, _ = strconv.Atoi(fp)
	}
	ft := strings.TrimRight(fp, "0")
	w := len(ft)
	tv := 0
	if ft != "" {
		tv, _ = strconv.Atoi(ft)
	}
	rules := plural.Cardinal
	if ordinal {
		rules = plural.Ordinal
	}
	return pluralFormName(rules.MatchPlural(t, ival, v, w, fv, tv))
}

func pluralFormName(f plural.Form) string {
	switch f {
	case plural.Zero:
		return "zero"
	case plural.One:
		return "one"
	case plural.Two:
		return "two"
	case plural.Few:
		return "few"
	case plural.Many:
		return "many"
	}
	return "other"
}

func joinParts(parts []nfPart) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.val)
	}
	return b.String()
}

func (nf *numberFormat) format(x intlNum) string { return joinParts(nf.partition(x)) }

// formatFloat formats a Number with this format.
func (nf *numberFormat) formatFloat(f float64) string { return nf.format(floatToIntlNum(f)) }

func (rt *Runtime) partsArray(parts []nfPart, extra func(o *Object, p nfPart)) (Value, error) {
	if len(parts) >= 256 {
		if err := rt.chargeMem(len(parts) * 256); err != nil {
			return Undefined, err
		}
	}
	vals := make([]Value, len(parts))
	for i, p := range parts {
		if err := rt.tick(int64(i)); err != nil {
			return Undefined, err
		}
		o := rt.createDataProps("type", p.typ, "value", p.val)
		if extra != nil {
			extra(o, p)
		}
		vals[i] = o.Value()
	}
	return rt.NewArray(vals...).Value(), nil
}

// outerParts marks unit and currency-name affixes, which formatRange
// treats as ICU's outer modifier (srcOuter in nfPart.src until then).
func outerParts(ps []nfPart) []nfPart {
	for i := range ps {
		ps[i].src = srcOuter
	}
	return ps
}

const srcOuter = "\x00outer"

func isNumCorePart(t string) bool {
	switch t {
	case "integer", "group", "decimal", "fraction", "nan", "infinity", "exponentSeparator", "exponentMinusSign", "exponentInteger":
		return true
	}
	return false
}

// rangeAffixes splits formatted parts into the affixes before and after
// the number (the "middle" modifier: signs, percent, currency symbol,
// compact affix) and the outer ones (units, currency names).
func rangeAffixes(ps []nfPart) (outerPre, pre, core, post, outerPost []nfPart, inner bool) {
	first, last := -1, -1
	for i, p := range ps {
		if isNumCorePart(p.typ) {
			if first < 0 {
				first = i
			}
			last = i
			if strings.HasPrefix(p.typ, "exponent") {
				inner = true
			}
		}
	}
	if first < 0 {
		return nil, ps, nil, nil, nil, false
	}
	for _, p := range ps[:first] {
		if p.src == srcOuter {
			outerPre = append(outerPre, p)
		} else {
			pre = append(pre, p)
		}
	}
	for _, p := range ps[last+1:] {
		if p.src == srcOuter {
			outerPost = append(outerPost, p)
		} else {
			post = append(post, p)
		}
	}
	return outerPre, pre, ps[first : last+1], post, outerPost, inner
}

// rangeParts implements PartitionNumberRangePattern with ICU's "auto"
// collapse: the unit (outer affix) is shared; the middle affix (sign,
// percent, currency symbol) is shared when both ends have the same one
// and it is longer than one code point ("3–5 %", "US$3.00–5.00" but
// "3% – 5%"). The separator gets spaces when an affix is repeated.
func (nf *numberFormat) rangeParts(x, y intlNum) []nfPart {
	a, b := nf.partition(x), nf.partition(y)
	if joinParts(a) == joinParts(b) {
		out := []nfPart{{typ: "approximatelySign", val: "~", src: "shared"}}
		for _, p := range a {
			p.src = "shared"
			out = append(out, p)
		}
		return out
	}
	d := ldata(nf.base)
	_, preA, coreA, postA, _, innerA := rangeAffixes(a)
	oPreB, preB, coreB, postB, oPostB, _ := rangeAffixes(b)
	midA, midB := joinParts(preA)+"\x00"+joinParts(postA), joinParts(preB)+"\x00"+joinParts(postB)
	midLen := utf8.RuneCountInString(midA) - 1
	collapseMid := midA == midB && midLen > 1
	spaced := innerA || (!collapseMid && midLen > 0)
	sep := d.rangeSep
	if sep == "" {
		sep = "–"
	}
	if spaced {
		if !strings.HasPrefix(sep, " ") {
			sep = " " + sep
		}
		if !strings.HasSuffix(sep, " ") {
			sep += " "
		}
	}
	var out []nfPart
	emit := func(ps []nfPart, src string) {
		for _, p := range ps {
			p.src = src
			out = append(out, p)
		}
	}
	emit(oPreB, "shared")
	if collapseMid {
		emit(preB, "shared")
		emit(coreA, "startRange")
	} else {
		emit(preA, "startRange")
		emit(coreA, "startRange")
		emit(postA, "startRange")
	}
	out = append(out, nfPart{typ: "literal", val: sep, src: "shared"})
	if collapseMid {
		emit(coreB, "endRange")
		emit(postB, "shared")
	} else {
		emit(preB, "endRange")
		emit(coreB, "endRange")
		emit(postB, "endRange")
	}
	emit(oPostB, "shared")
	return out
}

func (rt *Runtime) thisNumberFormat(v Value, m string) (*numberFormat, error) {
	if v.kind == KindObject {
		if nf, ok := v.obj().internal.(*numberFormat); ok {
			return nf, nil
		}
	}
	return nil, rt.typeError("Method Intl.NumberFormat.prototype.%s called on incompatible receiver %s", m, rt.v8Str(v))
}

func (rt *Runtime) initIntlNumberFormat(intl *Object) {
	var proto *Object
	var ctor *Object
	ctor, proto = rt.intlCtor(intl, "NumberFormat", 0, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			nt = ctor
		}
		nf, err := rt.newNumberFormat(arg(args, 0), arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		o, err := rt.newIntlObject(nt, proto, nf)
		if err != nil {
			return Undefined, err
		}
		return o.Value(), nil
	})
	rt.intlNumberFormatProto = proto
	rt.defineGetter(proto, "format", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		nf, err := rt.thisNumberFormat(this, "format")
		if err != nil {
			return Undefined, err
		}
		if nf.boundFormat == nil {
			nf.boundFormat = rt.newNativeFunc("", 1, func(rt *Runtime, _ Value, args []Value, _ *Object) (Value, error) {
				x, err := rt.toIntlNum(arg(args, 0))
				if err != nil {
					return Undefined, err
				}
				return String(nf.format(x)), nil
			})
		}
		return nf.boundFormat.Value(), nil
	})
	rt.defineMethod(proto, "formatToParts", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		nf, err := rt.thisNumberFormat(this, "formatToParts")
		if err != nil {
			return Undefined, err
		}
		x, err := rt.toIntlNum(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		parts := nf.partition(x)
		var unitName string
		return rt.partsArray(parts, func(o *Object, p nfPart) {
			_ = unitName
		})
	})
	rangeArgs := func(rt *Runtime, this Value, args []Value, m string) (*numberFormat, intlNum, intlNum, error) {
		nf, err := rt.thisNumberFormat(this, m)
		if err != nil {
			return nil, intlNum{}, intlNum{}, err
		}
		if arg(args, 0).kind == KindUndefined || arg(args, 1).kind == KindUndefined {
			return nil, intlNum{}, intlNum{}, rt.typeError("start or end is undefined")
		}
		x, err := rt.toIntlNum(arg(args, 0))
		if err != nil {
			return nil, intlNum{}, intlNum{}, err
		}
		y, err := rt.toIntlNum(arg(args, 1))
		if err != nil {
			return nil, intlNum{}, intlNum{}, err
		}
		if x.nan || y.nan {
			return nil, intlNum{}, intlNum{}, rt.rangeError("Invalid range: NaN")
		}
		return nf, x, y, nil
	}
	rt.defineMethod(proto, "formatRange", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		nf, x, y, err := rangeArgs(rt, this, args, "formatRange")
		if err != nil {
			return Undefined, err
		}
		return String(joinParts(nf.rangeParts(x, y))), nil
	})
	rt.defineMethod(proto, "formatRangeToParts", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		nf, x, y, err := rangeArgs(rt, this, args, "formatRangeToParts")
		if err != nil {
			return Undefined, err
		}
		return rt.partsArray(nf.rangeParts(x, y), func(o *Object, p nfPart) {
			o.setOwn(wkey("source"), String(p.src), pDefault)
		})
	})
	rt.defineMethod(proto, "resolvedOptions", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		nf, err := rt.thisNumberFormat(this, "resolvedOptions")
		if err != nil {
			return Undefined, err
		}
		kv := []any{"locale", nf.locale, "numberingSystem", nf.nu, "style", nf.style}
		if nf.style == "currency" {
			kv = append(kv, "currency", nf.currency, "currencyDisplay", nf.currencyDisplay, "currencySign", nf.currencySign)
		}
		if nf.style == "unit" {
			kv = append(kv, "unit", nf.unit, "unitDisplay", nf.unitDisplay)
		}
		kv = append(kv, "minimumIntegerDigits", nf.minInt)
		if nf.roundingType != rtSignificant {
			kv = append(kv, "minimumFractionDigits", nf.minFD, "maximumFractionDigits", nf.maxFD)
		}
		if nf.roundingType != rtFraction {
			kv = append(kv, "minimumSignificantDigits", nf.minSD, "maximumSignificantDigits", nf.maxSD)
		}
		var ug Value = valFalse
		if nf.useGrouping != "" {
			ug = String(nf.useGrouping)
		}
		kv = append(kv, "useGrouping", ug, "notation", nf.notation)
		if nf.notation == "compact" {
			kv = append(kv, "compactDisplay", nf.compactDisplay)
		}
		kv = append(kv, "signDisplay", nf.signDisplay, "roundingIncrement", nf.roundingIncrement, "roundingMode", nf.roundingMode,
			"roundingPriority", nf.roundingPriority, "trailingZeroDisplay", nf.trailingZeroDisplay)
		return rt.createDataProps(kv...).Value(), nil
	})
}

// defaultNumberFormat returns a cached formatter for toLocaleString calls
// without arguments.
func (rt *Runtime) numberFormatFor(locales, options Value) (*numberFormat, error) {
	if locales.kind == KindUndefined && options.kind == KindUndefined {
		if rt.defaultNF == nil || rt.defaultNFLocale != rt.defLocale() {
			nf, err := rt.newNumberFormat(Undefined, Undefined)
			if err != nil {
				return nil, err
			}
			rt.defaultNF, rt.defaultNFLocale = nf, rt.defLocale()
		}
		return rt.defaultNF, nil
	}
	return rt.newNumberFormat(locales, options)
}

// ---- PluralRules ----

type pluralRules struct {
	nf      *numberFormat
	ordinal bool
}

func (rt *Runtime) initIntlPluralRules(intl *Object) {
	var proto *Object
	_, proto = rt.intlCtor(intl, "PluralRules", 0, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			return Undefined, rt.typeError("Constructor Intl.PluralRules requires 'new'")
		}
		req, err := rt.canonicalizeLocaleList(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		o, err := rt.coerceOptions(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		if _, err := rt.getStringOption(o, "localeMatcher", []string{"lookup", "best fit"}, "best fit"); err != nil {
			return Undefined, err
		}
		typ, err := rt.getStringOption(o, "type", []string{"cardinal", "ordinal"}, "cardinal")
		if err != nil {
			return Undefined, err
		}
		nf := &numberFormat{style: "decimal", notation: "standard", useGrouping: "", signDisplay: "auto", nu: "latn"}
		notation, err := rt.getStringOption(o, "notation", []string{"standard", "scientific", "engineering", "compact"}, "standard")
		if err != nil {
			return Undefined, err
		}
		nf.notation = notation
		if err := rt.setDigitOptions(nf, o, 0, 3, notation); err != nil {
			return Undefined, err
		}
		res := rt.resolveLocale(req, nil, nil, nil)
		nf.locale, nf.base = res.locale, res.key
		pr := &pluralRules{nf: nf, ordinal: typ == "ordinal"}
		obj, err := rt.newIntlObject(nt, proto, pr)
		if err != nil {
			return Undefined, err
		}
		return obj.Value(), nil
	})
	this := func(v Value, m string) (*pluralRules, error) {
		if v.kind == KindObject {
			if p, ok := v.obj().internal.(*pluralRules); ok {
				return p, nil
			}
		}
		return nil, rt.typeError("Method Intl.PluralRules.prototype.%s called on incompatible receiver %s", m, rt.v8Str(v))
	}
	sel := func(pr *pluralRules, f float64) string {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return "other"
		}
		x := floatToIntlNum(f)
		x.neg = false
		_, ip, fp := pr.nf.roundDigits(x)
		return pluralCategory(pr.nf.base, ip, fp, pr.ordinal)
	}
	rt.defineMethod(proto, "select", 1, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		pr, err := this(tv, "select")
		if err != nil {
			return Undefined, err
		}
		f, err := rt.ToNumber(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		return String(sel(pr, f)), nil
	})
	rt.defineMethod(proto, "selectRange", 2, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		pr, err := this(tv, "selectRange")
		if err != nil {
			return Undefined, err
		}
		if arg(args, 0).kind == KindUndefined || arg(args, 1).kind == KindUndefined {
			return Undefined, rt.typeError("start or end is undefined")
		}
		x, err := rt.ToNumber(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		y, err := rt.ToNumber(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		if math.IsNaN(x) || math.IsNaN(y) {
			return Undefined, rt.rangeError("Invalid range: NaN")
		}
		return String(sel(pr, y)), nil
	})
	rt.defineMethod(proto, "resolvedOptions", 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		pr, err := this(tv, "resolvedOptions")
		if err != nil {
			return Undefined, err
		}
		nf := pr.nf
		typ := "cardinal"
		if pr.ordinal {
			typ = "ordinal"
		}
		kv := []any{"locale", nf.locale, "type", typ, "notation", nf.notation, "minimumIntegerDigits", nf.minInt}
		if nf.roundingType != rtSignificant {
			kv = append(kv, "minimumFractionDigits", nf.minFD, "maximumFractionDigits", nf.maxFD)
		}
		if nf.roundingType != rtFraction {
			kv = append(kv, "minimumSignificantDigits", nf.minSD, "maximumSignificantDigits", nf.maxSD)
		}
		var cats []Value
		for _, c := range pluralCategories(nf.base, pr.ordinal) {
			cats = append(cats, String(c))
		}
		kv = append(kv, "pluralCategories", rt.NewArray(cats...).Value(), "roundingIncrement", nf.roundingIncrement,
			"roundingMode", nf.roundingMode, "roundingPriority", nf.roundingPriority, "trailingZeroDisplay", nf.trailingZeroDisplay)
		return rt.createDataProps(kv...).Value(), nil
	})
}

var pluralCatCache sync.Map

// pluralCategories lists the categories a language uses, by sampling.
func pluralCategories(base string, ordinal bool) []string {
	key := base
	if ordinal {
		key += "/o"
	}
	if v, ok := pluralCatCache.Load(key); ok {
		return v.([]string)
	}
	seen := map[string]bool{}
	for i := 0; i <= 1000; i++ {
		seen[pluralCategory(base, strconv.Itoa(i), "", ordinal)] = true
		if !ordinal && i <= 20 {
			for _, f := range []string{"0", "1", "5", "00", "50"} {
				seen[pluralCategory(base, strconv.Itoa(i), f, false)] = true
			}
		}
	}
	for _, big := range []string{"1000000", "2000000", "1000000000"} {
		seen[pluralCategory(base, big, "", ordinal)] = true
	}
	var out []string
	for _, c := range []string{"zero", "one", "two", "few", "many", "other"} {
		if seen[c] {
			out = append(out, c)
		}
	}
	pluralCatCache.Store(key, out)
	return out
}
