package js

import (
	"sort"

	"browser/js/regexp"
	"browser/js/syntax"
)

// expr compiles e, leaving exactly one value on the stack.
func (c *compiler) expr(e syntax.Expr) {
	c.enter()
	defer c.leave()
	switch x := e.(type) {
	case *syntax.Identifier:
		if x.Name == "undefined" {
			if r := c.resolve("undefined"); r.global {
				c.emit(opUndef)
				return
			}
		}
		c.markPos(x.Start)
		c.loadName(x.Name, x.Start)
	case *syntax.NumberLiteral:
		c.pushNumber(x.Value)
	case *syntax.StringLiteral:
		c.pushString(x.Value)
	case *syntax.BigIntLiteral:
		c.emit(opConst, c.constant(bigVal(parseBigIntLiteral(x.Digits))))
	case *syntax.BooleanLiteral:
		if x.Value {
			c.emit(opTrue)
		} else {
			c.emit(opFalse)
		}
	case *syntax.NullLiteral:
		c.emit(opNull)
	case *syntax.RegExpLiteral:
		site := &regexpSite{pattern: x.Pattern, flags: x.Flags}
		// the analyzer compiled it; code compiled twice (finally
		// blocks) gets its own copy
		re, ok := c.an.regexps[x]
		if ok {
			delete(c.an.regexps, x)
		} else {
			fl, err := regexp.ParseFlags(x.Flags)
			if err == nil {
				re, err = regexp.Compile(newFlatString(x.Pattern).units(), fl)
			}
			if err != nil {
				c.errorf(x.Start, "Invalid regular expression: /"+x.Pattern+"/: "+err.Error())
			}
		}
		site.compiled = re
		ss := c.fc.sites()
		ss.regexps = append(ss.regexps, site)
		c.markPos(x.Start)
		c.emit(opRegExp, int32(len(ss.regexps)-1))
	case *syntax.TemplateLiteral:
		c.templateLiteral(x)
	case *syntax.TaggedTemplate:
		c.taggedTemplate(x)
	case *syntax.ArrayLiteral:
		c.arrayLiteral(x)
	case *syntax.ObjectLiteral:
		c.objectLiteral(x)
	case *syntax.FunctionExpr:
		name := ""
		if x.Func.Name != nil {
			name = x.Func.Name.Name
		}
		c.closure(x.Func, name)
	case *syntax.ArrowFunction:
		c.closure(x.Func, "")
	case *syntax.ClassExpr:
		name := ""
		if x.Class.Name != nil {
			name = x.Class.Name.Name
		}
		c.classExpr(x.Class, name)
	case *syntax.ThisExpr:
		c.loadThis()
	case *syntax.SuperMember:
		c.loadThis()
		c.superKey(x)
		c.markPos(x.Start)
		c.emit(opGetSuper)
	case *syntax.SuperCall:
		c.superCall(x)
	case *syntax.NewTarget:
		c.loadNewTarget()
	case *syntax.ImportCall:
		c.expr(x.X)
		if x.Options != nil {
			c.expr(x.Options)
		} else {
			c.emit(opUndef)
		}
		c.markPos(x.Start)
		c.emit(opImportCall)
	case *syntax.ImportMeta:
		c.emit(opImportMeta)
	case *syntax.UnaryExpr:
		if v, ok := foldNumber(x, 0); ok {
			c.pushNumber(v)
			return
		}
		c.unaryExpr(x)
	case *syntax.UpdateExpr:
		c.updateExpr(x)
	case *syntax.BinaryExpr:
		if v, ok := foldNumber(x, 0); ok {
			c.pushNumber(v)
			return
		}
		c.operatorChain(x)
	case *syntax.LogicalExpr:
		c.operatorChain(x)
	case *syntax.PrivateInExpr:
		c.loadPrivateName(x.Name)
		c.expr(x.Right)
		c.emit(opPrivateIn)
	case *syntax.AssignExpr:
		c.assignExpr(x, true)
	case *syntax.CondExpr:
		elseL := c.newLabel()
		end := c.newLabel()
		c.condJump(x.Test, false, elseL)
		c.expr(x.Then)
		c.jump(end)
		c.bind(elseL)
		c.expr(x.Else)
		c.bind(end)
	case *syntax.CallExpr:
		c.callExpr(x)
	case *syntax.NewExpr:
		c.newExpr(x)
	case *syntax.MemberExpr:
		c.memberExpr(x)
	case *syntax.OptionalChain:
		end := c.newLabel()
		save := c.optEnd
		c.optEnd = end
		c.expr(x.X)
		c.optEnd = save
		c.bind(end)
	case *syntax.SequenceExpr:
		for i, el := range x.List {
			c.expr(el)
			if i < len(x.List)-1 {
				c.emit(opPop)
			}
		}
	case *syntax.YieldExpr:
		c.yieldExpr(x)
	case *syntax.AwaitExpr:
		c.expr(x.X)
		c.markPos(x.Start)
		c.emit(opAwait)
		c.emit(opResumeAwait)
	case *syntax.ParenExpr:
		c.expr(x.X)
	case *syntax.SpreadElement:
		c.errorf(x.Start, "Unexpected spread")
	default:
		c.errorf(e.Pos(), "unsupported expression")
	}
}

