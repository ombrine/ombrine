package syntax

// Span is a source range (byte offsets).
type Span struct{ Start, End int }

// Pos returns the start offset.
func (s Span) Pos() int { return s.Start }

// Node is any AST node.
type Node interface{ Pos() int }

// Expr is an expression node.
type Expr interface {
	Node
	exprNode()
}

// Stmt is a statement node.
type Stmt interface {
	Node
	stmtNode()
}

// Pattern is a binding or assignment target: *Identifier, *ObjectPattern,
// *ArrayPattern, *AssignPattern, or (assignment targets only) *MemberExpr,
// *SuperMember.
type Pattern interface {
	Node
	patternNode()
}

// ---- Program and functions ----

// Program is a parsed script.
type Program struct {
	Span
	Body   []Stmt
	Strict bool
	Source *Source
	// set by ParseOptions for eval code
	IsEval bool
	// Module is non-nil for module code.
	Module *ModuleInfo
}

// FuncKind classifies functions.
type FuncKind uint8

const (
	FuncNormal FuncKind = iota
	FuncArrow
	FuncMethod
	FuncGetter
	FuncSetter
	FuncClassConstructor
	FuncDerivedConstructor
	FuncClassFieldInit // synthesized: instance/static field initializers
	FuncStaticBlock
)

// Function is a function/method/arrow definition.
type Function struct {
	Span
	Name         *Identifier
	Params       []Pattern // may contain *AssignPattern for defaults
	Rest         Pattern
	Body         []Stmt
	ExprBody     Expr // concise arrow body
	Kind         FuncKind
	Async        bool
	Generator    bool
	Strict       bool
	SimpleParams bool
	IsExpr       bool // function expression (binds own name in a separate scope)
	IsDecl       bool
	Source       *Source
	// class-related
	Class *Class // for class constructors / field initializers: owning class
	// computed by the parser
	NumParams int // "length": params before the first default/rest
	// ParamsPos is the offset of the parameter list's '(' (non-arrow
	// functions); Ctx is the parser state the function was parsed in.
	// Both let ReparseFunction parse the function again on its own.
	ParamsPos int
	Ctx       ParseCtx
	// Skip is set when a re-parse skipped the function's parameters and
	// body (see ReparseFunction): only the span, name, kind and Skip's
	// summary are known.
	Skip *SkipFunc
}

// Text returns the function's source text.
func (f *Function) Text() string {
	if f.Source == nil || f.End > len(f.Source.Text) || f.Start > f.End {
		return ""
	}
	return f.Source.Text[f.Start:f.End]
}

// IsArrow reports whether f is an arrow function.
func (f *Function) IsArrow() bool { return f.Kind == FuncArrow }

// ---- Classes ----

// MemberKind classifies class elements.
type MemberKind uint8

const (
	MemberMethod MemberKind = iota
	MemberGetter
	MemberSetter
	MemberField
	MemberStaticBlock
)

// ClassMember is a class element.
type ClassMember struct {
	Span
	Kind     MemberKind
	Static   bool
	Key      Expr // *Identifier (name), *StringLiteral, *NumberLiteral, *BigIntLiteral, *PrivateName, or computed expr
	Computed bool
	Func     *Function // method/getter/setter/static block body
	Init     Expr      // field initializer (may be nil)
}

// Class is a class definition.
type Class struct {
	Span
	Name    *Identifier
	Super   Expr
	Members []*ClassMember
	Ctor    *Function // nil means implicit default constructor
	Source  *Source
}

// Text returns class source.
func (c *Class) Text() string {
	if c.Source == nil || c.End > len(c.Source.Text) {
		return ""
	}
	return c.Source.Text[c.Start:c.End]
}

// ---- Expressions ----

type Identifier struct {
	Span
	Name string
}

type PrivateName struct {
	Span
	Name string // without '#'
}

type NumberLiteral struct {
	Span
	Value float64
}

type StringLiteral struct {
	Span
	Value string // canonical WTF-8
}

type BigIntLiteral struct {
	Span
	Digits string // decimal digits
}

type BooleanLiteral struct {
	Span
	Value bool
}

type NullLiteral struct{ Span }

type RegExpLiteral struct {
	Span
	Pattern string
	Flags   string
}

type TemplateElement struct {
	Cooked      string
	CookedValid bool
	Raw         string
}

type TemplateLiteral struct {
	Span
	Quasis []TemplateElement
	Exprs  []Expr
}

type TaggedTemplate struct {
	Span
	Tag   Expr
	Quasi *TemplateLiteral
}

