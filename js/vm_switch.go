package js

import (
	"browser/js/syntax"
)

// Switch dispatch tables (opSwitchScan, opSwitchResume).
//
// A switch statement tests its cases in order, each with one opCaseJump.
// Obfuscated code (Cloudflare challenges and the like) runs its own
// bytecode VM as `for(;;) switch (ops[pc++]) { case K1 || (K1 = dec("..")):
// ... }` with 60-200 cases, where every Ki is a variable assigned on first
// use, and plain code switches over many string or number constants (React
// switches over fiber tags). There the case tests are most of the
// interpreter's work: two or three dispatches per case, per executed
// instruction of the inner VM.
//
// A switch with at least minSwitchScan case tests whose evaluation is free
// of side effects (constants, reads of local, argument or closure
// variables, and `X || ...` while X is truthy: its right side is not
// evaluated then) gets a table. opSwitchScan, emitted before the generic
// tests, runs those tests in one Go loop and jumps to the body of the first
// case whose value is strictly equal to the discriminant. At a case it
// cannot decide (any other test, a falsy X, a TDZ slot, a value
// fastStrictEquals does not settle) it jumps to that case's generic test
// instead; an opSwitchResume after that test's opCaseJump continues the
// scan with the next case. Every case value the scan reads is read in
// order and without side effects, so the observable behaviour is that of
// the generic tests.

const (
	scGeneric uint8 = iota // the generic test decides
	scConst                // consts[idx]
	scLocal                // locals[idx]
	scArg                  // args[idx]
	scEnv                  // closure variable: env depth, slot idx
)

// minSwitchScan is the number of scannable cases below which no table is
// emitted.
const minSwitchScan = 4

// minSwitchConstMap: below this many constant cases the scan loop is
// faster than a map lookup.
const minSwitchConstMap = 12

type switchCase struct {
	kind  uint8
	or    bool // `X || ...`: the value is X while X is truthy
	xor   bool // `K ^ X` (obfuscated constants): the value is xk ^ ToInt32(X) while X is a number
	xk    int32
	depth int32
	idx   int32
	test  int32      // pc of the case's generic test
	body  int32      // pc of the case's body
	key   *switchKey // `A[key]`: the value is element key of the plain array A
}

// switchKey is the index of an `A[key]` case: a number constant, a
// variable, or `K ^ variable`.
type switchKey struct {
	kind  uint8 // scConst (num), scLocal, scArg or scEnv
	xor   bool
	xk    int32
	depth int32
	idx   int32
	num   float64
}

// switchElem returns element k of the array a when reading it cannot run
// code (a dense own element of an ordinary object).
func switchElem(f *frame, stack []Value, a Value, k *switchKey) (Value, bool) {
	if a.kind != KindObject {
		return Value{}, false
	}
	o := a.ref.(*Object)
	if o.flags&ofExotic != 0 {
		return Value{}, false
	}
	var kv Value
	switch k.kind {
	case scConst:
		kv = Number(k.num)
	case scLocal:
		kv = stack[int(f.lb)+int(k.idx)]
	case scArg:
		kv = stack[int(f.base)+int(k.idx)]
	default:
		e := f.env
		d := k.depth
		for d >= 2 {
			e = e.grand
			d -= 2
		}
		if d == 1 {
			e = e.parent
		}
		kv = e.slots[k.idx]
	}
	if kv.kind != KindNumber {
		return Value{}, false // TDZ, or ToNumber/ToPropertyKey may run code
	}
	n := kv.num
	if k.xor {
		if !(n >= -9007199254740992 && n <= 9007199254740992) {
			return Value{}, false
		}
		n = float64(k.xk ^ int32(int64(n)))
	}
	i := int(n)
	if float64(i) != n || i < 0 || i >= len(o.elems) {
		return Value{}, false
	}
	ev := o.elems[i]
	if ev.kind == kindEmpty {
		return Value{}, false
	}
	return ev, true
}

