package glsl

import (
	"strings"
)

// ---- expression construction helpers ----

func (c *checker) mk(kind exprKind, t Type, p pos, args ...*expr) *expr {
	e := &expr{kind: kind, t: t, p: p, args: args}
	d := 0
	for _, a := range args {
		if a.depth > d {
			d = a.depth
		}
		if a.prec > e.prec {
			e.prec = a.prec
		}
	}
	e.depth = d + 1
	if e.depth > c.lim.MaxExpressionComplexity {
		c.errf(p, "", "Expression too complex.")
	}
	return e
}

func constExpr(t Type, cv []uint32, p pos) *expr {
	return &expr{kind: eConst, t: t, cv: cv, p: p, depth: 1}
}

// ---- parsing ----

func (c *checker) nest(p pos) func() {
	c.stmtDepth++
	if c.stmtDepth > c.lim.MaxStatementDepth+2*c.lim.MaxExpressionComplexity {
		c.errf(p, "", "Expression too complex.")
	}
	return func() { c.stmtDepth-- }
}

// expression: assignment (',' assignment)*
func (c *checker) expression() *expr {
	defer c.nest(c.peek().p)()
	e := c.assignment()
	for c.isP(",") {
		t := c.next()
		r := c.assignment()
		if e.t.containsSampler() || r.t.containsSampler() {
			// allowed in ES, nothing special
		}
		n := c.mk(eComma, r.t, t.p, e, r)
		n.op = ","
		if c.version == 100 && e.cv != nil && r.cv != nil {
			n.cv = r.cv
		}
		if r.t.isArray() || e.t.isArray() || (r.t.st != nil && r.t.containsArray()) || (e.t.st != nil && e.t.containsArray()) {
			c.errf(t.p, ",", "sequence operator is not allowed for arrays or structs containing arrays")
		}
		if c.version == 300 && (r.t.isVoid() || e.t.isVoid()) {
			c.errf(t.p, ",", "sequence operator is not allowed for void")
		}
		if r.t.isVoid() || e.t.isVoid() {
			// void in sequence is fine (function calls)
		}
		e = n
	}
	return e
}

var assignOps = map[string]string{"=": "", "+=": "+", "-=": "-", "*=": "*", "/=": "/", "%=": "%",
	"<<=": "<<", ">>=": ">>", "&=": "&", "|=": "|", "^=": "^"}

func (c *checker) assignment() *expr {
	defer c.nest(c.peek().p)()
	l := c.conditional()
	t := c.peek()
	if t.kind != lPunct {
		return l
	}
	bop, ok := assignOps[t.text]
	if !ok {
		return l
	}
	c.next()
	r := c.assignment()
	c.checkLvalue(l, t.text)
	if bop == "" {
		if !l.t.equal(r.t) {
			c.errf(t.p, "=", "cannot convert from '%s' to '%s'", r.t, l.t)
		}
		if c.version == 100 && (l.t.isArray() || (l.t.st != nil && l.t.containsArray())) {
			c.errf(t.p, "=", "l-value required (arrays and structs containing arrays cannot be assigned in ESSL 1.00)")
		}
		if l.t.containsSampler() {
			c.errf(t.p, "=", "samplers cannot be assigned")
		}
		if l.t.isVoid() {
			c.errf(t.p, "=", "cannot assign void")
		}
	} else {
		rt := c.binaryType(t.p, bop, l, r)
		if !rt.equal(l.t) {
			c.errf(t.p, t.text, "wrong operand types - no operation '%s' exists that takes a left-hand operand of type '%s' and a right operand of type '%s' (or there is no acceptable conversion)", t.text, l.t, r.t)
		}
	}
	e := c.mk(eAssign, l.t, t.p, l, r)
	e.op = t.text
	return e
}

