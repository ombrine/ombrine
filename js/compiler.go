package js

import (
	"math"

	"browser/js/syntax"
)

// maxCompileDepth bounds compiler recursion (the parser already bounds
// nesting, but synthesized structures add a few levels).
const maxCompileDepth = 1200

type label struct {
	pos   int
	refs  []int
	sp    int
	spSet bool
}

type ctlKind uint8

const (
	ctlLoop ctlKind = iota
	ctlSwitch
	ctlLabel
	ctlTry
	ctlFinally
	ctlScope
)

type finJump struct {
	target  *control
	isBreak bool
}

type control struct {
	kind    ctlKind
	parent  *control
	labels  []string
	breakL  *label
	contL   *label
	iterReg int // for-of iterator registers (-1 if none)
	// asyncIter: a for await loop (closing awaits iterator.return())
	asyncIter bool
	// finally
	finL    *label
	kindReg int
	valReg  int
	jumps   []finJump
	hasRet  bool
}

type compiler struct {
	paramTDZ   map[*binding]bool // parameters not yet initialized (while compiling parameter initializers)
	annexBSets map[*scope]map[*syntax.Function]struct{}
	an         *analysis
	parent     *compiler
	fc         *FuncCode
	fs         *funcScope
	scope      *scope
	code       []int32
	sp         int
	maxSp      int
	ctl        *control
	nextReg    int
	maxReg     int
	constIdx   map[any]int // nil until there are many constants (see constant)
	nameIdx    map[PropertyKey]int
	lastPos    int
	complReg   int
	depth      int
	strict     bool
	errs       *syntax.Error
	evalCtx    *evalContext
	classStack []*classCtx
	optEnd     *label
	noLazy     bool // compile nested functions eagerly (lazyVerify references)

	// source text of errors (see callprinter.go): iterNode is the call
	// being compiled as an iterable, patSite the value the next top-level
	// pattern destructures
	iterNode syntax.Expr
	iterKind int
	patSite  patSite
}

type classCtx struct {
	c  *syntax.Class
	ci *classInfo
}

// evalContext carries information about the caller of a direct eval.
type evalContext struct {
	strict bool
	direct bool
	// whether new.target / super are allowed (parser options)
	inFunction    bool
	inMethod      bool
	inDerivedCtor bool
	inFieldInit   bool
	paramNames    []string // direct eval in parameter expressions: the parameter scope's names
	privateNames  map[string]bool
}

func (c *compiler) errorf(pos int, msg string) {
	line, col := c.an.src.Position(pos)
	panic(&syntax.Error{Msg: msg, File: c.an.src.Name, Pos: pos, Line: line, Col: col})
}

func (c *compiler) enter() {
	c.an.src.Poll()
	c.depth++
	if c.depth > maxCompileDepth {
		c.errorf(0, "code too deeply nested")
	}
}

func (c *compiler) leave() { c.depth-- }

// ---- emission ----

func stackEffect(op int32, args []int32) int {
	switch op {
	case opPop, opPutLocal, opPutArg, opPutEnv, opPutEvalAnnexB, opPutLocalChk, opPutEnvChk, opPushWith, opPutGlobal, opPutName,
		opJumpIfFalse, opJumpIfTrue, opThrow, opArrayPush, opArraySpread, opDefineFieldName, opCopyData, opSetProtoLit,
		opGetElem, opDeleteElem, opIn, opPrivateIn, opGetSuper, opGetPrivate, opSetHome, opSetClassFields, opThrowSuperTwice,
		opAdd, opSub, opMul, opDiv, opMod, opExp, opBitAnd, opBitOr, opBitXor, opShl, opSar, opShr,
		opEq, opNe, opSeq, opSne, opLt, opGt, opLe, opGe, opInstanceOf, opReturn, opPutProp, opImportCall, opPutRef,
		opCaseJump:
		return -1
	case opDup, opPick, opUndef, opNull, opTrue, opFalse, opEmpty, opInt, opConst, opGetLocal, opGetLocalChk,
		opGetArg, opGetEnv, opGetEnvChk, opGetGlobal, opGetGlobalTypeof, opGetName, opTypeofName, opDeleteName,
		opNewObject, opNewArray, opRegExp, opTemplateObj, opClosure, opThis, opNewTarget, opCallee, opArguments,
		opRestArgs, opArgc, opGetMethod, opIterStep, opIterCallNext, opDestructStep, opDestructRest, opForInNext,
		opNewPrivateName, opGetImport, opImportMeta, opResolveName, opGetRef, opDeclareEvalFuncB:
		return 1
	case opDup2, opGetNameThis, opGetIterator, opGetAsyncIterator, opGetIteratorV:
		return 2
	case opPutElem, opDefineField, opDefineMethod, opDefPrivate, opReturnDerived, opCallInit, opPutPrivate, opPutSuper:
		return -2
	case opAddPrivMethod:
		return -2
	case opCall, opCallEval:
		return -int(args[0]) - 1
	case opNew, opSuperCall:
		return -int(args[0])
	case opCallSpread:
		return -2
	case opNewSpread:
		return -1
	case opSuperCallSpread:
		return 0
	case opSuperCallFwd:
		return 0
	case opCopyDataExcl:
		return -int(args[0])
	case opArrayLit:
		return 1 - int(args[0])
	case opClass:
		// flags&1: no heritage; pops nothing and pushes ctor, proto.
		// Otherwise it pops the heritage first.
		if args[1]&1 != 0 {
			return 2
		}
		return 1
	case opGetElemMethod, opGetSuperMethod:
		return 0
	case opYield, opYieldRaw, opAwait:
		return 1
	case opResumeGen, opResumeAwait:
		return -1
	case opDelegateCall, opDelegateCheck, opAsyncGenResult:
		return 0
	case opAsyncIterClose, opAsyncIterCloseQuiet:
		return 1
	case opAsyncIterCheck:
		return -1
	case opResumeAwaitQuiet:
		return -2
	}
	return 0
}

func (c *compiler) emit(op int32, args ...int32) int {
	pos := len(c.code)
	c.code = append(c.code, op)
	c.code = append(c.code, args...)
	c.sp += stackEffect(op, args)
	if c.sp > c.maxSp {
		c.maxSp = c.sp
	}
	if c.sp < 0 {
		c.sp = 0
	}
	return pos
}

func (c *compiler) newLabel() *label { return &label{pos: -1} }

func (c *compiler) bind(l *label) {
	l.pos = len(c.code)
	for _, r := range l.refs {
		c.code[r] = int32(l.pos)
	}
	if l.spSet {
		c.sp = l.sp
	}
}