type ArrayLiteral struct {
	Span
	Elems []Expr // nil = hole; *SpreadElement allowed
}

// PropKind classifies object literal properties.
type PropKind uint8

const (
	PropInit PropKind = iota
	PropGet
	PropSet
	PropMethod
	PropSpread
	PropProto // non-computed, non-shorthand __proto__: value
)

type Property struct {
	Span
	Kind      PropKind
	Key       Expr // as ClassMember.Key; for spread: nil
	Computed  bool
	Value     Expr // for get/set/method: *FunctionExpr; for spread: argument
	Shorthand bool
	// CoverInit is set for shorthand `{a = 1}` (only valid as pattern)
	CoverInit Expr
}

type ObjectLiteral struct {
	Span
	Props []*Property
}

type FunctionExpr struct {
	Span
	Func *Function
}

type ArrowFunction struct {
	Span
	Func *Function
}

type ClassExpr struct {
	Span
	Class *Class
}

type ThisExpr struct{ Span }

type SuperMember struct {
	Span
	Property Expr // *Identifier when !Computed
	Computed bool
	PropPos  int // position of the property name or of the "["
}

type SuperCall struct {
	Span
	Args []Expr
}

type NewTarget struct{ Span }

type UnaryExpr struct {
	Span
	Op string // "-", "+", "!", "~", "typeof", "void", "delete"
	X  Expr
}

type UpdateExpr struct {
	Span
	Op     string // "++" or "--"
	Prefix bool
	X      Expr
	// OpPos is the position engines report for the operation: the
	// operator (postfix), the last token of the operand (prefix).
	OpPos int
}

type BinaryExpr struct {
	Span
	Op    string
	L, R  Expr
	OpPos int // position of the operator
}

type LogicalExpr struct {
	Span
	Op   string // "&&", "||", "??"
	L, R Expr
}

type PrivateInExpr struct {
	Span
	Name  *PrivateName
	Right Expr
}

type AssignExpr struct {
	Span
	Op     string // "=", "+=", ... "&&=", "||=", "??="
	Target Pattern
	Value  Expr
	OpPos  int // position of the operator
}

type CondExpr struct {
	Span
	Test, Then, Else Expr
}

type CallExpr struct {
	Span
	Callee   Expr
	Args     []Expr
	Optional bool // callee?.(args)
	// CallPos is the position engines report for the call: the name
	// before the "(" when the callee ends with one, else the "(".
	CallPos int
}

type NewExpr struct {
	Span
	Callee Expr
	Args   []Expr
}

type MemberExpr struct {
	Span
	Object   Expr
	Property Expr // *Identifier (non-computed), *PrivateName, or expression
	Computed bool
	Optional bool // object?.prop
	// PropPos is the position engines report for the property access
	// (see Parser.parseCallTail); 0 = unknown.
	PropPos int
}

// OptionalChain marks the extent of an optional chain (short-circuit boundary).
type OptionalChain struct {
	Span
	X Expr
}

type SequenceExpr struct {
	Span
	List []Expr
}

type SpreadElement struct {
	Span
	X Expr
}

type YieldExpr struct {
	Span
	X        Expr // may be nil
	Delegate bool
}

type AwaitExpr struct {
	Span
	X Expr
}

// ParenExpr is retained only where needed for semantics.
type ParenExpr struct {
	Span
	X Expr
}

// ---- Patterns ----

type PatternProp struct {
	Span
	Key      Expr
	Computed bool
	Value    Pattern
}

type ObjectPattern struct {
	Span
	Props []*PatternProp
	Rest  Pattern
}

type ArrayPattern struct {
	Span
	Elems []Pattern // nil = hole
	Rest  Pattern
}

type AssignPattern struct {
	Span
	Target  Pattern
	Default Expr
}

// ---- Statements ----

type VarDecl struct {
	Span
	Kind  string // "var", "let", "const"
	Decls []*VarDeclarator
}

type VarDeclarator struct {
	Span
	Target Pattern
	Init   Expr
}

type FunctionDecl struct {
	Span
	Func *Function
}

type ClassDecl struct {
	Span
	Class *Class
}

type ExprStmt struct {
	Span
	X Expr
}

type BlockStmt struct {
	Span
	Body []Stmt
}

type EmptyStmt struct{ Span }

type IfStmt struct {
	Span
	Test       Expr
	Then, Else Stmt
}

type ForStmt struct {
	Span
	Init   Node // *VarDecl, Expr, or nil
	Test   Expr
	Update Expr
	Body   Stmt
}