func (c *checker) conditional() *expr {
	cond := c.binary(0)
	if !c.isP("?") {
		return cond
	}
	q := c.next()
	if !cond.t.equal(tyBool) {
		c.errf(q.p, "?", "boolean expression expected")
	}
	a := c.expression()
	c.expectP(":")
	b := c.assignment()
	if !a.t.equal(b.t) {
		c.errf(q.p, "?:", "mismatching ternary operator operand types '%s and %s'", a.t, b.t)
	}
	if a.t.containsSampler() {
		c.errf(q.p, "?:", "ternary operator is not allowed for samplers")
	}
	if a.t.isArray() || (a.t.st != nil && a.t.containsArray()) {
		c.errf(q.p, "?:", "ternary operator is not allowed for arrays or structs containing arrays")
	}
	if a.t.isVoid() {
		c.errf(q.p, "?:", "ternary operator is not allowed for void")
	}
	if a.t.st != nil && c.version == 100 {
		// ES1 allows structs in ternaries.
	}
	e := c.mk(eTernary, a.t, q.p, cond, a, b)
	e.op = "?:"
	if cond.cv != nil && a.cv != nil && b.cv != nil {
		if cond.cv[0] != 0 {
			e.cv = a.cv
		} else {
			e.cv = b.cv
		}
	}
	return e
}

var binPrec = map[string]int{
	"||": 1, "^^": 2, "&&": 3, "|": 4, "^": 5, "&": 6, "==": 7, "!=": 7,
	"<": 8, ">": 8, "<=": 8, ">=": 8, "<<": 9, ">>": 9, "+": 10, "-": 10, "*": 11, "/": 11, "%": 11,
}

func (c *checker) binary(minPrec int) *expr {
	l := c.unary()
	for {
		t := c.peek()
		if t.kind != lPunct {
			return l
		}
		pr, ok := binPrec[t.text]
		if !ok || pr <= minPrec {
			return l
		}
		c.next()
		r := c.binary(pr)
		l = c.makeBinary(t.p, t.text, l, r)
	}
}

func (c *checker) makeBinary(p pos, op string, l, r *expr) *expr {
	rt := c.binaryType(p, op, l, r)
	e := c.mk(eBinary, rt, p, l, r)
	e.op = op
	c.fold(e)
	return e
}

// binaryType type-checks a binary operator and returns the result type.
func (c *checker) binaryType(p pos, op string, l, r *expr) Type {
	lt, rt := l.t, r.t
	bad := func() Type {
		c.errf(p, op, "wrong operand types - no operation '%s' exists that takes a left-hand operand of type '%s' and a right operand of type '%s' (or there is no acceptable conversion)", op, lt, rt)
		return tyVoid
	}
	if lt.isVoid() || rt.isVoid() || lt.containsSampler() || rt.containsSampler() || lt.blk != nil || rt.blk != nil {
		return bad()
	}
	switch op {
	case "||", "&&", "^^":
		if !lt.equal(tyBool) || !rt.equal(tyBool) {
			return bad()
		}
		return tyBool
	case "==", "!=":
		if !lt.equal(rt) {
			return bad()
		}
		if lt.isArray() && c.version == 100 {
			return bad()
		}
		if c.version == 100 && lt.st != nil && lt.containsArray() {
			return bad()
		}
		return tyBool
	case "<", ">", "<=", ">=":
		if !lt.equal(rt) || !lt.isScalar() || !lt.isNumeric() {
			return bad()
		}
		return tyBool
	}
	if lt.isArray() || rt.isArray() || lt.st != nil || rt.st != nil || lt.base == tBool || rt.base == tBool {
		return bad()
	}
	switch op {
	case "%", "&", "|", "^":
		if c.version == 100 {
			c.errf(p, op, "'%s' : supported in ESSL 3.00 only", op)
		}
		if !lt.isIntegral() || lt.base != rt.base {
			return bad()
		}
		return c.componentwiseType(lt, rt, bad)
	case "<<", ">>":
		if c.version == 100 {
			c.errf(p, op, "'%s' : supported in ESSL 3.00 only", op)
		}
		if !lt.isIntegral() || !rt.isIntegral() || lt.isMatrix() || rt.isMatrix() {
			return bad()
		}
		if rt.isScalar() || rt.rows == lt.rows {
			if lt.isScalar() && !rt.isScalar() {
				return bad()
			}
			return lt
		}
		return bad()
	}
	// + - * /
	if lt.base != rt.base {
		return bad()
	}
	if op == "*" {
		switch {
		case lt.isMatrix() && rt.isMatrix():
			if lt.cols != rt.rows {
				return bad()
			}
			return matType(int(rt.cols), int(lt.rows))
		case lt.isMatrix() && rt.isVector():
			if int(lt.cols) != int(rt.rows) {
				return bad()
			}
			return vecType(tFloat, int(lt.rows))
		case lt.isVector() && rt.isMatrix():
			if int(lt.rows) != int(rt.rows) {
				return bad()
			}
			return vecType(tFloat, int(rt.cols))
		}
	}
	if (lt.isMatrix() && rt.isVector()) || (lt.isVector() && rt.isMatrix()) {
		return bad()
	}
	return c.componentwiseType(lt, rt, bad)
}

