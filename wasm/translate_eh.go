package wasm

// Translation of exception handling (try_table, throw, throw_ref and the
// legacy try / catch / catch_all / rethrow / delegate), tail calls and the
// typed function reference instructions.

// heapType reads an s33 heap type immediate and returns the nullable
// reference type it denotes.
func (t *translator) heapType() ValType {
	v := t.i64() // s33
	if v >= 0 {
		return ConcreteRef(uint32(v), true)
	}
	switch v {
	case -16:
		return FuncRef
	case -17:
		return ExternRef
	case -18:
		return AnyRef
	case -19:
		return EqRef
	case -20:
		return I31Ref
	case -21:
		return StructRef
	case -22:
		return ArrayRef
	case -23:
		return ExnRef
	case -15:
		return NullRef
	case -14:
		return NullExternRef
	case -13:
		return NullFuncRef
	case -12:
		return NullExnRef
	}
	panic(errBadBody)
}

// valType reads a value type immediate.
func (t *translator) valType() ValType {
	b := t.byte1()
	switch b {
	case 0x63: // ref null ht
		return t.heapType()
	case 0x64: // ref ht
		return RefType(t.heapType(), false)
	}
	return ValType(b)
}

// tagType returns the signature of tag idx.
func (t *translator) tagType(idx uint32) *FuncType {
	if uint64(idx) >= uint64(len(t.m.tagTypes)) {
		panic(errBadBody)
	}
	return t.m.types[t.m.tagTypes[idx]]
}

// openHandler starts the protected range of the try / try_table frame c.
func (t *translator) openHandler(c *ctrlFrame) {
	parent := int32(-1)
	if n := len(t.openH); n > 0 {
		parent = int32(t.openH[n-1])
	}
	c.handler = len(t.handlers)
	t.handlers = append(t.handlers, handler{start: uint32(t.bind()), parent: parent})
	t.openH = append(t.openH, c.handler)
}

// closeHandler ends the protected range of c (at the current pc).
func (t *translator) closeHandler(c *ctrlFrame) {
	if c.handler < 0 {
		return
	}
	if n := len(t.openH); n > 0 && t.openH[n-1] == c.handler {
		t.handlers[c.handler].end = uint32(len(t.code))
		t.openH = t.openH[:n-1]
	}
}

// legacyDepth is the number of enclosing legacy try frames.
func (t *translator) legacyDepth() int {
	n := 0
	for i := range t.ctrls {
		if t.ctrls[i].kind == ckTry {
			n++
		}
	}
	return n
}

func (t *translator) noteHeight(h int) {
	if h > t.maxHeight {
		t.maxHeight = h
	}
}

// tryTable translates try_table: blocktype, catch clauses, body.
func (t *translator) tryTable() {
	p, r := t.blockType()
	type clause struct {
		kind byte
		tag  uint32
		lbl  uint32
	}
	n := t.u32()
	if uint64(n) > uint64(len(t.body)) {
		panic(errBadBody)
	}
	cl := make([]clause, n)
	for i := range cl {
		cl[i].kind = t.byte1()
		switch cl[i].kind {
		case 0x00, 0x01: // catch, catch_ref
			cl[i].tag = t.u32()
			cl[i].lbl = t.u32()
		case 0x02, 0x03: // catch_all, catch_all_ref
			cl[i].lbl = t.u32()
		default:
			panic(errBadBody)
		}
	}
	t.enterBlock(ckTryTable, p, r)
	c := t.cur()
	if c.deadEntry {
		return
	}
	// Landing pads: the unwinder stores the payload into the target
	// label's slots and jumps to the pad, which branches to the label.
	skip := t.emit(opJmp, 0, 0, 0)
	var catches []catchClause
	for _, k := range cl {
		lc := t.label(k.lbl + 1)
		cc := catchClause{tag: -1, exnSlot: -1, ref: k.kind == 0x01 || k.kind == 0x03}
		np := 0
		if k.kind <= 0x01 {
			cc.tag = int32(k.tag)
			tt := t.tagType(k.tag)
			np = len(tt.Params)
			for _, pt := range tt.Params {
				t.noteType(pt)
			}
		}
		if cc.ref {
			t.usesRefs = true
		}
		cc.pad = uint32(t.bind())
		if lc.kind == ckFunc {
			cc.slot = 0
			t.emit(opReturn, 0, 0, 0)
		} else {
			cc.slot = t.home(lc.height)
			t.noteHeight(lc.height + np + 1)
			t.addFix(lc, t.emit(opJmp, 0, 0, 0))
		}
		catches = append(catches, cc)
	}
	t.code[skip].c = uint32(t.bind())
	t.openHandler(c)
	t.handlers[c.handler].catches = catches
}

// tryLegacy translates the legacy try.
func (t *translator) tryLegacy() {
	p, r := t.blockType()
	t.enterBlock(ckTry, p, r)
	c := t.cur()
	depth := t.legacyDepth() - 1
	if depth+1 > t.tryDepth {
		t.tryDepth = depth + 1
	}
	c.exnSlot = t.numLocals + uint32(depth)
	if c.deadEntry {
		return
	}
	t.openHandler(c)
}

