package webapi

import (
	"strings"

	"browser/js"
)

// cloneDirect implements structuredClone(value) without a transfer list:
// StructuredSerialize followed by StructuredDeserialize into the same
// realm, fused into one walk that builds the copy as it goes instead of
// going through runtime-independent svals (clone.go). Strings, numbers
// and BigInts are immutable JS values and are shared, not converted.
//
// The result is the same: page script only runs while reading the
// source (getters, in the same order as ser), creating the copy is not
// observable, and a failure discards the partial copy. The serialization
// bounds (depth, values, bytes copied) are those of ser.
func (w *Window) cloneDirect(v js.Value) (js.Value, error) {
	c := &directClone{w: w, st: &serState{}, memo: map[*js.Object]js.Value{}}
	return c.clone(v, 0)
}

// cloneDirectForStorage is cloneDirect with StructuredSerializeForStorage
// semantics (Notification data): cloneNotForStorage values throw.
func (w *Window) cloneDirectForStorage(v js.Value) (js.Value, error) {
	c := &directClone{w: w, st: &serState{forStorage: true}, memo: map[*js.Object]js.Value{}}
	return c.clone(v, 0)
}

type directClone struct {
	w    *Window
	st   *serState
	memo map[*js.Object]js.Value
}

func (c *directClone) call(name string, args ...js.Value) (js.Value, error) {
	return c.w.cloneCall(name, args...)
}

// list calls a helper returning an array.
func (c *directClone) list(name string, v js.Value) (*js.Object, error) {
	r, err := c.call(name, v)
	if err != nil {
		return nil, err
	}
	o := r.Object()
	if o == nil {
		return nil, dataCloneErr("#<Object>")
	}
	return o, nil
}

func (c *directClone) clone(v js.Value, depth int) (js.Value, error) {
	w, st := c.w, c.st
	if depth > maxCloneDepth {
		return js.Undefined, RangeErr("Maximum call stack size exceeded")
	}
	if err := st.charge(0); err != nil {
		return js.Undefined, err
	}
	if v.IsSymbol() {
		return js.Undefined, dataCloneErr("Symbol()")
	}
	o := v.Object()
	if o == nil {
		// primitives are shared (strings and BigInts are immutable); a
		// string counts its bytes as ser's copy does
		if err := st.addBytes(v.StringBytes()); err != nil {
			return js.Undefined, err
		}
		return v, nil
	}
	if r, ok := c.memo[o]; ok {
		return r, nil
	}
	if sb := o.SharedBuffer(); sb != nil { // isolation.go: same block, new object
		sc, err := w.serializeSAB(o, sb, st.forStorage)
		if err != nil {
			return js.Undefined, err
		}
		r, err := w.deserializeSAB(sc)
		if err != nil {
			return js.Undefined, err
		}
		c.memo[o] = r.Value()
		return r.Value(), nil
	}
	if _, ok := o.ArrayBufferBytes(); ok {
		b, ok := w.bufferSource(v)
		if !ok {
			return js.Undefined, dataCloneErr("SharedArrayBuffer")
		}
		if err := st.charge(len(b)); err != nil {
			return js.Undefined, err
		}
		r, err := w.NewArrayBuffer(b)
		if err != nil {
			return js.Undefined, err
		}
		if mx, err := c.call("bufInfo", v); err == nil && mx.IsNumber() && int(mx.Float()) >= len(b) {
			if r, err = c.call("makeResizable", r, mx); err != nil {
				return js.Undefined, err
			}
		}
		c.memo[o] = r
		return r, nil
	}
	if h := o.Host(); h != nil {
		return c.platformObject(o, h, v)
	}
	clone := func(x js.Value) (js.Value, error) { return c.clone(x, depth+1) }
	at := func(a *js.Object, i int) js.Value { x, _ := a.Index(w.rt, i); return x }
	b := o.Brand()
	switch {
	case o.IsFunction():
		return js.Undefined, dataCloneErr("function")
	case b == js.BrandOrdinary, b == js.BrandArray:
		keys, err := o.EnumerableOwnKeys(w.rt) // no script runs (not a Proxy)
		if err != nil {
			return js.Undefined, err
		}
		var r *js.Object
		if b == js.BrandArray {
			av, err := c.call("makeArray", js.Number(float64(o.Len())))
			if err != nil {
				return js.Undefined, err
			}
			r = av.Object()
		} else {
			r = w.rt.NewObjectSized(len(keys))
		}
		c.memo[o] = r.Value()
		for _, k := range keys {
			if err := st.charge(k.ByteLen()); err != nil {
				return js.Undefined, err
			}
			pv, ok := o.OwnDataValue(k)
			if !ok { // a getter (or exotic object): [[Get]]
				var err error
				if pv, err = o.GetKey(w.rt, k); err != nil {
					return js.Undefined, err
				}
			}
			cv, err := clone(pv)
			if err != nil {
				return js.Undefined, err
			}
			r.DefineDataPropertyKey(k, cv, true, true, true)
		}
		return r.Value(), nil
	case b == js.BrandDate:
		t, err := c.call("date", v)
		if err != nil {
			return js.Undefined, err
		}
		r, err := c.call("makeDate", t)
		if err != nil {
			return js.Undefined, err
		}
		c.memo[o] = r
		return r, nil
	case b == js.BrandRegExp:
		info, err := c.list("regexp", v)
		if err != nil {
			return js.Undefined, err
		}
		src := at(info, 0)
		if err := st.addBytes(src.StringBytes()); err != nil {
			return js.Undefined, err
		}
		r, err := c.call("makeRegExp", src, at(info, 1))
		if err != nil {
			return js.Undefined, err
		}
		c.memo[o] = r
		return r, nil
	case b == js.BrandBoolean, b == js.BrandNumber, b == js.BrandString, b == js.BrandBigInt:
		kind := map[js.Brand]string{js.BrandBoolean: "Boolean", js.BrandNumber: "Number", js.BrandString: "String", js.BrandBigInt: "BigInt"}[b]
		pv, err := c.call("boxed", v, js.String(kind))
		if err != nil {
			return js.Undefined, err
		}
		if _, err := clone(pv); err != nil { // counts like ser's inner value
			return js.Undefined, err
		}
		r, err := c.call("makeBoxed", pv)
		if err != nil {
			return js.Undefined, err
		}
		c.memo[o] = r
		return r, nil
	case b == js.BrandError:
		info, err := c.list("error", v)
		if err != nil {
			return js.Undefined, err
		}
		msg, stack := at(info, 1), at(info, 2)
		if err := st.addBytes(msg.StringBytes() + stack.StringBytes()); err != nil {
			return js.Undefined, err
		}
		r, err := c.call("makeError", at(info, 0), msg, stack, js.Bool(false), js.Undefined)
		if err != nil {
			return js.Undefined, err
		}
		c.memo[o] = r
		if info.Len() > 3 { // own data property "cause"
			cv, err := clone(at(info, 3))
			if err != nil {
				return js.Undefined, err
			}
			if _, err := c.call("setCause", r, cv); err != nil {
				return js.Undefined, err
			}
		}
		return r, nil
	case b == js.BrandTypedArray, b == js.BrandDataView:
		info, err := c.list("view", v)
		if err != nil {
			return js.Undefined, err
		}
		buf, err := clone(at(info, 1))
		if err != nil {
			return js.Undefined, err
		}
		r, err := c.call("makeView", at(info, 0), buf, at(info, 2), at(info, 3))
		if err != nil {
			return js.Undefined, err
		}
		c.memo[o] = r
		return r, nil
	case b == js.BrandMap, b == js.BrandSet:
		isMap := b == js.BrandMap
		mk := map[bool]string{true: "makeMap", false: "makeSet"}[isMap]
		r, err := c.call(mk)
		if err != nil {
			return js.Undefined, err
		}
		c.memo[o] = r
		entries, err := c.list(map[bool]string{true: "map", false: "set"}[isMap], v)
		if err != nil {
			return js.Undefined, err
		}
		// all entries are read before any is cloned, as ser does
		n := entries.Len()
		for i := 0; i < n; i++ {
			e := at(entries, i)
			if isMap {
				eo := e.Object()
				if eo == nil {
					continue
				}
				k, err := clone(at(eo, 0))
				if err != nil {
					return js.Undefined, err
				}
				val, err := clone(at(eo, 1))
				if err != nil {
					return js.Undefined, err
				}
				if _, err := c.call("mapSet", r, k, val); err != nil {
					return js.Undefined, err
				}
			} else {
				x, err := clone(e)
				if err != nil {
					return js.Undefined, err
				}
				if _, err := c.call("setAdd", r, x); err != nil {
					return js.Undefined, err
				}
			}
		}
		return r, nil
	case b == js.BrandArrayBuffer:
		return js.Undefined, dataCloneErr("An ArrayBuffer is detached and")
	case b == js.BrandProxy:
		return js.Undefined, dataCloneErr("#<Object>")
	}
	name := "#<Object>"
	if cn, err := w.rt.Call(w.helper("tag"), js.Undefined, v); err == nil {
		name = strings.TrimSuffix(strings.TrimPrefix(cn.StringValue(), "[object "), "]")
	}
	return js.Undefined, dataCloneErr(name + " object")
}

