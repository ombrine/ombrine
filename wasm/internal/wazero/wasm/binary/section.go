// Modified by the Ombrine project: see wasm/internal/wazero/README.md.

package binary

import (
	"bytes"
	"fmt"
	"io"

	"browser/wasm/internal/wazero/api"
	"browser/wasm/internal/wazero/leb128"
	"browser/wasm/internal/wazero/wasm"
)

func decodeTypeSection(enabledFeatures api.CoreFeatures, r *bytes.Reader) ([]wasm.FunctionType, error) {
	vs, _, err := leb128.DecodeUint32(r)
	if err != nil {
		return nil, fmt.Errorf("get size of vector: %w", err)
	}
	if err := checkVec(r, vs, maxTypes, "types"); err != nil {
		return nil, err
	}

	result := make([]wasm.FunctionType, 0, min(vs, 1024))
	for i := uint32(0); i < vs; i++ {
		// Peek at the leading byte to check for rec group (0x4e, GC proposal).
		b, err := r.ReadByte()
		if err != nil {
			return nil, fmt.Errorf("read %d-th type: %v", i, err)
		}
		if b == 0x4e {
			if !enabledFeatures.IsEnabled(api.CoreFeaturesTypedFunctionReferences | api.CoreFeaturesGC) {
				return nil, fmt.Errorf("rec group not supported as feature \"gc\" is disabled")
			}
			// Rec group: contains multiple types.
			recCount, _, err := leb128.DecodeUint32(r)
			if err != nil {
				return nil, fmt.Errorf("read rec group count: %v", err)
			}
			if err := checkVec(r, recCount, maxTypes-uint32(len(result)), "types"); err != nil {
				return nil, err
			}
			for j := uint32(0); j < recCount; j++ {
				var ft wasm.FunctionType
				if err = decodeSubType(enabledFeatures, r, &ft); err != nil {
					return nil, fmt.Errorf("read %d-th type in rec group: %v", j, err)
				}
				ft.RecGroupSize = int(recCount)
				ft.RecGroupPosition = int(j)
				result = append(result, ft)
			}
		} else {
			if uint32(len(result)) >= maxTypes {
				return nil, fmt.Errorf("too many types (limit %d)", maxTypes)
			}
			// Put back the byte and decode as a regular function type.
			if err := r.UnreadByte(); err != nil {
				return nil, err
			}
			var ft wasm.FunctionType
			if err = decodeSubType(enabledFeatures, r, &ft); err != nil {
				return nil, fmt.Errorf("read %d-th type: %v", i, err)
			}
			ft.RecGroupSize = 1
			result = append(result, ft)
		}
	}
	return result, nil
}

// decodeSubType decodes a sub type: optional `sub`/`sub final` with
// supertypes, then a function, struct or array type. Type references are
// checked by Module.Validate.
func decodeSubType(f api.CoreFeatures, r *bytes.Reader, ret *wasm.FunctionType) error {
	b, err := r.ReadByte()
	if err != nil {
		return fmt.Errorf("read leading byte: %w", err)
	}
	ret.Final = true
	if b == 0x50 || b == 0x4f {
		if err := f.RequireEnabled(api.CoreFeaturesGC); err != nil {
			return fmt.Errorf("sub type invalid as %v", err)
		}
		ret.Final = b == 0x4f
		n, _, err := leb128.DecodeUint32(r)
		if err != nil {
			return fmt.Errorf("read supertype count: %w", err)
		}
		if err := checkVec(r, n, maxTypes, "supertypes"); err != nil {
			return err
		}
		if n > 0 {
			ret.Supers = make([]wasm.Index, n)
			for i := range ret.Supers {
				if ret.Supers[i], _, err = leb128.DecodeUint32(r); err != nil {
					return fmt.Errorf("read supertype: %w", err)
				}
			}
		}
		if b, err = r.ReadByte(); err != nil {
			return fmt.Errorf("read composite type: %w", err)
		}
	}
	switch b {
	case 0x60:
		if err := r.UnreadByte(); err != nil {
			return err
		}
		return decodeFunctionType(f, r, ret)
	case 0x5f:
		if err := f.RequireEnabled(api.CoreFeaturesGC); err != nil {
			return fmt.Errorf("struct type invalid as %v", err)
		}
		ret.Kind = wasm.CompositeStruct
		n, _, err := leb128.DecodeUint32(r)
		if err != nil {
			return fmt.Errorf("read field count: %w", err)
		}
		if err := checkVec(r, n, wasm.MaxStructFields, "struct fields"); err != nil {
			return err
		}
		ret.Fields = make([]wasm.FieldType, n)
		for i := range ret.Fields {
			if ret.Fields[i], err = decodeFieldType(r); err != nil {
				return err
			}
		}
		return nil
	case 0x5e:
		if err := f.RequireEnabled(api.CoreFeaturesGC); err != nil {
			return fmt.Errorf("array type invalid as %v", err)
		}
		ret.Kind = wasm.CompositeArray
		ret.Elem, err = decodeFieldType(r)
		return err
	default:
		return fmt.Errorf("%w: %#x is not a composite type", ErrInvalidByte, b)
	}
}