type switchTable struct {
	cases   []switchCase // every non-default case, in order
	noMatch int32        // the default clause, or the end
	// every case constant (at least minSwitchConstMap of them): body pc
	// by value, first occurrence; -0 is stored as 0 and NaN left out
	strs map[string]int32
	nums map[float64]int32
}

// switchTarget returns where a switch over disc continues after its cases
// before from were tested without a match: a case body, the no-match
// target, or the generic test of the first case the table cannot decide.
func (vm *vm) switchTarget(f *frame, t *switchTable, stack []Value, disc Value, from int) int {
	if from == 0 && (t.strs != nil || t.nums != nil) {
		switch disc.kind {
		case KindString:
			if s := disc.ref.(*jsString); s.left == nil {
				if b, ok := t.strs[s.s]; ok {
					return int(b)
				}
				return int(t.noMatch)
			}
		case KindNumber:
			n := disc.num
			if n == 0 {
				n = 0 // -0
			}
			if b, ok := t.nums[n]; ok {
				return int(b)
			}
			return int(t.noMatch)
		case KindObject, KindUndefined, KindNull, KindBool, KindSymbol, KindBigInt:
			// never === to a string or number constant
			return int(t.noMatch)
		}
	}
	if disc.kind == KindString {
		if ds := disc.ref.(*jsString); ds.left == nil {
			return vm.switchTargetStr(f, t, stack, ds, from)
		}
	}
	var e *Env
	envDepth := int32(-1)
	for i := from; i < len(t.cases); i++ {
		c := &t.cases[i]
		var v Value
		switch c.kind {
		case scConst:
			v = f.code.consts[c.idx]
		case scLocal:
			v = stack[int(f.lb)+int(c.idx)]
		case scArg:
			v = stack[int(f.base)+int(c.idx)]
		case scEnv:
			if c.depth != envDepth {
				e = f.env
				d := c.depth
				for d >= 2 {
					e = e.grand
					d -= 2
				}
				if d == 1 {
					e = e.parent
				}
				envDepth = c.depth
			}
			v = e.slots[c.idx]
		default:
			return int(c.test)
		}
		if v.kind == kindEmpty {
			return int(c.test) // TDZ: the generic test throws
		}
		if c.key != nil {
			var ok bool
			if v, ok = switchElem(f, stack, v, c.key); !ok {
				return int(c.test)
			}
		}
		if c.xor {
			// a non-number X may run valueOf: the generic test decides
			if v.kind != KindNumber || !(v.num >= -9007199254740992 && v.num <= 9007199254740992) {
				return int(c.test)
			}
			v = Value{kind: KindNumber, num: float64(c.xk ^ int32(int64(v.num)))}
		}
		if c.or {
			if t, ok := fastTruthy(v); !ok || !t {
				return int(c.test)
			}
		}
		eq, ok := fastStrictEquals(disc, v)
		if !ok {
			return int(c.test)
		}
		if eq {
			return int(c.body)
		}
	}
	return int(t.noMatch)
}

