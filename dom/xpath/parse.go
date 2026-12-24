package xpath

// Recursive descent parser for the XPath 1.0 grammar. Left-associative
// operator chains are flat lists (evaluated in loops), so only real
// nesting (parentheses, predicates, function arguments) recurses; it is
// capped at MaxDepth.

type axis uint8

const (
	axisChild axis = iota
	axisDescendant
	axisParent
	axisAncestor
	axisFollowingSibling
	axisPrecedingSibling
	axisFollowing
	axisPreceding
	axisAttribute
	axisNamespace
	axisSelf
	axisDescendantOrSelf
	axisAncestorOrSelf
)

var axisNames = map[string]axis{
	"child":              axisChild,
	"descendant":         axisDescendant,
	"parent":             axisParent,
	"ancestor":           axisAncestor,
	"following-sibling":  axisFollowingSibling,
	"preceding-sibling":  axisPrecedingSibling,
	"following":          axisFollowing,
	"preceding":          axisPreceding,
	"attribute":          axisAttribute,
	"namespace":          axisNamespace,
	"self":               axisSelf,
	"descendant-or-self": axisDescendantOrSelf,
	"ancestor-or-self":   axisAncestorOrSelf,
}

type testKind uint8

const (
	testAny     testKind = iota // node()
	testText                    // text()
	testComment                 // comment()
	testPI                      // processing-instruction('target'?)
	testName                    // name test (local "*": wildcard)
)

type nodeTest struct {
	kind  testKind
	local string // name test local name or "*"; PI target ("" any)
	ns    string // resolved namespace of a prefixed name test
	hasNS bool   // the name test had a prefix
}

// resultType is the static type of an expression (Chromium's
// Expression::ResultType), used to decide whether a predicate is
// positional.
type resultType uint8

const (
	rtNodeSet resultType = iota
	rtNumber
	rtString
	rtBoolean
)

type pred struct {
	e expr
	// listSensitive: the predicate depends on the context position or
	// size (a number, or a position()/last() call outside nested
	// paths): it blocks the '//' step merge.
	listSensitive bool
}

type step struct {
	axis  axis
	test  nodeTest
	preds []pred
}

type parser struct {
	toks    []token
	pos     int
	depth   int
	resolve Resolver
	err     error
}

type parseAbort struct{}

func (p *parser) fail(err error) {
	if p.err == nil {
		p.err = err
	}
	panic(parseAbort{})
}

func (p *parser) parse() (root expr, err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(parseAbort); !ok {
				panic(r)
			}
			root, err = nil, p.err
		}
	}()
	if p.peek().kind == tEOF {
		p.fail(syntaxErr())
	}
	root = p.parseExpr()
	if p.peek().kind != tEOF {
		p.fail(syntaxErr())
	}
	return root, nil
}

func (p *parser) peek() token { return p.toks[p.pos] }

func (p *parser) peekAt(i int) token {
	if p.pos+i < len(p.toks) {
		return p.toks[p.pos+i]
	}
	return token{kind: tEOF}
}

func (p *parser) advance() token {
	t := p.toks[p.pos]
	if t.kind != tEOF {
		p.pos++
	}
	return t
}

func (p *parser) isOp(s string) bool {
	t := p.peek()
	return t.kind == tOp && t.str == s
}

func (p *parser) expect(k tokKind) token {
	t := p.peek()
	if t.kind != k {
		p.fail(syntaxErr())
	}
	return p.advance()
}

func (p *parser) enter() {
	p.depth++
	if p.depth > MaxDepth {
		p.fail(&Error{ErrSyntax, "expression nested too deeply"})
	}
}

func (p *parser) leave() { p.depth-- }

func (p *parser) parseExpr() expr {
	p.enter()
	defer p.leave()
	return p.parseOr()
}

func (p *parser) parseOr() expr {
	first := p.parseAnd()
	if !p.isOp("or") {
		return first
	}
	terms := []expr{first}
	for p.isOp("or") {
		p.advance()
		terms = append(terms, p.parseAnd())
	}
	return newLogic(true, terms)
}

func (p *parser) parseAnd() expr {
	first := p.parseEquality()
	if !p.isOp("and") {
		return first
	}
	terms := []expr{first}
	for p.isOp("and") {
		p.advance()
		terms = append(terms, p.parseEquality())
	}
	return newLogic(false, terms)
}

