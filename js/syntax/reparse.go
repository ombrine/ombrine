package syntax

import "fmt"

// ParseCtx records the parser state a function was parsed in: what
// ReparseFunction needs to parse the same function text again on its own
// and get the same tree (lazy compilation re-parses function bodies on
// their first call instead of keeping the tree of the whole script).
type ParseCtx uint16

const (
	CtxStrict  ParseCtx = 1 << iota // enclosing code is strict
	CtxModule                       // module goal
	CtxNoIn                         // `in` is not an operator here (for-statement head)
	CtxInClass                      // inside a class body (private names may be referenced)
	CtxAsync                        // enclosing function state (arrows inherit it)
	CtxGenerator
	CtxInFunc
	CtxNewTarget
	CtxSuperProp
	CtxSuperCall
	CtxClassField
	CtxAllowReturn
)

func (p *Parser) parseCtx() ParseCtx {
	var c ParseCtx
	if p.strict {
		c |= CtxStrict
	}
	if p.module {
		c |= CtxModule
	}
	if p.noIn {
		c |= CtxNoIn
	}
	if p.cls != nil {
		c |= CtxInClass
	}
	if fn := p.fn; fn != nil {
		if fn.async {
			c |= CtxAsync
		}
		if fn.generator {
			c |= CtxGenerator
		}
		if fn.inFunc {
			c |= CtxInFunc
		}
		if fn.newTarget {
			c |= CtxNewTarget
		}
		if fn.superProp {
			c |= CtxSuperProp
		}
		if fn.superCall {
			c |= CtxSuperCall
		}
		if fn.classField {
			c |= CtxClassField
		}
		if fn.allowReturn {
			c |= CtxAllowReturn
		}
	}
	return c
}

// LazySpec identifies a function previously parsed from a source: its
// span, kind and the parser state around it (Function.ParamsPos/Ctx).
type LazySpec struct {
	Start, ParamsPos, End int
	Kind                  FuncKind
	Async, Generator      bool
	IsExpr, IsDecl        bool
	NoName                bool // the name in the text is not the function's (Function constructor)
	Ctx                   ParseCtx
}

// Spec returns the LazySpec of a parsed function.
func (f *Function) Spec() LazySpec {
	return LazySpec{Start: f.Start, ParamsPos: f.ParamsPos, End: f.End, Kind: f.Kind, Async: f.Async,
		Generator: f.Generator, IsExpr: f.IsExpr, IsDecl: f.IsDecl, Ctx: f.Ctx, NoName: f.Name == nil}
}

// SkipFunc summarizes a nested function that a re-parse does not parse
// again: its text is skipped and the Function gets Skip set.
type SkipFunc struct {
	Spec         LazySpec
	NumParams    int // Function.NumParams
	NumFormals   int // len(Function.Params)
	SimpleParams bool
	Data         any // the embedder's own summary
}

// ReparseFunction parses again the function described by s, which was
// parsed successfully from src before (so it has no early errors). The
// result is the same tree the first parse built, except that the nested
// functions found in skip (by start offset) are not parsed: their
// Function has only its span, name, kind and Skip. Only normal functions,
// arrows, methods and accessors can be re-parsed.
func ReparseFunction(src *Source, s *LazySpec, skip map[int]*SkipFunc) (f *Function, err error) {
	if s.Start < 0 || s.End > len(src.Text) || s.Start >= s.End || s.ParamsPos < s.Start || s.ParamsPos >= s.End {
		return nil, &Error{Msg: "internal error: bad lazy function span", File: src.Name}
	}
	p := newParser(src, ParseOptions{})
	p.skip = skip
	defer p.recoverErr(&err)
	c := s.Ctx
	p.strict = c&CtxStrict != 0
	if c&CtxModule != 0 {
		p.module = true
		p.lex.htmlComments = false
	}
	p.noIn = c&CtxNoIn != 0
	if c&CtxInClass != 0 {
		// references are not validated: there is no class end here, and
		// the first parse checked them
		p.cls = &classScope{declared: map[string]string{}}
	}
	p.fn = &fnState{
		async:       c&CtxAsync != 0,
		generator:   c&CtxGenerator != 0,
		inFunc:      c&CtxInFunc != 0,
		newTarget:   c&CtxNewTarget != 0,
		superProp:   c&CtxSuperProp != 0,
		superCall:   c&CtxSuperCall != 0,
		classField:  c&CtxClassField != 0,
		allowReturn: c&CtxAllowReturn != 0,
		awaitPos:    -1,
		yieldPos:    -1,
	}
	switch s.Kind {
	case FuncArrow:
		p.lex.pos = s.Start
		p.next()
		af, ok := p.parseAssign(nil).(*ArrowFunction)
		if !ok {
			return nil, reparseMismatch(src, s)
		}
		f = af.Func
	case FuncNormal:
		p.lex.pos = s.Start
		p.next()
		async := false
		if p.isKw(KwAsync) {
			async = true
			p.next()
		}
		p.expectKw(KwFunction)
		gen := p.eatP(PStar)
		var name *Identifier
		if !p.isP(PLParen) {
			if s.IsExpr {
				saved := p.fn
				p.fn = &fnState{async: async, generator: gen, inFunc: true}
				name = p.parseBindingIdent()
				p.fn = saved
			} else {
				name = p.parseBindingIdent()
			}
		}
		f = p.parseFunctionRest(s.Start, name, FuncNormal, async, gen, s.IsExpr)
		if s.NoName {
			f.Name = nil
		}
		f.IsDecl = s.IsDecl
		f.IsExpr = s.IsExpr
	case FuncMethod, FuncGetter, FuncSetter:
		p.lex.pos = s.ParamsPos
		p.next()
		f = p.parseFunctionRest(s.Start, nil, s.Kind, s.Async, s.Generator, true)
	default:
		return nil, &Error{Msg: "internal error: function kind cannot be re-parsed", File: src.Name}
	}
	if f.Start != s.Start || f.End != s.End || f.Kind != s.Kind || f.Async != s.Async || f.Generator != s.Generator {
		return nil, reparseMismatch(src, s)
	}
	return f, nil
}

func reparseMismatch(src *Source, s *LazySpec) error {
	return &Error{Msg: fmt.Sprintf("internal error: lazy function at %d..%d re-parsed differently", s.Start, s.End), File: src.Name, Pos: s.Start}
}

// skipped returns the summary of the function starting at start if the
// parse may skip it.
func (p *Parser) skipped(start int, kind FuncKind, async, gen bool) *SkipFunc {
	sk := p.skip[start]
	if sk == nil || sk.Spec.Kind != kind || sk.Spec.Async != async || sk.Spec.Generator != gen || sk.Spec.End <= p.tok.Pos || sk.Spec.End > len(p.src.Text) {
		return nil
	}
	return sk
}

// skipTo fills f from sk and moves past its text (the current token is
// the first token after the function's start that the caller consumed).
func (p *Parser) skipTo(f *Function, sk *SkipFunc) {
	f.Skip = sk
	f.ParamsPos, f.Ctx = sk.Spec.ParamsPos, sk.Spec.Ctx
	f.NumParams, f.SimpleParams = sk.NumParams, sk.SimpleParams
	f.IsDecl = sk.Spec.IsDecl
	p.lex.pos = sk.Spec.End
	p.lex.afterNewline = false
	p.tok.End = sk.Spec.End
	p.next()
}
