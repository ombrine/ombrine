package glsl

import (
	"strconv"
	"strings"

	"browser/webgl/sir"
)

// The parser is recursive descent and type-checks while parsing (GLSL
// needs the symbol table to tell type names from identifiers). Every
// error is fatal: the compile stops at the first one.

type symbol struct {
	v   *variable
	fns []*function
	st  *structType
}

type scope struct {
	parent *scope
	syms   map[string]*symbol
	prec   map[baseType]precision
	global bool
}

type checker struct {
	log      *logger
	opts     *Options
	lim      *Limits
	version  int
	stage    stageKind
	toks     []ltok
	i        int
	scope    *scope
	builtin  *scope // level 0: built-in variables
	u        *unit
	exts     map[string]extBehavior
	maxIdent int

	curFn      *function
	loopDepth  int
	switchDeps []*switchCtx
	stmtDepth  int
	nextID     int
	blockNames map[string]*ifaceBlock
	defaultBlk blockLayout
	defaultRM  bool
	fnByName   map[string][]*function
	nfold      int
	lowC       *lowerer
	lay        map[layoutKey]*tlayout
}

type switchCtx struct {
	selType Type
	labels  map[uint32]bool
	sawDef  bool
	loop    int // loopDepth at the switch
}

// ---- token helpers ----

func (c *checker) peek() *ltok { return &c.toks[c.i] }
func (c *checker) peekN(n int) *ltok {
	if c.i+n < len(c.toks) {
		return &c.toks[c.i+n]
	}
	return &c.toks[len(c.toks)-1]
}
func (c *checker) next() *ltok {
	t := &c.toks[c.i]
	if c.i < len(c.toks)-1 {
		c.i++
	}
	return t
}
func (c *checker) isP(s string) bool { t := c.peek(); return t.kind == lPunct && t.text == s }
func (c *checker) isK(s string) bool { t := c.peek(); return t.kind == lKeyword && t.text == s }
func (c *checker) acceptP(s string) bool {
	if c.isP(s) {
		c.next()
		return true
	}
	return false
}
func (c *checker) expectP(s string) *ltok {
	if !c.isP(s) {
		c.syntax()
	}
	return c.next()
}
func (c *checker) syntax() {
	t := c.peek()
	txt := t.text
	if t.kind == lEOF {
		c.log.fatalf(t.p, "", "syntax error: unexpected end of file")
	}
	c.log.fatalf(t.p, txt, "syntax error")
}
func (c *checker) errf(p pos, tok, format string, args ...any) {
	c.log.fatalf(p, tok, format, args...)
}

// ---- scopes ----

func (c *checker) push() {
	c.scope = &scope{parent: c.scope, syms: map[string]*symbol{}}
}
func (c *checker) pop() { c.scope = c.scope.parent }

func (c *checker) lookup(name string) *symbol {
	for s := c.scope; s != nil; s = s.parent {
		if sym := s.syms[name]; sym != nil {
			return sym
		}
	}
	return nil
}

func (c *checker) lookupStruct(name string) *structType {
	if sym := c.lookup(name); sym != nil && sym.st != nil {
		return sym.st
	}
	return nil
}

func (c *checker) defaultPrec(b baseType) precision {
	if b == tUint {
		b = tInt
	}
	for s := c.scope; s != nil; s = s.parent {
		if p, ok := s.prec[b]; ok {
			return p
		}
	}
	return precNone
}

// checkName validates a user identifier being declared.
func (c *checker) checkName(p pos, name string) {
	switch {
	case strings.HasPrefix(name, "gl_"):
		c.errf(p, name, "reserved built-in name")
	case strings.HasPrefix(name, "webgl_") || strings.HasPrefix(name, "_webgl_"):
		c.errf(p, name, "reserved built-in name")
	case strings.Contains(name, "__"):
		// An error in WebGL (as in ANGLE; shader-with-reserved-words.html
		// requires it), although plain ESSL only reserves such names.
		c.errf(p, name, "identifiers containing two consecutive underscores (__) are reserved as possible future keywords")
	}
}

// declare adds a symbol to the current scope.
func (c *checker) declareVar(v *variable) {
	c.checkName(v.p, v.name)
	if old := c.scope.syms[v.name]; old != nil {
		c.errf(v.p, v.name, "redefinition")
	}
	if c.scope.global && c.version == 300 && builtinNames[v.name] {
		c.errf(v.p, v.name, "redefinition of a built-in function")
	}
	c.nextID++
	v.id = c.nextID
	if v.location == 0 && v.storage != sqVertexIn && v.storage != sqFragOut {
		v.location = -1
	}
	c.scope.syms[v.name] = &symbol{v: v}
	if c.scope.global {
		v.global = true
		c.u.vars = append(c.u.vars, v)
	}
}

// ---- entry ----

func newChecker(toks []ltok, version int, stage stageKind, opts *Options, exts map[string]extBehavior, invAll bool, log *logger) *checker {
	c := &checker{log: log, opts: opts, lim: &opts.Limits, version: version, stage: stage, toks: toks, exts: exts,
		blockNames: map[string]*ifaceBlock{}, fnByName: map[string][]*function{}}
	c.maxIdent = 256
	if opts.WebGL2 {
		c.maxIdent = 1024
	}
	if opts.Limits.MaxIdentifierLength > 0 {
		c.maxIdent = opts.Limits.MaxIdentifierLength
	}
	c.defaultBlk = layoutStd140
	c.u = &unit{version: version, stage: stage, builtinVars: map[string]*variable{}, exts: exts, invariantAll: invAll}
	c.builtin = &scope{syms: map[string]*symbol{}, prec: map[baseType]precision{}}
	c.scope = c.builtin
	c.setupBuiltins()
	c.push()
	c.scope.global = true
	return c
}

func (c *checker) extEnabled(name string) bool {
	b, ok := c.exts[name]
	return ok && b != extDisable
}

func (c *checker) translationUnit() *unit {
	for c.peek().kind != lEOF {
		c.externalDecl()
	}
	// main
	for _, f := range c.fnByName["main"] {
		if f.defined {
			c.u.main = f
		}
	}
	if c.u.main == nil {
		c.errf(c.peek().p, "main", "Missing main()")
	}
	for _, f := range c.u.funcs {
		if f.used && !f.defined {
			c.errf(f.p, f.name, "function is called but not defined")
		}
	}
	return c.u
}

// ---- qualifiers ----

type layoutQual struct {
	location int
	hasLoc   bool
	block    blockLayout
	hasBlock bool
	rowMajor bool
	colMajor bool
	p        pos
}

type quals struct {
	storage   string
	centroid  bool
	interp    interpQual
	invariant bool
	prec      precision
	hasPrec   bool
	layout    *layoutQual
	p         pos
	any       bool
}