// emitJump emits a jump instruction targeting l. extra operands precede
// the target. spAtTarget is the stack depth at the target.
func (c *compiler) emitJumpOp(op int32, l *label, pre ...int32) {
	args := append(append([]int32{}, pre...), 0)
	pos := c.emit(op, args...)
	ref := pos + len(args)
	sp := c.sp
	switch op {
	case opJumpIfFalseKeep, opJumpIfTrueKeep, opJumpIfNotNullishKeep, opJumpIfNotUndef:
		// target keeps the value; fallthrough popped it
		sp = c.sp
		c.sp--
	case opIterStep, opForInNext, opIterResult, opJumpIfNullishCall, opAsyncIterClose, opAsyncIterCloseQuiet:
		sp = c.sp - 1
	case opTryEnter:
		sp = c.sp + 1
		if sp > c.maxSp {
			c.maxSp = sp
		}
	}
	if !l.spSet {
		l.sp = sp
		l.spSet = true
	}
	if l.pos >= 0 {
		c.code[ref] = int32(l.pos)
	} else {
		l.refs = append(l.refs, ref)
	}
}

func (c *compiler) jump(l *label) { c.emitJumpOp(opJump, l) }

func (c *compiler) markPos(pos int) {
	if pos == c.lastPos {
		return
	}
	c.lastPos = pos
	pc := int32(len(c.code))
	if n := len(c.fc.lines); n > 0 && c.fc.lines[n-1].pc == pc {
		c.fc.lines[n-1].pos = int32(pos)
		return
	}
	c.fc.lines = append(c.fc.lines, pcPos{pc, int32(pos)})
}

func (c *compiler) allocReg() int {
	r := c.nextReg
	c.nextReg++
	if c.nextReg > c.maxReg {
		c.maxReg = c.nextReg
	}
	return r
}

func (c *compiler) allocRegs(n int) int {
	r := c.nextReg
	c.nextReg += n
	if c.nextReg > c.maxReg {
		c.maxReg = c.nextReg
	}
	return r
}

func (c *compiler) freeRegs(to int) { c.nextReg = to }

func (c *compiler) constant(v Value) int32 {
	if v.kind != KindNumber && v.kind != KindString {
		c.fc.consts = append(c.fc.consts, v)
		return int32(len(c.fc.consts) - 1)
	}
	if c.constIdx == nil {
		// few constants: linear search (no map per function)
		for i, k := range c.fc.consts {
			if constEq(k, v) {
				return int32(i)
			}
		}
		if len(c.fc.consts) < 16 {
			c.fc.consts = append(c.fc.consts, v)
			return int32(len(c.fc.consts) - 1)
		}
		c.constIdx = make(map[any]int, 32)
		for i, k := range c.fc.consts {
			if key := constKey(k); key != nil {
				if _, dup := c.constIdx[key]; !dup {
					c.constIdx[key] = i
				}
			}
		}
	}
	key := constKey(v)
	if i, ok := c.constIdx[key]; ok {
		return int32(i)
	}
	c.fc.consts = append(c.fc.consts, v)
	i := len(c.fc.consts) - 1
	c.constIdx[key] = i
	return int32(i)
}

// constKey is the deduplication key of a number or string constant (nil
// for other values).
func constKey(v Value) any {
	switch v.kind {
	case KindNumber:
		if v.num == 0 && math.Signbit(v.num) {
			return "-0"
		} else if v.num != v.num {
			return "NaN"
		}
		return v.num
	case KindString:
		return "s:" + v.str().flat()
	}
	return nil
}

// constEq reports whether two constants are interchangeable (SameValue for
// numbers, equal contents for strings).
func constEq(a, b Value) bool {
	if a.kind != b.kind {
		return false
	}
	switch a.kind {
	case KindNumber:
		if a.num != a.num {
			return b.num != b.num
		}
		return a.num == b.num && math.Signbit(a.num) == math.Signbit(b.num)
	case KindString:
		return a.str().flat() == b.str().flat()
	}
	return false
}

func (c *compiler) name(s string) int32 {
	k := PropertyKey{name: s}
	if c.nameIdx == nil {
		for i := range c.fc.names {
			if c.fc.names[i] == k {
				return int32(i)
			}
		}
		if len(c.fc.names) < 16 {
			c.fc.names = append(c.fc.names, k)
			return int32(len(c.fc.names) - 1)
		}
		c.nameIdx = make(map[PropertyKey]int, 32)
		for i, n := range c.fc.names {
			c.nameIdx[n] = i
		}
	}
	if i, ok := c.nameIdx[k]; ok {
		return int32(i)
	}
	c.fc.names = append(c.fc.names, k)
	i := len(c.fc.names) - 1
	c.nameIdx[k] = i
	return int32(i)
}

func (c *compiler) ic() int32 {
	c.fc.nics++
	return c.fc.nics - 1
}

func (c *compiler) gic() int32 {
	c.fc.ngics++
	return c.fc.ngics - 1
}

func (c *compiler) pushNumber(f float64) {
	if f == math.Trunc(f) && f >= -1<<31 && f < 1<<31 && !(f == 0 && math.Signbit(f)) {
		c.emit(opInt, int32(f))
		return
	}
	c.emit(opConst, c.constant(Number(f)))
}

func (c *compiler) pushString(s string) {
	c.emit(opConst, c.constant(wstr(s)))
}

// ---- compile entry points ----

func newCompiler(an *analysis, parent *compiler, fs *funcScope) *compiler {
	c := &compiler{an: an, parent: parent, fs: fs, lastPos: -1, complReg: -1}
	c.fc = newFuncCode(an.src, nil)
	if n := len(an.codeBufs); n > 0 {
		c.code = an.codeBufs[n-1][:0]
		an.codeBufs = an.codeBufs[:n-1]
	}
	if n := len(an.lineBufs); n > 0 {
		c.fc.lines = an.lineBufs[n-1][:0]
		an.lineBufs = an.lineBufs[:n-1]
	}
	if parent != nil {
		c.fc.unit = parent.fc.unit
	} else {
		c.fc.unit = &codeUnit{}
	}
	if parent != nil {
		c.depth = parent.depth
		c.classStack = parent.classStack
		c.evalCtx = parent.evalCtx
	}
	return c
}

// compileProgram compiles a script or eval program.
func compileProgram(prog *syntax.Program, ec *evalContext) (fc *FuncCode, err error) {
	an, err := analyzeProgram(prog, ec)
	if err != nil {
		return nil, err
	}
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(*syntax.Error); ok {
				err = e
				return
			}
			panic(r)
		}
	}()
	fs := an.scopes[prog].fs
	c := newCompiler(an, nil, fs)
	c.evalCtx = ec
	c.strict = fs.strict
	c.fc.strict = fs.strict
	c.fc.isTopLevel = true
	c.fc.isEval = ec != nil
	c.fc.name = ""
	if ec != nil {
		c.fc.name = "eval"
	}
	c.fc.srcStart, c.fc.srcEnd = 0, len(prog.Source.Text)
	top := an.scopes[prog]
	c.scope = top
	c.complReg = c.allocReg()
	c.allocScope(top)
	if top.hasEnv {
		c.emit(opPushScope, c.descIndex(top))
	}
	c.initPseudoBindings()
	if ec == nil {
		c.declareGlobals()
	} else {
		c.declareEvalVars()
	}
	c.instantiateFunctions(top)
	c.stmts(prog.Body)
	c.emit(opGetLocal, int32(c.complReg))
	c.emit(opReturn)
	c.finish()
	pruneLazy(an)
	return c.fc, nil
}

