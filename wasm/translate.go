package wasm

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"browser/wasm/internal/wazero/leb128"
	rawwasm "browser/wasm/internal/wazero/wasm"
)

// The translator turns a validated function body into register IR. Wasm
// locals map to frame slots 0..numLocals-1, followed by numHidden slots
// holding the exceptions caught by legacy catch blocks (for rethrow); the
// operand at stack height h lives in slot numLocals+numHidden+h (its
// "home"). Operands are tracked virtually
// (a local, a constant, or a value in its home slot) so local.get and
// constants cost nothing until an instruction consumes them; results are
// forwarded into local.set targets, constants fold into immediate forms,
// and compares fuse with the branches that consume them.

type instr struct {
	op      uint16
	d       uint16 // fourth operand of superinstructions (fills the padding: still 16 bytes)
	a, b, c uint32
}

type compiledFunc struct {
	code       []instr
	brTable    []uint32
	numParams  int
	numLocals  int // params + declared locals
	numResults int
	frameSize  int
	usesRefs   bool
	usesV128   bool
	handlers   []handler // exception handlers, by start (inner after outer)

	// native, if set, runs the function in Go instead (a recognised
	// function, intrinsics.go) on its nativeSlots argument/result slots;
	// it reports false to have the IR run after all (nothing done).
	native      nativeFunc
	nativeSlots int
}

// handler protects the IR range [start, end) of a try_table or legacy try
// body. An exception raised by an instruction in the range (a throw, or a
// call whose callee throws) is matched against catches in order; without a
// match the search continues at parent (the enclosing handler, or the
// target of a legacy delegate), then in the caller.
type handler struct {
	start, end uint32
	parent     int32
	catches    []catchClause
}

type catchClause struct {
	tag     int32  // instance tag index; -1 for catch_all
	ref     bool   // deliver the exnref after the payload (catch_ref, catch_all_ref)
	pad     uint32 // landing pc
	slot    uint32 // first payload slot
	exnSlot int32  // legacy catch: slot keeping the exception for rethrow (-1: none)
}

// maxFrameSlots bounds the frame of one function.
const maxFrameSlots = 1 << 20

// maxCodeLen bounds the IR of one function (16 bytes per instruction).
// br_table trampolines can emit many moves per Wasm instruction, so emit
// checks it on every instruction.
const maxCodeLen = 1 << 22

var errTooComplex = &Trap{Code: TrapTooComplex, Msg: "function too large to run"}

// irBudget bounds the IR of all translated functions of a module: a small
// multiple of the binary size (real modules need about one instruction per
// byte), so that a small module cannot make the engine retain gigabytes.
func (m *Module) irBudget() int {
	return max(irBudgetMin, irPerByte*m.size)
}

const (
	irBudgetMin = 1 << 22 // 64 MiB of IR
	irPerByte   = 8
)

// compile returns the IR of defined function idx, translating it once.
func (m *Module) compile(idx uint32) (*compiledFunc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if uint64(idx) >= uint64(len(m.compiled)) {
		return nil, errors.New("wasm: bad function index")
	}
	if cf := m.compiled[idx]; cf != nil {
		if cf.code == nil {
			return nil, errTooComplex
		}
		return cf, nil
	}
	cf, err := translate(m, idx, min(maxCodeLen, m.irBudget()-m.irTotal))
	if err != nil {
		m.compiled[idx] = &compiledFunc{} // remember the failure
		return nil, err
	}
	if m.charge != nil {
		if err := m.charge.set(m.chargeLen + irCost(cf)); err != nil {
			return nil, err // process budget exhausted; may succeed later
		}
		m.chargeLen += irCost(cf)
	}
	m.irTotal += len(cf.code) + len(cf.handlers)*2
	if !m.plainIR && intrinsicsOn {
		cf.native, cf.nativeSlots = matchIntrinsic(m, idx)
	}
	m.compiled[idx] = cf
	return cf, nil
}

const (
	kTemp uint8 = iota
	kLocal
	kConst
)

type opnd struct {
	kind uint8
	t    ValType
	slot uint32 // kTemp: home slot; kLocal: local index
	k    uint64 // kConst bits
}

const (
	ckFunc = iota
	ckBlock
	ckLoop
	ckIf
	ckTryTable
	ckTry // legacy try
)

type ctrlFrame struct {
	kind            int
	height          int // label height: branch values go to home(height)...
	params, results []ValType
	start           int   // loop: branch target
	fixups          []int // forward branches to patch: instr index, or ^brTable index
	elseFix         int   // if: branch to the else part (-1: none)
	hasElse         bool
	unreachable     bool // rest of the current part is dead
	deadEntry       bool // the whole block is dead (entered while unreachable)
	handler         int  // try_table / try: index in translator.handlers (-1: none)
	inCatch         bool // legacy try: in a catch / catch_all part
	exnSlot         uint32
}

func (c *ctrlFrame) arity() []ValType {
	if c.kind == ckLoop {
		return c.params
	}
	return c.results
}

type openHandler struct {
	handler int
	frame   int
}

type translator struct {
	m              *Module
	body           []byte
	pc             int
	localT         []ValType
	numLocals      uint32
	numHidden      uint32 // legacy catch exception slots after the locals
	numParams      int
	results        []ValType
	handlers       []handler
	openH          []openHandler // handlers whose body is being translated, innermost last
	legacyTryDepth int           // active enclosing ckTry frames
	tryDepth       int           // legacy try nesting depth needed (hidden slots)

	code      []instr
	brTable   []uint32
	stack     []opnd
	ctrls     []ctrlFrame
	maxHeight int
	usesRefs  bool
	usesV128  bool
	fwd       int // index of the last instruction if its 'a' is a pure destination, else -1
	movAt     int // index of the last instruction if it is an opMov that a next move may fuse with (no label since), else -1
	lastBind  int // code index of the last label (instructions before it are not fused with later ones)
	codeLimit int // maximum len(code)
	err       error
}

