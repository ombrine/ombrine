package js

import (
	"fmt"
	"hash/fnv"
	"math/big"
	"slices"
	"sync"
	"sync/atomic"

	"browser/js/syntax"
)

// Lazy compilation (as in V8 and SpiderMonkey).
//
// A script is parsed and analyzed whole, so every early error is reported
// when it is loaded and the analysis knows which outer bindings inner
// functions capture. Code generation, which is about half of the load
// cost of a large bundle, is deferred for nested functions: compileFunction
// emits a stub FuncCode carrying the function's static shape (name,
// length, kind: what closure creation needs) and a lazyFunc. The first
// call (setupFrame) re-parses the function's text from the retained
// source, analyzes it inside the retained scope chain of its enclosing
// code (scope objects whose bindings already have their final locations)
// and compiles it into the stub in place.
//
// The retained scopes are pruned of syntax tree references after each
// compilation (pruneLazy), so the tree of a script is garbage once it
// has been compiled. Re-analysis never changes the retained scopes: the
// first analysis saw the same references (lazyVerify checks this, and
// that the lazily generated code is identical to eager code).

// lazyFunc is what a stub keeps to compile its function later.
type lazyFunc struct {
	spec    syntax.LazySpec
	outer   *scope     // scope enclosing the function
	outerFs *funcScope // enclosing function
	// skip: the nested functions that will be stubs again, with what the
	// analysis of this function needs to know about them; the re-parse
	// skips their text, so a function is parsed again only once.
	skip map[int]*syntax.SkipFunc
	ref  *FuncCode // lazyVerify: the eagerly compiled code
	// shared: the stub belongs to code that several runtimes run clones
	// of (code in the code cache, or a PrecompiledScript): the lazyFunc,
	// and the retained scopes it points to, are shared by every clone.
	// The first runtime that compiles the function publishes a pristine
	// copy of the result in compiled; the others clone it instead of
	// compiling again (like V8, whose code cache holds the functions
	// compiled while the script ran).
	shared   atomic.Pointer[lazyShare]
	compiled atomic.Pointer[FuncCode]
}

// lazyShare is what the shared stubs of one compilation (one script and
// the functions compiled lazily from it) have in common.
type lazyShare struct {
	// mu serializes the lazy compilations of the shared stubs: they
	// analyze functions inside the retained scopes, which every clone
	// shares. (Re-analysis is meant to leave them unchanged, but the
	// analyzer still writes bindings it finds unmarked, and some cases,
	// e.g. Annex B block functions referenced before their block, do
	// find them unmarked: unsynchronized, two runtimes would race.)
	mu sync.Mutex
	// entry is the code cache entry of the script (nil for a
	// PrecompiledScript outside the cache): the functions published in
	// compiled are charged to it.
	entry *ccEntry
}

// markShared flags the lazy stubs of code (and of its compiled nested
// functions) as shared by clones of code.
func markShared(code *FuncCode, sh *lazyShare) {
	if code.lazy != nil {
		code.lazy.shared.Store(sh)
	}
	for _, c := range code.funcs {
		markShared(c, sh)
	}
}

// skipData summarizes the effects of a nested function's code on the
// analysis of its enclosing functions: the references it makes to their
// bindings and its uses of the enclosing `this` (arrows), new.target,
// super and direct eval. skippedFunction replays them.
type skipData struct {
	sf       syntax.SkipFunc
	strict   bool
	free     []freeRef
	out      outEffects
	frontier map[int]*syntax.SkipFunc // its own nested functions
}

type freeRef struct {
	name string
	pos  int // first reference
}

type outEffects uint8

const (
	outThis         outEffects = 1 << iota // uses `this` of an enclosing function (arrows)
	outNewTarget                           // ... new.target
	outSuper                               // ... super
	outDynamic                             // contains a direct eval or a with statement (at any depth)
	outEvalProvider                        // ... whose `this` comes from an enclosing function
)

