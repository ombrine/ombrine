package syntax

// ES module syntax: import/export declarations, import(), import.meta.

// ModuleInfo describes the static import/export structure of a module.
// Export declarations are lowered: `export <decl>` leaves the declaration
// in Program.Body, `export default <expr>` becomes an ExportDefaultExpr
// statement initializing the local binding "*default*", and import and
// export-list declarations are removed from the body.
type ModuleInfo struct {
	Requests        []ModuleRequest // in source order, unique by specifier
	Imports         []ImportEntry
	LocalExports    []ExportEntry // ExportName <- LocalName
	IndirectExports []ExportEntry // ExportName <- ImportName of Module ("*" = namespace)
	StarExports     []ExportEntry // export * from Module
	HasTLA          bool          // top-level await
}

// ModuleRequest is a requested module specifier.
type ModuleRequest struct {
	Specifier string
	Pos       int
}

// ImportEntry binds LocalName to ImportName of Module. ImportName is "*"
// for namespace imports.
type ImportEntry struct {
	Module     string
	ImportName string
	LocalName  string
	Pos        int
}

// ExportEntry is a module export.
type ExportEntry struct {
	ExportName string
	LocalName  string
	Module     string
	ImportName string
	Pos        int
}

// DefaultBinding is the local binding name of `export default <expr>`
// and anonymous default function/class declarations.
const DefaultBinding = "*default*"

// ExportDefaultExpr is `export default AssignmentExpression;`.
type ExportDefaultExpr struct {
	Span
	X Expr
}

func (*ExportDefaultExpr) stmtNode() {}

// ImportCall is `import(specifier [, options])`.
type ImportCall struct {
	Span
	X       Expr
	Options Expr
}

func (*ImportCall) exprNode() {}

// ImportMeta is `import.meta`.
type ImportMeta struct {
	Span
}

func (*ImportMeta) exprNode() {}

// ParseModule parses module code.
func ParseModule(src *Source) (prog *Program, err error) {
	p := newParser(src, ParseOptions{Strict: true})
	p.module = true
	p.lex.htmlComments = false
	p.fn.async = true // top-level await
	p.mod = &ModuleInfo{}
	defer p.recoverErr(&err)
	prog = p.parseModuleProgram()
	return prog, nil
}

// ParseModuleRequests parses module code like ParseModule but returns
// only its static module requests, in source order. Each top-level
// statement's tree is dropped once it is parsed, so memory stays bounded
// by the largest statement instead of growing with the whole module
// (module graph prefetching only needs the import list). It fails when
// ParseModule would.
func ParseModuleRequests(src *Source) (reqs []ModuleRequest, err error) {
	p := newParser(src, ParseOptions{Strict: true})
	p.module = true
	p.lex.htmlComments = false
	p.fn.async = true
	p.mod = &ModuleInfo{}
	p.dropBody = true
	defer p.recoverErr(&err)
	p.parseModuleProgram()
	return p.mod.Requests, nil
}

func (p *Parser) parseModuleProgram() *Program {
	p.next()
	prog := &Program{Source: p.src, Strict: true, Module: p.mod}
	top := p.fn
	exported := map[string]bool{}
	addExport := func(name string, pos int) {
		if exported[name] {
			p.errorf(pos, "Duplicate export of '%s'", name)
		}
		exported[name] = true
	}
	for p.tok.Type != TEOF {
		if p.dropBody {
			// requests only: forget the statements parsed so far (the
			// node-keyed side tables only matter inside a statement)
			clear(prog.Body)
			prog.Body = prog.Body[:0]
			clear(p.parens)
			clear(p.trailingSpread)
		}
		switch {
		case p.isKw(KwImport) && !p.tok.Escaped:
			nt := p.peek()
			if nt.Type == TPunct && (nt.P == PLParen || nt.P == PDot) {
				prog.Body = append(prog.Body, p.parseStatement())
				continue
			}
			p.parseImportDecl()
		case p.isKw(KwExport) && !p.tok.Escaped:
			if st := p.parseExportDecl(addExport); st != nil {
				prog.Body = append(prog.Body, st)
			}
		default:
			prog.Body = append(prog.Body, p.parseStatementListItem())
		}
	}
	p.mod.HasTLA = top.sawAwait
	prog.End = len(p.src.Text)
	return prog
}

func (p *Parser) addRequest(spec string, pos int) {
	if p.reqSet == nil {
		p.reqSet = make(map[string]struct{}, 8)
	}
	if _, ok := p.reqSet[spec]; ok {
		return
	}
	p.reqSet[spec] = struct{}{}
	p.mod.Requests = append(p.mod.Requests, ModuleRequest{Specifier: spec, Pos: pos})
}