func (p *parser) chain(next func() expr, ops ...string) expr {
	first := next()
	var c *chainExpr
	for {
		t := p.peek()
		matched := ""
		if t.kind == tOp {
			for _, o := range ops {
				if t.str == o {
					matched = o
					break
				}
			}
		}
		if matched == "" {
			break
		}
		p.advance()
		if c == nil {
			c = &chainExpr{first: first}
		}
		c.ops = append(c.ops, opOf(matched))
		c.rest = append(c.rest, next())
	}
	if c == nil {
		return first
	}
	c.finish()
	return c
}

func (p *parser) parseEquality() expr { return p.chain(p.parseRelational, "=", "!=") }
func (p *parser) parseRelational() expr {
	return p.chain(p.parseAdditive, "<", "<=", ">", ">=")
}
func (p *parser) parseAdditive() expr { return p.chain(p.parseMultiplicative, "+", "-") }
func (p *parser) parseMultiplicative() expr {
	return p.chain(p.parseUnary, "*", "div", "mod")
}

func (p *parser) parseUnary() expr {
	n := 0
	for p.isOp("-") {
		p.advance()
		n++
	}
	e := p.parseUnion()
	if n == 0 {
		return e
	}
	return &negExpr{x: e, odd: n%2 == 1, flags: flagsOf(e)}
}

func (p *parser) parseUnion() expr {
	first := p.parsePath()
	if !p.isOp("|") {
		return first
	}
	u := &unionExpr{terms: []expr{first}}
	for p.isOp("|") {
		p.advance()
		u.terms = append(u.terms, p.parsePath())
	}
	for _, t := range u.terms {
		u.flags |= flagsOf(t)
	}
	return u
}

// startsLocationPath reports whether the current token begins a
// location path (rather than a filter expression).
func (p *parser) startsLocationPath() bool {
	t := p.peek()
	switch t.kind {
	case tOp:
		return t.str == "/" || t.str == "//"
	case tDot, tDotDot, tAt, tAxis, tName, tNodeType:
		return true
	}
	return false
}

func (p *parser) startsStep() bool {
	switch p.peek().kind {
	case tDot, tDotDot, tAt, tAxis, tName, tNodeType:
		return true
	}
	return false
}

func descendantOrSelfStep() *step {
	return &step{axis: axisDescendantOrSelf, test: nodeTest{kind: testAny}}
}

func (p *parser) parsePath() expr {
	if p.startsLocationPath() {
		lp := &locationPath{}
		if p.isOp("/") {
			p.advance()
			lp.absolute = true
			if p.startsStep() {
				p.parseRelative(lp)
			}
			return lp
		}
		if p.isOp("//") {
			p.advance()
			lp.absolute = true
			lp.appendStep(descendantOrSelfStep())
			p.parseRelative(lp)
			return lp
		}
		p.parseRelative(lp)
		return lp
	}
	f := p.parseFilter()
	if p.isOp("/") || p.isOp("//") {
		lp := &locationPath{}
		if p.advance().str == "//" {
			lp.appendStep(descendantOrSelfStep())
		}
		p.parseRelative(lp)
		return &filterPath{filter: f, path: lp, flags: flagsOf(f)}
	}
	return f
}

func (p *parser) parseRelative(lp *locationPath) {
	lp.appendStep(p.parseStep())
	for p.isOp("/") || p.isOp("//") {
		if p.advance().str == "//" {
			lp.appendStep(descendantOrSelfStep())
		}
		lp.appendStep(p.parseStep())
	}
}

func (p *parser) parseStep() *step {
	t := p.peek()
	switch t.kind {
	case tDot:
		p.advance()
		return &step{axis: axisSelf, test: nodeTest{kind: testAny}}
	case tDotDot:
		p.advance()
		return &step{axis: axisParent, test: nodeTest{kind: testAny}}
	}
	s := &step{axis: axisChild}
	switch t.kind {
	case tAt:
		p.advance()
		s.axis = axisAttribute
	case tAxis:
		p.advance()
		a, ok := axisNames[t.str]
		if !ok {
			p.fail(syntaxErr())
		}
		s.axis = a
		p.expect(tColonColon)
	}
	s.test = p.parseNodeTest()
	for p.peek().kind == tLBracket {
		s.preds = append(s.preds, p.parsePredicate())
	}
	return s
}

