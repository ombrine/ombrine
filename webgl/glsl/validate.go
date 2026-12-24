package glsl

// Post-parse validation: call graph (recursion, call depth), static use,
// and the GLSL ES 1.00 Appendix A restrictions WebGL enforces.

func walkExpr(e *expr, f func(e *expr) bool) {
	if e == nil {
		return
	}
	if !f(e) {
		return
	}
	for _, a := range e.args {
		walkExpr(a, f)
	}
}

// walkStmt visits statements and their expressions.
func walkStmt(s *stmt, fs func(s *stmt) bool, fe func(e *expr) bool) {
	if s == nil {
		return
	}
	if fs != nil && !fs(s) {
		return
	}
	if fe != nil {
		for _, d := range s.decls {
			walkExpr(d.init, fe)
		}
		if s.cdecl != nil {
			walkExpr(s.cdecl.init, fe)
		}
		walkExpr(s.e, fe)
		walkExpr(s.inc, fe)
	}
	walkStmt(s.init, fs, fe)
	for _, c := range s.body {
		walkStmt(c, fs, fe)
	}
	walkStmt(s.then, fs, fe)
	walkStmt(s.els, fs, fe)
}

func validate(c *checker, u *unit) {
	c.checkCallGraph(u)
	c.markStaticUse(u)
	if u.version == 100 {
		// Every function body (reachable or not) and every global
		// initializer must follow Appendix A, as in ANGLE.
		for _, d := range u.globals {
			if d.init != nil {
				walkExpr(d.init, func(x *expr) bool {
					if x.kind == eIndex {
						c.checkIndexA(x)
					}
					return true
				})
			}
		}
		for _, f := range u.funcs {
			if f.body != nil || f == u.main {
				c.appendixA(f)
			}
		}
	}
	if u.stage == stFragment && u.version == 300 {
		c.checkFragOutputs(u)
	}
	c.checkUniformPacking(u)
}

// checkUniformPacking applies the Appendix A.7 packing rules to the
// statically used default-block uniforms of this stage (ANGLE does this
// at compile time).
func (c *checker) checkUniformPacking(u *unit) {
	var pv []packVar
	samplers := 0
	cache := c.layCache()
	for _, v := range u.vars {
		if isDefaultUniform(v) && v.active {
			pv = expandPack(v.t, pv)
			samplers += layoutOf(v.t, cache).nS
		}
	}
	max, lim := c.lim.MaxFragmentUniformVectors, c.lim.MaxTextureImageUnits
	if u.stage == stVertex {
		max, lim = c.lim.MaxVertexUniformVectors, c.lim.MaxVertexTextureImageUnits
	}
	if !packFits(pv, max) {
		c.errorAt(pos{}, "", "too many uniforms")
	}
	if samplers > lim {
		c.errorAt(pos{}, "", "too many samplers")
	}
	if u.version == 100 {
		var vv []packVar
		for _, v := range u.vars {
			if (v.storage == sqVaryingOut || v.storage == sqVaryingIn) && v.active {
				vv = expandPack(v.t, vv)
			}
		}
		if !packFits(vv, c.lim.MaxVaryingVectors) {
			c.errorAt(pos{}, "", "too many varyings")
		}
	}
}

// checkCallGraph rejects recursion and too deep call chains.
func (c *checker) checkCallGraph(u *unit) {
	const (
		white = iota
		grey
		black
	)
	color := map[*function]int{}
	depth := map[*function]int{}
	var visit func(f *function, d int) int
	visit = func(f *function, d int) int {
		if d > c.lim.MaxCallStackDepth+1 {
			c.errorAt(f.p, f.name, "Call stack too deep (larger than %d)", c.lim.MaxCallStackDepth)
		}
		switch color[f] {
		case grey:
			c.errorAt(f.p, f.name, "Function recursion detected")
		case black:
			return depth[f]
		}
		color[f] = grey
		m := 0
		for _, g := range f.calls {
			if x := visit(g, d+1); x > m {
				m = x
			}
		}
		color[f] = black
		depth[f] = m + 1
		return m + 1
	}
	for _, f := range u.funcs {
		if color[f] == white {
			visit(f, 1)
		}
	}
	if u.main != nil && depth[u.main] > c.lim.MaxCallStackDepth {
		c.errorAt(u.main.p, "main", "Call stack too deep (larger than %d)", c.lim.MaxCallStackDepth)
	}
	// reachability
	for _, f := range u.funcs {
		f.used = false
	}
	var mark func(f *function)
	mark = func(f *function) {
		if f.used {
			return
		}
		f.used = true
		for _, g := range f.calls {
			mark(g)
		}
	}
	if u.main != nil {
		mark(u.main)
	}
	// global initializers may call functions (ES3 const initializers only
	// call built-ins), nothing to add.
}