func (c *checker) componentwiseType(lt, rt Type, bad func() Type) Type {
	switch {
	case lt.equal(rt):
		return lt
	case lt.isScalar():
		return rt
	case rt.isScalar():
		return lt
	}
	return bad()
}

func (c *checker) unary() *expr {
	t := c.peek()
	if t.kind == lPunct {
		switch t.text {
		case "++", "--":
			c.next()
			defer c.nest(t.p)()
			x := c.unary()
			c.checkLvalue(x, t.text)
			if !x.t.isNumeric() || x.t.isArray() || x.t.st != nil {
				c.errf(t.p, t.text, "wrong operand type - no operation '%s' exists that takes an operand of type %s (or there is no acceptable conversion)", t.text, x.t)
			}
			e := c.mk(eUnary, x.t, t.p, x)
			e.op = t.text
			return e
		case "+", "-", "!", "~":
			c.next()
			defer c.nest(t.p)()
			x := c.unary()
			ok := false
			switch t.text {
			case "+", "-":
				ok = x.t.isNumeric() && !x.t.isArray() && x.t.st == nil
			case "!":
				ok = x.t.equal(tyBool)
			case "~":
				if c.version == 100 {
					c.errf(t.p, "~", "'~' : supported in ESSL 3.00 only")
				}
				ok = x.t.isIntegral() && !x.t.isArray() && !x.t.isMatrix()
			}
			if !ok {
				c.errf(t.p, t.text, "wrong operand type - no operation '%s' exists that takes an operand of type %s (or there is no acceptable conversion)", t.text, x.t)
			}
			if t.text == "+" {
				return x
			}
			e := c.mk(eUnary, x.t, t.p, x)
			e.op = t.text
			c.fold(e)
			return e
		}
	}
	return c.postfix()
}

func (c *checker) postfix() *expr {
	e := c.primary()
	for {
		t := c.peek()
		if t.kind != lPunct {
			return c.noBlockValue(e)
		}
		switch t.text {
		case "[":
			c.next()
			idx := c.expression()
			c.expectP("]")
			e = c.makeIndex(t.p, e, idx)
		case ".":
			c.next()
			nt := c.next()
			if nt.kind != lIdent {
				c.errf(nt.p, nt.text, "syntax error")
			}
			e = c.makeField(nt.p, e, nt.text)
		case "++", "--":
			c.next()
			c.checkLvalue(e, t.text)
			if !e.t.isNumeric() || e.t.isArray() || e.t.st != nil {
				c.errf(t.p, t.text, "wrong operand type - no operation '%s' exists that takes an operand of type %s (or there is no acceptable conversion)", t.text, e.t)
			}
			n := c.mk(eUnary, e.t, t.p, e)
			n.op = "post" + t.text
			e = n
		default:
			return c.noBlockValue(e)
		}
	}
}

// noBlockValue rejects an interface block instance (or block array
// element) used as a value rather than through a member.
func (c *checker) noBlockValue(e *expr) *expr {
	if e.t.blk != nil {
		c.errf(e.p, e.t.blk.name, "interface block instance cannot be used as an expression")
	}
	return e
}

