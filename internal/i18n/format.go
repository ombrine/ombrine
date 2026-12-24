package i18n

import (
	"strings"
	"sync"
	"sync/atomic"
)

// Message syntax (a subset of ICU MessageFormat):
//
//	text {name} text
//	{n, plural, =0 {none} one {# item} other {# items}}
//	{kind, select, file {a file} other {a folder}}
//
// A "{" that does not start a well-formed placeholder is literal text, as
// is everything after a parse error. "#" inside a plural branch is the
// formatted number. Nesting is bounded (maxDepth) and so is the message
// length that gets parsed (maxMessage); messages come from our own
// catalogs, arguments are substituted and never parsed.

const (
	maxDepth   = 4
	maxMessage = 8 << 10
)

type nodeKind uint8

const (
	nText nodeKind = iota
	nArg
	nPlural
	nSelect
	nHash
)

type node struct {
	kind     nodeKind
	text     string // nText; the argument name otherwise
	branches []branch
}

type branch struct {
	key   string // "one", "other", "=0", a select value
	nodes []node
}

type message []node

var parseCache sync.Map // parseKey → message

type parseKey struct {
	l    Lang
	text string
}

func parsed(l Lang, text string) message {
	k := parseKey{l, text}
	if m, ok := parseCache.Load(k); ok {
		return m.(message)
	}
	m := parse(text)
	if cacheCount.Add(1) <= maxCached { // messages are literals: a bounded set, unless misused
		parseCache.Store(k, m)
	}
	return m
}

// maxCached bounds the parse caches (a caller passing dynamic text as a
// source must not grow them without limit).
const maxCached = 1 << 14

var cacheCount atomic.Int64

func parse(s string) message {
	if len(s) > maxMessage {
		return message{{kind: nText, text: s}}
	}
	p := &msgParser{s: s}
	nodes := p.nodes(0, false)
	if p.i < len(p.s) { // stray "}" at top level: keep it as text
		nodes = append(nodes, node{kind: nText, text: p.s[p.i:]})
	}
	return nodes
}

type msgParser struct {
	s string
	i int
}

// nodes parses until the end, or a "}" closing a branch when inBranch.
func (p *msgParser) nodes(depth int, inBranch bool) []node {
	var out []node
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			out = append(out, node{kind: nText, text: text.String()})
			text.Reset()
		}
	}
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == '}' && inBranch:
			flush()
			return out
		case c == '#' && inBranch:
			flush()
			out = append(out, node{kind: nHash})
			p.i++
		case c == '{':
			save := p.i
			if n, ok := p.placeholder(depth); ok {
				flush()
				out = append(out, n)
			} else {
				p.i = save + 1
				text.WriteByte('{')
			}
		default:
			text.WriteByte(c)
			p.i++
		}
	}
	flush()
	return out
}

func isNameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

func (p *msgParser) space() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\n' || p.s[p.i] == '\t') {
		p.i++
	}
}

func (p *msgParser) word() string {
	st := p.i
	for p.i < len(p.s) && (isNameByte(p.s[p.i]) || p.s[p.i] == '=' || p.s[p.i] == '-') {
		p.i++
	}
	return p.s[st:p.i]
}

// placeholder parses {name}, {name, plural, ...} or {name, select, ...}
// at p.i (a "{").
func (p *msgParser) placeholder(depth int) (node, bool) {
	p.i++ // {
	p.space()
	st := p.i
	for p.i < len(p.s) && isNameByte(p.s[p.i]) {
		p.i++
	}
	name := p.s[st:p.i]
	if name == "" {
		return node{}, false
	}
	p.space()
	if p.i < len(p.s) && p.s[p.i] == '}' {
		p.i++
		return node{kind: nArg, text: name}, true
	}
	if p.i >= len(p.s) || p.s[p.i] != ',' || depth >= maxDepth {
		return node{}, false
	}
	p.i++
	p.space()
	typ := p.word()
	var kind nodeKind
	switch typ {
	case "plural":
		kind = nPlural
	case "select":
		kind = nSelect
	default:
		return node{}, false
	}
	p.space()
	if p.i >= len(p.s) || p.s[p.i] != ',' {
		return node{}, false
	}
	p.i++
	n := node{kind: kind, text: name}
	for {
		p.space()
		if p.i >= len(p.s) {
			return node{}, false
		}
		if p.s[p.i] == '}' {
			p.i++
			break
		}
		key := p.word()
		if key == "" {
			return node{}, false
		}
		p.space()
		if p.i >= len(p.s) || p.s[p.i] != '{' {
			return node{}, false
		}
		p.i++
		body := p.nodes(depth+1, true)
		if p.i >= len(p.s) || p.s[p.i] != '}' {
			return node{}, false
		}
		p.i++
		n.branches = append(n.branches, branch{key: key, nodes: body})
		if len(n.branches) > 16 {
			return node{}, false
		}
	}
	if len(n.branches) == 0 {
		return node{}, false
	}
	return n, true
}

