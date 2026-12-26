package syntax

import (
	"fmt"
	"strings"
)

// MaxDepth bounds parser recursion (nesting of expressions/statements).
const MaxDepth = 1000

// ParseOptions configures parsing.
type ParseOptions struct {
	Strict bool
	// Eval code options
	IsEval             bool
	AllowNewTarget     bool
	AllowSuperProperty bool
	AllowSuperCall     bool
	InClassFieldInit   bool // 'arguments' is an error
	AllowReturn        bool // for Function constructor body parsing
	InAsync            bool
	InGenerator        bool
	// PrivateNames visible from the enclosing context (for eval inside classes).
	PrivateNames map[string]bool
}

type label struct {
	name   string
	isLoop bool
}

type fnState struct {
	async, generator bool
	arrow            bool
	inFunc           bool
	superProp        bool
	superCall        bool
	newTarget        bool
	classField       bool
	labels           []label
	loopDepth        int
	breakDepth       int
	allowReturn      bool
	staticBlock      bool
	// position of first yield/await expression seen (for param checks)
	awaitPos, yieldPos int
	awaitIdent         int  // 1 + position of the first `await` used as an identifier (0: none)
	sawAwait           bool // an await expression or for-await occurred directly in this function
}

type classScope struct {
	parent   *classScope
	declared map[string]string // name -> kind ("field","method","get","set","getset")
	refs     []*PrivateName
}

type coverRef struct {
	initPos int // first CoverInitializedName
}

// Parser is a recursive-descent ECMAScript parser.
type Parser struct {
	idents  slab[Identifier]
	members slab[MemberExpr]

	lex            *Lexer
	src            *Source
	tok            Token
	prevEnd        int
	prevPos        int       // start of the previous token
	prevType       TokenType // its type
	strict         bool
	noIn           bool
	fn             *fnState
	cls            *classScope
	depth          int
	parens         map[Node]bool
	trailingSpread map[Node]bool
	opts           ParseOptions
	module         bool // module goal: await is reserved
	reqSet         map[string]struct{}
	mod            *ModuleInfo // module declarations being collected
	skip           map[int]*SkipFunc
	dropBody       bool // ParseModuleRequests: keep no statement trees
}

// ParseScript parses a classic script (or eval code).
func ParseScript(src *Source, opts ParseOptions) (prog *Program, err error) {
	p := newParser(src, opts)
	defer p.recoverErr(&err)
	prog = p.parseProgram()
	return prog, nil
}

func newParser(src *Source, opts ParseOptions) *Parser {
	p := &Parser{lex: NewLexer(src), src: src, opts: opts}
	p.strict = opts.Strict
	p.fn = &fnState{
		inFunc:      opts.AllowReturn,
		allowReturn: opts.AllowReturn,
		newTarget:   opts.AllowNewTarget,
		superProp:   opts.AllowSuperProperty,
		superCall:   opts.AllowSuperCall,
		classField:  opts.InClassFieldInit,
		async:       opts.InAsync,
		generator:   opts.InGenerator,
		awaitPos:    -1,
		yieldPos:    -1,
	}
	if opts.PrivateNames != nil {
		cs := &classScope{declared: map[string]string{}}
		for n := range opts.PrivateNames {
			cs.declared[n] = "field"
		}
		p.cls = cs
	}
	return p
}

func (p *Parser) recoverErr(err *error) {
	if r := recover(); r != nil {
		if e, ok := r.(*Error); ok {
			*err = e
			return
		}
		panic(r)
	}
}

// ParseFunctionParts parses the parameter list and body given to the
// Function constructor, validating each independently, and returns the
// resulting function.
func ParseFunctionParts(name, params, body string, async, generator bool) (f *Function, err error) {
	return ParseFunctionPartsInterruptible(name, params, body, async, generator, nil)
}

// ParseFunctionPartsInterruptible is ParseFunctionParts with an interrupt
// hook (see Source.Interrupt) installed on every source it parses.
func ParseFunctionPartsInterruptible(name, params, body string, async, generator bool, interrupt func() bool) (f *Function, err error) {
	// validate params alone
	prefix := "function"
	if async {
		prefix = "async function"
	}
	if generator {
		prefix += "*"
	}
	// validate pieces separately to prevent injection
	{
		ps := NewSource(name, "("+params+"\n)")
		ps.Interrupt = interrupt
		p := newParser(ps, ParseOptions{})
		p.fn = &fnState{async: async, generator: generator, inFunc: true, awaitPos: -1, yieldPos: -1}
		var perr error
		func() {
			defer p.recoverErr(&perr)
			p.next()
			fn := &Function{}
			p.expectP(PLParen)
			p.parseParams(fn)
			if p.tok.Type != TEOF {
				p.unexpected()
			}
		}()
		if perr != nil {
			return nil, perr
		}
		bs := NewSource(name, body)
		bs.Interrupt = interrupt
		p2 := newParser(bs, ParseOptions{AllowReturn: true, AllowNewTarget: true, InAsync: async, InGenerator: generator})
		func() {
			defer p2.recoverErr(&perr)
			p2.next()
			p2.parseDirectivesAndBody(func() bool { return p2.tok.Type == TEOF })
		}()
		if perr != nil {
			return nil, perr
		}
	}
	text := prefix + " anonymous(" + params + "\n) {\n" + body + "\n}"
	src := NewSource(name, text)
	src.Interrupt = interrupt
	p := newParser(src, ParseOptions{})
	defer p.recoverErr(&err)
	p.next()
	start := p.tok.Pos
	isAsync := false
	if p.isKw(KwAsync) {
		isAsync = true
		p.next()
	}
	p.expectKw(KwFunction)
	gen := p.eatP(PStar)
	nameTok := p.tok
	p.next()
	id := p.newIdent(nameTok.Pos, nameTok.End, "anonymous")
	f = p.parseFunctionRest(start, id, FuncNormal, isAsync, gen, true)
	if p.tok.Type != TEOF {
		p.unexpected()
	}
	return f, nil
}

// ---- token helpers ----

func (p *Parser) next() {
	p.src.Poll()
	p.prevEnd, p.prevPos, p.prevType = p.tok.End, p.tok.Pos, p.tok.Type
	p.lex.NextInto(&p.tok)
}

// callPos returns the position reported for a call whose "(" is the
// current token: the token before it when that is a name that can be
// called (an identifier, not a reserved word used as a property name),
// else the "(" itself. Stack traces of every engine following V8 show it.
func (p *Parser) callPos() int {
	if p.prevType == TName && p.prevPos < p.prevEnd && p.prevEnd <= len(p.src.Text) && !notCallableWord(p.src.Text[p.prevPos:p.prevEnd]) {
		return p.prevPos
	}
	return p.tok.Pos
}

// notCallableWord reports the reserved words that are not "callable"
// tokens for callPos.
func notCallableWord(s string) bool {
	if len(s) < 2 || len(s) > 10 || s[0] < 'b' || s[0] > 'w' {
		return false
	}
	switch s {
	case "break", "case", "catch", "class", "const", "continue", "debugger", "default", "delete", "do",
		"else", "enum", "export", "extends", "false", "finally", "for", "function", "if", "import", "in",
		"instanceof", "new", "null", "return", "switch", "this", "throw", "true", "try", "typeof", "var",
		"void", "while", "with":
		return true
	}
	return false
}

func (p *Parser) peek() Token {
	savePos, saveNL := p.lex.pos, p.lex.afterNewline
	t := p.lex.Next()
	p.lex.pos, p.lex.afterNewline = savePos, saveNL
	return t
}

func (p *Parser) peek2() (Token, Token) {
	savePos, saveNL := p.lex.pos, p.lex.afterNewline
	t1 := p.lex.Next()
	t2 := p.lex.Next()
	p.lex.pos, p.lex.afterNewline = savePos, saveNL
	return t1, t2
}

func (p *Parser) errorf(pos int, format string, args ...any) {
	line, col := p.src.Position(pos)
	panic(&Error{Msg: fmt.Sprintf(format, args...), File: p.src.Name, Pos: pos, Line: line, Col: col})
}

func (p *Parser) tokText(t Token) string {
	switch t.Type {
	case TEOF:
		return "end of input"
	case TPunct:
		return t.P.String()
	case TString:
		return "string"
	case TNumber:
		return "number"
	case TTemplate:
		return "template literal"
	}
	if t.End <= len(p.src.Text) && t.Pos <= t.End {
		return p.src.Text[t.Pos:t.End]
	}
	return "token"
}

func (p *Parser) unexpected() {
	p.errorf(p.tok.Pos, "%s", p.unexpectedMsg(p.tok))
}

// unexpectedMsg words the error for a token the grammar does not allow
// at its position the way V8 does (the text is observable by scripts).
func (p *Parser) unexpectedMsg(t Token) string {
	switch t.Type {
	case TEOF:
		return "Unexpected end of input"
	case TNumber, TBigInt:
		return "Unexpected number"
	case TString:
		return "Unexpected string"
	case TTemplate:
		return "Unexpected template string"
	case TRegExp:
		return "Unexpected regular expression"
	case TPrivateName:
		return "Unexpected identifier '" + p.tokText(t) + "'"
	case TName:
		k := t.Kw
		switch {
		case t.Escaped && (k.IsReserved() || k.IsStrictReserved()):
			return "Keyword must not contain escaped characters"
		case k == KwAwait || k == KwEnum:
			return "Unexpected reserved word"
		case k.IsStrictReserved() && p.strict:
			return "Unexpected strict mode reserved word"
		case k.IsReserved():
			return "Unexpected token '" + t.Value + "'"
		}
		return "Unexpected identifier '" + t.Value + "'"
	}
	return "Unexpected token '" + p.tokText(t) + "'"
}

// octalEscapeMsg is the strict mode error for the string literal at pos
// that holds a legacy octal escape or \8 / \9.
func (p *Parser) octalEscapeMsg(pos int) string {
	s := p.src.Text
	for i := pos + 1; i+1 < len(s) && s[i] != '\n'; i++ {
		if s[i] != '\\' {
			continue
		}
		i++
		switch c := s[i]; {
		case c == '8' || c == '9':
			return "\\8 and \\9 are not allowed in strict mode."
		case c >= '1' && c <= '7', c == '0' && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9':
			return "Octal escape sequences are not allowed in strict mode."
		}
	}
	return "Octal escape sequences are not allowed in strict mode."
}

// octalLiteralMsg is the strict mode error for a numeric literal with a
// leading zero.
func (p *Parser) octalLiteralMsg(t Token) string {
	if t.Pos <= t.End && t.End <= len(p.src.Text) && strings.ContainsAny(p.src.Text[t.Pos:t.End], "89") {
		return "Decimals with leading zeros are not allowed in strict mode."
	}
	return "Octal literals are not allowed in strict mode."
}

func (p *Parser) isP(x Punct) bool { return p.tok.Type == TPunct && p.tok.P == x }

func (p *Parser) eatP(x Punct) bool {
	if p.isP(x) {
		p.next()
		return true
	}
	return false
}

func (p *Parser) expectP(x Punct) {
	if !p.isP(x) {
		p.unexpected()
	}
	p.next()
}

func (p *Parser) isKw(k Keyword) bool {
	return p.tok.Type == TName && p.tok.Kw == k && !p.tok.Escaped
}

func (p *Parser) eatKw(k Keyword) bool {
	if p.isKw(k) {
		p.next()
		return true
	}
	return false
}

func (p *Parser) expectKw(k Keyword) {
	if !p.isKw(k) {
		p.unexpected()
	}
	p.next()
}

func (p *Parser) consumeSemi() {
	if p.eatP(PSemi) {
		return
	}
	if p.isP(PRBrace) || p.tok.Type == TEOF || p.tok.NewlineBefore {
		return
	}
	p.unexpected()
}

func (p *Parser) enter() {
	p.depth++
	if p.depth > MaxDepth {
		p.errorf(p.tok.Pos, "nesting too deep")
	}
}

func (p *Parser) leave() { p.depth-- }

func (p *Parser) span(start int) Span { return Span{start, p.prevEnd} }

// ---- identifiers ----

// isIdentToken reports whether the current token can be an identifier
// reference in the current context.
func (p *Parser) isIdentToken(t Token) bool {
	if t.Type != TName {
		return false
	}
	k := t.Kw
	if k.IsReserved() {
		return false
	}
	if p.strict && k.IsStrictReserved() {
		return false
	}
	if k == KwYield && (p.fn.generator || p.strict) {
		return false
	}
	if k == KwAwait && p.fn.async {
		return false
	}
	return true
}

