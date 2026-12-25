package css

import (
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"browser/internal/whatwgurl"
)

const (
	maxCVDepth    = 128     // nesting of functions / simple blocks
	maxRuleDepth  = 32      // nesting of rules (at-rules, nested style rules)
	maxPreludeCVs = 1 << 15 // component values in one qualified rule prelude
)

// parser consumes a token slice following CSS Syntax 3 (with nesting).
type parser struct {
	toks          []Token
	pos           int
	sheet         *Stylesheet
	errors        int
	seenNonImport bool
	seenNonNS     bool
	singleRule    bool // ParseRule / ParseNestedRule: do not mutate sheet.Imports/Namespaces

	// compact declaration storage (declText): the preprocessed input, the
	// start of every token in it, a scratch buffer and the texts already
	// made (identical declaration blocks of a sheet share one string).
	// offs is nil when declarations are kept as parsed.
	in    []rune
	offs  []int32
	buf   []byte
	texts map[string]string
	// nameSets: the property name lists (lazyDecls.names) already seen
	nameSets map[string]string
}

var eofTok = Token{Type: EOFToken}

func newParser(src string) *parser {
	return &parser{toks: Tokenize(src)}
}

// compactRuleDecls makes author and user sheets keep the declarations of
// their style rules as source text instead of component values (see
// lazyDecls). On, except in tests that compare the two forms. Code outside
// this package must read the declarations of a style rule through
// StyleRule.Declarations, never through the Decls field
// (TestNoDirectDeclsReaders).
var compactRuleDecls atomic.Bool

func init() { compactRuleDecls.Store(true) }

// compactCheck, when set (tests), is called with every declaration text
// kept in place of the declarations ds.
var compactCheck func(text string, ds []Declaration)

// newSheetParser returns a parser for rules of sheet (which may be nil).
func newSheetParser(src string, sheet *Stylesheet) *parser {
	p := &parser{sheet: sheet}
	if sheet != nil && sheet.Origin != OriginUA && compactRuleDecls.Load() {
		p.toks, p.in, p.offs = tokenizeOffs(src)
	} else {
		p.toks = Tokenize(src)
	}
	return p
}

// maxInternedDeclText bounds the declaration texts a parser remembers for
// sharing (longer ones, and those past the table size, are not shared).
const (
	maxInternedDeclText  = 256
	maxInternedDeclTexts = 1 << 16
)

// appendDeclName adds the name of a declaration, as Declaration.Name has
// it, and a NUL to names (lazyDecls.names).
func appendDeclName(names []byte, name string) []byte {
	if !isCustomPropertyName(name) {
		name = asciiLower(name)
	}
	if names == nil {
		names = make([]byte, 0, len(name)+1+16)
	}
	names = append(names, name...)
	return append(names, 0)
}

// internNames returns the names of a run of n skipped declarations as a
// string shared between the rules of the sheet, or "" when names does not
// hold exactly n names.
func (p *parser) internNames(names []byte, n int) string {
	nul := 0
	for _, c := range names {
		if c == 0 {
			nul++
		}
	}
	if nul != n || n == 0 {
		return ""
	}
	if s, ok := p.nameSets[string(names)]; ok {
		return s
	}
	s := string(names)
	if len(p.nameSets) < maxInternedDeclTexts {
		if p.nameSets == nil {
			p.nameSets = make(map[string]string)
		}
		p.nameSets[s] = s
	}
	return s
}

// declText returns the source text of the tokens [from, to) (leading
// white space and comments dropped), or "" when the parser keeps no
// source offsets.
func (p *parser) declText(from, to int) string {
	if p.offs == nil || from < 0 || from >= len(p.offs) || to <= from || to > len(p.toks) {
		return ""
	}
	// White space at the end is not part of the last value: dropped when
	// the run ends at the "}" of its block (at the end of the input the
	// white space may be inside an unclosed block or function, where it
	// is part of the value). It is kept after tokens that would be read
	// differently at the end of the text (a "\\" delim before a newline
	// would be an escape, a bad string a string), that is, after all but
	// the plain ones.
	if to < len(p.toks) && p.toks[to].Type == RightBraceToken {
	trim:
		for to-2 >= from && p.toks[to-1].Type == WhitespaceToken {
			switch p.toks[to-2].Type {
			case IdentToken, NumberToken, PercentageToken, DimensionToken, HashToken, StringToken, URLToken,
				SemicolonToken, CommaToken, RightParenToken, RightBracketToken:
				to--
			default:
				break trim
			}
		}
	}
	a, b := int(p.offs[from]), len(p.in)
	if to < len(p.offs) {
		b = int(p.offs[to])
	}
	// the scan of a token starts before the comments that precede it
	for a < b {
		if isWS(p.in[a]) {
			a++
			continue
		}
		if p.in[a] == '/' && a+1 < b && p.in[a+1] == '*' {
			i := a + 2
			for i+1 < b && !(p.in[i] == '*' && p.in[i+1] == '/') {
				i++
			}
			if i+1 >= b {
				break
			}
			a = i + 2
			continue
		}
		break
	}
	if a >= b {
		return ""
	}
	buf := p.buf[:0]
	for _, r := range p.in[a:b] {
		if r < utf8.RuneSelf {
			buf = append(buf, byte(r))
		} else {
			buf = utf8.AppendRune(buf, r)
		}
	}
	p.buf = buf
	if len(buf) > maxInternedDeclText {
		return string(buf)
	}
	if s, ok := p.texts[string(buf)]; ok {
		return s
	}
	s := string(buf)
	if p.texts == nil {
		p.texts = make(map[string]string)
	}
	if len(p.texts) < maxInternedDeclTexts {
		p.texts[s] = s
	}
	return s
}

// parseDeclRun parses a declaration text made by declText back into its
// declarations.
func parseDeclRun(text string) []Declaration {
	sc := declScratchPool.Get().(*declScratch)
	sc.in = preprocessAppend(sc.in[:0], text)
	t := Tokenizer{in: sc.in}
	toks := sc.toks[:0]
	for {
		tok := t.Next()
		if tok.Type == EOFToken {
			break
		}
		toks = append(toks, tok)
	}
	p := parser{toks: toks}
	ds := declsOf(p.consumeBlockContents(pctx{depth: 1}))
	// the declarations hold copies of the tokens: the buffers can serve
	// again (cleared, so that they keep no string alive)
	if cap(toks) <= maxDeclScratch && cap(sc.in) <= 8*maxDeclScratch {
		clear(toks)
		sc.toks = toks[:0]
		declScratchPool.Put(sc)
	}
	return ds
}