// catchLegacy translates catch (tag >= 0) and catch_all (tag < 0).
func (t *translator) catchLegacy(tag int64) {
	c := t.cur()
	if c.kind != ckTry {
		panic(errBadBody)
	}
	var params []ValType
	if tag >= 0 {
		params = t.tagType(uint32(tag)).Params
	}
	if c.deadEntry {
		c.inCatch = true
		return
	}
	t.closeHandler(c)
	if !c.unreachable {
		t.moveTo(c)
		t.addFix(c, t.emit(opJmp, 0, 0, 0))
	}
	pad := t.bind()
	t.stack = t.stack[:c.height]
	for _, pt := range params {
		t.pushTemp(pt)
	}
	c.unreachable = false
	c.inCatch = true
	if c.handler >= 0 && uint32(c.exnSlot) < t.numLocals+t.numHidden {
		h := &t.handlers[c.handler]
		h.catches = append(h.catches, catchClause{tag: int32(tag), pad: uint32(pad), slot: t.home(c.height), exnSlot: int32(c.exnSlot)})
	}
}

// delegateLegacy ends a legacy try with delegate d.
func (t *translator) delegateLegacy(d uint32) {
	c := t.cur()
	if c.kind != ckTry {
		panic(errBadBody)
	}
	if !c.deadEntry && c.handler >= 0 {
		t.closeHandler(c)
		// Exceptions go to the handlers around label d (counted from
		// outside the try): the innermost open handler whose frame is
		// that label or encloses it.
		target := len(t.ctrls) - 2 - int(d)
		if target < 0 {
			panic(errBadBody)
		}
		parent := int32(-1)
		for i := len(t.openH) - 1; i >= 0; i-- {
			if t.handlerFrame(t.openH[i]) <= target {
				parent = int32(t.openH[i])
				break
			}
		}
		t.handlers[c.handler].parent = parent
	}
	t.doEnd()
}

// handlerFrame returns the index in t.ctrls of the frame owning handler h.
func (t *translator) handlerFrame(h int) int {
	for i := len(t.ctrls) - 1; i >= 0; i-- {
		if t.ctrls[i].handler == h {
			return i
		}
	}
	return -1
}

// rethrowLegacy translates rethrow d.
func (t *translator) rethrowLegacy(d uint32) {
	c := t.label(d)
	if t.dead() {
		return
	}
	if c.kind != ckTry || !c.inCatch {
		panic(errBadBody)
	}
	t.emit(opRethrow, c.exnSlot, 0, 0)
	t.setUnreachable()
}

// throw translates throw tag.
func (t *translator) throw(tag uint32) {
	tt := t.tagType(tag)
	np := len(tt.Params)
	t.materializeTop(np)
	base := len(t.stack) - np
	a := t.home(base)
	t.stack = t.stack[:base]
	t.noteHeight(base + 1)
	t.emit(opThrow, a, tag, 0)
	t.setUnreachable()
}

// tailCall translates return_call, return_call_indirect and
// return_call_ref: the arguments (and the table index or function
// reference) are moved into place and the callee replaces the frame.
func (t *translator) tailCall(ft *FuncType, op uint16, b, c uint32, extra int) {
	np := len(ft.Params)
	t.materializeTop(np + extra)
	argBase := len(t.stack) - np - extra
	for _, p := range ft.Params {
		t.noteType(p)
	}
	for _, r := range ft.Results {
		t.noteType(r)
	}
	t.stack = t.stack[:argBase]
	t.emit(op, t.home(argBase), b, c)
	t.noteHeight(argBase + np + extra)
	t.setUnreachable()
}

// brOnNull translates br_on_null (onNull) and br_on_non_null.
func (t *translator) brOnNull(d uint32, onNull bool) {
	c := t.label(d)
	ri := len(t.stack) - 1
	ref := t.stack[ri]
	s := t.slotOf(ref, ri)
	if ref.kind == kConst {
		t.stack[ri] = opnd{kind: kTemp, t: ref.t, slot: s}
		ref = t.stack[ri]
	}
	t.usesRefs = true
	if onNull {
		// The label gets the values below the reference.
		t.stack = t.stack[:ri]
		if t.inPlace(c) {
			t.addFix(c, t.emit(opBrNull, s, 0, 0))
		} else {
			skip := t.emit(opBrNonNull, s, 0, 0)
			t.branch(c)
			t.code[skip].c = uint32(t.bind())
		}
		ref.t = RefType(ref.t, false)
		t.stack = append(t.stack, ref)
		return
	}
	// br_on_non_null: the label gets the reference as its last value.
	if t.inPlace(c) {
		t.addFix(c, t.emit(opBrNonNull, s, 0, 0))
	} else {
		skip := t.emit(opBrNull, s, 0, 0)
		t.branch(c)
		t.code[skip].c = uint32(t.bind())
	}
	t.stack = t.stack[:ri]
}
