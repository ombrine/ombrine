package js

import (
	"browser/js/regexp"
	"browser/js/syntax"
)

type bindKind uint8

const (
	bVar bindKind = iota
	bLet
	bConst
	bClass
	bParam
	bFunc // function declaration (var-scoped at function top, lexical in blocks)
	bCatch
	bCallee // named function expression self binding (immutable)
	bClassInner
	bThis
	bNewTarget
	bArguments
	bPrivate // private name (#x)
	bHidden  // compiler-internal (class field keys, private methods)
	bImport  // module import binding (indirect, immutable)
)

type locKind uint8

const (
	locNone locKind = iota
	locReg
	locArg
	locEnv
	locImport // module import cell (index into the module's import table)
)

// binding is a declared name. The scopes that enclose lazily compiled
// functions are kept with their bindings as long as the code, so it is
// packed (48 bytes; see TestLazyStubSize).
type binding struct {
	name     string
	scope    *scope
	index    int
	declEnd  int32 // source offset after which the binding is initialized
	paramIdx int32
	kind     bindKind
	loc      locKind
	captured bool
	needsTDZ bool
	earlyRef bool // referenced at a source position before declEnd
}

// noTDZInit reports whether a register-allocated lexical binding can skip
// its TDZ initialization: every reference follows the declaration in the
// source and is compiled without a TDZ check (see needsTDZCheck), so the
// uninitialized state is never observed.
func (b *binding) noTDZInit() bool {
	return b.loc == locReg && !b.earlyRef && !b.needsTDZ && !b.captured && !b.scope.dynamic && b.kind != bImport
}

func (b *binding) isLexical() bool {
	switch b.kind {
	case bLet, bConst, bClass, bClassInner:
		return true
	}
	return false
}

func (b *binding) isConst() bool {
	return b.kind == bConst || b.kind == bClassInner || b.kind == bCallee || b.kind == bImport
}

type scopeKind uint8

const (
	scFunction scopeKind = iota
	scBlock
	scCatch
	scClass
	scWith
	scScript
	scEval
	scSwitch
)

type scope struct {
	parent *scope
	fs     *funcScope
	// order lists the bindings as declared (and the pseudo-bindings of
	// `this` and new.target, which have no name to look up); byName
	// indexes the names of scopes with at least scopeMapMin bindings
	// (see lookup: most scopes declare a few names, and the scopes that
	// enclose lazily compiled functions are kept as long as the code)
	order      []*binding
	byName     map[string]*binding
	desc       *scopeDesc
	descIdx    int
	envSize    int
	funcDecls  []*syntax.Function // hoisted function declarations to instantiate on entry
	annexB     []*syntax.Function // block functions also assigned to var scope
	kind       scopeKind
	dynamic    bool
	hasEnv     bool
	evalTarget bool // sloppy eval may add vars here
	catchPat   bool // catch scope whose parameter is a pattern
	pruned     bool // syntax tree references dropped (kept by lazy functions)
}

// scopeMapMin is the number of bindings from which a scope indexes its
// names with a map; smaller scopes are searched in declaration order (a
// map costs more memory than the bindings of such a scope, and is no
// faster to search).
const scopeMapMin = 16

// lookup returns the binding of name declared in s itself, or nil.
func (s *scope) lookup(name string) *binding {
	if s.byName != nil {
		return s.byName[name]
	}
	for _, b := range s.order {
		if b.name == name && b.kind != bThis && b.kind != bNewTarget {
			return b
		}
	}
	return nil
}

// add declares b (a name that s does not declare yet) in s.
func (s *scope) add(b *binding) {
	if s.byName == nil && len(s.order) >= scopeMapMin {
		s.byName = make(map[string]*binding, len(s.order)+1)
		for _, x := range s.order {
			if x.kind != bThis && x.kind != bNewTarget {
				s.byName[x.name] = x
			}
		}
	}
	if s.byName != nil {
		s.byName[b.name] = b
	}
	s.order = append(s.order, b)
}

// numNames returns the number of names s declares.
func (s *scope) numNames() int {
	n := 0
	for _, b := range s.order {
		if b.kind != bThis && b.kind != bNewTarget {
			n++
		}
	}
	return n
}

type funcScope struct {
	node    *syntax.Function
	parent  *funcScope
	top     *scope
	thisB   *binding
	ntB     *binding
	argsB   *binding
	calleeB *binding
	class   *syntax.Class
	// the declarations of a script or eval program (noTopDecls for
	// functions: read through the promoted fields, written through decls)
	*topDecls
	// what nested functions need to be skipped when this function is
	// compiled lazily (see skipData in lazy.go)
	children []*funcScope
	free     []freeRef      // references to bindings of enclosing functions
	freeIdx  map[string]int // index into free (large lists)
	skip     *skipData      // the function was skipped by a re-parse
	// (the flags are together: funcScopes are kept for the functions that
	// enclose lazy stubs, see TestLazyStubSize)
	strict     bool
	arrow      bool
	isScript   bool
	isEval     bool
	isModule   bool // module body (synthetic function)
	hasEval    bool // contains a direct eval call (own body)
	mappedArgs bool
	derived    bool
	classCtor  bool
	usesThis   bool
	usesArgs   bool
	usesSuper  bool
	fieldInit  bool // synthetic class field initializer / static block
	out        outEffects
	iife       bool // called where it is defined: compiled eagerly
	frozen     bool // kept by lazy stubs (compiled; must not change)
}

// topDecls holds the top-level declarations of a script or eval program.
// Only their funcScope has one: a funcScope is made for every function
// analyzed, and kept for the functions that enclose lazy stubs.
type topDecls struct {
	// script-level declarations (global)
	globalVars    []string
	globalFuncs   []*syntax.Function
	globalLets    []string
	globalConsts  []string
	globalClasses []string
	evalVars      []string // sloppy eval: vars declared into caller
	evalFuncs     []*syntax.Function
	// membership sets for the slices above (large scripts declare tens of
	// thousands of globals; linear scans made hoisting quadratic)
	globalVarSet  map[string]struct{}
	globalLexKind map[string]bool // let/class (false) or const (true)
	evalVarSet    map[string]struct{}
	evalAnnexB    []string         // sloppy eval: Annex B block function names (not also var/function names)
	evalAnnexReg  map[string]int32 // compiler: register holding whether evalAnnexB[i] was declared
}

// noTopDecls is the topDecls of every funcScope without declarations of
// its own. It stays empty: nothing may write through it (see decls).
var noTopDecls = &topDecls{}

// newFuncScope returns a funcScope without top-level declarations.
func newFuncScope(fs funcScope) *funcScope {
	fs.topDecls = noTopDecls
	return &fs
}