// markStaticUse sets variable.active for variables referenced from code
// reachable from main (and global initializers).
func (c *checker) markStaticUse(u *unit) {
	fe := func(e *expr) bool {
		if e.kind == eVar {
			v := e.v
			v.active = true
			if v.block != nil {
				v.block.used = true
				if v.blockMem >= 0 {
					v.block.memUsed[v.blockMem] = true
				}
			}
		}
		if e.kind == eField && e.args[0].t.blk != nil {
			e.args[0].t.blk.memUsed[e.field] = true
		}
		return true
	}
	for _, f := range u.funcs {
		if f.used && f.body != nil {
			walkStmt(f.body, nil, fe)
		}
	}
	for _, g := range u.globals {
		walkExpr(g.init, fe)
	}
}

// ---- Appendix A ----

type loopInfo struct {
	idx *variable
}

func (c *checker) appendixA(f *function) {
	var loops []*variable
	var vs func(s *stmt)
	checkIdxWrite := func(e *expr) {
		walkExpr(e, func(x *expr) bool {
			switch x.kind {
			case eAssign:
				if v := x.args[0].rootVar(); v != nil && v.loopIndex && c.isActiveLoopIdx(loops, v) {
					c.errorAt(x.p, v.name, "Loop index cannot be statically assigned to within the body of the loop")
				}
			case eUnary:
				if x.op == "++" || x.op == "--" || x.op == "post++" || x.op == "post--" {
					if v := x.args[0].rootVar(); v != nil && v.loopIndex && c.isActiveLoopIdx(loops, v) {
						c.errorAt(x.p, v.name, "Loop index cannot be statically assigned to within the body of the loop")
					}
				}
			case eCall:
				for i, a := range x.args {
					st := x.fn.params[i].storage
					if st == sqParamOut || st == sqParamInOut {
						if v := a.rootVar(); v != nil && v.loopIndex && c.isActiveLoopIdx(loops, v) {
							c.errorAt(x.p, v.name, "Loop index cannot be used as argument to a function out or inout parameter")
						}
					}
				}
			case eBuiltin:
				for i, a := range x.args {
					if x.bi.out[i] {
						if v := a.rootVar(); v != nil && v.loopIndex && c.isActiveLoopIdx(loops, v) {
							c.errorAt(x.p, v.name, "Loop index cannot be used as argument to a function out or inout parameter")
						}
					}
				}
			case eIndex:
				c.checkIndexA(x)
			}
			return true
		})
	}
	vs = func(s *stmt) {
		if s == nil {
			return
		}
		switch s.kind {
		case sFor:
			idx := c.checkForHeader(s)
			loops = append(loops, idx)
			vs(s.then)
			loops = loops[:len(loops)-1]
			return
		case sWhile, sDo:
			c.errorAt(s.p, "", "This type of loop is not allowed")
		}
		for _, d := range s.decls {
			checkIdxWrite(d.init)
		}
		checkIdxWrite(s.e)
		vs(s.init)
		for _, b := range s.body {
			vs(b)
		}
		vs(s.then)
		vs(s.els)
	}
	vs(f.body)
}

func (c *checker) isActiveLoopIdx(loops []*variable, v *variable) bool {
	for _, l := range loops {
		if l == v {
			return true
		}
	}
	return false
}