func isQualKeyword(s string) bool {
	switch s {
	case "const", "attribute", "varying", "uniform", "in", "out", "inout", "invariant", "centroid",
		"flat", "smooth", "layout", "lowp", "mediump", "highp":
		return true
	}
	return false
}

func (c *checker) parseQuals() quals {
	var q quals
	q.p = c.peek().p
	order := 0 // ES3 order: 1 invariant, 2 interp, 3 storage, 4 precision
	setOrder := func(t *ltok, o int) {
		if c.version == 300 && o < order {
			c.errf(t.p, t.text, "qualifiers in wrong order")
		}
		order = o
	}
	for {
		t := c.peek()
		if t.kind != lKeyword || !isQualKeyword(t.text) {
			return q
		}
		c.next()
		q.any = true
		switch t.text {
		case "invariant":
			if q.invariant {
				c.errf(t.p, t.text, "duplicate qualifier")
			}
			setOrder(t, 1)
			q.invariant = true
		case "flat", "smooth":
			if q.interp != interpNone {
				c.errf(t.p, t.text, "multiple interpolation qualifiers")
			}
			setOrder(t, 2)
			if t.text == "flat" {
				q.interp = interpFlat
			} else {
				q.interp = interpSmooth
			}
		case "layout":
			if q.layout != nil {
				c.errf(t.p, t.text, "multiple layout qualifiers")
			}
			if order > 3 {
				c.errf(t.p, t.text, "qualifiers in wrong order")
			}
			q.layout = c.parseLayout(t.p)
		case "centroid":
			if q.centroid || q.storage != "" {
				c.errf(t.p, t.text, "qualifiers in wrong order")
			}
			setOrder(t, 3)
			q.centroid = true
		case "lowp", "mediump", "highp":
			if q.hasPrec {
				c.errf(t.p, t.text, "multiple precision qualifiers")
			}
			setOrder(t, 4)
			q.hasPrec = true
			q.prec = map[string]precision{"lowp": precLow, "mediump": precMedium, "highp": precHigh}[t.text]
		default: // storage
			if q.storage != "" {
				c.errf(t.p, t.text, "multiple storage qualifiers")
			}
			if q.hasPrec {
				c.errf(t.p, t.text, "qualifiers in wrong order")
			}
			setOrder(t, 3)
			q.storage = t.text
		}
	}
}

func (c *checker) parseLayout(p pos) *layoutQual {
	l := &layoutQual{p: p}
	c.expectP("(")
	for {
		t := c.next()
		if t.kind != lIdent && t.kind != lKeyword {
			c.errf(t.p, t.text, "syntax error")
		}
		switch t.text {
		case "location":
			c.expectP("=")
			n := c.next()
			if n.kind != lInt && n.kind != lUint {
				c.errf(n.p, n.text, "invalid layout qualifier: location requires an integer literal")
			}
			if int32(n.ival) < 0 {
				c.errf(n.p, n.text, "invalid location")
			}
			l.location = int(n.ival)
			l.hasLoc = true
		case "shared", "packed":
			c.errf(t.p, t.text, "%s layout is not supported in WebGL", t.text)
		case "std140":
			l.block, l.hasBlock = layoutStd140, true
		case "row_major":
			l.rowMajor, l.colMajor = true, false
		case "column_major":
			l.colMajor, l.rowMajor = true, false
		default:
			c.errf(t.p, t.text, "invalid layout qualifier")
		}
		if c.acceptP(",") {
			continue
		}
		c.expectP(")")
		return l
	}
}

// ---- types ----

func (c *checker) isTypeStart() bool {
	t := c.peek()
	if t.kind == lKeyword {
		_, ok := typeKeywords[t.text]
		return ok || t.text == "struct"
	}
	return t.kind == lIdent && c.lookupStruct(t.text) != nil
}

// parseTypeSpec parses a type specifier (without qualifiers), including
// an ES3 array suffix.
func (c *checker) parseTypeSpec(allowStructDef bool) (Type, bool) {
	t := c.next()
	var ty Type
	defined := false
	switch {
	case t.kind == lKeyword && t.text == "struct":
		if !allowStructDef {
			c.errf(t.p, "struct", "embedded struct definitions are not allowed")
		}
		ty = c.parseStruct(t.p)
		defined = true
	case t.kind == lKeyword:
		k, ok := typeKeywords[t.text]
		if !ok {
			c.errf(t.p, t.text, "syntax error")
		}
		ty = k
	case t.kind == lIdent:
		st := c.lookupStruct(t.text)
		if st == nil {
			c.errf(t.p, t.text, "undeclared identifier")
		}
		ty = Type{base: tStruct, rows: 1, cols: 1, st: st}
	default:
		c.errf(t.p, t.text, "syntax error")
	}
	if c.isP("[") {
		if c.version < 300 {
			c.errf(c.peek().p, "[", "array type syntax requires ESSL 3.00")
		}
		ty.arr = c.parseArraySize(true)
	}
	return ty, defined
}

// parseArraySize parses "[N]" (or "[]" when unsized is allowed: returns -1).
func (c *checker) parseArraySize(allowUnsized bool) int {
	lb := c.expectP("[")
	if c.isP("]") {
		c.next()
		if !allowUnsized || c.version < 300 {
			c.errf(lb.p, "[", "array size must be specified")
		}
		return -1
	}
	e := c.expression()
	c.expectP("]")
	return c.arraySizeOf(e)
}

func (c *checker) arraySizeOf(e *expr) int {
	if e.cv == nil || !e.t.isScalar() || !e.t.isIntegral() {
		c.errf(e.p, "", "array size must be a constant integer expression")
	}
	v := int32(e.cv[0])
	if e.t.base == tUint && e.cv[0] > 0x7FFFFFFF || v <= 0 {
		c.errf(e.p, "", "array size must be greater than zero")
	}
	if int(v) > c.lim.MaxVariableScalars {
		c.errf(e.p, "", "array size too large")
	}
	return int(v)
}