// addFree records a reference to name, bound in an enclosing function. It
// reports whether that added an entry (a name not referenced before).
func (fs *funcScope) addFree(name string, pos int) bool {
	if fs.freeIdx != nil {
		if i, ok := fs.freeIdx[name]; ok {
			fs.free[i].pos = min(fs.free[i].pos, pos)
			return false
		}
	} else {
		for i := range fs.free {
			if fs.free[i].name == name {
				fs.free[i].pos = min(fs.free[i].pos, pos)
				return false
			}
		}
		if len(fs.free) >= 8 {
			fs.freeIdx = make(map[string]int, 16)
			for i, r := range fs.free {
				fs.freeIdx[r.name] = i
			}
		}
	}
	if fs.freeIdx != nil {
		fs.freeIdx[name] = len(fs.free)
	}
	fs.free = append(fs.free, freeRef{name, pos})
	return true
}

// markDynamicOut records that the current function (and so all that
// enclose it) contains code that made every enclosing scope dynamic.
func (an *analyzer) markDynamicOut() {
	for fs := an.fs; fs != nil && fs.out&outDynamic == 0 && !fs.frozen; fs = fs.parent {
		fs.out |= outDynamic
	}
}

// markOut records an effect on the functions between the current one and
// p (exclusive).
func (an *analyzer) markOut(p *funcScope, e outEffects) {
	for fs := an.fs; fs != nil && fs != p && !fs.frozen; fs = fs.parent {
		if fs.out&e == 0 {
			fs.out |= e
		}
	}
}

func (an *analyzer) useSuper() {
	p := an.thisProvider()
	if p == nil {
		return
	}
	an.markOut(p, outSuper)
	if !p.usesSuper {
		p.usesSuper = true
	}
}

// markIIFE records a function expression called where it is defined
// ((function(){...})(), !function(){}(), (function(){}).call(x)), which is
// compiled eagerly, as V8 does.
func (an *analyzer) markIIFE(callee syntax.Expr) {
	for {
		switch x := callee.(type) {
		case *syntax.ParenExpr:
			callee = x.X
			continue
		case *syntax.MemberExpr:
			if id, ok := x.Property.(*syntax.Identifier); ok && !x.Computed && (id.Name == "call" || id.Name == "apply") {
				callee = x.Object
				continue
			}
		case *syntax.FunctionExpr:
			an.iife = x.Func
		case *syntax.ArrowFunction:
			an.iife = x.Func
		}
		return
	}
}

// skippedFunction analyzes a function whose text a re-parse skipped: it
// replays the function's recorded effects on the enclosing scopes.
func (an *analyzer) skippedFunction(f *syntax.Function) {
	sd, _ := f.Skip.Data.(*skipData)
	if sd == nil {
		an.errorf(f.Start, "internal error: skipped function without summary")
	}
	saveScope, saveFs := an.scope, an.fs
	fs := &funcScope{node: f, parent: an.fs, strict: sd.strict, arrow: f.Kind == syntax.FuncArrow, skip: sd}
	an.a.funcs[f] = fs
	if an.fs != nil && !an.fs.frozen {
		an.fs.children = append(an.fs.children, fs)
	}
	an.fs = fs
	fs.top = an.pushScope(scFunction, nil)
	for _, r := range sd.free {
		an.ref(r.name, r.pos)
	}
	if sd.out&outThis != 0 {
		an.useThis()
	}
	if sd.out&outNewTarget != 0 {
		an.useNewTarget()
	}
	if sd.out&outSuper != 0 {
		an.useSuper()
	}
	if sd.out&outDynamic != 0 {
		markDynamic(an.scope)
		an.markDynamicOut()
	}
	if sd.out&outEvalProvider != 0 {
		an.useThis()
		p := an.thisProvider()
		an.markOut(p, outEvalProvider)
		an.evalProvider(p)
	}
	an.popScope()
	an.scope, an.fs = saveScope, saveFs
}

