package js

import "browser/js/syntax"

// This file renders the source text V8 puts in the TypeErrors the
// interpreter throws for a failing expression: "a.b is not a function",
// "n[(t + 1)] is not a constructor", "f is not iterable", "Cannot
// destructure property 'x' of 'a.e' as it is null." ...
//
// V8 produces that text by parsing the function again and walking its AST
// up to the failing node (class CallPrinter in src/ast/prettyprinter.cc).
// We have the AST at compile time, so the compiler renders the text of
// every expression that can fail this way and records it next to the
// instruction (FuncCode.callNames). The rules below follow CallPrinter
// node by node, including its quirks (the operands of a conditional print
// as "(intermediate value)", an assignment prints its target only, calls
// inside an iterable lose their "(...)" and so on): scripts compare these
// messages with the ones of the engine we say we are.
//
// The printing rules are adapted from V8's CallPrinter
// (src/ast/prettyprinter.cc):
//
//	Copyright 2012 the V8 project authors. All rights reserved.
//	Use of this source code is governed by a BSD-style license that can
//	be found in the LICENSE file.
//
// Go port co-authored by Claude Fable 5.2 (Anthropic) for Ombrine.

// Kinds of a recorded site (callName.aux, low byte).
const (
	siteCall          = iota // callee of a call or new: name only
	siteIter                 // iterable: "%s is not iterable"
	siteCallIter             // iterable that is a call: "%s is not a function or its return value is not iterable"
	siteAsyncIter            // "%s is not async iterable"
	siteCallAsyncIter        // "%s is not a function or its return value is not async iterable"
	siteIterNoSym            // "%s is not iterable (cannot read property Symbol(Symbol.iterator))"
	siteDestruct             // object pattern of a declaration, assignment or parameter
	siteSpreadArg            // last argument of a call or new: ...iterable
	siteLoad                 // nested object pattern: a plain property load
)

// maxSiteText bounds the text recorded for one site. V8 has no limit; ours
// keeps hostile code (a callee that is itself a huge expression, calls
// chained thousands of times) from making the compiler store text
// quadratic in the source size. Longer texts are cut.
const maxSiteText = 1024

// maxSiteDepth bounds the printer's recursion.
const maxSiteDepth = 400

const intermediateValue = "(intermediate value)"

// callPrinter renders one expression. It corresponds to V8's CallPrinter
// in its "found" state: the walk starts at the failing node.
type callPrinter struct {
	buf   []byte
	n     int  // number of prints (V8: num_prints_)
	depth int  // recursion depth
	iter  bool // V8: is_iterator_error_ || is_async_iterator_error_
}

func (p *callPrinter) print(s string) {
	p.n++
	if len(p.buf)+len(s) > maxSiteText {
		s = s[:maxSiteText-len(p.buf)]
	}
	p.buf = append(p.buf, s...)
}

// find is CallPrinter::Find once the node was found: print renders the
// node (and "(intermediate value)" when that printed nothing), !print
// stands for a value the message does not spell out.
func (p *callPrinter) find(e syntax.Node, print bool) {
	if !print || p.depth >= maxSiteDepth || len(p.buf) >= maxSiteText {
		p.print(intermediateValue)
		return
	}
	n := p.n
	p.depth++
	p.visit(e)
	p.depth--
	if p.n == n {
		p.print(intermediateValue)
	}
}

