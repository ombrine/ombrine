package axtree

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"browser/a11y"
	"browser/css"
	"browser/dom"
)

// maxText bounds the text kept for one node (bytes).
const maxText = 64 << 10

func isCollapsibleSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f'
}

// collapseAll collapses whitespace runs to one space and trims.
func collapseAll(s string) string {
	if len(s) > maxText {
		s = truncUTF8(s, maxText)
	}
	var b strings.Builder
	space := true
	for _, r := range s {
		if isCollapsibleSpace(r) {
			if !space {
				b.WriteByte(' ')
				space = true
			}
			continue
		}
		b.WriteRune(r)
		space = false
	}
	return strings.TrimRight(b.String(), " ")
}

// collapseRuns collapses whitespace runs to one space without trimming
// (text pieces of a name, concatenated and trimmed at the end).
func collapseRuns(s string) string {
	if len(s) > maxText {
		s = truncUTF8(s, maxText)
	}
	if !strings.ContainsAny(s, " \t\n\r\f") {
		return s
	}
	var b strings.Builder
	space := false
	for _, r := range s {
		if isCollapsibleSpace(r) {
			if !space {
				b.WriteByte(' ')
				space = true
			}
			continue
		}
		b.WriteRune(r)
		space = false
	}
	return b.String()
}

func truncUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// transformText applies text-transform.
func transformText(s string, tt css.TextTransform) string {
	switch tt {
	case css.TextTransformUppercase:
		return strings.ToUpper(s)
	case css.TextTransformLowercase:
		return strings.ToLower(s)
	case css.TextTransformCapitalize:
		var b strings.Builder
		start := true
		for _, r := range s {
			if start && unicode.IsLetter(r) {
				b.WriteRune(unicode.ToTitle(r))
				start = false
				continue
			}
			if unicode.IsSpace(r) || r == '-' {
				start = true
			} else if unicode.IsLetter(r) || unicode.IsDigit(r) {
				start = false
			}
			b.WriteRune(r)
		}
		return b.String()
	}
	return s
}

// ifcState tracks whitespace collapsing across the text of one inline
// formatting context, so text leaves carry their rendered text: spaces
// after a space or at a line start disappear, the trailing space of the
// last text before a line end too.
type ifcState struct {
	lastSpace bool   // the rendered text so far ends with a collapsible space (or line start)
	last      *entry // last text leaf (its trailing space is trimmed at a line end)
}

func newIFC() *ifcState { return &ifcState{lastSpace: true} }

// lineEnd ends the current line: the last text loses a trailing space.
func (s *ifcState) lineEnd(b *builder) {
	if s == nil {
		return
	}
	if e := s.last; e != nil && strings.HasSuffix(e.data.Name, " ") && e.collapsible {
		e.data.Name = strings.TrimRight(e.data.Name, " ")
	}
	s.last = nil
	s.lastSpace = true
}

// atomic records an atomic inline (image, control): following text keeps
// its leading space.
func (s *ifcState) atomic() {
	if s == nil {
		return
	}
	s.last = nil
	s.lastSpace = false
}

// renderText returns the rendered text of a text node in the current
// inline formatting context and advances the context.
func (s *ifcState) renderText(raw string, cs *css.ComputedStyle) (string, bool) {
	if len(raw) > maxText {
		raw = truncUTF8(raw, maxText)
	}
	mode := css.WhiteSpaceCollapseCollapse
	tt := css.TextTransformNone
	if cs != nil {
		mode = cs.WhiteSpaceCollapse
		tt = cs.TextTransform
	}
	var out string
	collapsible := true
	switch mode {
	case css.WhiteSpaceCollapsePreserve, css.WhiteSpaceCollapseBreakSpaces, css.WhiteSpaceCollapsePreserveSpaces:
		out = strings.ReplaceAll(raw, "\r\n", "\n")
		collapsible = false
		if s != nil {
			s.lastSpace = strings.HasSuffix(out, "\n")
		}
	case css.WhiteSpaceCollapsePreserveBreaks:
		var b strings.Builder
		space := s == nil || s.lastSpace
		for _, r := range raw {
			switch {
			case r == '\n':
				// spaces before a preserved break go away
				str := strings.TrimRight(b.String(), " ")
				b.Reset()
				b.WriteString(str)
				b.WriteByte('\n')
				space = true
			case isCollapsibleSpace(r):
				if !space {
					b.WriteByte(' ')
					space = true
				}
			default:
				b.WriteRune(r)
				space = false
			}
		}
		out = b.String()
		if s != nil {
			s.lastSpace = space
		}
	case css.WhiteSpaceCollapseDiscard:
		out = strings.Map(func(r rune) rune {
			if isCollapsibleSpace(r) {
				return -1
			}
			return r
		}, raw)
	default:
		var b strings.Builder
		space := s == nil || s.lastSpace
		for _, r := range raw {
			if isCollapsibleSpace(r) {
				if !space {
					b.WriteByte(' ')
					space = true
				}
				continue
			}
			b.WriteRune(r)
			space = false
		}
		out = b.String()
		if s != nil {
			s.lastSpace = space
		}
	}
	if tt != css.TextTransformNone {
		out = transformText(out, tt)
	}
	return out, collapsible
}