var (
	// lazyEnabled turns lazy compilation on (tests switch it off to
	// compare).
	lazyEnabled = true
	// lazyVerify (tests) compiles every lazy function eagerly too and
	// checks that the lazily compiled code is the same, and that the
	// re-analysis left the enclosing scopes unchanged.
	lazyVerify = false
)

// lazyMinSize: functions shorter than this (source bytes) are compiled
// eagerly; their code is small and a stub would save little.
const lazyMinSize = 24

func (c *compiler) lazyOK(f *syntax.Function, fs *funcScope) bool {
	if f.Skip != nil {
		return true // no body to compile
	}
	return !c.noLazy && c.lazyCandidate(fs)
}

// lazyCandidate reports whether fs's function is compiled lazily (when
// lazy compilation is not switched off for the compiler).
func (c *compiler) lazyCandidate(fs *funcScope) bool {
	f := fs.node
	if !lazyEnabled || f == nil || c.an.lazyOff() || fs.iife || fs.isModule || fs.fieldInit || f.Source != c.an.src || f.End-f.Start < lazyMinSize {
		return false
	}
	switch f.Kind {
	case syntax.FuncNormal, syntax.FuncArrow, syntax.FuncMethod, syntax.FuncGetter, syntax.FuncSetter:
		return fs.top != nil && fs.top.parent != nil
	}
	return false
}

// frontier adds to m the nested functions of fs that will be stubs (and
// whose text a re-parse of fs skips), looking through those that will not.
func (c *compiler) frontier(fs *funcScope, m map[int]*syntax.SkipFunc) map[int]*syntax.SkipFunc {
	for _, ch := range fs.children {
		var sk *syntax.SkipFunc
		if ch.skip != nil {
			sk = &ch.skip.sf
		} else if c.lazyCandidate(ch) {
			f := ch.node
			sd := &skipData{strict: ch.strict, free: ch.free, out: ch.out}
			sd.sf = syntax.SkipFunc{Spec: f.Spec(), NumParams: f.NumParams, NumFormals: len(f.Params), SimpleParams: f.SimpleParams, Data: sd}
			sd.frontier = c.frontier(ch, nil)
			sk = &sd.sf
		}
		if sk == nil {
			m = c.frontier(ch, m)
			continue
		}
		if m == nil {
			m = map[int]*syntax.SkipFunc{}
		}
		m[sk.Spec.Start] = sk
	}
	return m
}

// lazyStub returns the stub of f: static properties only.
func (c *compiler) lazyStub(f *syntax.Function, fs *funcScope, name string) *FuncCode {
	code := &FuncCode{source: c.an.src, unit: c.fc.unit}
	setFuncShape(code, f, fs, name)
	lz := &lazyFunc{outer: fs.top.parent, outerFs: fs.parent}
	if sk := f.Skip; sk != nil {
		lz.spec = sk.Spec
		code.length, code.nparams, code.simpleParams = sk.NumParams, sk.NumFormals, sk.SimpleParams
		lz.skip = fs.skip.frontier
	} else {
		lz.spec = f.Spec()
		lz.skip = c.frontier(fs, nil)
	}
	code.lazy = lz
	c.an.lazy = append(c.an.lazy, code)
	if lazyStats.on {
		lazyStats.stubs++
	}
	if lazyVerify && f.Skip == nil {
		rc := newCompiler(c.an, c, fs)
		rc.noLazy = true
		code.lazy.ref = rc.functionBody(f, fs, name)
	}
	return code
}