// decodeFieldType decodes a struct field or array element type.
func decodeFieldType(r *bytes.Reader) (wasm.FieldType, error) {
	var ft wasm.FieldType
	b, err := r.ReadByte()
	if err != nil {
		return ft, fmt.Errorf("read storage type: %w", err)
	}
	if b == wasm.PackedI8 || b == wasm.PackedI16 {
		ft.Packed, ft.Type = b, wasm.ValueTypeI32
	} else {
		if err := r.UnreadByte(); err != nil {
			return ft, err
		}
		if ft.Type, err = decodeValueType(r); err != nil {
			return ft, err
		}
	}
	mut, err := r.ReadByte()
	if err != nil {
		return ft, fmt.Errorf("read field mutability: %w", err)
	}
	switch mut {
	case 0:
	case 1:
		ft.Mutable = true
	default:
		return ft, fmt.Errorf("%w for field mutability: %#x", ErrInvalidByte, mut)
	}
	return ft, nil
}

// decodeImportSection decodes the decoded import segments plus the count per wasm.ExternType.
func decodeImportSection(
	r *bytes.Reader,
	memorySizer memorySizer,
	memoryLimitPages uint32,
	enabledFeatures api.CoreFeatures,
) (result []wasm.Import,
	perModule map[string][]*wasm.Import,
	funcCount, globalCount, memoryCount, tableCount, tagCount wasm.Index, err error,
) {
	vs, _, err := leb128.DecodeUint32(r)
	if err != nil {
		err = fmt.Errorf("get size of vector: %w", err)
		return
	}

	if err = checkVec(r, vs, maxImports, "imports"); err != nil {
		return
	}
	perModule = make(map[string][]*wasm.Import)
	result = make([]wasm.Import, vs)
	for i := uint32(0); i < vs; i++ {
		imp := &result[i]
		if err = decodeImport(r, i, memorySizer, memoryLimitPages, enabledFeatures, imp); err != nil {
			return
		}
		switch imp.Type {
		case wasm.ExternTypeFunc:
			imp.IndexPerType = funcCount
			funcCount++
		case wasm.ExternTypeGlobal:
			imp.IndexPerType = globalCount
			globalCount++
		case wasm.ExternTypeMemory:
			imp.IndexPerType = memoryCount
			memoryCount++
		case wasm.ExternTypeTable:
			imp.IndexPerType = tableCount
			tableCount++
		case wasm.ExternTypeTag:
			imp.IndexPerType = tagCount
			tagCount++
		}
		perModule[imp.Module] = append(perModule[imp.Module], imp)
	}
	return
}

func decodeFunctionSection(r *bytes.Reader) ([]uint32, error) {
	vs, _, err := leb128.DecodeUint32(r)
	if err != nil {
		return nil, fmt.Errorf("get size of vector: %w", err)
	}

	if err := checkVec(r, vs, maxFunctions, "functions"); err != nil {
		return nil, err
	}
	result := make([]uint32, vs)
	for i := uint32(0); i < vs; i++ {
		if result[i], _, err = leb128.DecodeUint32(r); err != nil {
			return nil, fmt.Errorf("get type index: %w", err)
		}
	}
	return result, err
}

func decodeTableSection(r *bytes.Reader, enabledFeatures api.CoreFeatures) ([]wasm.Table, error) {
	vs, _, err := leb128.DecodeUint32(r)
	if err != nil {
		return nil, fmt.Errorf("error reading size")
	}
	if vs > 1 {
		if err := enabledFeatures.RequireEnabled(api.CoreFeatureReferenceTypes); err != nil {
			return nil, fmt.Errorf("at most one table allowed in module as %w", err)
		}
	}

	if err := checkVec(r, vs, maxTables, "tables"); err != nil {
		return nil, err
	}
	ret := make([]wasm.Table, vs)
	for i := range ret {
		err = decodeTable(r, enabledFeatures, &ret[i])
		if err != nil {
			return nil, err
		}
	}
	return ret, nil
}

// decodeMemorySection returns the defined memories. More than one needs
// multi-memory.
func decodeMemorySection(
	r *bytes.Reader,
	enabledFeatures api.CoreFeatures,
	memorySizer memorySizer,
	memoryLimitPages uint32,
) ([]*wasm.Memory, error) {
	vs, _, err := leb128.DecodeUint32(r)
	if err != nil {
		return nil, fmt.Errorf("error reading size")
	}
	if vs > 1 && !enabledFeatures.IsEnabled(api.CoreFeaturesMultiMemory) {
		return nil, fmt.Errorf("at most one memory allowed in module, but read %d", vs)
	} else if vs == 0 {
		// memory count can be zero.
		return nil, nil
	}
	if err := checkVec(r, vs, wasm.MaximumMemories, "memories"); err != nil {
		return nil, err
	}
	mems := make([]*wasm.Memory, vs)
	for i := range mems {
		if mems[i], err = decodeMemory(r, enabledFeatures, memorySizer, memoryLimitPages); err != nil {
			return nil, err
		}
	}
	return mems, nil
}

