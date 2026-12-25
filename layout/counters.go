package layout

import (
	"strconv"
	"strings"

	"browser/css"
	"browser/dom"
)

// counterState implements CSS counters (CSS Lists 3 §4) during the
// document-order box tree walk.
type counterState struct {
	stacks map[string][]counterInst
	log    []counterLog // instantiation log for scope exit
	pseudo []int        // log lengths at pseudo-element entry
}

type counterInst struct {
	value    int
	owner    *dom.Node // scope: children of owner (the parent of the element that created it)
	reversed bool
}

type counterLog struct {
	name  string
	owner *dom.Node
}

const (
	maxCounterNames = 1024
	maxCounterDepth = 256
)

func (c *counterState) ensure() {
	if c.stacks == nil {
		c.stacks = map[string][]counterInst{}
	}
}

// instantiate creates a counter named name on element el (scope owner =
// el's parent).
func (c *counterState) instantiate(name string, el *dom.Node, v int, reversed bool) {
	c.ensure()
	owner := el.Parent
	st := c.stacks[name]
	if n := len(st); n > 0 && st[n-1].owner == owner && owner != nil {
		// a sibling already created it: replace
		st[n-1] = counterInst{value: v, owner: owner, reversed: reversed}
		return
	}
	if len(c.stacks) > maxCounterNames && st == nil {
		return
	}
	if len(st) >= maxCounterDepth {
		return
	}
	c.stacks[name] = append(st, counterInst{value: v, owner: owner, reversed: reversed})
	c.log = append(c.log, counterLog{name, owner})
}

func (c *counterState) top(name string) *counterInst {
	st := c.stacks[name]
	if len(st) == 0 {
		return nil
	}
	return &st[len(st)-1]
}

// enter applies counter-reset / -increment / -set of element el, plus the
// HTML list-item counter rules.
func (c *counterState) enter(el *dom.Node, cs *css.ComputedStyle, bd *builder) {
	c.ensure()
	resets := cs.CounterReset
	incs := cs.CounterIncrement
	sets := cs.CounterSet
	// HTML: <ol start reversed>
	if el.IsHTMLElement("ol") || el.IsHTMLElement("ul") || el.IsHTMLElement("menu") {
		reversed := el.IsHTMLElement("ol") && el.HasAttribute("reversed")
		hasReset := false
		for _, r := range resets {
			if r.Name == "list-item" {
				hasReset = true
			}
		}
		if hasReset || reversed || el.HasAttribute("start") {
			start := 1
			if reversed {
				start = countListItems(el, bd)
			}
			if el.IsHTMLElement("ol") {
				if v, ok := el.GetAttribute("start"); ok {
					if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
						start = clampInt(i)
					}
				}
			}
			init := start - 1
			if reversed {
				init = start + 1
			}
			c.instantiate("list-item", el, init, reversed)
			nr := resets[:0:0]
			for _, r := range resets {
				if r.Name != "list-item" {
					nr = append(nr, r)
				}
			}
			resets = nr
		}
	}
	for _, r := range resets {
		v := r.Value
		if !r.HasValue {
			v = 0
		}
		c.instantiate(r.Name, el, clampInt(v), r.Reversed)
	}
	listItem := cs.Display.ListItem
	incList := false
	for _, in := range incs {
		if in.Name == "list-item" {
			incList = true
		}
		t := c.top(in.Name)
		if t == nil {
			c.instantiate(in.Name, el, 0, false)
			t = c.top(in.Name)
		}
		if t != nil {
			t.value = clampInt(t.value + in.Value)
		}
	}
	if listItem && !incList {
		t := c.top("list-item")
		if t == nil {
			c.instantiate("list-item", el, 0, false)
			t = c.top("list-item")
		}
		if t != nil {
			if t.reversed {
				t.value--
			} else {
				t.value++
			}
		}
	}
	if listItem && el.IsHTMLElement("li") {
		if v, ok := el.GetAttribute("value"); ok {
			if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				sets = append(sets[:len(sets):len(sets)], css.CounterOp{Name: "list-item", Value: clampInt(i), HasValue: true})
			}
		}
	}
	for _, s := range sets {
		t := c.top(s.Name)
		if t == nil {
			c.instantiate(s.Name, el, 0, false)
			t = c.top(s.Name)
		}
		if t != nil {
			t.value = clampInt(s.Value)
		}
	}
}

