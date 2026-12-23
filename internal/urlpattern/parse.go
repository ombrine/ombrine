package urlpattern

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// Pattern string parsing and the conversion of part lists to regular
// expressions and back to pattern strings (URL Pattern Standard sections
// 2.1.4 - 2.3).

type partType uint8

// Part types, in increasing order of specificity (compareComponent
// relies on this order).
const (
	partFullWildcard partType = iota
	partSegmentWildcard
	partRegexp
	partFixed
)

type modifier uint8

// Modifiers, in increasing order of strictness (compareComponent relies
// on this order).
const (
	modZeroOrMore modifier = iota
	modOptional
	modOneOrMore
	modNone
)

type part struct {
	typ    partType
	value  string
	mod    modifier
	name   string
	prefix string
	suffix string
}

// options is the pattern "options" struct.
type options struct {
	delimiter  string // "" or one ASCII code point
	prefix     string // "" or one ASCII code point
	ignoreCase bool
	interrupt  func() bool // stops regexp execution (Options.Interrupt)
}

var (
	defaultOptions  = options{}
	hostnameOptions = options{delimiter: "."}
	pathnameOptions = options{delimiter: "/", prefix: "/"}
)

// encodeFn is an encoding callback.
type encodeFn func(string) (string, error)

const fullWildcardRegexp = ".*"

func segmentWildcardRegexp(o options) string {
	return "[^" + escapeRegexpString(o.delimiter) + "]+?"
}

type patternParser struct {
	tokens   []token
	encode   encodeFn
	segment  string
	parts    []part
	names    map[string]bool
	pending  strings.Builder
	index    int
	nextName int
}

// parsePattern implements "parse a pattern string".
func parsePattern(input string, o options, enc encodeFn) ([]part, error) {
	toks, err := tokenize([]rune(input), true)
	if err != nil {
		return nil, err
	}
	p := &patternParser{tokens: toks, encode: enc, segment: segmentWildcardRegexp(o), names: map[string]bool{}}
	for p.index < len(p.tokens) {
		charTok := p.try(tChar)
		nameTok := p.try(tName)
		reTok := p.tryRegexpOrWildcard(nameTok)
		if nameTok != nil || reTok != nil {
			prefix := ""
			if charTok != nil {
				prefix = charTok.value
			}
			if prefix != "" && prefix != o.prefix {
				p.pending.WriteString(prefix)
				prefix = ""
			}
			if err := p.flushPending(); err != nil {
				return nil, err
			}
			mod := p.tryModifier()
			if err := p.addPart(prefix, nameTok, reTok, "", mod); err != nil {
				return nil, err
			}
			continue
		}
		fixed := charTok
		if fixed == nil {
			fixed = p.try(tEscapedChar)
		}
		if fixed != nil {
			p.pending.WriteString(fixed.value)
			continue
		}
		if open := p.try(tOpen); open != nil {
			prefix := p.consumeText()
			nameTok = p.try(tName)
			reTok = p.tryRegexpOrWildcard(nameTok)
			suffix := p.consumeText()
			if p.try(tClose) == nil {
				return nil, errorf("missing '}' in pattern")
			}
			mod := p.tryModifier()
			if err := p.addPart(prefix, nameTok, reTok, suffix, mod); err != nil {
				return nil, err
			}
			continue
		}
		if err := p.flushPending(); err != nil {
			return nil, err
		}
		if p.try(tEnd) == nil {
			return nil, errorf("unexpected token in pattern")
		}
	}
	return p.parts, nil
}

func (p *patternParser) try(typ tokenType) *token {
	if p.index >= len(p.tokens) {
		return nil
	}
	t := &p.tokens[p.index]
	if t.typ != typ {
		return nil
	}
	p.index++
	return t
}

func (p *patternParser) tryModifier() *token {
	if t := p.try(tOtherModifier); t != nil {
		return t
	}
	return p.try(tAsterisk)
}

func (p *patternParser) tryRegexpOrWildcard(name *token) *token {
	t := p.try(tRegexp)
	if name == nil && t == nil {
		t = p.try(tAsterisk)
	}
	return t
}