var errBadBody = errors.New("wasm: malformed function body")

func translate(m *Module, idx uint32, codeLimit int) (cf *compiledFunc, err error) {
	defer func() {
		if r := recover(); r != nil {
			reportBug("translate", r)
			cf, err = nil, &ErrInternal{Panic: r}
		}
	}()
	t, err := translateHidden(m, idx, codeLimit, 0)
	if err == nil && t.tryDepth > int(t.numHidden) {
		// Legacy catch blocks need slots below the operand stack: one
		// more pass now that their nesting depth is known.
		t, err = translateHidden(m, idx, codeLimit, uint32(t.tryDepth))
	}
	if err != nil {
		return nil, err
	}
	return t.finish(), nil
}

func translateHidden(m *Module, idx uint32, codeLimit int, hidden uint32) (*translator, error) {
	raw := m.raw
	ft := m.types[raw.FunctionSection[idx]]
	code := &raw.CodeSection[idx]
	t := &translator{m: m, body: code.Body, fwd: -1, movAt: -1, results: ft.Results, codeLimit: codeLimit, numHidden: hidden}
	if hidden > 0 {
		t.usesRefs = true
	}
	t.numParams = len(ft.Params)
	t.localT = append(t.localT, ft.Params...)
	t.localT = append(t.localT, convTypes(code.LocalTypes)...)
	t.numLocals = uint32(len(t.localT))
	for _, lt := range t.localT {
		t.noteType(lt)
	}
	for _, rt := range ft.Results {
		t.noteType(rt)
	}
	if len(ft.Results) > t.maxHeight {
		t.maxHeight = len(ft.Results)
	}
	t.ctrls = append(t.ctrls, ctrlFrame{kind: ckFunc, results: ft.Results, elseFix: -1, handler: -1})
	if err := t.run(); err != nil {
		return nil, err
	}
	frame := int(t.numLocals) + int(t.numHidden) + t.maxHeight + 1
	if frame > maxFrameSlots || len(t.code) > t.codeLimit {
		return nil, errTooComplex
	}
	return t, nil
}

func (t *translator) finish() *compiledFunc {
	return &compiledFunc{
		code:       t.code,
		brTable:    t.brTable,
		numParams:  t.numParams,
		numLocals:  int(t.numLocals),
		numResults: len(t.results),
		frameSize:  int(t.numLocals) + int(t.numHidden) + t.maxHeight + 1,
		usesRefs:   t.usesRefs,
		usesV128:   t.usesV128,
		handlers:   t.handlers,
	}
}

// ---- emission helpers ----

func (t *translator) home(h int) uint32 { return t.numLocals + t.numHidden + uint32(h) }

func (t *translator) emit(op uint16, a, b, c uint32) int {
	if len(t.code) >= t.codeLimit {
		panic(errTooComplex)
	}
	t.code = append(t.code, instr{op: op, a: a, b: b, c: c})
	t.fwd = -1
	return len(t.code) - 1
}

// emitDest emits an instruction whose a operand is a pure destination.
func (t *translator) emitDest(op uint16, a, b, c uint32) int {
	i := t.emit(op, a, b, c)
	t.fwd = i
	return i
}

func (t *translator) bind() int {
	t.fwd, t.movAt = -1, -1
	t.lastBind = len(t.code)
	return len(t.code)
}

func (t *translator) pushTemp(vt ValType) uint32 {
	h := len(t.stack)
	if h >= maxFrameSlots {
		panic(errTooComplex)
	}
	t.stack = append(t.stack, opnd{kind: kTemp, t: vt, slot: t.home(h)})
	if h+1 > t.maxHeight {
		t.maxHeight = h + 1
	}
	t.noteType(vt)
	return t.home(h)
}

// noteType records that the frame holds values of type vt (references and
// v128 high halves live in slot arrays parallel to the numeric slots).
func (t *translator) noteType(vt ValType) {
	if vt.IsRef() {
		t.usesRefs = true
	} else if vt == V128 {
		t.usesV128 = true
	}
}

// maxLocalRefDepth is the operand stack depth from which local.get /
// local.tee values are copied at once instead of staying references to
// the local (kLocal). Scans for kLocal operands (local.set, block entry)
// then only look at the bottom of the stack, keeping translation linear.
const maxLocalRefDepth = 64

// localRefs returns the part of the operand stack that may hold kLocal
// operands.
func (t *translator) localRefs() []opnd {
	return t.stack[:min(len(t.stack), maxLocalRefDepth)]
}

func (t *translator) push(o opnd) {
	if len(t.stack) >= maxFrameSlots {
		panic(errTooComplex)
	}
	if o.kind == kLocal && len(t.stack) >= maxLocalRefDepth {
		h := t.home(len(t.stack))
		t.emitMove(h, o)
		o = opnd{kind: kTemp, t: o.t, slot: h}
		t.noteType(o.t)
	}
	t.stack = append(t.stack, o)
	if len(t.stack) > t.maxHeight {
		t.maxHeight = len(t.stack)
	}
}

func (t *translator) pop() (opnd, int) {
	n := len(t.stack) - 1
	if n < 0 {
		panic("wasm translate: operand stack underflow")
	}
	o := t.stack[n]
	t.stack = t.stack[:n]
	return o, n
}

// emitMove copies operand o into slot dst.
func (t *translator) emitMove(dst uint32, o opnd) {
	switch o.kind {
	case kConst:
		if o.t == I64 || o.t == F64 {
			if o.k>>32 == 0 {
				t.emitDest(opConst32, dst, uint32(o.k), 0)
			} else {
				t.emitDest(opConst64, dst, uint32(o.k), uint32(o.k>>32))
			}
		} else {
			t.emitDest(opConst32, dst, uint32(o.k), 0)
		}
	default:
		if o.slot == dst {
			return
		}
		switch {
		case o.t.IsRef():
			t.emitDest(opMovRef, dst, o.slot, 0)
		case o.t == V128:
			t.emitDest(opMovV128, dst, o.slot, 0)
		default:
			if last := len(t.code) - 1; t.movAt == last && last >= 0 && t.code[last].op == opMov && dst < 1<<16 && !t.m.plainIR {
				// fuse with the move just emitted (no label between)
				t.code[last].op, t.code[last].c, t.code[last].d = opMov2, o.slot, uint16(dst)
				t.fwd, t.movAt = -1, -1
				return
			}
			t.movAt = t.emitDest(opMov, dst, o.slot, 0)
		}
	}
}