func clampInt(i int) int {
	if i > 1<<30 {
		return 1 << 30
	}
	if i < -(1 << 30) {
		return -(1 << 30)
	}
	return i
}

func countListItems(ol *dom.Node, bd *builder) int {
	n := 0
	for c := ol.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != dom.ElementNode {
			continue
		}
		if cs := bd.r.Style(c); cs != nil && cs.Display.ListItem {
			n++
		}
	}
	return n
}

// leave pops counters whose scope ends with element el (instances owned by
// el, i.e. created by its children).
func (c *counterState) leave(el *dom.Node) {
	for len(c.log) > 0 {
		e := c.log[len(c.log)-1]
		if e.owner != el {
			break
		}
		c.log = c.log[:len(c.log)-1]
		st := c.stacks[e.name]
		if len(st) > 0 {
			c.stacks[e.name] = st[:len(st)-1]
		}
	}
}

func (c *counterState) enterPseudo(cs *css.ComputedStyle) {
	c.pseudo = append(c.pseudo, len(c.log))
	// counter-increment on ::before/::after (rare) applies to the pseudo
	for _, in := range cs.CounterIncrement {
		if t := c.top(in.Name); t != nil {
			t.value = clampInt(t.value + in.Value)
		}
	}
}

func (c *counterState) leavePseudo() {
	if len(c.pseudo) > 0 {
		c.pseudo = c.pseudo[:len(c.pseudo)-1]
	}
}

func (c *counterState) value(name string) int {
	if t := c.top(name); t != nil {
		return t.value
	}
	return 0
}

func (c *counterState) values(name string) []int {
	st := c.stacks[name]
	if len(st) == 0 {
		return []int{0}
	}
	out := make([]int, len(st))
	for i, s := range st {
		out[i] = s.value
	}
	return out
}

// ---------------------------------------------------------------------------
// counter styles

// markerText returns the ::marker string for list-style-type lt.
func markerText(lt css.CounterStyleRef, v int) string {
	if lt.None {
		return ""
	}
	if lt.IsString {
		return lt.Str
	}
	switch lt.Name {
	case "disc":
		return "\u2022 "
	case "circle":
		return "\u25e6 "
	case "square":
		return "\u25aa "
	case "disclosure-open":
		return "\u25be "
	case "disclosure-closed":
		return "\u25b8 "
	case "none":
		return ""
	}
	return formatCounter(v, lt) + ". "
}

