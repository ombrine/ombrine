package i18n

import (
	"strings"
	"sync"
)

// The pseudo-locale (qps-ploc): every letter of the English source gets an
// accent, each text run is padded with "~" to about 140% of its length
// (French and Spanish run 20-30% longer than English) and the whole message
// is bracketed: "[Ñéŵ ţåƀ~~~~]". Untranslated strings stand out because
// they stay plain, and clipped ones lose their closing bracket.
// Placeholders, plural keywords and HTML tags are kept.

var pseudoMap = map[rune]rune{
	'a': 'å', 'b': 'ƀ', 'c': 'ç', 'd': 'ð', 'e': 'é', 'f': 'ƒ', 'g': 'ĝ', 'h': 'ĥ', 'i': 'î', 'j': 'ĵ',
	'k': 'ķ', 'l': 'ļ', 'm': 'ɱ', 'n': 'ñ', 'o': 'ö', 'p': 'þ', 'q': 'ǫ', 'r': 'ŕ', 's': 'š', 't': 'ţ',
	'u': 'û', 'v': 'ṽ', 'w': 'ŵ', 'x': 'ẋ', 'y': 'ý', 'z': 'ž',
	'A': 'Å', 'B': 'Ɓ', 'C': 'Ç', 'D': 'Ð', 'E': 'É', 'F': 'Ƒ', 'G': 'Ĝ', 'H': 'Ĥ', 'I': 'Î', 'J': 'Ĵ',
	'K': 'Ķ', 'L': 'Ļ', 'M': 'Ṁ', 'N': 'Ñ', 'O': 'Ö', 'P': 'Þ', 'Q': 'Ǫ', 'R': 'Ŕ', 'S': 'Š', 'T': 'Ţ',
	'U': 'Û', 'V': 'Ṽ', 'W': 'Ŵ', 'X': 'Ẋ', 'Y': 'Ý', 'Z': 'Ž',
}

var pseudoCache sync.Map // src → message

func pseudoMessage(src string) message {
	if m, ok := pseudoCache.Load(src); ok {
		return m.(message)
	}
	m := parse(src)
	if len(src) <= maxMessage {
		m = pseudoNodes(m)
		m = append(append(message{{kind: nText, text: "["}}, m...), node{kind: nText, text: "]"})
		m = mergeText(m)
	}
	if cacheCount.Add(1) <= maxCached {
		pseudoCache.Store(src, m)
	}
	return m
}

func pseudoNodes(ns []node) []node {
	out := make([]node, len(ns))
	for i, n := range ns {
		switch n.kind {
		case nText:
			n.text = PseudoText(n.text)
		case nPlural, nSelect:
			brs := make([]branch, len(n.branches))
			for j, br := range n.branches {
				brs[j] = branch{key: br.key, nodes: pseudoNodes(br.nodes)}
			}
			n.branches = brs
		}
		out[i] = n
	}
	return out
}

func mergeText(m message) message {
	out := m[:0:0]
	for _, n := range m {
		if k := len(out); k > 0 && n.kind == nText && out[k-1].kind == nText {
			out[k-1].text += n.text
			continue
		}
		out = append(out, n)
	}
	return out
}

// PseudoText accents the letters of s outside HTML tags, entities and
// URLs-like runs and pads it to about 140% with "~".
func PseudoText(s string) string {
	var b strings.Builder
	letters := 0
	inTag, inEnt := false, false
	for _, r := range s {
		switch {
		case inTag:
			if r == '>' {
				inTag = false
			}
		case inEnt:
			if r == ';' || r == ' ' {
				inEnt = false
			}
		case r == '<':
			inTag = true
		case r == '&':
			inEnt = true
		default:
			if p, ok := pseudoMap[r]; ok {
				letters++
				r = p
			}
		}
		b.WriteRune(r)
	}
	if pad := (letters*2 + 4) / 5; pad > 0 {
		b.WriteString(strings.Repeat("~", pad))
	}
	return b.String()
}