// materialize puts stack[i] into its home slot.
func (t *translator) materialize(i int) {
	o := t.stack[i]
	if o.kind == kTemp {
		return
	}
	h := t.home(i)
	t.emitMove(h, o)
	t.stack[i] = opnd{kind: kTemp, t: o.t, slot: h}
}

func (t *translator) materializeTop(n int) {
	for i := len(t.stack) - n; i < len(t.stack); i++ {
		t.materialize(i)
	}
}

func (t *translator) materializeLocals() {
	for i := range t.localRefs() {
		if t.stack[i].kind == kLocal {
			t.materialize(i)
		}
	}
}

// slotOf returns a slot holding operand o, which was at stack index i
// (constants are materialized into their home slot).
func (t *translator) slotOf(o opnd, i int) uint32 {
	if o.kind == kConst {
		h := t.home(i)
		t.emitMove(h, o)
		return h
	}
	return o.slot
}

// ---- immediates ----

func (t *translator) u32() uint32 {
	v, n, err := leb128.LoadUint32(t.body[t.pc:])
	if err != nil {
		panic(errBadBody)
	}
	t.pc += int(n)
	return v
}

func (t *translator) i32() int32 {
	v, n, err := leb128.LoadInt32(t.body[t.pc:])
	if err != nil {
		panic(errBadBody)
	}
	t.pc += int(n)
	return v
}

func (t *translator) i64() int64 {
	v, n, err := leb128.LoadInt64(t.body[t.pc:])
	if err != nil {
		panic(errBadBody)
	}
	t.pc += int(n)
	return v
}

func (t *translator) byte1() byte {
	if t.pc >= len(t.body) {
		panic(errBadBody)
	}
	b := t.body[t.pc]
	t.pc++
	return b
}

func (t *translator) blockType() (params, results []ValType) {
	r := bytes.NewReader(t.body[t.pc:])
	bt, n, err := rawwasm.DecodeBlockType(t.m.raw.TypeSection, r, t.m.features.core())
	if err != nil {
		panic(errBadBody)
	}
	t.pc += int(n)
	return convTypes(bt.Params), convTypes(bt.Results)
}

// ---- control ----

func (t *translator) cur() *ctrlFrame { return &t.ctrls[len(t.ctrls)-1] }

func (t *translator) dead() bool { return t.cur().unreachable }

func (t *translator) setUnreachable() { t.cur().unreachable = true }

func (t *translator) label(depth uint32) *ctrlFrame {
	if uint64(depth) >= uint64(len(t.ctrls)) {
		panic(errBadBody)
	}
	return &t.ctrls[len(t.ctrls)-1-int(depth)]
}

func (t *translator) addFix(c *ctrlFrame, idx int) {
	if c.kind == ckLoop {
		t.code[idx].c = uint32(c.start)
	} else {
		c.fixups = append(c.fixups, idx)
	}
}

func (t *translator) patch(c *ctrlFrame, pc int) {
	for _, f := range c.fixups {
		if f >= 0 {
			t.code[f].c = uint32(pc)
		} else {
			t.brTable[^f] = uint32(pc)
		}
	}
	c.fixups = nil
}

// inPlace reports whether a branch to c needs no moves.
func (t *translator) inPlace(c *ctrlFrame) bool {
	if c.kind == ckFunc {
		return false
	}
	n := len(c.arity())
	base := len(t.stack) - n
	if base != c.height {
		return false
	}
	for i := base; i < len(t.stack); i++ {
		if t.stack[i].kind != kTemp {
			return false
		}
	}
	return true
}

// moveTo copies the top arity values into the label's slots.
func (t *translator) moveTo(c *ctrlFrame) {
	n := len(c.arity())
	base := len(t.stack) - n
	for i := 0; i < n; i++ {
		t.emitMove(t.home(c.height+i), t.stack[base+i])
	}
}

// emitReturn moves the results to slots 0.. and returns. It leaves the
// virtual operand stack as it was: for br_if and br_table the emitted code
// only runs when the branch is taken, so the fall-through path (and later
// br_table trampolines) must not see operands as moved.
func (t *translator) emitReturn() {
	n := len(t.results)
	base := len(t.stack) - n
	var saved []opnd
	for i := base; i < len(t.stack); i++ {
		if o := t.stack[i]; o.kind == kLocal && o.slot < uint32(n) {
			// A result slot overlaps a local still read by a later
			// result: copy all results to their homes first.
			saved = append(saved, t.stack[base:]...)
			t.materializeTop(n)
			break
		}
	}
	for i := 0; i < n; i++ {
		t.emitMove(uint32(i), t.stack[base+i])
	}
	t.emit(opReturn, 0, 0, 0)
	if saved != nil {
		copy(t.stack[base:], saved)
	}
}

// branch emits an unconditional branch to c (moves included).
func (t *translator) branch(c *ctrlFrame) {
	if c.kind == ckFunc {
		t.emitReturn()
		return
	}
	t.moveTo(c)
	t.addFix(c, t.emit(opJmp, 0, 0, 0))
}

var brOfIR, brImmOfIR, immOfIR = map[uint16]uint16{}, map[uint16]uint16{}, map[uint16]uint16{}

