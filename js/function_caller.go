package js

// Function.prototype.arguments and Function.prototype.caller.
//
// As in V8 these are four accessor functions on Function.prototype ("get
// arguments", "set arguments", "get caller", "set caller"). For a sloppy
// mode plain function the getters give the legacy values (the arguments
// and the caller of its innermost running call, null when it is not
// running) and the setters do nothing; for every other receiver they
// throw the TypeError of %ThrowTypeError%.

const restrictedPropsMsg = "'caller', 'callee', and 'arguments' properties may not be accessed on strict mode functions or the arguments objects for calls to them"

// sloppyPlainFunction returns v's code when v is a sloppy mode function
// declared with the function keyword (not a method, arrow, generator,
// async function or class).
func sloppyPlainFunction(v Value) (*Object, *FuncCode) {
	if v.kind != KindObject {
		return nil, nil
	}
	o := v.obj()
	fd := o.fn
	if fd == nil || fd.kind != fkClosure || fd.code == nil {
		return nil, nil
	}
	c := fd.code
	if c.strict || c.isArrow || c.isGen || c.isAsync || c.isClassCtor || c.isMethod {
		return nil, nil
	}
	return o, c
}

func (rt *Runtime) initRestrictedFunctionProps(fp *Object) {
	activeFrame := func(fn *Object) int {
		frames := rt.vm.frames
		for i := len(frames) - 1; i >= 0; i-- {
			if frames[i].fn == fn && frames[i].code != nil {
				return i
			}
		}
		return -1
	}
	getArgs := rt.newNativeFunc("get arguments", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		fn, _ := sloppyPlainFunction(this)
		if fn == nil {
			return Undefined, rt.typeError(restrictedPropsMsg)
		}
		i := activeFrame(fn)
		if i < 0 {
			return Null, nil
		}
		f := &rt.vm.frames[i]
		vm := rt.vm
		base, argc := int(f.base), int(f.argc)
		if base < 0 || argc < 0 || base+argc > len(vm.stack) {
			return Null, nil
		}
		// a copy of the actual arguments: not the frame's own object
		elems := append([]Value(nil), vm.stack[base:base+argc]...)
		rt.alloc(allocObject + len(elems)*32)
		o := newObjectSlots(rt.emptyShape, rt.objectProto, 3)
		o.class, o.elems = classArguments, elems
		o.addSlot(wkey("length"), pWritable|pConfigurable, Int(argc))
		o.addSlot(SymKey(SymIterator), pWritable|pConfigurable, rt.arrayProtoValues.Value())
		o.addSlot(wkey("callee"), pWritable|pConfigurable, fn.Value())
		return o.Value(), nil
	})
	getCaller := rt.newNativeFunc("get caller", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		fn, _ := sloppyPlainFunction(this)
		if fn == nil {
			return Undefined, rt.typeError(restrictedPropsMsg)
		}
		i := activeFrame(fn)
		if i < 0 {
			return Null, nil
		}
		frames := rt.vm.frames
		for j := i - 1; j >= 0; j-- {
			c := &frames[j]
			if c.code == nil {
				continue
			}
			// script code and strict callers are not revealed
			if c.fn == nil || c.code.strict {
				return Null, nil
			}
			if g, _ := sloppyPlainFunction(c.fn.Value()); g == nil && !c.code.isArrow && !c.code.isMethod {
				return Null, nil
			}
			return c.fn.Value(), nil
		}
		return Null, nil
	})
	setter := func(name string) *Object {
		return rt.newNativeFunc(name, 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			if fn, _ := sloppyPlainFunction(this); fn == nil {
				return Undefined, rt.typeError(restrictedPropsMsg)
			}
			return Undefined, nil
		})
	}
	fp.setOwnAccessor(wkey("arguments"), getArgs, setter("set arguments"), pConfigurable)
	fp.setOwnAccessor(wkey("caller"), getCaller, setter("set caller"), pConfigurable)
}