// decls returns fs's own topDecls, for writing.
func (fs *funcScope) decls() *topDecls {
	if fs.topDecls == noTopDecls {
		fs.topDecls = &topDecls{}
	}
	return fs.topDecls
}

// analysis holds the results of scope analysis.
type analysis struct {
	scopes   map[syntax.Node]*scope
	funcs    map[*syntax.Function]*funcScope
	classes  map[*syntax.Class]*classInfo
	strict   bool
	errs     []*syntax.Error
	src      *syntax.Source
	evalOpts *evalContext
	// scratch buffers reused by the compilers of one compilation (a
	// function's code is built in a scratch buffer and copied out at the
	// end, instead of growing a fresh slice per function)
	codeBufs [][]int32
	lineBufs [][]pcPos
	// lazy function stubs created by this compilation (see pruneLazy)
	lazy []*FuncCode
	// regular expression literals compiled (validated) by the analyzer
	regexps map[*syntax.RegExpLiteral]any
	// freeLeft is the number of free-name entries (funcScope.free) the
	// analysis may still record. A reference is recorded in every
	// function between it and its binding, so the lists grow as nesting
	// depth x names; past the budget the lists are dropped and the
	// analysis compiles every function eagerly (lazy stubs need them).
	freeLeft int
}

// Free-name budget of an analysis: freeBudgetMin entries plus
// freeBudgetPerByte per byte of the analyzed text (real bundles stay far
// below one entry per byte).
const (
	freeBudgetMin     = 1 << 16
	freeBudgetPerByte = 1
)

func freeBudget(textLen int) int { return freeBudgetMin + freeBudgetPerByte*textLen }

// lazyOff reports whether the analysis went over its free-name budget
// (lazy compilation is then off for the functions it compiles).
func (a *analysis) lazyOff() bool { return a.freeLeft < 0 }

// dropFree releases the free-name lists of the analysis once it is over
// budget.
func (a *analysis) dropFree() {
	for _, fs := range a.funcs {
		if !fs.frozen {
			fs.free, fs.freeIdx = nil, nil
		}
	}
}

type classInfo struct {
	scope       *scope
	fieldInit   *syntax.Function // synthetic instance field initializer
	staticInit  *syntax.Function // synthetic static initializer
	fieldKeys   map[*syntax.ClassMember]*binding
	privMethods map[*syntax.ClassMember]*binding
	privNames   map[string]*binding
	brand       *binding
}

type resolution struct {
	b       *binding
	crossFn bool
	dynamic bool // must look up by name at runtime
	global  bool
}

type analyzer struct {
	inDecl bool // walking a declaration's binding pattern
	a      *analysis
	scope  *scope
	fs     *funcScope
	depth  int // recursion depth of stmt/expr/pattern, see enter
	// forOfHead is set while analyzing the var declaration of a for-of head
	forOfHead bool
	// module analysis: the synthetic function wrapping the module body
	moduleFunc *syntax.Function
	moduleInfo *syntax.ModuleInfo
	// funcDeclIdx indexes s.funcDecls by name for scopes with many functions.
	funcDeclIdx map[*scope]map[string]int
	iife        *syntax.Function // function expression being called where it is defined
}

func newAnalysis(src *syntax.Source) *analysis {
	return &analysis{
		scopes:   map[syntax.Node]*scope{},
		funcs:    map[*syntax.Function]*funcScope{},
		classes:  map[*syntax.Class]*classInfo{},
		src:      src,
		freeLeft: freeBudget(len(src.Text)),
	}
}

func (an *analyzer) errorf(pos int, msg string) {
	line, col := an.a.src.Position(pos)
	panic(&syntax.Error{Msg: msg, File: an.a.src.Name, Pos: pos, Line: line, Col: col})
}

func (an *analyzer) pushScope(kind scopeKind, node syntax.Node) *scope {
	// names is allocated by the first declaration (most block scopes
	// declare nothing)
	s := &scope{kind: kind, parent: an.scope, fs: an.fs}
	if node != nil {
		an.a.scopes[node] = s
	}
	an.scope = s
	return s
}

func (an *analyzer) popScope() { an.scope = an.scope.parent }

func (an *analyzer) declare(s *scope, name string, kind bindKind, pos int) *binding {
	if b := s.lookup(name); b != nil {
		// redeclaration rules
		lex := func(k bindKind) bool {
			return k == bLet || k == bConst || k == bClass || k == bImport
		}
		if lex(kind) || lex(b.kind) {
			if !(b.kind == bParam && kind == bVar) {
				an.errorf(pos, "Identifier '"+name+"' has already been declared")
			}
		}
		if s.kind != scFunction && s.kind != scScript && s.kind != scEval && (kind == bFunc && b.kind == bFunc) && an.fs.strict {
			an.errorf(pos, "Identifier '"+name+"' has already been declared")
		}
		if kind == bFunc && (b.kind == bVar || b.kind == bParam || b.kind == bFunc) {
			b.kind = bFunc
			if b.kind == bParam {
				b.kind = bParam
			}
		}
		if kind == bCatch {
			return b
		}
		return b
	}
	b := &binding{name: name, kind: kind, scope: s, declEnd: int32(pos)}
	s.add(b)
	return b
}

// varScope returns the nearest var-declaration target scope.
func (an *analyzer) varScope() *scope {
	for s := an.scope; s != nil; s = s.parent {
		if s.kind == scFunction || s.kind == scScript || s.kind == scEval {
			return s
		}
	}
	return nil
}

// ---- entry points ----

func analyzeProgram(prog *syntax.Program, ec *evalContext) (a *analysis, err error) {
	a = newAnalysis(prog.Source)
	a.strict = prog.Strict
	a.evalOpts = ec
	an := &analyzer{a: a}
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(*syntax.Error); ok {
				err = e
				return
			}
			panic(r)
		}
	}()
	fs := newFuncScope(funcScope{isScript: ec == nil, isEval: ec != nil, strict: prog.Strict})
	an.fs = fs
	kind := scScript
	if ec != nil {
		kind = scEval
	}
	top := an.pushScope(kind, prog)
	fs.top = top
	if ec != nil {
		if ec.strict || prog.Strict {
			fs.strict = true
		}
		top.dynamic = true
		// eval code: `this`, `new.target` come from the frame (passed by the caller)
	}
	an.hoistDeclarations(prog.Body, top, true)
	if ec != nil && len(ec.paramNames) > 0 && !fs.strict {
		// eval in parameter expressions may not redeclare the parameter
		// scope's bindings (parameters and "arguments")
		if len(fs.evalVars)*len(ec.paramNames) > 64 {
			paramSet := make(map[string]struct{}, len(ec.paramNames))
			for _, p := range ec.paramNames {
				paramSet[p] = struct{}{}
			}
			for i, v := range fs.evalVars {
				if i&255 == 255 {
					an.a.src.Poll()
				}
				if _, ok := paramSet[v]; ok {
					an.errorf(0, "Identifier '"+v+"' has already been declared")
				}
			}
		} else {
			for _, v := range fs.evalVars {
				for _, p := range ec.paramNames {
					if v == p {
						an.errorf(0, "Identifier '"+v+"' has already been declared")
					}
				}
			}
		}
	}
	an.stmts(prog.Body)
	an.popScope()
	return a, nil
}