func (p *Parser) checkIdentName(t Token, binding bool) {
	if t.Type != TName {
		p.unexpected()
	}
	k := t.Kw
	if k.IsReserved() {
		p.errorf(t.Pos, "%s", p.unexpectedMsg(t))
	}
	if p.strict && k.IsStrictReserved() {
		p.errorf(t.Pos, "%s", p.unexpectedMsg(t))
	}
	if k == KwYield && p.fn.generator {
		p.errorf(t.Pos, "%s", p.unexpectedMsg(t))
	}
	if k == KwAwait && (p.fn.async || p.fn.staticBlock || p.module) {
		p.errorf(t.Pos, "%s", p.unexpectedMsg(t))
	}
	if binding && p.strict && (k == KwEval || k == KwArguments) {
		p.errorf(t.Pos, "Unexpected eval or arguments in strict mode")
	}
	if !binding && k == KwArguments && p.fn.classField && !p.fn.inFuncNonArrowWithinField() {
		p.errorf(t.Pos, "'arguments' is not allowed in class field initializer or static initialization block")
	}
}

func (f *fnState) inFuncNonArrowWithinField() bool { return false }

func (p *Parser) parseBindingIdent() *Identifier {
	t := p.tok
	p.checkIdentName(t, true)
	if t.Kw == KwAwait && p.fn.awaitIdent == 0 {
		p.fn.awaitIdent = t.Pos + 1
	}
	p.next()
	return p.newIdent(t.Pos, t.End, t.Value)
}

func (p *Parser) parseIdentRef() *Identifier {
	t := p.tok
	p.checkIdentName(t, false)
	if t.Kw == KwAwait && p.fn.awaitIdent == 0 {
		// fine as identifier in scripts, but not in async arrow parameters
		p.fn.awaitIdent = t.Pos + 1
	}
	p.next()
	return p.newIdent(t.Pos, t.End, t.Value)
}

// ---- program ----

func (p *Parser) parseProgram() *Program {
	p.next()
	prog := &Program{Source: p.src, IsEval: p.opts.IsEval}
	prog.Start = 0
	prog.Body = p.parseDirectivesAndBody(func() bool { return p.tok.Type == TEOF })
	prog.Strict = p.strict
	prog.End = len(p.src.Text)
	return prog
}

// parseDirectivesAndBody parses a directive prologue followed by statements
// until done() returns true. It may switch p.strict on.
func (p *Parser) parseDirectivesAndBody(done func() bool) []Stmt {
	var body []Stmt
	directives := true
	octalPos := -1
	for !done() {
		if directives {
			if p.tok.Type == TString {
				tok := p.tok
				st := p.parseStatementListItem()
				body = append(body, st)
				es, ok := st.(*ExprStmt)
				if ok {
					if sl, ok := es.X.(*StringLiteral); ok && !p.parens[sl] && sl.Start == tok.Pos {
						raw := p.src.Text[tok.Pos:tok.End]
						if tok.Octal && octalPos < 0 {
							octalPos = tok.Pos
						}
						if raw == "'use strict'" || raw == `"use strict"` {
							if !p.strict {
								p.strict = true
								if octalPos >= 0 {
									p.errorf(octalPos, "%s", p.octalEscapeMsg(octalPos))
								}
							}
						}
						continue
					}
				}
				directives = false
				continue
			}
			directives = false
		}
		body = append(body, p.parseStatementListItem())
	}
	return body
}

// ---- statements ----

func (p *Parser) isLetDecl() bool {
	if !p.isKw(KwLet) {
		return false
	}
	nt := p.peek()
	if nt.Type == TPunct && (nt.P == PLBrack || nt.P == PLBrace) {
		return true
	}
	if nt.Type == TName {
		if nt.Kw == KwIn || nt.Kw == KwInstanceof {
			return false
		}
		if nt.Kw.IsReserved() && nt.Kw != KwYield && nt.Kw != KwAwait {
			// `let` followed by reserved word: still a declaration (error later)
			return !nt.NewlineBefore || true
		}
		return true
	}
	return false
}

func (p *Parser) isAsyncFunction() bool {
	if !p.isKw(KwAsync) {
		return false
	}
	nt := p.peek()
	return nt.Type == TName && nt.Kw == KwFunction && !nt.Escaped && !nt.NewlineBefore
}

func (p *Parser) parseStatementListItem() Stmt {
	switch {
	case p.isKw(KwFunction):
		return p.parseFunctionDecl(false, p.tok.Pos)
	case p.isAsyncFunction():
		start := p.tok.Pos
		p.next()
		return p.parseFunctionDecl(true, start)
	case p.isKw(KwClass):
		return p.parseClassDecl()
	case p.isKw(KwConst):
		return p.parseVarStmt("const")
	case p.isLetDecl():
		return p.parseVarStmt("let")
	case p.isKw(KwImport) || p.isKw(KwExport):
		nt := p.peek()
		if p.isKw(KwImport) && nt.Type == TPunct && (nt.P == PLParen || nt.P == PDot) {
			return p.parseStatement()
		}
		if p.isKw(KwExport) {
			p.unexpected()
		}
		p.errorf(p.tok.Pos, "Cannot use import statement outside a module")
	}
	return p.parseStatement()
}

func (p *Parser) parseVarStmt(kind string) Stmt {
	start := p.tok.Pos
	p.next()
	d := p.parseVarDeclList(kind, start, false)
	p.consumeSemi()
	d.End = p.prevEnd
	return d
}

func (p *Parser) parseVarDeclList(kind string, start int, inFor bool) *VarDecl {
	d := &VarDecl{Kind: kind}
	for {
		ds := p.tok.Pos
		target := p.parseBindingTarget()
		if kind != "var" {
			checkNoLet(p, target)
		}
		var init Expr
		if p.eatP(PAssign) {
			init = p.parseAssign(nil)
		} else if !inFor {
			if _, ok := target.(*Identifier); !ok {
				p.errorf(p.tok.Pos, "Missing initializer in destructuring declaration")
			}
			if kind == "const" {
				p.errorf(p.tok.Pos, "Missing initializer in const declaration")
			}
		}
		d.Decls = append(d.Decls, &VarDeclarator{Span: p.span(ds), Target: target, Init: init})
		if !p.eatP(PComma) {
			break
		}
	}
	d.Span = p.span(start)
	return d
}

func checkNoLet(p *Parser, pat Pattern) {
	BoundNames(pat, func(id *Identifier) {
		if id.Name == "let" {
			p.errorf(id.Start, "let is disallowed as a lexically bound name")
		}
	})
}

// BoundNames calls fn for each identifier bound by pattern pat.
func BoundNames(pat Pattern, fn func(*Identifier)) {
	switch x := pat.(type) {
	case *Identifier:
		fn(x)
	case *AssignPattern:
		BoundNames(x.Target, fn)
	case *ArrayPattern:
		for _, e := range x.Elems {
			if e != nil {
				BoundNames(e, fn)
			}
		}
		if x.Rest != nil {
			BoundNames(x.Rest, fn)
		}
	case *ObjectPattern:
		for _, pr := range x.Props {
			BoundNames(pr.Value, fn)
		}
		if x.Rest != nil {
			BoundNames(x.Rest, fn)
		}
	}
}

func (p *Parser) parseStatement() Stmt {
	p.enter()
	defer p.leave()
	start := p.tok.Pos
	if p.tok.Type == TPunct {
		switch p.tok.P {
		case PLBrace:
			return p.parseBlock()
		case PSemi:
			p.next()
			return &EmptyStmt{Span: p.span(start)}
		}
	}
	if p.tok.Type == TName && !p.tok.Escaped {
		switch p.tok.Kw {
		case KwVar:
			return p.parseVarStmt("var")
		case KwIf:
			return p.parseIf()
		case KwFor:
			return p.parseFor()
		case KwWhile:
			p.next()
			p.expectP(PLParen)
			test := p.parseExpressionIn()
			p.expectP(PRParen)
			body := p.parseLoopBody()
			return &WhileStmt{Span: p.span(start), Test: test, Body: body}
		case KwDo:
			p.next()
			body := p.parseLoopBody()
			p.expectKw(KwWhile)
			p.expectP(PLParen)
			test := p.parseExpressionIn()
			p.expectP(PRParen)
			p.eatP(PSemi)
			return &DoWhileStmt{Span: p.span(start), Body: body, Test: test}
		case KwContinue:
			p.next()
			var lbl *Identifier
			if p.tok.Type == TName && !p.tok.NewlineBefore && !p.tok.Kw.IsReserved() {
				lbl = p.newIdent(p.tok.Pos, p.tok.End, p.tok.Value)
				p.next()
				found := false
				for _, l := range p.fn.labels {
					if l.name == lbl.Name {
						if !l.isLoop {
							p.errorf(lbl.Start, "Illegal continue statement: '%s' does not denote an iteration statement", lbl.Name)
						}
						found = true
					}
				}
				if !found {
					p.errorf(lbl.Start, "Undefined label '%s'", lbl.Name)
				}
			}
			if p.fn.loopDepth == 0 {
				p.errorf(start, "Illegal continue statement: no surrounding iteration statement")
			}
			p.consumeSemi()
			return &ContinueStmt{Span: p.span(start), Label: lbl}
		case KwBreak:
			p.next()
			var lbl *Identifier
			if p.tok.Type == TName && !p.tok.NewlineBefore && !p.tok.Kw.IsReserved() {
				lbl = p.newIdent(p.tok.Pos, p.tok.End, p.tok.Value)
				p.next()
				found := false
				for _, l := range p.fn.labels {
					if l.name == lbl.Name {
						found = true
					}
				}
				if !found {
					p.errorf(lbl.Start, "Undefined label '%s'", lbl.Name)
				}
			} else if p.fn.breakDepth == 0 {
				p.errorf(start, "Illegal break statement")
			}
			p.consumeSemi()
			return &BreakStmt{Span: p.span(start), Label: lbl}
		case KwReturn:
			if !p.fn.inFunc && !p.fn.allowReturn || p.fn.staticBlock {
				p.errorf(start, "Illegal return statement")
			}
			p.next()
			var x Expr
			if !p.isP(PSemi) && !p.isP(PRBrace) && p.tok.Type != TEOF && !p.tok.NewlineBefore {
				x = p.parseExpressionIn()
			}
			p.consumeSemi()
			return &ReturnStmt{Span: p.span(start), X: x}
		case KwThrow:
			p.next()
			if p.tok.NewlineBefore {
				p.errorf(p.tok.Pos, "Illegal newline after throw")
			}
			x := p.parseExpressionIn()
			p.consumeSemi()
			return &ThrowStmt{Span: p.span(start), X: x}
		case KwTry:
			return p.parseTry()
		case KwSwitch:
			return p.parseSwitch()
		case KwWith:
			if p.strict {
				p.errorf(start, "Strict mode code may not include a with statement")
			}
			p.next()
			p.expectP(PLParen)
			obj := p.parseExpressionIn()
			p.expectP(PRParen)
			body := p.parseStatement()
			p.checkNoLabelledFunction(body)
			return &WithStmt{Span: p.span(start), Object: obj, Body: body}
		case KwDebugger:
			p.next()
			p.consumeSemi()
			return &DebuggerStmt{Span: p.span(start)}
		case KwFunction:
			// function declarations are only allowed in single-statement
			// position as if-bodies and labeled statements (Annex B), which
			// are handled by their callers.
			if p.strict {
				p.errorf(start, "In strict mode code, functions can only be declared at top level or inside a block.")
			}
			p.errorf(start, "In non-strict mode code, functions can only be declared at top level, inside a block, or as the body of an if statement.")
		case KwClass:
			p.unexpected()
		case KwConst:
			p.unexpected()
		case KwLet:
			nt := p.peek()
			if nt.Type == TPunct && nt.P == PLBrack {
				p.errorf(start, "Lexical declaration cannot appear in a single-statement context")
			}
			if !nt.NewlineBefore && (nt.Type == TPunct && nt.P == PLBrace || nt.Type == TName && (nt.Kw == KwNone || nt.Kw > KwSet)) {
				p.errorf(start, "Lexical declaration cannot appear in a single-statement context")
			}
		}
		if p.isAsyncFunction() {
			p.errorf(start, "Async functions can only be declared at the top level or inside a block.")
		}
		// labeled statement
		if p.isIdentToken(p.tok) || (p.tok.Kw == KwYield || p.tok.Kw == KwAwait) && p.tok.Type == TName {
			nt := p.peek()
			if nt.Type == TPunct && nt.P == PColon {
				return p.parseLabeled()
			}
		}
	} else if p.tok.Type == TName && p.tok.Escaped {
		// an escaped identifier label (checkIdentName rejects escaped
		// reserved words)
		if nt := p.peek(); nt.Type == TPunct && nt.P == PColon {
			return p.parseLabeled()
		}
	}
	// expression statement
	x := p.parseExpressionIn()
	p.consumeSemi()
	return &ExprStmt{Span: p.span(start), X: x}
}