func (p *callPrinter) visit(e syntax.Node) {
	switch x := e.(type) {
	case *syntax.Identifier:
		p.print(x.Name)
	case *syntax.PrivateName:
		p.print("#")
		p.print(x.Name)
	case *syntax.NumberLiteral:
		p.print(numberToString(x.Value))
	case *syntax.StringLiteral:
		p.print("\"")
		p.print(x.Value)
		p.print("\"")
	case *syntax.BooleanLiteral:
		if x.Value {
			p.print("true")
		} else {
			p.print("false")
		}
	case *syntax.NullLiteral:
		p.print("null")
	case *syntax.BigIntLiteral:
		// prints nothing
	case *syntax.RegExpLiteral:
		p.print("/")
		p.print(x.Pattern)
		p.print("/")
		// V8 prints the flags in its own (alphabetical) order
		for _, f := range "dgilmsuvy" {
			for i := 0; i < len(x.Flags); i++ {
				if rune(x.Flags[i]) == f {
					p.print(string(f))
					break
				}
			}
		}
	case *syntax.TemplateLiteral:
		if len(x.Exprs) == 0 {
			// a template without substitutions is a string literal
			p.print("\"")
			if len(x.Quasis) > 0 {
				p.print(x.Quasis[0].Cooked)
			}
			p.print("\"")
			return
		}
		for _, s := range x.Exprs {
			p.find(s, true)
		}
	case *syntax.TaggedTemplate:
		p.find(x.Tag, true)
		if !p.iter {
			p.print("(...)")
		}
	case *syntax.ArrayLiteral:
		p.print("[")
		for i, el := range x.Elems {
			if i != 0 {
				p.print(",")
			}
			if el == nil {
				p.print(intermediateValue)
				continue
			}
			p.find(el, true)
		}
		p.print("]")
	case *syntax.ArrayPattern:
		p.print("[")
		for i, el := range x.Elems {
			if i != 0 {
				p.print(",")
			}
			if el == nil {
				p.print(intermediateValue)
				continue
			}
			p.find(el, true)
		}
		if x.Rest != nil {
			if len(x.Elems) != 0 {
				p.print(",")
			}
			p.print("(...")
			p.find(x.Rest, true)
			p.print(")")
		}
		p.print("]")
	case *syntax.ObjectLiteral:
		p.print("{")
		for range x.Props {
			p.print(intermediateValue)
		}
		p.print("}")
	case *syntax.ObjectPattern:
		p.print("{")
		for range x.Props {
			p.print(intermediateValue)
		}
		if x.Rest != nil {
			p.print(intermediateValue)
		}
		p.print("}")
	case *syntax.AssignPattern:
		p.find(x.Target, true)
	case *syntax.FunctionExpr, *syntax.ArrowFunction:
		// prints nothing
	case *syntax.ClassExpr:
		if x.Class == nil {
			return
		}
		if x.Class.Super != nil {
			p.print(intermediateValue)
		}
		for _, m := range x.Class.Members {
			if m.Kind != syntax.MemberStaticBlock {
				p.print(intermediateValue)
			}
		}
	case *syntax.ThisExpr:
		p.print("this")
	case *syntax.NewTarget:
		p.print(".new.target")
	case *syntax.SuperMember:
		p.print(intermediateValue)
		p.memberKey(x.Property, x.Computed, false)
	case *syntax.SuperCall:
		p.print("super")
		if !p.iter {
			p.print("(...)")
		}
	case *syntax.MemberExpr:
		p.find(x.Object, true)
		p.memberKey(x.Property, x.Computed, x.Optional)
	case *syntax.OptionalChain:
		p.print(intermediateValue)
	case *syntax.CallExpr:
		p.find(x.Callee, true)
		if !p.iter {
			p.print("(...)")
		}
	case *syntax.NewExpr:
		p.find(x.Callee, p.iter)
	case *syntax.UnaryExpr:
		if v, ok := foldNumber(x, 0); ok {
			p.print(numberToString(v))
			return
		}
		if b, ok := foldNot(x); ok {
			if b {
				p.print("true")
			} else {
				p.print("false")
			}
			return
		}
		p.print("(")
		p.print(x.Op)
		if x.Op == "delete" || x.Op == "typeof" || x.Op == "void" {
			p.print(" ")
		}
		p.find(x.X, true)
		p.print(")")
	case *syntax.UpdateExpr:
		p.print("(")
		if x.Prefix {
			p.print(x.Op)
		}
		p.find(x.X, true)
		if !x.Prefix {
			p.print(x.Op)
		}
		p.print(")")
	case *syntax.BinaryExpr:
		if v, ok := foldNumber(x, 0); ok {
			p.print(numberToString(v))
			return
		}
		switch x.Op {
		case "!=", "!==":
			// V8 parses a != b as !(a == b)
			p.print("(!(")
			p.find(x.L, true)
			if x.Op == "!=" {
				p.print(" == ")
			} else {
				p.print(" === ")
			}
			p.find(x.R, true)
			p.print("))")
			return
		}
		p.print("(")
		p.nary(x.L, x.Op)
		p.print(" ")
		p.print(x.Op)
		p.print(" ")
		p.find(x.R, true)
		p.print(")")
	case *syntax.LogicalExpr:
		p.print("(")
		p.nary(x.L, x.Op)
		p.print(" ")
		p.print(x.Op)
		p.print(" ")
		p.find(x.R, true)
		p.print(")")
	case *syntax.PrivateInExpr:
		p.print("(")
		if x.Name != nil {
			p.find(x.Name, true)
		}
		p.print(" in ")
		p.find(x.Right, true)
		p.print(")")
	case *syntax.SequenceExpr:
		p.print("(")
		for i, el := range x.List {
			if i != 0 {
				p.print(" , ")
			}
			p.find(el, true)
		}
		p.print(")")
	case *syntax.AssignExpr:
		p.find(x.Target, true)
	case *syntax.CondExpr:
		p.print(intermediateValue)
		p.print(intermediateValue)
		p.print(intermediateValue)
	case *syntax.SpreadElement:
		p.print("(...")
		p.find(x.X, true)
		p.print(")")
	case *syntax.YieldExpr, *syntax.AwaitExpr:
		p.print(intermediateValue)
	case *syntax.ParenExpr:
		p.visit(x.X)
	}
}