// declScratch holds the input and token buffers of parseDeclRun, which
// runs once for every rule that matches an element.
type declScratch struct {
	in   []rune
	toks []Token
}

// maxDeclScratch is the largest token buffer (in tokens) kept for reuse.
const maxDeclScratch = 1024

var declScratchPool = sync.Pool{New: func() any { return new(declScratch) }}

func (p *parser) peek() Token {
	if p.pos < len(p.toks) {
		return p.toks[p.pos]
	}
	return eofTok
}

func (p *parser) next() Token {
	if p.pos < len(p.toks) {
		t := p.toks[p.pos]
		p.pos++
		return t
	}
	return eofTok
}

func (p *parser) skipWS() {
	for p.pos < len(p.toks) && p.toks[p.pos].Type == WhitespaceToken {
		p.pos++
	}
}

func mirror(t TokenType) TokenType {
	switch t {
	case LeftParenToken, FunctionToken:
		return RightParenToken
	case LeftBracketToken:
		return RightBracketToken
	case LeftBraceToken:
		return RightBraceToken
	}
	return EOFToken
}

// skipBlock consumes tokens up to and including the closer for an already
// consumed opener, without building a tree (used past the depth limit).
func (p *parser) skipBlock(closer TokenType) {
	stack := []TokenType{closer}
	for len(stack) > 0 {
		t := p.next()
		switch t.Type {
		case EOFToken:
			return
		case LeftParenToken, FunctionToken, LeftBracketToken, LeftBraceToken:
			stack = append(stack, mirror(t.Type))
		case stack[len(stack)-1]:
			stack = stack[:len(stack)-1]
		}
	}
}

func (p *parser) consumeCV(depth int) ComponentValue {
	t := p.next()
	switch t.Type {
	case LeftParenToken, LeftBracketToken, LeftBraceToken, FunctionToken:
		cv := ComponentValue{Token: t}
		closer := mirror(t.Type)
		if depth >= maxCVDepth {
			p.errors++
			p.skipBlock(closer)
			return cv
		}
		for {
			n := p.peek()
			if n.Type == EOFToken {
				return cv
			}
			if n.Type == closer {
				p.pos++
				return cv
			}
			cv.Children = append(cv.Children, p.consumeCV(depth+1))
		}
	}
	return ComponentValue{Token: t}
}

// skipCV is consumeCV without building the value: it moves over the same
// tokens and counts the same errors.
func (p *parser) skipCV(depth int) {
	if p.pos >= len(p.toks) {
		return
	}
	typ := p.toks[p.pos].Type
	p.pos++
	switch typ {
	case LeftParenToken, LeftBracketToken, LeftBraceToken, FunctionToken:
		closer := mirror(typ)
		if depth >= maxCVDepth {
			p.errors++
			p.skipBlock(closer)
			return
		}
		for p.pos < len(p.toks) {
			if p.toks[p.pos].Type == closer {
				p.pos++
				return
			}
			p.skipCV(depth + 1)
		}
	}
}

// skipDeclaration is consumeDeclarationMode(true, true) without building
// the declaration: it reports the same outcome, counts the same errors
// and, when it reports true, leaves the parser after the same token. It
// is used where declarations are kept as source text (pctx.textDecls);
// the two must stay in step (TestCompactDecls*, FuzzCompactDecls).
func (p *parser) skipDeclaration() bool {
	toks := p.toks
	if p.pos >= len(toks) || toks[p.pos].Type != IdentToken {
		return false
	}
	custom := isCustomPropertyName(toks[p.pos].Value)
	p.pos++
	p.skipWS()
	if p.pos >= len(toks) || toks[p.pos].Type != ColonToken {
		return false
	}
	p.pos++
	p.skipWS()
	// the top-level component values other than white space: how many
	// are {} blocks and how many are not, and what the last two are
	const (
		vNone = iota
		vOther
		vBlock
		vBang      // <delim "!">
		vImportant // <ident "important">
	)
	prev, last := vNone, vNone
	blocks, others := 0, 0
	sawBlock, sawOther := false, false
	for p.pos < len(toks) {
		t := &toks[p.pos]
		if t.Type == SemicolonToken || t.Type == RightBraceToken {
			break
		}
		if t.Type != WhitespaceToken {
			kind := vOther
			switch {
			case t.Type == LeftBraceToken:
				kind = vBlock
			case t.Type == DelimToken && t.Value == "!":
				kind = vBang
			case t.Type == IdentToken && strings.EqualFold(t.Value, "important"):
				kind = vImportant
			}
			if !custom {
				// the early rejection of consumeDeclarationMode
				switch {
				case kind == vBlock:
					if sawOther {
						return false
					}
					sawBlock = true
				case sawBlock && (kind == vBang || kind == vImportant):
				default:
					if sawBlock {
						return false
					}
					sawOther = true
				}
			}
			if kind == vBlock {
				blocks++
			} else {
				others++
			}
			prev, last = last, kind
		}
		p.skipCV(0)
	}
	if p.pos < len(toks) && toks[p.pos].Type == SemicolonToken {
		p.pos++
	}
	if custom {
		return true
	}
	if last == vImportant && prev == vBang {
		others -= 2 // "!important" is not part of the value
	}
	return blocks == 0 || others == 0
}

// ParseComponentValues parses src into a list of component values.
func ParseComponentValues(src string) []ComponentValue {
	p := newParser(src)
	var out []ComponentValue
	for p.peek().Type != EOFToken {
		out = append(out, p.consumeCV(0))
	}
	return out
}

// consumeBadDeclRemnants implements "consume the remnants of a bad declaration".
func (p *parser) consumeBadDeclRemnants(nested bool) {
	for {
		t := p.peek()
		switch t.Type {
		case EOFToken:
			return
		case SemicolonToken:
			p.pos++
			return
		case RightBraceToken:
			if nested {
				return
			}
			p.pos++
		default:
			p.consumeCV(0)
		}
	}
}