// parseModuleSpecifier parses `from "x"` (the `from` already consumed) or a
// bare string, plus optional import attributes.
func (p *Parser) parseModuleSpecifier() string {
	if p.tok.Type != TString {
		p.unexpected()
	}
	s := p.tok.Value
	pos := p.tok.Pos
	p.next()
	p.addRequest(s, pos)
	// import attributes: with { type: "json" }
	if (p.isKw(KwWith) || p.tok.Type == TName && p.tok.Value == "assert" && !p.tok.NewlineBefore) && !p.tok.Escaped {
		p.next()
		p.expectP(PLBrace)
		for !p.isP(PRBrace) {
			if p.tok.Type != TName && p.tok.Type != TString {
				p.unexpected()
			}
			p.next()
			p.expectP(PColon)
			if p.tok.Type != TString {
				p.unexpected()
			}
			p.next()
			if !p.isP(PRBrace) {
				p.expectP(PComma)
			}
		}
		p.next()
	}
	return s
}

// parseModuleExportName parses IdentifierName or a string literal.
func (p *Parser) parseModuleExportName() (name string, isString bool, tok Token) {
	tok = p.tok
	switch tok.Type {
	case TString:
		if !wellFormed(tok.Value) {
			p.errorf(tok.Pos, "Invalid module export name: contains unpaired surrogate")
		}
		p.next()
		return tok.Value, true, tok
	case TName:
		p.next()
		return tok.Value, false, tok
	}
	p.unexpected()
	return "", false, tok
}

func wellFormed(s string) bool {
	// WTF-8 encodes lone surrogates as ED A0..BF xx
	for i := 0; i+1 < len(s); i++ {
		if s[i] == 0xED && s[i+1] >= 0xA0 {
			return false
		}
	}
	return true
}

func (p *Parser) parseImportDecl() {
	start := p.tok.Pos
	p.next()
	if p.tok.Type == TString {
		p.parseModuleSpecifier()
		p.consumeSemi()
		return
	}
	type pending struct {
		imported, local string
		pos             int
	}
	var list []pending
	needFrom := false
	if p.tok.Type == TName && !p.isP(PLBrace) {
		// default binding
		id := p.parseBindingIdent()
		list = append(list, pending{"default", id.Name, id.Start})
		needFrom = true
		if !p.eatP(PComma) {
			goto from
		}
	}
	if p.isP(PStar) {
		p.next()
		if !(p.tok.Type == TName && p.tok.Kw == KwAs && !p.tok.Escaped) {
			p.unexpected()
		}
		p.next()
		id := p.parseBindingIdent()
		list = append(list, pending{"*", id.Name, id.Start})
		needFrom = true
	} else if p.isP(PLBrace) {
		p.next()
		for !p.isP(PRBrace) {
			name, isStr, tok := p.parseModuleExportName()
			local := name
			pos := tok.Pos
			if p.tok.Type == TName && p.tok.Kw == KwAs && !p.tok.Escaped {
				p.next()
				id := p.parseBindingIdent()
				local, pos = id.Name, id.Start
			} else {
				if isStr {
					p.unexpected()
				}
				p.checkIdentName(tok, true)
			}
			list = append(list, pending{name, local, pos})
			if !p.isP(PRBrace) {
				p.expectP(PComma)
			}
		}
		p.next()
		needFrom = true
	} else if !needFrom {
		p.unexpected()
	}
from:
	if !(p.tok.Type == TName && p.tok.Kw == KwFrom && !p.tok.Escaped) {
		p.errorf(p.tok.Pos, "Unexpected token %s, expected 'from'", p.tokText(p.tok))
	}
	p.next()
	spec := p.parseModuleSpecifier()
	p.consumeSemi()
	_ = start
	for _, e := range list {
		p.mod.Imports = append(p.mod.Imports, ImportEntry{Module: spec, ImportName: e.imported, LocalName: e.local, Pos: e.pos})
	}
}