func init() {
	for i := range numOps {
		ni := &numOps[i]
		if !ni.ok {
			continue
		}
		if ni.immOp != 0 {
			immOfIR[ni.op] = ni.immOp
		}
		if ni.brOp != 0 {
			brOfIR[ni.op] = ni.brOp
			if ni.immOp != 0 {
				brImmOfIR[ni.immOp] = ni.brImmOp
			}
		}
	}
}

// condBranch pops the condition and emits a branch taken when the
// condition is true (or false if !whenTrue); returns its index (target in c).
func (t *translator) condBranch(whenTrue bool) int {
	cond, ci := t.pop()
	if cond.kind == kTemp && t.fwd == len(t.code)-1 && t.fwd >= 0 && t.code[t.fwd].a == cond.slot {
		last := &t.code[t.fwd]
		var op uint16
		ok := true
		if b, isCmp := brOfIR[last.op]; isCmp {
			op = b
			*last = instr{op: op, a: last.b, b: last.c}
		} else if b, isCmp := brImmOfIR[last.op]; isCmp {
			op = b
			*last = instr{op: op, a: last.b, b: last.c}
		} else if last.op == opI32Eqz {
			op = opBrz
			*last = instr{op: op, a: last.b}
		} else {
			ok = false
		}
		if ok {
			if !whenTrue {
				switch op {
				case opBrz:
					last.op = opBrnz
				default:
					last.op = brInverse[op]
				}
			}
			t.fwd = -1
			return t.fuseIncBranch()
		}
	}
	s := t.slotOf(cond, ci)
	if whenTrue {
		return t.emit(opBrnz, s, 0, 0)
	}
	return t.emit(opBrz, s, 0, 0)
}

func (t *translator) enterBlock(kind int, params, results []ValType) {
	dead := t.dead()
	c := ctrlFrame{kind: kind, params: params, results: results, elseFix: -1, deadEntry: dead, unreachable: dead, handler: -1}
	if dead {
		c.height = len(t.stack)
		t.ctrls = append(t.ctrls, c)
		return
	}
	np := len(params)
	if kind == ckIf {
		// condition first
		fix := t.condBranchAfterMaterialize(np)
		c.elseFix = fix
	} else {
		t.materializeLocals()
		t.materializeTop(np)
	}
	c.height = len(t.stack) - np
	if kind == ckLoop {
		c.start = t.bind()
	}
	if kind == ckIf && np > 0 {
		// The then-part works on copies so the else part still sees the
		// original parameters.
		for i := 0; i < np; i++ {
			o := t.stack[c.height+i]
			d := t.pushTemp(o.t)
			t.emitMove(d, o)
		}
	}
	t.ctrls = append(t.ctrls, c)
}

// condBranchAfterMaterialize handles the 'if' entry: materializes locals
// and the parameters below the condition, then emits the branch to the
// else part. Moves emitted here write home slots below the condition's, so
// a condition computed into its home slot stays valid (fusion with its
// compare only happens if no move was needed).
func (t *translator) condBranchAfterMaterialize(np int) int {
	cond := t.stack[len(t.stack)-1]
	t.stack = t.stack[:len(t.stack)-1]
	t.materializeLocals()
	t.materializeTop(np)
	t.stack = append(t.stack, cond)
	return t.condBranch(false)
}

func (t *translator) doElse() {
	c := t.cur()
	if !c.deadEntry {
		if !c.unreachable {
			t.moveTo(c)
			t.addFix(c, t.emit(opJmp, 0, 0, 0))
		}
		pc := t.bind()
		if c.elseFix >= 0 {
			t.code[c.elseFix].c = uint32(pc)
			c.elseFix = -1
		}
		t.stack = t.stack[:c.height]
		for _, p := range c.params {
			t.pushTemp(p)
		}
		c.unreachable = false
	}
	c.hasElse = true
}

func (t *translator) doEnd() bool {
	c := t.cur()
	if c.kind == ckFunc {
		if !c.unreachable {
			t.emitReturn()
		}
		t.ctrls = t.ctrls[:0]
		return true
	}
	if c.deadEntry {
		if c.kind == ckTry {
			t.legacyTryDepth--
		}
		t.ctrls = t.ctrls[:len(t.ctrls)-1]
		return false
	}
	if c.kind == ckTry || c.kind == ckTryTable {
		t.closeHandler(c)
	}
	if !c.unreachable && c.kind != ckLoop {
		t.moveTo(c)
	} else if !c.unreachable {
		// loop end falls through with its results
		n := len(c.results)
		base := len(t.stack) - n
		for i := 0; i < n; i++ {
			t.emitMove(t.home(c.height+i), t.stack[base+i])
		}
	}
	pc := t.bind()
	if c.kind == ckIf && c.elseFix >= 0 {
		t.code[c.elseFix].c = uint32(pc)
	}
	t.patch(c, pc)
	h, results := c.height, c.results
	if c.kind == ckTry {
		t.legacyTryDepth--
	}
	t.ctrls = t.ctrls[:len(t.ctrls)-1]
	t.stack = t.stack[:h]
	for _, r := range results {
		t.pushTemp(r)
	}
	t.cur().unreachable = false
	return false
}

// ---- main loop ----

