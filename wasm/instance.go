package wasm

import (
	"encoding/binary"
	"fmt"

	"browser/wasm/internal/wazero/leb128"
	rawwasm "browser/wasm/internal/wazero/wasm"
)

// HostFunc implements an imported function in Go. args holds one Value
// per parameter; the result must hold one Value per result, with the
// declared types. A returned error propagates unchanged through the
// WebAssembly frames to the outermost Call (the JS bindings return JS
// exceptions this way).
type HostFunc func(args []Value) ([]Value, error)

// Func is a function: defined by an instance, or a host function.
type Func struct {
	store *Store
	typ   *FuncType
	def   *typeDef // canonical type, for call_indirect, call_ref and casts

	inst *Instance // defining instance (nil for host functions)
	idx  uint32    // defined-function index in inst.module
	cf   *compiledFunc

	host HostFunc

	// HostData is free for the embedder (the JS bindings cache the JS
	// function object of an exported function here).
	HostData any
}

// Kind implements Extern.
func (f *Func) Kind() ExternKind { return KindFunc }

// Type returns the function's signature.
func (f *Func) Type() *FuncType { return f.typ }

// Store returns the Store f belongs to.
func (f *Func) Store() *Store { return f.store }

// Index returns the function index of a defined function in its module
// (imported functions first); ok is false for host functions.
func (f *Func) Index() (idx uint32, ok bool) {
	if f.inst == nil {
		return 0, false
	}
	return uint32(f.inst.module.numImportedFuncs) + f.idx, true
}

// IsHost reports whether f is a host function.
func (f *Func) IsHost() bool { return f.host != nil }

// Host returns the Go implementation of a host function (nil otherwise).
func (f *Func) Host() HostFunc { return f.host }

// NewHostFunc creates a host function with the given signature.
func (s *Store) NewHostFunc(t *FuncType, fn HostFunc) *Func {
	return &Func{store: s, typ: t, def: funcDef(t), host: fn}
}

// Export is a named export of an instance.
type Export struct {
	Name   string
	Extern Extern
}

// Instance is an instantiated module.
type Instance struct {
	store   *Store
	module  *Module
	funcs   []*Func
	tables  []*Table
	mem     *Memory   // memory 0 (nil if none)
	mems    []*Memory // all memories (imports first); mems[0] == mem
	globals []*Global
	tags    []*Tag
	data    [][]byte // passive data segments; nil once dropped
	elems   [][]any  // element segments; nil once dropped
	exports []Export

	// elemCharge accounts the element segments' storage against the
	// Store and process budgets (passive segments live until elem.drop).
	elemCharge *chargeBox
	elemBytes  int64

	// interrupted is set when a call running code of this instance was
	// aborted by Config.Poll (see TrapInterrupted).
	interrupted bool
}

// Interrupted reports whether a call into the instance was aborted by
// Config.Poll; calls into its exports then fail with TrapInterrupted.
func (i *Instance) Interrupted() bool { return i.interrupted }

// dropElem implements elem.drop.
func (inst *Instance) dropElem(i uint32) {
	if refs := inst.elems[i]; refs != nil {
		inst.elems[i] = nil
		inst.elemBytes -= int64(len(refs)) * tableEntryBytes
		inst.elemCharge.set(inst.elemBytes)
	}
}

// Module returns the instance's module.
func (i *Instance) Module() *Module { return i.module }

// Exports returns the exports in order. The slice must not be modified.
func (i *Instance) Exports() []Export { return i.exports }

// Export returns the export named name, or nil.
func (i *Instance) Export(name string) Extern {
	for _, e := range i.exports {
		if e.Name == name {
			return e.Extern
		}
	}
	return nil
}

// Memory returns the instance's memory (nil if it has none).
func (i *Instance) Memory() *Memory { return i.mem }