// nary prints the left operand of a binary operation. V8 folds a chain of
// the same operator (a + b + c, a || b || c) into one n-ary node, printed
// with one pair of parentheses.
func (p *callPrinter) nary(l syntax.Expr, op string) {
	if p.depth < maxSiteDepth && naryOp(op) {
		var ll, lr syntax.Expr
		switch b := l.(type) {
		case *syntax.BinaryExpr:
			if _, folded := foldNumber(b, 0); b.Op == op && !folded {
				ll, lr = b.L, b.R
			}
		case *syntax.LogicalExpr:
			if b.Op == op {
				ll, lr = b.L, b.R
			}
		}
		if ll != nil {
			p.depth++
			p.nary(ll, op)
			p.depth--
			p.print(" ")
			p.print(op)
			p.print(" ")
			p.find(lr, true)
			return
		}
	}
	p.find(l, true)
}

func naryOp(op string) bool {
	switch op {
	case "+", "-", "*", "/", "%", "|", "&", "^", "<<", ">>", ">>>", "||", "&&", "??":
		return true
	}
	return false
}

// memberKey prints a property access the way CallPrinter::VisitProperty
// does: ".name" for a name or a string literal key, "[key]" otherwise.
func (p *callPrinter) memberKey(key syntax.Expr, computed, optional bool) {
	name, isName := "", false
	switch k := key.(type) {
	case *syntax.Identifier:
		if !computed {
			name, isName = k.Name, true
		}
	case *syntax.StringLiteral:
		name, isName = k.Value, true
	case *syntax.TemplateLiteral:
		if len(k.Exprs) == 0 && len(k.Quasis) > 0 {
			name, isName = k.Quasis[0].Cooked, true
		}
	}
	if isName {
		if optional {
			p.print("?")
		}
		p.print(".")
		p.print(name)
		return
	}
	if optional {
		p.print("?.")
	}
	p.print("[")
	p.find(key, true)
	p.print("]")
}

// foldNot reports the value of !literal, which V8's parser folds into a
// boolean literal.
func foldNot(e syntax.Expr) (bool, bool) {
	u, ok := e.(*syntax.UnaryExpr)
	if !ok || u.Op != "!" {
		return false, false
	}
	for depth := 0; depth < 64; depth++ {
		switch x := u.X.(type) {
		case *syntax.NumberLiteral:
			return x.Value == 0 || x.Value != x.Value, true
		case *syntax.StringLiteral:
			return x.Value == "", true
		case *syntax.BooleanLiteral:
			return !x.Value, true
		case *syntax.NullLiteral:
			return true, true
		case *syntax.UnaryExpr:
			if v, ok := foldNumber(x, 0); ok {
				return v == 0 || v != v, true
			}
			if b, ok := foldNot(x); ok {
				return !b, true
			}
			return false, false
		case *syntax.BinaryExpr:
			if v, ok := foldNumber(x, 0); ok {
				return v == 0 || v != v, true
			}
			return false, false
		case *syntax.ParenExpr:
			u = &syntax.UnaryExpr{Op: "!", X: x.X}
			continue
		}
		break
	}
	return false, false
}