// exprNamed compiles e applying NamedEvaluation for anonymous functions.
func (c *compiler) exprNamed(e syntax.Expr, name string) {
	if name != "" {
		switch x := e.(type) {
		case *syntax.FunctionExpr:
			if x.Func.Name == nil {
				c.closure(x.Func, name)
				return
			}
		case *syntax.ArrowFunction:
			c.closure(x.Func, name)
			return
		case *syntax.ClassExpr:
			if x.Class.Name == nil {
				c.classExpr(x.Class, name)
				return
			}
		}
	}
	c.expr(e)
}

func isAnonFn(e syntax.Expr) bool {
	switch x := e.(type) {
	case *syntax.FunctionExpr:
		return x.Func.Name == nil
	case *syntax.ArrowFunction:
		return true
	case *syntax.ClassExpr:
		return x.Class.Name == nil
	}
	return false
}

func (c *compiler) loadThis() {
	p := c.fs
	for p != nil && p.arrow {
		p = p.parent
	}
	if p == nil {
		c.emit(opThis)
		return
	}
	if p != c.fs || p.derived {
		if p.thisB != nil && p.thisB.loc != locNone {
			c.loadBinding(p.thisB, p.derived)
			return
		}
	}
	c.emit(opThis)
}

func (c *compiler) loadNewTarget() {
	p := c.fs
	for p != nil && p.arrow {
		p = p.parent
	}
	if p != nil && p != c.fs && p.ntB != nil && p.ntB.loc != locNone {
		c.loadBinding(p.ntB, false)
		return
	}
	c.emit(opNewTarget)
}

func (c *compiler) superKey(x *syntax.SuperMember) {
	if x.Computed {
		c.expr(x.Property)
		c.emit(opToPropertyKey)
	} else {
		c.pushString(x.Property.(*syntax.Identifier).Name)
	}
}

func (c *compiler) superCall(x *syntax.SuperCall) {
	c.loadNewTarget()
	c.markPos(x.Start)
	if hasSpread(x.Args) {
		c.argsArray(x.Args)
		c.emit(opSuperCallSpread)
	} else {
		for _, a := range x.Args {
			c.expr(a)
		}
		c.emit(opSuperCall, int32(len(x.Args)))
	}
	c.bindSuperResult()
}

// bindSuperResult binds the result of super() to `this` and runs field
// initializers. Stack: [result] -> [result].
func (c *compiler) bindSuperResult() {
	p := c.fs
	for p != nil && p.arrow {
		p = p.parent
	}
	if p == nil || p.thisB == nil {
		return
	}
	c.emit(opDup)
	c.loadBinding(p.thisB, false)
	c.emit(opThrowSuperTwice) // pops thisB value, throws if initialized
	c.storeBinding(p.thisB, true)
	c.emit(opInitFields)
}

func (c *compiler) templateLiteral(x *syntax.TemplateLiteral) {
	c.pushString(x.Quasis[0].Cooked)
	for i, e := range x.Exprs {
		c.expr(e)
		c.emit(opToString)
		c.emit(opAdd)
		if q := x.Quasis[i+1].Cooked; q != "" {
			c.pushString(q)
			c.emit(opAdd)
		}
	}
}

func (c *compiler) taggedTemplate(x *syntax.TaggedTemplate) {
	c.calleeAndThis(x.Tag)
	site := &templateSite{}
	for _, q := range x.Quasi.Quasis {
		if q.CookedValid {
			site.cooked = append(site.cooked, wstr(q.Cooked))
		} else {
			site.cooked = append(site.cooked, Undefined)
		}
		site.raw = append(site.raw, wstr(q.Raw))
	}
	ss := c.fc.sites()
	ss.templates = append(ss.templates, site)
	c.emit(opTemplateObj, int32(len(ss.templates)-1))
	for _, e := range x.Quasi.Exprs {
		c.expr(e)
	}
	c.markPos(x.Start)
	c.emit(opCall, int32(len(x.Quasi.Exprs)+1))
}

// maxArrayLit bounds the literals built by one opArrayLit from values on
// the stack (longer ones push their elements one by one).
const maxArrayLit = 16