func (t *translator) run() (err error) {
	defer func() {
		if r := recover(); r != nil {
			if r == errBadBody {
				err = errBadBody
				return
			}
			if r == any(errTooComplex) {
				err = errTooComplex
				return
			}
			panic(r)
		}
	}()
	for t.pc < len(t.body) {
		op := t.body[t.pc]
		t.pc++
		if len(t.code) > maxCodeLen {
			return errTooComplex
		}
		switch op {
		case 0x00: // unreachable
			if !t.dead() {
				t.emit(opUnreachable, 0, 0, 0)
				t.setUnreachable()
			}
		case 0x01: // nop
		case 0x02, 0x03, 0x04: // block, loop, if
			p, r := t.blockType()
			kind := ckBlock
			if op == 0x03 {
				kind = ckLoop
			} else if op == 0x04 {
				kind = ckIf
			}
			t.enterBlock(kind, p, r)
		case 0x05: // else
			t.doElse()
		case 0x06: // try (legacy)
			t.tryLegacy()
		case 0x07: // catch (legacy)
			t.catchLegacy(int64(t.u32()))
		case 0x19: // catch_all (legacy)
			t.catchLegacy(-1)
		case 0x08: // throw
			tag := t.u32()
			if !t.dead() {
				t.throw(tag)
			}
		case 0x09: // rethrow (legacy)
			t.rethrowLegacy(t.u32())
		case 0x0a: // throw_ref
			if !t.dead() {
				v, vi := t.pop()
				t.emit(opThrowRef, t.slotOf(v, vi), 0, 0)
				t.usesRefs = true
				t.setUnreachable()
			}
		case 0x18: // delegate (legacy)
			t.delegateLegacy(t.u32())
		case 0x1f: // try_table
			t.tryTable()
		case 0x12: // return_call
			fi := t.u32()
			if !t.dead() {
				t.tailCall(t.m.types[t.m.funcTypes[fi]], opReturnCall, fi, 0, 0)
			}
		case 0x13: // return_call_indirect
			ti := t.u32()
			tab := t.u32()
			if !t.dead() {
				if t.tableIs64(tab) {
					t.sat64(len(t.stack) - 1)
				}
				t.tailCall(t.m.types[ti], opReturnCallIndirect, ti, tab, 1)
			}
		case 0x14: // call_ref
			ti := t.u32()
			if !t.dead() {
				t.usesRefs = true
				t.call(t.m.types[ti], opCallRef, ti, 0, 1)
			}
		case 0x15: // return_call_ref
			ti := t.u32()
			if !t.dead() {
				t.usesRefs = true
				t.tailCall(t.m.types[ti], opReturnCallRef, ti, 0, 1)
			}
		case 0xd4: // ref.as_non_null
			if !t.dead() {
				i := len(t.stack) - 1
				o := t.stack[i]
				t.emit(opRefAsNonNull, t.slotOf(o, i), 0, 0)
				t.stack[i].t = RefType(o.t, false)
			}
		case 0xd5, 0xd6: // br_on_null, br_on_non_null
			d := t.u32()
			if !t.dead() {
				t.brOnNull(d, op == 0xd5)
			}
		case 0x0b: // end
			if t.doEnd() {
				return nil
			}
		case 0x0c: // br
			d := t.u32()
			if t.dead() {
				continue
			}
			t.branch(t.label(d))
			t.setUnreachable()
		case 0x0d: // br_if
			d := t.u32()
			if t.dead() {
				continue
			}
			c := t.label(d)
			// peek: is a move needed once the condition is popped?
			cond := t.stack[len(t.stack)-1]
			t.stack = t.stack[:len(t.stack)-1]
			direct := t.inPlace(c)
			t.stack = append(t.stack, cond)
			if direct {
				t.addFix(c, t.condBranch(true))
			} else {
				skip := t.condBranch(false)
				t.branch(c)
				t.code[skip].c = uint32(t.bind())
			}
		case 0x0e: // br_table
			n := t.u32()
			if uint64(n) > uint64(len(t.body)) {
				panic(errBadBody)
			}
			depths := make([]uint32, n+1)
			for i := range depths {
				depths[i] = t.u32()
			}
			if t.dead() {
				continue
			}
			idx, ii := t.pop()
			s := t.slotOf(idx, ii)
			base := len(t.brTable)
			for range depths {
				t.brTable = append(t.brTable, 0)
			}
			t.emit(opBrTable, s, uint32(base), n)
			// One trampoline per target label (not per entry) for the
			// entries that need moves: branch leaves the virtual stack
			// unchanged, so it can be shared.
			type tramp struct {
				c       *ctrlFrame
				entries []int
			}
			var tramps []tramp
			trampOf := map[uint32]int{}
			for i, d := range depths {
				c := t.label(d)
				if t.inPlace(c) {
					if c.kind == ckLoop {
						t.brTable[base+i] = uint32(c.start)
					} else {
						c.fixups = append(c.fixups, ^(base + i))
					}
					continue
				}
				j, ok := trampOf[d]
				if !ok {
					j = len(tramps)
					trampOf[d] = j
					tramps = append(tramps, tramp{c: c})
				}
				tramps[j].entries = append(tramps[j].entries, base+i)
			}
			for _, tr := range tramps {
				pc := uint32(t.bind())
				for _, e := range tr.entries {
					t.brTable[e] = pc
				}
				t.branch(tr.c)
			}
			t.setUnreachable()
		case 0x0f: // return
			if !t.dead() {
				t.emitReturn()
				t.setUnreachable()
			}
		case 0x10: // call
			fi := t.u32()
			if t.dead() {
				continue
			}
			ft := t.m.types[t.m.funcTypes[fi]]
			t.call(ft, opCall, fi, 0, 0)
		case 0x11: // call_indirect
			ti := t.u32()
			tab := t.u32()
			if t.dead() {
				continue
			}
			if t.tableIs64(tab) {
				t.sat64(len(t.stack) - 1)
			}
			t.call(t.m.types[ti], opCallIndirect, ti, tab, 1)
		case 0x1a: // drop
			if !t.dead() {
				t.pop()
			}
		case 0x1b, 0x1c: // select, select t
			if op == 0x1c {
				n := t.u32()
				if uint64(n) > uint64(len(t.body)) {
					panic(errBadBody)
				}
				for i := uint32(0); i < n; i++ {
					t.valType()
				}
			}
			if t.dead() {
				continue
			}
			cond, ci := t.pop()
			v2, i2 := t.pop()
			cs := t.slotOf(cond, ci)
			s2 := t.slotOf(v2, i2)
			if t.fuseSelect(cs, s2) {
				continue
			}
			i1 := len(t.stack) - 1
			t.materialize(i1)
			v1 := t.stack[i1]
			switch {
			case v1.t.IsRef():
				t.emit(opSelectRef, v1.slot, s2, cs)
			case v1.t == V128:
				t.emit(opSelectV128, v1.slot, s2, cs)
			default:
				t.emit(opSelect, v1.slot, s2, cs)
			}
		case 0x20: // local.get
			x := t.u32()
			if t.dead() {
				continue
			}
			if uint64(x) >= uint64(len(t.localT)) {
				panic(errBadBody)
			}
			t.push(opnd{kind: kLocal, t: t.localT[x], slot: x})
		case 0x21, 0x22: // local.set, local.tee
			x := t.u32()
			if t.dead() {
				continue
			}
			t.localSet(x, op == 0x22)
		case 0x23: // global.get
			g := t.u32()
			if t.dead() {
				continue
			}
			gt := t.m.globalTypes[g].Type
			d := t.pushTemp(gt)
			switch {
			case gt.IsRef():
				t.emitDest(opGlobalGetRef, d, g, 0)
			case gt == V128:
				t.emitDest(opGlobalGetV128, d, g, 0)
			default:
				t.emitDest(opGlobalGet, d, g, 0)
			}
		case 0x24: // global.set
			g := t.u32()
			if t.dead() {
				continue
			}
			v, vi := t.pop()
			s := t.slotOf(v, vi)
			switch {
			case v.t.IsRef():
				t.emit(opGlobalSetRef, s, g, 0)
			case v.t == V128:
				t.emit(opGlobalSetV128, s, g, 0)
			default:
				t.emit(opGlobalSet, s, g, 0)
			}
		case 0x25: // table.get
			tab := t.u32()
			if t.dead() {
				continue
			}
			if t.tableIs64(tab) {
				t.sat64(len(t.stack) - 1)
			}
			i, ii := t.pop()
			s := t.slotOf(i, ii)
			d := t.pushTemp(t.m.tableTypes[tab].Elem)
			t.emitDest(opTableGet, d, s, tab)
		case 0x26: // table.set
			tab := t.u32()
			if t.dead() {
				continue
			}
			if t.tableIs64(tab) {
				t.sat64(len(t.stack) - 2)
			}
			t.materializeTop(2)
			a := t.stack[len(t.stack)-2].slot
			t.stack = t.stack[:len(t.stack)-2]
			t.usesRefs = true
			t.emit(opTableSet, a, 0, tab)
		case 0x28, 0x29, 0x2a, 0x2b, 0x2c, 0x2d, 0x2e, 0x2f, 0x30, 0x31, 0x32, 0x33, 0x34, 0x35:
			mi, off := t.memarg()
			if t.dead() {
				continue
			}
			lop, vt := loadOp(op)
			a, ai := t.pop()
			if t.fuseLoad(lop, vt, a, mi, off) {
				continue
			}
			s := t.slotOf(a, ai)
			c := t.memSel(mi, off)
			d := t.pushTemp(vt)
			t.emitDest(lop, d, s, c)
		case 0x36, 0x37, 0x38, 0x39, 0x3a, 0x3b, 0x3c, 0x3d, 0x3e:
			mi, off := t.memarg()
			if t.dead() {
				continue
			}
			sop := storeOp(op)
			v, vi := t.pop()
			a, ai := t.pop()
			if t.fuseStore(sop, v, vi, a, mi, off) {
				continue
			}
			vs := t.slotOf(v, vi)
			as := t.slotOf(a, ai)
			c := t.memSel(mi, off)
			t.emit(sop, vs, as, c)
		case 0x3f: // memory.size
			mi := t.u32()
			if t.dead() {
				continue
			}
			mt := t.memType(mi)
			vt := I32
			if mt.Is64 {
				vt = I64
			}
			d := t.pushTemp(vt)
			if mi != 0 {
				t.emitDest(opMemorySizeX, d, 0, mi)
			} else {
				t.emitDest(opMemorySize, d, b2u32(t.m.memShared), 0)
			}
		case 0x40: // memory.grow
			mi := t.u32()
			if t.dead() {
				continue
			}
			is64 := t.memType(mi).Is64
			if is64 {
				t.sat64(len(t.stack) - 1)
			}
			n, ni := t.pop()
			s := t.slotOf(n, ni)
			d := t.pushTemp(I32)
			if mi != 0 {
				t.emitDest(opMemoryGrowX, d, s, mi)
			} else {
				t.emitDest(opMemoryGrow, d, s, 0)
			}
			if is64 {
				t.grow64()
			}
		case 0x41: // i32.const
			v := t.i32()
			if !t.dead() {
				t.push(opnd{kind: kConst, t: I32, k: uint64(uint32(v))})
			}
		case 0x42: // i64.const
			v := t.i64()
			if !t.dead() {
				t.push(opnd{kind: kConst, t: I64, k: uint64(v)})
			}
		case 0x43: // f32.const
			if t.pc+4 > len(t.body) {
				panic(errBadBody)
			}
			v := binary.LittleEndian.Uint32(t.body[t.pc:])
			t.pc += 4
			if !t.dead() {
				t.push(opnd{kind: kConst, t: F32, k: uint64(v)})
			}
		case 0x44: // f64.const
			if t.pc+8 > len(t.body) {
				panic(errBadBody)
			}
			v := binary.LittleEndian.Uint64(t.body[t.pc:])
			t.pc += 8
			if !t.dead() {
				t.push(opnd{kind: kConst, t: F64, k: v})
			}
		case 0xbc, 0xbd, 0xbe, 0xbf: // reinterpret: same bits, new type
			if t.dead() {
				continue
			}
			t.stack[len(t.stack)-1].t = [...]ValType{I32, I64, F32, F64}[op-0xbc]
		case 0xd0: // ref.null
			vt := t.heapType()
			if t.dead() {
				continue
			}
			d := t.pushTemp(vt)
			t.emitDest(opRefNull, d, 0, 0)
		case 0xd1: // ref.is_null
			if t.dead() {
				continue
			}
			v, vi := t.pop()
			s := t.slotOf(v, vi)
			d := t.pushTemp(I32)
			t.emitDest(opRefIsNull, d, s, 0)
		case 0xd2: // ref.func
			f := t.u32()
			if t.dead() {
				continue
			}
			d := t.pushTemp(FuncRef)
			t.emitDest(opRefFunc, d, f, 0)
		case 0xfc:
			t.prefixFC()
		case 0xfd:
			t.prefixFD()
		case 0xfb:
			t.prefixFB()
		case 0xd3: // ref.eq
			if !t.dead() {
				y, yi := t.pop()
				x, xi := t.pop()
				sx, sy := t.slotOf(x, xi), t.slotOf(y, yi)
				t.usesRefs = true
				d := t.pushTemp(I32)
				t.emitDest(opRefEq, d, sx, sy)
			}
		case 0xfe:
			t.prefixFE()
		default:
			ni := &numOps[op]
			if !ni.ok {
				return fmt.Errorf("wasm: unsupported opcode 0x%x", op)
			}
			if !t.dead() {
				t.numeric(ni)
			}
		}
	}
	return errBadBody
}