// Instantiate creates an instance of m in s. imports must hold one Extern
// per m.Imports(), in order, of the matching kind and type; mismatches
// return a *LinkError. Traps while initializing tables and memories or in
// the start function return a *Trap (the instance is not returned, but
// writes to imported memories and tables before the trap remain, as the
// specification requires). Errors from host functions called by the start
// function are returned unchanged.
func (s *Store) Instantiate(m *Module, imports []Extern) (inst *Instance, err error) {
	defer func() {
		if r := recover(); r != nil {
			inst, err = nil, &ErrInternal{Panic: r}
			reportBug("instantiate", r)
		}
	}()
	if s.hooks > 0 {
		return nil, errHookReentry
	}
	if m == nil {
		return nil, &LinkError{Msg: "nil module"}
	}
	if len(imports) != len(m.imports) {
		return nil, &LinkError{Msg: fmt.Sprintf("expected %d imports, got %d", len(m.imports), len(imports))}
	}
	raw := m.raw
	inst = &Instance{store: s, module: m}
	for i, d := range m.imports {
		ext := imports[i]
		if ext == nil || ext.Kind() != d.Kind {
			return nil, &LinkError{Msg: fmt.Sprintf("import %d %q.%q: expected %s", i, d.Module, d.Name, d.Kind)}
		}
		switch d.Kind {
		case KindFunc:
			f, _ := ext.(*Func)
			if f == nil {
				return nil, &LinkError{Msg: fmt.Sprintf("import %d %q.%q: nil function", i, d.Module, d.Name)}
			}
			if f.store != s {
				return nil, &LinkError{Msg: fmt.Sprintf("import %q.%q: function from another agent", d.Module, d.Name)}
			}
			if !f.def.subOf(m.defs[m.funcTypes[len(inst.funcs)]]) {
				return nil, &LinkError{Msg: fmt.Sprintf("import %q.%q: function signature mismatch: expected %v, got %v", d.Module, d.Name, d.Func, f.typ)}
			}
			inst.funcs = append(inst.funcs, f)
		case KindTable:
			t, _ := ext.(*Table)
			if t == nil {
				return nil, &LinkError{Msg: fmt.Sprintf("import %d %q.%q: nil table", i, d.Module, d.Name)}
			}
			if t.store != s {
				return nil, &LinkError{Msg: fmt.Sprintf("import %q.%q: table from another agent", d.Module, d.Name)}
			}
			if !valEq(t.typ.Elem, t.typ.def, d.Table.Elem, d.Table.def) || t.typ.Is64 != d.Table.Is64 || !limitsMatch(t.Size(), t.typ.Limits, d.Table.Limits) {
				return nil, &LinkError{Msg: fmt.Sprintf("import %q.%q: incompatible table", d.Module, d.Name)}
			}
			inst.tables = append(inst.tables, t)
		case KindMemory:
			mm, _ := ext.(*Memory)
			if mm == nil {
				return nil, &LinkError{Msg: fmt.Sprintf("import %d %q.%q: nil memory", i, d.Module, d.Name)}
			}
			if mm.store != s {
				return nil, &LinkError{Msg: fmt.Sprintf("import %q.%q: memory from another agent", d.Module, d.Name)}
			}
			if mm.typ.Shared != d.Memory.Shared || mm.typ.Is64 != d.Memory.Is64 || !limitsMatch(mm.Pages(), mm.typ.Limits, d.Memory.Limits) {
				return nil, &LinkError{Msg: fmt.Sprintf("import %q.%q: incompatible memory", d.Module, d.Name)}
			}
			inst.addMem(mm)
		case KindGlobal:
			g, _ := ext.(*Global)
			if g == nil {
				return nil, &LinkError{Msg: fmt.Sprintf("import %d %q.%q: nil global", i, d.Module, d.Name)}
			}
			if g.store != s {
				return nil, &LinkError{Msg: fmt.Sprintf("import %q.%q: global from another agent", d.Module, d.Name)}
			}
			if g.typ.Mutable != d.Global.Mutable ||
				(g.typ.Mutable && !valEq(g.typ.Type, g.typ.def, d.Global.Type, d.Global.def)) ||
				!valSub(g.typ.Type, g.typ.def, d.Global.Type, d.Global.def) {
				return nil, &LinkError{Msg: fmt.Sprintf("import %q.%q: incompatible global", d.Module, d.Name)}
			}
			inst.globals = append(inst.globals, g)
		case KindTag:
			t, _ := ext.(*Tag)
			if t == nil || d.Tag == nil || d.Tag.Type == nil || t.def != funcDef(d.Tag.Type) {
				return nil, &LinkError{Msg: fmt.Sprintf("import %q.%q: incompatible tag", d.Module, d.Name)}
			}
			inst.tags = append(inst.tags, t)
		}
	}

	// Defined functions.
	for i := range raw.FunctionSection {
		ti := raw.FunctionSection[i]
		inst.funcs = append(inst.funcs, &Func{store: s, typ: m.types[ti], def: m.defs[ti], inst: inst, idx: uint32(i)})
	}
	// Memories.
	for _, rm := range definedMemories(raw) {
		mm, err := s.NewMemory(*convMemory(rm))
		if err != nil {
			return nil, err
		}
		inst.addMem(mm)
	}
	// Globals (initializers see imported and earlier globals).
	for i := range raw.GlobalSection {
		g := &raw.GlobalSection[i]
		gt := m.globalTypeOf(ValType(g.Type.ValType), g.Type.Mutable)
		v, err := inst.evalConst(&g.Init, gt.Type)
		if err != nil {
			return nil, err
		}
		inst.globals = append(inst.globals, &Global{store: s, typ: gt, bits: v.Bits, hi: v.Hi, ref: v.Ref})
	}
	// Tables (initializer expressions may read the globals).
	for i := range raw.TableSection {
		rt := &raw.TableSection[i]
		tt := m.convTable(rt)
		var init any
		if rt.InitExpr != nil {
			v, err := inst.evalConst(rt.InitExpr, tt.Elem)
			if err != nil {
				return nil, err
			}
			init = v.Ref
		}
		t, err := s.newTable(*tt, init)
		if err != nil {
			return nil, err
		}
		inst.tables = append(inst.tables, t)
	}
	// Tags.
	for i := range raw.TagSection {
		ti := raw.TagSection[i].Type
		if uint64(ti) < uint64(len(m.types)) {
			inst.tags = append(inst.tags, NewTag(m.types[ti]))
		}
	}
	// Exports.
	inst.exports = make([]Export, len(raw.ExportSection))
	for i := range raw.ExportSection {
		e := &raw.ExportSection[i]
		var ext Extern
		switch ExternKind(e.Type) {
		case KindFunc:
			ext = inst.funcs[e.Index]
		case KindTable:
			ext = inst.tables[e.Index]
		case KindMemory:
			if uint64(e.Index) < uint64(len(inst.mems)) {
				ext = inst.mems[e.Index]
			}
		case KindGlobal:
			ext = inst.globals[e.Index]
		case KindTag:
			if uint64(e.Index) < uint64(len(inst.tags)) {
				ext = inst.tags[e.Index]
			}
		}
		inst.exports[i] = Export{Name: e.Name, Extern: ext}
	}
	// Element segments: evaluate all, then apply active ones in order.
	// Their storage is charged like table entries.
	inst.elemCharge = newChargeBox(s, inst)
	for i := range raw.ElementSection {
		inst.elemBytes += int64(len(raw.ElementSection[i].Init)) * tableEntryBytes
	}
	if err := inst.elemCharge.set(inst.elemBytes); err != nil {
		return nil, err
	}
	inst.elems = make([][]any, len(raw.ElementSection))
	var elemWork int
	for i := range raw.ElementSection {
		seg := &raw.ElementSection[i]
		refs := make([]any, len(seg.Init))
		for j := range seg.Init {
			if elemWork++; elemWork&4095 == 0 {
				if err := s.poll(); err != nil {
					return nil, err
				}
			}
			v, err := inst.evalConst(&seg.Init[j], ValType(seg.Type))
			if err != nil {
				return nil, err
			}
			refs[j] = v.Ref
		}
		inst.elems[i] = refs
	}
	inst.data = make([][]byte, len(raw.DataSection))
	for i := range raw.DataSection {
		inst.data[i] = raw.DataSection[i].Init
	}
	for i := range raw.ElementSection {
		seg := &raw.ElementSection[i]
		switch seg.Mode {
		case rawwasm.ElementModeActive:
			ot := I32
			if uint64(seg.TableIndex) < uint64(len(m.tableTypes)) && m.tableTypes[seg.TableIndex].Is64 {
				ot = I64
			}
			off, err := inst.evalConst(&seg.OffsetExpr, ot)
			if err != nil {
				return nil, err
			}
			if err := inst.tableInit(seg.TableIndex, uint32(i), uint32(sat32(off.Bits)), 0, uint32(len(inst.elems[i]))); err != nil {
				return nil, err
			}
			inst.dropElem(uint32(i))
		case rawwasm.ElementModeDeclarative:
			inst.dropElem(uint32(i))
		}
	}
	for i := range raw.DataSection {
		seg := &raw.DataSection[i]
		if seg.Passive {
			continue
		}
		if uint64(seg.MemoryIndex) >= uint64(len(inst.mems)) {
			return nil, &LinkError{Msg: "data segment: unknown memory"}
		}
		ot := I32
		if inst.mems[seg.MemoryIndex].typ.Is64 {
			ot = I64
		}
		off, err := inst.evalConst(&seg.OffsetExpression, ot)
		if err != nil {
			return nil, err
		}
		dst := off.Bits
		if !inst.mems[seg.MemoryIndex].typ.Is64 {
			dst = uint64(uint32(dst))
		}
		if err := inst.memoryInitAt(seg.MemoryIndex, uint32(i), dst, 0, uint32(len(inst.data[i]))); err != nil {
			return nil, err
		}
		inst.data[i] = nil
	}
	if raw.StartSection != nil {
		if _, err := inst.funcs[*raw.StartSection].Call(); err != nil {
			return nil, err
		}
	}
	return inst, nil
}