// isCallLike reports whether V8 represents e as a Call or CallNew node.
func isCallLike(e syntax.Expr) bool {
	switch e.(type) {
	case *syntax.CallExpr, *syntax.NewExpr, *syntax.TaggedTemplate, *syntax.SuperCall:
		return true
	}
	return false
}

// siteText renders e (the callee of a call or new, or an iterable when
// iter is set). src is the source text: a rendering equal to the
// expression's own text is returned as a slice of it, so that the usual
// callees (names, a.b.c) cost no memory.
func siteText(src string, e syntax.Expr, iter bool) string {
	if id, ok := e.(*syntax.Identifier); ok {
		return id.Name
	}
	var stack [96]byte
	p := callPrinter{buf: stack[:0], iter: iter}
	p.find(e, true)
	if s, end := e.Pos(), nodeEnd(e); s >= 0 && end > s && end <= len(src) && end-s == len(p.buf) && src[s:end] == string(p.buf) {
		return src[s:end]
	}
	return string(p.buf)
}

// nodeEnd returns the end offset of the node kinds whose text can equal
// their rendering (-1 for the others).
func nodeEnd(e syntax.Expr) int {
	switch x := e.(type) {
	case *syntax.MemberExpr:
		return x.End
	case *syntax.ThisExpr:
		return x.End
	case *syntax.NumberLiteral:
		return x.End
	case *syntax.StringLiteral:
		return x.End
	case *syntax.ArrayLiteral:
		return x.End
	case *syntax.ObjectLiteral:
		return x.End
	case *syntax.RegExpLiteral:
		return x.End
	}
	return -1
}

// siteAux packs a site kind and the index (into FuncCode.names) of a
// property name, -1 for none.
func siteAux(kind int, nameIdx int32) int32 { return int32(kind) | (nameIdx+1)<<8 }

// ---- runtime side ----

// defaultCallSite is V8's BuildDefaultCallSite: what stands for a value
// that has no source text in "... is not a function" and "... is not
// iterable" messages: its typeof, followed by the value for null,
// booleans, numbers and strings.
func (rt *Runtime) defaultCallSite(v Value) string {
	t := typeOf(v).GoString()
	switch v.kind {
	case KindNull:
		return t + " null"
	case KindBool:
		if v.num != 0 {
			return t + " true"
		}
		return t + " false"
	case KindNumber:
		return t + " " + numberToString(v.num)
	case KindString:
		s := v.str()
		if s.Len() > 100 {
			return t + " \"" + s.Substring(0, 100).GoString() + "<a very large string>\""
		}
		return t + " \"" + s.GoString() + "\""
	}
	return t
}

// siteAt returns the site recorded for the instruction at pc, nil if none.
func (fc *FuncCode) siteAt(pc int) *callName {
	cn := fc.callNames
	lo, hi := 0, len(cn)
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if int(cn[m].pc) < pc {
			lo = m + 1
		} else {
			hi = m
		}
	}
	if lo >= len(cn) || int(cn[lo].pc) != pc {
		return nil
	}
	return &cn[lo]
}

// kind returns the site kind (siteCall ...).
func (cn *callName) kind() int { return int(cn.aux & 0xff) }

// key returns the property name recorded with the site.
func (cn *callName) key(fc *FuncCode) (string, bool) {
	ni := int(cn.aux>>8) - 1
	if ni < 0 || ni >= len(fc.names) {
		return "", false
	}
	return fc.names[ni].name, true
}

// notIterableAt is the TypeError for a value that is not iterable at the
// instruction pc of code (code may be nil: no source text).
func (vm *vm) notIterableAt(code *FuncCode, pc int, v Value, async bool) error {
	rt := vm.rt
	if code != nil {
		if cn := code.siteAt(pc); cn != nil {
			text := cn.name
			switch cn.kind() {
			case siteIter:
				return rt.typeError("%s is not iterable", text)
			case siteCallIter:
				return rt.typeError("%s is not a function or its return value is not iterable", text)
			case siteAsyncIter:
				return rt.typeError("%s is not async iterable", text)
			case siteCallAsyncIter:
				return rt.typeError("%s is not a function or its return value is not async iterable", text)
			case siteIterNoSym:
				return rt.typeError("%s is not iterable (cannot read property Symbol(Symbol.iterator))", text)
			case siteSpreadArg:
				if !v.IsNullish() {
					return rt.typeError("Spread syntax requires ...iterable[Symbol.iterator] to be a function")
				}
				if text != "" {
					return rt.typeError("%s is not iterable (cannot read property Symbol(Symbol.iterator))", text)
				}
			}
		}
	}
	if async {
		return rt.typeError("%s is not async iterable", rt.defaultCallSite(v))
	}
	return rt.typeError("%s is not iterable (cannot read property Symbol(Symbol.iterator))", rt.defaultCallSite(v))
}