// hoistDeclarations declares var/function/lexical names for a function or
// script body (top level).
func (an *analyzer) hoistDeclarations(body []syntax.Stmt, s *scope, isTop bool) {
	fs := an.fs
	globalLevel := (s.kind == scScript) || (s.kind == scEval && !fs.strict)
	// vars (recursively, not into functions)
	var vars []*syntax.Identifier
	for _, st := range body {
		collectVars(st, &vars)
	}
	for _, id := range vars {
		if globalLevel {
			if s.kind == scScript {
				fs.addGlobalVar(id.Name)
			} else {
				fs.addEvalVar(id.Name)
			}
			continue
		}
		an.declare(s, id.Name, bVar, id.Start)
	}
	// top-level function declarations and lexical declarations
	for _, st := range body {
		switch d := st.(type) {
		case *syntax.FunctionDecl:
			name := d.Func.Name.Name
			if globalLevel {
				if s.kind == scScript {
					if isConst, ok := fs.globalLexKind[name]; ok && !isConst {
						an.errorf(d.Func.Name.Start, "Identifier '"+name+"' has already been declared")
					}
					td := fs.decls()
					td.globalFuncs = append(td.globalFuncs, d.Func)
					fs.addGlobalVar(name)
				} else {
					td := fs.decls()
					td.evalFuncs = append(td.evalFuncs, d.Func)
					fs.addEvalVar(name)
				}
				continue
			}
			if fs.isModule && s == fs.top {
				// module-level functions are lexical declarations
				if s.lookup(name) != nil {
					an.errorf(d.Func.Name.Start, "Identifier '"+name+"' has already been declared")
				}
			}
			an.declare(s, name, bFunc, d.Func.Name.Start)
			s.funcDecls = append(s.funcDecls, d.Func)
		case *syntax.VarDecl:
			if d.Kind == "var" {
				continue
			}
			k := bLet
			if d.Kind == "const" {
				k = bConst
			}
			for _, dd := range d.Decls {
				syntax.BoundNames(dd.Target, func(id *syntax.Identifier) {
					if s.kind == scScript {
						an.declareGlobalLex(id, d.Kind == "const")
						return
					}
					b := an.declare(s, id.Name, k, id.Start)
					b.declEnd = int32(dd.End)
				})
			}
		case *syntax.ClassDecl:
			id := d.Class.Name
			if s.kind == scScript {
				an.declareGlobalLex(id, false)
				td := fs.decls()
				td.globalClasses = append(td.globalClasses, id.Name)
				continue
			}
			b := an.declare(s, id.Name, bClass, id.Start)
			b.declEnd = int32(d.End)
		}
	}
	if s.kind == scScript {
		// lexical vs var conflicts
		if len(fs.globalLexKind) > 0 {
			for _, v := range fs.globalVars {
				if _, ok := fs.globalLexKind[v]; ok {
					an.errorf(0, "Identifier '"+v+"' has already been declared")
				}
			}
		}
	}
}

func (an *analyzer) declareGlobalLex(id *syntax.Identifier, isConst bool) {
	fs := an.fs
	if _, ok := fs.globalLexKind[id.Name]; ok {
		an.errorf(id.Start, "Identifier '"+id.Name+"' has already been declared")
	}
	td := fs.decls()
	if td.globalLexKind == nil {
		td.globalLexKind = map[string]bool{}
	}
	td.globalLexKind[id.Name] = isConst
	if isConst {
		td.globalConsts = append(td.globalConsts, id.Name)
	} else {
		td.globalLets = append(td.globalLets, id.Name)
	}
}

// addGlobalVar records a script-level var/function name once.
func (fs *funcScope) addGlobalVar(name string) {
	if _, ok := fs.globalVarSet[name]; ok {
		return
	}
	td := fs.decls()
	if td.globalVarSet == nil {
		td.globalVarSet = map[string]struct{}{}
	}
	td.globalVarSet[name] = struct{}{}
	td.globalVars = append(td.globalVars, name)
}

// addEvalVar records a sloppy-eval var/function name once.
func (fs *funcScope) addEvalVar(name string) {
	if _, ok := fs.evalVarSet[name]; ok {
		return
	}
	td := fs.decls()
	if td.evalVarSet == nil {
		td.evalVarSet = map[string]struct{}{}
	}
	td.evalVarSet[name] = struct{}{}
	td.evalVars = append(td.evalVars, name)
}

// collectVars collects var-declared names (not entering functions).
func collectVars(st syntax.Stmt, out *[]*syntax.Identifier) {
	switch s := st.(type) {
	case *syntax.VarDecl:
		if s.Kind == "var" {
			for _, d := range s.Decls {
				syntax.BoundNames(d.Target, func(id *syntax.Identifier) { *out = append(*out, id) })
			}
		}
	case *syntax.BlockStmt:
		for _, x := range s.Body {
			collectVars(x, out)
		}
	case *syntax.IfStmt:
		for {
			collectVars(s.Then, out)
			next, ok := s.Else.(*syntax.IfStmt)
			if !ok {
				break
			}
			s = next
		}
		if s.Else != nil {
			collectVars(s.Else, out)
		}
	case *syntax.ForStmt:
		if vd, ok := s.Init.(*syntax.VarDecl); ok {
			collectVars(vd, out)
		}
		collectVars(s.Body, out)
	case *syntax.ForInStmt:
		if vd, ok := s.Left.(*syntax.VarDecl); ok {
			collectVars(vd, out)
		}
		collectVars(s.Body, out)
	case *syntax.ForOfStmt:
		if vd, ok := s.Left.(*syntax.VarDecl); ok {
			collectVars(vd, out)
		}
		collectVars(s.Body, out)
	case *syntax.WhileStmt:
		collectVars(s.Body, out)
	case *syntax.DoWhileStmt:
		collectVars(s.Body, out)
	case *syntax.TryStmt:
		collectVars(s.Block, out)
		if s.Handler != nil {
			collectVars(s.Handler, out)
		}
		if s.Finalizer != nil {
			collectVars(s.Finalizer, out)
		}
	case *syntax.SwitchStmt:
		for _, c := range s.Cases {
			for _, x := range c.Body {
				collectVars(x, out)
			}
		}
	case *syntax.LabeledStmt:
		collectVars(s.Body, out)
	case *syntax.WithStmt:
		collectVars(s.Body, out)
	}
}