type ForInStmt struct {
	Span
	Left  Node // *VarDecl (single declarator) or Pattern
	Right Expr
	Body  Stmt
}

type ForOfStmt struct {
	Span
	Left  Node
	Right Expr
	Body  Stmt
	Await bool
}

type WhileStmt struct {
	Span
	Test Expr
	Body Stmt
}

type DoWhileStmt struct {
	Span
	Body Stmt
	Test Expr
}

type ReturnStmt struct {
	Span
	X Expr
}

type BreakStmt struct {
	Span
	Label *Identifier
}

type ContinueStmt struct {
	Span
	Label *Identifier
}

type ThrowStmt struct {
	Span
	X Expr
}

type TryStmt struct {
	Span
	Block     *BlockStmt
	Param     Pattern // nil for optional catch binding
	Handler   *BlockStmt
	Finalizer *BlockStmt
}

type SwitchCase struct {
	Span
	Test Expr // nil = default
	Body []Stmt
}

type SwitchStmt struct {
	Span
	Disc  Expr
	Cases []*SwitchCase
}

type LabeledStmt struct {
	Span
	Label *Identifier
	Body  Stmt
}

type WithStmt struct {
	Span
	Object Expr
	Body   Stmt
}

type DebuggerStmt struct{ Span }

// ---- interface tags ----

func (*Identifier) exprNode()      {}
func (*PrivateName) exprNode()     {}
func (*NumberLiteral) exprNode()   {}
func (*StringLiteral) exprNode()   {}
func (*BigIntLiteral) exprNode()   {}
func (*BooleanLiteral) exprNode()  {}
func (*NullLiteral) exprNode()     {}
func (*RegExpLiteral) exprNode()   {}
func (*TemplateLiteral) exprNode() {}
func (*TaggedTemplate) exprNode()  {}
func (*ArrayLiteral) exprNode()    {}
func (*ObjectLiteral) exprNode()   {}
func (*FunctionExpr) exprNode()    {}
func (*ArrowFunction) exprNode()   {}
func (*ClassExpr) exprNode()       {}
func (*ThisExpr) exprNode()        {}
func (*SuperMember) exprNode()     {}
func (*SuperCall) exprNode()       {}
func (*NewTarget) exprNode()       {}
func (*UnaryExpr) exprNode()       {}
func (*UpdateExpr) exprNode()      {}
func (*BinaryExpr) exprNode()      {}
func (*LogicalExpr) exprNode()     {}
func (*PrivateInExpr) exprNode()   {}
func (*AssignExpr) exprNode()      {}
func (*CondExpr) exprNode()        {}
func (*CallExpr) exprNode()        {}
func (*NewExpr) exprNode()         {}
func (*MemberExpr) exprNode()      {}
func (*OptionalChain) exprNode()   {}
func (*SequenceExpr) exprNode()    {}
func (*SpreadElement) exprNode()   {}
func (*YieldExpr) exprNode()       {}
func (*AwaitExpr) exprNode()       {}
func (*ParenExpr) exprNode()       {}
func (*ObjectPattern) exprNode()   {}
func (*ArrayPattern) exprNode()    {}
func (*AssignPattern) exprNode()   {}

func (*Identifier) patternNode()    {}
func (*ObjectPattern) patternNode() {}
func (*ArrayPattern) patternNode()  {}
func (*AssignPattern) patternNode() {}
func (*MemberExpr) patternNode()    {}
func (*SuperMember) patternNode()   {}
func (*ParenExpr) patternNode()     {}

func (*VarDecl) stmtNode()      {}
func (*FunctionDecl) stmtNode() {}
func (*ClassDecl) stmtNode()    {}
func (*ExprStmt) stmtNode()     {}
func (*BlockStmt) stmtNode()    {}
func (*EmptyStmt) stmtNode()    {}
func (*IfStmt) stmtNode()       {}
func (*ForStmt) stmtNode()      {}
func (*ForInStmt) stmtNode()    {}
func (*ForOfStmt) stmtNode()    {}
func (*WhileStmt) stmtNode()    {}
func (*DoWhileStmt) stmtNode()  {}
func (*ReturnStmt) stmtNode()   {}
func (*BreakStmt) stmtNode()    {}
func (*ContinueStmt) stmtNode() {}
func (*ThrowStmt) stmtNode()    {}
func (*TryStmt) stmtNode()      {}
func (*SwitchStmt) stmtNode()   {}
func (*LabeledStmt) stmtNode()  {}
func (*WithStmt) stmtNode()     {}
func (*DebuggerStmt) stmtNode() {}