func (c *checker) parseStruct(p pos) Type {
	name := ""
	np := p
	if c.peek().kind == lIdent {
		t := c.next()
		name, np = t.text, t.p
		c.checkName(np, name)
		if old := c.scope.syms[name]; old != nil {
			c.errf(np, name, "redefinition of struct")
		}
	}
	c.expectP("{")
	st := &structType{name: name, pos: np, depth: 1}
	c.nextID++
	st.id = c.nextID
	names := map[string]bool{}
	for !c.isP("}") {
		q := c.parseQuals()
		if q.storage != "" || q.invariant || q.interp != interpNone || q.centroid || q.layout != nil {
			c.errf(q.p, "", "only precision qualifiers are allowed on struct members")
		}
		ft, _ := c.parseTypeSpec(false)
		if ft.base == tVoid {
			c.errf(q.p, "void", "illegal use of type 'void'")
		}
		for {
			nt := c.next()
			if nt.kind != lIdent {
				c.errf(nt.p, nt.text, "syntax error")
			}
			c.checkName(nt.p, nt.text)
			if names[nt.text] {
				c.errf(nt.p, nt.text, "duplicate field name in structure")
			}
			names[nt.text] = true
			mt := ft
			if c.isP("[") {
				if ft.arr != 0 {
					c.errf(nt.p, nt.text, "cannot declare arrays of arrays")
				}
				mt.arr = c.parseArraySize(false)
			}
			if mt.arr < 0 {
				c.errf(nt.p, nt.text, "array size must be specified")
			}
			prec := q.prec
			c.checkPrecQual(nt.p, q.hasPrec, mt)
			if !q.hasPrec {
				prec = c.typePrec(mt)
			}
			c.requirePrec(nt.p, nt.text, mt, prec)
			if mt.st != nil && mt.st.depth+1 > st.depth {
				st.depth = mt.st.depth + 1
			}
			st.fields = append(st.fields, field{name: nt.text, t: mt, prec: prec})
			if len(st.fields) > 1024 {
				c.errf(nt.p, nt.text, "too many struct fields")
			}
			if c.acceptP(",") {
				continue
			}
			break
		}
		c.expectP(";")
	}
	c.expectP("}")
	if len(st.fields) == 0 {
		c.errf(p, name, "structure has no fields")
	}
	if st.depth > c.lim.MaxStructNesting {
		c.errf(np, name, "Reference of struct type %s exceeds maximum allowed nesting level of %d", name, c.lim.MaxStructNesting)
	}
	ty := Type{base: tStruct, rows: 1, cols: 1, st: st}
	if ty.scalars() > c.lim.MaxVariableScalars {
		c.errf(np, name, "structure too large")
	}
	if name != "" {
		c.scope.syms[name] = &symbol{st: st}
	}
	return ty
}

// typePrec returns the default precision for a type.
func (c *checker) typePrec(t Type) precision {
	switch {
	case t.base == tFloat || t.base == tInt || t.base == tUint || t.base.isSampler():
		return c.defaultPrec(t.base)
	}
	return precNone
}

// checkPrecQual rejects precision qualifiers on types without precision.
func (c *checker) checkPrecQual(p pos, has bool, t Type) {
	if has && !(t.base == tFloat || t.base == tInt || t.base == tUint || t.base.isSampler()) {
		c.errf(p, t.String(), "precision qualifiers can only be used on float, integer and sampler types")
	}
}

// requirePrec reports a missing precision for types that need one.
func (c *checker) requirePrec(p pos, name string, t Type, prec precision) {
	if prec != precNone {
		return
	}
	if t.base == tFloat || t.base == tInt || t.base == tUint || t.base.isSampler() {
		c.errf(p, name, "No precision specified for (%s)", t.elem().String())
	}
}

// ---- external declarations ----

func (c *checker) externalDecl() {
	t := c.peek()
	if t.kind == lPunct && t.text == ";" {
		c.next()
		return
	}
	if t.kind == lKeyword && t.text == "precision" {
		c.precisionStmt()
		return
	}
	if t.kind == lKeyword && t.text == "invariant" && c.peekN(1).kind == lIdent && c.lookupStruct(c.peekN(1).text) == nil {
		c.invariantDecl()
		return
	}
	q := c.parseQuals()
	if q.storage == "uniform" && c.peek().kind == lIdent && c.peekN(1).kind == lPunct && c.peekN(1).text == "{" {
		c.uniformBlock(q)
		return
	}
	if q.layout != nil && c.isP(";") {
		c.next()
		c.defaultLayout(q)
		return
	}
	if !c.isTypeStart() {
		c.syntax()
	}
	ty, defined := c.parseTypeSpec(true)
	if c.isP(",") && c.peekN(1).kind == lIdent {
		c.next()
	}
	if c.isP(";") {
		c.next()
		if !defined && !q.any {
			// "float;" is legal but useless.
			return
		}
		if q.storage != "" && !defined {
			// e.g. "uniform float;"
			return
		}
		return
	}
	nt := c.peek()
	if nt.kind != lIdent {
		c.syntax()
	}
	if c.peekN(1).kind == lPunct && c.peekN(1).text == "(" {
		c.functionDecl(q, ty)
		return
	}
	d := c.varDecls(q, ty, true)
	c.u.globals = append(c.u.globals, d...)
}

func (c *checker) precisionStmt() {
	pt := c.next() // precision
	q := c.next()
	var prec precision
	switch q.text {
	case "lowp":
		prec = precLow
	case "mediump":
		prec = precMedium
	case "highp":
		prec = precHigh
	default:
		c.errf(q.p, q.text, "syntax error")
	}
	tt := c.next()
	ty, ok := typeKeywords[tt.text]
	if !ok || tt.kind != lKeyword {
		c.errf(tt.p, tt.text, "syntax error")
	}
	allowed := ty.isScalar() && (ty.base == tFloat || ty.base == tInt) || ty.base.isSampler()
	if c.version == 100 && ty.base.isSampler() && ty.base != tSampler2D && ty.base != tSamplerCube {
		allowed = false
	}
	if !allowed {
		c.errf(tt.p, tt.text, "illegal type argument for default precision qualifier")
	}
	if c.isP("[") {
		c.syntax()
	}
	c.expectP(";")
	_ = pt
	if c.scope.prec == nil {
		c.scope.prec = map[baseType]precision{}
	}
	c.scope.prec[ty.base] = prec
}

func (c *checker) invariantDecl() {
	it := c.next()
	if !c.scope.global {
		c.errf(it.p, "invariant", "invariant declaration must be at global scope")
	}
	for {
		nt := c.next()
		if nt.kind != lIdent {
			c.errf(nt.p, nt.text, "syntax error")
		}
		sym := c.lookup(nt.text)
		if sym == nil || sym.v == nil {
			c.errf(nt.p, nt.text, "undeclared identifier")
		}
		v := sym.v
		ok := false
		switch v.storage {
		case sqVaryingOut:
			ok = true
		case sqVaryingIn:
			ok = c.version == 100
		case sqBuiltinOut:
			ok = v.builtin == sir.Position || v.builtin == sir.PointSize || (c.version == 100 && (v.builtin == sir.FragColor || v.builtin == sir.FragData))
		case sqBuiltinIn:
			ok = c.version == 100 && (v.builtin == sir.FragCoord || v.builtin == sir.PointCoord)
		}
		if !ok {
			c.errf(nt.p, nt.text, "can only use invariant on variables output from a shader")
		}
		if v.used && v.global && v.builtin == sir.NotBuiltin {
			c.errf(nt.p, nt.text, "invariant declaration must precede use")
		}
		v.invariant = true
		if c.acceptP(",") {
			continue
		}
		break
	}
	c.expectP(";")
}