// consumeDeclaration tries to consume a declaration; ok=false means nothing
// was returned (caller may reparse as a rule).
func (p *parser) consumeDeclaration(nested bool) (Declaration, bool) {
	return p.consumeDeclarationMode(nested, false)
}

// consumeDeclarationMode is consumeDeclaration; with speculative set the
// caller rewinds on failure (block contents: declaration vs nested rule), so
// a failed declaration returns as soon as the outcome is known instead of
// consuming the remnants up to the next ';' or the end of the enclosing
// block. Without this a group rule holding n style rules is parsed in
// O(n^2): every rule would be scanned to the end of the block first.
func (p *parser) consumeDeclarationMode(nested, speculative bool) (Declaration, bool) {
	var d Declaration
	fail := func() (Declaration, bool) {
		if !speculative {
			p.consumeBadDeclRemnants(nested)
		}
		return d, false
	}
	t := p.peek()
	if t.Type != IdentToken {
		return fail()
	}
	p.pos++
	name := t.Value
	p.skipWS()
	if p.peek().Type != ColonToken {
		return fail()
	}
	p.pos++
	p.skipWS()
	custom := isCustomPropertyName(name)
	// speculative early rejection of a non-custom value that mixes a
	// top-level {} block with other tokens (see the check below); after the
	// block only whitespace and "!important" may follow.
	sawBlock, sawOther := false, false
	var val []ComponentValue
	for {
		n := p.peek()
		if n.Type == EOFToken || n.Type == SemicolonToken {
			break
		}
		if n.Type == RightBraceToken && nested {
			break
		}
		if speculative && !custom {
			switch {
			case n.Type == WhitespaceToken:
			case n.Type == LeftBraceToken:
				if sawOther {
					return d, false
				}
				sawBlock = true
			case sawBlock && (n.Delim('!') || (n.Type == IdentToken && strings.EqualFold(n.Value, "important"))):
			default:
				if sawBlock {
					return d, false
				}
				sawOther = true
			}
		}
		val = append(val, p.consumeCV(0))
	}
	if p.peek().Type == SemicolonToken {
		p.pos++
	}
	// !important
	val = trimWS(val)
	if n := len(val); n >= 2 {
		last := val[n-1]
		j := n - 2
		for j >= 0 && val[j].Type == WhitespaceToken {
			j--
		}
		if last.Type == IdentToken && strings.EqualFold(last.Value, "important") && j >= 0 && val[j].Delim('!') {
			d.Important = true
			val = trimWS(val[:j])
		}
	}
	if isCustomPropertyName(name) {
		d.Name = name
	} else {
		d.Name = asciiLower(name)
		// a top-level {} block is only allowed as the entire value
		hasBlock, other := false, false
		for _, cv := range val {
			if cv.Type == LeftBraceToken {
				hasBlock = true
			} else if cv.Type != WhitespaceToken {
				other = true
			}
		}
		if hasBlock && other {
			return d, false
		}
	}
	d.Value = val
	return d, true
}

func trimWS(v []ComponentValue) []ComponentValue {
	for len(v) > 0 && v[len(v)-1].Type == WhitespaceToken {
		v = v[:len(v)-1]
	}
	for len(v) > 0 && v[0].Type == WhitespaceToken {
		v = v[1:]
	}
	return v
}

func isCustomPropertyName(s string) bool { return len(s) >= 2 && s[0] == '-' && s[1] == '-' }

func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// blockItem is a run of declarations or a single rule inside a block.
type blockItem struct {
	decls []Declaration
	rule  Rule
	// from, to: the tokens of a run of declarations, from the first
	// token of its first declaration to the end of its last one.
	//
	// n > 0 with nil decls: a run of n declarations that were only
	// skipped over (pctx.textDecls), to be kept as source text. That
	// stands for the declarations only while the run is plain: between
	// from and to there are just declarations and bad declarations
	// without a block, so that parsing these tokens alone, in any
	// context, yields the same declarations (runDecls, parseDeclRun).
	//
	// names: the names of those n declarations (appendDeclName).
	from, to int
	names    []byte
	n        int
	plain    bool
}

// notPlain records that something other than a declaration or a bad
// declaration without a block follows the open run of declarations, if
// there is one (a later declaration extends the run across it): a run
// that was only skipped over gets its declarations now.
func (p *parser) notPlain(items []blockItem) {
	n := len(items)
	if n == 0 || items[n-1].rule != nil || !items[n-1].plain {
		return
	}
	it := &items[n-1]
	it.plain = false
	if it.decls == nil {
		it.decls = p.runDecls(it.from, it.to)
	}
}

// runDecls parses the declarations of the plain run of tokens [from, to)
// (blockItem).
func (p *parser) runDecls(from, to int) []Declaration {
	if from < 0 || to > len(p.toks) || from >= to {
		return nil
	}
	q := parser{toks: p.toks[from:to:to]}
	return declsOf(q.consumeBlockContents(pctx{depth: 1}))
}

// declsOf returns the declarations of items, without the rules.
func declsOf(items []blockItem) []Declaration {
	if len(items) == 1 {
		return items[0].decls
	}
	var out []Declaration
	for _, it := range items {
		out = append(out, it.decls...)
	}
	return out
}

type pctx struct {
	depth       int
	parent      *StyleRule // enclosing style rule (nesting)
	inKeyframes bool
	// rulesOnly: the body of a conditional group rule outside any style
	// rule (top-level @media/@supports/...), a list of rules as in
	// Chromium: no declarations are tried, and ";" or "--x:" in a prelude
	// make only that rule invalid instead of swallowing the rest of the
	// block as a bad declaration.
	rulesOnly bool
	// textDecls: the body of a style rule, or of a group rule nested in
	// one. In a sheet that keeps the declarations of its rules as source
	// text (parser.offs) they are only skipped over here (blockItem).
	textDecls bool
}