func (t *translator) prefixFC() {
	sub := t.u32()
	if sub < 8 {
		if !t.dead() {
			t.numeric(&numOpsFC[sub])
		}
		return
	}
	switch sub {
	case 8: // memory.init seg mem
		seg := t.u32()
		mi := t.u32()
		if !t.dead() {
			if mi != 0 || t.memType(mi).Is64 {
				t.bulk(3, opMemoryInitX, seg, mi)
			} else {
				t.bulk(3, opMemoryInit, seg, 0)
			}
		}
	case 9: // data.drop
		seg := t.u32()
		if !t.dead() {
			t.emit(opDataDrop, 0, seg, 0)
		}
	case 10: // memory.copy dst src
		dm := t.u32()
		sm := t.u32()
		if !t.dead() {
			if dm != 0 || sm != 0 || t.memType(dm).Is64 || t.memType(sm).Is64 {
				t.bulk(3, opMemoryCopyX, dm, sm)
			} else {
				t.bulk(3, opMemoryCopy, 0, 0)
			}
		}
	case 11: // memory.fill mem
		mi := t.u32()
		if !t.dead() {
			if mi != 0 || t.memType(mi).Is64 {
				t.bulk(3, opMemoryFillX, 0, mi)
			} else {
				t.bulk(3, opMemoryFill, 0, 0)
			}
		}
	case 12: // table.init seg table
		seg := t.u32()
		tab := t.u32()
		if !t.dead() {
			if t.tableIs64(tab) {
				t.sat64Top(3, 1)
			}
			t.bulk(3, opTableInit, seg, tab)
		}
	case 13: // elem.drop
		seg := t.u32()
		if !t.dead() {
			t.emit(opElemDrop, 0, seg, 0)
		}
	case 14: // table.copy dst src
		d := t.u32()
		s := t.u32()
		if !t.dead() {
			t.sat64Top(3, copyMask64(t.tableIs64(d), t.tableIs64(s)))
			t.bulk(3, opTableCopy, d, s)
		}
	case 15: // table.grow
		tab := t.u32()
		if !t.dead() {
			// operands: init (ref), n (i32); the result replaces them
			is64 := t.tableIs64(tab)
			if is64 {
				t.sat64(len(t.stack) - 1)
			}
			t.materializeTop(2)
			t.stack = t.stack[:len(t.stack)-2]
			t.usesRefs = true
			d := t.pushTemp(I32)
			t.emit(opTableGrow, d, 0, tab)
			if is64 {
				t.grow64()
			}
		}
	case 16: // table.size
		tab := t.u32()
		if !t.dead() {
			vt := I32
			if t.tableIs64(tab) {
				vt = I64
			}
			d := t.pushTemp(vt)
			t.emitDest(opTableSize, d, 0, tab)
		}
	case 17: // table.fill
		tab := t.u32()
		if !t.dead() {
			if t.tableIs64(tab) {
				t.sat64Top(3, 5)
			}
			t.usesRefs = true
			t.bulk(3, opTableFill, 0, tab)
		}
	default:
		panic(fmt.Errorf("wasm: unsupported opcode 0xfc %d", sub))
	}
}