// checkVarConflict reports a var declaration that hoists across a block
// with a lexical declaration (or block function) of the same name. A
// simple catch parameter may be redeclared by var (Annex B.3.4) except in
// a for-of head.
func (an *analyzer) checkVarConflict(id *syntax.Identifier, forOf bool) {
	for sc := an.scope; sc != nil; sc = sc.parent {
		if sc.kind == scFunction || sc.kind == scScript || sc.kind == scEval {
			return
		}
		b := sc.lookup(id.Name)
		if b == nil {
			continue
		}
		if sc.kind == scCatch && b.kind == bCatch {
			if sc.catchPat || forOf {
				an.errorf(id.Start, "Identifier '"+id.Name+"' has already been declared")
			}
			continue
		}
		if b.isLexical() || b.kind == bFunc {
			an.errorf(id.Start, "Identifier '"+id.Name+"' has already been declared")
		}
	}
}

// hoistBlock declares lexical names in a block scope.
func (an *analyzer) hoistBlock(body []syntax.Stmt, s *scope) {
	for i, st := range body {
		if i&255 == 255 {
			an.a.src.Poll()
		}
		an.hoistBlockStmt(st, s)
	}
}

func (an *analyzer) hoistBlockStmt(st syntax.Stmt, s *scope) {
	switch d := st.(type) {
	case *syntax.FunctionDecl:
		name := d.Func.Name.Name
		if existing := s.lookup(name); existing != nil && existing.kind == bFunc {
			plain := !an.fs.strict && !d.Func.Async && !d.Func.Generator
			var idxMap map[string]int
			if an.funcDeclIdx != nil {
				idxMap = an.funcDeclIdx[s]
			}
			if idxMap != nil {
				if i, ok := idxMap[name]; ok {
					if f := s.funcDecls[i]; f.Async || f.Generator {
						plain = false
					}
					if !plain {
						an.errorf(d.Func.Name.Start, "Identifier '"+name+"' has already been declared")
					}
					// sloppy duplicate block function: last wins
					s.funcDecls[i] = d.Func
					return
				}
			}
			for _, f := range s.funcDecls {
				if f.Name.Name == name && (f.Async || f.Generator) {
					plain = false
				}
			}
			if !plain {
				an.errorf(d.Func.Name.Start, "Identifier '"+name+"' has already been declared")
			}
			// sloppy duplicate block function: last wins
			for i, f := range s.funcDecls {
				if f.Name.Name == name {
					s.funcDecls[i] = d.Func
				}
			}
			return
		}
		an.declare(s, name, bFunc, d.Func.Name.Start)
		idx := len(s.funcDecls)
		s.funcDecls = append(s.funcDecls, d.Func)
		if idx == scopeMapMin {
			if an.funcDeclIdx == nil {
				an.funcDeclIdx = map[*scope]map[string]int{}
			}
			m := make(map[string]int, len(s.funcDecls))
			for i, f := range s.funcDecls {
				m[f.Name.Name] = i
			}
			an.funcDeclIdx[s] = m
		} else if an.funcDeclIdx != nil {
			if m := an.funcDeclIdx[s]; m != nil {
				m[name] = idx
			}
		}
		if !an.fs.strict && !d.Func.Async && !d.Func.Generator {
			// Annex B.3.3: also var-declare in function scope if no conflict
			if an.annexBAllowed(name, s) {
				vs := an.varScope()
				if vs.kind == scScript {
					an.fs.addGlobalVar(name)
				} else if vs.kind == scEval && !an.fs.strict {
					if _, ok := an.fs.evalVarSet[name]; !ok {
						td := an.fs.decls()
						if td.evalVarSet == nil {
							td.evalVarSet = map[string]struct{}{}
						}
						td.evalVarSet[name] = struct{}{}
						td.evalAnnexB = append(td.evalAnnexB, name)
					}
				} else if vs.lookup(name) == nil {
					b := an.declare(vs, name, bVar, d.Func.Name.Start)
					// The var binding appears only now, when its block is
					// analyzed: functions analyzed earlier that refer to
					// the name resolved it as a global, so they did not
					// mark it captured, but code generation resolves them
					// to this binding. Keep it in the environment (a
					// register would be read in the wrong frame).
					b.captured, b.earlyRef = true, true // (earlier references are early ones, as re-analysis finds)
				}
				s.annexB = append(s.annexB, d.Func)
			}
		}
	case *syntax.VarDecl:
		if d.Kind == "var" {
			return
		}
		k := bLet
		if d.Kind == "const" {
			k = bConst
		}
		for _, dd := range d.Decls {
			syntax.BoundNames(dd.Target, func(id *syntax.Identifier) {
				b := an.declare(s, id.Name, k, id.Start)
				b.declEnd = int32(dd.End)
			})
		}
	case *syntax.ClassDecl:
		b := an.declare(s, d.Class.Name.Name, bClass, d.Class.Name.Start)
		b.declEnd = int32(d.End)
	case *syntax.LabeledStmt:
		// labelled function declarations in blocks
		if fd, ok := d.Body.(*syntax.FunctionDecl); ok {
			an.hoistBlockStmt(fd, s)
		}
	}
}

// annexBAllowed checks no lexical binding of name exists between the block
// and the var scope (exclusive of the block itself).
func (an *analyzer) annexBAllowed(name string, block *scope) bool {
	for s := block.parent; s != nil; s = s.parent {
		if b := s.lookup(name); b != nil {
			if b.isLexical() || b.kind == bFunc && s.kind != scFunction && s.kind != scScript && s.kind != scEval ||
				b.kind == bCatch && s.catchPat {
				// an enclosing block's own function counts as lexical,
				// and so does a destructured catch parameter (B.3.4
				// only exempts a simple one)
				return false
			}
			if s.kind == scFunction {
				// B.3.3.1: not when F is a parameter name
				return b.kind != bParam
			}
		}
		if s.kind == scFunction || s.kind == scScript || s.kind == scEval {
			if s.kind == scScript {
				if _, ok := an.fs.globalLexKind[name]; ok {
					return false
				}
			}
			return true
		}
	}
	return true
}

// ---- resolution ----