// setFuncShape sets the properties of f's code that are known before its
// body is compiled.
func setFuncShape(code *FuncCode, f *syntax.Function, fs *funcScope, name string) {
	code.name = name
	code.strict = fs.strict
	code.isArrow = f.Kind == syntax.FuncArrow
	code.isGen = f.Generator
	code.isAsync = f.Async
	code.kind = f.Kind
	code.srcStart, code.srcEnd = f.Start, f.End
	code.length = f.NumParams
	code.nparams = len(f.Params)
	code.simpleParams = f.SimpleParams
	code.isClassCtor = f.Kind == syntax.FuncClassConstructor || f.Kind == syntax.FuncDerivedConstructor
	code.isDerived = f.Kind == syntax.FuncDerivedConstructor
	switch f.Kind {
	case syntax.FuncMethod, syntax.FuncGetter, syntax.FuncSetter, syntax.FuncClassConstructor,
		syntax.FuncDerivedConstructor, syntax.FuncClassFieldInit, syntax.FuncStaticBlock:
		code.isMethod = true
	}
}

// ensureCompiled compiles a lazy function's body (on its first call).
func (rt *Runtime) ensureCompiled(code *FuncCode) error {
	if code.lazy == nil {
		return nil
	}
	return rt.compileLazy(code)
}

// lazyStats counts lazy compilations (tests and benchmarks; not
// synchronized: only read while one runtime runs).
var lazyStats struct {
	on          bool
	stubs       int
	compiles    int
	bytes       int // source bytes re-parsed
	nestedBytes int // ... of which inside nested functions
}

func (rt *Runtime) compileLazy(code *FuncCode) error {
	lz := code.lazy
	if p := lz.compiled.Load(); p != nil {
		adoptLazy(code, p)
		return nil
	}
	sh := lz.shared.Load()
	if sh != nil {
		sh.mu.Lock()
		defer sh.mu.Unlock()
		if p := lz.compiled.Load(); p != nil {
			// compiled by another runtime while this one waited
			adoptLazy(code, p)
			return nil
		}
	}
	if lazyStats.on {
		lazyStats.compiles++
		lazyStats.bytes += lz.spec.End - lz.spec.Start
	}
	var digest uint64
	if lazyVerify {
		digest = scopeDigest(lz.outer, lz.outerFs)
	}
	endCompile := rt.beginCompile()
	res, err := compileLazyFunc(code.source, lz, code.name, code.unit)
	endCompile()
	if err != nil {
		return rt.syntaxErrorException(err)
	}
	if lazyVerify {
		if d := scopeDigest(lz.outer, lz.outerFs); d != digest {
			panic(fmt.Sprintf("lazy compilation of %q changed its enclosing scopes", code.name))
		}
		if msg := compareCode(res, lz.ref); msg != "" {
			panic(fmt.Sprintf("lazy compilation of %q (%d..%d) differs from eager code: %s", code.name, code.srcStart, code.srcEnd, msg))
		}
		// nested functions skipped by the re-parse are checked against
		// the corresponding eager code
		setLazyRefs(res, lz.ref)
	}
	if sh != nil {
		// modules are not cached, so res.module is nil here
		markShared(res, sh)
		// never run, only cloned (clones get their runtime's source)
		pub := cloneCode(res, nil, nil)
		if lz.compiled.CompareAndSwap(nil, pub) && sh.entry != nil {
			// the published code lives as long as the cache entry
			codeCacheGrow(sh.entry, codeSize(pub, lz.outer))
		}
	}
	res.nameVal, res.srcString, res.module = code.nameVal, code.srcString, code.module
	if res.module != nil {
		for _, c := range res.funcs {
			setModule(c, res.module)
		}
	}
	*code = *res
	return nil
}

// adoptLazy makes the stub code a clone of p, the pristine copy of its
// function that another runtime compiled.
func adoptLazy(code, p *FuncCode) {
	res := cloneCode(p, code.source, code.unit)
	res.nameVal, res.srcString, res.module = code.nameVal, code.srcString, code.module
	*code = *res
}