// checkForHeader validates an ES 1.00 for-loop header and returns the
// loop index.
func (c *checker) checkForHeader(s *stmt) *variable {
	bad := func(msg string) {
		c.errorAt(s.p, "for", "%s", msg)
	}
	if s.init == nil || s.init.kind != sDecl || len(s.init.decls) != 1 {
		bad("Invalid init declaration in for loop")
	}
	d := s.init.decls[0]
	v := d.v
	if !(v.t.equal(tyInt) || v.t.equal(tyFloat)) {
		bad("Invalid type for loop index")
	}
	if d.init == nil || d.init.cv == nil {
		bad("Loop index cannot be initialized with non-constant expression")
	}
	v.loopIndex = true
	// condition
	if s.cdecl != nil || s.e == nil {
		bad("Invalid condition in for loop")
	}
	cond := s.e
	if cond.kind != eBinary {
		bad("Invalid relational operator in for loop condition")
	}
	switch cond.op {
	case "<", ">", "<=", ">=", "==", "!=":
	default:
		bad("Invalid relational operator in for loop condition")
	}
	if cond.args[0].kind != eVar || cond.args[0].v != v {
		bad("Expected loop index on the left side of the condition")
	}
	if cond.args[1].cv == nil {
		bad("Loop index cannot be compared with non-constant expression")
	}
	// expression
	inc := s.inc
	if inc == nil {
		bad("Missing for-loop expression")
	}
	ok := false
	switch inc.kind {
	case eUnary:
		ok = (inc.op == "++" || inc.op == "--" || inc.op == "post++" || inc.op == "post--") && inc.args[0].kind == eVar && inc.args[0].v == v
	case eAssign:
		ok = (inc.op == "+=" || inc.op == "-=") && inc.args[0].kind == eVar && inc.args[0].v == v && inc.args[1].cv != nil
	}
	if !ok {
		bad("Invalid expression in for loop")
	}
	return v
}

// isConstIndexExpr: constant expressions and loop indices.
func isConstIndexExpr(e *expr) bool {
	ok := true
	walkExpr(e, func(x *expr) bool {
		if x.cv != nil {
			return false
		}
		switch x.kind {
		case eVar:
			if !x.v.loopIndex {
				ok = false
			}
		case eAssign, eCall:
			ok = false
		case eUnary:
			if x.op == "++" || x.op == "--" || x.op == "post++" || x.op == "post--" {
				ok = false
			}
		case eBuiltin:
			if x.bi.tex {
				ok = false
			}
		}
		return ok
	})
	return ok
}

func (c *checker) checkIndexA(x *expr) {
	idx := x.args[1]
	if idx.cv != nil {
		return
	}
	base := x.args[0]
	rv := base.rootVar()
	if base.t.containsSampler() || base.t.base.isSampler() {
		if !isConstIndexExpr(idx) {
			c.errorAt(x.p, "[", "Index expression must be constant")
		}
		return
	}
	if rv != nil && (rv.storage == sqUniform) && c.stage == stVertex {
		return
	}
	if !isConstIndexExpr(idx) {
		c.errorAt(x.p, "[", "Index expression must be constant")
	}
}

// ---- ES 3.00 fragment outputs ----

func (c *checker) checkFragOutputs(u *unit) {
	var outs []*variable
	for _, v := range u.vars {
		if v.storage == sqFragOut {
			outs = append(outs, v)
		}
	}
	if len(outs) > 1 {
		for _, v := range outs {
			if v.location < 0 {
				c.errorAt(v.p, v.name, "must explicitly specify all locations when using multiple fragment outputs")
			}
		}
	}
	used := map[int]*variable{}
	for _, v := range outs {
		loc := v.location
		if loc < 0 {
			loc = 0
		}
		n := 1
		if v.t.arr > 0 {
			n = v.t.arr
		}
		if loc+n > c.lim.MaxDrawBuffers {
			c.errorAt(v.p, v.name, "output location must be < MAX_DRAW_BUFFERS")
		}
		for k := 0; k < n; k++ {
			if o := used[loc+k]; o != nil {
				c.errorAt(v.p, v.name, "conflicting output locations with previously defined output '%s'", o.name)
			}
			used[loc+k] = v
		}
	}
}
