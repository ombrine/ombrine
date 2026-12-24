package textgrid

import (
	"strings"
	"unicode"

	"browser/dom"
)

// Prices printed with raised cents and no separator ("29<sup>99</sup> €",
// common in French and German shops) would read "2999 €" with the cents
// back on the line. The text-mode style (engine/textgrid.go) leaves a
// cell before such cents and the renderer writes the page language's
// decimal separator in it: "29,99 €".

// RaisedCents reports whether element n holds the cents of a price after
// its whole part: exactly two digits, right after a text ending in a
// digit or an element holding only such a text, with a currency sign in
// the price's element. The caller checks
// that n is raised (sup, vertical-align: super).
func RaisedCents(n *dom.Node) bool {
	if n == nil || n.Type != dom.ElementNode {
		return false
	}
	t := n.FirstChild
	if t == nil || t.Type != dom.TextNode || t.NextSibling != nil {
		return false
	}
	p := n.PrevSibling
	if p != nil && p.Type == dom.ElementNode {
		// the whole part in an element of its own, right before the
		// cents' ("$<span>19</span><span>40</span>": flex-aligned or
		// smaller cents; no space between them on the line)
		c := strings.TrimSpace(t.Data)
		if len(c) != 2 || !isDigit(c[0]) || !isDigit(c[1]) {
			return false
		}
		w := p.FirstChild
		if w == nil || w.Type != dom.TextNode || w.NextSibling != nil {
			return false
		}
		v := strings.TrimSpace(w.Data)
		return v != "" && isDigit(v[len(v)-1]) && n.Parent != nil && hasCurrency(n.Parent)
	}
	if len(t.Data) != 2 || !isDigit(t.Data[0]) || !isDigit(t.Data[1]) {
		return false
	}
	if p == nil || p.Type != dom.TextNode || p.Data == "" || !isDigit(p.Data[len(p.Data)-1]) {
		return false
	}
	return n.Parent != nil && hasCurrency(n.Parent)
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

// hasCurrency reports a currency sign (or code) in the first text of n.
func hasCurrency(n *dom.Node) bool {
	var b strings.Builder
	k := 0
	n.Descendants(func(c *dom.Node) bool {
		k++
		if c.Type == dom.TextNode {
			b.WriteString(c.Data)
		}
		return k < 32 && b.Len() < 200
	})
	s := b.String()
	for _, r := range s {
		if unicode.Is(unicode.Sc, r) {
			return true
		}
	}
	for _, code := range []string{"EUR", "CHF", "USD", "GBP", "SEK", "NOK", "DKK", "PLN", "CZK"} {
		if strings.Contains(s, code) {
			return true
		}
	}
	return false
}

// DecimalSeparator returns the decimal separator of language tag lang: a
// comma for most of continental Europe and Latin America, a dot
// otherwise (English, Chinese, Japanese, Swiss German...).
func DecimalSeparator(lang string) rune {
	lang = strings.ToLower(strings.TrimSpace(lang))
	base, region, _ := strings.Cut(strings.ReplaceAll(lang, "_", "-"), "-")
	if region == "ch" || region == "li" {
		return '.'
	}
	switch base {
	case "fr", "de", "es", "it", "pt", "nl", "pl", "ru", "uk", "be", "bg", "cs", "sk", "sl", "hr", "sr", "bs",
		"ro", "hu", "el", "tr", "sv", "da", "nb", "nn", "no", "fi", "et", "lv", "lt", "is", "ca", "eu", "gl",
		"id", "vi", "az", "kk", "ka", "hy", "mk", "sq":
		return ','
	}
	return '.'
}

// cents writes the decimal separator in the cell the style left before
// raised cents (RaisedCents): only into a blank cell after a digit.
func (r *renderer) cents(n *dom.Node) {
	g := r.g
	crs := r.tree.ClientRects(n)
	if len(crs) == 0 {
		return
	}
	clips, _ := r.tree.ClipChain(n, nil)
	rr := g.clip(cellRect(clipTo(crs[0], clips)))
	if rr.Empty() || rr.C0 < 2 {
		return
	}
	row := rr.R0
	gap, before := g.Cells[row*g.Cols+rr.C0-1], g.Cells[row*g.Cols+rr.C0-2]
	if gap.R != 0 && gap.R != ' ' || before.R < '0' || before.R > '9' {
		return
	}
	r.put(rr.C0-1, row, DecimalSeparator(n.Lang()), 0)
}