// notCoercibleAt is the TypeError of an object pattern applied to null or
// undefined.
func (vm *vm) notCoercibleAt(code *FuncCode, pc int, v Value) error {
	rt := vm.rt
	what := "undefined"
	if v.kind == KindNull {
		what = "null"
	}
	cn := code.siteAt(pc)
	if cn == nil || cn.kind() != siteDestruct {
		// a nested pattern: V8 reports the property load that failed
		if cn != nil {
			if key, ok := cn.key(code); ok {
				return rt.typeError("Cannot read properties of %s (reading '%s')", what, key)
			}
		}
		return rt.typeError("Cannot read properties of %s", what)
	}
	text := cn.name
	if text == "" {
		text = rt.defaultCallSite(v)
	}
	if key, ok := cn.key(code); ok {
		return rt.typeError("Cannot destructure property '%s' of '%s' as it is %s.", key, text, what)
	}
	return rt.typeError("Cannot destructure '%s' as it is %s.", text, what)
}

// iterateAt is Runtime.iterate for the instruction at pc of code.
func (vm *vm) iterateAt(code *FuncCode, pc int, v Value, fn func(Value) error) error {
	it, next, err := vm.getIteratorAt(v, false, code, pc)
	if err != nil {
		return err
	}
	return vm.rt.iterateFrom(it, next, fn)
}

// ---- compiler side ----

// patSite describes the value a top-level pattern destructures, for the
// errors of its first step (see compiler.patSite).
type patSite struct {
	set  bool
	kind int
	text string
}

// recordSite records the text and kind of the instruction at pc.
func (c *compiler) recordSite(pc int, text string, aux int32) {
	cn := c.fc.callNames
	if k := len(cn); k > 0 && int(cn[k-1].pc) >= pc {
		// out of order (should not happen): keep the slice sorted
		lo, hi := 0, k
		for lo < hi {
			m := int(uint(lo+hi) >> 1)
			if int(cn[m].pc) < pc {
				lo = m + 1
			} else {
				hi = m
			}
		}
		if lo < k && int(cn[lo].pc) == pc {
			cn[lo].name, cn[lo].aux = text, aux
			return
		}
		cn = append(cn, callName{})
		copy(cn[lo+1:], cn[lo:])
		cn[lo] = callName{int32(pc), aux, text}
		c.fc.callNames = cn
		return
	}
	c.fc.callNames = append(cn, callName{int32(pc), aux, text})
}

// recordCall records the callee text of the call or new instruction at pc.
// node is the whole expression: when it is the iterable of a for-of, of a
// spread or of an array pattern, V8 finds it as such and words the error
// accordingly.
func (c *compiler) recordCall(pc int, node, callee syntax.Expr) {
	if node != nil && node == c.iterNode {
		c.recordSite(pc, siteText(c.an.src.Text, node, true), siteAux(c.iterKind, -1))
		return
	}
	c.recordSite(pc, siteText(c.an.src.Text, callee, false), siteAux(siteCall, -1))
}

// exprIter compiles e, the iterable of a for-of statement or of a spread
// element.
func (c *compiler) exprIter(e syntax.Expr, async bool) {
	saveNode, saveKind := c.iterNode, c.iterKind
	c.iterNode, c.iterKind = nil, 0
	if isCallLike(e) {
		c.iterNode, c.iterKind = e, iterKind(e, async)
	}
	c.expr(e)
	c.iterNode, c.iterKind = saveNode, saveKind
}

func iterKind(e syntax.Expr, async bool) int {
	switch {
	case isCallLike(e) && async:
		return siteCallAsyncIter
	case isCallLike(e):
		return siteCallIter
	case async:
		return siteAsyncIter
	}
	return siteIter
}

