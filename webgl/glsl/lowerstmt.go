package glsl

import (
	"browser/webgl/sir"
)

// ---- statements ----

// stmts lowers a statement list; top marks the top level of a function
// body (a final return there needs no flag handling).
func (l *lowerer) stmts(list []*stmt, top bool) {
	for i, s := range list {
		tail := top && i == len(list)-1
		l.stmt(s, tail)
		if i < len(list)-1 && l.ctx.hasFlag && l.mayReturn(s) {
			l.b.ctl(sir.If, l.ctx.retFlag)
			l.stmts(list[i+1:], top)
			l.b.ctl(sir.EndIf)
			return
		}
	}
}

func (l *lowerer) stmt(s *stmt, tail bool) {
	switch s.kind {
	case sBlock:
		l.stmts(s.body, false)
	case sDecl:
		for _, d := range s.decls {
			l.declare(d)
		}
	case sExpr:
		l.expr(s.e)
	case sIf:
		c := l.expr(s.e)[0]
		if c.k {
			if c.c != 0 {
				l.stmt(s.then, false)
			} else if s.els != nil {
				l.stmt(s.els, false)
			}
			return
		}
		l.b.ctl(sir.If, c)
		l.stmt(s.then, false)
		if s.els != nil {
			l.b.ctl(sir.Else)
			l.stmt(s.els, false)
		}
		l.b.ctl(sir.EndIf)
	case sFor:
		l.forLoop(s)
	case sWhile:
		l.whileLoop(s)
	case sDo:
		l.doLoop(s)
	case sSwitch:
		l.switchStmt(s)
	case sBreak:
		l.b.ctl(sir.Break)
	case sContinue:
		l.emitContinue(len(l.brk) - 1)
	case sDiscard:
		l.b.ctl(sir.Discard)
	case sReturn:
		l.returnStmt(s, tail)
	}
}

func (l *lowerer) declare(d *declInit) {
	v := d.v
	vs := l.localStore(v)
	_ = vs
	if d.init != nil {
		val := l.stable(l.expr(d.init))
		l.write(l.varRef(v), val)
	} else {
		l.zeroInit(v)
	}
}

func (l *lowerer) returnStmt(s *stmt, tail bool) {
	ctx := l.ctx
	if s.e != nil {
		v := l.expr(s.e)
		if ctx.isMain {
			// main cannot return a value
		} else {
			l.movVal(ctx.ret, v)
		}
	}
	if ctx.isMain {
		if !tail {
			l.b.ctl(sir.Ret)
		}
		return
	}
	if tail || !ctx.hasFlag {
		return
	}
	l.b.mov(sir.FileI, ctx.retFlag.r, kI(0))
	if ctx.loopDepth > 0 {
		for _, b := range l.brk {
			b.hasReturn = true
		}
		l.b.ctl(sir.Break)
	}
}

func (l *lowerer) openLoop(isSwitch bool) *breakable {
	b := &breakable{isSwitch: isSwitch}
	l.b.ctl(sir.Loop)
	l.brk = append(l.brk, b)
	l.ctx.loopDepth++
	return b
}

func (l *lowerer) closeLoop(b *breakable) {
	l.b.ctl(sir.EndLoop)
	l.brk = l.brk[:len(l.brk)-1]
	l.ctx.loopDepth--
	if b.contUsed {
		l.b.ctl(sir.If, slot{f: sir.FileI, r: b.contFlag})
		l.emitContinue(len(l.brk) - 1)
		l.b.ctl(sir.EndIf)
	}
	if b.hasReturn && l.ctx.hasFlag && l.ctx.loopDepth > 0 {
		l.b.ctl(sir.If, l.b.op(sir.BNot, l.ctx.retFlag))
		l.b.ctl(sir.Break)
		l.b.ctl(sir.EndIf)
	}
}

// emitContinue continues the innermost real loop at or below level i.
func (l *lowerer) emitContinue(i int) {
	if i < 0 {
		return
	}
	b := l.brk[i]
	if !b.isSwitch {
		l.b.ctl(sir.Continue)
		return
	}
	if !b.contUsed {
		b.contUsed = true
	}
	l.b.mov(sir.FileI, b.contFlag, kI(1))
	l.b.ctl(sir.Break)
}

func (l *lowerer) loopCond(s *stmt) {
	if s.cdecl != nil {
		l.declare(s.cdecl)
	}
	if s.e == nil {
		return
	}
	c := l.expr(s.e)[0]
	if c.k {
		if c.c == 0 {
			l.b.ctl(sir.Break)
		}
		return
	}
	l.b.ctl(sir.If, l.b.op(sir.BNot, c))
	l.b.ctl(sir.Break)
	l.b.ctl(sir.EndIf)
}

func (l *lowerer) forLoop(s *stmt) {
	if s.init != nil {
		l.stmt(s.init, false)
	}
	var first sir.Reg
	if s.inc != nil {
		first = l.b.reg(sir.FileI)
		l.b.mov(sir.FileI, first, kI(1))
	}
	b := l.openLoop(false)
	if s.inc != nil {
		l.b.ctl(sir.If, l.b.op(sir.BNot, slot{f: sir.FileI, r: first}))
		l.expr(s.inc)
		l.b.ctl(sir.EndIf)
		l.b.mov(sir.FileI, first, kI(0))
	}
	l.loopCond(s)
	l.stmt(s.then, false)
	l.closeLoop(b)
}

func (l *lowerer) whileLoop(s *stmt) {
	b := l.openLoop(false)
	l.loopCond(s)
	l.stmt(s.then, false)
	l.closeLoop(b)
}

func (l *lowerer) doLoop(s *stmt) {
	first := l.b.reg(sir.FileI)
	l.b.mov(sir.FileI, first, kI(1))
	b := l.openLoop(false)
	l.b.ctl(sir.If, l.b.op(sir.BNot, slot{f: sir.FileI, r: first}))
	l.loopCond(s)
	l.b.ctl(sir.EndIf)
	l.b.mov(sir.FileI, first, kI(0))
	l.stmt(s.then, false)
	l.closeLoop(b)
}

func (l *lowerer) switchStmt(s *stmt) {
	sel := l.stable(l.expr(s.e))[0]
	isU := s.e.t.base == tUint
	_ = isU
	matched := l.b.reg(sir.FileI)
	l.b.mov(sir.FileI, matched, kI(0))
	contFlag := l.b.reg(sir.FileI)
	l.b.mov(sir.FileI, contFlag, kI(0))
	var labels []slot
	for _, st := range s.body {
		if st.kind == sCase {
			labels = append(labels, l.expr(st.e)[0])
		}
	}
	b := l.openLoop(true)
	b.contFlag = contFlag
	m := slot{f: sir.FileI, r: matched}
	i := 0
	for i < len(s.body) {
		st := s.body[i]
		switch st.kind {
		case sCase:
			c := l.b.op(sir.IEq, sel, l.expr(st.e)[0])
			l.b.mov(sir.FileI, matched, l.b.op(sir.IOr, m, c))
			i++
		case sDefault:
			d := kI(1)
			for _, lb := range labels {
				d = l.b.op(sir.IAnd, d, l.b.op(sir.INe, sel, lb))
			}
			l.b.mov(sir.FileI, matched, l.b.op(sir.IOr, m, d))
			i++
		default:
			j := i
			for j < len(s.body) && s.body[j].kind != sCase && s.body[j].kind != sDefault {
				j++
			}
			l.b.ctl(sir.If, m)
			l.stmts(s.body[i:j], false)
			l.b.ctl(sir.EndIf)
			i = j
		}
	}
	l.b.ctl(sir.Break)
	l.closeLoop(b)
}