func (c *checker) makeIndex(p pos, base, idx *expr) *expr {
	bt := base.t
	if !idx.t.isScalar() || !(idx.t.base == tInt || (idx.t.base == tUint && c.version == 300)) {
		c.errf(p, "[", "integer expression required")
	}
	var rt Type
	n := 0
	switch {
	case bt.isArray():
		rt = bt.elem()
		n = bt.arr
	case bt.isMatrix():
		rt = bt.column()
		n = int(bt.cols)
	case bt.isVector():
		rt = bt.scalarType()
		n = int(bt.rows)
	default:
		c.errf(p, "[", "left of '[' is not of type array, matrix, or vector")
	}
	if idx.cv != nil {
		v := int64(int32(idx.cv[0]))
		if idx.t.base == tUint {
			v = int64(idx.cv[0])
		}
		if v < 0 || v >= int64(n) {
			c.errf(p, "[", "index out of range")
		}
	} else {
		if bt.isArray() && bt.containsSampler() && c.version == 300 {
			c.errf(p, "[", "array index for samplers must be constant integral expressions")
		}
		if rv := base.rootVar(); rv != nil && rv.storage == sqFragOut && bt.isArray() {
			c.errf(p, "[", "array indexes for fragment outputs must be constant integral expressions")
		}
		if bt.blk != nil {
			c.errf(p, "[", "array indexes for uniform block arrays must be constant integral expressions")
		}
		if base.rootVar() != nil && base.rootVar().builtin != 0 && base.rootVar().name == "gl_FragData" {
			c.errf(p, "[", "array index for gl_FragData must be constant zero")
		}
		if bt.isArray() {
			if rv := base.rootVar(); rv != nil {
				rv.dynIndex = true
			}
		}
	}
	if rv := base.rootVar(); rv != nil && rv.name == "gl_FragData" && idx.cv != nil && idx.cv[0] != 0 && c.version == 100 && !c.extEnabled("GL_EXT_draw_buffers") {
		c.errf(p, "[", "array indexes for gl_FragData must be zero when GL_EXT_draw_buffers is disabled")
	}
	e := c.mk(eIndex, rt, p, base, idx)
	e.prec = base.prec
	if base.cv != nil && idx.cv != nil {
		k := int(idx.cv[0])
		sz := rt.scalars()
		if (k+1)*sz <= len(base.cv) {
			e.cv = base.cv[k*sz : (k+1)*sz]
		}
	}
	return e
}

func swizzleSet(name string) (idx []uint8, ok bool) {
	sets := []string{"xyzw", "rgba", "stpq"}
	set := -1
	for _, ch := range name {
		found := false
		for si, s := range sets {
			k := strings.IndexRune(s, ch)
			if k >= 0 {
				if set >= 0 && set != si {
					return nil, false
				}
				set = si
				idx = append(idx, uint8(k))
				found = true
				break
			}
		}
		if !found {
			return nil, false
		}
	}
	return idx, len(idx) >= 1 && len(idx) <= 4
}

func (c *checker) makeField(p pos, base *expr, name string) *expr {
	bt := base.t
	if name == "length" && c.isP("(") {
		c.next()
		c.expectP(")")
		if !bt.isArray() {
			c.errf(p, "length", "length can only be called on arrays")
		}
		if c.version < 300 {
			c.errf(p, "length", "methods are supported in ESSL 3.00 only")
		}
		if base.sideEffects() {
			// ANGLE evaluates side effects; we keep the expression for them.
			e := c.mk(eComma, tyInt, p, base, constExpr(tyInt, []uint32{uint32(bt.arr)}, p))
			e.op = ","
			return e
		}
		return constExpr(tyInt, []uint32{uint32(bt.arr)}, p)
	}
	switch {
	case bt.isArray():
		c.errf(p, name, "field selection on an array")
	case bt.st != nil:
		for i, f := range bt.st.fields {
			if f.name == name {
				e := c.mk(eField, f.t, p, base)
				e.field = i
				e.prec = f.prec
				if base.cv != nil {
					off := 0
					for j := 0; j < i; j++ {
						off += bt.st.fields[j].t.scalars()
					}
					e.cv = base.cv[off : off+f.t.scalars()]
				}
				return e
			}
		}
		c.errf(p, name, "no such field in structure")
	case bt.blk != nil:
		for i, f := range bt.blk.members {
			if f.name == name {
				e := c.mk(eField, f.t, p, base)
				e.field = i
				e.prec = f.prec
				return e
			}
		}
		c.errf(p, name, "no such field in interface block")
	case bt.isVector() || (bt.isScalar() && false):
		idx, ok := swizzleSet(name)
		if !ok {
			c.errf(p, name, "illegal vector field selection")
		}
		for _, k := range idx {
			if int(k) >= int(bt.rows) {
				c.errf(p, name, "vector field selection out of range")
			}
		}
		rt := vecType(bt.base, len(idx))
		e := c.mk(eSwizzle, rt, p, base)
		e.swz = idx
		e.prec = base.prec
		if base.cv != nil {
			e.cv = make([]uint32, len(idx))
			for i, k := range idx {
				e.cv[i] = base.cv[k]
			}
		}
		return e
	}
	c.errf(p, name, "field selection requires structure, vector, or interface block on left hand side")
	return nil
}

