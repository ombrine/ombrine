package glsl

import "browser/webgl/sir"

// ---- variables ----

type storageQual uint8

const (
	sqLocal          storageQual = iota // local variable (function scope)
	sqGlobal                            // plain global
	sqConst                             // const (local or global)
	sqUniform                           // default-block uniform or block member
	sqVertexIn                          // attribute (ES1) / vertex in (ES3)
	sqVaryingOut                        // varying in vertex shader (ES1) / vertex out (ES3)
	sqVaryingIn                         // varying in fragment shader (ES1) / fragment in (ES3)
	sqFragOut                           // fragment out (ES3)
	sqParamIn                           // function parameter (in or const in)
	sqParamOut                          // out parameter
	sqParamInOut                        // inout parameter
	sqBuiltinIn                         // built-in input (read-only)
	sqBuiltinOut                        // built-in output
	sqBuiltinConst                      // gl_MaxXxx
	sqBuiltinUniform                    // gl_DepthRange
)

type interpQual uint8

const (
	interpNone interpQual = iota
	interpSmooth
	interpFlat
)

// variable is a declared variable (or parameter).
type variable struct {
	name      string
	t         Type
	prec      precision
	storage   storageQual
	constParm bool // "const in" parameter
	interp    interpQual
	centroid  bool
	invariant bool
	location  int      // layout(location); -1 if none
	cv        []uint32 // value of a const variable with a constant initializer
	builtin   sir.Builtin
	builtinID int         // for builtin constants/uniforms
	block     *ifaceBlock // uniform block member (instance-less) or block instance
	blockMem  int         // member index when declared without instance name
	p         pos
	id        int
	used      bool // statically used (set during checking)
	written   bool
	active    bool // statically used in code reachable from main
	dynIndex  bool // an array dimension is indexed with a non-constant index
	loopIndex bool // ES 1.00 for-loop index
	global    bool
}

func (v *variable) isGlobal() bool { return v.global }

// ifaceBlock is a uniform block.
type ifaceBlock struct {
	name    string // block name
	inst    string // instance name ("" if none)
	arr     int    // instance array size (0 none)
	members []field
	layout  blockLayout
	p       pos
	used    bool
	memUsed []bool
	v       *variable // instance variable (nil without instance name)
}

type blockLayout uint8

const (
	layoutShared blockLayout = iota
	layoutPacked
	layoutStd140
)

// ---- expressions ----

type exprKind uint8

const (
	eConst exprKind = iota
	eVar
	eBinary
	eUnary
	eAssign
	eIndex
	eField
	eSwizzle
	eCall
	eBuiltin
	eConstruct
	eTernary
	eComma
)

type expr struct {
	kind  exprKind
	op    string
	t     Type
	prec  precision
	args  []*expr
	v     *variable
	fn    *function
	bi    *builtinFn
	field int
	swz   []uint8
	cv    []uint32 // constant value (unified leaf order) when compile-time constant
	p     pos
	depth int
}

func (e *expr) isConst() bool { return e.cv != nil }

// sideEffects reports whether evaluating e can modify state.
func (e *expr) sideEffects() bool {
	if e.cv != nil {
		return false
	}
	switch e.kind {
	case eAssign, eCall:
		return true
	case eUnary:
		if e.op == "++" || e.op == "--" || e.op == "post++" || e.op == "post--" {
			return true
		}
	}
	for _, a := range e.args {
		if a.sideEffects() {
			return true
		}
	}
	return false
}

// rootVar returns the variable at the base of an access chain.
func (e *expr) rootVar() *variable {
	for {
		switch e.kind {
		case eVar:
			return e.v
		case eIndex, eField, eSwizzle:
			e = e.args[0]
		default:
			return nil
		}
	}
}

// ---- statements ----

type stmtKind uint8

const (
	sBlock stmtKind = iota
	sDecl
	sExpr
	sIf
	sFor
	sWhile
	sDo
	sSwitch
	sCase
	sDefault
	sBreak
	sContinue
	sReturn
	sDiscard
	sEmpty
)

type declInit struct {
	v    *variable
	init *expr
}

type stmt struct {
	kind  stmtKind
	p     pos
	body  []*stmt // sBlock, sSwitch
	decls []*declInit
	e     *expr     // sExpr, sReturn value, sIf/sWhile/sDo condition, sSwitch selector, sCase label
	cdecl *declInit // condition declaration (for/while)
	init  *stmt
	inc   *expr
	then  *stmt // if then / loop body
	els   *stmt
	scope bool // sBlock: introduces a scope
}

// ---- functions ----

type function struct {
	name    string
	mangled string
	ret     Type
	retPrec precision
	params  []*variable
	body    *stmt
	defined bool
	p       pos
	calls   []*function
	callPos []pos
	used    bool
	hasRet  bool // contains a return that is not the last statement
	id      int
}

// ---- translation unit ----

type unit struct {
	version int
	stage   stageKind
	globals []*declInit // global declarations in order (init may be nil)
	vars    []*variable // all global variables incl. used built-ins
	funcs   []*function
	main    *function
	blocks  []*ifaceBlock

	invariantAll  bool
	usesFragColor bool
	usesFragData  bool
	usesDiscard   bool
	usesDeriv     bool
	writesDepth   bool
	builtinVars   map[string]*variable
	lim           *Limits
	opts          *Options
	exts          map[string]extBehavior
	nvars         int
}
