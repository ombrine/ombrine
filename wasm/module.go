package wasm

import (
	"fmt"
	"sync"

	"browser/wasm/internal/wazero/api"
	"browser/wasm/internal/wazero/wasm"
	"browser/wasm/internal/wazero/wasm/binary"
)

// Features selects the proposals a module may use.
type Features uint64

// Feature flags (beyond the WebAssembly 1.0 MVP).
const (
	FeatureMutableGlobal Features = 1 << iota
	FeatureSignExt
	FeatureMultiValue
	FeatureBulkMemory
	FeatureReferenceTypes
	FeatureNonTrappingFloatToInt
	FeatureSIMD
	// FeatureAtomics allows the atomic instructions of the threads proposal.
	// On non-shared memories (an agent's own memory) they are ordinary
	// accesses with alignment checks; toolchains emit them (Discord's DAVE
	// module does). Shared memories need FeatureThreads too.
	FeatureAtomics
	// FeatureRelaxedSIMD adds the relaxed SIMD instructions (needs SIMD).
	FeatureRelaxedSIMD
	// FeatureExceptions is exception handling: tags, throw, throw_ref,
	// try_table and exnref, plus the legacy try/catch/catch_all/rethrow/
	// delegate instructions that Chromium still accepts.
	FeatureExceptions
	// FeatureTailCall adds return_call, return_call_indirect (and
	// return_call_ref with typed function references).
	FeatureTailCall
	// FeatureTypedFuncRefs is typed function references: (ref $t),
	// non-nullable references, call_ref, br_on_null...
	FeatureTypedFuncRefs
	// FeatureGC is garbage-collected structs and arrays, i31, the any/eq
	// hierarchy and casts (needs FeatureTypedFuncRefs).
	FeatureGC
	// FeatureExtendedConst allows i32/i64 add, sub and mul in constant
	// expressions.
	FeatureExtendedConst
	// FeatureMultiMemory allows several memories per module.
	FeatureMultiMemory
	// FeatureMemory64 allows memories indexed by i64.
	FeatureMemory64
)

// FeaturesChromium156 is the set of proposals Chromium 156 enables by
// default (beyond WebAssembly 2.0), within this engine's limits.
const FeaturesChromium156 = FeaturesM1 | FeatureSIMD | FeatureRelaxedSIMD |
	FeatureExceptions | FeatureTailCall | FeatureTypedFuncRefs | FeatureGC |
	FeatureExtendedConst | FeatureMultiMemory | FeatureMemory64

// FeaturesDefault is the feature set of Compile and Validate (what
// WebAssembly.compile accepts).
var FeaturesDefault = FeaturesChromium156

// FeaturesM1 is WebAssembly 2.0 without SIMD, plus threads (shared
// memories and atomic instructions; Chromium accepts shared memories
// without cross-origin isolation, only their postMessage is gated).
const FeaturesM1 = FeatureMutableGlobal | FeatureSignExt | FeatureMultiValue |
	FeatureBulkMemory | FeatureReferenceTypes | FeatureNonTrappingFloatToInt | FeatureAtomics |
	FeatureThreads

func (f Features) core() api.CoreFeatures {
	var c api.CoreFeatures
	if f&FeatureMutableGlobal != 0 {
		c |= api.CoreFeatureMutableGlobal
	}
	if f&FeatureSignExt != 0 {
		c |= api.CoreFeatureSignExtensionOps
	}
	if f&FeatureMultiValue != 0 {
		c |= api.CoreFeatureMultiValue
	}
	if f&FeatureBulkMemory != 0 {
		c |= api.CoreFeatureBulkMemoryOperations
	}
	if f&FeatureReferenceTypes != 0 {
		c |= api.CoreFeatureReferenceTypes
	}
	if f&FeatureNonTrappingFloatToInt != 0 {
		c |= api.CoreFeatureNonTrappingFloatToIntConversion
	}
	if f&FeatureSIMD != 0 {
		c |= api.CoreFeatureSIMD
	}
	if f&FeatureAtomics != 0 {
		c |= api.CoreFeaturesThreads
	}
	if f&FeatureExceptions != 0 {
		c |= api.CoreFeaturesExceptionHandling
	}
	if f&FeatureTailCall != 0 {
		c |= api.CoreFeaturesTailCall
	}
	if f&FeatureTypedFuncRefs != 0 {
		c |= api.CoreFeaturesTypedFunctionReferences
	}
	if f&FeatureExtendedConst != 0 {
		c |= api.CoreFeaturesExtendedConst
	}
	return c | f.coreExtra()
}