// prefixFE translates the atomic instructions (atomics.go executes them:
// through sharedmem on shared memories, as plain accesses that trap when
// misaligned on non-shared ones).
func (t *translator) prefixFE() {
	sub := t.u32()
	if sub == 0x03 { // atomic.fence
		t.byte1()
		return
	}
	mi, off64 := t.memarg()
	if t.dead() {
		return
	}
	n := atomicOperands(sub)
	if n == 0 {
		panic(fmt.Errorf("wasm: unsupported opcode 0xfe %d", sub))
	}
	t.materializeTop(n)
	off := t.memSel(mi, off64)
	switch {
	case sub == 0x00: // memory.atomic.notify: addr, count -> i32
		t.bulkResult(2, opAtomicNotify, 2, off, I32)
	case sub == 0x01: // memory.atomic.wait32: addr, expected i32, timeout i64 -> i32
		t.bulkResult(3, opAtomicWait, 2, off, I32)
	case sub == 0x02: // memory.atomic.wait64
		t.bulkResult(3, opAtomicWait, 3, off, I32)
	case sub >= 0x10 && sub <= 0x16: // loads
		size, vt := atomicShape(sub - 0x10)
		t.bulkResult(1, opAtomicLoad, size, off, vt)
	case sub >= 0x17 && sub <= 0x1d: // stores
		size, _ := atomicShape(sub - 0x17)
		t.bulk(2, opAtomicStore, size, off)
	case sub >= 0x1e && sub <= 0x47: // rmw add/sub/and/or/xor/xchg
		kind := (sub - 0x1e) / 7
		size, vt := atomicShape((sub - 0x1e) % 7)
		t.bulkResult(2, opAtomicRMW, kind<<4|size, off, vt)
	case sub >= 0x48 && sub <= 0x4e: // cmpxchg
		size, vt := atomicShape(sub - 0x48)
		t.bulkResult(3, opAtomicCmpxchg, size, off, vt)
	default:
		panic(fmt.Errorf("wasm: unsupported opcode 0xfe %d", sub))
	}
}

