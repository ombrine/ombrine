package js

import (
	"browser/js/syntax"
)

// closure compiles f and emits code creating a closure.
func (c *compiler) closure(f *syntax.Function, name string) {
	code := c.compileFunction(f, name)
	c.fc.funcs = append(c.fc.funcs, code)
	c.emit(opClosure, int32(len(c.fc.funcs)-1))
}

func (c *compiler) compileFunction(f *syntax.Function, name string) *FuncCode {
	fs := c.an.funcs[f]
	if fs == nil {
		c.errorf(f.Start, "internal error: function not analyzed")
	}
	if name == syntax.DefaultBinding {
		name = "default"
	}
	if c.lazyOK(f, fs) {
		return c.lazyStub(f, fs, name)
	}
	fc := newCompiler(c.an, c, fs)
	fc.noLazy = c.noLazy
	return fc.functionBody(f, fs, name)
}

// functionBody compiles f (analyzed as fs) with the fresh compiler fc.
func (fc *compiler) functionBody(f *syntax.Function, fs *funcScope, name string) *FuncCode {
	fc.strict = fs.strict
	code := fc.fc
	setFuncShape(code, f, fs, name)
	top := fs.top
	fc.scope = top
	fc.markPos(f.Start)
	fc.allocScope(top)
	if fs.isModule {
		// the module environment is created when the module is linked
		code.rare().moduleDesc = top.desc
	} else if top.hasEnv {
		fc.emit(opPushScope, fc.descIndex(top))
	}
	if fs.mappedArgs {
		argMap := make([]int32, len(f.Params))
		for i := range argMap {
			argMap[i] = -1
		}
		for i, p := range f.Params {
			if id, ok := p.(*syntax.Identifier); ok {
				if b := top.lookup(id.Name); b != nil && b.kind == bParam && b.loc == locEnv && int(b.paramIdx) == i {
					argMap[i] = int32(b.index)
				}
			}
		}
		code.rare().argMap = argMap
	}
	// top-level lexical bindings kept in registers start in the TDZ
	for _, b := range top.order {
		if b.loc == locReg && b.isLexical() && !b.noTDZInit() {
			fc.emit(opEmpty)
			fc.emit(opPutLocal, int32(b.index))
		}
	}
	fc.initPseudoBindings()
	if f.Kind == syntax.FuncClassFieldInit {
		fc.fieldInitBody(f)
	} else {
		fc.params(f)
		code.paramsEnd = int32(len(fc.code))
		if !f.SimpleParams {
			// names a direct eval in parameter expressions may not redeclare
			var paramNames []string
			if f.Kind != syntax.FuncArrow {
				paramNames = append(paramNames, "arguments")
			}
			for _, p := range f.Params {
				syntax.BoundNames(p, func(id *syntax.Identifier) { paramNames = append(paramNames, id.Name) })
			}
			if f.Rest != nil {
				syntax.BoundNames(f.Rest, func(id *syntax.Identifier) { paramNames = append(paramNames, id.Name) })
			}
			if paramNames != nil {
				code.rare().paramNames = paramNames
			}
		}
		if f.Generator {
			fc.emit(opInitialYield)
		}
		if fs.isModule {
			// hoisted functions are instantiated at link time
			for _, hf := range top.funcDecls {
				fcode := fc.compileFunction(hf, hf.Name.Name)
				fc.fc.funcs = append(fc.fc.funcs, fcode)
				b := top.lookup(hf.Name.Name)
				r := code.rare()
				r.moduleFuncs = append(r.moduleFuncs, moduleFunc{fn: int32(len(fc.fc.funcs) - 1), slot: int32(b.index)})
			}
		} else {
			fc.instantiateFunctions(top)
		}
		if f.ExprBody != nil {
			fc.expr(f.ExprBody)
			fc.emitReturn()
		} else {
			fc.stmts(f.Body)
		}
	}
	fc.emit(opUndef)
	fc.emitReturn()
	fc.finish()
	if fs.argsB != nil && fs.argsB.loc != locNone {
		code.needsArgs = true
	}
	return code
}