func (c *compiler) finish() {
	fuse(c.code)
	c.fc.code = append(make([]int32, 0, len(c.code)), c.code...)
	if cap(c.code) <= 1<<16 {
		c.an.codeBufs = append(c.an.codeBufs, c.code[:0])
	}
	c.code = nil
	if ln := c.fc.lines; ln != nil {
		c.fc.lines = append(make([]pcPos, 0, len(ln)), ln...)
		if cap(ln) <= 1<<14 {
			c.an.lineBufs = append(c.an.lineBufs, ln[:0])
		}
	}
	c.fc.nlocals = c.maxReg
	c.fc.maxStack = c.maxSp + 8
	// the tables were grown by append: give the spare capacity back
	fc := c.fc
	fc.names, fc.consts, fc.funcs = clipSlice(fc.names), clipSlice(fc.consts), clipSlice(fc.funcs)
	fc.descs, fc.callNames = clipSlice(fc.descs), clipSlice(fc.callNames)
	fc.seal()
	// inline caches are allocated when the code first runs (setupFrame)
}

func (c *compiler) declareGlobals() {
	fs := c.fs
	if len(fs.globalVars) == 0 && len(fs.globalLets) == 0 && len(fs.globalConsts) == 0 {
		return
	}
	gd := &globalDecls{vars: fs.globalVars, lets: fs.globalLets, consts: fs.globalConsts}
	for _, f := range fs.globalFuncs {
		gd.funcs = append(gd.funcs, f.Name.Name)
	}
	r := c.fc.rare()
	r.globals = append(r.globals, gd)
	c.emit(opDeclareGlobals, int32(len(r.globals)-1))
	// function declarations
	for _, f := range fs.globalFuncs {
		c.closure(f, f.Name.Name)
		c.emit(opPutGlobal, c.name(f.Name.Name), 2, c.gic()) // 2 = init (define)
	}
}

func (c *compiler) declareEvalVars() {
	fs := c.fs
	for _, v := range fs.evalVars {
		c.emit(opDeclareEvalVar, c.name(v))
	}
	// Annex B block functions: declared unless a lexical binding of the
	// name is in the way (B.3.3.3); a register remembers the outcome for
	// the assignment when the declaration is evaluated
	for _, v := range fs.evalAnnexB {
		td := fs.decls()
		if td.evalAnnexReg == nil {
			td.evalAnnexReg = map[string]int32{}
		}
		r := int32(c.allocReg())
		td.evalAnnexReg[v] = r
		c.emit(opDeclareEvalFuncB, c.name(v))
		c.emit(opPutLocal, r)
	}
	for _, f := range fs.evalFuncs {
		c.closure(f, f.Name.Name)
		c.emit(opPutEvalFunc, c.name(f.Name.Name))
	}
}

// ---- scopes ----

// allocScope assigns locations to the bindings of s.
func (c *compiler) allocScope(s *scope) {
	if s.desc != nil {
		// re-entering (e.g. loops compile once) — locations already assigned
		return
	}
	desc := &scopeDesc{}
	// The pseudo-bindings (this, new.target, arguments) get their slots
	// last, in a fixed order: the analyzer adds them in the order it meets
	// their uses, which differs when a lazy re-parse replays a skipped
	// function's summary instead of walking it, and lazily compiled code
	// must be the same as eager code.
	pseudo := false
	for _, b := range s.order {
		if b.kind == bThis || b.kind == bNewTarget || b.kind == bArguments {
			pseudo = true
			continue
		}
		c.allocBinding(s, desc, b)
	}
	if pseudo {
		for _, k := range [...]bindKind{bThis, bNewTarget, bArguments} {
			for _, b := range s.order {
				if b.kind == k {
					c.allocBinding(s, desc, b)
				}
			}
		}
	}
	desc.size = len(desc.names)
	desc.isFuncScope = s.kind == scFunction
	s.desc = desc
	s.hasEnv = desc.size > 0 || s.dynamic && (s.kind != scScript) || s.kind == scWith
	if s.kind == scScript && !s.dynamic {
		s.hasEnv = desc.size > 0
	}
	if s.kind == scScript && s.dynamic && desc.size == 0 {
		s.hasEnv = false
	}
}

// allocBinding gives b of scope s its location (allocScope).
func (c *compiler) allocBinding(s *scope, desc *scopeDesc, b *binding) {
	inEnv := s.dynamic || b.captured || s.kind == scWith
	if b.kind == bImport {
		b.loc = locImport
		b.index = int(b.paramIdx)
		return
	}
	if b.kind == bParam && b.paramIdx >= 0 && !inEnv && !c.paramsNeedRegs() {
		b.loc = locArg
		b.index = int(b.paramIdx)
		return
	}
	if inEnv {
		b.loc = locEnv
		b.index = len(desc.names)
		desc.names = append(desc.names, b.name)
		tdz := b.isLexical() || b.kind == bThis && c.fs.derived
		desc.tdz = append(desc.tdz, tdz)
		desc.lex = append(desc.lex, b.isLexical() || b.kind == bFunc && s.kind != scFunction && s.kind != scScript && s.kind != scEval)
		desc.consts = append(desc.consts, b.isConst())
		desc.strictC = append(desc.strictC, b.kind != bCallee)
	} else {
		b.loc = locReg
		b.index = c.allocReg()
	}
}

func (c *compiler) paramsNeedRegs() bool {
	return false
}

func (c *compiler) descIndex(s *scope) int32 {
	c.fc.descs = append(c.fc.descs, s.desc)
	return int32(len(c.fc.descs) - 1)
}

// enterScope allocates and (if needed) pushes an environment for s.
func (c *compiler) enterScope(s *scope) {
	c.allocScope(s)
	c.scope = s
	if s.hasEnv && s.kind != scWith {
		c.emit(opPushScope, c.descIndex(s))
		c.ctl = &control{kind: ctlScope, parent: c.ctl, iterReg: -1}
	}
	// initialize lexical registers to TDZ
	for _, b := range s.order {
		if b.loc == locReg && b.isLexical() {
			if !b.noTDZInit() {
				c.emit(opEmpty)
				c.emit(opPutLocal, int32(b.index))
			}
		} else if b.loc == locReg && (b.kind == bVar || b.kind == bFunc) && s.kind != scFunction {
			c.emit(opUndef)
			c.emit(opPutLocal, int32(b.index))
		}
	}
	c.instantiateFunctions(s)
}

