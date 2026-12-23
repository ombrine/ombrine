package spell

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"browser/gfx/text/segment"
)

// Range is a byte range [Start, End) of a text.
type Range struct{ Start, End int }

// MaxCheckedWordRunes: longer words are not checked (Chromium skips
// words of 64+ characters too).
const MaxCheckedWordRunes = 64

// Words returns the ranges of the words of text that should be
// spell-checked: UAX #29 word segments containing a letter, skipping
// words with digits, all-caps words (acronyms), over-long words,
// scripts written without spaces (Han, kana, Thai, Lao, Khmer, Myanmar)
// and every word inside a URL or an e-mail address.
func Words(text string) []Range {
	var out []Range
	skip := skipRanges(text)
	bs := segment.WordBoundaries(text)
	si := 0
	for k := 0; k+1 < len(bs); k++ {
		a, b := bs[k], bs[k+1]
		w := text[a:b]
		if !segment.IsWordLike(w) {
			continue
		}
		for si < len(skip) && skip[si].End <= a {
			si++
		}
		if si < len(skip) && skip[si].Start < b {
			continue
		}
		if !checkable(w) {
			continue
		}
		out = append(out, Range{a, b})
	}
	return out
}

func checkable(w string) bool {
	n, upper, letters := 0, 0, 0
	// "NASA's" is an acronym too
	core := strings.TrimSuffix(strings.TrimSuffix(w, "'s"), "’s")
	for i, r := range w {
		if i >= len(core) {
			break
		}
		n++
		if n > MaxCheckedWordRunes {
			return false
		}
		switch {
		case unicode.IsDigit(r) || unicode.IsNumber(r):
			return false
		case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar, unicode.Tibetan):
			return false
		case unicode.IsLetter(r):
			letters++
			if unicode.IsUpper(r) {
				upper++
			}
		case r == '_':
			return false // identifiers
		}
	}
	if letters == 0 {
		return false
	}
	// acronyms and shouting: "NASA", "HTML" (single capitals like "I" are checked)
	if upper == letters && letters > 1 {
		return false
	}
	return true
}

// skipRanges finds URLs and e-mail addresses: whitespace-delimited
// tokens with "://", "www." or an '@' between word characters, or that
// look like a host name with a path.
func skipRanges(text string) []Range {
	if !strings.ContainsAny(text, ":@./") {
		return nil
	}
	var out []Range
	i := 0
	for i < len(text) {
		r, n := utf8.DecodeRuneInString(text[i:])
		if unicode.IsSpace(r) {
			i += n
			continue
		}
		j := i
		for j < len(text) {
			r2, n2 := utf8.DecodeRuneInString(text[j:])
			if unicode.IsSpace(r2) {
				break
			}
			j += n2
		}
		tok := strings.TrimRight(strings.TrimLeft(text[i:j], "([{<\"'"), ")]}>\"'.,;:!?")
		if isURLish(tok) {
			out = append(out, Range{i, j})
		}
		i = j
	}
	return out
}

func isURLish(t string) bool {
	if len(t) < 4 {
		return false
	}
	lt := strings.ToLower(t)
	if strings.Contains(lt, "://") || strings.HasPrefix(lt, "www.") || strings.HasPrefix(lt, "mailto:") {
		return true
	}
	if at := strings.IndexByte(t, '@'); at > 0 && at < len(t)-1 && strings.Contains(t[at:], ".") {
		return true
	}
	// host/path: "example.com/foo", "github.com"
	if slash := strings.IndexByte(t, '/'); slash > 0 && strings.Contains(t[:slash], ".") && !strings.Contains(t[:slash], "..") {
		return true
	}
	for _, tld := range []string{".com", ".org", ".net", ".io", ".dev", ".fr", ".de", ".uk", ".edu", ".gov"} {
		if strings.HasSuffix(lt, tld) && strings.Count(lt, ".") >= 1 && !strings.ContainsAny(lt, " ") && len(lt) > len(tld)+1 {
			return true
		}
	}
	return false
}