// consumeBlockContents parses declarations and nested rules up to (not
// including) the closing '}' or EOF.
func (p *parser) consumeBlockContents(c pctx) []blockItem {
	var items []blockItem
	skip := c.textDecls && p.offs != nil
	for {
		t := p.peek()
		switch {
		case t.Type == WhitespaceToken, t.Type == SemicolonToken && !c.rulesOnly:
			p.pos++
		case t.Type == EOFToken, t.Type == RightBraceToken:
			return items
		case t.Type == AtKeywordToken:
			if r := p.consumeAtRule(c, true); r != nil {
				items = append(items, blockItem{rule: r})
			} else {
				p.notPlain(items)
			}
		case c.rulesOnly:
			if r := p.consumeQualifiedRule(c, true); r != nil {
				items = append(items, blockItem{rule: r})
			}
		default:
			mark := p.pos
			n := len(items)
			open := n > 0 && items[n-1].rule == nil // a run to extend
			if skip && (!open || items[n-1].plain && items[n-1].decls == nil) {
				if p.skipDeclaration() {
					if open {
						items[n-1].n++
						items[n-1].to = p.pos
						items[n-1].names = appendDeclName(items[n-1].names, p.toks[mark].Value)
					} else {
						items = append(items, blockItem{n: 1, from: mark, to: p.pos, plain: true,
							names: appendDeclName(nil, p.toks[mark].Value)})
					}
					continue
				}
			} else if d, ok := p.consumeDeclarationMode(true, true); ok {
				if open {
					items[n-1].decls = append(items[n-1].decls, d)
					items[n-1].to = p.pos
				} else {
					items = append(items, blockItem{decls: []Declaration{d}, from: mark, to: p.pos, plain: true})
				}
				continue
			}
			p.pos = mark
			if r := p.consumeQualifiedRule(c, true); r != nil {
				items = append(items, blockItem{rule: r})
			} else if p.hasBrace(mark, p.pos) {
				p.notPlain(items)
			}
		}
	}
}

// hasBrace reports whether a "{" is among the tokens [from, to).
func (p *parser) hasBrace(from, to int) bool {
	if to > len(p.toks) {
		to = len(p.toks)
	}
	for i := from; i < to; i++ {
		if p.toks[i].Type == LeftBraceToken {
			return true
		}
	}
	return false
}

// consumeBlock consumes "{ contents }" (the '{' is the next token).
func (p *parser) consumeBlock(c pctx) []blockItem {
	p.pos++ // '{'
	if c.depth >= maxRuleDepth {
		p.errors++
		p.skipBlock(RightBraceToken)
		return nil
	}
	c.depth++
	items := p.consumeBlockContents(c)
	if p.peek().Type == RightBraceToken {
		p.pos++
	}
	return items
}

// consumeRuleList consumes the top-level stylesheet contents.
func (p *parser) consumeRuleList() []Rule {
	var rules []Rule
	c := pctx{}
	for {
		t := p.peek()
		switch t.Type {
		case WhitespaceToken, CDOToken, CDCToken:
			p.pos++
		case EOFToken:
			return rules
		case AtKeywordToken:
			if r := p.consumeAtRule(c, false); r != nil {
				rules = append(rules, r)
				p.noteTopRule(r)
			}
		default:
			if r := p.consumeQualifiedRule(c, false); r != nil {
				rules = append(rules, r)
				p.noteTopRule(r)
			}
		}
	}
}

// noteTopRule tracks rule order so that @import / @namespace appearing after
// other rules are rejected.
func (p *parser) noteTopRule(r Rule) {
	switch r.(type) {
	case *ImportRule, *LayerStatementRule:
	case *NamespaceRule:
		p.seenNonImport = true
	default:
		p.seenNonImport = true
		p.seenNonNS = true
	}
}

// consumeQualifiedRule consumes a prelude and block; returns a *StyleRule
// (or *Keyframe inside @keyframes), or nil on error.
func (p *parser) consumeQualifiedRule(c pctx, nested bool) Rule {
	prelude := make([]ComponentValue, 0, 4)
	for {
		t := p.peek()
		switch t.Type {
		case EOFToken:
			p.errors++
			return nil
		case RightBraceToken:
			p.errors++
			if nested {
				return nil
			}
			p.pos++
			prelude = append(prelude, ComponentValue{Token: t})
			continue
		case SemicolonToken:
			if nested && !c.rulesOnly {
				p.errors++
				p.pos++
				return nil
			}
		case LeftBraceToken:
			// custom property ambiguity: "--x: {...}" is not a rule
			pr := trimWS(prelude)
			if len(pr) >= 2 && pr[0].Type == IdentToken && isCustomPropertyName(pr[0].Value) {
				k := 1
				for k < len(pr) && pr[k].Type == WhitespaceToken {
					k++
				}
				if k < len(pr) && pr[k].Type == ColonToken {
					p.errors++
					if nested && !c.rulesOnly {
						p.consumeBadDeclRemnants(true)
					} else {
						p.consumeBlock(c)
					}
					return nil
				}
			}
			if c.inKeyframes {
				items := p.consumeBlock(pctx{depth: c.depth})
				return p.makeKeyframe(pr, items)
			}
			return p.makeStyleRule(pr, c)
		}
		if len(prelude) >= maxPreludeCVs {
			p.errors++
			// Discard an oversized prelude and skip its block/remnants.
			for {
				nt := p.peek()
				switch nt.Type {
				case EOFToken:
					return nil
				case RightBraceToken:
					if nested {
						return nil
					}
					p.pos++
				case SemicolonToken:
					if nested && !c.rulesOnly {
						p.pos++
						return nil
					}
					p.pos++
				case LeftBraceToken:
					p.pos++
					p.skipBlock(RightBraceToken)
					return nil
				default:
					p.pos++
				}
			}
		}
		prelude = append(prelude, p.consumeCV(0))
	}
}

func (p *parser) makeStyleRule(prelude []ComponentValue, c pctx) Rule {
	var sels SelectorList
	var err error
	if c.parent != nil {
		sels, err = parseSelectorList(prelude, p.selCtx(), &nestCtx{parent: c.parent.Selectors, nested: true})
	} else {
		sels, err = parseSelectorList(prelude, p.selCtx(), nil)
	}
	text := prelude
	if err == nil {
		text = canonSelectorCommas(canonSelectorTokens(prelude, 0), 0) // selector_canon.go
	}
	rule := &StyleRule{SelectorText: SerializeValue(text), Selectors: sels, Parent: c.parent}
	inner := pctx{depth: c.depth, parent: rule, textDecls: true}
	items := p.consumeBlock(inner)
	if err != nil {
		p.errors++
		return nil
	}
	p.fillStyleRule(rule, items)
	return rule
}