func (p *Parser) parseLabeled() Stmt {
	start := p.tok.Pos
	t := p.tok
	if t.Kw != KwArguments { // a label named arguments is not a reference to it
		p.checkIdentName(t, false)
	}
	name := t.Value
	p.next()
	p.expectP(PColon)
	for _, l := range p.fn.labels {
		if l.name == name {
			p.errorf(start, "Label '%s' has already been declared", name)
		}
	}
	isLoop := p.isKw(KwFor) || p.isKw(KwWhile) || p.isKw(KwDo)
	// a label on a labeled loop is also a loop label
	if !isLoop && p.tok.Type == TName {
		// check chain of labels: a: b: while(...)
		savePos, saveNL := p.lex.pos, p.lex.afterNewline
		saveTok := p.tok
		for p.tok.Type == TName && !p.tok.Kw.IsReserved() {
			nt := p.peek()
			if nt.Type == TPunct && nt.P == PColon {
				p.next()
				p.next()
				continue
			}
			break
		}
		isLoop = p.isKw(KwFor) || p.isKw(KwWhile) || p.isKw(KwDo)
		p.lex.pos, p.lex.afterNewline = savePos, saveNL
		p.tok = saveTok
	}
	p.fn.labels = append(p.fn.labels, label{name: name, isLoop: isLoop})
	p.fn.breakDepth++
	var body Stmt
	if p.isKw(KwFunction) {
		if p.strict {
			p.errorf(p.tok.Pos, "In strict mode code, functions can only be declared at top level or inside a block.")
		}
		if nt := p.peek(); nt.Type == TPunct && nt.P == PStar {
			p.errorf(p.tok.Pos, "Generators can only be declared at the top level or inside a block.")
		}
		body = p.parseFunctionDecl(false, p.tok.Pos)
	} else {
		body = p.parseStatement()
	}
	p.fn.breakDepth--
	p.fn.labels = p.fn.labels[:len(p.fn.labels)-1]
	return &LabeledStmt{Span: p.span(start), Label: p.newIdent(t.Pos, t.End, name), Body: body}
}

func (p *Parser) parseLoopBody() Stmt {
	p.fn.loopDepth++
	p.fn.breakDepth++
	s := p.parseStatement()
	p.fn.loopDepth--
	p.fn.breakDepth--
	p.checkNoLabelledFunction(s)
	return s
}

// checkNoLabelledFunction rejects a labelled function declaration as the
// body of an if, with or iteration statement (it is only allowed where a
// declaration could appear).
func (p *Parser) checkNoLabelledFunction(s Stmt) {
	for i := 0; i < 1<<20; i++ {
		l, ok := s.(*LabeledStmt)
		if !ok {
			return
		}
		if _, ok := l.Body.(*FunctionDecl); ok {
			if p.strict {
				p.errorf(l.Body.Pos(), "In strict mode code, functions can only be declared at top level or inside a block.")
			}
			p.errorf(l.Body.Pos(), "In non-strict mode code, functions can only be declared at top level, inside a block, or as the body of an if statement.")
		}
		s = l.Body
	}
}

func (p *Parser) parseBlock() *BlockStmt {
	start := p.tok.Pos
	p.expectP(PLBrace)
	var body []Stmt
	for !p.isP(PRBrace) {
		if p.tok.Type == TEOF {
			p.unexpected()
		}
		body = append(body, p.parseStatementListItem())
	}
	p.next()
	return &BlockStmt{Span: p.span(start), Body: body}
}

// parseIf parses an if statement. else-if chains are parsed in a loop
// (generated code can chain thousands of them); their length does not
// count as nesting.
func (p *Parser) parseIf() Stmt {
	var chain []*IfStmt
	for {
		start := p.tok.Pos
		p.next()
		p.expectP(PLParen)
		test := p.parseExpressionIn()
		p.expectP(PRParen)
		then := p.parseIfBody()
		n := &IfStmt{Span: Span{Start: start}, Test: test, Then: then}
		if len(chain) > 0 {
			chain[len(chain)-1].Else = n
		}
		chain = append(chain, n)
		if !p.eatKw(KwElse) {
			break
		}
		if p.isKw(KwIf) && !p.tok.Escaped {
			p.src.Poll()
			continue
		}
		n.Else = p.parseIfBody()
		break
	}
	for _, n := range chain {
		n.End = p.prevEnd
	}
	return chain[0]
}

func (p *Parser) parseIfBody() Stmt {
	if p.isKw(KwFunction) && !p.strict {
		// Annex B: function declaration as if body is treated as if in a block
		if nt := p.peek(); nt.Type == TPunct && nt.P == PStar {
			p.errorf(p.tok.Pos, "Generators can only be declared at the top level or inside a block.")
		}
		fs := p.parseFunctionDecl(false, p.tok.Pos)
		return &BlockStmt{Span: Span{fs.Pos(), p.prevEnd}, Body: []Stmt{fs}}
	}
	st := p.parseStatement()
	p.checkNoLabelledFunction(st)
	return st
}

func (p *Parser) parseFor() Stmt {
	start := p.tok.Pos
	p.next()
	isAwait := false
	if p.isKw(KwAwait) {
		if !p.fn.async {
			p.errorf(p.tok.Pos, "for await is only valid in async functions")
		}
		isAwait = true
		p.fn.sawAwait = true
		p.next()
	}
	p.expectP(PLParen)
	var init Node
	if p.isP(PSemi) {
		if isAwait {
			p.unexpected()
		}
		return p.parseForRest(start, nil)
	}
	if p.isKw(KwVar) || p.isKw(KwConst) || (p.isKw(KwLet) && p.isLetDeclInFor()) {
		kind := p.tok.Value
		ds := p.tok.Pos
		p.next()
		saveNoIn := p.noIn
		p.noIn = true
		decl := p.parseVarDeclList(kind, ds, true)
		p.noIn = saveNoIn
		if (p.isKw(KwOf) || p.isKw(KwIn)) && len(decl.Decls) == 1 {
			isOf := p.isKw(KwOf)
			d := decl.Decls[0]
			if d.Init != nil {
				// Annex B: for (var x = 1 in obj) allowed in sloppy mode for simple var
				_, simple := d.Target.(*Identifier)
				if isOf || p.strict || kind != "var" || !simple {
					p.errorf(d.Start, "for-%s loop variable declaration may not have an initializer.", map[bool]string{true: "of", false: "in"}[isOf])
				}
			}
			p.next()
			return p.parseForInOfRest(start, decl, isOf, isAwait)
		}
		if isAwait {
			p.unexpected()
		}
		for _, d := range decl.Decls {
			if d.Init == nil {
				if _, ok := d.Target.(*Identifier); !ok {
					p.errorf(d.Start, "Missing initializer in destructuring declaration")
				}
				if kind == "const" {
					p.errorf(d.Start, "Missing initializer in const declaration")
				}
			}
		}
		init = decl
		return p.parseForRest(start, init)
	}
	// expression or pattern
	startTok := p.tok
	saveNoIn := p.noIn
	p.noIn = true
	ref := &coverRef{initPos: -1}
	x := p.parseExprWithRef(ref)
	p.noIn = saveNoIn
	if p.isKw(KwOf) || p.isKw(KwIn) {
		isOf := p.isKw(KwOf)
		if isOf && startTok.Type == TName && startTok.Kw == KwLet && !startTok.Escaped {
			p.errorf(startTok.Pos, "The left-hand side of a for-of loop may not be 'let'")
		}
		if isOf && !isAwait && startTok.Type == TName && startTok.Kw == KwAsync && !startTok.Escaped {
			if id, ok := x.(*Identifier); ok && id.Name == "async" && !p.parens[x] {
				p.errorf(startTok.Pos, "The left-hand side of a for-of loop may not be 'async'.")
			}
		}
		target := p.toAssignTarget(x, true)
		p.next()
		return p.parseForInOfRest(start, target, isOf, isAwait)
	}
	if isAwait {
		p.unexpected()
	}
	if ref.initPos >= 0 {
		p.errorf(ref.initPos, "Invalid shorthand property initializer")
	}
	return p.parseForRest(start, x)
}

func (p *Parser) isLetDeclInFor() bool {
	nt := p.peek()
	if nt.Type == TPunct && (nt.P == PLBrack || nt.P == PLBrace) {
		return true
	}
	if nt.Type == TName && nt.Kw != KwIn && !(nt.Kw == KwOf && false) {
		if nt.Kw == KwOf {
			// `for (let of x)` is a for-of over the identifier let (an
			// error: its left-hand side may not start with let), but
			// `for (let of = 0; ...)`, `for (let of, x; ...)`,
			// `for (let of; ...)` and `for (let of of/in x)` declare a
			// variable named of (obfuscators pick such names).
			_, t2 := p.peek2()
			if t2.Type == TPunct && (t2.P == PAssign || t2.P == PSemi || t2.P == PComma) {
				return true
			}
			return t2.Type == TName && !t2.Escaped && (t2.Kw == KwOf || t2.Kw == KwIn)
		}
		return true
	}
	return false
}

func (p *Parser) parseForRest(start int, init Node) Stmt {
	p.expectP(PSemi)
	var test, update Expr
	if !p.isP(PSemi) {
		test = p.parseExpressionIn()
	}
	p.expectP(PSemi)
	if !p.isP(PRParen) {
		update = p.parseExpressionIn()
	}
	p.expectP(PRParen)
	body := p.parseLoopBody()
	return &ForStmt{Span: p.span(start), Init: init, Test: test, Update: update, Body: body}
}

func (p *Parser) parseForInOfRest(start int, left Node, isOf, isAwait bool) Stmt {
	var right Expr
	if isOf {
		right = p.parseAssignIn()
	} else {
		right = p.parseExpressionIn()
	}
	p.expectP(PRParen)
	body := p.parseLoopBody()
	if isOf {
		return &ForOfStmt{Span: p.span(start), Left: left, Right: right, Body: body, Await: isAwait}
	}
	return &ForInStmt{Span: p.span(start), Left: left, Right: right, Body: body}
}

func (p *Parser) parseTry() Stmt {
	start := p.tok.Pos
	p.next()
	block := p.parseBlock()
	t := &TryStmt{Block: block}
	if p.eatKw(KwCatch) {
		if p.eatP(PLParen) {
			t.Param = p.parseBindingTarget()
			p.expectP(PRParen)
		}
		t.Handler = p.parseBlock()
		if t.Param != nil {
			// catch parameter may not be redeclared by let/const in block
			names := map[string]bool{}
			BoundNames(t.Param, func(id *Identifier) {
				if names[id.Name] {
					p.errorf(id.Start, "Identifier '%s' has already been declared", id.Name)
				}
				names[id.Name] = true
			})
			for _, s := range t.Handler.Body {
				var cn *Identifier
				switch d := s.(type) {
				case *FunctionDecl:
					cn = d.Func.Name
				case *ClassDecl:
					cn = d.Class.Name
				}
				if cn != nil && names[cn.Name] {
					p.errorf(cn.Start, "Identifier '%s' has already been declared", cn.Name)
				}
				if vd, ok := s.(*VarDecl); ok && vd.Kind != "var" {
					for _, d := range vd.Decls {
						BoundNames(d.Target, func(id *Identifier) {
							if names[id.Name] {
								p.errorf(id.Start, "Identifier '%s' has already been declared", id.Name)
							}
						})
					}
				}
			}
		}
	}
	if p.eatKw(KwFinally) {
		t.Finalizer = p.parseBlock()
	}
	if t.Handler == nil && t.Finalizer == nil {
		p.errorf(p.tok.Pos, "Missing catch or finally after try")
	}
	t.Span = p.span(start)
	return t
}

