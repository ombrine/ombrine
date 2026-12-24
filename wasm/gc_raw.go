package wasm

import rawwasm "browser/wasm/internal/wazero/wasm"

// rawGC fills the GC parts of a module type (struct and array types,
// finality, supertypes) from the vendored module.
func rawGC(rt *rawType, t *rawwasm.FunctionType) {
	switch t.Kind {
	case rawwasm.CompositeStruct:
		rt.kind = compStruct
		rt.params, rt.results = nil, nil
		rt.fields = make([]rawField, len(t.Fields))
		for i, f := range t.Fields {
			rt.fields[i] = rawField{t: ValType(f.Type), packed: f.Packed, mut: f.Mutable}
		}
	case rawwasm.CompositeArray:
		rt.kind = compArray
		rt.params, rt.results = nil, nil
		rt.elem = rawField{t: ValType(t.Elem.Type), packed: t.Elem.Packed, mut: t.Elem.Mutable}
	}
	rt.final = t.Final
	rt.supers = append([]uint32(nil), t.Supers...)
}