func (p *parser) fillStyleRule(rule *StyleRule, items []blockItem) {
	for i := range items {
		it := &items[i]
		if it.rule == nil {
			if i == 0 {
				p.setRuleDecls(&rule.lazy, &rule.parsed, &rule.Decls, it)
				continue
			}
			nd := &NestedDeclarationsRule{Parent: rule}
			p.setRuleDecls(&nd.lazy, &nd.parsed, &nd.Decls, it)
			rule.Rules = append(rule.Rules, nd)
			continue
		}
		rule.Rules = append(rule.Rules, it.rule)
	}
}

// setRuleDecls gives a rule (its fields l, parsed and decls) the
// declarations of the run it. They are compiled now, or (author and user
// sheets) marked to be compiled on first match. UA sheets are shared by
// every page and are compiled now. A run that was only skipped over is
// kept as its source text (lazyDecls.src) and *decls stays nil.
func (p *parser) setRuleDecls(l *lazyDecls, parsed *[]propDecl, decls *[]Declaration, it *blockItem) {
	if it.decls == nil && it.n > 0 && it.plain {
		if text := p.declText(it.from, it.to); text != "" {
			if compactCheck != nil {
				compactCheck(text, p.runDecls(it.from, it.to))
			}
			l.base, l.src, l.n = p.sheet.BaseURL, text, uint32(it.n)
			l.names = p.internNames(it.names, it.n)
			l.pending.Store(true)
			return
		}
		it.decls = p.runDecls(it.from, it.to)
	}
	ds := it.decls
	*decls = ds
	if p.sheet == nil || p.sheet.Origin == OriginUA || len(ds) == 0 {
		*parsed = p.compileDecls(ds)
		return
	}
	l.base = p.sheet.BaseURL
	l.pending.Store(true)
}

func (p *parser) makeKeyframe(prelude []ComponentValue, items []blockItem) Rule {
	kf := &Keyframe{KeyText: SerializeValue(prelude)}
	ok := true
	for _, part := range splitCommas(prelude) {
		part = trimWS(part)
		if len(part) != 1 {
			ok = false
			break
		}
		t := part[0]
		switch {
		case t.Type == IdentToken && strings.EqualFold(t.Value, "from"):
			kf.Offsets = append(kf.Offsets, 0)
		case t.Type == IdentToken && strings.EqualFold(t.Value, "to"):
			kf.Offsets = append(kf.Offsets, 1)
		case t.Type == PercentageToken && t.Num >= 0 && t.Num <= 100:
			kf.Offsets = append(kf.Offsets, t.Num/100)
		default:
			ok = false
		}
	}
	if !ok || len(kf.Offsets) == 0 {
		p.errors++
		return nil
	}
	for _, it := range items {
		if it.rule == nil {
			for _, d := range it.decls {
				if d.Important { // !important is ignored in keyframes
					continue
				}
				kf.Decls = append(kf.Decls, d)
			}
		}
	}
	kf.parsed = p.compileDecls(kf.Decls)
	return kf
}

func splitCommas(v []ComponentValue) [][]ComponentValue {
	var out [][]ComponentValue
	start := 0
	for i, cv := range v {
		if cv.Type == CommaToken {
			out = append(out, v[start:i])
			start = i + 1
		}
	}
	return append(out, v[start:])
}

func (p *parser) selCtx() *selParseCtx {
	if p.sheet == nil {
		return nil
	}
	return &selParseCtx{namespaces: p.sheet.Namespaces, defaultNS: p.sheet.DefaultNamespace, hasDefault: p.sheet.DefaultNamespace != ""}
}

// consumeAtRule consumes an at-rule and interprets it.
func (p *parser) consumeAtRule(c pctx, nested bool) Rule {
	name := asciiLower(p.next().Value)
	var prelude []ComponentValue
	hasBlock := false
	for {
		t := p.peek()
		if t.Type == EOFToken {
			break
		}
		if t.Type == SemicolonToken {
			p.pos++
			break
		}
		if t.Type == RightBraceToken {
			if nested {
				break
			}
			p.pos++
			prelude = append(prelude, ComponentValue{Token: t})
			continue
		}
		if t.Type == LeftBraceToken {
			hasBlock = true
			break
		}
		prelude = append(prelude, p.consumeCV(0))
	}
	prelude = trimWS(prelude)
	r := p.interpretAtRule(name, prelude, hasBlock, c)
	return r
}

// groupBody parses a conditional group rule's block. Inside a style rule
// (nesting) bare declarations apply to the parent selector.
func (p *parser) groupBody(c pctx) []Rule {
	return p.groupBodyMode(c, c.parent == nil)
}

// groupBodyMode parses a group rule's body; rulesOnly: see pctx.
func (p *parser) groupBodyMode(c pctx, rulesOnly bool) []Rule {
	items := p.consumeBlock(pctx{depth: c.depth, parent: c.parent, rulesOnly: rulesOnly, textDecls: c.parent != nil})
	var rules []Rule
	for _, it := range items {
		if it.rule != nil {
			rules = append(rules, it.rule)
			continue
		}
		if c.parent == nil {
			p.errors++ // declarations not allowed at top level
			continue
		}
		nd := &NestedDeclarationsRule{Parent: c.parent}
		p.setRuleDecls(&nd.lazy, &nd.parsed, &nd.Decls, &it)
		rules = append(rules, nd)
	}
	return rules
}

func (p *parser) declBody(c pctx) []Declaration {
	items := p.consumeBlock(pctx{depth: c.depth})
	var decls []Declaration
	for _, it := range items {
		decls = append(decls, it.decls...)
	}
	return decls
}

func (p *parser) skipBody(c pctx, hasBlock bool) {
	if hasBlock {
		p.consumeBlock(pctx{depth: maxRuleDepth}) // skips without building
	}
}