func (p *Parser) parseSwitch() Stmt {
	start := p.tok.Pos
	p.next()
	p.expectP(PLParen)
	disc := p.parseExpressionIn()
	p.expectP(PRParen)
	p.expectP(PLBrace)
	s := &SwitchStmt{Disc: disc}
	p.fn.breakDepth++
	hasDefault := false
	for !p.eatP(PRBrace) {
		cs := p.tok.Pos
		c := &SwitchCase{}
		if p.eatKw(KwCase) {
			c.Test = p.parseExpressionIn()
		} else if p.isKw(KwDefault) {
			if hasDefault {
				p.errorf(p.tok.Pos, "More than one default clause in switch statement")
			}
			hasDefault = true
			p.next()
		} else {
			p.unexpected()
		}
		p.expectP(PColon)
		for !p.isP(PRBrace) && !p.isKw(KwCase) && !p.isKw(KwDefault) {
			if p.tok.Type == TEOF {
				p.unexpected()
			}
			c.Body = append(c.Body, p.parseStatementListItem())
		}
		c.Span = p.span(cs)
		s.Cases = append(s.Cases, c)
	}
	p.fn.breakDepth--
	s.Span = p.span(start)
	return s
}

// ---- functions ----

func (p *Parser) parseFunctionDecl(async bool, start int) Stmt {
	p.expectKw(KwFunction)
	gen := p.eatP(PStar)
	var name *Identifier
	if p.tok.Type == TName && !(p.isP(PLParen)) {
		name = p.parseBindingIdent()
	} else {
		p.unexpected()
	}
	f := p.parseFunctionRest(start, name, FuncNormal, async, gen, false)
	f.IsDecl = true
	return &FunctionDecl{Span: f.Span, Func: f}
}

func (p *Parser) parseFunctionExpr(async bool, start int) Expr {
	p.expectKw(KwFunction)
	gen := p.eatP(PStar)
	var name *Identifier
	if !p.isP(PLParen) {
		// name is checked in the context of the function itself
		saved := p.fn
		p.fn = &fnState{async: async, generator: gen, inFunc: true}
		name = p.parseBindingIdent()
		p.fn = saved
	}
	f := p.parseFunctionRest(start, name, FuncNormal, async, gen, true)
	f.IsExpr = true
	return &FunctionExpr{Span: f.Span, Func: f}
}

// parseFunctionRest parses parameters and body starting at '('.
func (p *Parser) parseFunctionRest(start int, name *Identifier, kind FuncKind, async, gen bool, isExpr bool) *Function {
	// Declarations reach here from parseStatementListItem without passing
	// through parseStatement, so nested function and class declarations
	// must be counted here or they recurse without bound.
	p.enter()
	defer p.leave()
	if p.skip != nil {
		if sk := p.skipped(start, kind, async, gen); sk != nil {
			f := &Function{Name: name, Kind: kind, Async: async, Generator: gen, Source: p.src, IsExpr: isExpr}
			p.skipTo(f, sk)
			f.Span = p.span(start)
			return f
		}
	}
	f := &Function{Name: name, Kind: kind, Async: async, Generator: gen, Source: p.src, IsExpr: isExpr, ParamsPos: p.tok.Pos, Ctx: p.parseCtx()}
	saved := p.fn
	savedStrict := p.strict
	savedNoIn := p.noIn
	p.noIn = false
	nf := &fnState{async: async, generator: gen, inFunc: true, newTarget: true, awaitPos: -1, yieldPos: -1}
	switch kind {
	case FuncMethod, FuncGetter, FuncSetter, FuncClassConstructor, FuncStaticBlock, FuncClassFieldInit:
		nf.superProp = true
	case FuncDerivedConstructor:
		nf.superProp = true
		nf.superCall = true
	}
	p.fn = nf
	p.expectP(PLParen)
	p.parseParams(f)
	switch kind {
	case FuncGetter:
		if len(f.Params) != 0 || f.Rest != nil {
			p.errorf(start, "Getter must not have any formal parameters.")
		}
	case FuncSetter:
		if len(f.Params) != 1 || f.Rest != nil {
			if f.Rest != nil && len(f.Params) == 0 {
				p.errorf(start, "Setter function argument must not be a rest parameter")
			}
			p.errorf(start, "Setter must have exactly one formal parameter.")
		}
	}
	p.parseFunctionBodyInto(f)
	p.validateParams(f, name)
	p.fn = saved
	p.strict = savedStrict
	p.noIn = savedNoIn
	f.Span = p.span(start)
	return f
}

func (p *Parser) parseFunctionBodyInto(f *Function) {
	p.expectP(PLBrace)
	f.Body = p.parseDirectivesAndBody(func() bool {
		if p.tok.Type == TEOF {
			p.unexpected()
		}
		return p.isP(PRBrace)
	})
	f.Strict = p.strict
	if p.strict && !f.SimpleParams {
		// "use strict" with non-simple params is an error only if the
		// directive is in this function's body.
		for _, st := range f.Body {
			es, ok := st.(*ExprStmt)
			if !ok {
				break
			}
			sl, ok := es.X.(*StringLiteral)
			if !ok {
				break
			}
			raw := p.src.Text[sl.Start:sl.End]
			if raw == "'use strict'" || raw == `"use strict"` {
				p.errorf(sl.Start, "Illegal 'use strict' directive in function with non-simple parameter list")
			}
		}
	}
	p.expectP(PRBrace)
}

func (p *Parser) parseParams(f *Function) {
	f.SimpleParams = true
	counting := true
	for !p.isP(PRParen) {
		if p.isP(PEllipsis) {
			p.next()
			f.Rest = p.parseBindingTarget()
			f.SimpleParams = false
			if p.isP(PAssign) {
				p.errorf(p.tok.Pos, "Rest parameter may not have a default initializer")
			}
			if !p.isP(PRParen) {
				p.errorf(p.tok.Pos, "Rest parameter must be last formal parameter")
			}
			break
		}
		el := p.parseBindingElement()
		if _, ok := el.(*Identifier); !ok {
			f.SimpleParams = false
		}
		if _, ok := el.(*AssignPattern); ok {
			counting = false
		}
		if counting {
			f.NumParams++
		}
		f.Params = append(f.Params, el)
		if !p.isP(PRParen) {
			p.expectP(PComma)
		}
	}
	p.expectP(PRParen)
	if p.fn.awaitPos >= 0 && p.fn.async {
		p.errorf(p.fn.awaitPos, "Illegal await-expression in formal parameters of async function")
	}
	if p.fn.yieldPos >= 0 && p.fn.generator {
		p.errorf(p.fn.yieldPos, "Yield expression not allowed in formal parameter")
	}
}

func (p *Parser) validateParams(f *Function, name *Identifier) {
	strict := f.Strict
	if strict && name != nil && (name.Name == "eval" || name.Name == "arguments") && !f.IsArrow() {
		p.errorf(name.Start, "Unexpected eval or arguments in strict mode")
	}
	if strict && name != nil && f.Kind == FuncNormal {
		k := keywords[name.Name]
		if k.IsStrictReserved() {
			p.errorf(name.Start, "Unexpected strict mode reserved word")
		}
	}
	noDup := strict || !f.SimpleParams || f.Kind == FuncArrow || f.Kind == FuncMethod || f.Kind == FuncGetter || f.Kind == FuncSetter || f.Kind == FuncClassConstructor || f.Kind == FuncDerivedConstructor
	seen := map[string]bool{}
	check := func(id *Identifier) {
		if strict {
			if id.Name == "eval" || id.Name == "arguments" {
				p.errorf(id.Start, "Unexpected eval or arguments in strict mode")
			}
			if keywords[id.Name].IsStrictReserved() {
				p.errorf(id.Start, "Unexpected strict mode reserved word")
			}
		}
		if seen[id.Name] && noDup {
			p.errorf(id.Start, "Duplicate parameter name not allowed in this context")
		}
		seen[id.Name] = true
	}
	for _, prm := range f.Params {
		BoundNames(prm, check)
	}
	if f.Rest != nil {
		BoundNames(f.Rest, check)
	}
	// lexically declared names in body may not clash with params
	if len(seen) > 0 {
		for _, st := range f.Body {
			switch d := st.(type) {
			case *VarDecl:
				if d.Kind != "var" {
					for _, dd := range d.Decls {
						BoundNames(dd.Target, func(id *Identifier) {
							if seen[id.Name] {
								p.errorf(id.Start, "Identifier '%s' has already been declared", id.Name)
							}
						})
					}
				}
			case *ClassDecl:
				if d.Class.Name != nil && seen[d.Class.Name.Name] {
					p.errorf(d.Class.Name.Start, "Identifier '%s' has already been declared", d.Class.Name.Name)
				}
			}
		}
	}
}

// ---- binding patterns ----

func (p *Parser) parseBindingTarget() Pattern {
	p.enter()
	defer p.leave()
	if p.isP(PLBrack) {
		return p.parseArrayBindingPattern()
	}
	if p.isP(PLBrace) {
		return p.parseObjectBindingPattern()
	}
	return p.parseBindingIdent()
}

func (p *Parser) parseBindingElement() Pattern {
	start := p.tok.Pos
	t := p.parseBindingTarget()
	if p.isP(PAssign) {
		p.next()
		def := p.parseAssignIn()
		return &AssignPattern{Span: p.span(start), Target: t, Default: def}
	}
	return t
}

func (p *Parser) parseArrayBindingPattern() Pattern {
	start := p.tok.Pos
	p.next()
	ap := &ArrayPattern{}
	for !p.isP(PRBrack) {
		if p.isP(PComma) {
			p.next()
			ap.Elems = append(ap.Elems, nil)
			continue
		}
		if p.isP(PEllipsis) {
			p.next()
			ap.Rest = p.parseBindingTarget()
			if !p.isP(PRBrack) {
				p.errorf(p.tok.Pos, "Rest element must be last element")
			}
			break
		}
		ap.Elems = append(ap.Elems, p.parseBindingElement())
		if !p.isP(PRBrack) {
			p.expectP(PComma)
		}
	}
	p.expectP(PRBrack)
	ap.Span = p.span(start)
	return ap
}

func (p *Parser) parseObjectBindingPattern() Pattern {
	start := p.tok.Pos
	p.next()
	op := &ObjectPattern{}
	for !p.isP(PRBrace) {
		if p.isP(PEllipsis) {
			p.next()
			op.Rest = p.parseBindingIdent()
			if !p.isP(PRBrace) {
				p.errorf(p.tok.Pos, "Rest element must be last element")
			}
			break
		}
		ps := p.tok.Pos
		keyTok := p.tok
		if keyTok.Type == TPrivateName {
			p.unexpected()
		}
		key, computed := p.parsePropertyKey()
		var val Pattern
		if p.eatP(PColon) {
			val = p.parseBindingElement()
		} else {
			// shorthand
			if computed || keyTok.Type != TName {
				p.unexpected()
			}
			p.checkIdentName(keyTok, true)
			id := p.newIdent(keyTok.Pos, keyTok.End, keyTok.Value)
			val = id
			if p.isP(PAssign) {
				p.next()
				def := p.parseAssignIn()
				val = &AssignPattern{Span: p.span(ps), Target: id, Default: def}
			}
		}
		op.Props = append(op.Props, &PatternProp{Span: p.span(ps), Key: key, Computed: computed, Value: val})
		if !p.isP(PRBrace) {
			p.expectP(PComma)
		}
	}
	p.expectP(PRBrace)
	op.Span = p.span(start)
	return op
}

// parsePropertyKey parses a property name (identifier, string, number,
// computed, or private name).
func (p *Parser) parsePropertyKey() (Expr, bool) {
	t := p.tok
	switch t.Type {
	case TName:
		p.next()
		return p.newIdent(t.Pos, t.End, t.Value), false
	case TString:
		if t.Octal && p.strict {
			p.errorf(t.Pos, "%s", p.octalEscapeMsg(t.Pos))
		}
		p.next()
		return &StringLiteral{Span: Span{t.Pos, t.End}, Value: t.Value}, false
	case TNumber:
		if t.Octal && p.strict {
			p.errorf(t.Pos, "%s", p.octalLiteralMsg(t))
		}
		p.next()
		return &NumberLiteral{Span: Span{t.Pos, t.End}, Value: t.Num}, false
	case TBigInt:
		p.next()
		return &BigIntLiteral{Span: Span{t.Pos, t.End}, Digits: t.Value}, false
	case TPrivateName:
		p.next()
		return &PrivateName{Span: Span{t.Pos, t.End}, Name: t.Value}, false
	case TPunct:
		if t.P == PLBrack {
			p.next()
			saveNoIn := p.noIn
			p.noIn = false
			x := p.parseAssign(nil)
			p.noIn = saveNoIn
			p.expectP(PRBrack)
			return x, true
		}
	}
	p.unexpected()
	return nil, false
}