// MaxModuleSize is the largest module binary accepted (JS API limit).
const MaxModuleSize = binary.MaxModuleSize

// CustomSection is a named custom section of a module.
type CustomSection struct {
	Name string
	Data []byte
}

// Module is a decoded and validated WebAssembly module. It is immutable and
// safe for concurrent use; function bodies are translated to the
// interpreter's IR lazily, on first call, once per Module.
type Module struct {
	raw      *wasm.Module
	features Features
	types    []*FuncType // type section, converted (an empty signature for struct and array types)
	defs     []*typeDef  // canonical types, parallel to types
	rtypes   []rawType   // composite types (fields, elements), parallel to types
	imports  []ImportDesc
	exports  []ExportDesc
	customs  []CustomSection
	size     int // binary size, for accounting

	numImportedFuncs   int
	numImportedGlobals int
	numImportedTables  int
	numImportedMems    int

	memShared bool          // memory 0 is shared (memory.size reads the shared buffer)
	mems      []*MemoryType // by memory index (imports first)

	// funcTypes[i] is the type index of function i (imports first).
	funcTypes   []uint32
	tagTypes    []uint32     // type index of tag i (imports first)
	globalTypes []GlobalType // by global index (imports first)
	tableTypes  []TableType  // by table index (imports first)

	mu       sync.Mutex
	compiled []*compiledFunc // per defined function; guarded by mu, entries immutable once set
	irTotal  int             // IR instructions of all translated functions; guarded by mu

	// charge accounts the module's retained memory (decoded sections and
	// IR) against the process budget until the Module is collected.
	charge    *chargeBox
	chargeLen int64 // guarded by mu after newModule

	// plainIR makes the translator emit no superinstructions or
	// specialised forms (fused address arithmetic, classified shuffles):
	// the reference path of the differential tests. Set before any
	// function is translated.
	plainIR bool
}

// moduleBaseCost estimates the memory a decoded module retains besides its
// IR: the code bodies and segments it keeps plus the decoded structures.
func moduleBaseCost(size int) int64 { return 2*int64(size) + 4096 }

// irCost is the memory of one translated function (instr is 16 bytes).
func irCost(cf *compiledFunc) int64 {
	n := int64(len(cf.code))*16 + int64(len(cf.brTable))*4 + int64(len(cf.handlers))*40 + 64
	for i := range cf.handlers {
		n += int64(len(cf.handlers[i].catches)) * 24
	}
	return n
}

// Compile decodes and validates a module binary using FeaturesDefault.
func Compile(bin []byte) (*Module, error) { return CompileFeatures(bin, FeaturesDefault) }

// Validate reports whether bin is a valid module under FeaturesDefault
// (WebAssembly.validate).
func Validate(bin []byte) error {
	_, err := Compile(bin)
	return err
}

// CompileFeatures decodes and validates a module binary with the given
// feature set. The binary is not retained (custom sections are copied).
func CompileFeatures(bin []byte, f Features) (m *Module, err error) {
	defer func() {
		if r := recover(); r != nil {
			m, err = nil, &CompileError{Msg: "internal decoder error"}
			reportBug("compile", r)
		}
	}()
	if len(bin) > MaxModuleSize {
		return nil, &CompileError{Msg: "module too large"}
	}
	cf := f.core()
	raw, err := binary.DecodeModule(bin, cf, MaxPages, false, true)
	if err != nil {
		return nil, &CompileError{Msg: err.Error()}
	}
	if err := raw.Validate(cf); err != nil {
		return nil, &CompileError{Msg: err.Error()}
	}
	shared, err := checkShared(raw, f)
	if err != nil {
		return nil, err
	}
	m, err = newModule(raw, f, len(bin))
	if m != nil {
		m.memShared = shared && len(m.mems) > 0 && m.mems[0].Shared
	}
	return m, err
}