func (p *parser) interpretAtRule(name string, prelude []ComponentValue, hasBlock bool, c pctx) Rule {
	switch name {
	case "media":
		if !hasBlock {
			p.errors++
			return nil
		}
		mq := ParseMediaQueryListCV(prelude)
		return &MediaRule{Media: mq, Rules: p.groupBody(c)}
	case "supports":
		if !hasBlock {
			p.errors++
			return nil
		}
		cond, ok := parseSupportsCondition(prelude)
		rules := p.groupBody(c)
		if !ok {
			p.errors++
			return nil
		}
		return &SupportsRule{ConditionText: SerializeValue(prelude), Condition: cond, Rules: rules}
	case "layer":
		if hasBlock {
			var nm []string
			if len(prelude) > 0 {
				names, ok := parseLayerNames(prelude)
				if !ok || len(names) != 1 {
					p.skipBody(c, true)
					p.errors++
					return nil
				}
				nm = names[0]
			}
			return &LayerBlockRule{Name: nm, Rules: p.groupBody(c)}
		}
		names, ok := parseLayerNames(prelude)
		if !ok || len(names) == 0 {
			p.errors++
			return nil
		}
		return &LayerStatementRule{Names: names}
	case "container":
		if !hasBlock {
			p.errors++
			return nil
		}
		cr, ok := parseContainerPrelude(prelude)
		cr.Rules = p.groupBody(c)
		if !ok {
			p.errors++
			return nil
		}
		return cr
	case "scope":
		if !hasBlock {
			p.errors++
			return nil
		}
		sr := &ScopeRule{}
		pr := prelude
		ok := true
		if len(pr) > 0 && pr[0].Type == LeftParenToken {
			sr.RootText = SerializeValue(pr[0].Children)
			var err error
			sr.Root, err = parseSelectorList(pr[0].Children, p.selCtx(), nil)
			if err != nil {
				ok = false
			}
			pr = trimWS(pr[1:])
		}
		if len(pr) > 0 && pr[0].Type == IdentToken && strings.EqualFold(pr[0].Value, "to") {
			pr = trimWS(pr[1:])
			if len(pr) > 0 && pr[0].Type == LeftParenToken {
				sr.LimitText = SerializeValue(pr[0].Children)
				var err error
				sr.Limit, err = parseSelectorList(pr[0].Children, p.selCtx(), nil)
				if err != nil {
					ok = false
				}
				pr = trimWS(pr[1:])
			} else {
				ok = false
			}
		}
		if len(pr) > 0 {
			ok = false
		}
		// declarations directly inside @scope are block contents (they
		// apply to :scope), so the body is not a plain rule list
		sr.Rules = p.groupBodyMode(c, false)
		if !ok {
			p.errors++
			return nil
		}
		return sr
	case "starting-style":
		if !hasBlock {
			return nil
		}
		return &StartingStyleRule{Rules: p.groupBody(c)}
	case "import":
		if hasBlock {
			p.skipBody(c, true)
			p.errors++
			return nil
		}
		if c.depth > 0 || c.parent != nil || p.seenNonImport {
			p.errors++
			return nil
		}
		return p.parseImport(prelude)
	case "namespace":
		if hasBlock {
			p.skipBody(c, true)
			return nil
		}
		if c.depth > 0 || c.parent != nil || p.seenNonNS {
			p.errors++
			return nil
		}
		return p.parseNamespace(prelude)
	case "font-face":
		if !hasBlock || len(prelude) != 0 {
			p.skipBody(c, hasBlock)
			p.errors++
			return nil
		}
		return p.makeFontFace(withoutTreeCounting(p.declBody(c)))
	case "keyframes", "-webkit-keyframes": // Chromium has no -moz-/-o- keyframes
		if !hasBlock || len(prelude) != 1 {
			p.skipBody(c, hasBlock)
			p.errors++
			return nil
		}
		var kname string
		switch prelude[0].Type {
		case IdentToken:
			kname = prelude[0].Value
			switch asciiLower(kname) {
			case "none", "initial", "inherit", "unset", "default", "revert", "revert-layer":
				p.skipBody(c, true)
				return nil
			}
		case StringToken:
			kname = prelude[0].Value
		default:
			p.skipBody(c, true)
			return nil
		}
		kr := &KeyframesRule{Name: kname}
		items := p.consumeBlock(pctx{depth: c.depth, inKeyframes: true})
		for _, it := range items {
			if kf, ok := it.rule.(*Keyframe); ok {
				kr.Keyframes = append(kr.Keyframes, kf)
			}
		}
		return kr
	case "page":
		if !hasBlock {
			return nil
		}
		return &PageRule{Selector: SerializeValue(prelude), Decls: withoutTreeCounting(p.declBody(c))}
	case "property":
		if !hasBlock || len(prelude) != 1 || prelude[0].Type != IdentToken || !isCustomPropertyName(prelude[0].Value) {
			p.skipBody(c, hasBlock)
			return nil
		}
		pr := &PropertyRule{Name: prelude[0].Value}
		gotSyntax, gotInherits := false, false
		for _, d := range p.declBody(c) {
			switch d.Name {
			case "syntax":
				v := trimWS(d.Value)
				if len(v) == 1 && v[0].Type == StringToken {
					pr.Syntax = strings.TrimSpace(v[0].Value)
					gotSyntax = true
				}
			case "inherits":
				v := trimWS(d.Value)
				if len(v) == 1 && v[0].Type == IdentToken {
					switch asciiLower(v[0].Value) {
					case "true":
						pr.Inherits, gotInherits = true, true
					case "false":
						pr.Inherits, gotInherits = false, true
					}
				}
			case "initial-value":
				pr.InitialValue = trimWS(d.Value)
				pr.HasInitial = true
			}
		}
		if !gotSyntax || !gotInherits || (pr.Syntax != "*" && !pr.HasInitial) {
			return nil
		}
		return pr
	case "position-try":
		pr := trimWS(prelude)
		if !hasBlock || len(pr) != 1 || !isDashedIdent(&pr[0]) {
			p.skipBody(c, hasBlock)
			p.errors++
			return nil
		}
		return newPositionTryRule(pr[0].Value, withoutTreeCounting(p.declBody(c))) // anchor_props.go
	case "counter-style":
		if !hasBlock || len(prelude) != 1 || prelude[0].Type != IdentToken {
			p.skipBody(c, hasBlock)
			return nil
		}
		return &CounterStyleRule{Name: prelude[0].Value, Decls: withoutTreeCounting(p.declBody(c))}
	case "charset":
		return nil
	}
	ur := &UnknownAtRule{Name: name, Prelude: prelude, HasBlock: hasBlock}
	if hasBlock {
		// keep raw block content
		cv := p.consumeCV(0)
		ur.Block = cv.Children
	}
	return ur
}