// ---- expressions ----

func (p *Parser) parseExpressionIn() Expr {
	save := p.noIn
	p.noIn = false
	x := p.parseExpression()
	p.noIn = save
	return x
}

func (p *Parser) parseAssignIn() Expr {
	save := p.noIn
	p.noIn = false
	x := p.parseAssign(nil)
	p.noIn = save
	return x
}

func (p *Parser) parseExpression() Expr {
	return p.parseExprWithRef(nil)
}

func (p *Parser) parseExprWithRef(ref *coverRef) Expr {
	start := p.tok.Pos
	x := p.parseAssign(ref)
	if p.isP(PComma) {
		list := []Expr{x}
		for p.eatP(PComma) {
			list = append(list, p.parseAssign(ref))
		}
		return &SequenceExpr{Span: p.span(start), List: list}
	}
	return x
}

func isAssignOp(t Token) (string, bool) {
	if t.Type != TPunct {
		return "", false
	}
	switch t.P {
	case PAssign, PAddAssign, PSubAssign, PMulAssign, PDivAssign, PModAssign, PExpAssign,
		PShlAssign, PSarAssign, PShrAssign, PAndAssign, POrAssign, PXorAssign,
		PAndAndAssign, POrOrAssign, PNullishAssign:
		return t.P.String(), true
	}
	return "", false
}

// coverParams is the result of parsing a parenthesized expression that is
// followed by '=>'.
type coverParams struct {
	Span
	items []Expr
	rest  Pattern
}

func (*coverParams) exprNode() {}

func (p *Parser) parseAssign(ref *coverRef) Expr {
	p.enter()
	defer p.leave()
	start := p.tok.Pos
	t := p.tok
	if t.Type == TName && !t.Escaped {
		if t.Kw == KwYield && p.fn.generator {
			return p.parseYield()
		}
		if t.Kw == KwAsync {
			nt, nt2 := p.peek2()
			if nt.Type == TName && !nt.NewlineBefore && nt2.Type == TPunct && nt2.P == PArrow && !nt2.NewlineBefore {
				// async x => ...
				p.next()
				saved := p.fn
				p.fn = &fnState{async: true, inFunc: true}
				id := p.parseBindingIdent()
				p.fn = saved
				return p.parseArrowRest(start, []Pattern{id}, nil, true, true)
			}
		}
	}
	if t.Type == TName {
		nt := p.peek()
		if nt.Type == TPunct && nt.P == PArrow {
			if nt.NewlineBefore {
				p.errorf(nt.Pos, "Unexpected token '=>'")
			}
			id := p.parseBindingIdent()
			return p.parseArrowRest(start, []Pattern{id}, nil, false, true)
		}
	}
	ownRef := ref == nil
	if ownRef {
		ref = &coverRef{initPos: -1}
	}
	savedA, savedY, savedAI := p.fn.awaitPos, p.fn.yieldPos, p.fn.awaitIdent
	p.fn.awaitPos, p.fn.yieldPos, p.fn.awaitIdent = -1, -1, 0
	left := p.parseConditional(ref)
	innerA, innerY, innerAI := p.fn.awaitPos, p.fn.yieldPos, p.fn.awaitIdent
	if savedA >= 0 || innerA < 0 {
		p.fn.awaitPos = savedA
	}
	if savedY >= 0 || innerY < 0 {
		p.fn.yieldPos = savedY
	}
	if savedAI > 0 || innerAI == 0 {
		p.fn.awaitIdent = savedAI
	}
	arrowParamsCheck := func(async bool) {
		if innerA >= 0 {
			p.errorf(innerA, "Illegal await-expression in formal parameters of async function")
		}
		if innerY >= 0 {
			p.errorf(innerY, "Yield expression not allowed in formal parameter")
		}
		if async && innerAI > 0 {
			p.errorf(innerAI-1, "'await' is not a valid identifier name in an async function")
		}
	}
	if cp, ok := left.(*coverParams); ok {
		if !p.isP(PArrow) || p.tok.NewlineBefore {
			p.unexpected()
		}
		arrowParamsCheck(false)
		params := make([]Pattern, len(cp.items))
		for i, it := range cp.items {
			params[i] = p.toBindingElement(it)
		}
		return p.parseArrowRest(start, params, cp.rest, false, true)
	}
	if p.isP(PArrow) {
		if call, ok := left.(*CallExpr); ok && !p.tok.NewlineBefore {
			if id, ok := call.Callee.(*Identifier); ok && id.Name == "async" && !p.parens[call] && t.Type == TName && t.Kw == KwAsync && !t.Escaped && id.Start == start && !call.Optional {
				// async (params) => body
				if rest := p.src.Text[id.End:]; strings.ContainsAny(rest[:max(strings.IndexByte(rest, '('), 0)], "\n\r\u2028\u2029") {
					p.errorf(start, "Unexpected line terminator after 'async'")
				}
				arrowParamsCheck(true)
				var params []Pattern
				var rest Pattern
				for i, a := range call.Args {
					if sp, ok := a.(*SpreadElement); ok {
						if i != len(call.Args)-1 || p.trailingSpread[sp] {
							p.errorf(sp.Start, "Rest parameter must be last formal parameter")
						}
						rest = p.toBindingTarget(sp.X)
						continue
					}
					params = append(params, p.toBindingElement(a))
				}
				for _, prm := range params {
					checkNoAwait(p, prm)
				}
				return p.parseArrowRest(start, params, rest, true, true)
			}
		}
		p.unexpected()
	}
	if op, ok := isAssignOp(p.tok); ok {
		var target Pattern
		if op == "=" {
			target = p.toAssignTarget(left, true)
			ref.initPos = -1
		} else {
			target = p.toAssignTarget(left, false)
		}
		opPos := p.tok.Pos
		p.next()
		val := p.parseAssign(nil)
		return &AssignExpr{Span: p.span(start), Op: op, Target: target, Value: val, OpPos: opPos}
	}
	if ownRef && ref.initPos >= 0 {
		p.errorf(ref.initPos, "Invalid shorthand property initializer")
	}
	return left
}

func checkNoAwait(p *Parser, pat Pattern) {
	BoundNames(pat, func(id *Identifier) {
		if id.Name == "await" {
			p.errorf(id.Start, "'await' is not a valid identifier name in an async function")
		}
	})
}

func (p *Parser) parseYield() Expr {
	start := p.tok.Pos
	if p.fn.yieldPos < 0 {
		p.fn.yieldPos = start
	}
	p.next()
	y := &YieldExpr{}
	if !p.tok.NewlineBefore {
		if p.eatP(PStar) {
			y.Delegate = true
			y.X = p.parseAssign(nil)
		} else if !p.isP(PRParen) && !p.isP(PRBrack) && !p.isP(PRBrace) && !p.isP(PComma) && !p.isP(PSemi) && !p.isP(PColon) && p.tok.Type != TEOF && !p.isKw(KwIn) && !(p.tok.Type == TTemplate && p.tok.Pos < 0) {
			if !(p.tok.Type == TPunct && (p.tok.P == PQuestion)) {
				y.X = p.parseAssign(nil)
			}
		}
	}
	y.Span = p.span(start)
	return y
}

func (p *Parser) parseArrowRest(start int, params []Pattern, rest Pattern, async bool, _ bool) Expr {
	if p.skip != nil {
		if sk := p.skipped(start, FuncArrow, async, false); sk != nil && p.isP(PArrow) {
			f := &Function{Kind: FuncArrow, Async: async, Source: p.src}
			p.skipTo(f, sk)
			f.Span = p.span(start)
			return &ArrowFunction{Span: f.Span, Func: f}
		}
	}
	p.expectP(PArrow)
	f := &Function{Kind: FuncArrow, Async: async, Params: params, Rest: rest, Source: p.src, ParamsPos: start, Ctx: p.parseCtx()}
	f.SimpleParams = rest == nil
	counting := true
	for _, prm := range params {
		if _, ok := prm.(*Identifier); !ok {
			f.SimpleParams = false
		}
		if _, ok := prm.(*AssignPattern); ok {
			counting = false
		}
		if counting {
			f.NumParams++
		}
	}
	saved := p.fn
	savedStrict := p.strict
	savedNoIn := p.noIn
	nf := &fnState{async: async, arrow: true, inFunc: true, newTarget: saved.newTarget, superProp: saved.superProp, superCall: saved.superCall, classField: saved.classField, awaitPos: -1, yieldPos: -1}
	p.fn = nf
	if p.isP(PLBrace) {
		p.noIn = false
		p.parseFunctionBodyInto(f)
	} else {
		f.ExprBody = p.parseAssign(nil)
		f.Strict = p.strict
	}
	p.validateParams(f, nil)
	p.fn = saved
	p.strict = savedStrict
	p.noIn = savedNoIn
	f.Span = p.span(start)
	return &ArrowFunction{Span: f.Span, Func: f}
}

func (p *Parser) parseConditional(ref *coverRef) Expr {
	start := p.tok.Pos
	test := p.parseBinary(0, ref)
	if _, ok := test.(*coverParams); ok {
		return test
	}
	if !p.isP(PQuestion) {
		return test
	}
	p.next()
	saveNoIn := p.noIn
	p.noIn = false
	then := p.parseAssign(nil)
	p.noIn = saveNoIn
	p.expectP(PColon)
	els := p.parseAssign(nil)
	return &CondExpr{Span: p.span(start), Test: test, Then: then, Else: els}
}

func (p *Parser) binOp() (string, int) {
	t := p.tok
	if t.Type == TPunct {
		switch t.P {
		case PNullish:
			return "??", 1
		case POrOr:
			return "||", 2
		case PAndAnd:
			return "&&", 3
		case PPipe:
			return "|", 4
		case PCaret:
			return "^", 5
		case PAmp:
			return "&", 6
		case PEq, PNe, PSeq, PSne:
			return t.P.String(), 7
		case PLt, PGt, PLe, PGe:
			return t.P.String(), 8
		case PShl, PSar, PShr:
			return t.P.String(), 9
		case PPlus, PMinus:
			return t.P.String(), 10
		case PStar, PSlash, PPercent:
			return t.P.String(), 11
		case PExp:
			return "**", 12
		}
		return "", 0
	}
	if t.Type == TName && !t.Escaped {
		if t.Kw == KwInstanceof {
			return "instanceof", 8
		}
		if t.Kw == KwIn && !p.noIn {
			return "in", 8
		}
	}
	return "", 0
}

func (p *Parser) parseBinary(minPrec int, ref *coverRef) Expr {
	start := p.tok.Pos
	var left Expr
	if p.tok.Type == TPrivateName {
		pn := &PrivateName{Span: Span{p.tok.Pos, p.tok.End}, Name: p.tok.Value}
		p.next()
		if !p.isKw(KwIn) || p.noIn || minPrec >= 8 {
			p.unexpected()
		}
		p.usePrivate(pn)
		p.next()
		right := p.parseBinary(8, nil)
		left = &PrivateInExpr{Span: p.span(start), Name: pn, Right: right}
	} else {
		left = p.parseUnary(ref)
	}
	if _, ok := left.(*coverParams); ok {
		return left
	}
	for {
		op, prec := p.binOp()
		if prec == 0 || prec <= minPrec {
			if !(op == "**" && prec == minPrec && minPrec == 12) {
				break
			}
		}
		if op == "**" {
			switch l := left.(type) {
			case *UnaryExpr:
				if !p.parens[l] {
					p.errorf(p.tok.Pos, "Unary operator used immediately before exponentiation expression. Parenthesis must be used to disambiguate operator precedence")
				}
			case *AwaitExpr:
				if !p.parens[l] {
					p.errorf(p.tok.Pos, "Unexpected token '**'")
				}
			}
		}
		opPos := p.tok.Pos
		p.next()
		var right Expr
		if op == "**" {
			// right-associative: a**b**c... recurses once per operator
			p.enter()
			right = p.parseBinary(prec-1, nil)
			p.leave()
		} else {
			right = p.parseBinary(prec, nil)
		}
		switch op {
		case "&&", "||", "??":
			if op == "??" {
				p.checkNullishMix(left)
				p.checkNullishMix(right)
			} else {
				if l, ok := left.(*LogicalExpr); ok && l.Op == "??" && !p.parens[l] {
					p.errorf(l.Start, "Unexpected token")
				}
				if r, ok := right.(*LogicalExpr); ok && r.Op == "??" && !p.parens[r] {
					p.errorf(r.Start, "Unexpected token")
				}
			}
			left = &LogicalExpr{Span: p.span(start), Op: op, L: left, R: right}
		default:
			left = &BinaryExpr{Span: p.span(start), Op: op, L: left, R: right, OpPos: opPos}
		}
	}
	return left
}

