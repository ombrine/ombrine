// Modified by the Ombrine project: see wasm/internal/wazero/README.md.

package binary

import (
	"bytes"
	"fmt"

	"browser/wasm/internal/wazero/api"
	"browser/wasm/internal/wazero/wasm"
)

// decodeTable returns the wasm.Table decoded with the WebAssembly 1.0 (20191205) Binary Format.
//
// See https://www.w3.org/TR/2019/REC-wasm-core-1-20191205/#binary-table
func decodeTable(r *bytes.Reader, enabledFeatures api.CoreFeatures, ret *wasm.Table) (err error) {
	b, err := r.ReadByte()
	if err != nil {
		return fmt.Errorf("read leading byte: %v", err)
	}

	hasInitExpr := false
	if b == 0x40 {
		// Table with initializer expression: 0x40 0x00 tabletype expr
		reserved, err := r.ReadByte()
		if err != nil {
			return fmt.Errorf("read reserved byte after 0x40: %v", err)
		}
		if reserved != 0x00 {
			return fmt.Errorf("expected 0x00 after 0x40 table prefix, got 0x%02x", reserved)
		}
		// browser-go: table initializers come with typed function references.
		if !enabledFeatures.IsEnabled(api.CoreFeaturesTypedFunctionReferences | api.CoreFeaturesGC) {
			return fmt.Errorf("table initializer expression invalid as feature \"typed-function-references\" is disabled")
		}
		hasInitExpr = true
		b, err = r.ReadByte()
		if err != nil {
			return fmt.Errorf("read table ref type: %v", err)
		}
	}

	switch b {
	case wasm.RefPrefixNullable, wasm.RefPrefixNonNullable:
		vt, err := decodeRefType(r, b == wasm.RefPrefixNullable)
		if err != nil {
			return err
		}
		ret.Type = vt
	default:
		ret.Type = wasm.ValueType(b)
	}

	if !ret.Type.IsRef() { // browser-go: upstream accepted (table 1 i32)
		return fmt.Errorf("invalid table element type %s: only reference types can be used as table types", wasm.ValueTypeName(ret.Type))
	}
	if ret.Type != wasm.RefTypeFuncref {
		if err = enabledFeatures.RequireEnabled(api.CoreFeatureReferenceTypes); err != nil {
			return fmt.Errorf("table type funcref is invalid: %w", err)
		}
	}

	l, err := decodeLimits(r, enabledFeatures)
	if err != nil {
		return fmt.Errorf("read limits: %v", err)
	}
	if l.hasMax && l.max < l.min {
		return fmt.Errorf("table size minimum must not be greater than maximum")
	}
	if l.min > uint64(wasm.MaximumFunctionIndex) {
		return fmt.Errorf("table min must be at most %d", wasm.MaximumFunctionIndex)
	}
	if l.shared {
		return fmt.Errorf("tables cannot be marked as shared")
	}
	ret.Is64, ret.Min64, ret.Max64 = l.is64, l.min, l.max
	ret.Min = uint32(l.min)
	if l.hasMax {
		m := clampU32(l.max) // table64: max above 2^32-1 acts as unbounded
		ret.Max = &m
	}

	if hasInitExpr {
		var initExpr wasm.ConstantExpression
		if err := decodeConstantExpression(r, enabledFeatures, &initExpr); err != nil {
			return fmt.Errorf("read table init expr: %v", err)
		}
		ret.InitExpr = &initExpr
	}
	return
}
