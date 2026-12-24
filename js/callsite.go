package js

// Error.prepareStackTrace and V8's CallSite objects.
//
// When script has set Error.prepareStackTrace to a function, V8 calls it
// with the error and an array of CallSite objects (one per recorded
// frame) the first time the error's "stack" is read, and the result,
// whatever it is, becomes the stack. CallSite objects answer questions
// about their frame through methods on a shared prototype.

// callPrepareStackTrace runs Error.prepareStackTrace when script has
// defined one (handled reports whether it did).
func (rt *Runtime) callPrepareStackTrace(o *Object, d *errorData) (Value, bool, error) {
	ctor := rt.errorCtors[GenericError]
	if ctor == nil || d.trace == nil || d.trace.done {
		return Undefined, false, nil
	}
	pv, ok := ctor.getOwnDataNoSide(wkey("prepareStackTrace"))
	if !ok || pv.kind != KindObject || !pv.obj().isCallable() {
		return Undefined, false, nil
	}
	frames := d.trace.frames
	sites := make([]Value, len(frames))
	for i := range frames {
		sites[i] = rt.newCallSite(&frames[i]).Value()
	}
	v, err := rt.call(pv.obj(), ctor.Value(), []Value{o.Value(), rt.newArrayFromSlice(sites).Value()})
	return v, true, err
}

// callSite is the internal slot of a CallSite object.
type callSite struct {
	fr stackFrame
}

// newCallSite makes the CallSite object of fr.
func (rt *Runtime) newCallSite(fr *stackFrame) *Object {
	if rt.callSiteProto == nil {
		rt.callSiteProto = rt.makeCallSiteProto()
	}
	o := rt.NewObject()
	o.proto = rt.callSiteProto
	o.internal = &callSite{fr: *fr}
	return o
}

// strictFrame reports whether the frame's function is strict code (V8
// hides its receiver and function then).
func (fr *stackFrame) strictFrame() bool {
	return fr.code != nil && fr.code.strict
}

func (rt *Runtime) makeCallSiteProto() *Object {
	p := rt.NewObject()
	method := func(name string, f func(rt *Runtime, fr *stackFrame) Value) {
		fn := rt.newNativeFunc(name, 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			var cs *callSite
			if this.kind == KindObject {
				cs, _ = this.obj().internal.(*callSite)
			}
			if cs == nil {
				return Undefined, rt.typeError("CallSite method %s expects CallSite as receiver", name)
			}
			return f(rt, &cs.fr), nil
		})
		p.setOwn(wkey(name), fn.Value(), pWritable|pConfigurable)
	}
	strOrNull := func(s string) Value {
		if s == "" {
			return Null
		}
		return strVal(newFlatString(s))
	}
	method("getThis", func(rt *Runtime, fr *stackFrame) Value {
		if fr.strictFrame() || fr.this.kind == kindEmpty {
			return Undefined
		}
		return fr.this
	})
	method("getTypeName", func(rt *Runtime, fr *stackFrame) Value {
		if fr.isToplevel(rt) && fr.this.kind != KindObject {
			return Null
		}
		return strOrNull(receiverTypeName(rt, fr.this))
	})
	method("getFunction", func(rt *Runtime, fr *stackFrame) Value {
		if fr.strictFrame() || fr.fn == nil {
			return Undefined
		}
		return fr.fn.Value()
	})
	method("getFunctionName", func(rt *Runtime, fr *stackFrame) Value { return strOrNull(fr.funcName()) })
	method("getMethodName", func(rt *Runtime, fr *stackFrame) Value {
		if fr.isToplevel(rt) {
			return Null
		}
		return strOrNull(fr.methodName(rt))
	})
	fileName := func(fr *stackFrame) string {
		if fr.code == nil {
			return ""
		}
		return fr.code.scriptName()
	}
	method("getFileName", func(rt *Runtime, fr *stackFrame) Value {
		if n := fileName(fr); n != "" {
			return strVal(newFlatString(n))
		}
		return Undefined
	})
	method("getScriptNameOrSourceURL", func(rt *Runtime, fr *stackFrame) Value {
		if n := fileName(fr); n != "" {
			return strVal(newFlatString(n))
		}
		return Undefined
	})
	method("getScriptHash", func(rt *Runtime, fr *stackFrame) Value { return strVal(newFlatString("")) })
	lineCol := func(fr *stackFrame, key int) (int, int) {
		if fr.code == nil {
			return 0, 0
		}
		return fr.code.positionAt(key)
	}
	num := func(n int) Value {
		if n <= 0 {
			return Null
		}
		return Int(n)
	}
	method("getLineNumber", func(rt *Runtime, fr *stackFrame) Value { l, _ := lineCol(fr, int(fr.pos)); return num(l) })
	method("getColumnNumber", func(rt *Runtime, fr *stackFrame) Value { _, c := lineCol(fr, int(fr.pos)); return num(c) })
	method("getEnclosingLineNumber", func(rt *Runtime, fr *stackFrame) Value { l, _ := lineCol(fr, posFuncStart); return num(l) })
	method("getEnclosingColumnNumber", func(rt *Runtime, fr *stackFrame) Value { _, c := lineCol(fr, posFuncStart); return num(c) })
	method("getPosition", func(rt *Runtime, fr *stackFrame) Value {
		if fr.code == nil || fr.code.source == nil {
			return Int(0)
		}
		return Int(fr.code.sourceOffsetAt(int(fr.pos)))
	})
	method("getPromiseIndex", func(rt *Runtime, fr *stackFrame) Value { return Null })
	method("getEvalOrigin", func(rt *Runtime, fr *stackFrame) Value {
		if fr.code == nil {
			return Undefined
		}
		if eo := fr.code.evalOrigin(); eo != nil {
			return strVal(newFlatString(string(eo.appendTo(nil, rt))))
		}
		return Undefined
	})
	method("isToplevel", func(rt *Runtime, fr *stackFrame) Value { return Bool(fr.isToplevel(rt)) })
	method("isEval", func(rt *Runtime, fr *stackFrame) Value { return Bool(fr.isEvalCode()) })
	method("isNative", func(rt *Runtime, fr *stackFrame) Value { return Bool(false) })
	method("isConstructor", func(rt *Runtime, fr *stackFrame) Value { return Bool(fr.flags&sfConstruct != 0) })
	method("isAsync", func(rt *Runtime, fr *stackFrame) Value { return Bool(fr.flags&sfAsync != 0) })
	method("isPromiseAll", func(rt *Runtime, fr *stackFrame) Value { return Bool(false) })
	method("toString", func(rt *Runtime, fr *stackFrame) Value {
		return strVal(newFlatString(string(fr.appendTo(nil, rt))))
	})
	return p
}