// resolveIn finds name starting at scope s.
func resolveIn(s *scope, name string) resolution {
	var r resolution
	startFs := s.fs
	for ; s != nil; s = s.parent {
		if s.kind == scWith {
			r.dynamic = true
			return r
		}
		if b := s.lookup(name); b != nil {
			r.b = b
			r.crossFn = b.scope.fs != startFs
			return r
		}
		// implicit `arguments` of non-arrow functions
		if s.kind == scFunction && name == "arguments" && !s.fs.arrow && !s.fs.fieldInit && !s.fs.isModule {
			fs := s.fs
			if fs.argsB == nil {
				fs.argsB = &binding{name: "arguments", kind: bArguments, scope: s}
				s.add(fs.argsB)
			}
			r.b = fs.argsB
			r.crossFn = fs != startFs
			return r
		}
		if s.evalTarget || s.kind == scEval {
			// a sloppy direct eval may introduce this name dynamically
			r.dynamic = true
			return r
		}
	}
	r.global = true
	return r
}

func (an *analyzer) ref(name string, pos int) resolution {
	r := resolveIn(an.scope, name)
	if r.b != nil {
		// (written only when they change: lazy compilation re-analyzes
		// functions inside retained scopes, which must stay unchanged)
		if (r.crossFn || r.b.scope.dynamic) && !r.b.captured {
			r.b.captured = true
		}
		if pos >= 0 && pos < int(r.b.declEnd) && !r.b.earlyRef {
			r.b.earlyRef = true
		}
		if r.crossFn && pos >= 0 && !an.a.lazyOff() {
			for fs := an.fs; fs != nil && fs != r.b.scope.fs && !fs.frozen; fs = fs.parent {
				if fs.addFree(name, pos) {
					if an.a.freeLeft--; an.a.lazyOff() {
						an.a.dropFree()
						break
					}
				}
			}
		}
	}
	return r
}

// markDynamic marks s and all ancestors as needing runtime name lookup.
func markDynamic(s *scope) {
	for ; s != nil && !s.dynamic; s = s.parent {
		s.dynamic = true
	}
}

// thisProvider returns the nearest non-arrow function scope.
func (an *analyzer) thisProvider() *funcScope {
	fs := an.fs
	for fs != nil && fs.arrow {
		fs = fs.parent
	}
	return fs
}

func (an *analyzer) useThis() {
	p := an.thisProvider()
	if p == nil {
		return
	}
	an.markOut(p, outThis)
	if p != an.fs || p.derived || p.hasEval {
		if p.thisB == nil {
			p.thisB = &binding{name: "this", kind: bThis, scope: p.top}
			p.top.order = append(p.top.order, p.thisB)
		}
		if p != an.fs && !p.thisB.captured {
			p.thisB.captured = true
		}
	}
	if !p.usesThis {
		p.usesThis = true
	}
}

func (an *analyzer) useNewTarget() {
	p := an.thisProvider()
	if p == nil || p == an.fs {
		return
	}
	an.markOut(p, outNewTarget)
	if p.ntB == nil {
		p.ntB = &binding{name: "new.target", kind: bNewTarget, scope: p.top}
		p.top.order = append(p.top.order, p.ntB)
	}
	if !p.ntB.captured {
		p.ntB.captured = true
	}
}

// ---- walking ----

func (an *analyzer) stmts(list []syntax.Stmt) {
	for _, s := range list {
		an.stmt(s)
	}
}

// maxAnalyzeDepth bounds the analyzer's recursion. The parser bounds the
// nesting of the source, but it builds operator, member and call chains
// (a+a+a..., a.x.x.x..., f()()()...) in a loop, so the tree can be millions
// of nodes deep on its left spine; walking that recursively overflows the Go
// stack, which is fatal. The compiler refuses such trees (maxCompileDepth);
// the analyzer runs first and must refuse them too. The limit is looser
// than the compiler's so that nothing the compiler accepts is rejected here.
const maxAnalyzeDepth = 4 * maxCompileDepth

func (an *analyzer) enter() {
	an.a.src.Poll()
	an.depth++
	if an.depth > maxAnalyzeDepth {
		an.errorf(0, "code too deeply nested")
	}
}

// stmt, expr and pattern bound the recursion depth (enter). They restore
// it without a defer: an error unwinds the whole analysis (analyzeProgram,
// analyzeModule and compileLazyFunc recover and drop the analyzer).
func (an *analyzer) stmt(st syntax.Stmt) {
	an.enter()
	an.stmt1(st)
	an.depth--
}

func (an *analyzer) stmt1(st syntax.Stmt) {
	switch s := st.(type) {
	case *syntax.VarDecl:
		if s.Kind == "var" {
			forOf := an.forOfHead
			an.forOfHead = false
			for _, d := range s.Decls {
				syntax.BoundNames(d.Target, func(id *syntax.Identifier) { an.checkVarConflict(id, forOf) })
			}
		}
		for _, d := range s.Decls {
			if s.Kind != "var" {
				an.inDecl = true
				an.pattern(d.Target)
				an.inDecl = false
			} else {
				an.pattern(d.Target)
			}
			if d.Init != nil {
				an.expr(d.Init)
			}
		}
	case *syntax.FunctionDecl:
		an.function(s.Func)
	case *syntax.ClassDecl:
		an.class(s.Class)
	case *syntax.ExprStmt:
		an.expr(s.X)
	case *syntax.ExportDefaultExpr:
		an.expr(s.X)
	case *syntax.BlockStmt:
		bs := an.pushScope(scBlock, s)
		an.hoistBlock(s.Body, bs)
		an.stmts(s.Body)
		an.popScope()
	case *syntax.EmptyStmt, *syntax.DebuggerStmt:
	case *syntax.IfStmt:
		for {
			an.expr(s.Test)
			an.stmt(s.Then)
			next, ok := s.Else.(*syntax.IfStmt)
			if !ok {
				break
			}
			an.a.src.Poll()
			s = next
		}
		if s.Else != nil {
			an.stmt(s.Else)
		}
	case *syntax.ForStmt:
		ls := an.pushScope(scBlock, s)
		if vd, ok := s.Init.(*syntax.VarDecl); ok && vd.Kind != "var" {
			an.hoistBlockStmt(vd, ls)
		}
		if s.Init != nil {
			switch x := s.Init.(type) {
			case *syntax.VarDecl:
				an.stmt(x)
			case syntax.Expr:
				an.expr(x)
			}
		}
		if s.Test != nil {
			an.expr(s.Test)
		}
		if s.Update != nil {
			an.expr(s.Update)
		}
		an.stmt(s.Body)
		an.popScope()
	case *syntax.ForInStmt:
		an.forInOf(s, s.Left, s.Right, s.Body)
	case *syntax.ForOfStmt:
		an.forInOf(s, s.Left, s.Right, s.Body)
	case *syntax.WhileStmt:
		an.expr(s.Test)
		an.stmt(s.Body)
	case *syntax.DoWhileStmt:
		an.stmt(s.Body)
		an.expr(s.Test)
	case *syntax.ReturnStmt:
		if s.X != nil {
			an.expr(s.X)
		}
	case *syntax.BreakStmt, *syntax.ContinueStmt:
	case *syntax.ThrowStmt:
		an.expr(s.X)
	case *syntax.TryStmt:
		an.stmt(s.Block)
		if s.Handler != nil {
			cs := an.pushScope(scCatch, s)
			if _, simple := s.Param.(*syntax.Identifier); s.Param != nil && !simple {
				cs.catchPat = true
			}
			if s.Param != nil {
				syntax.BoundNames(s.Param, func(id *syntax.Identifier) {
					an.declare(cs, id.Name, bCatch, id.Start)
				})
				an.pattern(s.Param)
			}
			an.stmt(s.Handler)
			an.popScope()
		}
		if s.Finalizer != nil {
			an.stmt(s.Finalizer)
		}
	case *syntax.SwitchStmt:
		an.expr(s.Disc)
		ss := an.pushScope(scSwitch, s)
		for _, c := range s.Cases {
			an.hoistBlock(c.Body, ss)
		}
		for _, b := range ss.order {
			b.needsTDZ = true
		}
		for _, c := range s.Cases {
			if c.Test != nil {
				an.expr(c.Test)
			}
			an.stmts(c.Body)
		}
		an.popScope()
	case *syntax.LabeledStmt:
		an.stmt(s.Body)
	case *syntax.WithStmt:
		an.expr(s.Object)
		markDynamic(an.scope)
		an.markDynamicOut()
		an.pushScope(scWith, s)
		an.stmt(s.Body)
		an.popScope()
	default:
		panic("analyzer: unknown statement")
	}
}