func (c *compiler) params(f *syntax.Function) {
	top := c.fs.top
	if f.SimpleParams {
		for i, p := range f.Params {
			id := p.(*syntax.Identifier)
			b := top.lookup(id.Name)
			if b == nil || b.kind != bParam {
				continue
			}
			if b.loc == locEnv && int(b.paramIdx) == i {
				c.emit(opGetArg, int32(i))
				c.storeBinding(b, true)
			}
		}
		return
	}
	defer func() { c.paramTDZ = nil }()
	tdzCount := make(map[*binding]int, len(f.Params)+1)
	c.paramTDZ = make(map[*binding]bool, len(f.Params)+1)
	addTDZ := func(id *syntax.Identifier) {
		if b := top.lookup(id.Name); b != nil && b.kind == bParam {
			tdzCount[b]++
			c.paramTDZ[b] = true
		}
	}
	dropTDZ := func(id *syntax.Identifier) {
		if b := top.lookup(id.Name); b != nil && b.kind == bParam {
			if tdzCount[b] > 1 {
				tdzCount[b]--
			} else {
				delete(tdzCount, b)
				delete(c.paramTDZ, b)
			}
		}
	}
	for i, q := range f.Params {
		if i&255 == 255 {
			c.an.src.Poll()
		}
		syntax.BoundNames(q, addTDZ)
	}
	if f.Rest != nil {
		syntax.BoundNames(f.Rest, addTDZ)
	}
	for i, p := range f.Params {
		if i&255 == 255 {
			c.an.src.Poll()
		}
		switch t := p.(type) {
		case *syntax.Identifier:
			b := top.lookup(t.Name)
			dropTDZ(t)
			if b.loc == locArg && b.index == i {
				continue
			}
			c.emit(opGetArg, int32(i))
			c.storeBinding(b, true)
		case *syntax.AssignPattern:
			c.emit(opGetArg, int32(i))
			l := c.newLabel()
			c.emitJumpOp(opJumpIfNotUndef, l)
			name := ""
			if id, ok := t.Target.(*syntax.Identifier); ok {
				name = id.Name
			}
			c.exprNamed(t.Default, name)
			c.bind(l)
			// names bound by this parameter's pattern are initialized
			// progressively while it is destructured
			syntax.BoundNames(t.Target, dropTDZ)
			c.patSite = patSite{set: true, kind: siteDestruct, text: intermediateValue + intermediateValue + intermediateValue}
			c.destructure(t.Target, "param")
		default:
			syntax.BoundNames(p, dropTDZ)
			c.emit(opGetArg, int32(i))
			c.patSite = patSite{set: true, kind: siteDestruct}
			c.destructure(p, "param")
		}
	}
	c.paramTDZ = nil
	if f.Rest != nil {
		c.emit(opRestArgs, int32(len(f.Params)))
		c.destructure(f.Rest, "param")
	}
}

// ---- destructuring ----

// bindPattern binds the value on the stack to a declaration pattern.
func (c *compiler) bindPattern(p syntax.Pattern, kind string) { c.destructure(p, kind) }

// assignPattern assigns the value on the stack to an assignment pattern.
func (c *compiler) assignPattern(p syntax.Pattern) { c.destructure(p, "") }