func argValue(args []any, name string) (any, bool) {
	for i := 0; i+1 < len(args); i += 2 {
		if k, ok := args[i].(string); ok && k == name {
			return args[i+1], true
		}
	}
	return nil, false
}

func (m message) render(l Lang, args []any) string {
	if len(m) == 1 && m[0].kind == nText {
		return m[0].text
	}
	var b strings.Builder
	renderNodes(&b, l, m, args, nil)
	return b.String()
}

// renderNodes writes nodes; hash is the plural argument "#" stands for.
func renderNodes(b *strings.Builder, l Lang, nodes []node, args []any, hash any) {
	for _, n := range nodes {
		switch n.kind {
		case nText:
			b.WriteString(n.text)
		case nHash:
			if hash != nil {
				b.WriteString(formatValue(l, hash))
			} else {
				b.WriteByte('#')
			}
		case nArg:
			if v, ok := argValue(args, n.text); ok {
				b.WriteString(formatValue(l, v))
			} else {
				b.WriteString("{" + n.text + "}")
			}
		case nPlural:
			v, _ := argValue(args, n.text)
			br := pickPlural(l, n.branches, v)
			if br != nil {
				renderNodes(b, l, br.nodes, args, v)
			}
		case nSelect:
			v, _ := argValue(args, n.text)
			s := formatValue(English, v)
			var pick, other *branch
			for i := range n.branches {
				switch n.branches[i].key {
				case s:
					pick = &n.branches[i]
				case "other":
					other = &n.branches[i]
				}
			}
			if pick == nil {
				pick = other
			}
			if pick != nil {
				renderNodes(b, l, pick.nodes, args, hash)
			}
		}
	}
}

func pickPlural(l Lang, brs []branch, v any) *branch {
	f, ok := toFloat(v)
	exact := ""
	if ok {
		exact = "=" + formatPlain(f)
	}
	var other, cat *branch
	c := PluralCategory(l, v)
	for i := range brs {
		switch brs[i].key {
		case exact:
			return &brs[i]
		case string(c):
			cat = &brs[i]
		case "other":
			other = &brs[i]
		}
	}
	if cat != nil {
		return cat
	}
	return other
}

// Placeholders returns the argument names a message uses (plural and
// select names included), each once, in order of appearance. The tests
// use it to check that translations keep the source's placeholders.
func Placeholders(text string) []string {
	var out []string
	seen := map[string]bool{}
	var walk func([]node)
	walk = func(ns []node) {
		for _, n := range ns {
			if n.kind == nText || n.kind == nHash {
				continue
			}
			if !seen[n.text] {
				seen[n.text] = true
				out = append(out, n.text)
			}
			for _, br := range n.branches {
				walk(br.nodes)
			}
		}
	}
	walk(parse(text))
	return out
}

// PluralKeys returns the branch keys of the plural placeholder name in
// text (nil if it has none).
func PluralKeys(text, name string) []string {
	var out []string
	var walk func([]node)
	walk = func(ns []node) {
		for _, n := range ns {
			if n.kind == nPlural && n.text == name {
				for _, br := range n.branches {
					out = append(out, br.key)
				}
			}
			for _, br := range n.branches {
				walk(br.nodes)
			}
		}
	}
	walk(parse(text))
	return out
}
