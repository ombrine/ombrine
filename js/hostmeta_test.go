package js

import "testing"

// forwardHooks forwards every internal method to target, an object of the
// same Runtime (a stand-in for a cross-Runtime membrane).
type forwardHooks struct{ target *Object }

func (f *forwardHooks) GetOwn(rt *Runtime, k PropertyKey) (Value, bool, error) {
	panic("HostHooks method called on a meta object")
}
func (f *forwardHooks) SetOwn(rt *Runtime, k PropertyKey, v Value) (bool, error) {
	panic("HostHooks method called on a meta object")
}
func (f *forwardHooks) Delete(rt *Runtime, k PropertyKey) (bool, error) {
	panic("HostHooks method called on a meta object")
}
func (f *forwardHooks) OwnKeys(rt *Runtime) []PropertyKey {
	panic("HostHooks method called on a meta object")
}
func (f *forwardHooks) MetaGetOwnProperty(rt *Runtime, k PropertyKey) (PropertyDescriptor, bool, error) {
	return f.target.GetOwnPropertyDescriptor(rt, k)
}
func (f *forwardHooks) MetaDefineOwnProperty(rt *Runtime, k PropertyKey, d PropertyDescriptor) (bool, error) {
	return f.target.DefineOwnProperty(rt, k, d)
}
func (f *forwardHooks) MetaHas(rt *Runtime, k PropertyKey) (bool, error) {
	if _, found, resolved := f.target.LookupDataNoSide(k); resolved {
		return found, nil
	}
	return f.target.HasKey(rt, k)
}
func (f *forwardHooks) MetaGet(rt *Runtime, k PropertyKey, recv Value) (Value, error) {
	if v, _, resolved := f.target.LookupDataNoSide(k); resolved {
		return v, nil
	}
	return f.target.GetWithReceiver(rt, k, recv)
}
func (f *forwardHooks) MetaSet(rt *Runtime, k PropertyKey, v Value, recv Value) (bool, error) {
	if recv.Object() != nil && recv.Object().Host() == f {
		recv = f.target.Value()
	}
	return f.target.SetWithReceiver(rt, k, v, recv)
}
func (f *forwardHooks) MetaDelete(rt *Runtime, k PropertyKey) (bool, error) {
	return f.target.DeleteKey(rt, k)
}
func (f *forwardHooks) MetaOwnKeys(rt *Runtime) ([]PropertyKey, error) {
	return f.target.OwnPropertyKeys(rt)
}
func (f *forwardHooks) MetaGetPrototypeOf(rt *Runtime) (*Object, error) {
	return f.target.GetPrototypeOf(rt)
}
func (f *forwardHooks) MetaSetPrototypeOf(rt *Runtime, p *Object) (bool, error) {
	return f.target.SetPrototypeOf(rt, p)
}
func (f *forwardHooks) MetaIsExtensible(rt *Runtime) (bool, error) { return f.target.IsExtensible(rt) }
func (f *forwardHooks) MetaPreventExtensions(rt *Runtime) (bool, error) {
	return f.target.PreventExtensions(rt)
}

// TestHostMetaHooks: an object with HostMetaHooks has the descriptors,
// keys, integrity level, prototype and receiver semantics its hooks give.
func TestHostMetaHooks(t *testing.T) {
	rt := New()
	tv, err := rt.RunScript("t", `var sym = Symbol('s'); var target = {a: 1, get g() { return this }, set s(v) { this.got = v }, [sym]: 2};
		Object.defineProperty(target, 'hidden', {value: 3, enumerable: false}); target`)
	if err != nil {
		t.Fatal(err)
	}
	fh := &forwardHooks{target: tv.Object()}
	p := rt.NewExoticObject(nil, fh, fh)
	rt.Global().Set(rt, "p", p.Value())
	expect := func(src, want string) {
		t.Helper()
		v, err := rt.RunScript("t", src)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		if got := rt.ToGoString(v); got != want {
			t.Errorf("%s = %q, want %q", src, got, want)
		}
	}
	expect(`Object.keys(Object.getOwnPropertyDescriptor(p, 'g')).join()`, "get,set,enumerable,configurable")
	expect(`var d = Object.getOwnPropertyDescriptor(p, 'hidden'); [d.value, d.writable, d.enumerable, d.configurable].join()`, "3,false,false,false")
	expect(`Reflect.ownKeys(p).map(String).join()`, "a,g,s,hidden,Symbol(s)")
	expect(`Object.keys(p).join()`, "a,g,s")
	expect(`[p.a, p[sym], 'hidden' in p, 'nope' in p, p.nope, p.toString === Object.prototype.toString].join()`, "1,2,true,false,,true")
	// receivers
	expect(`var r = {}; [p.g === p, Reflect.get(p, 'g', r) === r].join()`, "true,true")
	expect(`p.s = 5; target.got`, "5")
	// writes that fail report false: the writing code throws
	expect(`[Reflect.set(p, 'hidden', 9), (function(){ 'use strict'; try { p.hidden = 9; return 'no throw' } catch (e) { return e.constructor === TypeError } })(), target.hidden].join()`,
		"false,true,3")
	expect(`delete p.a; ['a' in target, Reflect.deleteProperty(p, 'hidden')].join()`, "false,false")
	// prototype
	expect(`var pr = {inh: 7}; Object.setPrototypeOf(p, pr); [Object.getPrototypeOf(target) === pr, Object.getPrototypeOf(p) === pr, p.inh, p instanceof Object].join()`,
		"true,true,7,true")
	expect(`Object.setPrototypeOf(target, null); [Object.getPrototypeOf(p), p.inh].join()`, ",")
	// integrity
	expect(`[Object.isExtensible(p), Object.isFrozen(p)].join()`, "true,false")
	expect(`Object.freeze(p); [Object.isFrozen(p), Object.isFrozen(target), Object.isExtensible(p), Object.getOwnPropertyDescriptor(p, 's').configurable].join()`,
		"true,true,false,false")
	expect(`(function(){ 'use strict'; try { p.zz = 1; return 'no throw' } catch (e) { return e.name } })()`, "TypeError")
}