func decodeGlobalSection(r *bytes.Reader, enabledFeatures api.CoreFeatures) ([]wasm.Global, error) {
	vs, _, err := leb128.DecodeUint32(r)
	if err != nil {
		return nil, fmt.Errorf("get size of vector: %w", err)
	}

	if err := checkVec(r, vs, maxGlobals, "globals"); err != nil {
		return nil, err
	}
	result := make([]wasm.Global, vs)
	for i := uint32(0); i < vs; i++ {
		if err = decodeGlobal(r, enabledFeatures, &result[i]); err != nil {
			return nil, fmt.Errorf("global[%d]: %w", i, err)
		}
	}
	return result, nil
}

func decodeExportSection(r *bytes.Reader) ([]wasm.Export, map[string]*wasm.Export, error) {
	vs, _, sizeErr := leb128.DecodeUint32(r)
	if sizeErr != nil {
		return nil, nil, fmt.Errorf("get size of vector: %v", sizeErr)
	}

	if err := checkVec(r, vs, maxExports, "exports"); err != nil {
		return nil, nil, err
	}
	exportMap := make(map[string]*wasm.Export, vs)
	exportSection := make([]wasm.Export, vs)
	for i := wasm.Index(0); i < vs; i++ {
		export := &exportSection[i]
		err := decodeExport(r, export)
		if err != nil {
			return nil, nil, fmt.Errorf("read export: %w", err)
		}
		if _, ok := exportMap[export.Name]; ok {
			return nil, nil, fmt.Errorf("export[%d] duplicates name %q", i, export.Name)
		} else {
			exportMap[export.Name] = export
		}
	}
	return exportSection, exportMap, nil
}

func decodeStartSection(r *bytes.Reader) (*wasm.Index, error) {
	vs, _, err := leb128.DecodeUint32(r)
	if err != nil {
		return nil, fmt.Errorf("get function index: %w", err)
	}
	return &vs, nil
}

func decodeElementSection(r *bytes.Reader, enabledFeatures api.CoreFeatures) ([]wasm.ElementSegment, error) {
	vs, _, err := leb128.DecodeUint32(r)
	if err != nil {
		return nil, fmt.Errorf("get size of vector: %w", err)
	}

	if err := checkVec(r, vs, maxElementSegments, "element segments"); err != nil {
		return nil, err
	}
	result := make([]wasm.ElementSegment, vs)
	for i := uint32(0); i < vs; i++ {
		if err = decodeElementSegment(r, enabledFeatures, &result[i]); err != nil {
			return nil, fmt.Errorf("read element: %w", err)
		}
	}
	return result, nil
}

func decodeCodeSection(r *bytes.Reader) ([]wasm.Code, error) {
	codeSectionStart := uint64(r.Len())
	vs, _, err := leb128.DecodeUint32(r)
	if err != nil {
		return nil, fmt.Errorf("get size of vector: %w", err)
	}

	if err := checkVec(r, vs, maxFunctions, "function bodies"); err != nil {
		return nil, err
	}
	result := make([]wasm.Code, vs)
	for i := uint32(0); i < vs; i++ {
		err = decodeCode(r, codeSectionStart, &result[i])
		if err != nil {
			return nil, fmt.Errorf("read %d-th code segment: %v", i, err)
		}
	}
	return result, nil
}

func decodeDataSection(r *bytes.Reader, enabledFeatures api.CoreFeatures) ([]wasm.DataSegment, error) {
	vs, _, err := leb128.DecodeUint32(r)
	if err != nil {
		return nil, fmt.Errorf("get size of vector: %w", err)
	}

	if err := checkVec(r, vs, maxDataSegments, "data segments"); err != nil {
		return nil, err
	}
	result := make([]wasm.DataSegment, vs)
	for i := uint32(0); i < vs; i++ {
		if err = decodeDataSegment(r, enabledFeatures, &result[i]); err != nil {
			return nil, fmt.Errorf("read data segment: %w", err)
		}
	}
	return result, nil
}

func decodeTagSection(r *bytes.Reader) ([]wasm.Tag, error) {
	vs, _, err := leb128.DecodeUint32(r)
	if err != nil {
		return nil, fmt.Errorf("get size of vector: %w", err)
	}

	if err := checkVec(r, vs, maxTypes, "tags"); err != nil {
		return nil, err
	}
	result := make([]wasm.Tag, vs)
	for i := uint32(0); i < vs; i++ {
		// Read attribute byte (must be 0x00 per spec).
		attr, err := r.ReadByte()
		if err != nil {
			return nil, fmt.Errorf("read tag[%d] attribute: %w", i, err)
		}
		if attr != 0x00 {
			return nil, fmt.Errorf("tag[%d] has invalid attribute: %#x", i, attr)
		}
		// Read type index.
		result[i].Type, _, err = leb128.DecodeUint32(r)
		if err != nil {
			return nil, fmt.Errorf("read tag[%d] type index: %w", i, err)
		}
	}
	return result, nil
}

func decodeDataCountSection(r *bytes.Reader) (count *uint32, err error) {
	v, _, err := leb128.DecodeUint32(r)
	if err != nil && err != io.EOF {
		// data count is optional, so EOF is fine.
		return nil, err
	}
	return &v, nil
}