func (c *compiler) arrayLiteral(x *syntax.ArrayLiteral) {
	if n := len(x.Elems); n > 0 && n <= maxArrayLit {
		simple := true
		for _, el := range x.Elems {
			if _, ok := el.(*syntax.SpreadElement); ok || el == nil {
				simple = false
				break
			}
		}
		if simple {
			// the elements, then one instruction that builds the array
			// (nothing can observe the array before it is complete)
			for _, el := range x.Elems {
				c.expr(el)
			}
			c.emit(opArrayLit, int32(n))
			return
		}
	}
	c.emit(opNewArray, int32(len(x.Elems)))
	for _, el := range x.Elems {
		switch e := el.(type) {
		case nil:
			c.emit(opArrayHole)
		case *syntax.SpreadElement:
			c.expr(e.X)
			c.emit(opArraySpread)
		default:
			c.expr(e)
			c.emit(opArrayPush)
		}
	}
}

// propKeyString returns the static key string for a non-computed key.
func propKeyString(k syntax.Expr) (string, bool) {
	switch x := k.(type) {
	case *syntax.Identifier:
		return x.Name, true
	case *syntax.StringLiteral:
		return x.Value, true
	case *syntax.NumberLiteral:
		return numberToString(x.Value), true
	case *syntax.BigIntLiteral:
		return parseBigIntLiteral(x.Digits).String(), true
	}
	return "", false
}

func (c *compiler) objectLiteral(x *syntax.ObjectLiteral) {
	n := 0
	for _, p := range x.Props {
		if p.Kind != syntax.PropSpread && p.Kind != syntax.PropProto {
			n++
		}
	}
	if n > 32 {
		n = 32
	}
	c.emit(opNewObject, int32(n))
	for _, p := range x.Props {
		switch p.Kind {
		case syntax.PropSpread:
			c.expr(p.Value)
			c.emit(opCopyData)
		case syntax.PropProto:
			c.expr(p.Value)
			c.emit(opSetProtoLit)
		case syntax.PropInit:
			if p.Computed {
				c.expr(p.Key)
				c.emit(opToPropertyKey)
				c.expr(p.Value)
				if isAnonFn(p.Value) {
					c.emit(opSetFuncName)
				}
				c.emit(opDefineField)
			} else {
				name, _ := propKeyString(p.Key)
				c.exprNamed(p.Value, name)
				c.emit(opDefineFieldName, c.name(name), c.ic())
			}
		case syntax.PropMethod, syntax.PropGet, syntax.PropSet:
			f := p.Value.(*syntax.FunctionExpr).Func
			kind := int32(dmMethod)
			if p.Kind == syntax.PropGet {
				kind = dmGetter
			} else if p.Kind == syntax.PropSet {
				kind = dmSetter
			}
			if p.Computed {
				c.expr(p.Key)
				c.emit(opToPropertyKey)
				c.closure(f, "")
			} else {
				name, _ := propKeyString(p.Key)
				c.pushString(name)
				c.closure(f, name)
			}
			c.emit(opDefineMethod, kind, 1) // 1 = enumerable
		}
	}
}

// foldNumber evaluates at compile time an expression made only of number
// literals and the numeric unary (- + ~) and binary (+ - * / % ** & | ^ <<
// >> >>>) operators, which cannot have side effects or throw. Obfuscators
// write their constants as such expressions (2840^~-63736^41253), which
// otherwise cost an instruction per operator at every evaluation. Each
// operation is evaluated alone and rounded (float64 conversions), as the
// interpreter does it.
func foldNumber(e syntax.Expr, depth int) (float64, bool) {
	if depth > 40 {
		return 0, false
	}
	switch x := e.(type) {
	case *syntax.NumberLiteral:
		return x.Value, true
	case *syntax.ParenExpr:
		return foldNumber(x.X, depth+1)
	case *syntax.UnaryExpr:
		if x.Op != "-" && x.Op != "+" && x.Op != "~" {
			return 0, false
		}
		v, ok := foldNumber(x.X, depth+1)
		if !ok {
			return 0, false
		}
		switch x.Op {
		case "-":
			return float64(-v), true
		case "~":
			return float64(^toInt32(v)), true
		}
		return v, true
	case *syntax.BinaryExpr:
		switch x.Op {
		case "+", "-", "*", "/", "%", "**", "&", "|", "^", "<<", ">>", ">>>":
		default:
			return 0, false
		}
		a, ok := foldNumber(x.L, depth+1)
		if !ok {
			return 0, false
		}
		b, ok := foldNumber(x.R, depth+1)
		if !ok {
			return 0, false
		}
		if x.Op == "+" {
			return float64(a + b), true
		}
		return numBinop(binaryOp(x.Op), a, b), true // as the interpreter computes it
	}
	return 0, false
}