func (c *checker) defaultLayout(q quals) {
	l := q.layout
	if q.storage != "uniform" || l.hasLoc || c.version < 300 {
		if q.storage == "in" || q.storage == "out" {
			c.errf(l.p, "layout", "invalid layout qualifier on a default declaration")
		}
		c.errf(l.p, "layout", "invalid layout qualifier")
	}
	if q.prec != precNone || q.invariant || q.interp != interpNone || q.centroid {
		c.errf(l.p, "layout", "invalid qualifiers on default layout declaration")
	}
	if l.hasBlock {
		c.defaultBlk = l.block
	}
	if l.rowMajor {
		c.defaultRM = true
	}
	if l.colMajor {
		c.defaultRM = false
	}
}

// storageFor maps qualifiers to a storage class for a declaration.
func (c *checker) storageFor(q quals, global bool, p pos) storageQual {
	if q.layout != nil && c.version < 300 {
		c.errf(p, "layout", "syntax error")
	}
	switch q.storage {
	case "":
		if q.invariant || q.interp != interpNone || q.centroid {
			c.errf(p, "", "interpolation/invariant qualifiers require a storage qualifier")
		}
		if global {
			return sqGlobal
		}
		return sqLocal
	case "const":
		return sqConst
	}
	if !global {
		c.errf(p, q.storage, "only const is allowed as a storage qualifier for local variables")
	}
	switch q.storage {
	case "uniform":
		return sqUniform
	case "attribute":
		if c.stage != stVertex {
			c.errf(p, "attribute", "supported in vertex shaders only")
		}
		return sqVertexIn
	case "varying":
		if c.stage == stVertex {
			return sqVaryingOut
		}
		return sqVaryingIn
	case "in":
		if c.version < 300 {
			c.errf(p, "in", "storage qualifier supported in ESSL 3.00 only")
		}
		if c.stage == stVertex {
			return sqVertexIn
		}
		return sqVaryingIn
	case "out":
		if c.version < 300 {
			c.errf(p, "out", "storage qualifier supported in ESSL 3.00 only")
		}
		if c.stage == stVertex {
			return sqVaryingOut
		}
		return sqFragOut
	}
	c.errf(p, q.storage, "invalid storage qualifier")
	return sqLocal
}

// varDecls parses the declarator list after a type specifier.
func (c *checker) varDecls(q quals, base Type, global bool) []*declInit {
	sq := c.storageFor(q, global, q.p)
	var out []*declInit
	for {
		nt := c.next()
		if nt.kind != lIdent {
			c.errf(nt.p, nt.text, "syntax error")
		}
		t := base
		if c.isP("[") {
			if base.arr != 0 {
				c.errf(nt.p, nt.text, "cannot declare arrays of arrays")
			}
			t.arr = c.parseArraySize(true)
		}
		v := &variable{name: nt.text, t: t, storage: sq, p: nt.p, location: -1, invariant: q.invariant, interp: q.interp, centroid: q.centroid}
		v.prec = q.prec
		c.checkPrecQual(nt.p, q.hasPrec, t)
		if !q.hasPrec {
			v.prec = c.typePrec(t)
		}
		var init *expr
		if c.isP("=") {
			eq := c.next()
			if sq != sqLocal && sq != sqGlobal && sq != sqConst {
				c.errf(eq.p, nt.text, "cannot initialize this type of qualifier")
			}
			// The variable is not in scope in its own initializer.
			init = c.assignment()
			if t.arr < 0 {
				if !init.t.isArray() || init.t.arr <= 0 {
					c.errf(eq.p, nt.text, "cannot initialize an unsized array with a non-array")
				}
				t.arr = init.t.arr
				v.t = t
			}
		}
		if v.t.arr < 0 {
			c.errf(nt.p, nt.text, "unsized array declarations require an initializer")
		}
		c.checkDeclType(v, q, global)
		if init != nil {
			c.checkInit(v, init)
		} else if sq == sqConst {
			c.errf(nt.p, nt.text, "variables with qualifier 'const' must be initialized")
		}
		if q.layout != nil {
			c.applyVarLayout(v, q.layout)
		}
		c.declareVar(v)
		out = append(out, &declInit{v: v, init: init})
		if c.acceptP(",") {
			continue
		}
		c.expectP(";")
		return out
	}
}

func (c *checker) applyVarLayout(v *variable, l *layoutQual) {
	if l.hasBlock || l.rowMajor || l.colMajor {
		c.errf(l.p, "layout", "invalid layout qualifier: only valid on uniform blocks")
	}
	if l.hasLoc {
		if v.storage != sqVertexIn && v.storage != sqFragOut {
			c.errf(l.p, "location", "invalid layout qualifier: location only valid on vertex inputs and fragment outputs")
		}
		v.location = l.location
	}
}

// checkDeclType enforces type rules per storage class.
func (c *checker) checkDeclType(v *variable, q quals, global bool) {
	t := v.t
	p := v.p
	if t.base == tVoid {
		c.errf(p, v.name, "illegal use of type 'void'")
	}
	if t.scalars() > c.lim.MaxVariableScalars {
		c.errf(p, v.name, "variable too large")
	}
	if t.containsSampler() && v.storage != sqUniform {
		c.errf(p, v.name, "samplers must be uniform")
	}
	c.requirePrec(p, v.name, t, v.prec)
	if q.invariant && c.version == 300 && v.storage != sqVaryingOut {
		if !(v.storage == sqFragOut) {
			c.errf(p, "invariant", "can only use invariant on variables output from a shader")
		}
	}
	if (q.interp != interpNone || q.centroid) && v.storage != sqVaryingOut && v.storage != sqVaryingIn {
		c.errf(p, v.name, "interpolation qualifiers are only allowed on shader inputs and outputs between stages")
	}
	switch v.storage {
	case sqVertexIn:
		if c.version == 100 {
			if !(t.base == tFloat) || t.isArray() || t.st != nil {
				c.errf(p, v.name, "cannot be bool, int, struct or array: attribute")
			}
		} else {
			if t.base == tBool || t.isArray() || t.st != nil || t.base.isSampler() {
				c.errf(p, v.name, "vertex input cannot be a bool, array or struct")
			}
		}
	case sqVaryingOut, sqVaryingIn:
		if c.version == 100 {
			if t.base != tFloat || t.st != nil {
				c.errf(p, v.name, "varying can only be float, vec or mat (or arrays of them)")
			}
		} else {
			if t.containsBool() || t.base.isSampler() {
				c.errf(p, v.name, "shader inputs/outputs cannot be bool or opaque")
			}
			if t.st != nil {
				if t.isArray() {
					c.errf(p, v.name, "cannot be an array of structures")
				}
				for _, f := range t.st.fields {
					if f.t.isArray() || f.t.st != nil {
						c.errf(p, v.name, "structures used as shader inputs/outputs cannot contain arrays or structures")
					}
				}
			}
			if v.storage == sqVaryingIn && t.containsIntegral() && q.interp != interpFlat {
				c.errf(p, v.name, "must use 'flat' interpolation here")
			}
			if v.storage == sqVaryingOut && t.containsIntegral() && q.interp != interpFlat {
				c.errf(p, v.name, "must use 'flat' interpolation here")
			}
		}
	case sqFragOut:
		if t.base == tBool || t.st != nil || t.isMatrix() || t.cols > 1 || t.base.isSampler() {
			c.errf(p, v.name, "fragment shader output cannot be a bool, matrix or struct")
		}
	case sqUniform:
		// any type
	case sqLocal, sqGlobal, sqConst:
		if c.version == 100 && v.storage == sqConst && t.isArray() {
			c.errf(p, v.name, "arrays may not be declared constant since they cannot be initialized")
		}
	}
}