func (p *Parser) checkNullishMix(x Expr) {
	if l, ok := x.(*LogicalExpr); ok && (l.Op == "&&" || l.Op == "||") && !p.parens[l] {
		p.errorf(l.Start, "Unexpected token '??'")
	}
}

func (p *Parser) parseUnary(ref *coverRef) Expr {
	p.enter()
	defer p.leave()
	start := p.tok.Pos
	t := p.tok
	if t.Type == TPunct {
		switch t.P {
		case PNot, PTilde, PPlus, PMinus:
			p.next()
			x := p.parseUnary(nil)
			return &UnaryExpr{Span: p.span(start), Op: t.P.String(), X: x}
		case PInc, PDec:
			p.next()
			x := p.parseUnary(nil)
			target := p.toSimpleTarget(x)
			_ = target
			return &UpdateExpr{Span: p.span(start), Op: t.P.String(), Prefix: true, X: x, OpPos: p.prevPos}
		}
	} else if t.Type == TName && !t.Escaped {
		switch t.Kw {
		case KwTypeof, KwVoid, KwDelete:
			p.next()
			x := p.parseUnary(nil)
			if t.Kw == KwDelete {
				if _, ok := x.(*Identifier); ok && p.strict {
					p.errorf(start, "Delete of an unqualified identifier in strict mode.")
				}
				if m, ok := unwrapChain(x).(*MemberExpr); ok {
					if _, ok := m.Property.(*PrivateName); ok {
						p.errorf(start, "Private fields can not be deleted")
					}
				}
			}
			return &UnaryExpr{Span: p.span(start), Op: t.Value, X: x}
		case KwAwait:
			if p.fn.async {
				if p.fn.awaitPos < 0 {
					p.fn.awaitPos = start
				}
				// (a field initializer itself is never async: an await
				// seen here belongs to an async arrow nested in it)
				p.fn.sawAwait = true
				p.next()
				x := p.parseUnary(nil)
				return &AwaitExpr{Span: p.span(start), X: x}
			}
		}
	}
	x := p.parsePostfix(ref)
	return x
}

func unwrapChain(x Expr) Expr {
	if oc, ok := x.(*OptionalChain); ok {
		return oc.X
	}
	return x
}

func (p *Parser) parsePostfix(ref *coverRef) Expr {
	start := p.tok.Pos
	x := p.parseLHS(ref)
	if p.tok.Type == TPunct && (p.tok.P == PInc || p.tok.P == PDec) && !p.tok.NewlineBefore {
		if _, ok := x.(*coverParams); ok {
			return x
		}
		p.toSimpleTarget(x)
		op, opPos := p.tok.P.String(), p.tok.Pos
		p.next()
		return &UpdateExpr{Span: p.span(start), Op: op, Prefix: false, X: x, OpPos: opPos}
	}
	return x
}

func (p *Parser) parseArgs() []Expr {
	args, _ := p.parseArgsCover(false)
	return args
}

// parseArgsCover parses call arguments. With cover (the arguments of a
// call to `async`, which may turn out to be async arrow parameters), a
// CoverInitializedName such as {a = 1} is not an error here: its
// position is returned (-1: none) for the caller to report unless `=>`
// follows.
func (p *Parser) parseArgsCover(cover bool) ([]Expr, int) {
	p.expectP(PLParen)
	saveNoIn := p.noIn
	p.noIn = false
	var args []Expr
	initPos := -1
	for !p.isP(PRParen) {
		var ref *coverRef
		if cover {
			ref = &coverRef{initPos: -1}
		}
		if p.isP(PEllipsis) {
			s := p.tok.Pos
			p.next()
			x := p.parseAssign(ref)
			sp := &SpreadElement{Span: p.span(s), X: x}
			args = append(args, sp)
			if p.isP(PComma) && p.peek().Type == TPunct && p.peek().P == PRParen {
				p.markTrailingSpread(sp)
			}
		} else {
			args = append(args, p.parseAssign(ref))
		}
		if ref != nil && ref.initPos >= 0 && (initPos < 0 || ref.initPos < initPos) {
			initPos = ref.initPos
		}
		if !p.isP(PRParen) {
			p.expectP(PComma)
		}
	}
	p.noIn = saveNoIn
	p.next()
	return args, initPos
}

func (p *Parser) parseLHS(ref *coverRef) Expr {
	start := p.tok.Pos
	var x Expr
	if p.isKw(KwNew) {
		x = p.parseNew()
	} else if p.isKw(KwSuper) {
		x = p.parseSuper()
	} else if p.isKw(KwImport) {
		x = p.parseImportExpr()
	} else {
		x = p.parsePrimary(ref)
		if _, ok := x.(*coverParams); ok {
			return x
		}
	}
	return p.parseCallTail(start, x, false)
}

func (p *Parser) parseCallTail(start int, x Expr, noCall bool) Expr {
	inChain := false
	// cont is set after the first call or "?.": from there on the
	// position of a ".name" access is that of the "." (PropPos)
	cont := false
	for {
		t := p.tok
		if t.Type == TPunct {
			switch t.P {
			case PDot:
				p.next()
				pos := p.tok.Pos
				if cont {
					pos = t.Pos
				}
				x = p.parseMemberName(start, x, false, pos)
				continue
			case POptChain:
				if noCall {
					p.errorf(t.Pos, "Invalid optional chain from new expression")
				}
				p.next()
				inChain, cont = true, true
				if p.isP(PLParen) {
					pos := p.tok.Pos
					args := p.parseArgs()
					x = &CallExpr{Span: p.span(start), Callee: x, Args: args, Optional: true, CallPos: pos}
				} else if p.isP(PLBrack) {
					pos := p.tok.Pos
					p.next()
					prop := p.parseExpressionIn()
					p.expectP(PRBrack)
					x = &MemberExpr{Span: p.span(start), Object: x, Property: prop, Computed: true, Optional: true, PropPos: pos}
				} else if p.tok.Type == TTemplate {
					p.errorf(p.tok.Pos, "Invalid tagged template on optional chain")
				} else {
					x = p.parseMemberName(start, x, true, t.Pos)
				}
				continue
			case PLBrack:
				p.next()
				prop := p.parseExpressionIn()
				p.expectP(PRBrack)
				m := p.members.alloc()
				*m = MemberExpr{Span: p.span(start), Object: x, Property: prop, Computed: true, PropPos: t.Pos}
				x = m
				continue
			case PLParen:
				if noCall {
					break
				}
				cont = true
				callPos := p.callPos()
				var args []Expr
				if id, ok := x.(*Identifier); ok && id.Name == "async" && id.Start == start && !p.parens[x] {
					// maybe an async arrow head: async ({a = 1}) => a
					var initPos int
					args, initPos = p.parseArgsCover(true)
					if initPos >= 0 && (!p.isP(PArrow) || p.tok.NewlineBefore) {
						p.errorf(initPos, "Invalid shorthand property initializer")
					}
				} else {
					args = p.parseArgs()
				}
				if p.trailingSpreadArgs(args) {
					// nothing
				}
				x = &CallExpr{Span: p.span(start), Callee: x, Args: args, CallPos: callPos}
				continue
			}
		} else if t.Type == TTemplate {
			if inChain {
				p.errorf(t.Pos, "Invalid tagged template on optional chain")
			}
			q := p.parseTemplate(true)
			x = &TaggedTemplate{Span: p.span(start), Tag: x, Quasi: q}
			continue
		}
		break
	}
	if inChain {
		x = &OptionalChain{Span: p.span(start), X: x}
	}
	return x
}

func (p *Parser) trailingSpreadArgs(args []Expr) bool { return false }

func (p *Parser) parseMemberName(start int, obj Expr, optional bool, pos int) Expr {
	t := p.tok
	if t.Type == TPrivateName {
		p.next()
		pn := &PrivateName{Span: Span{t.Pos, t.End}, Name: t.Value}
		p.usePrivate(pn)
		return &MemberExpr{Span: p.span(start), Object: obj, Property: pn, Optional: optional, PropPos: pos}
	}
	if t.Type != TName {
		p.unexpected()
	}
	p.next()
	m := p.members.alloc()
	*m = MemberExpr{Span: p.span(start), Object: obj, Property: p.newIdent(t.Pos, t.End, t.Value), Optional: optional, PropPos: pos}
	return m
}

func (p *Parser) parseNew() Expr {
	p.enter() // "new new new ..." recurses here directly
	defer p.leave()
	start := p.tok.Pos
	p.next()
	if p.isP(PDot) {
		p.next()
		if !p.isKw(KwTarget) {
			p.unexpected()
		}
		if !p.fn.newTarget {
			p.errorf(start, "new.target expression is not allowed here")
		}
		p.next()
		return &NewTarget{Span: p.span(start)}
	}
	var callee Expr
	cs := p.tok.Pos
	if p.isKw(KwNew) {
		callee = p.parseNew()
	} else if p.isKw(KwSuper) {
		callee = p.parseSuper()
	} else if p.isKw(KwImport) {
		p.errorf(p.tok.Pos, "Cannot use new with import")
	} else {
		callee = p.parsePrimary(nil)
		if _, ok := callee.(*coverParams); ok {
			p.unexpected()
		}
	}
	callee = p.parseCallTail(cs, callee, true)
	var args []Expr
	if p.isP(PLParen) {
		args = p.parseArgs()
	}
	return &NewExpr{Span: p.span(start), Callee: callee, Args: args}
}

func (p *Parser) parseSuper() Expr {
	start := p.tok.Pos
	p.next()
	switch {
	case p.isP(PLParen):
		if !p.fn.superCall {
			p.errorf(start, "'super' keyword unexpected here")
		}
		args := p.parseArgs()
		return &SuperCall{Span: p.span(start), Args: args}
	case p.isP(PDot):
		if !p.fn.superProp {
			p.errorf(start, "'super' keyword unexpected here")
		}
		p.next()
		t := p.tok
		if t.Type != TName {
			p.unexpected()
		}
		p.next()
		return &SuperMember{Span: p.span(start), Property: p.newIdent(t.Pos, t.End, t.Value), PropPos: t.Pos}
	case p.isP(PLBrack):
		if !p.fn.superProp {
			p.errorf(start, "'super' keyword unexpected here")
		}
		brack := p.tok.Pos
		p.next()
		prop := p.parseExpressionIn()
		p.expectP(PRBrack)
		return &SuperMember{Span: p.span(start), Property: prop, Computed: true, PropPos: brack}
	}
	p.errorf(start, "'super' keyword unexpected here")
	return nil
}