func (c *checker) primary() *expr {
	t := c.peek()
	switch t.kind {
	case lInt:
		c.next()
		return constExpr(tyInt, []uint32{t.ival}, t.p)
	case lUint:
		c.next()
		return constExpr(tyUint, []uint32{t.ival}, t.p)
	case lBool:
		c.next()
		return constExpr(tyBool, []uint32{t.ival}, t.p)
	case lFloat:
		c.next()
		return constExpr(tyFloat, []uint32{f32bits(t.fval)}, t.p)
	case lPunct:
		if t.text == "(" {
			c.next()
			e := c.expression()
			c.expectP(")")
			return e
		}
	case lKeyword:
		if ty, ok := typeKeywords[t.text]; ok {
			c.next()
			if ty.base == tVoid {
				c.errf(t.p, "void", "illegal use of type 'void'")
			}
			if c.isP("[") {
				if c.version < 300 {
					c.errf(t.p, t.text, "array constructors require ESSL 3.00")
				}
				lb := c.next()
				if c.isP("]") {
					ty.arr = -1
				} else {
					e := c.expression()
					ty.arr = c.arraySizeOf(e)
				}
				_ = lb
				c.expectP("]")
			}
			if !c.isP("(") {
				c.syntax()
			}
			return c.constructor(t.p, ty)
		}
		if t.text == "struct" {
			c.errf(t.p, "struct", "struct definitions are not allowed in expressions")
		}
	case lIdent:
		c.next()
		if c.isP("(") {
			if st := c.lookupStruct(t.text); st != nil {
				return c.constructor(t.p, Type{base: tStruct, rows: 1, cols: 1, st: st})
			}
			return c.call(t)
		}
		sym := c.lookup(t.text)
		if sym == nil {
			c.errf(t.p, t.text, "undeclared identifier")
		}
		if sym.st != nil {
			if c.isP("[") && c.version == 300 {
				ty := Type{base: tStruct, rows: 1, cols: 1, st: sym.st}
				c.next()
				if c.isP("]") {
					ty.arr = -1
				} else {
					ty.arr = c.arraySizeOf(c.expression())
				}
				c.expectP("]")
				if !c.isP("(") {
					c.syntax()
				}
				return c.constructor(t.p, ty)
			}
			c.errf(t.p, t.text, "unexpected type name")
		}
		if sym.v == nil {
			c.errf(t.p, t.text, "function name used as a variable")
		}
		return c.varRef(t, sym.v)
	}
	c.syntax()
	return nil
}

func (c *checker) varRef(t *ltok, v *variable) *expr {
	v.used = true
	switch v.name {
	case "gl_FragColor":
		c.u.usesFragColor = true
		if c.u.usesFragData {
			c.errf(t.p, t.text, "cannot use both gl_FragData and gl_FragColor")
		}
	case "gl_FragData":
		c.u.usesFragData = true
		if c.u.usesFragColor {
			c.errf(t.p, t.text, "cannot use both gl_FragData and gl_FragColor")
		}
	case "gl_FragDepthEXT":
		if !c.extEnabled("GL_EXT_frag_depth") {
			c.errf(t.p, t.text, "extension GL_EXT_frag_depth must be enabled to use gl_FragDepthEXT")
		}
	}
	e := &expr{kind: eVar, t: v.t, v: v, p: t.p, depth: 1, prec: v.prec}
	if v.cv != nil {
		e.cv = v.cv
	}
	return e
}