func (c *compiler) unaryExpr(x *syntax.UnaryExpr) {
	switch x.Op {
	case "typeof":
		if id, ok := x.X.(*syntax.Identifier); ok {
			r := c.resolve(id.Name)
			switch {
			case r.dynamic:
				c.emit(opTypeofName, c.name(id.Name))
				return
			case r.global:
				c.emit(opGetGlobalTypeof, c.name(id.Name))
				c.emit(opTypeof)
				return
			}
		}
		c.expr(x.X)
		c.emit(opTypeof)
	case "delete":
		c.deleteExpr(x.X)
	case "void":
		if _, ok := foldNumber(x.X, 0); ok {
			c.emit(opUndef) // void 0: nothing to evaluate
			return
		}
		c.expr(x.X)
		c.emit(opPop)
		c.emit(opUndef)
	case "!":
		c.expr(x.X)
		c.emit(opNot)
	case "-":
		if n, ok := x.X.(*syntax.NumberLiteral); ok {
			c.pushNumber(-n.Value)
			return
		}
		c.expr(x.X)
		c.emit(opNeg)
	case "+":
		c.expr(x.X)
		c.emit(opPos)
	case "~":
		c.expr(x.X)
		c.emit(opBitNot)
	}
}

func (c *compiler) deleteExpr(e syntax.Expr) {
	switch x := e.(type) {
	case *syntax.Identifier:
		r := c.resolve(x.Name)
		if r.dynamic || r.global {
			c.emit(opDeleteName, c.name(x.Name))
		} else {
			c.emit(opFalse)
		}
	case *syntax.MemberExpr:
		c.expr(x.Object)
		c.markPos(x.Start)
		if x.Computed {
			c.expr(x.Property)
			c.emit(opDeleteElem)
		} else {
			c.emit(opDeleteProp, c.name(x.Property.(*syntax.Identifier).Name))
		}
	case *syntax.OptionalChain:
		end := c.newLabel()
		save := c.optEnd
		c.optEnd = end
		if m, ok := x.X.(*syntax.MemberExpr); ok {
			c.expr(m.Object)
			if m.Optional {
				c.emitJumpOp(opJumpIfNullish, end)
			}
			if m.Computed {
				c.expr(m.Property)
				c.emit(opDeleteElem)
			} else {
				c.emit(opDeleteProp, c.name(m.Property.(*syntax.Identifier).Name))
			}
			// short-circuit yields undefined, but delete a?.b returns true
			c.optEnd = save
			done := c.newLabel()
			c.jump(done)
			c.bind(end)
			c.emit(opPop)
			c.emit(opTrue)
			c.bind(done)
			return
		}
		c.expr(x.X)
		c.optEnd = save
		c.bind(end)
		c.emit(opPop)
		c.emit(opTrue)
	case *syntax.SuperMember:
		c.loadThis()
		c.emit(opPop)
		c.emit(opThrowRef, c.name("Unsupported reference to 'super'"))
		c.emit(opTrue)
	default:
		c.expr(e)
		c.emit(opPop)
		c.emit(opTrue)
	}
}

func binaryOp(op string) int32 {
	switch op {
	case "+":
		return opAdd
	case "-":
		return opSub
	case "*":
		return opMul
	case "/":
		return opDiv
	case "%":
		return opMod
	case "**":
		return opExp
	case "&":
		return opBitAnd
	case "|":
		return opBitOr
	case "^":
		return opBitXor
	case "<<":
		return opShl
	case ">>":
		return opSar
	case ">>>":
		return opShr
	case "==":
		return opEq
	case "!=":
		return opNe
	case "===":
		return opSeq
	case "!==":
		return opSne
	case "<":
		return opLt
	case ">":
		return opGt
	case "<=":
		return opLe
	case ">=":
		return opGe
	case "instanceof":
		return opInstanceOf
	case "in":
		return opIn
	}
	return opNop
}

// operatorChain compiles a binary or logical expression. The left spine of
// operator chains (a + b + c ..., a || b || c ...), which minified code can
// make hundreds of thousands of terms long, is compiled in a loop: only the
// right operands recurse.
func (c *compiler) operatorChain(e syntax.Expr) {
	var spine []syntax.Expr
	for {
		switch x := e.(type) {
		case *syntax.BinaryExpr:
			spine = append(spine, x)
			e = x.L
			continue
		case *syntax.LogicalExpr:
			spine = append(spine, x)
			e = x.L
			continue
		}
		break
	}
	c.expr(e)
	for i := len(spine) - 1; i >= 0; i-- {
		if i&0x3ff == 0 {
			c.an.src.Poll()
		}
		switch x := spine[i].(type) {
		case *syntax.BinaryExpr:
			c.expr(x.R)
			c.markPos(x.Start)
			c.emit(binaryOp(x.Op))
		case *syntax.LogicalExpr:
			end := c.newLabel()
			switch x.Op {
			case "&&":
				c.emitJumpOp(opJumpIfFalseKeep, end)
			case "||":
				c.emitJumpOp(opJumpIfTrueKeep, end)
			default:
				c.emitJumpOp(opJumpIfNotNullishKeep, end)
			}
			c.expr(x.R)
			c.bind(end)
		}
	}
}