// destructure consumes the value on the stack. kind is "" for assignment,
// else the declaration kind ("var", "let", "const", "param").
func (c *compiler) destructure(p syntax.Pattern, kind string) {
	c.enter()
	defer c.leave()
	site := c.patSite
	c.patSite = patSite{}
	switch t := p.(type) {
	case *syntax.Identifier:
		if kind == "" {
			c.storeName(t.Name, t.Start)
		} else if kind == "param" {
			r := c.resolve(t.Name)
			if r.b != nil {
				c.storeBinding(r.b, true)
			} else {
				c.initName(t.Name, "let")
			}
		} else {
			c.initName(t.Name, kind)
		}
	case *syntax.MemberExpr:
		// value on stack; evaluate target object
		c.expr(t.Object)
		if pn, ok := t.Property.(*syntax.PrivateName); ok {
			c.loadPrivateName(pn)
			c.emit(opRot3)
			c.emit(opRot3)
			c.emit(opPutPrivate)
		} else if t.Computed {
			c.expr(t.Property)
			c.emit(opRot3)
			c.emit(opRot3)
			c.emit(opPutElem)
		} else {
			c.emit(opSwap)
			c.emit(opPutProp, c.name(t.Property.(*syntax.Identifier).Name), c.ic())
		}
		c.emit(opPop)
	case *syntax.SuperMember:
		c.loadThis()
		c.superKey(t)
		c.emit(opRot3)
		c.emit(opRot3)
		c.emit(opPutSuper)
		c.emit(opPop)
	case *syntax.AssignPattern:
		l := c.newLabel()
		c.emitJumpOp(opJumpIfNotUndef, l)
		name := ""
		if id, ok := t.Target.(*syntax.Identifier); ok {
			name = id.Name
		}
		c.exprNamed(t.Default, name)
		c.bind(l)
		if _, ok := t.Target.(*syntax.ObjectPattern); ok {
			// V8 names the value after the default's source
			c.patSite = patSite{set: true, kind: siteDestruct, text: siteText(c.an.src.Text, t.Default, false)}
		}
		c.destructure(t.Target, kind)
	case *syntax.ObjectPattern:
		c.patSite = site
		c.objectPattern(t, kind)
	case *syntax.ArrayPattern:
		c.patSite = site
		c.arrayPattern(t, kind)
	case *syntax.ParenExpr:
		c.destructure(t.X.(syntax.Pattern), kind)
	default:
		c.errorf(p.Pos(), "Invalid destructuring target")
	}
}

func (c *compiler) objectPattern(t *syntax.ObjectPattern, kind string) {
	site := c.patSite
	c.patSite = patSite{}
	c.recordDestruct(c.emit(opCheckCoercible), t, site)
	saveRegs := c.nextReg
	var keyRegs []int
	for _, pr := range t.Props {
		c.emit(opDup)
		if pr.Computed {
			c.expr(pr.Key)
			c.emit(opToPropertyKey)
			if t.Rest != nil {
				r := c.allocReg()
				keyRegs = append(keyRegs, r)
				c.emit(opDup)
				c.emit(opPutLocal, int32(r))
			}
			c.emit(opGetElem)
		} else {
			name, _ := propKeyString(pr.Key)
			c.emit(opGetProp, c.name(name), c.ic())
		}
		c.destructure(pr.Value, kind)
	}
	if t.Rest != nil {
		c.emit(opDup)
		ki := 0
		for _, pr := range t.Props {
			if pr.Computed {
				c.emit(opGetLocal, int32(keyRegs[ki]))
				ki++
			} else {
				name, _ := propKeyString(pr.Key)
				c.pushString(name)
			}
		}
		c.emit(opCopyDataExcl, int32(len(t.Props)))
		c.destructure(t.Rest, kind)
	}
	c.emit(opPop)
	c.freeRegs(saveRegs)
}

func (c *compiler) arrayPattern(t *syntax.ArrayPattern, kind string) {
	site := c.patSite
	c.patSite = patSite{}
	if pc := c.emit(opGetIteratorV); site.set && site.kind != siteDestruct {
		c.recordSite(pc, site.text, siteAux(site.kind, -1))
	}
	r := c.allocRegs(3)
	c.emit(opPutLocal, int32(r+1))
	c.emit(opPutLocal, int32(r))
	c.emit(opFalse)
	c.emit(opPutLocal, int32(r+2))
	handler := c.newLabel()
	end := c.newLabel()
	c.emitJumpOp(opTryEnter, handler)
	c.ctl = &control{kind: ctlTry, parent: c.ctl, iterReg: -1}
	for _, el := range t.Elems {
		if kind == "" && el != nil && c.refTargetElem(el, func() { c.emit(opDestructStep, int32(r)) }) {
			continue
		}
		c.emit(opDestructStep, int32(r))
		if el == nil {
			c.emit(opPop)
			continue
		}
		c.destructure(el, kind)
	}
	if t.Rest != nil {
		if !(kind == "" && c.refTargetElem(t.Rest, func() { c.emit(opDestructRest, int32(r)) })) {
			c.emit(opDestructRest, int32(r))
			c.destructure(t.Rest, kind)
		}
	}
	c.ctl = c.ctl.parent
	c.emit(opTryExit)
	c.emit(opDestructClose, int32(r))
	c.jump(end)
	c.bind(handler)
	c.emit(opIterCloseQuiet, int32(r))
	c.emit(opThrow)
	c.bind(end)
	c.freeRegs(r)
}