// switchTargetStr is switchTarget's scan for a flat string discriminant
// (the inner-VM case): identity and length first, no type switch per
// non-string case value.
func (vm *vm) switchTargetStr(f *frame, t *switchTable, stack []Value, ds *jsString, from int) int {
	var e *Env
	envDepth := int32(-1)
	n := ds.n
	last := byte(0)
	if len(ds.s) > 0 {
		last = ds.s[len(ds.s)-1]
	}
	for i := from; i < len(t.cases); i++ {
		c := &t.cases[i]
		var v Value
		switch c.kind {
		case scEnv:
			if c.depth != envDepth {
				e = f.env
				d := c.depth
				for d >= 2 {
					e = e.grand
					d -= 2
				}
				if d == 1 {
					e = e.parent
				}
				envDepth = c.depth
			}
			v = e.slots[c.idx]
		case scConst:
			v = f.code.consts[c.idx]
		case scLocal:
			v = stack[int(f.lb)+int(c.idx)]
		case scArg:
			v = stack[int(f.base)+int(c.idx)]
		default:
			return int(c.test)
		}
		if c.key != nil {
			if v.kind == kindEmpty {
				return int(c.test)
			}
			var ok bool
			if v, ok = switchElem(f, stack, v, c.key); !ok {
				return int(c.test)
			}
		}
		if v.kind != KindString {
			// never === to a string; an `X || ...` case must see X truthy
			if v.kind == kindEmpty {
				return int(c.test)
			}
			if c.xor && v.kind != KindNumber {
				return int(c.test) // valueOf may run
			}
			if c.or {
				if t, ok := fastTruthy(v); !ok || !t {
					return int(c.test)
				}
			}
			continue
		}
		if c.xor {
			continue // a number (ToNumber of a string runs no code): never === a string
		}
		vs := v.ref.(*jsString)
		if vs == ds {
			if c.or && n == 0 {
				return int(c.test) // "" is falsy
			}
			return int(c.body)
		}
		if vs.n != n {
			if c.or && vs.n == 0 {
				return int(c.test)
			}
			continue
		}
		if vs.left != nil {
			return int(c.test)
		}
		if a := vs.s; len(a) == len(ds.s) && (len(a) == 0 || a[len(a)-1] == last) && a == ds.s {
			if c.or && n == 0 {
				return int(c.test)
			}
			return int(c.body)
		}
	}
	return int(t.noMatch)
}

// switchTableBuilder collects a switch's case descriptors while the
// compiler emits the generic tests; labels resolve when the switch ends.
type switchTableBuilder struct {
	cases      []switchCase
	tests      []*label
	bodies     []int // case index of each non-default case
	strs       []string
	nums       []float64
	isNum      []bool
	allConst   bool
	constCount int
	resumes    []int // code positions of the opSwitchResume table operands
}

// add records non-default case i (its generic test starts at testL).
func (sb *switchTableBuilder) add(c *compiler, i int, test syntax.Expr, testL *label) {
	sc, num, str, isNum, isStr := c.switchCaseKind(test)
	if sc.kind == scConst {
		if isStr {
			sc.idx = c.constant(wstr(str))
		} else {
			sc.idx = c.constant(Number(num))
		}
		sb.constCount++
	} else {
		sb.allConst = false
	}
	sb.cases = append(sb.cases, sc)
	sb.tests = append(sb.tests, testL)
	sb.bodies = append(sb.bodies, i)
	sb.strs = append(sb.strs, str)
	sb.nums = append(sb.nums, num)
	sb.isNum = append(sb.isNum, isNum)
}

// switchScanWorthIt reports whether at least minSwitchScan case tests can
// be scanned.
func (c *compiler) switchScanWorthIt(cases []*syntax.SwitchCase) bool {
	n := 0
	for _, cs := range cases {
		if cs.Test == nil {
			continue
		}
		if sc, _, _, _, _ := c.switchCaseKind(cs.Test); sc.kind != scGeneric {
			if n++; n >= minSwitchScan {
				return true
			}
		}
	}
	return false
}

// finish resolves the table once every label is bound.
func (sb *switchTableBuilder) finish(caseLabels []*label, noMatch *label) *switchTable {
	t := &switchTable{cases: sb.cases, noMatch: int32(noMatch.pos)}
	for k := range t.cases {
		t.cases[k].test = int32(sb.tests[k].pos)
		t.cases[k].body = int32(caseLabels[sb.bodies[k]].pos)
	}
	if sb.allConst && sb.constCount >= minSwitchConstMap {
		t.strs = map[string]int32{}
		t.nums = map[float64]int32{}
		for k, sc := range t.cases {
			if sb.isNum[k] {
				n := sb.nums[k]
				if n != n {
					continue // NaN matches nothing
				}
				if n == 0 {
					n = 0
				}
				if _, dup := t.nums[n]; !dup {
					t.nums[n] = sc.body
				}
			} else if _, dup := t.strs[sb.strs[k]]; !dup {
				t.strs[sb.strs[k]] = sc.body
			}
		}
	}
	return t
}