// ---- assignment ----

func (c *compiler) assignExpr(x *syntax.AssignExpr, keep bool) {
	if x.Op == "=" {
		switch t := x.Target.(type) {
		case *syntax.Identifier:
			if c.isDynamicName(t.Name) {
				c.emit(opResolveName, c.name(t.Name))
				c.exprNamed(x.Value, t.Name)
				c.markPos(x.Start)
				c.emit(opPutRef, c.name(t.Name), c.strictArg())
				if !keep {
					c.emit(opPop)
				}
				return
			}
			c.exprNamed(x.Value, t.Name)
			if keep {
				c.emit(opDup)
			}
			c.markPos(x.Start)
			c.storeName(t.Name, x.Start)
			return
		case *syntax.MemberExpr:
			c.expr(t.Object)
			if pn, ok := t.Property.(*syntax.PrivateName); ok {
				c.loadPrivateName(pn)
				c.expr(x.Value)
				c.markPos(x.Start)
				c.emit(opPutPrivate)
			} else if t.Computed {
				c.expr(t.Property)
				c.expr(x.Value)
				c.markPos(x.Start)
				c.emit(opPutElem)
			} else {
				c.expr(x.Value)
				c.markPos(x.Start)
				c.emit(opPutProp, c.name(t.Property.(*syntax.Identifier).Name), c.ic())
			}
			if !keep {
				c.emit(opPop)
			}
			return
		case *syntax.SuperMember:
			c.loadThis()
			c.superKey(t)
			c.expr(x.Value)
			c.emit(opPutSuper)
			if !keep {
				c.emit(opPop)
			}
			return
		default:
			// destructuring assignment
			c.expr(x.Value)
			if keep {
				c.emit(opDup)
			}
			c.assignPattern(x.Target)
			return
		}
	}
	logical := x.Op == "&&=" || x.Op == "||=" || x.Op == "??="
	var binop int32
	if !logical {
		binop = binaryOp(x.Op[:len(x.Op)-1])
	}
	jumpOp := func() int32 {
		switch x.Op {
		case "&&=":
			return opJumpIfFalseKeep
		case "||=":
			return opJumpIfTrueKeep
		}
		return opJumpIfNotNullishKeep
	}
	switch t := x.Target.(type) {
	case *syntax.Identifier:
		if c.isDynamicName(t.Name) {
			c.emit(opResolveName, c.name(t.Name))
			c.emit(opGetRef, c.name(t.Name))
			if logical {
				end := c.newLabel()
				done := c.newLabel()
				c.emitJumpOp(jumpOp(), end)
				c.exprNamed(x.Value, t.Name)
				c.markPos(x.Start)
				c.emit(opPutRef, c.name(t.Name), c.strictArg())
				c.jump(done)
				c.bind(end)
				c.emit(opSwap)
				c.emit(opPop)
				c.bind(done)
			} else {
				c.expr(x.Value)
				c.markPos(x.Start)
				c.emit(binop)
				c.emit(opPutRef, c.name(t.Name), c.strictArg())
			}
			break
		}
		c.loadName(t.Name, x.Start)
		if logical {
			end := c.newLabel()
			c.emitJumpOp(jumpOp(), end)
			c.exprNamed(x.Value, t.Name)
			c.emit(opDup)
			c.storeName(t.Name, x.Start)
			c.bind(end)
		} else {
			c.expr(x.Value)
			c.markPos(x.Start)
			c.emit(binop)
			if !keep {
				c.storeName(t.Name, x.Start)
				return
			}
			c.emit(opDup)
			c.storeName(t.Name, x.Start)
		}
	case *syntax.MemberExpr:
		c.expr(t.Object)
		pn, isPriv := t.Property.(*syntax.PrivateName)
		if isPriv {
			c.loadPrivateName(pn)
			c.emit(opDup2)
			c.emit(opGetPrivate)
		} else if t.Computed {
			c.expr(t.Property)
			c.emit(opToPropertyKeyObj)
			c.emit(opDup2)
			c.emit(opGetElem)
		} else {
			c.emit(opDup)
			c.emit(opGetProp, c.name(t.Property.(*syntax.Identifier).Name), c.ic())
		}
		store := func() {
			c.markPos(x.Start)
			if isPriv {
				c.emit(opPutPrivate)
			} else if t.Computed {
				c.emit(opPutElem)
			} else {
				c.emit(opPutProp, c.name(t.Property.(*syntax.Identifier).Name), c.ic())
			}
		}
		if logical {
			end := c.newLabel()
			done := c.newLabel()
			c.emitJumpOp(jumpOp(), end)
			c.expr(x.Value)
			store()
			c.jump(done)
			c.bind(end)
			// [obj (key) old] -> [old]
			if isPriv || t.Computed {
				c.emit(opRot3)
				c.emit(opPop)
				c.emit(opPop)
			} else {
				c.emit(opSwap)
				c.emit(opPop)
			}
			c.bind(done)
		} else {
			c.expr(x.Value)
			c.emit(binop)
			store()
		}
	case *syntax.SuperMember:
		c.loadThis()
		c.superKey(t)
		c.emit(opDup2)
		c.emit(opGetSuper)
		if logical {
			end := c.newLabel()
			done := c.newLabel()
			c.emitJumpOp(jumpOp(), end)
			c.expr(x.Value)
			c.emit(opPutSuper)
			c.jump(done)
			c.bind(end)
			c.emit(opRot3)
			c.emit(opPop)
			c.emit(opPop)
			c.bind(done)
		} else {
			c.expr(x.Value)
			c.emit(binop)
			c.emit(opPutSuper)
		}
	default:
		c.errorf(x.Start, "Invalid left-hand side in assignment")
	}
	if !keep {
		c.emit(opPop)
	}
}