// checkInit checks an initializer.
func (c *checker) checkInit(v *variable, init *expr) {
	if !init.t.equal(v.t) {
		c.errf(init.p, "=", "cannot convert from '%s' to '%s'", init.t, v.t)
	}
	if c.version == 100 && v.t.isArray() {
		c.errf(init.p, "=", "arrays cannot be initialized in ESSL 1.00")
	}
	if v.t.containsSampler() {
		c.errf(init.p, "=", "samplers cannot be initialized")
	}
	if v.storage == sqConst {
		if init.cv == nil {
			c.errf(init.p, "=", "assigning non-constant to 'const %s'", v.t)
		}
		v.cv = init.cv
	} else if v.storage == sqGlobal && init.cv == nil {
		if c.version == 300 {
			c.errf(init.p, "=", "global variable initializers must be constant expressions")
		}
		c.checkES1GlobalInit(init)
	}
}

// checkES1GlobalInit: ESSL 1.00 global initializers must be constant
// expressions; WebGL implementations accept initializers built from other
// globals, uniforms and constants as long as they do not call functions
// with side effects. We accept expressions without user function calls,
// texture calls or assignments.
func (c *checker) checkES1GlobalInit(e *expr) {
	if e.cv != nil {
		return
	}
	switch e.kind {
	case eCall, eAssign:
		c.errf(e.p, "=", "global variable initializers must be constant expressions")
	case eUnary:
		if e.op == "++" || e.op == "--" || e.op == "post++" || e.op == "post--" {
			c.errf(e.p, "=", "global variable initializers must be constant expressions")
		}
	case eBuiltin:
		if e.bi.tex {
			c.errf(e.p, "=", "global variable initializers must be constant expressions")
		}
	case eVar:
		if e.v.storage == sqVaryingIn || e.v.storage == sqVertexIn || e.v.storage == sqBuiltinIn || e.v.storage == sqBuiltinOut || e.v.storage == sqVaryingOut {
			c.errf(e.p, "=", "global variable initializers must be constant expressions")
		}
	}
	for _, a := range e.args {
		c.checkES1GlobalInit(a)
	}
}

// ---- uniform blocks ----

func (c *checker) uniformBlock(q quals) {
	nt := c.next()
	if c.version < 300 {
		c.errf(nt.p, nt.text, "interface blocks require ESSL 3.00")
	}
	if q.interp != interpNone || q.invariant || q.centroid || q.hasPrec {
		c.errf(nt.p, nt.text, "invalid qualifiers on uniform block")
	}
	c.checkName(nt.p, nt.text)
	if c.blockNames[nt.text] != nil {
		c.errf(nt.p, nt.text, "redefinition of interface block")
	}
	if sym := c.scope.syms[nt.text]; sym != nil {
		c.errf(nt.p, nt.text, "redefinition")
	}
	b := &ifaceBlock{name: nt.text, p: nt.p, layout: c.defaultBlk}
	rm := c.defaultRM
	if q.layout != nil {
		if q.layout.hasLoc {
			c.errf(q.layout.p, "location", "invalid layout qualifier on uniform block")
		}
		if q.layout.hasBlock {
			b.layout = q.layout.block
		}
		if q.layout.rowMajor {
			rm = true
		}
		if q.layout.colMajor {
			rm = false
		}
	}
	c.expectP("{")
	names := map[string]bool{}
	for !c.isP("}") {
		mq := c.parseQuals()
		if mq.storage != "" && mq.storage != "uniform" || mq.invariant || mq.interp != interpNone || mq.centroid {
			c.errf(mq.p, "", "invalid qualifier on interface block member")
		}
		mrm := rm
		if mq.layout != nil {
			if mq.layout.hasLoc || mq.layout.hasBlock {
				c.errf(mq.layout.p, "layout", "invalid layout qualifier on interface block member")
			}
			if mq.layout.rowMajor {
				mrm = true
			}
			if mq.layout.colMajor {
				mrm = false
			}
		}
		ft, _ := c.parseTypeSpec(false)
		if ft.base == tVoid || ft.containsSampler() {
			c.errf(mq.p, ft.String(), "invalid type for an interface block member")
		}
		for {
			mt := c.next()
			if mt.kind != lIdent {
				c.errf(mt.p, mt.text, "syntax error")
			}
			c.checkName(mt.p, mt.text)
			if names[mt.text] {
				c.errf(mt.p, mt.text, "duplicate field name")
			}
			names[mt.text] = true
			t := ft
			if c.isP("[") {
				if ft.arr != 0 {
					c.errf(mt.p, mt.text, "cannot declare arrays of arrays")
				}
				t.arr = c.parseArraySize(false)
			}
			prec := mq.prec
			c.checkPrecQual(mt.p, mq.hasPrec, t)
			if !mq.hasPrec {
				prec = c.typePrec(t)
			}
			c.requirePrec(mt.p, mt.text, t, prec)
			b.members = append(b.members, field{name: mt.text, t: t, prec: prec, rowMajor: mrm})
			if len(b.members) > 1024 {
				c.errf(mt.p, mt.text, "too many block members")
			}
			if c.acceptP(",") {
				continue
			}
			break
		}
		c.expectP(";")
	}
	c.expectP("}")
	if len(b.members) == 0 {
		c.errf(nt.p, nt.text, "interface block has no members")
	}
	total := 0
	for _, m := range b.members {
		total += m.t.scalars()
		if total > c.lim.MaxVariableScalars {
			c.errf(nt.p, nt.text, "interface block too large")
		}
	}
	// Check the std140 size here, before the linker expands anything.
	if _, size := blockMemberOffsets(b); size > c.lim.MaxUniformBlockSize {
		c.errf(nt.p, nt.text, "uniform block is larger than MAX_UNIFORM_BLOCK_SIZE (%d > %d)", size, c.lim.MaxUniformBlockSize)
	}
	b.memUsed = make([]bool, len(b.members))
	if c.peek().kind == lIdent {
		it := c.next()
		b.inst = it.text
		t := Type{base: tBlock, rows: 1, cols: 1, blk: b}
		if c.isP("[") {
			t.arr = c.parseArraySize(false)
			b.arr = t.arr
			max := c.lim.MaxVertexUniformBlocks
			if c.stage == stFragment {
				max = c.lim.MaxFragmentUniformBlocks
			}
			if b.arr > max {
				c.errf(it.p, it.text, "uniform block array larger than the number of uniform blocks allowed (%d)", max)
			}
		}
		v := &variable{name: it.text, t: t, storage: sqUniform, p: it.p, block: b, blockMem: -1, location: -1}
		b.v = v
		c.declareVar(v)
	} else {
		for i, m := range b.members {
			if c.scope.syms[m.name] != nil {
				c.errf(nt.p, m.name, "redefinition")
			}
			v := &variable{name: m.name, t: m.t, prec: m.prec, storage: sqUniform, p: nt.p, block: b, blockMem: i, location: -1}
			c.declareVar(v)
		}
	}
	c.expectP(";")
	c.blockNames[b.name] = b
	c.u.blocks = append(c.u.blocks, b)
	if len(c.u.blocks) > 256 {
		c.errf(nt.p, nt.text, "too many uniform blocks")
	}
}

