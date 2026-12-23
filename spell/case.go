package spell

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// capitalization types (Hunspell's NOCAP, INITCAP, ALLCAP, HUHCAP,
// HUHINITCAP)
const (
	capNone = iota
	capInit
	capAll
	capHuh     // mixed, first letter lowercase
	capHuhInit // mixed, first letter uppercase
)

func capType(s string, turkic bool) int {
	ncap, nneutral, n := 0, 0, 0
	first := false
	for i, r := range s {
		n++
		lo, up := toLower(r, turkic), toUpper(r, turkic)
		if lo != r {
			ncap++
			if i == 0 {
				first = true
			}
		}
		if lo == up {
			nneutral++
		}
	}
	switch {
	case ncap == 0:
		return capNone
	case ncap == 1 && first:
		return capInit
	case ncap == n || ncap+nneutral == n:
		return capAll
	case ncap > 1 && first:
		return capHuhInit
	}
	return capHuh
}

func toLower(r rune, turkic bool) rune {
	if turkic {
		switch r {
		case 'I':
			return 'ı'
		case 'İ':
			return 'i'
		}
	}
	return unicode.ToLower(r)
}

func toUpper(r rune, turkic bool) rune {
	if turkic {
		switch r {
		case 'i':
			return 'İ'
		case 'ı':
			return 'I'
		}
	}
	return unicode.ToUpper(r)
}

func lowerString(s string, turkic bool) string {
	return strings.Map(func(r rune) rune { return toLower(r, turkic) }, s)
}

func upperString(s string, turkic bool) string {
	return strings.Map(func(r rune) rune { return toUpper(r, turkic) }, s)
}

// capitalize returns s with its first letter uppercase and the rest
// lowercase.
func capitalize(s string, turkic bool) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(toUpper(r, turkic)) + lowerString(s[n:], turkic)
}

// initCap uppercases only the first letter.
func initCap(s string, turkic bool) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	u := toUpper(r, turkic)
	if u == r {
		return s
	}
	return string(u) + s[n:]
}

// initSmall lowercases only the first letter.
func initSmall(s string, turkic bool) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	l := toLower(r, turkic)
	if l == r {
		return s
	}
	return string(l) + s[n:]
}
