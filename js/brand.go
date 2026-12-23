package js

// Brand identifies which built-in created an object (its internal
// slots), without running script. Host algorithms such as structured
// clone use it instead of Symbol.toStringTag (which script can forge) or
// throwing brand checks (which are slow: every TypeError captures a
// stack).
type Brand uint8

const (
	BrandOrdinary Brand = iota // no internal slots beyond [[Prototype]]/[[Extensible]] (also arguments objects)
	BrandArray
	BrandFunction
	BrandError
	BrandBoolean // Boolean wrapper object
	BrandNumber
	BrandString
	BrandSymbol
	BrandBigInt
	BrandDate
	BrandRegExp
	BrandMap
	BrandSet
	BrandWeakMap
	BrandWeakSet
	BrandWeakRef
	BrandFinalizationRegistry
	BrandPromise
	BrandArrayBuffer // ArrayBuffer and SharedArrayBuffer
	BrandTypedArray
	BrandDataView
	BrandProxy
	BrandHost  // NewHostObject / NewExoticObject
	BrandOther // generators, built-in iterators and other internal objects
)

// Brand returns the brand of o (BrandOrdinary for nil).
func (o *Object) Brand() Brand {
	if o == nil {
		return BrandOrdinary
	}
	switch o.class {
	case classObject, classArguments:
		return BrandOrdinary
	case classArray:
		return BrandArray
	case classFunction:
		return BrandFunction
	case classError:
		return BrandError
	case classBoolean:
		return BrandBoolean
	case classNumber:
		return BrandNumber
	case classString:
		return BrandString
	case classSymbol:
		return BrandSymbol
	case classBigInt:
		return BrandBigInt
	case classDate:
		return BrandDate
	case classRegExp:
		return BrandRegExp
	case classMap:
		return BrandMap
	case classSet:
		return BrandSet
	case classWeakMap:
		return BrandWeakMap
	case classWeakSet:
		return BrandWeakSet
	case classWeakRef:
		return BrandWeakRef
	case classFinalizationRegistry:
		return BrandFinalizationRegistry
	case classPromise:
		return BrandPromise
	case classArrayBuffer:
		return BrandArrayBuffer
	case classTypedArray:
		return BrandTypedArray
	case classDataView:
		return BrandDataView
	case classProxy:
		return BrandProxy
	case classHost:
		return BrandHost
	}
	return BrandOther
}

// StringBytes returns the length in bytes (WTF-8) of a string value
// without flattening or converting it (0 for other values).
func (v Value) StringBytes() int {
	if v.kind != KindString {
		return 0
	}
	return v.str().nb
}

// EnumerableOwnKeys returns o's own enumerable string-keyed property keys
// in property order (the keys Object.keys returns), as property keys:
// no JS string values are created and nothing is converted, so host
// algorithms that walk many objects (structured clone) stay cheap. For a
// Proxy, its traps run.
func (o *Object) EnumerableOwnKeys(rt *Runtime) ([]PropertyKey, error) {
	var out []PropertyKey
	err := rt.guardErr(func() error {
		if o == nil {
			return rt.nilObjectError()
		}
		keys, err := o.ownKeys(rt)
		if err != nil {
			return err
		}
		if o.ex == nil {
			out = keys[:0] // ordinaryOwnKeys returns a fresh slice: filter in place
		} else {
			out = make([]PropertyKey, 0, len(keys))
		}
		for i, k := range keys {
			if err := rt.tick(int64(i)); err != nil {
				return err
			}
			if k.sym != nil {
				continue
			}
			if o.ex == nil {
				if d, ok := o.ordinaryGetOwn(k); !ok || !d.Enumerable {
					continue
				}
			} else if d, ok, err := o.getOwnProperty(rt, k); err != nil {
				return err
			} else if !ok || !d.Enumerable {
				continue
			}
			out = append(out, k)
		}
		return nil
	})
	return out, err
}

// ByteLen returns the length in bytes (WTF-8) of a string key (0 for
// symbols).
func (k PropertyKey) ByteLen() int { return len(k.name) }

// DefineDataPropertyKey is DefineDataProperty for a property key.
func (o *Object) DefineDataPropertyKey(k PropertyKey, v Value, writable, enumerable, configurable bool) {
	if o == nil {
		return
	}
	if o.ex == nil && k.sym == nil {
		if o.class == classArray && k.name == "length" {
			return
		}
		if _, ok := o.ordinaryGetOwn(k); !ok && o.extensible() {
			if idx, isIdx := arrayIndex(k.name); isIdx && o.class == classArray && idx >= o.alen {
				o.alen = idx + 1
			}
			o.storeNewPropNoCheck(k, flagsOf(writable, enumerable, configurable), v)
			return
		}
	}
	defer func() { recover() }()
	o.defineOwnProperty(nil, k, dataDesc(v, writable, enumerable, configurable))
}

// NewObjectSized creates an ordinary object inheriting from
// Object.prototype with room for n named properties (one allocation for
// small objects, as object literals get).
func (rt *Runtime) NewObjectSized(n int) *Object {
	rt.alloc(allocObject)
	return newObjectSlots(rt.emptyShape, rt.objectProto, n)
}

// OwnDataValue returns the value of o's own data property k without
// running script. ok is false for accessors, missing properties and
// exotic objects (use GetKey then).
func (o *Object) OwnDataValue(k PropertyKey) (Value, bool) {
	if o == nil || o.ex != nil || k.sym != nil {
		return Undefined, false
	}
	return o.getOwnDataNoSide(k)
}