func (c *compiler) updateExpr(x *syntax.UpdateExpr) { c.updateExprKeep(x, true) }

// updateExprKeep compiles ++/--; with keep false the value is not left on
// the stack (statement position).
func (c *compiler) updateExprKeep(x *syntax.UpdateExpr, keep bool) {
	op := opInc
	if x.Op == "--" {
		op = opDec
	}
	switch t := x.X.(type) {
	case *syntax.Identifier:
		if c.isDynamicName(t.Name) {
			c.emit(opResolveName, c.name(t.Name))
			c.emit(opGetRef, c.name(t.Name))
			if x.Prefix {
				c.emit(op)
			} else {
				c.emit(opToNumeric)
				c.emit(opDup)
				c.emit(opRot3)
				c.emit(op)
			}
			c.markPos(x.Start)
			c.emit(opPutRef, c.name(t.Name), c.strictArg())
			if !x.Prefix {
				c.emit(opPop)
			}
			return
		}
		c.loadName(t.Name, x.Start)
		if !keep {
			c.emit(op)
			c.storeName(t.Name, x.Start)
			return
		}
		if x.Prefix {
			c.emit(op)
			c.emit(opDup)
		} else {
			c.emit(opToNumeric)
			c.emit(opDup)
			c.emit(op)
		}
		c.storeName(t.Name, x.Start)
	case *syntax.MemberExpr:
		c.expr(t.Object)
		pn, isPriv := t.Property.(*syntax.PrivateName)
		if isPriv {
			c.loadPrivateName(pn)
			c.emit(opDup2)
			c.emit(opGetPrivate)
		} else if t.Computed {
			c.expr(t.Property)
			c.emit(opToPropertyKeyObj)
			c.emit(opDup2)
			c.emit(opGetElem)
		} else {
			c.emit(opDup)
			c.emit(opGetProp, c.name(t.Property.(*syntax.Identifier).Name), c.ic())
		}
		twoBelow := isPriv || t.Computed
		if x.Prefix {
			c.emit(op)
		} else {
			c.emit(opToNumeric)
			c.emit(opDup)
			if twoBelow {
				c.emit(opRot4)
			} else {
				c.emit(opRot3)
			}
			c.emit(op)
		}
		c.markPos(x.Start)
		if isPriv {
			c.emit(opPutPrivate)
		} else if t.Computed {
			c.emit(opPutElem)
		} else {
			c.emit(opPutProp, c.name(t.Property.(*syntax.Identifier).Name), c.ic())
		}
		if !x.Prefix {
			c.emit(opPop)
		}
	case *syntax.SuperMember:
		c.loadThis()
		c.superKey(t)
		c.emit(opDup2)
		c.emit(opGetSuper)
		if x.Prefix {
			c.emit(op)
		} else {
			c.emit(opToNumeric)
			c.emit(opDup)
			c.emit(opRot4)
			c.emit(op)
		}
		c.emit(opPutSuper)
		if !x.Prefix {
			c.emit(opPop)
		}
	default:
		c.errorf(x.Start, "Invalid left-hand side expression in update operation")
	}
}

