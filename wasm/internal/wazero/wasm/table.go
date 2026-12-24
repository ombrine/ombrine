// Modified by the Ombrine project: see wasm/internal/wazero/README.md.

package wasm

import (
	"fmt"

	"browser/wasm/internal/wazero/api"
	"browser/wasm/internal/wazero/leb128"
)

// Table describes the limits of elements and its type in a table.
type Table struct {
	Min      uint32
	Max      *uint32
	Type     RefType
	InitExpr *ConstantExpression
	// Is64 is true for a table64 table (i64 indices). Min64 and Max64
	// are its declared limits (Max64 is meaningful only when Max is not
	// nil). Min equals Min64 (the decoder rejects larger minimums); Max
	// is clamped to 2^32-1.
	Is64         bool
	Min64, Max64 uint64
}

// RefType is a reference type used for table elements.
type RefType = ValueType

const (
	// RefTypeFuncref represents a reference to a function.
	RefTypeFuncref = ValueTypeFuncref
	// RefTypeExternref represents a reference to a host object, which is not currently supported in wazero.
	RefTypeExternref = ValueTypeExternref
)

func RefTypeName(t RefType) (ret string) {
	return ValueTypeName(t)
}

// ElementMode represents a mode of element segment which is either active, passive or declarative.
//
// https://www.w3.org/TR/2022/WD-wasm-core-2-20220419/syntax/modules.html#element-segments
type ElementMode = byte

const (
	// ElementModeActive is the mode which requires the runtime to initialize table with the contents in .Init field combined with OffsetExpr.
	ElementModeActive ElementMode = iota
	// ElementModePassive is the mode which doesn't require the runtime to initialize table, and only used with OpcodeTableInitName.
	ElementModePassive
	// ElementModeDeclarative is introduced in reference-types proposal which can be used to declare function indexes used by OpcodeRefFunc.
	ElementModeDeclarative
)

// ElementSegment are initialization instructions for a TableInstance
//
// See https://www.w3.org/TR/2019/REC-wasm-core-1-20191205/#syntax-elem
type ElementSegment struct {
	// OffsetExpr returns the table element offset to apply to Init indices.
	// Note: This can be validated prior to instantiation unless it includes OpcodeGlobalGet (an imported global).
	OffsetExpr ConstantExpression

	// TableIndex is the table's index to which this element segment is applied.
	// Note: This is used if and only if the Mode is active.
	TableIndex Index

	// Followings are set/used regardless of the Mode.

	// Init expressions are table elements where each expression evaluates to the function index by which the module initialize the table.
	Init []ConstantExpression

	// Type holds the type of this element segment, which is the RefType in WebAssembly 2.0.
	Type RefType

	// Mode is the mode of this element segment.
	Mode ElementMode
}

// IsActive returns true if the element segment is "active" mode which requires the runtime to initialize table
// with the contents in .Init field.
func (e *ElementSegment) IsActive() bool {
	return e.Mode == ElementModeActive
}

// Reference is the runtime representation of RefType which is either RefTypeFuncref or RefTypeExternref.
type Reference = uintptr

// validateTable ensures any ElementSegment is valid.
// Note: limitsType are validated by decoders, so not re-validated here.
func (m *Module) validateTable(enabledFeatures api.CoreFeatures, tables []Table, globals []GlobalType, maximumTableIndex uint32, refs map[Index]struct{}) error {
	if len(tables) > int(maximumTableIndex) {
		return fmt.Errorf("too many tables in a module: %d given with limit %d", len(tables), maximumTableIndex)
	}

	importedTableCount := m.ImportTableCount
	funcCount := m.ImportFunctionCount + m.SectionElementCount(SectionIDFunction)
	cg := m.constGlobals(enabledFeatures, globals)

	for i := range m.ElementSection {
		elem := &m.ElementSection[i]
		idx := Index(i)
		initCount := uint32(len(elem.Init))

		for ei := range elem.Init {
			if err := m.validateConstExpression(enabledFeatures, cg, funcCount, &elem.Init[ei], elem.Type, refs); err != nil {
				return fmt.Errorf("%s[%d].init[%d]: %w", SectionIDName(SectionIDElement), idx, ei, err)
			}
		}

		if elem.IsActive() {
			if len(tables) <= int(elem.TableIndex) {
				return fmt.Errorf("unknown table %d as active element target", elem.TableIndex)
			}

			t := tables[elem.TableIndex]
			if !m.IsSubtype(elem.Type, t.Type) {
				return fmt.Errorf("type mismatch: element type %s does not match table type %s",
					ValueTypeName(elem.Type), ValueTypeName(t.Type))
			}

			if err := m.validateConstExpression(enabledFeatures, cg, funcCount, &elem.OffsetExpr, tableAt(&t), refs); err != nil {
				return fmt.Errorf("%s[%d] offset: %w", SectionIDName(SectionIDElement), idx, err)
			}

			// WebAssembly 1.0 checked the bounds of active segments of
			// defined tables at validation when the offset is a constant.
			if !enabledFeatures.IsEnabled(api.CoreFeatureReferenceTypes) && elem.TableIndex >= importedTableCount {
				d := elem.OffsetExpr.Data
				if len(d) > 0 && d[0] == OpcodeI32Const {
					if offset, _, err := leb128.LoadInt32(d[1:]); err == nil {
						if err = checkSegmentBounds(t.Min, uint64(initCount)+uint64(uint32(offset)), idx); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	return nil
}

// checkSegmentBounds fails if the capacity needed for an ElementSegment.Init is larger than limitsType.Min
//
// WebAssembly 1.0 (20191205) doesn't forbid growing to accommodate element segments, and spectests are inconsistent.
// For example, the spectests enforce elements within Table limitsType.Min, but ignore Import.DescTable min. What this
// means is we have to delay offset checks on imported tables until we link to them.
// e.g. https://github.com/WebAssembly/spec/blob/wg-1.0/test/core/elem.wast#L117 wants pass on min=0 for import
// e.g. https://github.com/WebAssembly/spec/blob/wg-1.0/test/core/elem.wast#L142 wants fail on min=0 module-defined
func checkSegmentBounds(min uint32, requireMin uint64, idx Index) error { // uint64 in case offset was set to -1
	if requireMin > uint64(min) {
		return fmt.Errorf("%s[%d].init exceeds min table size", SectionIDName(SectionIDElement), idx)
	}
	return nil
}