// args parses a call's argument list after the name.
func (c *checker) callArgs() []*expr {
	c.expectP("(")
	var args []*expr
	if c.isK("void") && c.peekN(1).kind == lPunct && c.peekN(1).text == ")" {
		c.next()
	}
	if !c.isP(")") {
		for {
			args = append(args, c.assignment())
			if len(args) > 1024 {
				c.errf(c.peek().p, "", "too many arguments")
			}
			if c.acceptP(",") {
				continue
			}
			break
		}
	}
	c.expectP(")")
	return args
}

func argSig(name string, args []*expr) string {
	var s strings.Builder
	s.WriteString(name + "(")
	for _, a := range args {
		s.WriteString(a.t.mangle() + ";")
	}
	return s.String()
}

func (c *checker) call(nameTok *ltok) *expr {
	name := nameTok.text
	p := nameTok.p
	sym := c.lookup(name)
	if sym != nil && sym.v != nil {
		c.callArgs()
		c.errf(p, name, "function name expected (a variable hides it)")
	}
	args := c.callArgs()
	for _, a := range args {
		if a.t.isVoid() {
			c.errf(a.p, name, "cannot use a void expression as a function argument")
		}
	}
	sig := argSig(name, args)
	for _, f := range c.fnByName[name] {
		if f.mangled == sig {
			return c.userCall(p, f, args)
		}
	}
	for _, b := range c.lookupBuiltinFn(name) {
		if b.mangled() == sig {
			return c.builtinCall(p, b, args)
		}
	}
	if len(c.fnByName[name]) == 0 && len(builtinTable[name]) == 0 {
		c.errf(p, name, "no matching overloaded function found")
	}
	c.errf(p, name, "no matching overloaded function found")
	return nil
}

func (c *checker) userCall(p pos, f *function, args []*expr) *expr {
	for i, a := range args {
		if st := f.params[i].storage; st == sqParamOut || st == sqParamInOut {
			c.checkLvalue(a, "assign")
		}
	}
	e := c.mk(eCall, f.ret, p, args...)
	e.fn = f
	e.prec = f.retPrec
	f.used = true
	if c.curFn != nil {
		c.curFn.calls = append(c.curFn.calls, f)
		c.curFn.callPos = append(c.curFn.callPos, p)
	}
	return e
}

func (c *checker) builtinCall(p pos, b *builtinFn, args []*expr) *expr {
	if b.ext != "" && !c.extEnabled(b.ext) {
		c.errf(p, b.name, "extension %s must be enabled to use this function", b.ext)
	}
	for i, a := range args {
		if b.out[i] {
			c.checkLvalue(a, "assign")
		}
	}
	if b.offset {
		off := args[len(args)-1]
		if b.bias {
			off = args[len(args)-2]
		}
		if off.cv == nil {
			c.errf(off.p, b.name, "Texture offset must be a constant expression")
		}
		for _, v := range off.cv {
			if int32(v) < int32(c.lim.MinProgramTexelOffset) || int32(v) > int32(c.lim.MaxProgramTexelOffset) {
				c.errf(off.p, b.name, "Texture offset value out of valid range")
			}
		}
	}
	if b.deriv {
		c.u.usesDeriv = true
	}
	e := c.mk(eBuiltin, b.ret, p, args...)
	e.bi = b
	if b.tex && len(args) > 0 {
		e.prec = args[0].prec
	}
	if !b.tex && !b.deriv {
		c.fold(e)
	}
	return e
}