// ---- functions ----

func (c *checker) functionDecl(q quals, ret Type) {
	nt := c.next()
	name := nt.text
	if q.storage != "" || q.invariant || q.interp != interpNone || q.centroid || q.layout != nil {
		c.errf(nt.p, name, "no qualifiers allowed for function return")
	}
	if ret.st != nil && false {
		// struct definitions in return types are allowed
	}
	c.checkName(nt.p, name)
	if ret.containsSampler() {
		c.errf(nt.p, name, "function return type cannot be or contain a sampler")
	}
	if c.version == 100 && ret.isArray() {
		c.errf(nt.p, name, "function cannot return an array in ESSL 1.00")
	}
	if ret.scalars() > c.lim.MaxVariableScalars {
		c.errf(nt.p, name, "function return type too large")
	}
	retPrec := q.prec
	c.checkPrecQual(nt.p, q.hasPrec, ret)
	if !q.hasPrec {
		retPrec = c.typePrec(ret)
	}
	if ret.base != tVoid {
		c.requirePrec(nt.p, name, ret, retPrec)
	}
	if c.version == 300 && builtinNames[name] {
		c.errf(nt.p, name, "Name of a built-in function cannot be redeclared as function")
	}
	if sym := c.scope.syms[name]; sym != nil && sym.fns == nil {
		c.errf(nt.p, name, "redefinition: a non-function symbol with this name exists")
	}
	f := &function{name: name, ret: ret, retPrec: retPrec, p: nt.p}
	c.expectP("(")
	if c.isK("void") && c.peekN(1).kind == lPunct && c.peekN(1).text == ")" {
		c.next()
	}
	if !c.isP(")") {
		for {
			f.params = append(f.params, c.parameter())
			if len(f.params) > c.lim.MaxFunctionParameters {
				c.errf(nt.p, name, "Function has too many parameters")
			}
			if c.acceptP(",") {
				continue
			}
			break
		}
	}
	c.expectP(")")
	var sig strings.Builder
	sig.WriteString(name + "(")
	for _, p := range f.params {
		sig.WriteString(p.t.mangle() + ";")
	}
	f.mangled = sig.String()
	if name == "main" {
		if len(f.params) != 0 || !ret.isVoid() {
			c.errf(nt.p, name, "main function cannot return a value or have parameters")
		}
	}
	if c.version == 100 {
		if bis := c.lookupBuiltinFn(name); bis != nil {
			for _, bi := range bis {
				if bi.mangled() == f.mangled {
					c.errf(nt.p, name, "redefinition of a built-in function is not allowed")
				}
			}
		}
	}
	// Match earlier declarations.
	var prev *function
	for _, g := range c.fnByName[name] {
		if g.mangled == f.mangled {
			prev = g
		}
	}
	if prev != nil {
		if !prev.ret.equal(f.ret) {
			c.errf(nt.p, name, "function return types do not match between declarations")
		}
		for i := range f.params {
			if prev.params[i].storage != f.params[i].storage || prev.params[i].constParm != f.params[i].constParm {
				c.errf(nt.p, name, "function parameter qualifiers do not match between declarations")
			}
		}
	}
	if c.isP(";") {
		c.next()
		if prev == nil {
			c.addFunction(f)
		}
		return
	}
	if prev != nil {
		if prev.defined {
			c.errf(nt.p, name, "function already has a body")
		}
		// Reuse the prototype object so earlier calls bind to the body.
		prev.params = f.params
		prev.retPrec = f.retPrec
		prev.p = f.p
		f = prev
	} else {
		c.addFunction(f)
	}
	f.defined = true
	if !c.isP("{") {
		c.syntax()
	}
	// Body: parameters and body share one scope.
	c.push()
	for _, p := range f.params {
		if p.name != "" {
			c.declareVar(p)
		}
	}
	c.curFn = f
	lb := c.next()
	body := &stmt{kind: sBlock, p: lb.p}
	c.stmtDepth = 1
	for !c.isP("}") {
		if c.peek().kind == lEOF {
			c.syntax()
		}
		body.body = append(body.body, c.statement())
	}
	c.next()
	c.curFn = nil
	c.pop()
	f.body = body
}

func (c *checker) addFunction(f *function) {
	c.nextID++
	f.id = c.nextID
	c.fnByName[f.name] = append(c.fnByName[f.name], f)
	if sym := c.scope.syms[f.name]; sym != nil {
		sym.fns = append(sym.fns, f)
	} else {
		c.scope.syms[f.name] = &symbol{fns: []*function{f}}
	}
	c.u.funcs = append(c.u.funcs, f)
	if len(c.u.funcs) > 4096 {
		c.errf(f.p, f.name, "too many functions")
	}
}