func (an *analyzer) forInOf(node syntax.Node, left syntax.Node, right syntax.Expr, body syntax.Stmt) {
	ls := an.pushScope(scBlock, node)
	if vd, ok := left.(*syntax.VarDecl); ok && vd.Kind != "var" {
		for _, d := range vd.Decls {
			syntax.BoundNames(d.Target, func(id *syntax.Identifier) {
				k := bLet
				if vd.Kind == "const" {
					k = bConst
				}
				b := an.declare(ls, id.Name, k, id.Start)
				// uses in the head's expression (which precedes the
				// binding's initialization) need a TDZ check
				b.declEnd = int32(max(d.End, body.Pos()))
			})
		}
	}
	// TDZ scope for right-hand side: names are in TDZ
	an.expr(right)
	switch l := left.(type) {
	case *syntax.VarDecl:
		_, an.forOfHead = node.(*syntax.ForOfStmt)
		an.stmt(l)
		an.forOfHead = false
	case syntax.Pattern:
		an.pattern(l)
	}
	an.stmt(body)
	an.popScope()
}

func (an *analyzer) pattern(p syntax.Pattern) {
	an.enter()
	an.pattern1(p)
	an.depth--
}

func (an *analyzer) pattern1(p syntax.Pattern) {
	switch x := p.(type) {
	case *syntax.Identifier:
		if an.inDecl {
			an.ref(x.Name, -1) // the declaration itself
		} else {
			an.ref(x.Name, x.Start)
		}
	case *syntax.MemberExpr:
		an.expr(x)
	case *syntax.SuperMember:
		an.expr(x)
	case *syntax.AssignPattern:
		an.pattern(x.Target)
		an.expr(x.Default)
	case *syntax.ArrayPattern:
		for _, e := range x.Elems {
			if e != nil {
				an.pattern(e)
			}
		}
		if x.Rest != nil {
			an.pattern(x.Rest)
		}
	case *syntax.ObjectPattern:
		for _, pr := range x.Props {
			if pr.Computed {
				an.expr(pr.Key)
			}
			an.pattern(pr.Value)
		}
		if x.Rest != nil {
			an.pattern(x.Rest)
		}
	}
}

func (an *analyzer) exprs(list []syntax.Expr) {
	for _, e := range list {
		if e != nil {
			an.expr(e)
		}
	}
}

func (an *analyzer) expr(e syntax.Expr) {
	switch x := e.(type) {
	case *syntax.Identifier:
		if !an.inDecl {
			an.ref(x.Name, x.Start)
			return
		}
	case *syntax.NumberLiteral, *syntax.StringLiteral, *syntax.BooleanLiteral, *syntax.NullLiteral:
		return
	}
	inDecl := an.inDecl
	// default values and computed keys inside a binding pattern
	an.inDecl = false
	an.enter()
	an.expr1(e)
	an.depth--
	if inDecl {
		an.inDecl = true
	}
}