func (p *Parser) parseExportDecl(addExport func(string, int)) Stmt {
	start := p.tok.Pos
	p.next()
	switch {
	case p.isP(PStar):
		p.next()
		as := ""
		hasAs := false
		asPos := p.tok.Pos
		if p.tok.Type == TName && p.tok.Kw == KwAs && !p.tok.Escaped {
			p.next()
			asPos = p.tok.Pos
			as, _, _ = p.parseModuleExportName()
			hasAs = true
		}
		if !(p.tok.Type == TName && p.tok.Kw == KwFrom && !p.tok.Escaped) {
			p.unexpected()
		}
		p.next()
		spec := p.parseModuleSpecifier()
		p.consumeSemi()
		if hasAs {
			addExport(as, asPos)
			p.mod.IndirectExports = append(p.mod.IndirectExports, ExportEntry{ExportName: as, Module: spec, ImportName: "*", Pos: asPos})
		} else {
			p.mod.StarExports = append(p.mod.StarExports, ExportEntry{Module: spec, Pos: start})
		}
		return nil
	case p.isP(PLBrace):
		p.next()
		type spec struct {
			local, exported string
			localTok        Token
			localStr        bool
			pos             int
		}
		var specs []spec
		for !p.isP(PRBrace) {
			local, isStr, tok := p.parseModuleExportName()
			exported := local
			pos := tok.Pos
			if p.tok.Type == TName && p.tok.Kw == KwAs && !p.tok.Escaped {
				p.next()
				pos = p.tok.Pos
				exported, _, _ = p.parseModuleExportName()
			}
			specs = append(specs, spec{local, exported, tok, isStr, pos})
			if !p.isP(PRBrace) {
				p.expectP(PComma)
			}
		}
		p.next()
		if p.tok.Type == TName && p.tok.Kw == KwFrom && !p.tok.Escaped {
			p.next()
			src := p.parseModuleSpecifier()
			p.consumeSemi()
			for _, s := range specs {
				addExport(s.exported, s.pos)
				p.mod.IndirectExports = append(p.mod.IndirectExports, ExportEntry{ExportName: s.exported, Module: src, ImportName: s.local, Pos: s.pos})
			}
			return nil
		}
		p.consumeSemi()
		for _, s := range specs {
			if s.localStr {
				p.errorf(s.localTok.Pos, "A string literal cannot be used as an exported binding without `from`")
			}
			if s.localTok.Kw.IsReserved() || s.localTok.Kw.IsStrictReserved() || s.localTok.Kw == KwAwait {
				p.errorf(s.localTok.Pos, "Unexpected reserved word '%s'", s.local)
			}
			addExport(s.exported, s.pos)
			p.mod.LocalExports = append(p.mod.LocalExports, ExportEntry{ExportName: s.exported, LocalName: s.local, Pos: s.localTok.Pos})
		}
		return nil
	case p.isKw(KwDefault):
		defPos := p.tok.Pos
		p.next()
		addExport("default", defPos)
		switch {
		case p.isKw(KwFunction) || p.isAsyncFunction():
			fstart := p.tok.Pos
			async := false
			if p.isKw(KwAsync) {
				async = true
				p.next()
			}
			p.expectKw(KwFunction)
			gen := p.eatP(PStar)
			var name *Identifier
			if !p.isP(PLParen) {
				name = p.parseBindingIdent()
			}
			local := DefaultBinding
			if name != nil {
				local = name.Name
			} else {
				name = &Identifier{Span: Span{fstart, fstart}, Name: DefaultBinding}
			}
			f := p.parseFunctionRest(fstart, name, FuncNormal, async, gen, false)
			f.IsDecl = true
			p.mod.LocalExports = append(p.mod.LocalExports, ExportEntry{ExportName: "default", LocalName: local, Pos: defPos})
			return &FunctionDecl{Span: f.Span, Func: f}
		case p.isKw(KwClass):
			nt := p.peek()
			var c *Class
			if nt.Type == TName && !(nt.Kw == KwExtends) {
				c = p.parseClass(false)
			} else {
				c = p.parseClass(true)
				c.Name = &Identifier{Span: Span{c.Start, c.Start}, Name: DefaultBinding}
			}
			p.mod.LocalExports = append(p.mod.LocalExports, ExportEntry{ExportName: "default", LocalName: c.Name.Name, Pos: defPos})
			return &ClassDecl{Span: c.Span, Class: c}
		}
		x := p.parseAssignIn()
		p.consumeSemi()
		p.mod.LocalExports = append(p.mod.LocalExports, ExportEntry{ExportName: "default", LocalName: DefaultBinding, Pos: defPos})
		return &ExportDefaultExpr{Span: p.span(start), X: x}
	case p.isKw(KwVar) || p.isKw(KwConst) || p.isLetDecl():
		kind := p.tok.Value
		st := p.parseVarStmt(kind)
		if vd, ok := st.(*VarDecl); ok {
			for _, d := range vd.Decls {
				BoundNames(d.Target, func(id *Identifier) {
					addExport(id.Name, id.Start)
					p.mod.LocalExports = append(p.mod.LocalExports, ExportEntry{ExportName: id.Name, LocalName: id.Name, Pos: id.Start})
				})
			}
		}
		return st
	case p.isKw(KwFunction) || p.isAsyncFunction():
		fstart := p.tok.Pos
		async := false
		if p.isKw(KwAsync) {
			async = true
			p.next()
		}
		st := p.parseFunctionDecl(async, fstart).(*FunctionDecl)
		n := st.Func.Name
		addExport(n.Name, n.Start)
		p.mod.LocalExports = append(p.mod.LocalExports, ExportEntry{ExportName: n.Name, LocalName: n.Name, Pos: n.Start})
		return st
	case p.isKw(KwClass):
		st := p.parseClassDecl().(*ClassDecl)
		n := st.Class.Name
		addExport(n.Name, n.Start)
		p.mod.LocalExports = append(p.mod.LocalExports, ExportEntry{ExportName: n.Name, LocalName: n.Name, Pos: n.Start})
		return st
	}
	p.unexpected()
	return nil
}