func parseLayerNames(v []ComponentValue) ([][]string, bool) {
	var out [][]string
	for _, part := range splitCommas(v) {
		part = trimWS(part)
		if len(part) == 0 {
			return nil, false
		}
		var name []string
		expectIdent := true
		for _, cv := range part {
			if expectIdent {
				if cv.Type != IdentToken {
					return nil, false
				}
				switch asciiLower(cv.Value) {
				case "initial", "inherit", "unset", "revert", "revert-layer", "default":
					return nil, false
				}
				name = append(name, cv.Value)
				expectIdent = false
			} else {
				if !cv.Delim('.') {
					return nil, false
				}
				expectIdent = true
			}
		}
		if expectIdent {
			return nil, false
		}
		out = append(out, name)
	}
	return out, true
}

func (p *parser) resolveURL(ref string) string {
	if p.sheet == nil || p.sheet.BaseURL == "" {
		return ref
	}
	return ResolveURL(p.sheet.BaseURL, ref)
}

// ResolveURL resolves ref against base using WHATWG URL parsing; on error
// "" is returned so an invalid or unresolvable relative reference (including
// against an opaque base such as data: or blob:) is never re-resolved against
// a different origin's base URL. Plain "about:blank" documents keep ref for
// synthetic/in-memory callers.
func ResolveURL(base, ref string) string {
	if base == "" {
		return ref
	}
	b, ok := whatwgurl.Parse(base, nil)
	if !ok {
		return ""
	}
	if u, ok := whatwgurl.Parse(ref, b); ok {
		return u.String()
	}
	if b.Opaque && b.String() == "about:blank" {
		return ref
	}
	return ""
}

func (p *parser) parseImport(prelude []ComponentValue) Rule {
	if len(prelude) == 0 {
		return nil
	}
	ir := &ImportRule{}
	first := prelude[0]
	switch {
	case first.Type == StringToken || first.Type == URLToken:
		ir.Href = first.Value
	case first.IsFunction("url") || first.IsFunction("src"):
		args := trimWS(first.Children)
		if len(args) != 1 || args[0].Type != StringToken {
			return nil
		}
		ir.Href = args[0].Value
	default:
		return nil
	}
	ir.URL = p.resolveURL(ir.Href)
	rest := trimWS(prelude[1:])
	if len(rest) > 0 {
		if rest[0].Type == IdentToken && strings.EqualFold(rest[0].Value, "layer") {
			ir.HasLayer = true
			rest = trimWS(rest[1:])
		} else if rest[0].IsFunction("layer") {
			names, ok := parseLayerNames(trimWS(rest[0].Children))
			if !ok || len(names) != 1 {
				return nil
			}
			ir.HasLayer = true
			ir.Layer = names[0]
			rest = trimWS(rest[1:])
		}
	}
	if len(rest) > 0 && rest[0].IsFunction("supports") {
		args := trimWS(rest[0].Children)
		ir.SupportsText = SerializeValue(args)
		cond, ok := parseSupportsCondition(args)
		if !ok {
			// a bare declaration is allowed: supports(display: grid)
			cond, ok = parseSupportsCondition([]ComponentValue{{Token: Token{Type: LeftParenToken}, Children: args}})
		}
		if !ok {
			cond = &SupportsCondition{Kind: SupportsFalse}
		}
		ir.Supports = cond
		rest = trimWS(rest[1:])
	}
	ir.Media = ParseMediaQueryListCV(rest)
	if p.sheet != nil && !p.singleRule {
		p.sheet.Imports = append(p.sheet.Imports, ir)
	}
	return ir
}

func (p *parser) parseNamespace(prelude []ComponentValue) Rule {
	nr := &NamespaceRule{}
	v := prelude
	if len(v) > 0 && v[0].Type == IdentToken {
		nr.Prefix = v[0].Value
		v = trimWS(v[1:])
	}
	if len(v) != 1 {
		return nil
	}
	switch {
	case v[0].Type == StringToken || v[0].Type == URLToken:
		nr.URI = v[0].Value
	case v[0].IsFunction("url"):
		a := trimWS(v[0].Children)
		if len(a) != 1 || a[0].Type != StringToken {
			return nil
		}
		nr.URI = a[0].Value
	default:
		return nil
	}
	if p.sheet != nil && !p.singleRule {
		if p.sheet.Namespaces == nil {
			p.sheet.Namespaces = map[string]string{}
		}
		if nr.Prefix == "" {
			p.sheet.DefaultNamespace = nr.URI
		} else {
			p.sheet.Namespaces[nr.Prefix] = nr.URI
		}
	}
	return nr
}

// ParseStylesheet parses a style sheet. It never fails; invalid constructs
// are dropped per the CSS error-recovery rules.
func ParseStylesheet(src string, baseURL string, origin Origin) *Stylesheet {
	sheet := &Stylesheet{BaseURL: baseURL, Origin: origin}
	p := newSheetParser(src, sheet)
	sheet.Rules = p.consumeRuleList()
	sheet.Errors = p.errors
	return sheet
}

func removeImport(s *Stylesheet, ir *ImportRule) {
	for i, x := range s.Imports {
		if x == ir {
			s.Imports = append(s.Imports[:i], s.Imports[i+1:]...)
			return
		}
	}
}

// ParseDeclarations parses a declaration list (e.g. a style="" attribute).
// Only valid declarations are returned; each is pre-compiled.
func ParseDeclarations(src string) []Declaration {
	return ParseDeclarationsMemo(src, nil)
}

