package i18n

import (
	"strconv"
	"strings"
)

// Category is a CLDR plural category.
type Category string

const (
	One   Category = "one"
	Few   Category = "few"
	Many  Category = "many"
	Other Category = "other"
)

// operands are CLDR's plural operands of a decimal number: i the integer
// digits, v the count of visible fraction digits, f the fraction digits.
type operands struct {
	n float64
	i int64
	v int
}

func operandsOf(v any) (operands, bool) {
	var s string
	switch x := v.(type) {
	case Fixed:
		fr := min(max(x.Frac, 0), 6)
		s = strconv.FormatFloat(x.V, 'f', fr, 64)
	case float32, float64, Percent:
		f, _ := toFloat(x)
		s = strconv.FormatFloat(f, 'f', 2, 64)
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	case Bytes:
		// the plural of the unit is not ours to decide: treat as integer
		f, _ := toFloat(x)
		s = strconv.FormatFloat(f, 'f', 0, 64)
	default:
		f, ok := toFloat(v)
		if !ok {
			return operands{}, false
		}
		s = strconv.FormatFloat(f, 'f', -1, 64)
	}
	s = strings.TrimPrefix(s, "-")
	ip, fp, _ := strings.Cut(s, ".")
	i, err := strconv.ParseInt(ip, 10, 64)
	if err != nil {
		i = 1 << 62 // huge: "other"/"many" by the rules below
	}
	n, _ := strconv.ParseFloat(s, 64)
	return operands{n: n, i: i, v: len(fp)}, true
}

// PluralCategory returns the CLDR plural category of the number v in l
// (English rules for the pseudo-locale). Non-numbers are "other". The
// rules (CLDR 46; e, the compact exponent, is always 0 here):
//
//	en, de: one: i = 1 and v = 0
//	it:     one: i = 1 and v = 0; many: i != 0 and i % 1000000 = 0 and v = 0
//	fr, pt: one: i = 0,1; many: i != 0 and i % 1000000 = 0 and v = 0
//	es:     one: n = 1; many: i != 0 and i % 1000000 = 0 and v = 0
//	ru:     one: v = 0 and i % 10 = 1 and i % 100 != 11;
//	        few: v = 0 and i % 10 = 2..4 and i % 100 != 12..14;
//	        many: v = 0 and (i % 10 = 0 or i % 10 = 5..9 or i % 100 = 11..14)
//	ja, ko, zh: other only
func PluralCategory(l Lang, v any) Category {
	o, ok := operandsOf(v)
	if !ok {
		return Other
	}
	millions := o.i != 0 && o.i%1000000 == 0 && o.v == 0
	switch l {
	case French, PortugueseBR:
		if o.i == 0 || o.i == 1 {
			return One
		}
		if millions {
			return Many
		}
	case Spanish:
		if o.n == 1 {
			return One
		}
		if millions {
			return Many
		}
	case Italian:
		if o.i == 1 && o.v == 0 {
			return One
		}
		if millions {
			return Many
		}
	case Russian:
		if o.v != 0 {
			return Other
		}
		i10, i100 := o.i%10, o.i%100
		switch {
		case i10 == 1 && i100 != 11:
			return One
		case i10 >= 2 && i10 <= 4 && (i100 < 12 || i100 > 14):
			return Few
		}
		return Many
	case Japanese, Korean, ChineseCN:
		return Other
	default:
		if o.i == 1 && o.v == 0 {
			return One
		}
	}
	return Other
}

// PluralCategories lists the categories l distinguishes.
func PluralCategories(l Lang) []Category {
	switch l {
	case French, Spanish, Italian, PortugueseBR:
		return []Category{One, Many, Other}
	case Russian:
		return []Category{One, Few, Many, Other}
	case Japanese, Korean, ChineseCN:
		return []Category{Other}
	}
	return []Category{One, Other}
}

// RequiredPluralCategories lists the branches a plural message needs in
// l: PluralCategories without "many" where it only marks round millions
// (French, Spanish, Italian, Portuguese fall back to "other" there).
func RequiredPluralCategories(l Lang) []Category {
	switch l {
	case French, Spanish, Italian, PortugueseBR:
		return []Category{One, Other}
	}
	return PluralCategories(l)
}