// refTargetElem compiles an array assignment element whose target is a
// property reference: the reference (object and key) is evaluated before
// the iterator is stepped (by step, which pushes the value), as the spec
// orders it. It reports false (emitting nothing) for other targets.
func (c *compiler) refTargetElem(el syntax.Pattern, step func()) bool {
	target, def := el, syntax.Expr(nil)
	if ap, ok := el.(*syntax.AssignPattern); ok {
		target, def = ap.Target, ap.Default
	}
	for {
		pe, ok := target.(*syntax.ParenExpr)
		if !ok {
			break
		}
		inner, ok := pe.X.(syntax.Pattern)
		if !ok {
			return false
		}
		target = inner
	}
	var store func()
	switch t := target.(type) {
	case *syntax.MemberExpr:
		c.expr(t.Object)
		if pn, ok := t.Property.(*syntax.PrivateName); ok {
			c.loadPrivateName(pn)
			store = func() { c.emit(opPutPrivate) }
		} else if t.Computed {
			c.expr(t.Property)
			store = func() { c.emit(opPutElem) }
		} else {
			name := t.Property.(*syntax.Identifier).Name
			store = func() { c.emit(opPutProp, c.name(name), c.ic()) }
		}
	case *syntax.SuperMember:
		c.loadThis()
		c.superKey(t)
		store = func() { c.emit(opPutSuper) }
	default:
		return false
	}
	step()
	if def != nil {
		l := c.newLabel()
		c.emitJumpOp(opJumpIfNotUndef, l)
		c.expr(def)
		c.bind(l)
	}
	store()
	c.emit(opPop)
	return true
}

// ---- classes ----

func (c *compiler) classExpr(cl *syntax.Class, name string) {
	if name == syntax.DefaultBinding {
		name = "default"
	}
	ci := c.an.classes[cl]
	cs := ci.scope
	saveStrict := c.strict
	c.strict = true
	c.markPos(cl.Start)
	c.enterScope(cs)
	c.classStack = append(c.classStack, &classCtx{c: cl, ci: ci})
	// private names (declaration order)
	for _, b := range cs.order {
		if b.kind == bPrivate {
			c.emit(opNewPrivateName, c.name(b.name))
			c.storeBinding(b, true)
		}
	}
	flags := int32(0)
	if cl.Super != nil {
		c.expr(cl.Super)
	} else {
		flags |= 1
	}
	// constructor
	var ctorCode *FuncCode
	if cl.Ctor != nil {
		ctorCode = c.compileFunction(cl.Ctor, name)
	} else {
		ctorCode = c.defaultCtor(cl, name)
	}
	ctorCode.srcStart, ctorCode.srcEnd = cl.Start, cl.End
	c.fc.funcs = append(c.fc.funcs, ctorCode)
	if cl.Super == nil {
		c.emit(opClass, int32(len(c.fc.funcs)-1), flags)
	} else {
		c.emit(opClass, int32(len(c.fc.funcs)-1), flags)
		// opClass pops heritage and pushes ctor proto
	}
	// stack: [ctor proto]
	for _, m := range cl.Members {
		switch m.Kind {
		case syntax.MemberField:
			if m.Computed {
				c.expr(m.Key)
				c.emit(opToPropertyKey)
				c.storeBinding(ci.fieldKeys[m], true)
			}
			continue
		case syntax.MemberStaticBlock:
			continue
		}
		if m.Static {
			c.emit(opPick, 1)
		} else {
			c.emit(opDup)
		}
		kind := int32(dmMethod)
		prefix := ""
		if m.Kind == syntax.MemberGetter {
			kind = dmGetter
			prefix = "get "
		} else if m.Kind == syntax.MemberSetter {
			kind = dmSetter
			prefix = "set "
		}
		if pn, ok := m.Key.(*syntax.PrivateName); ok {
			c.closure(m.Func, prefix+"#"+pn.Name)
			c.emit(opSwap)
			c.emit(opSetHome)
			c.storeBinding(ci.privMethods[m], true)
			continue
		}
		if m.Computed {
			c.expr(m.Key)
			c.emit(opToPropertyKey)
			c.closure(m.Func, "")
		} else {
			kn, _ := propKeyString(m.Key)
			c.pushString(kn)
			c.closure(m.Func, kn)
		}
		c.emit(opDefineMethod, kind, 0)
		c.emit(opPop)
	}
	if ci.fieldInit != nil {
		c.closure(ci.fieldInit, "<instance_members_initializer>")
		c.emit(opSetClassFields)
	}
	c.emit(opPop) // proto
	// inner class name binding
	if cl.Name != nil {
		if b := cs.lookup(cl.Name.Name); b != nil {
			c.emit(opDup)
			c.storeBinding(b, true)
		}
	}
	if ci.staticInit != nil {
		c.emit(opDup)
		c.closure(ci.staticInit, "<static_initializer>")
		c.emit(opSwap)
		c.emit(opCallInit)
	}
	c.classStack = c.classStack[:len(c.classStack)-1]
	c.exitScope(cs)
	c.strict = saveStrict
}