func (an *analyzer) expr1(e syntax.Expr) {
	switch x := e.(type) {
	case nil:
	case *syntax.Identifier:
		an.ref(x.Name, x.Start)
	case *syntax.RegExpLiteral:
		// validated here, not when code is generated: a regular
		// expression literal's errors are early errors, and nested
		// functions are compiled lazily
		re := an.compileRegExp(x)
		if an.a.regexps == nil {
			an.a.regexps = map[*syntax.RegExpLiteral]any{}
		}
		an.a.regexps[x] = re
	case *syntax.NumberLiteral, *syntax.StringLiteral, *syntax.BigIntLiteral, *syntax.BooleanLiteral,
		*syntax.NullLiteral:
	case *syntax.PrivateName:
	case *syntax.TemplateLiteral:
		an.exprs(x.Exprs)
	case *syntax.TaggedTemplate:
		an.expr(x.Tag)
		an.exprs(x.Quasi.Exprs)
	case *syntax.ArrayLiteral:
		an.exprs(x.Elems)
	case *syntax.ObjectLiteral:
		for _, p := range x.Props {
			if p.Computed {
				an.expr(p.Key)
			}
			if p.Value != nil {
				an.expr(p.Value)
			}
		}
	case *syntax.FunctionExpr:
		an.function(x.Func)
	case *syntax.ArrowFunction:
		an.function(x.Func)
	case *syntax.ClassExpr:
		an.class(x.Class)
	case *syntax.ThisExpr:
		an.useThis()
	case *syntax.SuperMember:
		an.useThis()
		an.useSuper()
		if x.Computed {
			an.expr(x.Property)
		}
	case *syntax.SuperCall:
		an.useThis()
		an.useNewTarget()
		an.exprs(x.Args)
	case *syntax.NewTarget:
		an.useNewTarget()
	case *syntax.ImportCall:
		an.expr(x.X)
		if x.Options != nil {
			an.expr(x.Options)
		}
	case *syntax.ImportMeta:
	case *syntax.UnaryExpr:
		an.expr(x.X)
	case *syntax.UpdateExpr:
		an.expr(x.X)
	case *syntax.BinaryExpr, *syntax.LogicalExpr:
		// left spines of operator chains are walked in a loop
		var rs []syntax.Expr
		for {
			if b, ok := e.(*syntax.BinaryExpr); ok {
				rs = append(rs, b.R)
				e = b.L
			} else if l, ok := e.(*syntax.LogicalExpr); ok {
				rs = append(rs, l.R)
				e = l.L
			} else {
				break
			}
		}
		an.expr(e)
		for i := len(rs) - 1; i >= 0; i-- {
			if i&0x3ff == 0 {
				an.a.src.Poll()
			}
			an.expr(rs[i])
		}
	case *syntax.PrivateInExpr:
		an.expr(x.Right)
	case *syntax.AssignExpr:
		an.pattern(x.Target)
		an.expr(x.Value)
	case *syntax.CondExpr:
		an.expr(x.Test)
		an.expr(x.Then)
		an.expr(x.Else)
	case *syntax.CallExpr:
		if id, ok := x.Callee.(*syntax.Identifier); ok && id.Name == "eval" && !x.Optional {
			// direct eval: everything visible must be addressable by name
			an.fs.hasEval = true
			markDynamic(an.scope)
			an.markDynamicOut()
			if vs := an.varScope(); vs != nil && !an.fs.strict {
				vs.evalTarget = true
			}
			an.useThis()
			p := an.thisProvider()
			an.markOut(p, outEvalProvider)
			an.evalProvider(p)
		}
		an.markIIFE(x.Callee)
		an.expr(x.Callee)
		an.exprs(x.Args)
	case *syntax.NewExpr:
		an.expr(x.Callee)
		an.exprs(x.Args)
	case *syntax.MemberExpr:
		an.expr(x.Object)
		if x.Computed {
			if name, span, ok := staticMemberKey(x.Property); ok {
				// o["k"] and o[`k`] are o.k: every compile path (get,
				// call, assignment, delete) then uses the named
				// instruction and its inline cache (obfuscated code
				// writes all its property accesses this way)
				x.Property = &syntax.Identifier{Span: span, Name: name}
				x.Computed = false
			} else {
				an.expr(x.Property)
			}
		}
	case *syntax.OptionalChain:
		an.expr(x.X)
	case *syntax.SequenceExpr:
		an.exprs(x.List)
	case *syntax.SpreadElement:
		an.expr(x.X)
	case *syntax.YieldExpr:
		an.expr(x.X)
	case *syntax.AwaitExpr:
		an.expr(x.X)
	case *syntax.ParenExpr:
		an.expr(x.X)
	case *syntax.ObjectPattern, *syntax.ArrayPattern, *syntax.AssignPattern:
		an.pattern(x.(syntax.Pattern))
	default:
		panic("analyzer: unknown expression")
	}
}

// evalProvider materializes `arguments` and `new.target` of the function
// that provides `this` to a direct eval (for the eval code).
func (an *analyzer) evalProvider(p *funcScope) {
	if p != nil && !p.isScript && !p.arrow && !p.isEval {
		// arguments and new.target must be materialized for eval code
		resolveIn(p.top, "arguments")
		if p.argsB != nil && !p.argsB.captured {
			p.argsB.captured = true
		}
		if p.ntB == nil {
			p.ntB = &binding{name: "new.target", kind: bNewTarget, scope: p.top}
			p.top.order = append(p.top.order, p.ntB)
		}
		if !p.ntB.captured {
			p.ntB.captured = true
		}
	}
}

// function analyzes a nested function.
func (an *analyzer) function(f *syntax.Function) {
	if f.Skip != nil {
		an.skippedFunction(f)
		return
	}
	saveScope, saveFs := an.scope, an.fs
	fs := newFuncScope(funcScope{node: f, parent: an.fs, strict: f.Strict, arrow: f.Kind == syntax.FuncArrow})
	fs.iife = f == an.iife
	if an.fs != nil && !an.fs.frozen {
		an.fs.children = append(an.fs.children, fs)
	}
	fs.derived = f.Kind == syntax.FuncDerivedConstructor
	fs.classCtor = f.Kind == syntax.FuncClassConstructor || fs.derived
	fs.fieldInit = f.Kind == syntax.FuncClassFieldInit || f.Kind == syntax.FuncStaticBlock
	an.a.funcs[f] = fs
	an.fs = fs
	top := an.pushScope(scFunction, f)
	fs.top = top
	if f == an.moduleFunc && f != nil {
		fs.isModule = true
		an.declareModuleBindings(top, f)
	}
	if fs.derived {
		fs.thisB = &binding{name: "this", kind: bThis, scope: top}
		top.order = append(top.order, fs.thisB)
	}
	// parameters
	for i, p := range f.Params {
		syntax.BoundNames(p, func(id *syntax.Identifier) {
			b := an.declare(top, id.Name, bParam, id.Start)
			b.paramIdx = int32(i)
			b.kind = bParam
			if _, simple := p.(*syntax.Identifier); !simple {
				b.paramIdx = -1
			}
		})
	}
	if f.Rest != nil {
		syntax.BoundNames(f.Rest, func(id *syntax.Identifier) {
			b := an.declare(top, id.Name, bParam, id.Start)
			b.paramIdx = -1
		})
	}
	an.hoistDeclarations(f.Body, top, true)
	// callee binding for named function expressions
	if f.IsExpr && f.Name != nil && f.Kind == syntax.FuncNormal {
		if top.lookup(f.Name.Name) == nil {
			fs.calleeB = an.declare(top, f.Name.Name, bCallee, f.Name.Start)
		}
	}
	// default parameter expressions and patterns
	for _, p := range f.Params {
		an.pattern(p)
	}
	if f.Rest != nil {
		an.pattern(f.Rest)
	}
	if f.ExprBody != nil {
		an.expr(f.ExprBody)
	} else {
		an.stmts(f.Body)
	}
	if fs.isModule {
		an.finishModule(top)
	}
	if fs.argsB != nil && !fs.strict && f.SimpleParams && !fs.arrow {
		// mapped arguments object: parameters live in the environment
		for _, p := range f.Params {
			if id, ok := p.(*syntax.Identifier); ok {
				if b := top.lookup(id.Name); b != nil && b.kind == bParam {
					b.captured = true
				}
			}
		}
		fs.mappedArgs = true
	}
	an.popScope()
	an.scope, an.fs = saveScope, saveFs
}