// formatCounter formats v in counter style st.
func formatCounter(v int, st css.CounterStyleRef) string {
	if st.None {
		return ""
	}
	if st.IsString {
		return st.Str
	}
	switch st.Name {
	case "", "decimal":
		return strconv.Itoa(v)
	case "decimal-leading-zero":
		if v >= 0 && v < 10 {
			return "0" + strconv.Itoa(v)
		}
		return strconv.Itoa(v)
	case "lower-roman":
		return roman(v, false)
	case "upper-roman":
		return roman(v, true)
	case "lower-alpha", "lower-latin":
		return alphabetic(v, "abcdefghijklmnopqrstuvwxyz")
	case "upper-alpha", "upper-latin":
		return alphabetic(v, "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	case "lower-greek":
		return alphabetic(v, "αβγδεζηθικλμνξοπρστυφχψω")
	case "disc":
		return "\u2022"
	case "circle":
		return "\u25e6"
	case "square":
		return "\u25aa"
	case "disclosure-open":
		return "\u25be"
	case "disclosure-closed":
		return "\u25b8"
	case "armenian", "upper-armenian", "lower-armenian", "georgian":
		if v >= 1 && v <= 9999 {
			return additive(v, st.Name)
		}
		return strconv.Itoa(v)
	case "cjk-decimal":
		digits := []rune("〇一二三四五六七八九")
		s := strconv.Itoa(v)
		var sb strings.Builder
		for _, ch := range s {
			if ch >= '0' && ch <= '9' {
				sb.WriteRune(digits[ch-'0'])
			} else {
				sb.WriteRune(ch)
			}
		}
		return sb.String()
	case "hebrew":
		if v >= 1 && v <= 10999 {
			return additive(v, "hebrew")
		}
	case "arabic-indic":
		return numeric(v, []rune("٠١٢٣٤٥٦٧٨٩"))
	case "devanagari":
		return numeric(v, []rune("०१२३४५६७८९"))
	case "persian":
		return numeric(v, []rune("۰۱۲۳۴۵۶۷۸۹"))
	}
	return strconv.Itoa(v)
}

func numeric(v int, digits []rune) string {
	s := strconv.Itoa(v)
	var sb strings.Builder
	for _, ch := range s {
		if ch >= '0' && ch <= '9' {
			sb.WriteRune(digits[ch-'0'])
		} else {
			sb.WriteRune(ch)
		}
	}
	return sb.String()
}

func roman(v int, upper bool) string {
	if v <= 0 || v >= 4000 {
		return strconv.Itoa(v)
	}
	vals := []int{1000, 900, 500, 400, 100, 90, 50, 40, 10, 9, 5, 4, 1}
	syms := []string{"m", "cm", "d", "cd", "c", "xc", "l", "xl", "x", "ix", "v", "iv", "i"}
	var sb strings.Builder
	for i, n := range vals {
		for v >= n {
			sb.WriteString(syms[i])
			v -= n
		}
	}
	if upper {
		return strings.ToUpper(sb.String())
	}
	return sb.String()
}

func alphabetic(v int, alphabet string) string {
	if v <= 0 {
		return strconv.Itoa(v)
	}
	letters := []rune(alphabet)
	n := len(letters)
	var out []rune
	for v > 0 && len(out) < 64 {
		v--
		out = append([]rune{letters[v%n]}, out...)
		v /= n
	}
	return string(out)
}

func additive(v int, system string) string {
	type sym struct {
		v int
		s string
	}
	var table []sym
	switch system {
	case "georgian":
		table = []sym{{10000, "ჵ"}, {9000, "ჰ"}, {8000, "ჯ"}, {7000, "ჴ"}, {6000, "ხ"}, {5000, "ჭ"}, {4000, "წ"}, {3000, "ძ"}, {2000, "ც"}, {1000, "ჩ"}, {900, "შ"}, {800, "ყ"}, {700, "ღ"}, {600, "ქ"}, {500, "ფ"}, {400, "ჳ"}, {300, "ტ"}, {200, "ს"}, {100, "რ"}, {90, "ჟ"}, {80, "პ"}, {70, "ო"}, {60, "ჲ"}, {50, "ნ"}, {40, "მ"}, {30, "ლ"}, {20, "კ"}, {10, "ი"}, {9, "თ"}, {8, "ჱ"}, {7, "ზ"}, {6, "ვ"}, {5, "ე"}, {4, "დ"}, {3, "გ"}, {2, "ბ"}, {1, "ა"}}
	case "hebrew":
		table = []sym{{400, "ת"}, {300, "ש"}, {200, "ר"}, {100, "ק"}, {90, "צ"}, {80, "פ"}, {70, "ע"}, {60, "ס"}, {50, "נ"}, {40, "מ"}, {30, "ל"}, {20, "כ"}, {19, "יט"}, {18, "יח"}, {17, "יז"}, {16, "טז"}, {15, "טו"}, {10, "י"}, {9, "ט"}, {8, "ח"}, {7, "ז"}, {6, "ו"}, {5, "ה"}, {4, "ד"}, {3, "ג"}, {2, "ב"}, {1, "א"}}
	default: // armenian
		table = []sym{{9000, "Ք"}, {8000, "Փ"}, {7000, "Ւ"}, {6000, "Ց"}, {5000, "Ր"}, {4000, "Տ"}, {3000, "Վ"}, {2000, "Ս"}, {1000, "Ռ"}, {900, "Ջ"}, {800, "Պ"}, {700, "Չ"}, {600, "Ո"}, {500, "Շ"}, {400, "Ն"}, {300, "Յ"}, {200, "Մ"}, {100, "Ճ"}, {90, "Ղ"}, {80, "Ձ"}, {70, "Հ"}, {60, "Կ"}, {50, "Ծ"}, {40, "Խ"}, {30, "Լ"}, {20, "Ի"}, {10, "Ժ"}, {9, "Թ"}, {8, "Ը"}, {7, "Է"}, {6, "Զ"}, {5, "Ե"}, {4, "Դ"}, {3, "Գ"}, {2, "Բ"}, {1, "Ա"}}
	}
	var sb strings.Builder
	for _, s := range table {
		for v >= s.v {
			sb.WriteString(s.s)
			v -= s.v
		}
	}
	out := sb.String()
	if system == "lower-armenian" {
		return strings.ToLower(out)
	}
	return out
}