func newModule(raw *wasm.Module, f Features, size int) (*Module, error) {
	m := &Module{raw: raw, features: f, size: size}
	m.types = make([]*FuncType, len(raw.TypeSection))
	m.rtypes = rawTypes(raw)
	m.mems = memTypes(raw)
	m.defs = canonicalize(m.rtypes, rawGroupOf(raw))
	for i := range raw.TypeSection {
		t := &raw.TypeSection[i]
		m.types[i] = &FuncType{Params: convTypes(t.Params), Results: convTypes(t.Results), def: m.defs[i]}
	}
	for i := range raw.ImportSection {
		imp := &raw.ImportSection[i]
		d := ImportDesc{Module: imp.Module, Name: imp.Name, Kind: ExternKind(imp.Type)}
		switch imp.Type {
		case wasm.ExternTypeFunc:
			d.Func = m.types[imp.DescFunc]
			m.funcTypes = append(m.funcTypes, imp.DescFunc)
			m.numImportedFuncs++
		case wasm.ExternTypeTable:
			d.Table = m.convTable(&imp.DescTable)
			m.numImportedTables++
		case wasm.ExternTypeMemory:
			d.Memory = convMemory(imp.DescMem)
			m.numImportedMems++
		case wasm.ExternTypeGlobal:
			d.Global = m.globalTypePtr(ValType(imp.DescGlobal.ValType), imp.DescGlobal.Mutable)
			m.numImportedGlobals++
		case wasm.ExternTypeTag:
			if uint64(imp.DescTag) < uint64(len(m.types)) {
				d.Tag = &TagType{Type: m.types[imp.DescTag]}
				m.tagTypes = append(m.tagTypes, imp.DescTag)
			}
		}
		m.imports = append(m.imports, d)
	}
	m.funcTypes = append(m.funcTypes, raw.FunctionSection...)
	for i := range raw.TagSection {
		m.tagTypes = append(m.tagTypes, raw.TagSection[i].Type)
	}
	for i := range raw.ExportSection {
		e := &raw.ExportSection[i]
		d := ExportDesc{Name: e.Name, Kind: ExternKind(e.Type), Index: e.Index}
		switch e.Type {
		case wasm.ExternTypeFunc:
			d.Func = m.types[m.funcTypes[e.Index]]
		case wasm.ExternTypeTable:
			d.Table = m.tableType(e.Index)
		case wasm.ExternTypeMemory:
			d.Memory = m.memoryType(e.Index)
		case wasm.ExternTypeGlobal:
			d.Global = m.globalType(e.Index)
		case wasm.ExternTypeTag:
			d.Tag = &TagType{}
			if uint64(e.Index) < uint64(len(m.tagTypes)) {
				d.Tag.Type = m.types[m.tagTypes[e.Index]]
			}
		}
		m.exports = append(m.exports, d)
	}
	for i := range raw.ImportSection {
		imp := &raw.ImportSection[i]
		switch imp.Type {
		case wasm.ExternTypeGlobal:
			m.globalTypes = append(m.globalTypes, m.globalTypeOf(ValType(imp.DescGlobal.ValType), imp.DescGlobal.Mutable))
		case wasm.ExternTypeTable:
			m.tableTypes = append(m.tableTypes, *m.convTable(&imp.DescTable))
		}
	}
	for i := range raw.GlobalSection {
		g := &raw.GlobalSection[i].Type
		m.globalTypes = append(m.globalTypes, m.globalTypeOf(ValType(g.ValType), g.Mutable))
	}
	for i := range raw.TableSection {
		if raw.TableSection[i].Min > MaxTableSize { // JS API implementation limit
			return nil, &CompileError{Msg: fmt.Sprintf("table[%d] initial size %d exceeds the implementation limit %d", i, raw.TableSection[i].Min, MaxTableSize)}
		}
		m.tableTypes = append(m.tableTypes, *m.convTable(&raw.TableSection[i]))
	}
	for _, c := range raw.CustomSections {
		m.customs = append(m.customs, CustomSection{Name: c.Name, Data: c.Data})
	}
	raw.CustomSections = nil
	m.compiled = make([]*compiledFunc, len(raw.CodeSection))
	m.chargeLen = moduleBaseCost(size) + int64(len(m.compiled))*8 +
		int64(len(raw.TypeSection))*192 + int64(len(raw.ElementSection))*72 +
		int64(len(m.customs))*48
	m.charge = newAcctBox(processAcct, m)
	if err := m.charge.set(m.chargeLen); err != nil {
		return nil, err
	}
	return m, nil
}

func convTypes(ts []wasm.ValueType) []ValType {
	if len(ts) == 0 {
		return nil
	}
	out := make([]ValType, len(ts))
	for i, t := range ts {
		out[i] = ValType(t)
	}
	return out
}