// platformObject clones a serializable platform object (DOMException,
// RegisterCloneable types) through its serialized form.
func (c *directClone) platformObject(o *js.Object, h any, v js.Value) (js.Value, error) {
	w := c.w
	if de, ok := domExceptionOf(h); ok {
		r := w.newDOMException(de.Name, de.Message)
		if q, ok := h.(*quotaExceededError); ok {
			w.setQuota(r, q)
		}
		c.memo[o] = r
		return r, nil
	}
	if _, ok := h.(*messagePort); ok && w.isClass(o, "MessagePort") {
		return js.Undefined, DOMErr("DataCloneError", "A MessagePort could not be cloned because it was not transferred.")
	}
	for _, cl := range w.cloneables {
		hv, ok := cl.serialize(o)
		if !ok {
			continue
		}
		if _, ok := hv.(cloneNotForStorage); ok && c.st.forStorage {
			return js.Undefined, dataCloneErr("Value")
		}
		if ce, ok := hv.(cloneRefused); ok {
			return js.Undefined, ce.cloneErr()
		}
		if sz, ok := hv.(cloneSized); ok {
			if err := c.st.addBytes(sz.cloneBytes()); err != nil {
				return js.Undefined, err
			}
		}
		for _, d := range w.cloneables {
			if r := d.deserialize(hv); !r.IsNullish() {
				c.memo[o] = r
				return r, nil
			}
		}
		return js.Undefined, errDeserialize
	}
	if _, isWin := h.(*Window); isWin {
		return js.Undefined, dataCloneErr("Window object")
	}
	name := "#<Object>"
	if cn, err := w.rt.Call(w.helper("tag"), js.Undefined, v); err == nil {
		name = strings.TrimSuffix(strings.TrimPrefix(cn.StringValue(), "[object "), "]")
	}
	return js.Undefined, dataCloneErr(name + " object")
}