// atomicShape maps the position in a group of atomic opcodes (i32, i64,
// i32 8u, i32 16u, i64 8u, i64 16u, i64 32u) to log2(access size) and the
// value type.
func atomicShape(i uint32) (uint32, ValType) {
	switch i {
	case 0:
		return 2, I32
	case 1:
		return 3, I64
	case 2:
		return 0, I32
	case 3:
		return 1, I32
	case 4:
		return 0, I64
	case 5:
		return 1, I64
	default:
		return 2, I64
	}
}

// bulkResult is bulk for an instruction that leaves one result (of type
// vt) in the first operand's slot.
func (t *translator) bulkResult(n int, op uint16, b, c uint32, vt ValType) {
	t.materializeTop(n)
	t.stack = t.stack[:len(t.stack)-n]
	d := t.pushTemp(vt)
	t.emit(op, d, b, c)
}

// bulk materializes the top n operands, pops them and emits op with a =
// the first operand's slot.
func (t *translator) bulk(n int, op uint16, b, c uint32) {
	t.materializeTop(n)
	a := t.stack[len(t.stack)-n].slot
	t.stack = t.stack[:len(t.stack)-n]
	t.emit(op, a, b, c)
}

func (t *translator) call(ft *FuncType, op uint16, b, c uint32, extra int) {
	np := len(ft.Params)
	t.materializeTop(np + extra)
	argBase := len(t.stack) - np - extra
	for _, p := range ft.Params {
		t.noteType(p)
	}
	a := t.home(argBase)
	t.stack = t.stack[:argBase]
	t.emit(op, a, b, c)
	for _, r := range ft.Results {
		t.pushTemp(r)
	}
	// the callee's frame starts at argBase and may hold max(np, nr) values
	if argBase+np+extra > t.maxHeight {
		t.maxHeight = argBase + np + extra
	}
}

func (t *translator) localSet(x uint32, tee bool) {
	if uint64(x) >= uint64(len(t.localT)) {
		panic(errBadBody)
	}
	v, vi := t.pop()
	if v.kind == kLocal && v.slot == x {
		if tee {
			t.push(v)
		}
		return
	}
	others := false
	for _, o := range t.localRefs() {
		if o.kind == kLocal && o.slot == x {
			others = true
			break
		}
	}
	if !others && v.kind == kTemp && t.fwd >= 0 && t.fwd == len(t.code)-1 && t.code[t.fwd].a == v.slot {
		t.code[t.fwd].a = x
		t.fwd = -1
	} else {
		if others {
			for i, o := range t.localRefs() {
				if o.kind == kLocal && o.slot == x {
					t.materialize(i)
				}
			}
		}
		if v.kind == kConst {
			t.emitMove(x, v)
		} else {
			t.emitMove(x, opnd{kind: kTemp, t: v.t, slot: t.slotOf(v, vi)})
		}
		t.fwd = -1
	}
	if tee {
		t.push(opnd{kind: kLocal, t: t.localT[x], slot: x})
	}
}

func fitsImm(t ValType, k uint64) bool {
	if t == I32 {
		return true
	}
	return int64(k) == int64(int32(int64(k)))
}

func (t *translator) numeric(ni *numInfo) {
	if ni.nin == 1 {
		x, xi := t.pop()
		s := t.slotOf(x, xi)
		d := t.pushTemp(ni.out)
		t.emitDest(ni.op, d, s, 0)
		return
	}
	y, yi := t.pop()
	x, xi := t.pop()
	if t.fuseNumeric(ni, x, xi, y, yi) {
		return
	}
	if y.kind == kConst && ni.immOp != 0 && fitsImm(ni.in, y.k) {
		s := t.slotOf(x, xi)
		d := t.pushTemp(ni.out)
		t.emitDest(ni.immOp, d, s, uint32(y.k))
		return
	}
	if x.kind == kConst && y.kind != kConst && fitsImm(ni.in, x.k) {
		op := uint16(0)
		if ni.comm && ni.immOp != 0 {
			op = ni.immOp
		} else if ni.swapOp != 0 {
			op = immOfIR[ni.swapOp]
		}
		if op != 0 {
			s := t.slotOf(y, yi)
			d := t.pushTemp(ni.out)
			t.emitDest(op, d, s, uint32(x.k))
			return
		}
	}
	sx := t.slotOf(x, xi)
	sy := t.slotOf(y, yi)
	d := t.pushTemp(ni.out)
	t.emitDest(ni.op, d, sx, sy)
}

func loadOp(op byte) (uint16, ValType) {
	switch op {
	case 0x28:
		return opLoad32, I32
	case 0x29:
		return opLoad64, I64
	case 0x2a:
		return opLoad32, F32
	case 0x2b:
		return opLoad64, F64
	case 0x2c:
		return opLoad8S32, I32
	case 0x2d:
		return opLoad8U, I32
	case 0x2e:
		return opLoad16S32, I32
	case 0x2f:
		return opLoad16U, I32
	case 0x30:
		return opLoad8S64, I64
	case 0x31:
		return opLoad8U, I64
	case 0x32:
		return opLoad16S64, I64
	case 0x33:
		return opLoad16U, I64
	case 0x34:
		return opLoad32S64, I64
	default: // 0x35
		return opLoad32, I64
	}
}

func storeOp(op byte) uint16 {
	switch op {
	case 0x36, 0x38:
		return opStore32
	case 0x37, 0x39:
		return opStore64
	case 0x3a, 0x3c:
		return opStore8
	case 0x3b, 0x3d:
		return opStore16
	default: // 0x3e
		return opStore32
	}
}