func (c *compiler) exitScope(s *scope) {
	if s.hasEnv && s.kind != scWith {
		c.emit(opPopScope)
		c.ctl = c.ctl.parent
	}
	c.scope = s.parent
}

func (c *compiler) instantiateFunctions(s *scope) {
	for _, f := range s.funcDecls {
		c.closure(f, f.Name.Name)
		b := s.lookup(f.Name.Name)
		c.storeBinding(b, true)
	}
}

// initPseudoBindings stores this/new.target/arguments/callee into their
// bindings at function entry.
func (c *compiler) initPseudoBindings() {
	fs := c.fs
	if fs.thisB != nil && fs.thisB.loc != locNone {
		if fs.derived {
			c.emit(opEmpty)
		} else {
			c.emit(opThis)
		}
		c.storeBinding(fs.thisB, true)
	}
	if fs.ntB != nil && fs.ntB.loc != locNone {
		c.emit(opNewTarget)
		c.storeBinding(fs.ntB, true)
	}
	if fs.argsB != nil && fs.argsB.loc != locNone {
		c.emit(opArguments)
		c.storeBinding(fs.argsB, true)
	}
	if fs.calleeB != nil && fs.calleeB.loc != locNone {
		c.emit(opCallee)
		c.storeBinding(fs.calleeB, true)
	}
}

// envDepth computes how many environments to walk from the current scope to
// reach b's scope.
func (c *compiler) envDepth(b *binding) int32 {
	d := int32(0)
	for s := c.scope; s != nil && s != b.scope; s = s.parent {
		if s.hasEnv {
			d++
		}
	}
	return d
}

// ---- variable access ----

func (c *compiler) resolve(name string) resolution {
	r := resolveIn(c.scope, name)
	if r.crossFn && (r.b.loc == locReg || r.b.loc == locArg) {
		// the analysis did not see this reference (the binding would be
		// captured): a register index is only valid in its own frame
		c.errorf(0, "internal error: "+name+" resolves to a register of an enclosing function")
	}
	return r
}

func (c *compiler) needsTDZCheck(b *binding, r resolution, pos int) bool {
	if b.kind == bImport {
		return true
	}
	if b.kind == bThis {
		return c.fs.derived || b.scope.fs.derived
	}
	if !b.isLexical() {
		return false
	}
	return b.needsTDZ || r.crossFn || pos < int(b.declEnd) || b.scope.dynamic
}

func (c *compiler) loadName(name string, pos int) {
	r := c.resolve(name)
	if r.b != nil && c.paramTDZ[r.b] {
		// a parameter read by an earlier parameter's initializer
		c.emit(opThrowRef, c.name("Cannot access '"+name+"' before initialization"))
		c.emit(opUndef)
		return
	}
	switch {
	case r.dynamic:
		c.emit(opGetName, c.name(name))
	case r.global:
		c.emit(opGetGlobal, c.name(name), c.gic())
	default:
		c.loadBinding(r.b, c.needsTDZCheck(r.b, r, pos))
	}
}

func (c *compiler) loadBinding(b *binding, check bool) {
	switch b.loc {
	case locReg:
		if check {
			c.emit(opGetLocalChk, int32(b.index), c.name(b.name))
		} else {
			c.emit(opGetLocal, int32(b.index))
		}
	case locArg:
		c.emit(opGetArg, int32(b.index))
	case locEnv:
		if check {
			c.emit(opGetEnvChk, c.envDepth(b), int32(b.index), c.name(b.name))
		} else {
			c.emit(opGetEnv, c.envDepth(b), int32(b.index))
		}
	case locImport:
		c.emit(opGetImport, int32(b.index), c.name(b.name))
	default:
		c.errorf(0, "internal error: unallocated binding "+b.name)
	}
}

// storeBinding pops the top value into binding b. init=true for declaration
// initialization (no TDZ/const checks).
func (c *compiler) storeBinding(b *binding, init bool) {
	switch b.loc {
	case locReg:
		c.emit(opPutLocal, int32(b.index))
	case locArg:
		c.emit(opPutArg, int32(b.index))
	case locEnv:
		c.emit(opPutEnv, c.envDepth(b), int32(b.index))
	case locImport:
		c.emit(opPop)
		c.emit(opThrowConst, c.name(b.name))
	default:
		c.errorf(0, "internal error: unallocated binding "+b.name)
	}
}

// isDynamicName reports whether name resolves dynamically (with/eval), so
// that an assignment must resolve the reference before evaluating its
// right-hand side.
func (c *compiler) isDynamicName(name string) bool {
	if c.paramTDZ != nil {
		if r := c.resolve(name); r.b != nil && c.paramTDZ[r.b] {
			return false
		}
	}
	return c.resolve(name).dynamic
}

func (c *compiler) strictArg() int32 {
	if c.strict {
		return 1
	}
	return 0
}

// storeName pops the top value and assigns it to name (assignment semantics).
func (c *compiler) storeName(name string, pos int) {
	r := c.resolve(name)
	strict := int32(0)
	if c.strict {
		strict = 1
	}
	switch {
	case r.dynamic:
		c.emit(opPutName, c.name(name), strict)
	case r.global:
		c.emit(opPutGlobal, c.name(name), strict, c.gic())
	default:
		b := r.b
		if b.kind == bCallee {
			if c.strict {
				c.emit(opPop)
				c.emit(opThrowConst, c.name(name))
			} else {
				c.emit(opPop)
			}
			return
		}
		if b.kind == bConst || b.kind == bClassInner || b.kind == bImport {
			// TDZ check first, then const error
			if c.needsTDZCheck(b, r, pos) {
				c.loadBinding(b, true)
				c.emit(opPop)
			}
			c.emit(opPop)
			c.emit(opThrowConst, c.name(name))
			return
		}
		if c.needsTDZCheck(b, r, pos) {
			switch b.loc {
			case locReg:
				c.emit(opPutLocalChk, int32(b.index), c.name(name))
			case locEnv:
				c.emit(opPutEnvChk, c.envDepth(b), int32(b.index), c.name(name))
			default:
				c.storeBinding(b, false)
			}
			return
		}
		c.storeBinding(b, false)
	}
}

// initName initializes a declared binding (let/const/var declarations).
func (c *compiler) initName(name string, kind string) {
	r := c.resolve(name)
	if r.b == nil || r.dynamic || r.global {
		if c.fs.isScript && c.scope.kind == scScript || r.global {
			if kind == "var" {
				c.emit(opPutGlobal, c.name(name), 0, c.gic())
			} else {
				c.emit(opInitGlobalLex, c.name(name))
			}
			return
		}
		// eval var or dynamic
		strict := int32(0)
		if c.strict {
			strict = 1
		}
		if kind != "var" && r.dynamic {
			// lexical binding should have been found
		}
		c.emit(opPutName, c.name(name), strict)
		return
	}
	if kind == "var" {
		// var initialization is an ordinary assignment
		c.storeBinding(r.b, false)
		return
	}
	c.storeBinding(r.b, true)
}