func (c *checker) parameter() *variable {
	p := c.peek().p
	isConst := false
	qual := ""
	for {
		t := c.peek()
		if t.kind != lKeyword {
			break
		}
		if t.text == "const" {
			if isConst || qual != "" {
				c.errf(t.p, t.text, "qualifiers in wrong order")
			}
			isConst = true
			c.next()
			continue
		}
		if t.text == "in" || t.text == "out" || t.text == "inout" {
			if qual != "" {
				c.errf(t.p, t.text, "multiple parameter qualifiers")
			}
			qual = t.text
			c.next()
			continue
		}
		break
	}
	var prec precision
	hasPrec := false
	if t := c.peek(); t.kind == lKeyword && (t.text == "lowp" || t.text == "mediump" || t.text == "highp") {
		prec = map[string]precision{"lowp": precLow, "mediump": precMedium, "highp": precHigh}[t.text]
		hasPrec = true
		c.next()
	}
	if t := c.peek(); t.kind == lKeyword && isQualKeyword(t.text) {
		c.errf(t.p, t.text, "invalid qualifier on a function parameter")
	}
	if !c.isTypeStart() {
		c.syntax()
	}
	if c.isK("struct") {
		c.errf(c.peek().p, "struct", "struct definitions are not allowed in function parameters")
	}
	ty, _ := c.parseTypeSpec(false)
	name := ""
	np := p
	if c.peek().kind == lIdent {
		t := c.next()
		name, np = t.text, t.p
		if c.isP("[") {
			if ty.arr != 0 {
				c.errf(np, name, "cannot declare arrays of arrays")
			}
			ty.arr = c.parseArraySize(false)
		}
	}
	if ty.base == tVoid {
		c.errf(np, name, "illegal use of type 'void'")
	}
	c.checkPrecQual(np, hasPrec, ty)
	if !hasPrec {
		prec = c.typePrec(ty)
	}
	c.requirePrec(np, name, ty, prec)
	v := &variable{name: name, t: ty, prec: prec, p: np, location: -1, constParm: isConst}
	switch qual {
	case "", "in":
		v.storage = sqParamIn
	case "out":
		v.storage = sqParamOut
	case "inout":
		v.storage = sqParamInOut
	}
	if isConst && v.storage != sqParamIn {
		c.errf(np, name, "const qualifier cannot be used with out or inout")
	}
	if ty.containsSampler() && v.storage != sqParamIn {
		c.errf(np, name, "samplers cannot be output parameters")
	}
	if ty.scalars() > c.lim.MaxVariableScalars {
		c.errf(np, name, "parameter too large")
	}
	return v
}

// ---- statements ----

func (c *checker) enterStmt(p pos) {
	c.stmtDepth++
	if c.stmtDepth > c.lim.MaxStatementDepth {
		c.errf(p, "", "statement nesting too deep")
	}
}

func (c *checker) statement() *stmt {
	t := c.peek()
	c.enterStmt(t.p)
	defer func() { c.stmtDepth-- }()
	if t.kind == lPunct {
		switch t.text {
		case "{":
			return c.compound(true)
		case ";":
			c.next()
			return &stmt{kind: sEmpty, p: t.p}
		}
	}
	if t.kind == lKeyword {
		switch t.text {
		case "if":
			return c.ifStmt()
		case "for":
			return c.forStmt()
		case "while":
			return c.whileStmt()
		case "do":
			return c.doStmt()
		case "switch":
			return c.switchStmt()
		case "case", "default":
			return c.caseLabel()
		case "break":
			c.next()
			c.expectP(";")
			if c.loopDepth == 0 && len(c.switchDeps) == 0 {
				c.errf(t.p, "break", "break statement only allowed in loops and switch statements")
			}
			return &stmt{kind: sBreak, p: t.p}
		case "continue":
			c.next()
			c.expectP(";")
			if c.loopDepth == 0 {
				c.errf(t.p, "continue", "continue statement only allowed in loops")
			}
			return &stmt{kind: sContinue, p: t.p}
		case "discard":
			c.next()
			c.expectP(";")
			if c.stage != stFragment {
				c.errf(t.p, "discard", "discard supported in fragment shaders only")
			}
			c.u.usesDiscard = true
			return &stmt{kind: sDiscard, p: t.p}
		case "return":
			return c.returnStmt()
		case "precision":
			c.precisionStmt()
			return &stmt{kind: sEmpty, p: t.p}
		case "invariant":
			c.errf(t.p, "invariant", "invariant declaration must be at global scope")
		}
	}
	if c.isDeclStart() {
		return c.localDecl()
	}
	e := c.expression()
	c.expectP(";")
	return &stmt{kind: sExpr, p: t.p, e: e}
}

// isDeclStart decides between a declaration and an expression statement.
func (c *checker) isDeclStart() bool {
	t := c.peek()
	if t.kind == lKeyword {
		if isQualKeyword(t.text) || t.text == "struct" {
			return true
		}
		if _, ok := typeKeywords[t.text]; !ok {
			return false
		}
	} else if t.kind != lIdent || c.lookupStruct(t.text) == nil {
		return false
	} else if sym := c.lookup(t.text); sym == nil || sym.st == nil {
		return false
	}
	j := 1
	if n := c.peekN(j); n.kind == lPunct && n.text == "[" {
		depth := 0
		for k := c.i + 1; k < len(c.toks); k++ {
			tk := c.toks[k]
			if tk.kind == lPunct && tk.text == "[" {
				depth++
			} else if tk.kind == lPunct && tk.text == "]" {
				depth--
				if depth == 0 {
					j = k - c.i + 1
					break
				}
			} else if tk.kind == lEOF {
				return false
			}
		}
	}
	n := c.peekN(j)
	return n.kind == lIdent || (n.kind == lPunct && (n.text == ";" || (n.text == "," && c.peekN(j+1).kind == lIdent)))
}

func (c *checker) localDecl() *stmt {
	p := c.peek().p
	q := c.parseQuals()
	if !c.isTypeStart() {
		c.syntax()
	}
	ty, _ := c.parseTypeSpec(true)
	if c.isP(";") {
		c.next()
		return &stmt{kind: sEmpty, p: p}
	}
	if c.isP(",") && c.peekN(1).kind == lIdent {
		c.next()
	}
	if c.peekN(1).kind == lPunct && c.peekN(1).text == "(" {
		c.errf(c.peek().p, c.peek().text, "function declarations must be at global scope")
	}
	d := c.varDecls(q, ty, false)
	return &stmt{kind: sDecl, p: p, decls: d}
}

func (c *checker) compound(newScope bool) *stmt {
	lb := c.expectP("{")
	s := &stmt{kind: sBlock, p: lb.p, scope: newScope}
	if newScope {
		c.push()
	}
	for !c.isP("}") {
		if c.peek().kind == lEOF {
			c.syntax()
		}
		s.body = append(s.body, c.statement())
	}
	c.next()
	if newScope {
		c.pop()
	}
	return s
}

// scopedStatement parses a statement in its own scope (if/else/do bodies).
func (c *checker) scopedStatement() *stmt {
	c.push()
	s := c.statement()
	c.pop()
	return s
}

// noScopeStatement parses a loop body: a compound body shares the scope
// of the loop header (ANGLE's statement_no_new_scope).
func (c *checker) noScopeStatement() *stmt {
	if c.isP("{") {
		c.enterStmt(c.peek().p)
		s := c.compound(false)
		c.stmtDepth--
		return s
	}
	return c.statement()
}