// defaultCtor synthesizes an implicit class constructor.
func (c *compiler) defaultCtor(cl *syntax.Class, name string) *FuncCode {
	fc := newFuncCode(c.an.src, nil)
	fc.name, fc.strict, fc.isClassCtor, fc.isMethod = name, true, true, true
	fc.kind, fc.isDefaultCtor, fc.simpleParams = syntax.FuncClassConstructor, true, true
	if cl.Super != nil {
		fc.isDerived = true
		fc.kind = syntax.FuncDerivedConstructor
		fc.code = []int32{opNewTarget, opSuperCallFwd, opInitFields, opReturn}
		fc.maxStack = 4
	} else {
		fc.code = []int32{opUndef, opReturn}
		fc.maxStack = 2
	}
	fc.lines = []pcPos{{0, int32(cl.Start)}}
	fc.seal()
	return fc
}

// fieldInitBody compiles the body of a synthetic field initializer.
func (c *compiler) fieldInitBody(f *syntax.Function) {
	cl := f.Class
	ci := c.an.classes[cl]
	static := ci.staticInit == f
	// private methods / accessors first
	for _, m := range cl.Members {
		if m.Static != static || m.Kind == syntax.MemberField || m.Kind == syntax.MemberStaticBlock {
			continue
		}
		pn, ok := m.Key.(*syntax.PrivateName)
		if !ok {
			continue
		}
		c.emit(opThis)
		c.loadPrivateName(pn)
		c.resolveAndLoad(ci.privMethods[m])
		kind := int32(1)
		if m.Kind == syntax.MemberGetter {
			kind = 2
		} else if m.Kind == syntax.MemberSetter {
			kind = 3
		}
		c.emit(opAddPrivMethod, kind)
		c.emit(opPop)
	}
	for _, m := range cl.Members {
		if m.Static != static {
			continue
		}
		switch m.Kind {
		case syntax.MemberStaticBlock:
			if !static {
				continue
			}
			c.closure(m.Func, "")
			c.emit(opThis)
			c.emit(opCallInit)
		case syntax.MemberField:
			c.markPos(m.Start)
			c.emit(opThis)
			name := ""
			if pn, ok := m.Key.(*syntax.PrivateName); ok {
				c.loadPrivateName(pn)
				name = "#" + pn.Name
				if m.Init != nil {
					c.exprNamed(m.Init, name)
				} else {
					c.emit(opUndef)
				}
				c.emit(opDefPrivate)
				c.emit(opPop)
				continue
			}
			if m.Computed {
				c.resolveAndLoad(ci.fieldKeys[m])
			} else {
				name, _ = propKeyString(m.Key)
				c.pushString(name)
			}
			if m.Init != nil {
				if m.Computed && isAnonFn(m.Init) {
					c.expr(m.Init)
					c.emit(opSetFuncName)
				} else {
					c.exprNamed(m.Init, name)
				}
			} else {
				c.emit(opUndef)
			}
			c.emit(opDefineField)
			c.emit(opPop)
		}
	}
}

// resolveAndLoad loads a binding from an enclosing scope by identity.
func (c *compiler) resolveAndLoad(b *binding) {
	r := c.resolve(b.name)
	if r.b != b {
		c.errorf(0, "internal error: hidden binding not visible")
	}
	c.loadBinding(b, false)
}