func limitsMatch(curMin uint32, have, want Limits) bool {
	if uint64(curMin) < want.effectiveMin() {
		return false
	}
	if want.HasMax {
		if !have.HasMax || have.effectiveMax() > want.effectiveMax() {
			return false
		}
	}
	return true
}

// evalConst evaluates a validated constant expression.
func (inst *Instance) evalConst(e *rawwasm.ConstantExpression, t ValType) (Value, error) {
	d := e.Data
	var st []Value
	for pc := 0; pc < len(d); {
		op := d[pc]
		pc++
		switch op {
		case rawwasm.OpcodeI32Const:
			v, n, err := leb128.LoadInt32(d[pc:])
			if err != nil {
				return Value{}, &LinkError{Msg: "bad constant"}
			}
			pc += int(n)
			st = append(st, ValueI32(v))
		case rawwasm.OpcodeI64Const:
			v, n, err := leb128.LoadInt64(d[pc:])
			if err != nil {
				return Value{}, &LinkError{Msg: "bad constant"}
			}
			pc += int(n)
			st = append(st, ValueI64(v))
		case rawwasm.OpcodeF32Const:
			if pc+4 > len(d) {
				return Value{}, &LinkError{Msg: "bad constant"}
			}
			st = append(st, Value{Type: F32, Bits: uint64(binary.LittleEndian.Uint32(d[pc:]))})
			pc += 4
		case rawwasm.OpcodeF64Const:
			if pc+8 > len(d) {
				return Value{}, &LinkError{Msg: "bad constant"}
			}
			st = append(st, Value{Type: F64, Bits: binary.LittleEndian.Uint64(d[pc:])})
			pc += 8
		case rawwasm.OpcodeGlobalGet:
			v, n, err := leb128.LoadUint32(d[pc:])
			if err != nil || uint64(v) >= uint64(len(inst.globals)) {
				return Value{}, &LinkError{Msg: "bad constant"}
			}
			pc += int(n)
			g := inst.globals[v]
			st = append(st, Value{Type: g.typ.Type, Bits: g.bits, Hi: g.hi, Ref: g.ref})
		case rawwasm.OpcodeRefNull:
			// Heap type is an s33 LEB128 (1..5 bytes); advance by the full encoding length.
			_, n, err := leb128.LoadInt33AsInt64(d[pc:])
			if err != nil {
				return Value{}, &LinkError{Msg: "bad constant"}
			}
			pc += int(n)
			st = append(st, Value{Type: t})
		case rawwasm.OpcodeRefFunc:
			v, n, err := leb128.LoadUint32(d[pc:])
			if err != nil || uint64(v) >= uint64(len(inst.funcs)) {
				return Value{}, &LinkError{Msg: "bad constant"}
			}
			pc += int(n)
			st = append(st, ValueFuncRef(inst.funcs[v]))
		case rawwasm.OpcodeI32Add, rawwasm.OpcodeI32Sub, rawwasm.OpcodeI32Mul,
			rawwasm.OpcodeI64Add, rawwasm.OpcodeI64Sub, rawwasm.OpcodeI64Mul:
			// extended-const (only reachable when that feature is enabled)
			if len(st) < 2 {
				return Value{}, &LinkError{Msg: "bad constant"}
			}
			x, y := st[len(st)-2], st[len(st)-1]
			st = st[:len(st)-2]
			var r uint64
			switch op {
			case rawwasm.OpcodeI32Add, rawwasm.OpcodeI64Add:
				r = x.Bits + y.Bits
			case rawwasm.OpcodeI32Sub, rawwasm.OpcodeI64Sub:
				r = x.Bits - y.Bits
			default:
				r = x.Bits * y.Bits
			}
			st = append(st, Value{Type: x.Type, Bits: normBits(x.Type, r)})
		case 0xfd: // v128.const
			sub, n, err := leb128.LoadUint32(d[pc:])
			if err != nil || sub != 12 || pc+int(n)+16 > len(d) {
				return Value{}, &LinkError{Msg: "bad constant"}
			}
			pc += int(n)
			st = append(st, ValueV128(binary.LittleEndian.Uint64(d[pc:]), binary.LittleEndian.Uint64(d[pc+8:])))
			pc += 16
		case 0xfb: // GC constant instructions
			sub, n, err := leb128.LoadUint32(d[pc:])
			if err != nil {
				return Value{}, &LinkError{Msg: "bad constant"}
			}
			pc += int(n)
			var e error
			if st, pc, e = inst.evalConstGC(sub, d, pc, st); e != nil {
				return Value{}, e
			}
		case rawwasm.OpcodeEnd:
			if len(st) != 1 {
				return Value{}, &LinkError{Msg: "bad constant"}
			}
			v := st[0]
			v.Type = t
			return v, nil
		default:
			return Value{}, &LinkError{Msg: fmt.Sprintf("unsupported constant opcode 0x%x", op)}
		}
	}
	return Value{}, &LinkError{Msg: "bad constant"}
}