func (p *patternParser) consumeText() string {
	var b strings.Builder
	for {
		t := p.try(tChar)
		if t == nil {
			t = p.try(tEscapedChar)
		}
		if t == nil {
			return b.String()
		}
		b.WriteString(t.value)
	}
}

func (p *patternParser) flushPending() error {
	if p.pending.Len() == 0 {
		return nil
	}
	enc, err := p.encode(p.pending.String())
	if err != nil {
		return err
	}
	p.pending.Reset()
	p.parts = append(p.parts, part{typ: partFixed, value: enc, mod: modNone})
	return nil
}

func (p *patternParser) addPart(prefix string, nameTok, reTok *token, suffix string, modTok *token) error {
	mod := modNone
	if modTok != nil {
		switch modTok.value {
		case "?":
			mod = modOptional
		case "*":
			mod = modZeroOrMore
		case "+":
			mod = modOneOrMore
		}
	}
	if nameTok == nil && reTok == nil && mod == modNone {
		p.pending.WriteString(prefix)
		return nil
	}
	if err := p.flushPending(); err != nil {
		return err
	}
	if nameTok == nil && reTok == nil {
		if prefix == "" {
			return nil
		}
		enc, err := p.encode(prefix)
		if err != nil {
			return err
		}
		p.parts = append(p.parts, part{typ: partFixed, value: enc, mod: mod})
		return nil
	}
	var reValue string
	switch {
	case reTok == nil:
		reValue = p.segment
	case reTok.typ == tAsterisk:
		reValue = fullWildcardRegexp
	default:
		reValue = reTok.value
	}
	typ := partRegexp
	if reValue == p.segment {
		typ, reValue = partSegmentWildcard, ""
	} else if reValue == fullWildcardRegexp {
		typ, reValue = partFullWildcard, ""
	}
	name := ""
	if nameTok != nil {
		name = nameTok.value
	} else if reTok != nil {
		name = strconv.Itoa(p.nextName)
		p.nextName++
	}
	if p.names[name] {
		return errorf("duplicate group name %q", name)
	}
	p.names[name] = true
	encPrefix, err := p.encode(prefix)
	if err != nil {
		return err
	}
	encSuffix, err := p.encode(suffix)
	if err != nil {
		return err
	}
	p.parts = append(p.parts, part{typ: typ, value: reValue, mod: mod, name: name, prefix: encPrefix, suffix: encSuffix})
	return nil
}

func modifierString(m modifier) string {
	switch m {
	case modZeroOrMore:
		return "*"
	case modOptional:
		return "?"
	case modOneOrMore:
		return "+"
	}
	return ""
}

// generateRegexp implements "generate a regular expression and name list".
func generateRegexp(parts []part, o options) (string, []string) {
	var b strings.Builder
	b.WriteByte('^')
	var names []string
	for i := range parts {
		pt := &parts[i]
		if pt.typ == partFixed {
			if pt.mod == modNone {
				b.WriteString(escapeRegexpString(pt.value))
			} else {
				b.WriteString("(?:")
				b.WriteString(escapeRegexpString(pt.value))
				b.WriteByte(')')
				b.WriteString(modifierString(pt.mod))
			}
			continue
		}
		names = append(names, pt.name)
		re := pt.value
		switch pt.typ {
		case partSegmentWildcard:
			re = segmentWildcardRegexp(o)
		case partFullWildcard:
			re = fullWildcardRegexp
		}
		if pt.prefix == "" && pt.suffix == "" {
			if pt.mod == modNone || pt.mod == modOptional {
				b.WriteByte('(')
				b.WriteString(re)
				b.WriteByte(')')
				b.WriteString(modifierString(pt.mod))
			} else {
				b.WriteString("((?:")
				b.WriteString(re)
				b.WriteByte(')')
				b.WriteString(modifierString(pt.mod))
				b.WriteByte(')')
			}
			continue
		}
		if pt.mod == modNone || pt.mod == modOptional {
			b.WriteString("(?:")
			b.WriteString(escapeRegexpString(pt.prefix))
			b.WriteByte('(')
			b.WriteString(re)
			b.WriteByte(')')
			b.WriteString(escapeRegexpString(pt.suffix))
			b.WriteByte(')')
			b.WriteString(modifierString(pt.mod))
			continue
		}
		b.WriteString("(?:")
		b.WriteString(escapeRegexpString(pt.prefix))
		b.WriteString("((?:")
		b.WriteString(re)
		b.WriteString(")(?:")
		b.WriteString(escapeRegexpString(pt.suffix))
		b.WriteString(escapeRegexpString(pt.prefix))
		b.WriteString("(?:")
		b.WriteString(re)
		b.WriteString("))*)")
		b.WriteString(escapeRegexpString(pt.suffix))
		b.WriteByte(')')
		if pt.mod == modZeroOrMore {
			b.WriteByte('?')
		}
	}
	b.WriteByte('$')
	return b.String(), names
}