func (p *Parser) parsePrimary(ref *coverRef) Expr {
	t := p.tok
	start := t.Pos
	switch t.Type {
	case TName:
		if !t.Escaped {
			switch t.Kw {
			case KwThis:
				p.next()
				return &ThisExpr{Span: p.span(start)}
			case KwNull:
				p.next()
				return &NullLiteral{Span: p.span(start)}
			case KwTrue, KwFalse:
				p.next()
				return &BooleanLiteral{Span: p.span(start), Value: t.Kw == KwTrue}
			case KwFunction:
				return p.parseFunctionExpr(false, start)
			case KwClass:
				c := p.parseClass(true)
				return &ClassExpr{Span: c.Span, Class: c}
			case KwAsync:
				if p.isAsyncFunction() {
					p.next()
					return p.parseFunctionExpr(true, start)
				}
			case KwNew:
				return p.parseNew()
			}
		}
		if t.Escaped && t.Kw.IsReserved() {
			p.errorf(t.Pos, "Keyword must not contain escaped characters")
		}
		return p.parseIdentRef()
	case TNumber:
		if t.Octal && p.strict {
			p.errorf(t.Pos, "%s", p.octalLiteralMsg(t))
		}
		p.next()
		return &NumberLiteral{Span: p.span(start), Value: t.Num}
	case TBigInt:
		p.next()
		return &BigIntLiteral{Span: p.span(start), Digits: t.Value}
	case TString:
		if t.Octal && p.strict {
			p.errorf(t.Pos, "%s", p.octalEscapeMsg(t.Pos))
		}
		p.next()
		return &StringLiteral{Span: p.span(start), Value: t.Value}
	case TTemplate:
		return p.parseTemplate(false)
	case TPrivateName:
		p.unexpected()
	case TPunct:
		switch t.P {
		case PLParen:
			return p.parseParen(ref)
		case PLBrack:
			return p.parseArrayLiteral(ref)
		case PLBrace:
			return p.parseObjectLiteral(ref)
		case PSlash, PDivAssign:
			rt := p.lex.RescanRegExp(t)
			p.tok = rt
			p.next()
			if err := validateRegExpFlags(rt.Flags); err != "" {
				p.errorf(rt.Pos, "Invalid regular expression flags")
			}
			return &RegExpLiteral{Span: p.span(start), Pattern: rt.Value, Flags: rt.Flags}
		}
	}
	p.unexpected()
	return nil
}

func validateRegExpFlags(f string) string {
	seen := map[rune]bool{}
	for _, c := range f {
		if !strings.ContainsRune("dgimsuyv", c) || seen[c] {
			return "bad"
		}
		seen[c] = true
	}
	if seen['u'] && seen['v'] {
		return "bad"
	}
	return ""
}

func (p *Parser) parseTemplate(tagged bool) *TemplateLiteral {
	start := p.tok.Pos
	tl := &TemplateLiteral{}
	for {
		t := p.tok
		if t.Type != TTemplate {
			p.unexpected()
		}
		if !t.CookedValid && !tagged {
			msg := p.lex.TemplateEscapeError(t.Pos)
			if msg == "" {
				msg = "Invalid escape sequence in template"
			}
			p.errorf(t.Pos, "%s", msg)
		}
		tl.Quasis = append(tl.Quasis, TemplateElement{Cooked: t.Value, CookedValid: t.CookedValid, Raw: t.Raw})
		if t.TemplateEnd {
			p.next()
			break
		}
		p.next()
		saveNoIn := p.noIn
		p.noIn = false
		tl.Exprs = append(tl.Exprs, p.parseExpression())
		p.noIn = saveNoIn
		if !p.isP(PRBrace) {
			p.unexpected()
		}
		p.tok = p.lex.ContinueTemplate(p.tok)
	}
	tl.Span = p.span(start)
	return tl
}

func (p *Parser) parseParen(ref *coverRef) Expr {
	start := p.tok.Pos
	p.next()
	saveNoIn := p.noIn
	p.noIn = false
	defer func() { p.noIn = saveNoIn }()
	if p.isP(PRParen) {
		p.next()
		if !p.isP(PArrow) || p.tok.NewlineBefore {
			p.unexpected()
		}
		return &coverParams{Span: p.span(start)}
	}
	local := &coverRef{initPos: -1}
	var items []Expr
	var rest Pattern
	trailing := false
	for {
		if p.isP(PEllipsis) {
			p.next()
			rest = p.parseBindingTarget()
			if !p.isP(PRParen) {
				p.errorf(p.tok.Pos, "Rest parameter must be last formal parameter")
			}
			break
		}
		items = append(items, p.parseAssign(local))
		if p.isP(PComma) {
			p.next()
			if p.isP(PRParen) {
				trailing = true
				break
			}
			continue
		}
		break
	}
	p.expectP(PRParen)
	if p.isP(PArrow) && !p.tok.NewlineBefore {
		return &coverParams{Span: p.span(start), items: items, rest: rest}
	}
	if rest != nil || trailing {
		p.unexpected()
	}
	if local.initPos >= 0 {
		p.errorf(local.initPos, "Invalid shorthand property initializer")
	}
	var x Expr
	if len(items) == 1 {
		x = items[0]
	} else {
		x = &SequenceExpr{Span: Span{items[0].Pos(), p.prevEnd - 1}, List: items}
	}
	p.markParen(x)
	return x
}

func (p *Parser) parseArrayLiteral(ref *coverRef) Expr {
	start := p.tok.Pos
	p.next()
	saveNoIn := p.noIn
	p.noIn = false
	al := &ArrayLiteral{}
	for !p.isP(PRBrack) {
		if p.isP(PComma) {
			p.next()
			al.Elems = append(al.Elems, nil)
			continue
		}
		var el Expr
		if p.isP(PEllipsis) {
			s := p.tok.Pos
			p.next()
			x := p.parseAssign(ref)
			el = &SpreadElement{Span: p.span(s), X: x}
		} else {
			el = p.parseAssign(ref)
		}
		al.Elems = append(al.Elems, el)
		if !p.isP(PRBrack) {
			p.expectP(PComma)
			if _, ok := el.(*SpreadElement); ok {
				p.markTrailingSpread(al)
			}
		}
	}
	p.next()
	p.noIn = saveNoIn
	al.Span = p.span(start)
	return al
}

func (p *Parser) parseObjectLiteral(ref *coverRef) Expr {
	start := p.tok.Pos
	p.next()
	saveNoIn := p.noIn
	p.noIn = false
	ol := &ObjectLiteral{}
	hasProto := false
	for !p.isP(PRBrace) {
		pr := p.parseObjectProperty(ref)
		if pr.Kind == PropProto {
			if hasProto {
				// duplicate __proto__ is an error unless this becomes a pattern;
				// record via ref when possible
				if ref != nil {
					if ref.initPos < 0 {
						ref.initPos = pr.Start
					}
				} else {
					p.errorf(pr.Start, "Duplicate __proto__ fields are not allowed in object literals")
				}
			}
			hasProto = true
		}
		ol.Props = append(ol.Props, pr)
		if !p.isP(PRBrace) {
			p.expectP(PComma)
			if pr.Kind == PropSpread {
				p.markTrailingSpread(ol)
			}
		}
	}
	p.next()
	p.noIn = saveNoIn
	ol.Span = p.span(start)
	return ol
}

func (p *Parser) isPropertyKeyStart(t Token) bool {
	switch t.Type {
	case TName, TString, TNumber, TBigInt, TPrivateName:
		return true
	case TPunct:
		return t.P == PLBrack
	}
	return false
}

func (p *Parser) parseObjectProperty(ref *coverRef) *Property {
	start := p.tok.Pos
	if p.isP(PEllipsis) {
		p.next()
		x := p.parseAssign(ref)
		return &Property{Span: p.span(start), Kind: PropSpread, Value: x}
	}
	async := false
	gen := false
	kind := PropInit
	if p.isKw(KwAsync) {
		nt := p.peek()
		if !nt.NewlineBefore && (p.isPropertyKeyStart(nt) || nt.Type == TPunct && nt.P == PStar) {
			async = true
			p.next()
		}
	}
	if p.isP(PStar) {
		gen = true
		p.next()
	}
	if !async && !gen && (p.isKw(KwGet) || p.isKw(KwSet)) {
		nt := p.peek()
		if p.isPropertyKeyStart(nt) {
			if p.isKw(KwGet) {
				kind = PropGet
			} else {
				kind = PropSet
			}
			p.next()
		}
	}
	keyTok := p.tok
	if keyTok.Type == TPrivateName {
		p.unexpected()
	}
	key, computed := p.parsePropertyKey()
	if kind == PropGet || kind == PropSet {
		fk := FuncGetter
		if kind == PropSet {
			fk = FuncSetter
		}
		f := p.parseFunctionRest(start, nil, fk, false, false, true)
		return &Property{Span: p.span(start), Kind: kind, Key: key, Computed: computed, Value: &FunctionExpr{Span: f.Span, Func: f}}
	}
	if p.isP(PLParen) {
		f := p.parseFunctionRest(start, nil, FuncMethod, async, gen, true)
		return &Property{Span: p.span(start), Kind: PropMethod, Key: key, Computed: computed, Value: &FunctionExpr{Span: f.Span, Func: f}}
	}
	if async || gen {
		p.unexpected()
	}
	if p.eatP(PColon) {
		val := p.parseAssign(ref)
		kind := PropInit
		if !computed && propKeyName(key) == "__proto__" {
			kind = PropProto
		}
		return &Property{Span: p.span(start), Kind: kind, Key: key, Computed: computed, Value: val}
	}
	// shorthand
	if computed || keyTok.Type != TName {
		p.unexpected()
	}
	if keyTok.Escaped && keyTok.Kw.IsReserved() {
		p.errorf(keyTok.Pos, "Keyword must not contain escaped characters")
	}
	p.checkIdentName(keyTok, false)
	id := p.newIdent(keyTok.Pos, keyTok.End, keyTok.Value)
	pr := &Property{Kind: PropInit, Key: key, Value: id, Shorthand: true}
	if p.isP(PAssign) {
		eqPos := p.tok.Pos
		p.next()
		pr.CoverInit = p.parseAssign(nil)
		if ref == nil {
			p.errorf(eqPos, "Invalid shorthand property initializer")
		}
		if ref.initPos < 0 {
			ref.initPos = eqPos
		}
	}
	pr.Span = p.span(start)
	return pr
}

func propKeyName(k Expr) string {
	switch x := k.(type) {
	case *Identifier:
		return x.Name
	case *StringLiteral:
		return x.Value
	}
	return ""
}

// ---- classes ----

func (p *Parser) parseClassDecl() Stmt {
	c := p.parseClass(false)
	return &ClassDecl{Span: c.Span, Class: c}
}

func (p *Parser) usePrivate(pn *PrivateName) {
	if p.cls == nil {
		p.errorf(pn.Start, "Private field '#%s' must be declared in an enclosing class", pn.Name)
	}
	p.cls.refs = append(p.cls.refs, pn)
}

func (p *Parser) parseClass(isExpr bool) *Class {
	p.enter() // see parseFunctionRest
	defer p.leave()
	start := p.tok.Pos
	p.next()
	savedStrict := p.strict
	p.strict = true
	c := &Class{Source: p.src}
	if p.tok.Type == TName && !p.isKw(KwExtends) {
		c.Name = p.parseBindingIdent()
	} else if !isExpr {
		p.unexpected()
	}
	if p.eatKw(KwExtends) {
		c.Super = p.parseLHSNoCover()
	}
	p.expectP(PLBrace)
	cs := &classScope{parent: p.cls, declared: map[string]string{}}
	p.cls = cs
	for !p.isP(PRBrace) {
		if p.eatP(PSemi) {
			continue
		}
		m := p.parseClassMember(c)
		if m == nil {
			continue
		}
		c.Members = append(c.Members, m)
	}
	p.next()
	// resolve private names
	p.cls = cs.parent
	for _, r := range cs.refs {
		if _, ok := cs.declared[r.Name]; !ok {
			if cs.parent != nil {
				cs.parent.refs = append(cs.parent.refs, r)
			} else {
				p.errorf(r.Start, "Private field '#%s' must be declared in an enclosing class", r.Name)
			}
		}
	}
	p.strict = savedStrict
	c.Span = p.span(start)
	return c
}

func (p *Parser) parseLHSNoCover() Expr {
	start := p.tok.Pos
	x := p.parseLHS(nil)
	if _, ok := x.(*coverParams); ok {
		p.errorf(start, "Unexpected token")
	}
	return x
}

func (p *Parser) declarePrivate(name string, kind string, static bool, pos int) {
	if name == "constructor" {
		p.errorf(pos, "Classes may not have a private field named '#constructor'")
	}
	k := kind
	if static {
		k = "static " + kind
	}
	if prev, ok := p.cls.declared[name]; ok {
		if (prev == "get" && k == "set") || (prev == "set" && k == "get") ||
			(prev == "static get" && k == "static set") || (prev == "static set" && k == "static get") {
			p.cls.declared[name] = "getset"
			return
		}
		p.errorf(pos, "Identifier '#%s' has already been declared", name)
	}
	p.cls.declared[name] = k
}