// class analyzes a class definition. Field initializers and static blocks are
// wrapped into synthetic functions.
func (an *analyzer) class(c *syntax.Class) {
	ci := &classInfo{fieldKeys: map[*syntax.ClassMember]*binding{}, privMethods: map[*syntax.ClassMember]*binding{}, privNames: map[string]*binding{}}
	an.a.classes[c] = ci
	cs := an.pushScope(scClass, c)
	ci.scope = cs
	if c.Name != nil {
		b := an.declare(cs, c.Name.Name, bClassInner, c.Name.Start)
		b.declEnd = int32(c.End)
		b.needsTDZ = true
	}
	// private names
	for _, m := range c.Members {
		if pn, ok := m.Key.(*syntax.PrivateName); ok {
			if _, ok := ci.privNames[pn.Name]; !ok {
				b := an.declare(cs, "#"+pn.Name, bPrivate, pn.Start)
				b.captured = true
				ci.privNames[pn.Name] = b
			}
			if m.Kind != syntax.MemberField {
				b := an.declare(cs, "%pm"+itoa(len(ci.privMethods))+"#"+pn.Name, bHidden, pn.Start)
				b.captured = true
				ci.privMethods[m] = b
			}
		}
		if m.Kind == syntax.MemberField && m.Computed {
			b := an.declare(cs, "%fk"+itoa(len(ci.fieldKeys)), bHidden, m.Start)
			b.captured = true
			ci.fieldKeys[m] = b
		}
	}
	if c.Super != nil {
		an.expr(c.Super)
	}
	// synthesize field initializer functions
	var inst, stat []*syntax.ClassMember
	hasInstPriv, hasStatPriv := false, false
	for _, m := range c.Members {
		if m.Computed {
			an.expr(m.Key)
		}
		switch m.Kind {
		case syntax.MemberField:
			if m.Static {
				stat = append(stat, m)
			} else {
				inst = append(inst, m)
			}
		case syntax.MemberStaticBlock:
			stat = append(stat, m)
		default:
			if _, ok := m.Key.(*syntax.PrivateName); ok {
				if m.Static {
					hasStatPriv = true
				} else {
					hasInstPriv = true
				}
			}
		}
	}
	if len(inst) > 0 || hasInstPriv {
		ci.fieldInit = &syntax.Function{Kind: syntax.FuncClassFieldInit, Strict: true, SimpleParams: true, Source: c.Source, Class: c, Span: c.Span}
		an.fieldFunction(ci.fieldInit, inst)
	}
	if len(stat) > 0 || hasStatPriv {
		ci.staticInit = &syntax.Function{Kind: syntax.FuncClassFieldInit, Strict: true, SimpleParams: true, Source: c.Source, Class: c, Span: c.Span}
		an.fieldFunction(ci.staticInit, stat)
	}
	// methods and constructor
	for _, m := range c.Members {
		if m.Kind != syntax.MemberField && m.Kind != syntax.MemberStaticBlock && m.Func != nil {
			an.function(m.Func)
		}
	}
	if c.Ctor != nil {
		an.function(c.Ctor)
	}
	an.popScope()
}

// fieldFunction analyzes field initializers as the body of a synthetic method.
func (an *analyzer) fieldFunction(f *syntax.Function, members []*syntax.ClassMember) {
	saveScope, saveFs := an.scope, an.fs
	fs := newFuncScope(funcScope{node: f, parent: an.fs, strict: true, fieldInit: true})
	if an.fs != nil && !an.fs.frozen {
		an.fs.children = append(an.fs.children, fs)
	}
	an.a.funcs[f] = fs
	an.fs = fs
	top := an.pushScope(scFunction, f)
	fs.top = top
	for _, m := range members {
		if m.Kind == syntax.MemberStaticBlock {
			// static block: its own function
			an.function(m.Func)
			continue
		}
		if m.Init != nil {
			an.expr(m.Init)
		}
	}
	an.popScope()
	an.scope, an.fs = saveScope, saveFs
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	n := len(b)
	for i > 0 {
		n--
		b[n] = byte('0' + i%10)
		i /= 10
	}
	return string(b[n:])
}

// ---- modules ----

// analyzeModule analyzes module code: the body is treated as the body of
// a synthetic strict (possibly async) function whose top-level bindings all
// live in the module environment.
func analyzeModule(prog *syntax.Program, f *syntax.Function) (a *analysis, err error) {
	a = newAnalysis(prog.Source)
	a.strict = true
	an := &analyzer{a: a, moduleFunc: f, moduleInfo: prog.Module}
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(*syntax.Error); ok {
				err = e
				return
			}
			panic(r)
		}
	}()
	// an outer script scope provides global name resolution
	fs := newFuncScope(funcScope{isScript: true, strict: true})
	an.fs = fs
	top := an.pushScope(scScript, prog)
	fs.top = top
	an.function(f)
	an.popScope()
	return a, nil
}

func (an *analyzer) declareModuleBindings(top *scope, f *syntax.Function) {
	for i, ie := range an.moduleInfo.Imports {
		b := an.declare(top, ie.LocalName, bImport, ie.Pos)
		b.paramIdx = int32(i)
	}
	for _, st := range f.Body {
		if ed, ok := st.(*syntax.ExportDefaultExpr); ok {
			an.declare(top, syntax.DefaultBinding, bConst, ed.Start)
		}
	}
}

func (an *analyzer) finishModule(top *scope) {
	for _, e := range an.moduleInfo.LocalExports {
		if top.lookup(e.LocalName) == nil {
			an.errorf(e.Pos, "Export '"+e.LocalName+"' is not defined in module")
		}
	}
	for _, b := range top.order {
		if b.kind != bImport {
			b.captured = true
		}
	}
}

// compileRegExp compiles (and so validates) a regular expression literal.
func (an *analyzer) compileRegExp(x *syntax.RegExpLiteral) any {
	fl, err := regexp.ParseFlags(x.Flags)
	if err != nil {
		an.errorf(x.Start, "Invalid regular expression flags")
	}
	re, err := regexp.Compile(newFlatString(x.Pattern).units(), fl)
	if err != nil {
		if len(x.Pattern) > regexp.MaxPatternLength {
			an.errorf(x.Start, "Invalid regular expression: "+err.Error())
		}
		an.errorf(x.Start, "Invalid regular expression: /"+x.Pattern+"/: "+err.Error())
	}
	return re
}

// staticMemberKey returns the property name of a computed member key that
// is a string literal or a template literal without substitutions, unless
// it is an array index (those keep the element access path).
func staticMemberKey(e syntax.Expr) (string, syntax.Span, bool) {
	var s string
	var span syntax.Span
	switch k := e.(type) {
	case *syntax.StringLiteral:
		s, span = k.Value, k.Span
	case *syntax.TemplateLiteral:
		if len(k.Exprs) != 0 || len(k.Quasis) != 1 || !k.Quasis[0].CookedValid {
			return "", span, false
		}
		s, span = k.Quasis[0].Cooked, k.Span
	default:
		return "", span, false
	}
	if _, isIdx := arrayIndex(s); isIdx {
		return "", span, false
	}
	return s, span, true
}