// compileLazyFunc re-parses, analyzes and compiles a lazy function.
func compileLazyFunc(src *syntax.Source, lz *lazyFunc, name string, unit *codeUnit) (fc *FuncCode, err error) {
	f, err := syntax.ReparseFunction(src, &lz.spec, lz.skip)
	if err != nil {
		return nil, err
	}
	a := newAnalysis(src)
	a.freeLeft = freeBudget(lz.spec.End - lz.spec.Start)
	an := &analyzer{a: a, scope: lz.outer, fs: lz.outerFs}
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(*syntax.Error); ok {
				fc, err = nil, e
				return
			}
			panic(r)
		}
	}()
	an.function(f)
	fs := a.funcs[f]
	c := newCompiler(a, nil, fs)
	c.fc.unit = unit
	fc = c.functionBody(f, fs, name)
	pruneLazy(a)
	return fc, nil
}

// pruneLazy drops the syntax tree references of the scopes that lazy
// stubs keep (everything else of the analysis becomes garbage).
func pruneLazy(a *analysis) {
	for _, code := range a.lazy {
		lz := code.lazy
		for s := lz.outer; s != nil && !s.pruned; s = s.parent {
			s.pruned = true
			s.funcDecls, s.annexB = nil, nil
			if fs := s.fs; fs != nil && fs.top == s {
				fs.frozen = true
				fs.node, fs.class = nil, nil
				fs.children, fs.free, fs.freeIdx, fs.skip = nil, nil, nil, nil
				fs.globalVars, fs.globalFuncs, fs.globalLets, fs.globalConsts, fs.globalClasses = nil, nil, nil, nil, nil
				fs.evalVars, fs.evalFuncs = nil, nil
				fs.globalVarSet, fs.globalLexKind, fs.evalVarSet = nil, nil, nil
			}
		}
	}
	a.lazy = nil
}

// ---- verification (tests) ----

// setLazyRefs gives the stubs nested in code (directly or inside eagerly
// compiled functions) their eager reference from the parallel tree ref.
func setLazyRefs(code, ref *FuncCode) {
	for i, ch := range code.funcs {
		if i >= len(ref.funcs) {
			return
		}
		if ch.lazy != nil {
			if ch.lazy.ref == nil {
				ch.lazy.ref = ref.funcs[i]
			}
		} else {
			setLazyRefs(ch, ref.funcs[i])
		}
	}
}

// scopeDigest hashes what re-analysis could change in a scope chain.
func scopeDigest(s *scope, fs *funcScope) uint64 {
	h := fnv.New64a()
	w := func(vals ...any) { fmt.Fprint(h, vals...) }
	for ; s != nil; s = s.parent {
		w(s.kind, s.dynamic, s.hasEnv, s.evalTarget, len(s.order), len(s.names), ";")
		for _, b := range s.order {
			w(b.name, b.kind, b.captured, b.earlyRef, b.needsTDZ, b.loc, b.index, ",")
		}
	}
	bw := func(b *binding) {
		if b == nil {
			w("-")
			return
		}
		w(b.captured, b.loc, b.index)
	}
	for ; fs != nil; fs = fs.parent {
		w(fs.strict, fs.arrow, fs.hasEval, fs.usesThis, fs.usesArgs, fs.usesSuper, fs.mappedArgs, fs.derived, ";")
		bw(fs.thisB)
		bw(fs.ntB)
		bw(fs.argsB)
		bw(fs.calleeB)
	}
	return h.Sum64()
}