func (m *Module) convTable(t *wasm.Table) *TableType {
	tt := &TableType{Elem: ValType(t.Type), Limits: Limits{Min: t.Min, min64: t.Min64}, Is64: t.Is64, def: m.heapDef(ValType(t.Type))}
	if t.Max != nil {
		tt.Max, tt.HasMax, tt.max64 = *t.Max, true, t.Max64
	}
	return tt
}

// heapDef returns the canonical heap type of a concrete reference type of
// m (nil for other types).
func (m *Module) heapDef(t ValType) *typeDef {
	if t.IsConcrete() && uint64(t.TypeIndex()) < uint64(len(m.defs)) {
		return m.defs[t.TypeIndex()]
	}
	return nil
}

func (m *Module) globalTypeOf(t ValType, mut bool) GlobalType {
	return GlobalType{Type: t, Mutable: mut, def: m.heapDef(t)}
}

func (m *Module) globalTypePtr(t ValType, mut bool) *GlobalType {
	g := m.globalTypeOf(t, mut)
	return &g
}

func convMemory(mm *wasm.Memory) *MemoryType {
	if mm == nil {
		return &MemoryType{}
	}
	return &MemoryType{
		Limits: Limits{Min: mm.Min, Max: mm.Max, HasMax: mm.IsMaxEncoded, min64: mm.Min64, max64: mm.Max64},
		Shared: mm.IsShared,
		Is64:   mm.Is64,
	}
}

// tableType returns the type of table index idx (imports first).
func (m *Module) tableType(idx uint32) *TableType {
	n := uint32(0)
	for i := range m.raw.ImportSection {
		imp := &m.raw.ImportSection[i]
		if imp.Type == wasm.ExternTypeTable {
			if n == idx {
				return m.convTable(&imp.DescTable)
			}
			n++
		}
	}
	if j := idx - n; uint64(j) < uint64(len(m.raw.TableSection)) {
		return m.convTable(&m.raw.TableSection[j])
	}
	return &TableType{Elem: FuncRef}
}

func (m *Module) memoryType(idx uint32) *MemoryType {
	if uint64(idx) < uint64(len(m.mems)) {
		mt := *m.mems[idx]
		return &mt
	}
	return &MemoryType{}
}

// memTypes lists the types of all memories of raw (imports first).
func memTypes(raw *wasm.Module) []*MemoryType {
	var ms []*MemoryType
	for i := range raw.ImportSection {
		if imp := &raw.ImportSection[i]; imp.Type == wasm.ExternTypeMemory {
			ms = append(ms, convMemory(imp.DescMem))
		}
	}
	for _, rm := range definedMemories(raw) {
		ms = append(ms, convMemory(rm))
	}
	return ms
}

func (m *Module) globalType(idx uint32) *GlobalType {
	n := uint32(0)
	for i := range m.raw.ImportSection {
		imp := &m.raw.ImportSection[i]
		if imp.Type == wasm.ExternTypeGlobal {
			if n == idx {
				return m.globalTypePtr(ValType(imp.DescGlobal.ValType), imp.DescGlobal.Mutable)
			}
			n++
		}
	}
	if j := idx - n; uint64(j) < uint64(len(m.raw.GlobalSection)) {
		g := &m.raw.GlobalSection[j].Type
		return m.globalTypePtr(ValType(g.ValType), g.Mutable)
	}
	return &GlobalType{Type: I32}
}

// Imports returns the module's imports in order (WebAssembly.Module.imports).
// The slice must not be modified.
func (m *Module) Imports() []ImportDesc { return m.imports }

// Exports returns the module's exports in order (WebAssembly.Module.exports).
// The slice must not be modified.
func (m *Module) Exports() []ExportDesc { return m.exports }

// CustomSections returns the contents of the custom sections named name, in
// order (WebAssembly.Module.customSections). The byte slices must not be
// modified.
func (m *Module) CustomSections(name string) [][]byte {
	var out [][]byte
	for _, c := range m.customs {
		if c.Name == name {
			out = append(out, c.Data)
		}
	}
	return out
}

// Size returns the size of the module binary in bytes.
func (m *Module) Size() int { return m.size }

// Features returns the feature set the module was compiled with.
func (m *Module) Features() Features { return m.features }