// ---- member access and calls ----

func (c *compiler) memberExpr(x *syntax.MemberExpr) {
	c.expr(x.Object)
	if x.Optional {
		c.emitJumpOp(opJumpIfNullish, c.optEnd)
	}
	c.markPos(x.Start)
	switch p := x.Property.(type) {
	case *syntax.PrivateName:
		c.loadPrivateName(p)
		c.emit(opGetPrivate)
	default:
		if x.Computed {
			if n, ok := p.(*syntax.StringLiteral); ok {
				if _, isIdx := arrayIndex(n.Value); !isIdx {
					c.emit(opGetProp, c.name(n.Value), c.ic())
					return
				}
			}
			c.expr(p)
			c.emit(opGetElem)
		} else {
			c.emit(opGetProp, c.name(p.(*syntax.Identifier).Name), c.ic())
		}
	}
}

func hasSpread(args []syntax.Expr) bool {
	for _, a := range args {
		if _, ok := a.(*syntax.SpreadElement); ok {
			return true
		}
	}
	return false
}

func (c *compiler) argsArray(args []syntax.Expr) {
	c.emit(opNewArray, int32(len(args)))
	for _, a := range args {
		if s, ok := a.(*syntax.SpreadElement); ok {
			c.expr(s.X)
			c.emit(opArraySpread)
		} else {
			c.expr(a)
			c.emit(opArrayPush)
		}
	}
}

// calleeAndThis pushes [fn this] for a call.
func (c *compiler) calleeAndThis(callee syntax.Expr) {
	switch x := callee.(type) {
	case *syntax.MemberExpr:
		c.expr(x.Object)
		if x.Optional {
			c.emitJumpOp(opJumpIfNullish, c.optEnd)
		}
		c.markPos(x.Start)
		switch p := x.Property.(type) {
		case *syntax.PrivateName:
			c.emit(opDup)
			c.loadPrivateName(p)
			c.emit(opGetPrivate)
			c.emit(opSwap)
		default:
			if x.Computed {
				c.expr(p)
				c.emit(opGetElemMethod)
			} else {
				c.emit(opGetMethod, c.name(p.(*syntax.Identifier).Name), c.ic())
			}
		}
	case *syntax.SuperMember:
		c.loadThis()
		c.superKey(x)
		c.emit(opGetSuperMethod)
	case *syntax.Identifier:
		r := c.resolve(x.Name)
		if r.dynamic {
			c.emit(opGetNameThis, c.name(x.Name))
			return
		}
		c.expr(x)
		c.emit(opUndef)
	default:
		c.expr(callee)
		c.emit(opUndef)
	}
}

func (c *compiler) calleeName(e syntax.Expr) string {
	switch x := e.(type) {
	case *syntax.Identifier:
		return x.Name
	case *syntax.MemberExpr:
		base := c.calleeName(x.Object)
		switch p := x.Property.(type) {
		case *syntax.Identifier:
			if !x.Computed {
				if base == "" {
					return "(intermediate value)." + p.Name
				}
				return base + "." + p.Name
			}
		case *syntax.PrivateName:
			return base + ".#" + p.Name
		}
		if base == "" {
			return ""
		}
		return base + "[...]"
	case *syntax.ThisExpr:
		return "this"
	case *syntax.SuperMember:
		if id, ok := x.Property.(*syntax.Identifier); ok && !x.Computed {
			return "super." + id.Name
		}
		return "super[...]"
	case *syntax.CallExpr:
		n := c.calleeName(x.Callee)
		if n != "" {
			return n + "(...)"
		}
	}
	return ""
}

func (c *compiler) recordCallName(pc int, e syntax.Expr) {
	n := c.calleeName(e)
	if n == "" {
		return
	}
	cn := c.fc.callNames
	if k := len(cn); k > 0 && int(cn[k-1].pc) >= pc {
		// out of order (should not happen): keep the slice sorted
		i := sort.Search(k, func(i int) bool { return int(cn[i].pc) >= pc })
		if i < k && int(cn[i].pc) == pc {
			cn[i].name = n
			return
		}
		cn = append(cn, callName{})
		copy(cn[i+1:], cn[i:])
		cn[i] = callName{int32(pc), n}
		c.fc.callNames = cn
		return
	}
	c.fc.callNames = append(cn, callName{int32(pc), n})
}