// recordIter records the text of iterable e for the instruction at pc.
func (c *compiler) recordIter(pc int, e syntax.Expr, async bool) {
	c.recordSite(pc, siteText(c.an.src.Text, e, true), siteAux(iterKind(e, async), -1))
}

// declPatSite returns the site of the pattern of a declaration
// `target = init` (init is compiled next).
func (c *compiler) declPatSite(target syntax.Pattern, init syntax.Expr) patSite {
	src := c.an.src.Text
	switch t := target.(type) {
	case *syntax.ObjectPattern:
		return patSite{set: true, kind: siteDestruct, text: siteText(src, init, false)}
	case *syntax.ArrayPattern:
		// V8 names the value only when the initializer's own position is
		// where the initializer starts: `[a] = f()`, `[a] = x`, but not
		// `[a] = x.y` (a property's position is its key's).
		if p := valueStartPos(init); p >= 0 && p == initStart(src, t.End) {
			k := iterKind(init, false)
			if k == siteCallIter {
				c.iterNode, c.iterKind = init, k
			}
			return patSite{set: true, kind: k, text: siteText(src, init, true)}
		}
	}
	return patSite{}
}

// valueStartPos returns the position V8 gives expression e when that is
// the position of e's first token, -1 otherwise.
func valueStartPos(e syntax.Expr) int {
	switch x := e.(type) {
	case *syntax.Identifier, *syntax.NumberLiteral, *syntax.StringLiteral, *syntax.BooleanLiteral, *syntax.NullLiteral,
		*syntax.BigIntLiteral, *syntax.RegExpLiteral, *syntax.ThisExpr, *syntax.ArrayLiteral, *syntax.ObjectLiteral,
		*syntax.UnaryExpr, *syntax.NewExpr, *syntax.AwaitExpr:
		return e.Pos()
	case *syntax.TemplateLiteral:
		if len(x.Exprs) == 0 {
			return x.Start
		}
	case *syntax.UpdateExpr:
		if x.Prefix {
			return x.Start
		}
	case *syntax.CallExpr:
		if id, ok := x.Callee.(*syntax.Identifier); ok {
			return id.Start
		}
	}
	return -1
}

// initStart returns the offset of the first token after the `=` that
// follows offset i of src (the end of a declaration's pattern), -1 if
// there is none.
func initStart(src string, i int) int {
	i = skipBlank(src, i)
	if i >= len(src) || src[i] != '=' {
		return -1
	}
	return skipBlank(src, i+1)
}

// skipBlank skips white space and comments.
func skipBlank(src string, i int) int {
	if i < 0 {
		return len(src)
	}
	for i < len(src) {
		switch ch := src[i]; {
		case ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' || ch == '\v' || ch == '\f':
			i++
		case ch == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' && src[i] != '\r' {
				i++
			}
		case ch == '/' && i+1 < len(src) && src[i+1] == '*':
			i += 2
			for i < len(src) && !(src[i] == '*' && i+1 < len(src) && src[i+1] == '/') {
				i++
			}
			i += 2
			if i > len(src) {
				i = len(src)
			}
		case ch >= 0x80:
			// other Unicode white space: give up (no match)
			return len(src)
		default:
			return i
		}
	}
	return i
}

// recordDestruct records what the opCheckCoercible at pc, the first step
// of object pattern t, reports for null and undefined.
func (c *compiler) recordDestruct(pc int, t *syntax.ObjectPattern, site patSite) {
	key := int32(-1)
	if len(t.Props) > 0 && !t.Props[0].Computed {
		if name, ok := propKeyString(t.Props[0].Key); ok {
			key = c.name(name)
		}
	}
	if !site.set || site.kind != siteDestruct {
		// nested pattern: the error is the one of a property load
		if key >= 0 {
			c.recordSite(pc, "", siteAux(siteLoad, key))
		}
		return
	}
	c.recordSite(pc, site.text, siteAux(siteDestruct, key))
}

func spreadCount(args []syntax.Expr) int {
	n := 0
	for _, a := range args {
		if _, ok := a.(*syntax.SpreadElement); ok {
			n++
		}
	}
	return n
}