func (p *Parser) parseClassMember(c *Class) *ClassMember {
	start := p.tok.Pos
	m := &ClassMember{}
	// static
	if p.isKw(KwStatic) {
		nt := p.peek()
		if !(nt.Type == TPunct && (nt.P == PLParen || nt.P == PAssign || nt.P == PSemi || nt.P == PRBrace)) && !(nt.NewlineBefore && false) {
			if nt.Type == TPunct && nt.P == PLBrace {
				// static block
				p.next()
				f := &Function{Kind: FuncStaticBlock, Source: p.src, Strict: true, SimpleParams: true}
				saved := p.fn
				p.fn = &fnState{inFunc: true, superProp: true, newTarget: true, classField: true, staticBlock: true, awaitPos: -1, yieldPos: -1}
				bs := p.tok.Pos
				p.expectP(PLBrace)
				for !p.isP(PRBrace) {
					if p.tok.Type == TEOF {
						p.unexpected()
					}
					f.Body = append(f.Body, p.parseStatementListItem())
				}
				p.next()
				p.fn = saved
				f.Span = p.span(bs)
				m.Kind = MemberStaticBlock
				m.Static = true
				m.Func = f
				m.Span = p.span(start)
				return m
			}
			m.Static = true
			p.next()
		}
	}
	async, gen := false, false
	kind := MemberMethod
	mstart := p.tok.Pos // the method's source text starts at its modifiers
	if p.isKw(KwAsync) {
		nt := p.peek()
		if !nt.NewlineBefore && (p.isPropertyKeyStart(nt) || nt.Type == TPunct && nt.P == PStar) {
			async = true
			p.next()
		}
	}
	if p.isP(PStar) {
		gen = true
		p.next()
	}
	if !async && !gen && (p.isKw(KwGet) || p.isKw(KwSet)) {
		nt := p.peek()
		if p.isPropertyKeyStart(nt) {
			if p.isKw(KwGet) {
				kind = MemberGetter
			} else {
				kind = MemberSetter
			}
			p.next()
		}
	}
	keyTok := p.tok
	key, computed := p.parsePropertyKey()
	m.Key = key
	m.Computed = computed
	name := ""
	if !computed {
		name = propKeyName(key)
	}
	pn, isPrivate := key.(*PrivateName)
	if p.isP(PLParen) {
		m.Kind = kind
		fk := FuncMethod
		switch kind {
		case MemberGetter:
			fk = FuncGetter
		case MemberSetter:
			fk = FuncSetter
		}
		isCtor := !m.Static && !computed && !isPrivate && name == "constructor"
		if isCtor {
			if kind != MemberMethod || async || gen {
				p.errorf(keyTok.Pos, "Class constructor may not be an accessor, generator or async")
			}
			if c.Ctor != nil {
				p.errorf(keyTok.Pos, "A class may only have one constructor")
			}
			fk = FuncClassConstructor
			if c.Super != nil {
				fk = FuncDerivedConstructor
			}
		}
		if m.Static && !computed && name == "prototype" && !isPrivate {
			p.errorf(keyTok.Pos, "Classes may not have a static property named 'prototype'")
		}
		if isPrivate {
			k := "method"
			if kind == MemberGetter {
				k = "get"
			} else if kind == MemberSetter {
				k = "set"
			}
			p.declarePrivate(pn.Name, k, m.Static, pn.Start)
		}
		f := p.parseFunctionRest(mstart, nil, fk, async, gen, true)
		f.Class = c
		if isCtor {
			c.Ctor = f
			return nil
		}
		m.Func = f
		m.Span = p.span(start)
		return m
	}
	if async || gen || kind != MemberMethod {
		p.unexpected()
	}
	// field
	if !computed && !isPrivate && (name == "constructor" || (m.Static && name == "prototype")) {
		p.errorf(keyTok.Pos, "Classes may not have a field named '%s'", name)
	}
	if isPrivate {
		p.declarePrivate(pn.Name, "field", m.Static, pn.Start)
	}
	m.Kind = MemberField
	if p.eatP(PAssign) {
		saved := p.fn
		p.fn = &fnState{inFunc: true, superProp: true, newTarget: true, classField: true, awaitPos: -1, yieldPos: -1}
		m.Init = p.parseAssignIn()
		p.fn = saved
	}
	p.consumeSemi()
	m.Span = p.span(start)
	return m
}

// ---- cover grammar conversion ----

func (p *Parser) toSimpleTarget(x Expr) Pattern {
	switch t := x.(type) {
	case *Identifier:
		if p.strict && (t.Name == "eval" || t.Name == "arguments") {
			p.errorf(t.Start, "Unexpected eval or arguments in strict mode")
		}
		return t
	case *MemberExpr:
		return t
	case *SuperMember:
		return t
	}
	p.errorf(x.Pos(), "Invalid left-hand side in assignment")
	return nil
}

// toAssignTarget converts an expression to an assignment target.
func (p *Parser) toAssignTarget(x Expr, allowPattern bool) Pattern {
	switch t := x.(type) {
	case *Identifier, *MemberExpr, *SuperMember:
		return p.toSimpleTarget(x)
	case *ArrayLiteral:
		if !allowPattern || p.parens[t] {
			break
		}
		ap := &ArrayPattern{Span: t.Span}
		for i, el := range t.Elems {
			if el == nil {
				ap.Elems = append(ap.Elems, nil)
				continue
			}
			if sp, ok := el.(*SpreadElement); ok {
				if i != len(t.Elems)-1 || p.trailingSpread[t] {
					p.errorf(sp.Start, "Rest element must be last element")
				}
				if _, ok := sp.X.(*AssignExpr); ok {
					p.errorf(sp.Start, "Invalid rest element")
				}
				ap.Rest = p.toAssignTarget(sp.X, true)
				continue
			}
			ap.Elems = append(ap.Elems, p.toAssignElement(el))
		}
		return ap
	case *ObjectLiteral:
		if !allowPattern || p.parens[t] {
			break
		}
		op := &ObjectPattern{Span: t.Span}
		for i, pr := range t.Props {
			switch pr.Kind {
			case PropSpread:
				if i != len(t.Props)-1 || p.trailingSpread[t] {
					p.errorf(pr.Start, "Rest element must be last element")
				}
				switch pr.Value.(type) {
				case *Identifier, *MemberExpr, *SuperMember:
				default:
					p.errorf(pr.Start, "Invalid rest element")
				}
				op.Rest = p.toAssignTarget(pr.Value, false)
			case PropInit, PropProto:
				var val Pattern
				if pr.Shorthand {
					id := pr.Value.(*Identifier)
					p.toSimpleTarget(id)
					val = id
					if pr.CoverInit != nil {
						val = &AssignPattern{Span: pr.Span, Target: id, Default: pr.CoverInit}
					}
				} else {
					val = p.toAssignElement(pr.Value)
				}
				op.Props = append(op.Props, &PatternProp{Span: pr.Span, Key: pr.Key, Computed: pr.Computed, Value: val})
			default:
				p.errorf(pr.Start, "Invalid destructuring assignment target")
			}
		}
		return op
	case *AssignPattern, *ObjectPattern, *ArrayPattern:
		return x.(Pattern)
	}
	p.errorf(x.Pos(), "Invalid left-hand side in assignment")
	return nil
}

func (p *Parser) toAssignElement(x Expr) Pattern {
	if a, ok := x.(*AssignExpr); ok && a.Op == "=" && !p.parens[a] {
		return &AssignPattern{Span: a.Span, Target: a.Target, Default: a.Value}
	}
	return p.toAssignTarget(x, true)
}

// toBindingElement converts an expression (from a parenthesized cover) to a
// binding element (formal parameter).
func (p *Parser) toBindingElement(x Expr) Pattern {
	if a, ok := x.(*AssignExpr); ok && a.Op == "=" && !p.parens[a] {
		return &AssignPattern{Span: a.Span, Target: p.patternToBinding(a.Target), Default: a.Value}
	}
	return p.toBindingTarget(x)
}

func (p *Parser) toBindingTarget(x Expr) Pattern {
	if p.parens[x] {
		p.errorf(x.Pos(), "Invalid destructuring assignment target")
	}
	switch t := x.(type) {
	case *Identifier:
		p.checkBindingName(t)
		return t
	case *ArrayLiteral, *ObjectLiteral:
		return p.patternToBinding(p.toAssignTarget(x, true))
	}
	p.errorf(x.Pos(), "Invalid destructuring assignment target")
	return nil
}

func (p *Parser) checkBindingName(id *Identifier) {
	k := keywords[id.Name]
	if k.IsReserved() || (p.strict && k.IsStrictReserved()) {
		p.errorf(id.Start, "Unexpected reserved word")
	}
	if p.strict && (id.Name == "eval" || id.Name == "arguments") {
		p.errorf(id.Start, "Unexpected eval or arguments in strict mode")
	}
	if id.Name == "await" && p.fn.async {
		p.errorf(id.Start, "Unexpected 'await'")
	}
	if id.Name == "yield" && (p.fn.generator || p.strict) {
		p.errorf(id.Start, "Unexpected 'yield'")
	}
}

// patternToBinding validates that an assignment pattern is a valid binding
// pattern (identifiers only as targets).
func (p *Parser) patternToBinding(pat Pattern) Pattern {
	switch t := pat.(type) {
	case *Identifier:
		p.checkBindingName(t)
		return t
	case *AssignPattern:
		t.Target = p.patternToBinding(t.Target)
		return t
	case *ArrayPattern:
		for i, e := range t.Elems {
			if e != nil {
				t.Elems[i] = p.patternToBinding(e)
			}
		}
		if t.Rest != nil {
			t.Rest = p.patternToBinding(t.Rest)
		}
		return t
	case *ObjectPattern:
		for _, pr := range t.Props {
			pr.Value = p.patternToBinding(pr.Value)
		}
		if t.Rest != nil {
			t.Rest = p.patternToBinding(t.Rest)
		}
		return t
	}
	p.errorf(pat.Pos(), "Invalid destructuring assignment target")
	return nil
}

// parseImportExpr parses import(...) and import.meta.
func (p *Parser) parseImportExpr() Expr {
	start := p.tok.Pos
	if p.tok.Escaped {
		p.unexpected()
	}
	p.next()
	if p.eatP(PDot) {
		if !(p.tok.Type == TName && p.tok.Kw == KwMeta && !p.tok.Escaped) {
			p.unexpected()
		}
		if !p.module {
			p.errorf(start, "Cannot use 'import.meta' outside a module")
		}
		p.next()
		return &ImportMeta{Span: p.span(start)}
	}
	if !p.isP(PLParen) {
		p.errorf(start, "Cannot use import statement outside a module")
	}
	p.next()
	saveNoIn := p.noIn
	p.noIn = false
	ic := &ImportCall{}
	if p.isP(PRParen) {
		p.unexpected()
	}
	ic.X = p.parseAssign(nil)
	if p.eatP(PComma) && !p.isP(PRParen) {
		ic.Options = p.parseAssign(nil)
		p.eatP(PComma)
	}
	p.expectP(PRParen)
	p.noIn = saveNoIn
	ic.Span = p.span(start)
	return ic
}

// slab hands out AST nodes from chunks that grow from slabInitSize up
// to slabMaxSize, avoiding large upfront allocations for small scripts
// and lazy reparses while keeping large parses at one alloc per 64 nodes.
type slab[T any] struct {
	buf []T
	sz  int
}

const (
	slabInitSize = 8
	slabMaxSize  = 64
)

func (s *slab[T]) alloc() *T {
	if len(s.buf) == 0 {
		if s.sz == 0 {
			s.sz = slabInitSize
		} else if s.sz < slabMaxSize {
			s.sz *= 2
		}
		s.buf = make([]T, s.sz)
	}
	x := &s.buf[0]
	s.buf = s.buf[1:]
	return x
}

func (p *Parser) markParen(n Node) {
	if p.parens == nil {
		p.parens = make(map[Node]bool)
	}
	p.parens[n] = true
}

func (p *Parser) markTrailingSpread(n Node) {
	if p.trailingSpread == nil {
		p.trailingSpread = make(map[Node]bool)
	}
	p.trailingSpread[n] = true
}

func (p *Parser) newIdent(pos, end int, name string) *Identifier {
	id := p.idents.alloc()
	*id = Identifier{Span: Span{pos, end}, Name: name}
	return id
}