func (p *parser) parseNodeTest() nodeTest {
	t := p.advance()
	switch t.kind {
	case tName:
		nt := nodeTest{kind: testName, local: t.str}
		if t.prefix != "" {
			uri, ok := "", false
			if p.resolve != nil {
				uri, ok = p.resolve(t.prefix)
			}
			if !ok {
				p.fail(&Error{ErrNamespace, "unresolvable namespace prefix"})
			}
			nt.ns, nt.hasNS = uri, true
		}
		return nt
	case tNodeType:
		p.expect(tLParen)
		var nt nodeTest
		switch t.str {
		case "node":
			nt.kind = testAny
		case "text":
			nt.kind = testText
		case "comment":
			nt.kind = testComment
		case "processing-instruction":
			nt.kind = testPI
			if p.peek().kind == tLiteral {
				nt.local = p.advance().str
			}
		}
		p.expect(tRParen)
		return nt
	}
	p.fail(syntaxErr())
	return nodeTest{}
}

func (p *parser) parsePredicate() pred {
	p.expect(tLBracket)
	e := p.parseExpr()
	p.expect(tRBracket)
	f := flagsOf(e)
	return pred{e: e, listSensitive: typeOf(e) == rtNumber || f&(flagPos|flagSize) != 0}
}

func (p *parser) parseFilter() expr {
	prim := p.parsePrimary()
	if p.peek().kind != tLBracket {
		return prim
	}
	f := &filterExpr{primary: prim, flags: flagsOf(prim)}
	for p.peek().kind == tLBracket {
		f.preds = append(f.preds, p.parsePredicate())
	}
	return f
}

func (p *parser) parsePrimary() expr {
	t := p.peek()
	switch t.kind {
	case tVar:
		p.advance()
		if t.prefix != "" {
			p.fail(syntaxErr()) // Chromium: no prefixed variables
		}
		return &literal{v: Value{Kind: StringKind}} // no variable bindings: ""
	case tLParen:
		p.advance()
		e := p.parseExpr()
		p.expect(tRParen)
		return e
	case tLiteral:
		p.advance()
		return &literal{v: Value{Kind: StringKind, Str: t.str}}
	case tNumber:
		p.advance()
		return &literal{v: Value{Kind: NumberKind, Num: t.num}}
	case tFunc:
		return p.parseCall()
	}
	p.fail(syntaxErr())
	return nil
}

func (p *parser) parseCall() expr {
	t := p.advance()
	p.expect(tLParen)
	p.enter()
	defer p.leave()
	var args []expr
	if p.peek().kind != tRParen {
		args = append(args, p.parseExpr())
		for p.peek().kind == tComma {
			p.advance()
			args = append(args, p.parseExpr())
		}
	}
	p.expect(tRParen)
	if t.prefix != "" {
		p.fail(syntaxErr())
	}
	def, ok := functions[t.str]
	if !ok || len(args) < def.min || def.max >= 0 && len(args) > def.max {
		p.fail(syntaxErr())
	}
	c := &callExpr{fn: def, args: args, flags: def.flags}
	for _, a := range args {
		c.flags |= flagsOf(a)
	}
	return c
}

// appendStep adds s to the path, merging "descendant-or-self::node()/
// child::X[p]" into "descendant::X[p]" when no predicate depends on the
// context list, as Chromium does (the merge changes the production order
// of the result to document order).
func (lp *locationPath) appendStep(s *step) {
	if n := len(lp.steps); n > 0 {
		prev := lp.steps[n-1]
		if prev.axis == axisDescendantOrSelf && prev.test.kind == testAny && len(prev.preds) == 0 &&
			s.axis == axisChild && !listSensitive(s.preds) {
			prev.axis = axisDescendant
			prev.test = s.test
			prev.preds = s.preds
			return
		}
	}
	lp.steps = append(lp.steps, s)
}

func listSensitive(ps []pred) bool {
	for _, p := range ps {
		if p.listSensitive {
			return true
		}
	}
	return false
}