// ---- statements ----

func (c *compiler) stmts(list []syntax.Stmt) {
	for _, s := range list {
		c.stmt(s)
	}
}

func (c *compiler) stmt(st syntax.Stmt) {
	c.enter()
	defer c.leave()
	c.markPos(st.Pos())
	switch s := st.(type) {
	case *syntax.VarDecl:
		c.varDecl(s)
	case *syntax.FunctionDecl:
		// hoisted; Annex B: assign block function to var binding at declaration point
		c.annexBAssign(s.Func)
	case *syntax.ClassDecl:
		c.classExpr(s.Class, s.Class.Name.Name)
		c.initName(s.Class.Name.Name, "let")
	case *syntax.ExprStmt:
		c.exprStmt(s.X)
	case *syntax.ExportDefaultExpr:
		c.exprNamed(s.X, "default")
		c.initName(syntax.DefaultBinding, "const")
	case *syntax.BlockStmt:
		c.block(s)
	case *syntax.EmptyStmt, *syntax.DebuggerStmt:
	case *syntax.IfStmt:
		c.ifStmt(s)
	case *syntax.ForStmt:
		c.forStmt(s, nil)
	case *syntax.ForInStmt:
		c.forInStmt(s, nil)
	case *syntax.ForOfStmt:
		c.forOfStmt(s, nil)
	case *syntax.WhileStmt:
		c.whileStmt(s, nil)
	case *syntax.DoWhileStmt:
		c.doWhileStmt(s, nil)
	case *syntax.ReturnStmt:
		if s.X != nil {
			c.expr(s.X)
			if c.fc.isAsync && c.fc.isGen {
				c.emit(opAwait)
				c.emit(opResumeAwait)
			}
		} else {
			c.emit(opUndef)
		}
		c.emitReturn()
	case *syntax.BreakStmt:
		c.breakStmt(s)
	case *syntax.ContinueStmt:
		c.continueStmt(s)
	case *syntax.ThrowStmt:
		c.expr(s.X)
		c.markPos(s.Start)
		c.emit(opThrow)
	case *syntax.TryStmt:
		c.tryStmt(s)
	case *syntax.SwitchStmt:
		c.switchStmt(s, nil)
	case *syntax.LabeledStmt:
		c.labeled(s, nil)
	case *syntax.WithStmt:
		c.expr(s.Object)
		c.resetCompl()
		c.emit(opPushWith)
		ws := c.an.scopes[s]
		c.allocScope(ws)
		ws.hasEnv = true
		c.scope = ws
		c.ctl = &control{kind: ctlScope, parent: c.ctl, iterReg: -1}
		c.stmt(s.Body)
		c.ctl = c.ctl.parent
		c.emit(opPopScope)
		c.scope = ws.parent
	default:
		c.errorf(st.Pos(), "unsupported statement")
	}
}

func (c *compiler) annexBAssign(f *syntax.Function) {
	s := c.scope
	found := false
	if len(s.annexB) > 16 {
		if c.annexBSets == nil {
			c.annexBSets = map[*scope]map[*syntax.Function]struct{}{}
		}
		m := c.annexBSets[s]
		if m == nil {
			m = make(map[*syntax.Function]struct{}, len(s.annexB))
			for _, af := range s.annexB {
				m[af] = struct{}{}
			}
			c.annexBSets[s] = m
		}
		_, found = m[f]
	} else {
		for _, af := range s.annexB {
			if af == f {
				found = true
				break
			}
		}
	}
	if !found {
		return
	}
	name := f.Name.Name
	c.loadBinding(s.lookup(name), false)
	// B.3.3: the value goes straight to the var scope's binding,
	// never through an intervening with object or eval-added name.
	// Environment depths are counted from the block itself, whose
	// environment (if any) is the current one at run time.
	vs := s.parent
	for vs != nil && vs.kind != scFunction && vs.kind != scScript && vs.kind != scEval {
		vs = vs.parent
	}
	switch {
	case vs == nil || vs.kind == scScript || c.fs.isScript:
		c.emit(opPutGlobal, c.name(name), 0, c.gic())
	case vs.kind == scEval:
		if r, ok := c.fs.evalAnnexReg[name]; ok {
			skip, end := c.newLabel(), c.newLabel()
			c.emit(opGetLocal, r)
			c.emitJumpOp(opJumpIfFalse, skip)
			c.emit(opPutEvalAnnexB, c.name(name))
			c.jump(end)
			c.bind(skip)
			c.emit(opPop)
			c.bind(end)
		} else {
			c.emit(opPutEvalAnnexB, c.name(name))
		}
	default:
		if b := vs.lookup(name); b != nil && b.loc != locNone {
			c.storeBinding(b, false)
		} else {
			c.emit(opPutName, c.name(name), 0)
		}
	}
}

// resetCompl sets the completion value to undefined: statements whose
// completion is UpdateEmpty(C, undefined) (if, loops, switch, try, with)
// never leave the value of an earlier statement.
func (c *compiler) resetCompl() {
	if c.complReg >= 0 {
		c.emit(opUndef)
		c.emit(opPutLocal, int32(c.complReg))
	}
}

func (c *compiler) exprStmt(e syntax.Expr) {
	if c.complReg >= 0 {
		c.expr(e)
		c.emit(opPutLocal, int32(c.complReg))
		return
	}
	switch x := e.(type) {
	case *syntax.UpdateExpr:
		// value unused: prefix form is cheaper
		if id, ok := x.X.(*syntax.Identifier); ok && !c.isDynamicName(id.Name) {
			c.updateExprKeep(x, false)
			return
		}
		c.updateExpr(&syntax.UpdateExpr{Span: x.Span, Op: x.Op, Prefix: true, X: x.X})
		c.emit(opPop)
		return
	case *syntax.AssignExpr:
		c.assignExpr(x, false)
		return
	}
	c.expr(e)
	c.emit(opPop)
}

func (c *compiler) varDecl(s *syntax.VarDecl) {
	for _, d := range s.Decls {
		if d.Init == nil {
			if s.Kind == "var" {
				continue
			}
			// let x;  → initialize to undefined
			c.emit(opUndef)
			c.bindPattern(d.Target, s.Kind)
			continue
		}
		name := ""
		if id, ok := d.Target.(*syntax.Identifier); ok {
			name = id.Name
		}
		site := c.declPatSite(d.Target, d.Init)
		c.exprNamed(d.Init, name)
		c.patSite = site
		c.bindPattern(d.Target, s.Kind)
	}
}