// constructor parses and checks a constructor call of type ty.
func (c *checker) constructor(p pos, ty Type) *expr {
	args := c.callArgs()
	if len(args) == 0 {
		c.errf(p, ty.String(), "constructor does not have any arguments")
	}
	for _, a := range args {
		if a.t.isVoid() {
			c.errf(a.p, ty.String(), "cannot use a void expression in a constructor")
		}
		if a.t.containsSampler() || a.t.blk != nil {
			c.errf(a.p, ty.String(), "cannot convert a sampler")
		}
	}
	if ty.base.isSampler() {
		c.errf(p, ty.String(), "cannot construct samplers")
	}
	if ty.isArray() {
		if ty.arr < 0 {
			ty.arr = len(args)
		}
		if len(args) != ty.arr {
			c.errf(p, "constructor", "array constructor needs one argument per array element")
		}
		if ty.scalars() > c.lim.MaxVariableScalars {
			c.errf(p, "constructor", "constructed array too large")
		}
		for _, a := range args {
			if !a.t.equal(ty.elem()) {
				c.errf(a.p, "constructor", "cannot convert parameter from '%s' to '%s'", a.t, ty.elem())
			}
		}
	} else if ty.st != nil {
		if len(args) != len(ty.st.fields) {
			c.errf(p, "constructor", "Number of constructor parameters does not match the number of structure fields")
		}
		for i, a := range args {
			if !a.t.equal(ty.st.fields[i].t) {
				c.errf(a.p, "constructor", "Structure constructor arguments do not match structure fields")
			}
		}
	} else {
		total := 0
		hasMat := false
		for i, a := range args {
			if a.t.isArray() || a.t.st != nil {
				c.errf(a.p, "constructor", "cannot convert from '%s'", a.t)
			}
			if total >= ty.components() && !(len(args) == 1) {
				c.errf(a.p, "constructor", "too many arguments")
			}
			_ = i
			total += a.t.components()
			if a.t.isMatrix() {
				hasMat = true
			}
		}
		switch {
		case ty.isMatrix():
			if hasMat {
				if len(args) > 1 {
					c.errf(p, "constructor", "constructing matrix from matrix can only take one argument")
				}

			} else if !(len(args) == 1 && args[0].t.isScalar()) && total < ty.components() {
				c.errf(p, "constructor", "not enough data provided for construction")
			}
		default:
			if !(len(args) == 1 && args[0].t.isScalar()) && total < ty.components() && !(len(args) == 1 && ty.isScalar()) {
				if !(ty.isScalar() && total >= 1) {
					c.errf(p, "constructor", "not enough data provided for construction")
				}
			}
		}
	}
	e := c.mk(eConstruct, ty, p, args...)
	c.fold(e)
	return e
}

// checkLvalue checks that e can be assigned.
func (c *checker) checkLvalue(e *expr, op string) {
	switch e.kind {
	case eVar:
		v := e.v
		msg := ""
		switch v.storage {
		case sqConst, sqBuiltinConst:
			msg = "can't modify a const"
		case sqUniform, sqBuiltinUniform:
			msg = "can't modify a uniform"
		case sqVertexIn:
			msg = "can't modify an input"
		case sqVaryingIn:
			msg = "can't modify a varying input"
		case sqBuiltinIn:
			msg = "can't modify an input"
		case sqParamIn:
			if v.constParm {
				msg = "can't modify a const"
			}
		}
		if msg != "" {
			c.errf(e.p, op, "l-value required (%s \"%s\")", msg, v.name)
		}
		if v.name == "gl_FragDepth" || v.name == "gl_FragDepthEXT" {
			c.u.writesDepth = true
		}
		v.written = true
		return
	case eIndex, eField:
		if e.args[0].t.blk != nil || (e.kind == eField && e.args[0].t.blk != nil) {
			c.errf(e.p, op, "l-value required (can't modify a uniform)")
		}
		c.checkLvalue(e.args[0], op)
		return
	case eSwizzle:
		seen := 0
		for _, k := range e.swz {
			if seen&(1<<k) != 0 {
				c.errf(e.p, op, "l-value of swizzle cannot have duplicate components")
			}
			seen |= 1 << k
		}
		c.checkLvalue(e.args[0], op)
		return
	}
	c.errf(e.p, op, "l-value required")
}