// compareCode reports how a lazily compiled function differs from the
// eager reference ("" if it does not). Nested functions are compared by
// their static shape (they may be stubs on one side).
func compareCode(a, b *FuncCode) string {
	if b == nil {
		return "no reference"
	}
	switch {
	case !slices.Equal(a.code, b.code):
		return fmt.Sprintf("bytecode\n%s\nvs eager\n%s", a.disassemble(), b.disassemble())
	case len(a.consts) != len(b.consts):
		return "constants"
	case !slices.Equal(a.names, b.names):
		return "names"
	case len(a.funcs) != len(b.funcs):
		return "nested functions"
	case len(a.descs) != len(b.descs):
		return "scope descriptors"
	case len(a.templates) != len(b.templates) || len(a.regexps) != len(b.regexps) || len(a.globals) != len(b.globals):
		return "templates/regexps/globals"
	case len(a.switches) != len(b.switches):
		return "switch tables"
	case a.nparams != b.nparams || a.length != b.length || a.nlocals != b.nlocals || a.maxStack != b.maxStack ||
		a.nics != b.nics || a.ngics != b.ngics:
		return fmt.Sprintf("sizes %d/%d/%d/%d/%d/%d vs %d/%d/%d/%d/%d/%d", a.nparams, a.length, a.nlocals, a.maxStack, a.nics, a.ngics,
			b.nparams, b.length, b.nlocals, b.maxStack, b.nics, b.ngics)
	case a.strict != b.strict || a.isArrow != b.isArrow || a.isGen != b.isGen || a.isAsync != b.isAsync || a.isMethod != b.isMethod ||
		a.needsArgs != b.needsArgs || a.simpleParams != b.simpleParams || a.paramsEnd != b.paramsEnd || a.kind != b.kind ||
		a.isClassCtor != b.isClassCtor || a.isDerived != b.isDerived || a.name != b.name:
		return "flags"
	case !slices.Equal(a.paramNames, b.paramNames) || !slices.Equal(a.argMap, b.argMap):
		return "parameters"
	case !slices.Equal(a.lines, b.lines) || !slices.Equal(a.callNames, b.callNames):
		return "positions"
	}
	for i := range a.consts {
		x, y := a.consts[i], b.consts[i]
		if x.kind != y.kind {
			return fmt.Sprintf("constant %d kind", i)
		}
		switch x.kind {
		case KindNumber, KindString:
			if !constEq(x, y) {
				return fmt.Sprintf("constant %d", i)
			}
		case KindBigInt:
			if x.ref.(*big.Int).Cmp(y.ref.(*big.Int)) != 0 {
				return fmt.Sprintf("constant %d", i)
			}
		default:
			if x != y {
				return fmt.Sprintf("constant %d (kind %v)", i, x.kind)
			}
		}
	}
	for i := range a.descs {
		x, y := a.descs[i], b.descs[i]
		if x.size != y.size || x.isFuncScope != y.isFuncScope || !slices.Equal(x.names, y.names) || !slices.Equal(x.tdz, y.tdz) ||
			!slices.Equal(x.consts, y.consts) || !slices.Equal(x.strictC, y.strictC) || !slices.Equal(x.lex, y.lex) {
			return fmt.Sprintf("scope descriptor %d", i)
		}
	}
	for i := range a.regexps {
		if a.regexps[i].pattern != b.regexps[i].pattern || a.regexps[i].flags != b.regexps[i].flags {
			return "regexp"
		}
	}
	for i := range a.funcs {
		x, y := a.funcs[i], b.funcs[i]
		if x.name != y.name || x.srcStart != y.srcStart || x.srcEnd != y.srcEnd || x.kind != y.kind || x.length != y.length ||
			x.nparams != y.nparams || x.strict != y.strict || x.isGen != y.isGen || x.isAsync != y.isAsync || x.isArrow != y.isArrow ||
			x.isMethod != y.isMethod || x.isClassCtor != y.isClassCtor || x.simpleParams != y.simpleParams {
			return fmt.Sprintf("nested function %d (%q)", i, x.name)
		}
	}
	return ""
}

// lazyLinkMode lets whole-browser benchmarks compare with eager
// compilation: go build -ldflags=-X=browser/js.lazyLinkMode=off.
var lazyLinkMode string

func init() {
	if lazyLinkMode == "off" {
		lazyEnabled = false
	}
}

// SetLazyCompilation configures lazy compilation for all runtimes (a
// developer knob for test tools; call it before compiling anything):
// enabled=false compiles every function eagerly; verify=true also
// compiles each lazy function eagerly and panics if the lazily compiled
// code differs (or the re-analysis changed its enclosing scopes).
func SetLazyCompilation(enabled, verify bool) {
	lazyEnabled, lazyVerify = enabled, verify
}