func (c *compiler) block(s *syntax.BlockStmt) {
	bs := c.an.scopes[s]
	c.enterScope(bs)
	c.stmts(s.Body)
	c.exitScope(bs)
}

// ifStmt compiles an if statement; else-if chains are compiled in a loop
// (no Go recursion per link).
func (c *compiler) ifStmt(s *syntax.IfStmt) {
	endL := c.newLabel()
	for {
		elseL := c.newLabel()
		if c.complReg >= 0 {
			c.emit(opUndef)
			c.emit(opPutLocal, int32(c.complReg))
		}
		c.condJump(s.Test, false, elseL)
		c.stmt(s.Then)
		if s.Else == nil {
			c.bind(elseL)
			break
		}
		c.jump(endL)
		c.bind(elseL)
		if next, ok := s.Else.(*syntax.IfStmt); ok {
			c.an.src.Poll()
			c.markPos(next.Pos())
			s = next
			continue
		}
		c.stmt(s.Else)
		break
	}
	c.bind(endL)
}

// logicalOperands returns the operands of the left-deep chain of logical
// operators op rooted at x, in source order (a && b && c gives a, b, c).
func logicalOperands(x *syntax.LogicalExpr) []syntax.Expr {
	var rs []syntax.Expr
	var e syntax.Expr = x
	for {
		l, ok := e.(*syntax.LogicalExpr)
		if !ok || l.Op != x.Op {
			break
		}
		rs = append(rs, l.R)
		e = l.L
	}
	ops := make([]syntax.Expr, 0, len(rs)+1)
	ops = append(ops, e)
	for i := len(rs) - 1; i >= 0; i-- {
		ops = append(ops, rs[i])
	}
	return ops
}

// condJump compiles a boolean test and jumps to l when the result equals jumpIf.
func (c *compiler) condJump(e syntax.Expr, jumpIf bool, l *label) {
	switch x := e.(type) {
	case *syntax.UnaryExpr:
		if x.Op == "!" {
			c.condJump(x.X, !jumpIf, l)
			return
		}
	case *syntax.LogicalExpr:
		// a && b && c ... (or ||): the operands of the left-deep chain are
		// compiled in a loop; only real nesting recurses
		if x.Op == "&&" || x.Op == "||" {
			c.enter()
			defer c.leave()
			ops := logicalOperands(x)
			and := x.Op == "&&"
			last := len(ops) - 1
			if jumpIf != and {
				// && jumping when false / || jumping when true: any operand decides
				for _, op := range ops {
					c.condJump(op, jumpIf, l)
				}
				return
			}
			skip := c.newLabel()
			for i, op := range ops {
				if i == last {
					c.condJump(op, jumpIf, l)
				} else {
					c.condJump(op, !jumpIf, skip)
				}
			}
			c.bind(skip)
			return
		}
	}
	c.expr(e)
	if jumpIf {
		c.emitJumpOp(opJumpIfTrue, l)
	} else {
		c.emitJumpOp(opJumpIfFalse, l)
	}
}

func (c *compiler) pushLoop(labels []string, breakL, contL *label) *control {
	ctl := &control{kind: ctlLoop, parent: c.ctl, labels: labels, breakL: breakL, contL: contL, iterReg: -1}
	c.ctl = ctl
	return ctl
}

func (c *compiler) popCtl() { c.ctl = c.ctl.parent }

func (c *compiler) loopHint() {}

func (c *compiler) whileStmt(s *syntax.WhileStmt, labels []string) {
	c.resetCompl()
	top := c.newLabel()
	end := c.newLabel()
	c.bind(top)
	c.condJump(s.Test, false, end)
	c.pushLoop(labels, end, top)
	c.stmt(s.Body)
	c.popCtl()
	c.jump(top)
	c.bind(end)
}

func (c *compiler) doWhileStmt(s *syntax.DoWhileStmt, labels []string) {
	c.resetCompl()
	top := c.newLabel()
	cont := c.newLabel()
	end := c.newLabel()
	c.bind(top)
	c.pushLoop(labels, end, cont)
	c.stmt(s.Body)
	c.popCtl()
	c.bind(cont)
	c.condJump(s.Test, true, top)
	c.bind(end)
}

func (c *compiler) forStmt(s *syntax.ForStmt, labels []string) {
	c.resetCompl()
	ls := c.an.scopes[s]
	c.enterScope(ls)
	perIter := false
	if vd, ok := s.Init.(*syntax.VarDecl); ok {
		if vd.Kind == "let" && ls.hasEnv {
			perIter = true
		}
		c.varDecl(vd)
	} else if e, ok := s.Init.(syntax.Expr); ok && e != nil {
		c.expr(e)
		c.emit(opPop)
	}
	if perIter {
		c.emit(opCopyScope)
	}
	top := c.newLabel()
	cont := c.newLabel()
	end := c.newLabel()
	c.bind(top)
	if s.Test != nil {
		c.condJump(s.Test, false, end)
	}
	c.pushLoop(labels, end, cont)
	c.stmt(s.Body)
	c.popCtl()
	c.bind(cont)
	if perIter {
		c.emit(opCopyScope)
	}
	if s.Update != nil {
		c.exprStmtNoCompl(s.Update)
	}
	c.jump(top)
	c.bind(end)
	c.exitScope(ls)
}

func (c *compiler) exprStmtNoCompl(e syntax.Expr) {
	save := c.complReg
	c.complReg = -1
	c.exprStmt(e)
	c.complReg = save
}

// forInOfHead binds the iteration value (on stack) to the loop's left side.
func (c *compiler) forBindLeft(left syntax.Node) {
	switch l := left.(type) {
	case *syntax.VarDecl:
		c.bindPattern(l.Decls[0].Target, l.Kind)
	case syntax.Pattern:
		c.assignPattern(l)
	}
}

func (c *compiler) forInStmt(s *syntax.ForInStmt, labels []string) {
	c.resetCompl()
	ls := c.an.scopes[s]
	c.allocScope(ls)
	// Annex B: for (var x = init in obj)
	if vd, ok := s.Left.(*syntax.VarDecl); ok && vd.Decls[0].Init != nil {
		c.exprNamed(vd.Decls[0].Init, "")
		c.bindPattern(vd.Decls[0].Target, "var")
	}
	// evaluate the object with the loop's lexical names in TDZ
	c.enterScope(ls)
	c.expr(s.Right)
	c.exitScope(ls)
	c.emit(opForInStart)
	r := c.allocReg()
	c.emit(opPutLocal, int32(r))
	top := c.newLabel()
	end := c.newLabel()
	c.bind(top)
	c.emitJumpOp(opForInNext, end, int32(r))
	c.pushLoop(labels, end, top)
	c.enterScope(ls)
	c.forBindLeft(s.Left)
	c.stmt(s.Body)
	c.exitScope(ls)
	c.popCtl()
	c.jump(top)
	c.bind(end)
	c.freeRegs(r)
}