func (c *checker) condition() *expr {
	e := c.expression()
	if !e.t.equal(tyBool) {
		c.errf(e.p, "", "boolean expression expected")
	}
	return e
}

func (c *checker) ifStmt() *stmt {
	t := c.next()
	c.expectP("(")
	cond := c.condition()
	c.expectP(")")
	s := &stmt{kind: sIf, p: t.p, e: cond}
	s.then = c.scopedStatement()
	if c.isK("else") {
		c.next()
		s.els = c.scopedStatement()
	}
	return s
}

// condDecl parses "type name = init" in a loop condition.
func (c *checker) loopCondition() (*expr, *declInit) {
	if c.isDeclStart() {
		p := c.peek().p
		q := c.parseQuals()
		if q.any {
			c.errf(p, "", "invalid qualifier in condition")
		}
		ty, _ := c.parseTypeSpec(false)
		nt := c.next()
		if nt.kind != lIdent {
			c.errf(nt.p, nt.text, "syntax error")
		}
		c.expectP("=")
		init := c.assignment()
		if !ty.equal(tyBool) || !init.t.equal(tyBool) {
			c.errf(nt.p, nt.text, "boolean expression expected")
		}
		v := &variable{name: nt.text, t: ty, storage: sqLocal, p: nt.p, location: -1}
		c.declareVar(v)
		ref := &expr{kind: eVar, t: ty, v: v, p: nt.p, depth: 1}
		v.used = true
		return ref, &declInit{v: v, init: init}
	}
	return c.condition(), nil
}

func (c *checker) forStmt() *stmt {
	t := c.next()
	c.expectP("(")
	c.push()
	s := &stmt{kind: sFor, p: t.p}
	// init
	if c.isP(";") {
		c.next()
		s.init = &stmt{kind: sEmpty, p: t.p}
	} else if c.isDeclStart() {
		s.init = c.localDecl()
	} else {
		e := c.expression()
		c.expectP(";")
		s.init = &stmt{kind: sExpr, p: e.p, e: e}
	}
	if !c.isP(";") {
		s.e, s.cdecl = c.loopCondition()
	}
	c.expectP(";")
	if !c.isP(")") {
		s.inc = c.expression()
	}
	c.expectP(")")
	c.loopDepth++
	s.then = c.noScopeStatement()
	c.loopDepth--
	c.pop()
	return s
}

func (c *checker) whileStmt() *stmt {
	t := c.next()
	if c.version == 100 {
		c.errf(t.p, "while", "This type of loop is not allowed")
	}
	c.expectP("(")
	c.push()
	s := &stmt{kind: sWhile, p: t.p}
	s.e, s.cdecl = c.loopCondition()
	c.expectP(")")
	c.loopDepth++
	s.then = c.noScopeStatement()
	c.loopDepth--
	c.pop()
	return s
}

func (c *checker) doStmt() *stmt {
	t := c.next()
	if c.version == 100 {
		c.errf(t.p, "do", "This type of loop is not allowed")
	}
	s := &stmt{kind: sDo, p: t.p}
	c.loopDepth++
	s.then = c.scopedStatement()
	c.loopDepth--
	if !c.isK("while") {
		c.syntax()
	}
	c.next()
	c.expectP("(")
	s.e = c.condition()
	c.expectP(")")
	c.expectP(";")
	return s
}

func (c *checker) switchStmt() *stmt {
	t := c.next()
	c.expectP("(")
	sel := c.expression()
	c.expectP(")")
	if !(sel.t.equal(tyInt) || sel.t.equal(tyUint)) {
		c.errf(sel.p, "switch", "init-expression in a switch statement must be a scalar integer")
	}
	sc := &switchCtx{selType: sel.t, labels: map[uint32]bool{}, loop: c.loopDepth}
	c.switchDeps = append(c.switchDeps, sc)
	lb := c.expectP("{")
	c.enterStmt(lb.p)
	c.push()
	s := &stmt{kind: sSwitch, p: t.p, e: sel}
	for !c.isP("}") {
		if c.peek().kind == lEOF {
			c.syntax()
		}
		var st *stmt
		if c.isK("case") || c.isK("default") {
			st = c.caseLabelIn(sc)
		} else {
			st = c.statement()
		}
		if len(s.body) == 0 && st.kind != sCase && st.kind != sDefault {
			c.errf(st.p, "switch", "statement before the first label")
		}
		s.body = append(s.body, st)
	}
	c.next()
	c.pop()
	c.stmtDepth--
	c.switchDeps = c.switchDeps[:len(c.switchDeps)-1]
	if n := len(s.body); n > 0 && (s.body[n-1].kind == sCase || s.body[n-1].kind == sDefault) {
		c.errf(s.body[n-1].p, "switch", "label at the end of a switch statement: a statement must follow the last label")
	}
	return s
}

func (c *checker) caseLabel() *stmt {
	t := c.peek()
	c.errf(t.p, t.text, "case labels need to be inside switch statements")
	return nil
}

func (c *checker) caseLabelIn(sc *switchCtx) *stmt {
	t := c.next()
	if t.text == "default" {
		c.expectP(":")
		if sc.sawDef {
			c.errf(t.p, "default", "duplicate default label")
		}
		sc.sawDef = true
		return &stmt{kind: sDefault, p: t.p}
	}
	e := c.expression()
	c.expectP(":")
	if e.cv == nil || !e.t.isScalar() || !e.t.isIntegral() {
		c.errf(e.p, "case", "case label must be a constant integer expression")
	}
	if !e.t.equal(sc.selType) {
		c.errf(e.p, "case", "case label type does not match the switch init-expression type")
	}
	if sc.labels[e.cv[0]] {
		c.errf(e.p, "case", "duplicate case label")
	}
	sc.labels[e.cv[0]] = true
	if len(sc.labels) > 4096 {
		c.errf(e.p, "case", "too many case labels")
	}
	return &stmt{kind: sCase, p: t.p, e: e}
}

func (c *checker) returnStmt() *stmt {
	t := c.next()
	s := &stmt{kind: sReturn, p: t.p}
	f := c.curFn
	if c.isP(";") {
		c.next()
		if !f.ret.isVoid() {
			c.errf(t.p, "return", "non-void function must return a value")
		}
		return s
	}
	e := c.expression()
	c.expectP(";")
	if f.ret.isVoid() {
		c.errf(t.p, "return", "void function cannot return a value")
	}
	if !e.t.equal(f.ret) {
		c.errf(t.p, "return", "function return is not matching type")
	}
	s.e = e
	return s
}

// itoa for messages.
func itoa(n int) string { return strconv.Itoa(n) }