// switchCaseKind classifies a case test for the scan (compiler side; the
// current scope is the switch's).
func (c *compiler) switchCaseKind(test syntax.Expr) (sc switchCase, num float64, str string, isNum, isStr bool) {
	test = unparenExpr(test)
	switch x := test.(type) {
	case *syntax.StringLiteral:
		return switchCase{kind: scConst}, 0, x.Value, false, true
	case *syntax.LogicalExpr:
		if x.Op != "||" {
			return switchCase{}, 0, "", false, false
		}
		id, ok := unparenExpr(x.L).(*syntax.Identifier)
		if !ok {
			return switchCase{}, 0, "", false, false
		}
		sc = c.switchVarCase(id.Name)
		sc.or = sc.kind != scGeneric
		return sc, 0, "", false, false
	case *syntax.Identifier:
		return c.switchVarCase(x.Name), 0, "", false, false
	case *syntax.BinaryExpr:
		if x.Op != "^" {
			break
		}
		l, r := unparenExpr(x.L), unparenExpr(x.R)
		if _, ok := l.(*syntax.Identifier); ok {
			l, r = r, l
		}
		id, ok := r.(*syntax.Identifier)
		if !ok {
			break
		}
		k, ok := foldNumber(l, 0)
		if !ok {
			break
		}
		if sc = c.switchVarCase(id.Name); sc.kind != scGeneric {
			sc.xor, sc.xk = true, toInt32(k)
			return sc, 0, "", false, false
		}
		return switchCase{}, 0, "", false, false
	case *syntax.MemberExpr:
		// A[k]: obfuscators' string tables
		if !x.Computed || x.Optional {
			break
		}
		id, ok := unparenExpr(x.Object).(*syntax.Identifier)
		if !ok {
			break
		}
		k := c.switchKeyOf(x.Property)
		if k == nil {
			break
		}
		if sc = c.switchVarCase(id.Name); sc.kind != scGeneric {
			sc.key = k
			return sc, 0, "", false, false
		}
		return switchCase{}, 0, "", false, false
	}
	if n, ok := foldNumber(test, 0); ok {
		return switchCase{kind: scConst}, n, "", true, false
	}
	return switchCase{}, 0, "", false, false
}

// switchKeyOf describes the index expression of an `A[k]` case, or nil.
func (c *compiler) switchKeyOf(e syntax.Expr) *switchKey {
	e = unparenExpr(e)
	if n, ok := foldNumber(e, 0); ok {
		return &switchKey{kind: scConst, num: n}
	}
	var id *syntax.Identifier
	xor, xk := false, int32(0)
	switch x := e.(type) {
	case *syntax.Identifier:
		id = x
	case *syntax.BinaryExpr:
		if x.Op != "^" {
			return nil
		}
		l, r := unparenExpr(x.L), unparenExpr(x.R)
		if _, ok := l.(*syntax.Identifier); ok {
			l, r = r, l
		}
		var ok bool
		if id, ok = r.(*syntax.Identifier); !ok {
			return nil
		}
		k, ok := foldNumber(l, 0)
		if !ok {
			return nil
		}
		xor, xk = true, toInt32(k)
	default:
		return nil
	}
	v := c.switchVarCase(id.Name)
	if v.kind == scGeneric {
		return nil
	}
	return &switchKey{kind: v.kind, xor: xor, xk: xk, depth: v.depth, idx: v.idx}
}

func unparenExpr(e syntax.Expr) syntax.Expr {
	for {
		p, ok := e.(*syntax.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}

// switchVarCase describes reading variable name, if that has no side effect
// (no with/eval lookup, no global object property, no import binding).
func (c *compiler) switchVarCase(name string) switchCase {
	r := c.resolve(name)
	if r.dynamic || r.global || r.b == nil || c.paramTDZ[r.b] {
		return switchCase{}
	}
	b := r.b
	switch b.loc {
	case locReg:
		return switchCase{kind: scLocal, idx: int32(b.index)}
	case locArg:
		return switchCase{kind: scArg, idx: int32(b.index)}
	case locEnv:
		return switchCase{kind: scEnv, depth: c.envDepth(b), idx: int32(b.index)}
	}
	return switchCase{}
}