func (c *compiler) forOfStmt(s *syntax.ForOfStmt, labels []string) {
	c.resetCompl()
	ls := c.an.scopes[s]
	c.allocScope(ls)
	c.enterScope(ls)
	c.exprIter(s.Right, s.Await)
	c.exitScope(ls)
	if s.Await {
		c.recordIter(c.emit(opGetAsyncIterator), s.Right, true)
	} else {
		c.recordIter(c.emit(opGetIteratorV), s.Right, false)
	}
	r := c.allocRegs(3)
	c.emit(opPutLocal, int32(r+1))
	c.emit(opPutLocal, int32(r))
	c.emit(opFalse)
	c.emit(opPutLocal, int32(r+2))
	top := c.newLabel()
	end := c.newLabel()
	closeL := c.newLabel()
	c.bind(top)
	if s.Await {
		c.emit(opIterCallNext, int32(r))
		c.emit(opAwait)
		c.emit(opResumeAwait)
		c.emitJumpOp(opIterResult, end)
	} else {
		c.emitJumpOp(opIterStep, end, int32(r))
	}
	loop := c.pushLoop(labels, end, top)
	loop.iterReg = r
	loop.asyncIter = s.Await
	// protect body: close iterator on throw
	c.emitJumpOp(opTryEnter, closeL)
	c.ctl = &control{kind: ctlTry, parent: c.ctl, iterReg: -1}
	c.enterScope(ls)
	c.forBindLeft(s.Left)
	c.stmt(s.Body)
	c.exitScope(ls)
	c.ctl = c.ctl.parent // try
	c.emit(opTryExit)
	c.popCtl() // loop
	c.jump(top)
	// throw path
	c.bind(closeL)
	if s.Await {
		c.asyncIterCloseQuiet(r)
	} else {
		c.emit(opIterCloseQuiet, int32(r))
	}
	c.emit(opThrow)
	c.bind(end)
	c.freeRegs(r)
}

// asyncIterCloseQuiet emits AsyncIteratorClose with a throw completion
// (exception value is on the stack): iterator.return() is called and its
// result awaited, but errors from either are ignored.
func (c *compiler) asyncIterCloseQuiet(r int) {
	skip := c.newLabel()
	c.emitJumpOp(opAsyncIterCloseQuiet, skip, int32(r))
	c.emit(opAwait)
	c.emit(opResumeAwaitQuiet)
	c.bind(skip)
}

// iterCloseLoop emits IteratorClose (AsyncIteratorClose for a for await
// loop) with a normal completion for the loop ctl, when control leaves it
// by break, continue to an outer loop or return.
func (c *compiler) iterCloseLoop(ctl *control) {
	if !ctl.asyncIter {
		c.emit(opIterClose, int32(ctl.iterReg))
		return
	}
	skip := c.newLabel()
	c.emitJumpOp(opAsyncIterClose, skip, int32(ctl.iterReg))
	c.emit(opAwait)
	c.emit(opResumeAwait)
	c.emit(opAsyncIterCheck)
	c.bind(skip)
}

func (c *compiler) ctlBaseSp() int { return 0 }

func (c *compiler) labeled(s *syntax.LabeledStmt, labels []string) {
	labels = append(labels, s.Label.Name)
	switch b := s.Body.(type) {
	case *syntax.ForStmt:
		c.markPos(b.Start)
		c.forStmt(b, labels)
	case *syntax.ForInStmt:
		c.forInStmt(b, labels)
	case *syntax.ForOfStmt:
		c.forOfStmt(b, labels)
	case *syntax.WhileStmt:
		c.whileStmt(b, labels)
	case *syntax.DoWhileStmt:
		c.doWhileStmt(b, labels)
	case *syntax.LabeledStmt:
		c.labeled(b, labels)
	default:
		end := c.newLabel()
		c.ctl = &control{kind: ctlLabel, parent: c.ctl, labels: labels, breakL: end, iterReg: -1}
		c.stmt(s.Body)
		c.popCtl()
		c.bind(end)
	}
}

func hasLabel(ctl *control, name string) bool {
	for _, l := range ctl.labels {
		if l == name {
			return true
		}
	}
	return false
}

func (c *compiler) breakStmt(s *syntax.BreakStmt) {
	var target *control
	for ctl := c.ctl; ctl != nil; ctl = ctl.parent {
		if s.Label != nil {
			if (ctl.kind == ctlLoop || ctl.kind == ctlLabel || ctl.kind == ctlSwitch) && hasLabel(ctl, s.Label.Name) {
				target = ctl
				break
			}
		} else if ctl.kind == ctlLoop || ctl.kind == ctlSwitch {
			target = ctl
			break
		}
	}
	if target == nil {
		c.errorf(s.Start, "Illegal break statement")
	}
	c.jumpOut(target, true)
}

func (c *compiler) continueStmt(s *syntax.ContinueStmt) {
	var target *control
	for ctl := c.ctl; ctl != nil; ctl = ctl.parent {
		if ctl.kind == ctlLoop && (s.Label == nil || hasLabel(ctl, s.Label.Name)) {
			target = ctl
			break
		}
	}
	if target == nil {
		c.errorf(s.Start, "Illegal continue statement")
	}
	c.jumpOut(target, false)
}

// jumpOut emits a break/continue to target, unwinding intermediate contexts.
func (c *compiler) jumpOut(target *control, isBreak bool) {
	for ctl := c.ctl; ctl != target; ctl = ctl.parent {
		switch ctl.kind {
		case ctlTry:
			c.emit(opTryExit)
		case ctlScope:
			c.emit(opPopScope)
		case ctlLoop:
			if ctl.iterReg >= 0 {
				c.iterCloseLoop(ctl)
			}
		case ctlFinally:
			id := -1
			for idx, fj := range ctl.jumps {
				if fj.target == target && fj.isBreak == isBreak {
					id = idx + 3
					break
				}
			}
			if id < 0 {
				id = len(ctl.jumps) + 3
				ctl.jumps = append(ctl.jumps, finJump{target: target, isBreak: isBreak})
			}
			c.emit(opInt, int32(id))
			c.emit(opPutLocal, int32(ctl.kindReg))
			c.jump(ctl.finL)
			return
		}
	}
	if isBreak {
		if target.kind == ctlLoop && target.iterReg >= 0 {
			c.iterCloseLoop(target)
		}
		c.jump(target.breakL)
	} else {
		c.jump(target.contL)
	}
}