// ParseDeclarationsMemo is ParseDeclarations, answering text that a
// DeclarationBlock sharing memo serialized with the declarations it was
// serialized from (see DeclMemo). A nil memo parses.
func ParseDeclarationsMemo(src string, memo *DeclMemo) []Declaration {
	if ds, ok := memo.lookup(src); ok {
		return ds
	}
	p := newParser(src)
	items := p.consumeBlockContents(pctx{depth: 1})
	var out []Declaration
	for _, it := range items {
		for _, d := range it.decls {
			d.compile()
			if d.valid > 0 {
				out = append(out, d)
			}
		}
	}
	return out
}

// parseRawDeclarations returns all syntactically valid declarations
// (including unknown properties).
func parseRawDeclarations(src string) []Declaration {
	p := newParser(src)
	items := p.consumeBlockContents(pctx{depth: 1})
	var out []Declaration
	for _, it := range items {
		out = append(out, it.decls...)
	}
	return out
}

// ParseRule parses a single rule (CSSOM insertRule). ok=false if src is not
// exactly one valid rule.
func ParseRule(src string, sheet *Stylesheet) (Rule, bool) {
	p := newSheetParser(src, sheet)
	p.singleRule = true
	rules := p.consumeRuleList()
	if len(rules) != 1 {
		return nil, false
	}
	return rules[0], true
}

// ParseNestedRule parses a single rule nested in the style rule parent
// (CSSOM insertRule into a style rule, selectorText of a nested rule):
// its selectors resolve & against parent's. ok=false if src is not
// exactly one valid rule.
func ParseNestedRule(src string, sheet *Stylesheet, parent *StyleRule) (Rule, bool) {
	if parent == nil {
		return ParseRule(src, sheet)
	}
	depth := 1
	for x := parent; x != nil; x = x.Parent {
		depth++
		if depth > maxRuleDepth {
			return nil, false
		}
	}
	p := newSheetParser(src, sheet)
	p.singleRule = true
	c := pctx{depth: depth, parent: parent}
	var r Rule
	for {
		t := p.peek()
		switch t.Type {
		case WhitespaceToken:
			p.pos++
			continue
		case EOFToken:
			return r, r != nil
		}
		if r != nil {
			return nil, false // more than one rule
		}
		start := p.pos
		if t.Type == AtKeywordToken {
			r = p.consumeAtRule(c, true)
		} else {
			r = p.consumeQualifiedRule(c, true)
		}
		if r == nil || p.pos == start {
			return nil, false
		}
	}
}

// SerializeValue serializes component values, inserting comments where two
// adjacent tokens would otherwise re-tokenize differently.
func SerializeValue(v []ComponentValue) string {
	var b strings.Builder
	var prev *Token
	writeCVs(&b, v, &prev)
	return trimCSS(b.String())
}

// trimCSS trims surrounding whitespace from serialized CSS without breaking
// a trailing escape: a final escaped space or backslash-newline (a
// <delim "\\">) keeps its whitespace character, or the value would turn
// into an escape of whatever follows it, e.g. the ";" in cssText (lab fuzz
// finding: such declarations did not round-trip).
func trimCSS(s string) string {
	t := strings.TrimSpace(s)
	if n := len(t) - len(strings.TrimRight(t, "\\")); n%2 == 1 {
		end := len(s) - len(strings.TrimLeftFunc(s, unicode.IsSpace)) + len(t)
		if end < len(s) && (s[end] == ' ' || s[end] == '\n') {
			t += s[end : end+1]
		}
	}
	return t
}

func writeCVs(b *strings.Builder, v []ComponentValue, prev **Token) {
	writeCVsDepth(b, v, prev, 0)
}

func writeCVsDepth(b *strings.Builder, v []ComponentValue, prev **Token, depth int) {
	if depth > maxCVDepth {
		return
	}
	for i := range v {
		cv := &v[i]
		if *prev != nil && needsComment(**prev, cv.Token) {
			b.WriteString("/**/")
		}
		cv.Token.write(b)
		*prev = &cv.Token // v outlives the serialization: no copy
		switch cv.Type {
		case FunctionToken, LeftParenToken, LeftBracketToken, LeftBraceToken:
			*prev = nil
			writeCVsDepth(b, trimWS(cv.Children), prev, depth+1)
			closer := closerToken(cv.Type)
			closer.write(b)
			*prev = closer
		}
	}
}

var closerTokens = [...]Token{{Type: RightParenToken}, {Type: RightBracketToken}, {Type: RightBraceToken}}

// closerToken returns the (shared, read-only) closing token of a block or
// function opened by t.
func closerToken(t TokenType) *Token {
	switch mirror(t) {
	case RightBracketToken:
		return &closerTokens[1]
	case RightBraceToken:
		return &closerTokens[2]
	}
	return &closerTokens[0]
}

func needsComment(a, b Token) bool {
	isDelimOf := func(t Token, s string) bool { return t.Type == DelimToken && t.Value == s }
	numLike := func(t Token) bool {
		return t.Type == NumberToken || t.Type == PercentageToken || t.Type == DimensionToken
	}
	identLike := func(t Token) bool {
		return t.Type == IdentToken || t.Type == FunctionToken || t.Type == URLToken || t.Type == BadURLToken
	}
	switch {
	case a.Type == IdentToken:
		return identLike(b) || isDelimOf(b, "-") || numLike(b) || b.Type == CDCToken || b.Type == LeftParenToken
	case a.Type == AtKeywordToken || a.Type == HashToken || a.Type == DimensionToken:
		return identLike(b) || isDelimOf(b, "-") || numLike(b) || b.Type == CDCToken
	case isDelimOf(a, "#") || isDelimOf(a, "-"):
		return identLike(b) || isDelimOf(b, "-") || numLike(b)
	case a.Type == NumberToken:
		return identLike(b) || numLike(b) || isDelimOf(b, "%")
	case isDelimOf(a, "@"):
		return identLike(b) || isDelimOf(b, "-") || b.Type == CDCToken
	case isDelimOf(a, ".") || isDelimOf(a, "+"):
		return numLike(b)
	case isDelimOf(a, "/"):
		return isDelimOf(b, "*")
	}
	return false
}