// onlySpaces reports whether s has no visible characters.
func onlySpaces(s string) bool {
	for _, r := range s {
		if !isCollapsibleSpace(r) {
			return false
		}
	}
	return true
}

// markerText is the text of a list item marker, as Chromium exposes it.
func markerText(li *dom.Node, cs *css.ComputedStyle) string {
	if cs == nil || cs.ListStyleType.None {
		return ""
	}
	if cs.ListStyleType.IsString {
		return cs.ListStyleType.Str
	}
	switch cs.ListStyleType.Name {
	case "disc", "":
		return "\u2022 "
	case "circle":
		return "\u25e6 "
	case "square":
		return "\u25aa "
	case "disclosure-open":
		return "\u25be "
	case "disclosure-closed":
		return "\u25b8 "
	}
	ord := listOrdinal(li)
	switch cs.ListStyleType.Name {
	case "lower-alpha", "lower-latin":
		return alpha(ord, 'a') + ". "
	case "upper-alpha", "upper-latin":
		return alpha(ord, 'A') + ". "
	case "lower-roman":
		return strings.ToLower(roman(ord)) + ". "
	case "upper-roman":
		return roman(ord) + ". "
	}
	return strconv.Itoa(ord) + ". "
}

func listOrdinal(li *dom.Node) int {
	// the item's own value wins over its predecessors'
	if v, ok := li.GetAttribute("value"); ok {
		if x, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && x > -1e9 && x < 1e9 {
			return x
		}
	}
	start, step := 1, 1
	p := li.Parent
	if p != nil && p.IsHTMLElement("ol") {
		if v, ok := p.GetAttribute("start"); ok {
			if x, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && x > -1e9 && x < 1e9 {
				start = x
			}
		}
		if p.HasAttribute("reversed") {
			step = -1
			cnt := 0
			for c := p.FirstChild; c != nil && cnt < 100000; c = c.NextSibling {
				if c.IsHTMLElement("li") {
					cnt++
				}
			}
			if _, ok := p.GetAttribute("start"); !ok {
				start = cnt
			}
		}
	}
	ord := start
	i := 0
	for c := li.PrevSibling; c != nil && i < 100000; c = c.PrevSibling {
		i++
		if c.IsHTMLElement("li") {
			if v, ok := c.GetAttribute("value"); ok {
				if x, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && x > -1e9 && x < 1e9 {
					return x + step*(countLI(c, li))
				}
			}
			ord += step
		}
	}
	return ord
}

func countLI(from, to *dom.Node) int {
	n := 0
	for c := from.NextSibling; c != nil && c != to && n < 100000; c = c.NextSibling {
		if c.IsHTMLElement("li") {
			n++
		}
	}
	return n + 1
}

func alpha(n int, base rune) string {
	if n <= 0 || n > 1e6 {
		return strconv.Itoa(n)
	}
	var r []rune
	for n > 0 {
		n--
		r = append([]rune{base + rune(n%26)}, r...)
		n /= 26
	}
	return string(r)
}

func roman(n int) string {
	if n <= 0 || n >= 4000 {
		return strconv.Itoa(n)
	}
	vals := []int{1000, 900, 500, 400, 100, 90, 50, 40, 10, 9, 5, 4, 1}
	syms := []string{"M", "CM", "D", "CD", "C", "XC", "L", "XL", "X", "IX", "V", "IV", "I"}
	var b strings.Builder
	for i, v := range vals {
		for n >= v {
			b.WriteString(syms[i])
			n -= v
		}
	}
	return b.String()
}

// passwordMask hides a password field's value as Chromium does.
func passwordMask(v string) string {
	return strings.Repeat("\u2022", utf8.RuneCountInString(v))
}

var _ = a11y.RoleNone