// emitReturn returns the value on top of the stack, running finally blocks.
func (c *compiler) emitReturn() {
	for ctl := c.ctl; ctl != nil; ctl = ctl.parent {
		switch ctl.kind {
		case ctlTry:
			c.emit(opTryExit)
		case ctlScope:
			// frame teardown discards envs, but finally blocks need the
			// right env, so pop when routing through one
			if c.hasFinallyAbove(ctl) {
				c.emit(opPopScope)
			}
		case ctlLoop:
			if ctl.iterReg >= 0 {
				c.iterCloseLoop(ctl)
			}
		case ctlFinally:
			c.emit(opPutLocal, int32(ctl.valReg))
			c.emit(opInt, 2)
			c.emit(opPutLocal, int32(ctl.kindReg))
			ctl.hasRet = true
			c.jump(ctl.finL)
			return
		}
	}
	c.finalReturn()
}

func (c *compiler) hasFinallyAbove(ctl *control) bool {
	for x := ctl.parent; x != nil; x = x.parent {
		if x.kind == ctlFinally {
			return true
		}
	}
	return false
}

func (c *compiler) finalReturn() {
	if c.fs.derived {
		c.loadBinding(c.fs.thisB, false)
		c.emit(opReturnDerived)
		return
	}
	c.emit(opReturn)
}

func (c *compiler) tryStmt(s *syntax.TryStmt) {
	c.resetCompl()
	var fin *control
	var finCatch *label
	if s.Finalizer != nil {
		fin = &control{kind: ctlFinally, parent: c.ctl, finL: c.newLabel(), iterReg: -1}
		fin.kindReg = c.allocReg()
		fin.valReg = c.allocReg()
		finCatch = c.newLabel()
		c.ctl = fin
		c.emitJumpOp(opTryEnter, finCatch)
		c.ctl = &control{kind: ctlTry, parent: c.ctl, iterReg: -1}
	}
	if s.Handler != nil {
		catchL := c.newLabel()
		afterCatch := c.newLabel()
		c.emitJumpOp(opTryEnter, catchL)
		c.ctl = &control{kind: ctlTry, parent: c.ctl, iterReg: -1}
		c.block(s.Block)
		c.popCtl()
		c.emit(opTryExit)
		c.jump(afterCatch)
		c.bind(catchL)
		cs := c.an.scopes[s]
		c.enterScope(cs)
		if s.Param != nil {
			c.bindPattern(s.Param, "let")
		} else {
			c.emit(opPop)
		}
		c.block(s.Handler)
		c.exitScope(cs)
		c.bind(afterCatch)
	} else {
		c.block(s.Block)
	}
	if fin != nil {
		c.popCtl() // ctlTry of finally
		c.emit(opTryExit)
		c.emit(opInt, 0)
		c.emit(opPutLocal, int32(fin.kindReg))
		c.jump(fin.finL)
		c.bind(finCatch)
		c.emit(opPutLocal, int32(fin.valReg))
		c.emit(opInt, 1)
		c.emit(opPutLocal, int32(fin.kindReg))
		c.bind(fin.finL)
		c.ctl = fin.parent
		// finally body: completion value of finally does not override
		saveCompl := c.complReg
		var savedCompl int
		if saveCompl >= 0 {
			savedCompl = c.allocReg()
			c.emit(opGetLocal, int32(saveCompl))
			c.emit(opPutLocal, int32(savedCompl))
		}
		c.block(s.Finalizer)
		if saveCompl >= 0 {
			c.emit(opGetLocal, int32(savedCompl))
			c.emit(opPutLocal, int32(saveCompl))
		}
		// dispatch
		after := c.newLabel()
		rethrow := c.newLabel()
		c.emitJumpOp(opJumpIfEqInt, rethrow, int32(fin.kindReg), 1)
		var retL *label
		if fin.hasRet {
			retL = c.newLabel()
			c.emitJumpOp(opJumpIfEqInt, retL, int32(fin.kindReg), 2)
		}
		jumpLabels := make([]*label, len(fin.jumps))
		for i := range fin.jumps {
			if i&255 == 255 {
				c.an.src.Poll()
			}
			jumpLabels[i] = c.newLabel()
			c.emitJumpOp(opJumpIfEqInt, jumpLabels[i], int32(fin.kindReg), int32(i+3))
		}
		c.jump(after)
		c.bind(rethrow)
		c.emit(opGetLocal, int32(fin.valReg))
		c.emit(opThrow)
		if retL != nil {
			c.bind(retL)
			c.emit(opGetLocal, int32(fin.valReg))
			c.emitReturn()
		}
		for i, j := range fin.jumps {
			if i&255 == 255 {
				c.an.src.Poll()
			}
			c.bind(jumpLabels[i])
			c.jumpOut(j.target, j.isBreak)
		}
		c.bind(after)
	}
}

func (c *compiler) switchStmt(s *syntax.SwitchStmt, labels []string) {
	c.resetCompl()
	c.expr(s.Disc)
	r := c.allocReg()
	c.emit(opPutLocal, int32(r))
	ss := c.an.scopes[s]
	c.enterScope(ss)
	end := c.newLabel()
	caseLabels := make([]*label, len(s.Cases))
	defaultIdx := -1
	// the leading side-effect-free case tests run as one table scan
	// (vm_switch.go); the generic tests follow it
	var sb *switchTableBuilder
	scanAt := -1
	if c.switchScanWorthIt(s.Cases) {
		sb = &switchTableBuilder{allConst: true}
		scanAt = c.emit(opSwitchScan, int32(r), 0)
	}
	for i, cs := range s.Cases {
		caseLabels[i] = c.newLabel()
		if cs.Test == nil {
			defaultIdx = i
			continue
		}
		if sb != nil {
			testL := c.newLabel()
			c.bind(testL)
			sb.add(c, i, cs.Test, testL)
		}
		// one instruction compares the case value with the discriminant
		// (=== has no side effects, so operand order does not matter):
		// obfuscated code dispatches through switches of hundreds of cases
		c.expr(cs.Test)
		c.emitJumpOp(opCaseJump, caseLabels[i], int32(r))
		if sb != nil {
			// back to the table scan with the next case
			c.emit(opSwitchResume, int32(r), 0, int32(len(sb.cases)))
			sb.resumes = append(sb.resumes, len(c.code)-2)
		}
	}
	noMatch := end
	if defaultIdx >= 0 {
		noMatch = caseLabels[defaultIdx]
	}
	c.jump(noMatch)
	c.ctl = &control{kind: ctlSwitch, parent: c.ctl, labels: labels, breakL: end, iterReg: -1}
	for i, cs := range s.Cases {
		c.bind(caseLabels[i])
		c.stmts(cs.Body)
	}
	c.popCtl()
	c.bind(end)
	if sb != nil {
		c.fc.switches = append(c.fc.switches, sb.finish(caseLabels, noMatch))
		ti := int32(len(c.fc.switches) - 1)
		c.code[scanAt+2] = ti
		for _, at := range sb.resumes {
			c.code[at] = ti
		}
	}
	c.exitScope(ss)
	c.freeRegs(r)
}