func escapeRegexpString(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '.', '+', '*', '?', '^', '$', '{', '}', '(', ')', '[', ']', '|', '/', '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func escapePatternString(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '+', '*', '?', ':', '{', '}', '(', ')', '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func isASCIIDigit(c byte) bool { return c >= '0' && c <= '9' }

func firstRune(s string) rune {
	r, _ := utf8.DecodeRuneInString(s)
	if s == "" {
		return -1
	}
	return r
}

func lastRune(s string) rune {
	r, _ := utf8.DecodeLastRuneInString(s)
	if s == "" {
		return -1
	}
	return r
}

// generatePatternString implements "generate a pattern string".
func generatePatternString(parts []part, o options) string {
	var b strings.Builder
	for i := range parts {
		pt := &parts[i]
		var prev, next *part
		if i > 0 {
			prev = &parts[i-1]
		}
		if i < len(parts)-1 {
			next = &parts[i+1]
		}
		if pt.typ == partFixed {
			if pt.mod == modNone {
				b.WriteString(escapePatternString(pt.value))
				continue
			}
			b.WriteByte('{')
			b.WriteString(escapePatternString(pt.value))
			b.WriteByte('}')
			b.WriteString(modifierString(pt.mod))
			continue
		}
		customName := pt.name != "" && !isASCIIDigit(pt.name[0])
		needsGrouping := pt.suffix != "" || (pt.prefix != "" && pt.prefix != o.prefix)
		if !needsGrouping && customName && pt.typ == partSegmentWildcard && pt.mod == modNone &&
			next != nil && next.prefix == "" && next.suffix == "" {
			if next.typ == partFixed {
				if r := firstRune(next.value); r >= 0 && isValidNameCodePoint(r, false) {
					needsGrouping = true
				}
			} else {
				needsGrouping = next.name != "" && isASCIIDigit(next.name[0])
			}
		}
		if !needsGrouping && pt.prefix == "" && prev != nil && prev.typ == partFixed &&
			o.prefix != "" && lastRune(prev.value) == rune(o.prefix[0]) {
			needsGrouping = true
		}
		if needsGrouping {
			b.WriteByte('{')
		}
		b.WriteString(escapePatternString(pt.prefix))
		if customName {
			b.WriteByte(':')
			b.WriteString(pt.name)
		}
		switch {
		case pt.typ == partRegexp:
			b.WriteByte('(')
			b.WriteString(pt.value)
			b.WriteByte(')')
		case pt.typ == partSegmentWildcard && !customName:
			b.WriteByte('(')
			b.WriteString(segmentWildcardRegexp(o))
			b.WriteByte(')')
		case pt.typ == partFullWildcard:
			if !customName && (prev == nil || prev.typ == partFixed || prev.mod != modNone || needsGrouping || pt.prefix != "") {
				b.WriteByte('*')
			} else {
				b.WriteByte('(')
				b.WriteString(fullWildcardRegexp)
				b.WriteByte(')')
			}
		}
		if pt.typ == partSegmentWildcard && customName && pt.suffix != "" && isValidNameCodePoint(firstRune(pt.suffix), false) {
			b.WriteByte('\\')
		}
		b.WriteString(escapePatternString(pt.suffix))
		if needsGrouping {
			b.WriteByte('}')
		}
		b.WriteString(modifierString(pt.mod))
	}
	return b.String()
}