// tableInit implements table.init (also used for active segments).
func (inst *Instance) tableInit(table, seg, dst, src, n uint32) error {
	t := inst.tables[table]
	refs := inst.elems[seg]
	if uint64(dst)+uint64(n) > uint64(len(t.elems)) {
		return trap(TrapTableOutOfBounds)
	}
	if uint64(src)+uint64(n) > uint64(len(refs)) {
		return trap(TrapElemSegmentOutOfBounds)
	}
	d64, s64, n64 := uint64(dst), uint64(src), uint64(n)
	copy(t.elems[d64:d64+n64], refs[s64:s64+n64])
	return nil
}

// memoryInit implements memory.init (also used for active segments).
func (inst *Instance) memoryInit(seg, dst, src, n uint32) error {
	return inst.memoryInitAt(0, seg, uint64(dst), src, n)
}

// memoryInitAt is memory.init on memory mi.
func (inst *Instance) memoryInitAt(mi, seg uint32, dst uint64, src, n uint32) error {
	d := inst.data[seg]
	var mem []byte
	if uint64(mi) < uint64(len(inst.mems)) {
		m := inst.mems[mi]
		m.refresh() // shared: growth by another agent
		mem = m.data
	}
	n64 := uint64(n)
	if dst > uint64(len(mem)) || n64 > uint64(len(mem))-dst {
		return trap(TrapMemoryOutOfBounds)
	}
	if uint64(src)+n64 > uint64(len(d)) {
		return trap(TrapDataSegmentOutOfBounds)
	}
	s64 := uint64(src)
	copy(mem[dst:dst+n64], d[s64:s64+n64])
	return nil
}

// addMem appends memory mm to the instance's memory index space.
func (inst *Instance) addMem(mm *Memory) {
	if inst.mem == nil {
		inst.mem = mm
	}
	inst.mems = append(inst.mems, mm)
}

// definedMemories returns the memories a module defines, in order.
func definedMemories(raw *rawwasm.Module) []*rawwasm.Memory {
	if len(raw.MemoryList) > 0 {
		return raw.MemoryList
	}
	if raw.MemorySection != nil {
		return []*rawwasm.Memory{raw.MemorySection}
	}
	return nil
}