func (c *compiler) callExpr(x *syntax.CallExpr) {
	// direct eval
	if id, ok := x.Callee.(*syntax.Identifier); ok && id.Name == "eval" && !x.Optional && !hasSpread(x.Args) {
		c.loadName("eval", id.Start)
		c.emit(opUndef)
		for _, a := range x.Args {
			c.expr(a)
		}
		c.markPos(x.Start)
		c.emit(opCallEval, int32(len(x.Args)))
		return
	}
	if oc, ok := x.Callee.(*syntax.OptionalChain); ok {
		// (a?.b)() : the reference keeps its base as this value
		switch oc.X.(type) {
		case *syntax.MemberExpr, *syntax.SuperMember:
			end := c.newLabel()
			done := c.newLabel()
			save := c.optEnd
			c.optEnd = end
			c.calleeAndThis(oc.X)
			c.optEnd = save
			c.jump(done)
			c.bind(end)
			c.emit(opUndef)
			c.bind(done)
		default:
			c.expr(oc)
			c.emit(opUndef)
		}
	} else {
		c.calleeAndThis(x.Callee)
	}
	if x.Optional {
		c.emitJumpOp(opJumpIfNullishCall, c.optEnd)
	}
	c.markPos(x.Start)
	if hasSpread(x.Args) {
		c.argsArray(x.Args)
		pc := c.emit(opCallSpread)
		c.recordCallName(pc, x.Callee)
		return
	}
	for _, a := range x.Args {
		c.expr(a)
	}
	c.markPos(x.Start)
	pc := c.emit(opCall, int32(len(x.Args)))
	c.recordCallName(pc, x.Callee)
}

func (c *compiler) newExpr(x *syntax.NewExpr) {
	c.expr(x.Callee)
	if hasSpread(x.Args) {
		c.argsArray(x.Args)
		c.markPos(x.Start)
		pc := c.emit(opNewSpread)
		c.recordCallName(pc, x.Callee)
		return
	}
	for _, a := range x.Args {
		c.expr(a)
	}
	c.markPos(x.Start)
	pc := c.emit(opNew, int32(len(x.Args)))
	c.recordCallName(pc, x.Callee)
}

func (c *compiler) loadPrivateName(pn *syntax.PrivateName) {
	r := c.resolve("#" + pn.Name)
	if r.b == nil {
		if r.dynamic || r.global {
			// eval code inside a class body: look up by name
			c.emit(opGetName, c.name("#"+pn.Name))
			return
		}
		c.errorf(pn.Start, "Private field '#"+pn.Name+"' must be declared in an enclosing class")
	}
	c.loadBinding(r.b, false)
}

// ---- generators ----

func (c *compiler) yieldExpr(x *syntax.YieldExpr) {
	if x.Delegate {
		c.yieldDelegate(x)
		return
	}
	if x.X != nil {
		c.expr(x.X)
	} else {
		c.emit(opUndef)
	}
	c.markPos(x.Start)
	if c.fc.isAsync {
		c.emit(opAwait)
		c.emit(opResumeAwait)
	}
	c.emit(opYield)
	next := c.newLabel()
	c.emitJumpOp(opResumeGen, next)
	// return completion: value on stack
	if c.fc.isAsync {
		c.emit(opAwait)
		c.emit(opResumeAwait)
	}
	c.emitReturn()
	c.bind(next)
}

func (c *compiler) yieldDelegate(x *syntax.YieldExpr) {
	async := c.fc.isAsync
	c.expr(x.X)
	c.markPos(x.Start)
	if async {
		c.emit(opGetAsyncIterator)
	} else {
		c.emit(opGetIterator)
	}
	r := c.allocRegs(4)
	c.emit(opPutLocal, int32(r+1))
	c.emit(opPutLocal, int32(r))
	c.emit(opInt, resumeNext)
	c.emit(opPutLocal, int32(r+3))
	c.emit(opUndef) // received
	loop := c.newLabel()
	done := c.newLabel()
	c.bind(loop)
	c.emit(opDelegateCall, int32(r), 0)
	if async {
		c.emit(opAwait)
		c.emit(opResumeAwait)
	}
	c.emitJumpOp(opDelegateCheck, done, int32(r))
	if async {
		c.emit(opGetProp, c.name("value"), c.ic())
		c.emit(opYield)
	} else {
		c.emit(opYieldRaw)
	}
	// resumed: [received mode]
	c.emit(opPutLocal, int32(r+3))
	c.jump(loop)
	c.bind(done)
	// value on stack; if mode was return, perform return
	after := c.newLabel()
	retL := c.newLabel()
	c.emitJumpOp(opJumpIfEqInt, retL, int32(r+3), resumeReturn)
	c.jump(after)
	c.bind(retL)
	if async {
		c.emit(opAwait)
		c.emit(opResumeAwait)
	}
	c.emitReturn()
	c.bind(after)
	c.freeRegs(r)
}
