package js

import (
	"hash/maphash"
	"math"
	"math/big"
	"unsafe"

	"browser/js/syntax"
)

type privateName struct {
	desc string
}

func (o *Object) findPriv(pn *privateName) int {
	if o.x == nil {
		return -1
	}
	for i := range o.x.priv {
		if o.x.priv[i].name == pn {
			return i
		}
	}
	return -1
}

func (vm *vm) tdzError(name string) error {
	if name == "this" {
		return vm.rt.referenceError("Must call super constructor in derived class before accessing 'this' or returning from derived constructor")
	}
	return vm.rt.referenceError("Cannot access '%s' before initialization", name)
}

func (vm *vm) notCallable(code *FuncCode, pc int, v Value) error {
	if cn := code.siteAt(pc); cn != nil {
		switch cn.kind() {
		case siteCallIter:
			return vm.rt.typeError("%s is not a function or its return value is not iterable", cn.name)
		case siteCallAsyncIter:
			return vm.rt.typeError("%s is not a function or its return value is not async iterable", cn.name)
		}
		return vm.rt.typeError("%s is not a function", cn.name)
	}
	return vm.rt.typeError("%s is not a function", vm.rt.defaultCallSite(v))
}

func (vm *vm) notConstructor(code *FuncCode, pc int, v Value) error {
	if cn := code.siteAt(pc); cn != nil {
		return vm.rt.typeError("%s is not a constructor", cn.name)
	}
	return vm.rt.typeError("%s is not a constructor", vm.rt.defaultCallSite(v))
}

// ---- globals ----

func (vm *vm) getGlobal(code *FuncCode, ni, ici int32) (Value, error) {
	rt := vm.rt
	ic := &code.gics[ici]
	if ic.lex != nil {
		v := ic.lex.v
		if v.kind == kindEmpty {
			return Undefined, vm.tdzError(code.names[ni].name)
		}
		return v, nil
	}
	g := rt.global
	if g.shape == ic.shape && g.shape.version == ic.version {
		return g.slots[ic.slot], nil
	}
	k := code.names[ni]
	if b, ok := rt.globalLex[k.name]; ok {
		ic.lex = b
		if b.v.kind == kindEmpty {
			return Undefined, vm.tdzError(k.name)
		}
		return b.v, nil
	}
	if g.ex == nil {
		if s := g.shape.lookup(k); s >= 0 && g.shape.props[s].flags&pAccessor == 0 {
			ic.shape = g.shape
			ic.version = g.shape.version
			ic.slot = int32(s)
			return g.slots[s], nil
		}
	}
	has, err := g.hasProperty(rt, k)
	if err != nil {
		return Undefined, err
	}
	if !has {
		return Undefined, rt.referenceError("%s is not defined", k.String())
	}
	return g.get(rt, k, g.Value())
}

func (vm *vm) getGlobalTypeof(k PropertyKey) (Value, error) {
	rt := vm.rt
	if b, ok := rt.globalLex[k.name]; ok {
		if b.v.kind == kindEmpty {
			return Undefined, vm.tdzError(k.name)
		}
		return b.v, nil
	}
	g := rt.global
	has, err := g.hasProperty(rt, k)
	if err != nil || !has {
		return Undefined, err
	}
	return g.get(rt, k, g.Value())
}

// putGlobalIC is putGlobal with an inline cache for plain assignments.
func (vm *vm) putGlobalIC(code *FuncCode, ni, mode, ici int32, v Value) error {
	ic := &code.gics[ici]
	if mode != 2 {
		if b := ic.lex; b != nil {
			if b.v.kind != kindEmpty && !b.isConst {
				b.v = v
				return nil
			}
		} else if g := vm.rt.global; g.shape == ic.shape && g.shape.version == ic.version {
			g.slots[ic.slot] = v
			return nil
		}
	}
	k := code.names[ni]
	if mode != 2 {
		rt := vm.rt
		if b, ok := rt.globalLex[k.name]; ok {
			ic.lex = b
		} else if g := rt.global; g.ex == nil {
			if s := g.shape.lookup(k); s >= 0 && g.shape.props[s].flags&(pAccessor|pWritable) == pWritable {
				ic.shape = g.shape
				ic.version = g.shape.version
				ic.slot = int32(s)
				g.slots[s] = v
				return nil
			}
		}
	}
	return vm.putGlobal(k, v, mode)
}

func (vm *vm) putGlobal(k PropertyKey, v Value, mode int32) error {
	rt := vm.rt
	if b, ok := rt.globalLex[k.name]; ok {
		if b.v.kind == kindEmpty && mode != 2 {
			return vm.tdzError(k.name)
		}
		if b.isConst {
			return rt.typeError("Assignment to constant variable.")
		}
		b.v = v
		return nil
	}
	g := rt.global
	if mode == 2 {
		d, has, err := g.getOwnProperty(rt, k)
		if err != nil {
			return err
		}
		if !has || d.Configurable {
			return rt.definePropertyOrThrow(g, k, dataDesc(v, true, true, false))
		}
		return rt.definePropertyOrThrow(g, k, PropertyDescriptor{Value: v, HasValue: true})
	}
	if g.ex == nil {
		if s := g.shape.lookup(k); s >= 0 && g.shape.props[s].flags&(pAccessor|pWritable) == pWritable {
			g.slots[s] = v
			return nil
		}
	}
	if mode == 1 {
		has, err := g.hasProperty(rt, k)
		if err != nil {
			return err
		}
		if !has {
			return rt.referenceError("%s is not defined", k.String())
		}
		return rt.setProp(g, k, v)
	}
	_, err := g.set(rt, k, v, g.Value())
	return err
}

func (vm *vm) declareGlobals(gd *globalDecls) error {
	rt := vm.rt
	g := rt.global
	for _, names := range [][]string{gd.lets, gd.consts} {
		for _, n := range names {
			k := PropertyKey{name: n}
			if _, ok := rt.globalLex[n]; ok {
				return rt.newError(SyntaxErrorKind, "Identifier '%s' has already been declared", n)
			}
			if d, has, _ := g.getOwnProperty(rt, k); has && !d.Configurable {
				return rt.newError(SyntaxErrorKind, "Identifier '%s' has already been declared", n)
			}
		}
	}
	for _, n := range gd.vars {
		if _, ok := rt.globalLex[n]; ok {
			return rt.newError(SyntaxErrorKind, "Identifier '%s' has already been declared", n)
		}
	}
	for _, n := range gd.vars {
		k := PropertyKey{name: n}
		has, err := g.hasOwnProperty(rt, k)
		if err != nil {
			return err
		}
		if !has {
			if err := rt.definePropertyOrThrow(g, k, dataDesc(Undefined, true, true, false)); err != nil {
				return err
			}
		}
	}
	for _, n := range gd.lets {
		rt.globalLex[n] = &globalBinding{v: empty}
	}
	for _, n := range gd.consts {
		rt.globalLex[n] = &globalBinding{v: empty, isConst: true}
	}
	if len(gd.lets)+len(gd.consts) > 0 {
		g.ensureDict()
		g.shape.version++
	}
	return nil
}

// ---- dynamic name resolution ----

type nameRef struct {
	env  *Env
	slot int
	obj  *Object // with object or global object
	lex  *globalBinding
	vars bool
	// unresolved marks a reference that resolved to no binding
	unresolved bool
}

func (vm *vm) lookupName(env *Env, name string) (nameRef, bool, error) {
	rt := vm.rt
	k := PropertyKey{name: name}
	for e := env; e != nil; e = e.parent {
		if e.with != nil {
			has, err := e.with.hasProperty(rt, k)
			if err != nil {
				return nameRef{}, false, err
			}
			if has {
				u, err := e.with.get(rt, SymKey(SymUnscopables), e.with.Value())
				if err != nil {
					return nameRef{}, false, err
				}
				if u.kind == KindObject {
					bv, err := u.obj().get(rt, k, u)
					if err != nil {
						return nameRef{}, false, err
					}
					if toBoolean(bv) {
						continue
					}
				}
				return nameRef{obj: e.with}, true, nil
			}
			continue
		}
		if e.desc != nil {
			for i, n := range e.desc.names {
				if n == name {
					return nameRef{env: e, slot: i}, true, nil
				}
			}
		}
		if e.vars != nil {
			if _, ok := e.vars[name]; ok {
				return nameRef{env: e, vars: true}, true, nil
			}
		}
	}
	if b, ok := rt.globalLex[name]; ok {
		return nameRef{lex: b}, true, nil
	}
	has, err := rt.global.hasProperty(rt, k)
	if err != nil {
		return nameRef{}, false, err
	}
	if has {
		return nameRef{obj: rt.global}, true, nil
	}
	return nameRef{}, false, nil
}

// resolveRef resolves an identifier reference ahead of an assignment
// (ResolveBinding); the result is used by getRef and putRef.
func (vm *vm) resolveRef(env *Env, name string) (*nameRef, error) {
	r, ok, err := vm.lookupName(env, name)
	if err != nil {
		return nil, err
	}
	if !ok {
		r = nameRef{unresolved: true}
	}
	return &r, nil
}

// getRef implements GetValue on a resolved reference.
func (vm *vm) getRef(r *nameRef, name string, strict bool) (Value, error) {
	rt := vm.rt
	switch {
	case r == nil || r.unresolved:
		return Undefined, rt.referenceError("%s is not defined", name)
	case r.lex != nil:
		if r.lex.v.kind == kindEmpty {
			return Undefined, vm.tdzError(name)
		}
		return r.lex.v, nil
	case r.obj != nil:
		// object environment record: the binding may have been deleted
		k := PropertyKey{name: name}
		has, err := r.obj.hasProperty(rt, k)
		if err != nil {
			return Undefined, err
		}
		if !has {
			if strict {
				return Undefined, rt.referenceError("%s is not defined", name)
			}
			return Undefined, nil
		}
		return r.obj.get(rt, k, r.obj.Value())
	case r.vars:
		return r.env.vars[name], nil
	default:
		v := r.env.slots[r.slot]
		if v.kind == kindEmpty {
			return Undefined, vm.tdzError(name)
		}
		return v, nil
	}
}

// putRef implements PutValue on a resolved reference.
func (vm *vm) putRef(r *nameRef, name string, v Value, strict bool) error {
	rt := vm.rt
	k := PropertyKey{name: name}
	switch {
	case r == nil || r.unresolved:
		if strict {
			return rt.referenceError("%s is not defined", name)
		}
		_, err := rt.global.set(rt, k, v, rt.global.Value())
		return err
	case r.obj != nil:
		has, err := r.obj.hasProperty(rt, k)
		if err != nil {
			return err
		}
		if !has && strict {
			return rt.referenceError("%s is not defined", name)
		}
		okSet, err := r.obj.set(rt, k, v, r.obj.Value())
		if err != nil {
			return err
		}
		if !okSet && strict {
			return rt.typeError("Cannot assign to read only property '%s'", name)
		}
		return nil
	case r.vars:
		if _, ok := r.env.vars[name]; !ok {
			// deleted (sloppy eval var): assign as an unresolved name
			if strict {
				return rt.referenceError("%s is not defined", name)
			}
			_, err := rt.global.set(rt, k, v, rt.global.Value())
			return err
		}
		r.env.vars[name] = v
		return nil
	}
	if r.lex != nil {
		if r.lex.v.kind == kindEmpty {
			return vm.tdzError(name)
		}
		if r.lex.isConst {
			return rt.typeError("Assignment to constant variable.")
		}
		r.lex.v = v
		return nil
	}
	d := r.env.desc
	if r.env.slots[r.slot].kind == kindEmpty {
		return vm.tdzError(name)
	}
	if d.consts[r.slot] {
		if d.strictC[r.slot] || strict {
			return rt.typeError("Assignment to constant variable.")
		}
		return nil
	}
	r.env.slots[r.slot] = v
	return nil
}

func (vm *vm) getName(env *Env, name string, typeofMode bool) (Value, error) {
	rt := vm.rt
	r, ok, err := vm.lookupName(env, name)
	if err != nil {
		return Undefined, err
	}
	if !ok {
		if typeofMode {
			return Undefined, nil
		}
		return Undefined, rt.referenceError("%s is not defined", name)
	}
	switch {
	case r.lex != nil:
		if r.lex.v.kind == kindEmpty {
			return Undefined, vm.tdzError(name)
		}
		return r.lex.v, nil
	case r.obj != nil:
		return r.obj.get(rt, PropertyKey{name: name}, r.obj.Value())
	case r.vars:
		return r.env.vars[name], nil
	default:
		v := r.env.slots[r.slot]
		if v.kind == kindEmpty {
			return Undefined, vm.tdzError(name)
		}
		return v, nil
	}
}

func (vm *vm) getNameThis(env *Env, name string) (Value, Value, error) {
	rt := vm.rt
	r, ok, err := vm.lookupName(env, name)
	if err != nil {
		return Undefined, Undefined, err
	}
	if !ok {
		return Undefined, Undefined, rt.referenceError("%s is not defined", name)
	}
	if r.obj != nil && r.obj != rt.global {
		v, err := r.obj.get(rt, PropertyKey{name: name}, r.obj.Value())
		return v, r.obj.Value(), err
	}
	v, err := vm.getName(env, name, false)
	return v, Undefined, err
}

func (vm *vm) putName(env *Env, name string, v Value, strict bool) error {
	rt := vm.rt
	r, ok, err := vm.lookupName(env, name)
	if err != nil {
		return err
	}
	k := PropertyKey{name: name}
	if !ok {
		if strict {
			return rt.referenceError("%s is not defined", name)
		}
		_, err := rt.global.set(rt, k, v, rt.global.Value())
		return err
	}
	switch {
	case r.lex != nil:
		if r.lex.v.kind == kindEmpty {
			return vm.tdzError(name)
		}
		if r.lex.isConst {
			return rt.typeError("Assignment to constant variable.")
		}
		r.lex.v = v
	case r.obj != nil:
		okSet, err := r.obj.set(rt, k, v, r.obj.Value())
		if err != nil {
			return err
		}
		if !okSet && strict {
			return rt.typeError("Cannot assign to read only property '%s'", name)
		}
	case r.vars:
		r.env.vars[name] = v
	default:
		d := r.env.desc
		if r.env.slots[r.slot].kind == kindEmpty {
			return vm.tdzError(name)
		}
		if d.consts[r.slot] {
			if d.strictC[r.slot] || strict {
				return rt.typeError("Assignment to constant variable.")
			}
			return nil
		}
		r.env.slots[r.slot] = v
	}
	return nil
}

func (vm *vm) deleteName(env *Env, name string) (bool, error) {
	rt := vm.rt
	r, ok, err := vm.lookupName(env, name)
	if err != nil || !ok {
		return true, err
	}
	switch {
	case r.obj != nil:
		return r.obj.deleteProp(rt, PropertyKey{name: name})
	case r.vars:
		delete(r.env.vars, name)
		return true, nil
	}
	return false, nil
}

// evalVarEnv finds the variable environment a sloppy eval declares into.
func (vm *vm) evalVarEnv(env *Env) *Env {
	for e := env; e != nil; e = e.parent {
		if e.desc != nil && e.desc.isFuncScope {
			return e
		}
	}
	return nil
}

func (vm *vm) declareEvalVar(env *Env, name string) error {
	rt := vm.rt
	ve := vm.evalVarEnv(env)
	if ve == nil {
		if b, ok := rt.globalLex[name]; ok && b != nil {
			return rt.newError(SyntaxErrorKind, "Identifier '%s' has already been declared", name)
		}
		k := PropertyKey{name: name}
		has, err := rt.global.hasOwnProperty(rt, k)
		if err != nil {
			return err
		}
		if !has {
			return rt.definePropertyOrThrow(rt.global, k, dataDesc(Undefined, true, true, true))
		}
		return nil
	}
	// a var declared by eval may not hoist over a lexical binding of the
	// same name in any scope between the eval and the function
	for e := env; e != nil && e != ve; e = e.parent {
		if e.desc != nil && e.with == nil {
			for i, n := range e.desc.names {
				if n == name && i < len(e.desc.lex) && e.desc.lex[i] {
					return rt.newError(SyntaxErrorKind, "Identifier '%s' has already been declared", name)
				}
			}
		}
	}
	for i, n := range ve.desc.names {
		if n == name {
			if i < len(ve.desc.tdz) && ve.desc.tdz[i] {
				return rt.newError(SyntaxErrorKind, "Identifier '%s' has already been declared", name)
			}
			return nil
		}
	}
	if ve.vars == nil {
		ve.vars = map[string]Value{}
	}
	if _, ok := ve.vars[name]; !ok {
		ve.vars[name] = Value{}
	}
	return nil
}

// declareEvalAnnexB declares the var binding of an Annex B block function
// of sloppy direct or indirect eval code (B.3.3.3). It reports false, and
// declares nothing, when a binding of the name in a scope between the eval
// and its variable environment (or a global lexical declaration, or a
// non-definable global) is in the way.
func (vm *vm) declareEvalAnnexB(env *Env, name string) (bool, error) {
	rt := vm.rt
	ve := vm.evalVarEnv(env)
	for e := env; e != nil && e != ve; e = e.parent {
		if e.desc != nil && e.with == nil {
			// B.3.4: a catch parameter does not block the var binding
			for i, n := range e.desc.names {
				if n == name && i < len(e.desc.lex) && e.desc.lex[i] {
					return false, nil
				}
			}
		}
	}
	if ve == nil {
		if b, ok := rt.globalLex[name]; ok && b != nil {
			return false, nil
		}
		k := PropertyKey{name: name}
		has, err := rt.global.hasOwnProperty(rt, k)
		if err != nil || has {
			return has, err
		}
		ext, err := rt.global.isExtensibleM(rt)
		if err != nil || !ext {
			return false, err
		}
		return true, rt.definePropertyOrThrow(rt.global, k, dataDesc(Undefined, true, true, true))
	}
	for i, n := range ve.desc.names {
		if n == name {
			// a function-level lexical binding lives in its own
			// environment in the spec, between the eval and ve
			return !(i < len(ve.desc.tdz) && ve.desc.tdz[i]), nil
		}
	}
	if ve.vars == nil {
		ve.vars = map[string]Value{}
	}
	if _, ok := ve.vars[name]; !ok {
		ve.vars[name] = Value{}
	}
	return true, nil
}

// putEvalAnnexB stores an Annex B block function of eval code in its var
// binding when the declaration is evaluated: genv.SetMutableBinding(F, v,
// false), i.e. a sloppy [[Set]] on the global object for global eval.
func (vm *vm) putEvalAnnexB(env *Env, name string, v Value) error {
	if vm.evalVarEnv(env) == nil {
		rt := vm.rt
		_, err := rt.global.set(rt, PropertyKey{name: name}, v, rt.global.Value())
		return err
	}
	return vm.putEvalFunc(env, name, v)
}

func (vm *vm) putEvalFunc(env *Env, name string, v Value) error {
	rt := vm.rt
	ve := vm.evalVarEnv(env)
	if ve == nil {
		k := PropertyKey{name: name}
		d, has, err := rt.global.getOwnProperty(rt, k)
		if err != nil {
			return err
		}
		if !has || d.Configurable {
			return rt.definePropertyOrThrow(rt.global, k, dataDesc(v, true, true, true))
		}
		return rt.setProp(rt.global, k, v)
	}
	for i, n := range ve.desc.names {
		if n == name {
			ve.slots[i] = v
			return nil
		}
	}
	if ve.vars == nil {
		ve.vars = map[string]Value{}
	}
	ve.vars[name] = v
	return nil
}

// ---- property access ----

const propCacheSize = 512 // power of 2 (~28 KB, fits in L1d)

// propCacheEntry is one slot of the VM's direct-mapped megamorphic property
// cache (own data properties and depth-1 prototype data properties;
// non-accessor, non-exotic, non-index, non-array-length). writable marks an
// own writable data property so put sites can share the cache.
type propCacheEntry struct {
	shape    *Shape
	name     string
	holder   *Object // nil: own property; non-nil: depth-1 prototype
	hshape   *Shape
	version  uint32
	hver     uint32
	slot     int32
	writable bool
}

var pcacheSeed = maphash.MakeSeed()

func pcacheIdx(sh *Shape, name string) uint64 {
	h := maphash.Comparable(pcacheSeed, sh)
	n := len(name)
	h ^= uint64(n) * 0x9e3779b9
	if n > 0 {
		h ^= uint64(name[0])<<5 ^ uint64(name[n-1])<<11
		if n > 2 {
			h ^= uint64(name[n>>1]) << 17
		}
	}
	return (h ^ (h >> 9)) & (propCacheSize - 1)
}

func (vm *vm) pcacheGet(o *Object, name string) (Value, bool) {
	t := vm.pcache
	if t == nil {
		return Value{}, false
	}
	e := &t[pcacheIdx(o.shape, name)]
	if e.shape == o.shape && e.version == o.shape.version && e.name == name {
		if e.holder == nil {
			return o.slots[e.slot], true
		}
		if h := e.holder; o.proto == h && h.shape == e.hshape && h.shape.version == e.hver {
			return h.slots[e.slot], true
		}
	}
	return Value{}, false
}

func (vm *vm) pcachePutSlot(o *Object, name string) (int32, bool) {
	t := vm.pcache
	if t == nil {
		return 0, false
	}
	e := &t[pcacheIdx(o.shape, name)]
	if e.shape == o.shape && e.version == o.shape.version && e.holder == nil && e.writable && e.name == name {
		return e.slot, true
	}
	return 0, false
}

func (vm *vm) pcachePutOwn(sh *Shape, name string, slot int32, writable bool) {
	t := vm.pcache
	if t == nil {
		t = new([propCacheSize]propCacheEntry)
		vm.pcache = t
	}
	t[pcacheIdx(sh, name)] = propCacheEntry{
		shape:    sh,
		name:     name,
		version:  sh.version,
		slot:     slot,
		writable: writable,
	}
}

func (vm *vm) pcachePutProto(sh *Shape, name string, holder *Object, slot int32) {
	t := vm.pcache
	if t == nil {
		t = new([propCacheSize]propCacheEntry)
		vm.pcache = t
	}
	t[pcacheIdx(sh, name)] = propCacheEntry{
		shape:   sh,
		name:    name,
		holder:  holder,
		hshape:  holder.shape,
		version: sh.version,
		hver:    holder.shape.version,
		slot:    slot,
	}
}

func (vm *vm) getPropSlow(o *Object, k PropertyKey, ic *propIC) (Value, error) {
	v, _, err := vm.getPropSlowExec(o, k, ic, 0, 0, -1)
	return v, err
}

// getPropSlowExec resolves o[k] via ic. When nextPC >= 0 and the property
// resolves to a plain JS getter closure, it pushes the getter's frame inline
// onto vm.frames (storing its return value at stack[ret], starting the frame
// at base, and advancing the caller's pc to nextPC) and returns pushed=true.
func (vm *vm) getPropSlowExec(o *Object, k PropertyKey, ic *propIC, ret, base int, nextPC int32) (Value, bool, error) {
	rt := vm.rt
	// typed arrays are ordinary for keys that are not numeric strings, and
	// mapped arguments objects for keys that are not array indexes
	if o.flags&ofExotic == 0 || o.class == classTypedArray && taPlainKey(k) || o.class == classArguments && (k.sym != nil || !maybeIndex(k.name)) {
		if d := ic.deep; d != nil && ic.holder == deepSentinel && o.shape == ic.shape && o.shape.version == ic.version {
			p := o.proto
			i := 0
			for ; i < d.n; i++ {
				if p == nil || p != d.protos[i] || p.shape != d.shapes[i] || p.shape.version != d.vers[i] {
					break
				}
				if i < d.n-1 {
					p = p.proto
				}
			}
			if i == d.n {
				v := p.slots[d.slot]
				if v.kind == kindAccessor {
					g, isData := p.lazyGetter(int(d.slot), v)
					if isData {
						return p.slots[d.slot], false, nil
					}
					return vm.callGetterOrPush(o, g, ret, base, nextPC)
				}
				return v, false, nil
			}
		}
		if pc := ic.poly; pc != nil {
			for i := range pc.e {
				if e := &pc.e[i]; e.shape == o.shape && e.version == o.shape.version {
					if h, ok := e.holder(o); ok {
						return vm.polyValueOrPush(o, h, e.slot, ret, base, nextPC)
					}
				}
			}
			if o.flags&ofExotic == 0 && k.sym == nil && !maybeIndex(k.name) && !(o.class == classArray && k.name == "length") {
				if v, ok := vm.pcacheGet(o, k.name); ok {
					return v, false, nil
				}
			}
		}
		if ic.shape != nil && (ic.shape != o.shape || ic.version == o.shape.version && ic.otherProto(o)) && (k.sym != nil || !maybeIndex(k.name)) {
			// polymorphic site (another shape, or the same shape with another
			// prototype, like host wrappers of different interfaces): keep
			// the monomorphic entry; fill the inline 2nd own-data slot before
			// spilling to the polymorphic entries and megamorphic cache.
			if o.flags&ofExotic == 0 && ic.shape != o.shape && ic.shape2 == nil && !o.shape.dict {
				if s := o.shape.lookup(k); s >= 0 {
					if f := o.shape.props[s].flags; f&pAccessor == 0 {
						ic.shape2, ic.ver2, ic.slot2 = o.shape, o.shape.version, int32(s)
						if k.sym == nil {
							vm.pcachePutOwn(o.shape, k.name, int32(s), f&pWritable != 0)
						}
						return o.slots[s], false, nil
					}
				}
			}
			if e, ok := polyResolve(o, k); ok {
				ic.addPoly(e)
				if o.flags&ofExotic == 0 && k.sym == nil && e.slot >= 0 {
					if e.chain.n == 0 {
						if f := o.shape.props[e.slot].flags; f&pAccessor == 0 {
							vm.pcachePutOwn(o.shape, k.name, e.slot, f&pWritable != 0)
						}
					} else if e.chain.n == 1 {
						p := e.chain.protos[0]
						if p.shape.props[e.slot].flags&pAccessor == 0 {
							vm.pcachePutProto(o.shape, k.name, p, e.slot)
						}
					}
				}
				h, _ := e.holder(o)
				return vm.polyValueOrPush(o, h, e.slot, ret, base, nextPC)
			}
		}
		if s := o.shape.lookup(k); s >= 0 {
			if o.shape.props[s].flags&pAccessor == 0 {
				ic.shape, ic.version, ic.slot, ic.holder = o.shape, o.shape.version, int32(s), nil
				return o.slots[s], false, nil
			}
			if o.flags&ofExotic == 0 && (k.sym != nil || !maybeIndex(k.name)) && !(o.class == classArray && k.sym == nil && k.name == "length") {
				ic.addPoly(polyEntry{shape: o.shape, version: o.shape.version, slot: int32(s)})
				return vm.polyValueOrPush(o, o, int32(s), ret, base, nextPC)
			}
		} else if p := o.proto; p != nil && p.flags&ofExotic == 0 && (k.sym != nil || !maybeIndex(k.name)) && !(o.class == classArray && k.sym == nil && k.name == "length") {
			if s := p.shape.lookup(k); s >= 0 && p.shape.props[s].flags&pAccessor == 0 {
				ic.shape, ic.version, ic.slot = o.shape, o.shape.version, int32(s)
				ic.holder, ic.hshape, ic.hver = p, p.shape, p.shape.version
				if ic.deep != nil {
					*ic.deep = protoIC{} // kept for reuse; drop its references
				}
				return p.slots[s], false, nil
			}
			if fillDeepIC(ic, o, k) {
				d := ic.deep
				h := d.protos[d.n-1]
				v := h.slots[d.slot]
				if v.kind == kindAccessor {
					g, isData := h.lazyGetter(int(d.slot), v)
					if isData {
						return h.slots[d.slot], false, nil
					}
					return vm.callGetterOrPush(o, g, ret, base, nextPC)
				}
				return v, false, nil
			}
			// not found: cache the absence
			if e, ok := polyResolve(o, k); ok && e.slot < 0 {
				ic.addPoly(e)
				return Undefined, false, nil
			}
		}
	}
	v, err := o.get(rt, k, o.Value())
	return v, false, err
}

// otherProto reports whether the monomorphic entry ic caches a lookup
// through a prototype other than o's.
func (ic *propIC) otherProto(o *Object) bool {
	var p *Object
	switch {
	case ic.holder == deepSentinel:
		if ic.deep == nil || ic.deep.n == 0 {
			return false
		}
		p = ic.deep.protos[0]
	case ic.holder != nil:
		p = ic.holder
	default:
		return false
	}
	return p != o.proto
}

// polyResolve computes a polymorphic cache entry for reading k (not an
// array index) from o (ordinary, o.ex == nil). It fails when an exotic
// object or array "length" is on the path or the path is too long.
func polyResolve(o *Object, k PropertyKey) (polyEntry, bool) {
	e := polyEntry{shape: o.shape, version: o.shape.version}
	if s := o.shape.lookup(k); s >= 0 {
		e.slot = int32(s)
		return e, true
	}
	isLength := k.sym == nil && k.name == "length"
	if o.class == classArray && isLength {
		return e, false
	}
	for p := o.proto; p != nil; p = p.proto {
		if e.chain.n == maxTransProtos || p.ex != nil || p.class == classArray && isLength {
			return e, false
		}
		d := &e.chain
		d.protos[d.n], d.shapes[d.n], d.vers[d.n] = p, p.shape, p.shape.version
		d.n++
		if s := p.shape.lookup(k); s >= 0 {
			e.slot = int32(s)
			return e, true
		}
	}
	e.slot = -1
	return e, true
}

func (ic *propIC) addPoly(e polyEntry) {
	pc := ic.poly
	if pc == nil {
		pc = new(polyIC)
		ic.poly = pc
	}
	i := pc.next % uint8(len(pc.e))
	pc.next = i + 1
	pc.e[i] = e
}

// holder validates e's prototype path for o (whose shape matches e) and
// returns the object holding the property (nil: o itself or absent).
func (e *polyEntry) holder(o *Object) (*Object, bool) {
	d := &e.chain
	p := o.proto
	var h *Object
	for i := 0; i < d.n; i++ {
		if p == nil || p != d.protos[i] || p.shape != d.shapes[i] || p.shape.version != d.vers[i] {
			return nil, false
		}
		h, p = p, p.proto
	}
	if e.slot < 0 {
		return nil, p == nil
	}
	return h, true
}

// polyValueOrPush reads slot of h (o itself when nil; absent when slot < 0),
// calling or inline-pushing a getter with receiver o.
func (vm *vm) polyValueOrPush(o, h *Object, slot int32, ret, base int, nextPC int32) (Value, bool, error) {
	if slot < 0 {
		return Undefined, false, nil
	}
	if h == nil {
		h = o
	}
	v := h.slots[slot]
	if v.kind == kindAccessor {
		g, isData := h.lazyGetter(int(slot), v)
		if isData {
			return h.slots[slot], false, nil
		}
		return vm.callGetterOrPush(o, g, ret, base, nextPC)
	}
	return v, false, nil
}

// callGetterOrPush invokes getter g (nil: undefined) with receiver o.
// The original %TypedArray%.prototype.length getter is inlined directly;
// when nextPC >= 0, a plain JS closure getter pushes its frame onto vm.frames
// without re-entering vm.run().
func (vm *vm) callGetterOrPush(o, g *Object, ret, base int, nextPC int32) (Value, bool, error) {
	if g == nil {
		return Undefined, false, nil
	}
	if g == vm.rt.taLengthGetter {
		if ta := taOf(o); ta != nil {
			return Int(ta.length()), false, nil
		}
	}
	if nextPC >= 0 {
		if pushed, err := vm.pushGetterFrame(o, g, ret, base, nextPC); pushed {
			return Value{}, true, err
		}
	}
	v, err := vm.rt.call(g, o.Value(), nil)
	return v, false, err
}

// pushGetterFrame pushes an inline VM frame for plain JS closure getter g
// invoked with object receiver o. On success it updates the caller's pc to
// nextPC, sets nf.ret = ret, and returns (true, nil). On setup failure it
// rolls back and returns (true, err). When g cannot be inlined it leaves all
// VM state untouched and returns (false, nil).
func (vm *vm) pushGetterFrame(o, g *Object, ret, base int, nextPC int32) (bool, error) {
	fd := g.fn
	if fd == nil || !fd.plain || fd.kind != fkClosure {
		return false, nil
	}
	rt := vm.rt
	if rt.callDepth >= rt.maxCallDepth || rt.interruptFlag.Load() != 0 {
		return false, nil
	}
	code := fd.code
	thisv := Value{kind: KindObject, ref: o}
	if code.ics != nil {
		lb := base + code.nparams
		newSP := lb + code.nlocals
		if newSP+code.maxStack <= len(vm.stack) && ret < len(vm.stack) {
			if base < newSP {
				clear(vm.stack[base:newSP])
			}
			rt.callDepth++
			vm.frames[len(vm.frames)-1].pc = nextPC
			nf := vm.pushFrame()
			*nf = frame{
				code:  code,
				fn:    g,
				env:   fd.env,
				this:  thisv,
				base:  int32(base),
				argc:  0,
				lb:    int32(lb),
				hbase: int32(len(vm.handlers)),
				ret:   int32(ret),
			}
			vm.sp = newSP
			return true, nil
		}
	}
	savedPC := vm.frames[len(vm.frames)-1].pc
	savedSP := vm.sp
	rt.callDepth++
	vm.frames[len(vm.frames)-1].pc = nextPC
	nf := vm.pushFrame()
	if err := vm.setupFrame(nf, g, code, base, 0, thisv, Undefined); err != nil {
		rt.callDepth--
		vm.popFrame()
		vm.frames[len(vm.frames)-1].pc = savedPC
		vm.sp = savedSP
		return true, err
	}
	nf.ret = int32(ret)
	nf.entry = false
	nf.construct = false
	return true, nil
}

// taPlainKey reports whether k can never be a CanonicalNumericIndexString
// (see taNumericIndex), so typed arrays treat it as an ordinary key.
func taPlainKey(k PropertyKey) bool {
	if k.sym != nil {
		return true
	}
	if k.name == "" {
		return false
	}
	c := k.name[0]
	return !(c >= '0' && c <= '9' || c == '-' || c == 'I' || c == 'N')
}

// fillDeepIC caches a property found on the prototype chain (beyond the
// depth-1 data case handled inline) when every object on the path is
// ordinary. It reports whether it populated ic.deep for this lookup.
func fillDeepIC(ic *propIC, o *Object, k PropertyKey) bool {
	var d protoIC // built here, copied into ic.deep (reused) on success
	for p := o.proto; p != nil; p = p.proto {
		if d.n == maxTransProtos || p.flags&ofExotic != 0 || p.class == classArray && k.sym == nil && k.name == "length" {
			return false
		}
		d.protos[d.n] = p
		d.shapes[d.n] = p.shape
		d.vers[d.n] = p.shape.version
		d.n++
		if s := p.shape.lookup(k); s >= 0 {
			d.slot = int32(s)
			if ic.deep == nil {
				ic.deep = new(protoIC)
			}
			*ic.deep = d
			ic.shape, ic.version, ic.holder = o.shape, o.shape.version, deepSentinel
			return true
		}
	}
	return false
}

func (vm *vm) getPrimitiveProp(v Value, k PropertyKey, ic *propIC) (Value, error) {
	rt := vm.rt
	var proto *Object
	switch v.kind {
	case KindString:
		if k.sym == nil && (k.name == "length" || maybeIndex(k.name)) {
			return rt.getV(v, k)
		}
		proto = rt.stringProto
	case KindNumber:
		proto = rt.numberProto
	}
	if proto != nil {
		// method of String.prototype / Number.prototype: cached by the
		// prototype's shape (ic.shape stays nil so object receivers never
		// hit this entry)
		if ic.holder == proto && ic.shape == nil && proto.shape == ic.hshape && proto.shape.version == ic.hver {
			return proto.slots[ic.slot], nil
		}
		if s := proto.shape.lookup(k); s >= 0 && proto.shape.props[s].flags&pAccessor == 0 {
			ic.shape, ic.version, ic.slot = nil, 0, int32(s)
			if ic.deep != nil {
				*ic.deep = protoIC{}
			}
			ic.holder, ic.hshape, ic.hver = proto, proto.shape, proto.shape.version
			return proto.slots[s], nil
		}
	}
	if v.IsNullish() {
		return Undefined, rt.typeError("Cannot read properties of %s (reading '%s')", rt.describeValue(v), k.String())
	}
	return rt.getV(v, k)
}

func (vm *vm) putPropSlow(o *Object, k PropertyKey, v Value, ic *propIC, strict bool) error {
	rt := vm.rt
	if o.flags&ofExotic == 0 {
		if t := ic.trans; t != nil && ic.holder == transSentinel && o.shape == ic.shape && o.flags&ofNonExtensible == 0 && t.chainValid(o) {
			o.shape = t.newShape
			if len(o.slots) == cap(o.slots) {
				rt.alloc(len(o.slots)*32 + 64)
			}
			o.slots = append(o.slots, v)
			return nil
		}
		if pc := ic.poly; pc != nil {
			for i := range pc.e {
				e := &pc.e[i]
				if e.shape != o.shape || e.version != o.shape.version {
					continue
				}
				if e.nshape == nil {
					o.slots[e.slot] = v
					return nil
				}
				if o.flags&ofNonExtensible == 0 && e.chain.exact(o) {
					o.shape = e.nshape
					if len(o.slots) == cap(o.slots) {
						rt.alloc(len(o.slots)*32 + 64)
					}
					o.slots = append(o.slots, v)
					return nil
				}
			}
			if k.sym == nil && !maybeIndex(k.name) && !(o.class == classArray && k.name == "length") {
				if slot, ok := vm.pcachePutSlot(o, k.name); ok {
					o.slots[slot] = v
					return nil
				}
			}
		}
		if s := o.shape.lookup(k); s >= 0 {
			if o.shape.props[s].flags&(pAccessor|pWritable) == pWritable {
				if ic.polyPut(o.shape) {
					// polymorphic site: keep the monomorphic entry; fill the
					// inline 2nd slot before spilling to ic.poly and pcache
					if ic.shape2 == nil {
						ic.shape2, ic.ver2, ic.slot2 = o.shape, o.shape.version, int32(s)
					} else if ic.shape2 == o.shape {
						ic.ver2, ic.slot2 = o.shape.version, int32(s)
					} else {
						ic.addPoly(polyEntry{shape: o.shape, version: o.shape.version, slot: int32(s)})
						if k.sym == nil && !maybeIndex(k.name) {
							vm.pcachePutOwn(o.shape, k.name, int32(s), true)
						}
					}
				} else {
					ic.shape, ic.version, ic.slot, ic.holder = o.shape, o.shape.version, int32(s), nil
				}
				o.slots[s] = v
				return nil
			}
		}
	}
	before := o.shape
	ok, err := o.set(rt, k, v, o.Value())
	if err != nil {
		return err
	}
	if ok && o.flags&ofExotic == 0 && !before.dict && o.shape != before {
		if ic.polyPut(before) {
			if t, ok := transFor(o, before, k); ok {
				e := polyEntry{shape: before, version: before.version, nshape: t.newShape}
				e.chain.n = t.nprotos
				e.chain.protos, e.chain.shapes, e.chain.vers = t.protos, t.pshapes, t.pvers
				ic.addPoly(e)
			}
		} else {
			fillTransIC(ic, o, before, k)
		}
	}
	if !ok && strict {
		return rt.setFailed(o, k)
	}
	return nil
}

func (vm *vm) putPrimitiveProp(ov Value, k PropertyKey, v Value, strict bool) error {
	rt := vm.rt
	if ov.IsNullish() {
		return rt.typeError("Cannot set properties of %s (setting '%s')", rt.describeValue(ov), k.String())
	}
	proto := rt.wrapPrimitive(ov)
	ok, err := proto.set(rt, k, v, ov)
	if err != nil {
		return err
	}
	if !ok && strict {
		return rt.typeError("Cannot create property '%s' on %s '%s'", k.String(), typeOf(ov).GoString(), rt.describeValue(ov))
	}
	return nil
}

// keyedIC is an inline cache for o[k] where k is a string value: element
// access sites have no cache of their own, so the VM keeps a small table
// of them keyed by the key string's identity. Obfuscated code reads most
// properties through keys kept in variables (o[k], k = decode("...")),
// which are the same string object on every evaluation.
type keyedIC struct {
	key *jsString
	ic  propIC
}

const keyedICs = 128

// keyedGet reads ov[kv] for an object or string ov and a string kv that is
// not an array index or "length" through the keyed caches; ok is false if
// it does not apply.
func (vm *vm) keyedGet(ov, kv Value) (v Value, ok bool, err error) {
	ks := kv.ref.(*jsString)
	name := ks.flat()
	if maybeIndex(name) || name == "length" {
		return Value{}, false, nil
	}
	t := vm.kics
	if t == nil {
		t = new([keyedICs]keyedIC)
		vm.kics = t
	}
	e := &t[(uintptr(unsafe.Pointer(ks))>>4)&(keyedICs-1)]
	if e.key != ks {
		*e = keyedIC{key: ks}
	}
	k := PropertyKey{name: name}
	if ov.kind == KindObject {
		o := ov.ref.(*Object)
		if v, ok := icGet(o, &e.ic); ok {
			return v, true, nil
		}
		v, err = vm.getPropSlow(o, k, &e.ic)
		return v, true, err
	}
	v, err = vm.getPrimitiveProp(ov, k, &e.ic)
	return v, true, err
}

func (vm *vm) getElem(ov, kv Value) (Value, error) {
	rt := vm.rt
	if kv.kind == KindString && (ov.kind == KindObject || ov.kind == KindString) {
		if v, ok, err := vm.keyedGet(ov, kv); ok {
			return v, err
		}
	}
	if ov.kind == KindString && kv.kind == KindNumber {
		s := ov.str()
		if i := int(kv.num); float64(i) == kv.num && i >= 0 && i < s.n {
			return strVal(unitString(s.At(i))), nil
		}
	}
	if ov.kind == KindObject && kv.kind == KindNumber {
		o := ov.obj()
		if o.class == classTypedArray {
			if ta, ok := o.internal.(*typedArray); ok {
				if i := int(kv.num); float64(i) == kv.num && i >= 0 && i < ta.length() {
					return ta.get(i), nil
				}
			}
		} else if o.class == classArray && o.flags&ofExotic == 0 && o.proto == rt.arrayProto && rt.noIndexedProto && o.shape.idxKeys == 0 {
			if i := int(kv.num); float64(i) == kv.num && i >= 0 && uint64(i) < 4294967295 {
				if i < len(o.elems) && o.elems[i].kind != kindEmpty {
					return o.elems[i], nil
				}
				return Undefined, nil
			}
		}
	}
	if ov.IsNullish() {
		k, _ := rt.toPropertyKey(kv)
		return Undefined, rt.typeError("Cannot read properties of %s (reading '%s')", rt.describeValue(ov), k.String())
	}
	k, err := rt.toPropertyKey(kv)
	if err != nil {
		return Undefined, err
	}
	if ov.kind == KindObject {
		return ov.obj().get(rt, k, ov)
	}
	return rt.getV(ov, k)
}

func (vm *vm) protoHasIndexed(o *Object) bool {
	if o.proto == vm.rt.arrayProto && vm.rt.noIndexedProto {
		return false
	}
	for p := o.proto; p != nil; p = p.proto {
		if p.flags&ofExotic != 0 || len(p.elems) > 0 || p.shape.idxKeys > 0 {
			return true
		}
	}
	return false
}

func (vm *vm) putElem(ov, kv, v Value, strict bool) error {
	rt := vm.rt
	if ov.kind == KindObject && kv.kind == KindNumber {
		o := ov.obj()
		if o.class == classTypedArray {
			if ta, ok := o.internal.(*typedArray); ok {
				if i := int(kv.num); float64(i) == kv.num && i >= 0 {
					// TypedArraySetElement: convert first (user code may
					// resize the buffer), then check the index (putNumeric)
					return ta.set(rt, i, v)
				}
			}
		} else if o.class == classArray && o.flags&(ofExotic|ofNoElems|ofNonExtensible|ofProtoWatched) == 0 && o.proto == rt.arrayProto && rt.noIndexedProto && o.shape.idxKeys == 0 {
			if i := int(kv.num); float64(i) == kv.num && i >= 0 && i < maxDenseElems {
				u := uint32(i)
				if (u < o.alen || o.flags&ofLengthRO == 0) && o.elemsOK(u) {
					if err := rt.setElem(o, u, v); err != nil {
						return err
					}
					if u >= o.alen {
						o.alen = u + 1
					}
					return nil
				}
			}
		}
	}
	if ov.IsNullish() {
		k, _ := rt.toPropertyKey(kv)
		return rt.typeError("Cannot set properties of %s (setting '%s')", rt.describeValue(ov), k.String())
	}
	k, err := rt.toPropertyKey(kv)
	if err != nil {
		return err
	}
	if ov.kind != KindObject {
		return vm.putPrimitiveProp(ov, k, v, strict)
	}
	ov.obj().noteKeyedAdd(k)
	ok, err := ov.obj().set(rt, k, v, ov)
	if err != nil {
		return err
	}
	if !ok && strict {
		return rt.setFailed(ov.obj(), k)
	}
	return nil
}

func (vm *vm) deleteProp(ov, kv Value, strict bool) (bool, error) {
	rt := vm.rt
	if ov.IsNullish() {
		return false, rt.typeError("Cannot convert undefined or null to object")
	}
	k, err := rt.toPropertyKey(kv)
	if err != nil {
		return false, err
	}
	o, err := rt.ToObject(ov)
	if err != nil {
		return false, err
	}
	ok, err := o.deleteProp(rt, k)
	if err != nil {
		return false, err
	}
	if !ok && strict {
		return false, rt.typeError("Cannot delete property '%s' of %s", k.String(), rt.describeValue(ov))
	}
	return ok, nil
}

// ---- super ----

func (vm *vm) superBase(f *frame) (*Object, error) {
	af := activeFunc(f)
	if af == nil || af.fn == nil || af.fn.home == nil {
		return nil, vm.rt.newError(SyntaxErrorKind, "'super' keyword unexpected here")
	}
	return af.fn.home.getPrototypeOf(vm.rt)
}

func (vm *vm) getSuper(f *frame, this, kv Value) (Value, error) {
	rt := vm.rt
	if this.kind == kindEmpty {
		return Undefined, vm.tdzError("this")
	}
	base, err := vm.superBase(f)
	if err != nil {
		return Undefined, err
	}
	k, err := rt.toPropertyKey(kv)
	if err != nil {
		return Undefined, err
	}
	if base == nil {
		return Undefined, rt.typeError("Cannot read properties of null (reading '%s')", k.String())
	}
	return base.get(rt, k, this)
}

func (vm *vm) putSuper(f *frame, this, kv, v Value) error {
	rt := vm.rt
	if this.kind == kindEmpty {
		return vm.tdzError("this")
	}
	base, err := vm.superBase(f)
	if err != nil {
		return err
	}
	k, err := rt.toPropertyKey(kv)
	if err != nil {
		return err
	}
	if base == nil {
		return rt.typeError("Cannot set properties of null")
	}
	ok, err := base.set(rt, k, v, this)
	if err != nil {
		return err
	}
	if !ok {
		if this.kind == KindObject {
			return rt.setFailed(this.obj(), k)
		}
		return rt.setFailed(base, k)
	}
	return nil
}

func (vm *vm) superCall(f *frame, nt Value, args []Value) (Value, error) {
	rt := vm.rt
	af := activeFunc(f)
	if af == nil {
		return Undefined, rt.newError(SyntaxErrorKind, "'super' keyword unexpected here")
	}
	sc, err := af.getPrototypeOf(rt)
	if err != nil {
		return Undefined, err
	}
	if sc == nil || !sc.isConstructor() {
		return Undefined, rt.notSuperConstructor(sc, af)
	}
	var ntObj *Object
	if nt.kind == KindObject {
		ntObj = nt.obj()
	}
	return rt.construct(sc, args, ntObj)
}

// ---- private members ----

func (vm *vm) privError(pn *privateName, verb string) error {
	return vm.rt.typeError("Cannot %s private member %s from an object whose class did not declare it", verb, pn.desc)
}

func (vm *vm) getPrivate(ov Value, pn *privateName) (Value, error) {
	if ov.kind != KindObject {
		return Undefined, vm.privError(pn, "read")
	}
	o := ov.obj()
	i := o.findPriv(pn)
	if i < 0 {
		return Undefined, vm.privError(pn, "read")
	}
	e := &o.x.priv[i]
	switch e.kind {
	case 2:
		if e.get == nil {
			return Undefined, vm.rt.typeError("'%s' was defined without a getter", pn.desc)
		}
		return vm.rt.call(e.get, ov, nil)
	}
	return e.value, nil
}

func (vm *vm) putPrivate(ov Value, pn *privateName, v Value) error {
	if ov.kind != KindObject {
		return vm.privError(pn, "write")
	}
	o := ov.obj()
	i := o.findPriv(pn)
	if i < 0 {
		return vm.privError(pn, "write")
	}
	e := &o.x.priv[i]
	switch e.kind {
	case 0:
		e.value = v
		return nil
	case 1:
		return vm.rt.typeError("Private method '%s' is not writable", pn.desc)
	default:
		if e.set == nil {
			return vm.rt.typeError("'%s' was defined without a setter", pn.desc)
		}
		_, err := vm.rt.call(e.set, ov, []Value{v})
		return err
	}
}

func (vm *vm) defPrivate(ov Value, pn *privateName, v Value) error {
	o := ov.obj()
	if o.findPriv(pn) >= 0 {
		return vm.rt.typeError("Cannot initialize %s twice on the same object", pn.desc)
	}
	o.ext().priv = append(o.ext().priv, privEntry{name: pn, value: v})
	return nil
}

func (vm *vm) addPrivMethod(ov Value, pn *privateName, fn *Object, kind int32) error {
	o := ov.obj()
	i := o.findPriv(pn)
	switch kind {
	case 1:
		if i >= 0 {
			return vm.rt.typeError("Cannot initialize private methods of class twice on the same object")
		}
		o.ext().priv = append(o.ext().priv, privEntry{name: pn, value: fn.Value(), kind: 1})
	default:
		if i < 0 {
			o.ext().priv = append(o.ext().priv, privEntry{name: pn, kind: 2})
			i = len(o.x.priv) - 1
		} else if o.x.priv[i].kind != 2 {
			return vm.rt.typeError("Cannot initialize private methods of class twice on the same object")
		}
		if kind == 2 {
			if o.x.priv[i].get != nil {
				return vm.rt.typeError("Cannot initialize private methods of class twice on the same object")
			}
			o.x.priv[i].get = fn
		} else {
			if o.x.priv[i].set != nil {
				return vm.rt.typeError("Cannot initialize private methods of class twice on the same object")
			}
			o.x.priv[i].set = fn
		}
	}
	return nil
}

// ---- literals / classes ----

func (rt *Runtime) isPlainArray(o *Object) bool {
	if o.class != classArray || o.ex != nil || o.proto != rt.arrayProto || o.flags&ofNoElems != 0 {
		return false
	}
	if o.shape.lookup(SymKey(SymIterator)) >= 0 {
		return false
	}
	return rt.arrayIterIntact()
}

func (rt *Runtime) arrayIterIntact() bool {
	ap, ip := rt.arrayProto, rt.arrayIteratorProto
	c := &rt.aiCache
	if ap.ex != nil || ip.ex != nil {
		return false
	}
	if c.ap != ap.shape || c.apVer != ap.shape.version || c.ip != ip.shape || c.ipVer != ip.shape.version {
		// (shape and version pin the slot indexes; the slot values are
		// checked every time: assignments do not change the shape)
		s1 := ap.shape.lookup(SymKey(SymIterator))
		s2 := ip.shape.lookup(wkey("next"))
		if s1 < 0 || s2 < 0 || ap.shape.props[s1].flags&pAccessor != 0 || ip.shape.props[s2].flags&pAccessor != 0 {
			return false
		}
		c.ap, c.apVer, c.ip, c.ipVer, c.apSlot, c.ipSlot = ap.shape, ap.shape.version, ip.shape, ip.shape.version, int32(s1), int32(s2)
	}
	return ap.slots[c.apSlot].ref == any(rt.arrayProtoValues) && ip.slots[c.ipSlot].ref == any(rt.arrayIterNext)
}

// arrayIterCache remembers where Array.prototype[Symbol.iterator] and
// %ArrayIteratorPrototype%.next live (see arrayIterIntact).
type arrayIterCache struct {
	ap     *Shape
	apVer  uint32
	ip     *Shape
	ipVer  uint32
	apSlot int32
	ipSlot int32
	// shapes (and versions) of the prototype chain of an array iterator
	// known to lack "return" (see arrayIterNoReturn)
	ret [3]struct {
		s *Shape
		v uint32
	}
}

// arrayIterNoReturn reports whether closing the array iterator o is a no-op:
// it has no own properties and its prototype chain is exactly three
// ordinary objects (%ArrayIteratorPrototype%, %IteratorPrototype%,
// Object.prototype, or whatever replaced them) none of which has "return".
func (rt *Runtime) arrayIterNoReturn(o *Object) bool {
	if o.ex != nil || o.shape != rt.emptyShape {
		return false
	}
	return rt.arrayIterProtoNoReturn(o.proto)
}

// arrayIterProtoNoReturn is arrayIterNoReturn for an iterator without own
// properties whose prototype is p.
func (rt *Runtime) arrayIterProtoNoReturn(p *Object) bool {
	c := &rt.aiCache
	for i := range c.ret {
		if p == nil || p.ex != nil {
			return false
		}
		if e := &c.ret[i]; e.s != p.shape || e.v != p.shape.version {
			if p.shape.lookup(wkey("return")) >= 0 {
				return false
			}
			e.s, e.v = p.shape, p.shape.version
		}
		p = p.proto
	}
	return p == nil
}

func (vm *vm) spreadInto(a *Object, v Value, code *FuncCode, pc int) error {
	rt := vm.rt
	if v.kind == KindObject {
		src := v.obj()
		if rt.isPlainArray(src) && src.shape.idxKeys == 0 {
			// (the length is re-read every iteration: a getter reached
			// through a hole may shrink or grow the source)
			if int64(len(a.elems))+int64(src.alen) > maxDenseElems {
				return rt.rangeError("Invalid array length")
			}
			charged := int(src.alen)
			if err := rt.chargeMem(charged * 32); err != nil {
				return err
			}
			for i := 0; i < int(src.alen); i++ {
				if err := rt.tick(int64(i)); err != nil {
					return err
				}
				if i >= charged && (i-charged)&1023 == 0 {
					// grown by a getter
					if err := rt.chargeMem(1024 * 32); err != nil {
						return err
					}
				}
				if len(a.elems) >= maxDenseElems {
					return rt.rangeError("Invalid array length")
				}
				if i < len(src.elems) && src.elems[i].kind != kindEmpty {
					a.elems = append(a.elems, src.elems[i])
				} else {
					ev, err := src.get(rt, idxKey(uint32(i)), v)
					if err != nil {
						return err
					}
					a.elems = append(a.elems, ev)
				}
				a.alen = uint32(len(a.elems))
			}
			return nil
		}
	}
	return vm.iterateAt(code, pc, v, func(x Value) error {
		if len(a.elems) >= maxDenseElems {
			return rt.rangeError("Invalid array length")
		}
		if len(a.elems)&1023 == 1023 {
			if err := rt.chargeMem(1024 * 32); err != nil {
				return err
			}
		}
		a.elems = append(a.elems, x)
		a.alen++
		return nil
	})
}

func (vm *vm) defineMethod(o *Object, kv Value, fn *Object, kind, flags int32) error {
	rt := vm.rt
	k, err := rt.toPropertyKey(kv)
	if err != nil {
		return err
	}
	fn.fn.home = o
	enum := flags&1 != 0
	switch kind {
	case dmMethod:
		rt.setFunctionName(fn, k, "")
		return rt.definePropertyOrThrow(o, k, dataDesc(fn.Value(), true, enum, true))
	case dmGetter:
		rt.setFunctionName(fn, k, "get")
		return rt.definePropertyOrThrow(o, k, PropertyDescriptor{Get: fn.Value(), HasGet: true, Enumerable: enum, HasEnumerable: true, Configurable: true, HasConfigurable: true})
	default:
		rt.setFunctionName(fn, k, "set")
		return rt.definePropertyOrThrow(o, k, PropertyDescriptor{Set: fn.Value(), HasSet: true, Enumerable: enum, HasEnumerable: true, Configurable: true, HasConfigurable: true})
	}
}

// copyDataProperties implements CopyDataProperties.
func (rt *Runtime) copyDataProperties(target *Object, src Value, excl []PropertyKey) error {
	if src.IsNullish() {
		return nil
	}
	from, err := rt.ToObject(src)
	if err != nil {
		return err
	}
	if from != target && from.ex == nil && len(from.elems) == 0 && from.shape.idxKeys == 0 && target.ex == nil {
		if done, err := rt.copyDataFast(target, from, excl); done {
			return err
		}
	}
	keys, err := from.ownKeys(rt)
	if err != nil {
		return err
	}
outer:
	for i, k := range keys {
		if err := rt.tick(int64(i)); err != nil {
			return err
		}
		for _, e := range excl {
			if e == k {
				continue outer
			}
		}
		d, ok, err := from.getOwnProperty(rt, k)
		if err != nil {
			return err
		}
		if !ok || !d.Enumerable {
			continue
		}
		v, err := from.get(rt, k, from.Value())
		if err != nil {
			return err
		}
		if _, err := rt.createDataProperty(target, k, v); err != nil {
			return err
		}
	}
	return nil
}

// copyDataFast is CopyDataProperties from an ordinary object without
// index keys whose enumerable own properties are all data properties: no
// script runs, so the values can be read from the slots in OwnPropertyKeys
// order (strings, then symbols, each in property order). It reports false
// (having done nothing) when an enumerable accessor is present.
func (rt *Runtime) copyDataFast(target, from *Object, excl []PropertyKey) (bool, error) {
	sh := from.shape
	nsym := 0
	for i := range sh.props {
		p := &sh.props[i]
		if p.flags&(pEnumerable|pDeleted) != pEnumerable {
			continue
		}
		if p.flags&pAccessor != 0 {
			return false, nil
		}
		if p.key.sym != nil {
			nsym++
		}
	}
	for pass := 0; pass < 2; pass++ {
		if pass == 1 && nsym == 0 {
			break
		}
	outer:
		for i := 0; i < len(sh.props); i++ {
			p := sh.props[i]
			if p.flags&(pEnumerable|pDeleted) != pEnumerable || (p.key.sym != nil) != (pass == 1) {
				continue
			}
			for _, e := range excl {
				if e == p.key {
					continue outer
				}
			}
			if err := rt.tick(int64(i)); err != nil {
				return true, err
			}
			if _, err := rt.ordinaryAddData(target, p.key, from.slots[i]); err != nil {
				return true, err
			}
		}
	}
	return true, nil
}

func (rt *Runtime) templateObject(site *templateSite) *Object {
	if site.obj != nil {
		return site.obj
	}
	raw := rt.NewArray(site.raw...)
	cooked := rt.NewArray(site.cooked...)
	rt.setIntegrity(raw, true)
	cooked.setOwn(wkey("raw"), raw.Value(), 0)
	rt.setIntegrity(cooked, true)
	site.obj = cooked
	return cooked
}

func (vm *vm) createClass(f *frame, ctorCode *FuncCode, flags int32) error {
	rt := vm.rt
	env, fn := f.env, f.fn
	protoParent := rt.objectProto
	ctorParent := rt.functionProto
	if flags&1 == 0 {
		h := vm.pop()
		if h.kind == KindNull {
			protoParent = nil
		} else {
			if h.kind != KindObject || !h.obj().isConstructor() {
				return rt.typeError("Class extends value %s is not a constructor or null", rt.describeValue(h))
			}
			pp, err := h.obj().get(rt, wkey("prototype"), h)
			if err != nil {
				return err
			}
			switch pp.kind {
			case KindObject:
				protoParent = pp.obj()
			case KindNull:
				protoParent = nil
			default:
				return rt.typeError("Class extends value does not have valid prototype property %s", rt.describeValue(pp))
			}
			ctorParent = h.obj()
		}
	}
	proto := rt.newObjectProto(protoParent)
	ctor := rt.makeClosure(ctorCode, env, fn)
	ctor.proto = ctorParent
	ctor.fn.home = proto
	ctor.setOwn(wkey("prototype"), proto.Value(), 0)
	proto.setOwn(wkey("constructor"), ctor.Value(), pWritable|pConfigurable)
	vm.push(ctor.Value())
	vm.push(proto.Value())
	return nil
}

// createArguments builds an (unmapped) arguments object for the frame.
func (vm *vm) createArguments(f *frame) *Object {
	if f.argsObj != nil {
		return f.argsObj
	}
	rt := vm.rt
	base, argc := int(f.base), int(f.argc)
	elems := append([]Value(nil), vm.stack[base:base+argc]...)
	rt.alloc(allocObject)
	o := newObjectSlots(rt.emptyShape, rt.objectProto, 3) // length, @@iterator, callee
	o.class, o.elems = classArguments, elems
	o.addSlot(wkey("length"), pWritable|pConfigurable, Int(argc))
	o.addSlot(SymKey(SymIterator), pWritable|pConfigurable, rt.arrayProtoValues.Value())
	if f.code.strict || !f.code.simpleParams {
		o.addSlot(wkey("callee"), pAccessor, Value{kind: kindAccessor, ref: &accessor{get: rt.throwTypeErrorFn, set: rt.throwTypeErrorFn}})
	} else if f.fn != nil {
		o.addSlot(wkey("callee"), pWritable|pConfigurable, f.fn.Value())
	}
	if am := f.code.argMap; am != nil && anyMapped(am[:min(argc, len(am))]) {
		// (with no argument mapped to a parameter, a mapped arguments
		// object behaves as an unmapped one)
		n := min(argc, len(am))
		x := &argsExoticInline{argsExotic: argsExotic{env: f.env}}
		m := x.a[:0]
		if n > len(x.a) {
			m = make([]int32, 0, n)
		}
		x.mapped = append(m, am[:n]...)
		o.setExotic(&x.argsExotic)
	}
	f.argsObj = o
	return o
}

func anyMapped(m []int32) bool {
	for _, s := range m {
		if s >= 0 {
			return true
		}
	}
	return false
}

// ---- eval ----

func (vm *vm) directEval(f *frame, args []Value, inParams bool) (Value, error) {
	rt := vm.rt
	if len(args) == 0 {
		return Undefined, nil
	}
	arg0 := args[0]
	var src string
	if arg0.kind == KindString {
		s := arg0.str()
		if s.nb >= 1<<16 {
			if err := rt.chargeMem(s.nb); err != nil {
				return Undefined, err
			}
		}
		src = s.flat()
	} else if s, ok := rt.codeForEval(arg0); ok {
		src = s // HostGetCodeForEval: a code-like object (TrustedScript)
		f = &vm.frames[len(vm.frames)-1]
	} else {
		return arg0, nil
	}
	ctx := &evalContext{strict: f.code.strict, direct: true}
	if inParams {
		ctx.paramNames = f.code.paramNames
	}
	af := activeFunc(f)
	if af != nil && af.fn != nil && af.fn.code != nil {
		ctx.inFunction = true
		ctx.inMethod = af.fn.home != nil
		ctx.inDerivedCtor = af.fn.code.isDerived
		ctx.inFieldInit = af.fn.code.kind == syntax.FuncClassFieldInit
	} else if f.code.isEval && f.newTarget.kind == KindObject {
		ctx.inFunction = true
	}
	for e := f.env; e != nil; e = e.parent {
		if e.desc != nil {
			for _, n := range e.desc.names {
				if len(n) > 1 && n[0] == '#' {
					if ctx.privateNames == nil {
						ctx.privateNames = map[string]bool{}
					}
					ctx.privateNames[n[1:]] = true
				}
			}
		}
	}
	code, err := rt.compileEval(src, arg0, ctx)
	if err != nil {
		return Undefined, err
	}
	// compileEval may invoke a host Trusted Types hook that runs JS and grows vm.frames.
	f = &vm.frames[len(vm.frames)-1]
	this, nt := f.this, f.newTarget
	if f.code.isArrow {
		// arrows have no own this/new.target: use the captured bindings
		if v, ok := envLookup(f.env, "this"); ok {
			this = v
		}
		if v, ok := envLookup(f.env, "new.target"); ok {
			nt = v
		}
	}
	return vm.runCode(code, f.env, this, f.fn, nt)
}

// ---- arithmetic slow paths ----

func (rt *Runtime) addSlow(a, b Value) (Value, error) {
	lp, err := rt.toPrimitive(a, "default")
	if err != nil {
		return Undefined, err
	}
	rp, err := rt.toPrimitive(b, "default")
	if err != nil {
		return Undefined, err
	}
	if lp.kind == KindString || rp.kind == KindString {
		ls, err := rt.toString(lp)
		if err != nil {
			return Undefined, err
		}
		rs, err := rt.toString(rp)
		if err != nil {
			return Undefined, err
		}
		if ls.n+rs.n > MaxStringLength {
			return Undefined, rt.rangeError("Invalid string length")
		}
		rt.alloc(allocRope)
		return strVal(concatStrings(ls, rs)), nil
	}
	ln, err := rt.toNumeric(lp)
	if err != nil {
		return Undefined, err
	}
	rn, err := rt.toNumeric(rp)
	if err != nil {
		return Undefined, err
	}
	if ln.kind == KindNumber && rn.kind == KindNumber {
		return Number(ln.num + rn.num), nil
	}
	if ln.kind == KindBigInt && rn.kind == KindBigInt {
		return rt.bigResult(new(big.Int).Add(ln.big(), rn.big()))
	}
	return Undefined, rt.typeError("Cannot mix BigInt and other types, use explicit conversions")
}

func (rt *Runtime) arith(op int32, a, b Value) (Value, error) {
	ln, err := rt.toNumeric(a)
	if err != nil {
		return Undefined, err
	}
	rn, err := rt.toNumeric(b)
	if err != nil {
		return Undefined, err
	}
	if ln.kind == KindNumber && rn.kind == KindNumber {
		return Number(numBinop(op, ln.num, rn.num)), nil
	}
	if ln.kind == KindBigInt && rn.kind == KindBigInt {
		return rt.bigBinop(op, ln.big(), rn.big())
	}
	return Undefined, rt.typeError("Cannot mix BigInt and other types, use explicit conversions")
}

func (rt *Runtime) unaryArith(op int32, a Value) (Value, error) {
	n, err := rt.toNumeric(a)
	if err != nil {
		return Undefined, err
	}
	if n.kind == KindNumber {
		switch op {
		case opNeg:
			return Number(-n.num), nil
		case opBitNot:
			return Number(float64(^toInt32(n.num))), nil
		case opInc:
			return Number(n.num + 1), nil
		case opDec:
			return Number(n.num - 1), nil
		}
	}
	b := n.big()
	switch op {
	case opNeg:
		return rt.bigResult(new(big.Int).Neg(b))
	case opBitNot:
		return rt.bigResult(new(big.Int).Not(b))
	case opInc:
		return rt.bigResult(new(big.Int).Add(b, big.NewInt(1)))
	case opDec:
		return rt.bigResult(new(big.Int).Sub(b, big.NewInt(1)))
	}
	return Undefined, nil
}

// maxBigIntBits bounds the magnitude of BigInt values. Every operation
// that can grow a BigInt checks it, so the cost of any single BigInt
// operation (including decimal conversion) stays small.
const maxBigIntBits = 1 << 20

// bigDigitsFit reports whether n significant digits in the given base are
// guaranteed to stay within maxBigIntBits.
func bigDigitsFit(n int, base int) bool {
	switch base {
	case 2:
		return n <= maxBigIntBits
	case 8:
		return n <= maxBigIntBits/3
	case 16:
		return n <= maxBigIntBits/4
	}
	return n <= maxBigIntBits*301/1000 // log10(2) = 0.30103
}

// bigResult enforces maxBigIntBits and accounts memory for a newly created BigInt.
func (rt *Runtime) bigResult(r *big.Int) (Value, error) {
	bits := r.BitLen()
	if bits > maxBigIntBits {
		return Undefined, rt.rangeError("Maximum BigInt size exceeded")
	}
	sz := 32 + bits/8
	if sz >= 4096 {
		if err := rt.chargeMem(sz); err != nil {
			return Undefined, err
		}
	} else {
		rt.alloc(sz)
	}
	return bigVal(r), nil
}

func (rt *Runtime) bigBinop(op int32, a, b *big.Int) (Value, error) {
	r := new(big.Int)
	switch op {
	case opSub:
		r.Sub(a, b)
	case opMul:
		if a.BitLen()+b.BitLen() > maxBigIntBits {
			return Undefined, rt.rangeError("Maximum BigInt size exceeded")
		}
		r.Mul(a, b)
	case opDiv:
		if b.Sign() == 0 {
			return Undefined, rt.rangeError("Division by zero")
		}
		r.Quo(a, b)
	case opMod:
		if b.Sign() == 0 {
			return Undefined, rt.rangeError("Division by zero")
		}
		r.Rem(a, b)
	case opExp:
		if b.Sign() < 0 {
			return Undefined, rt.rangeError("Exponent must be non-negative")
		}
		if a.BitLen() <= 1 {
			// 0, 1, -1
			if a.Sign() == 0 {
				if b.Sign() == 0 {
					return rt.bigResult(big.NewInt(1))
				}
				return rt.bigResult(r)
			}
			if a.Sign() > 0 || b.Bit(0) == 0 {
				return rt.bigResult(big.NewInt(1))
			}
			return rt.bigResult(big.NewInt(-1))
		}
		// Avoid signed int64 overflow from BitLen * b.Int64().
		if !b.IsInt64() || b.Int64() > maxBigIntBits/int64(a.BitLen()) {
			return Undefined, rt.rangeError("Maximum BigInt size exceeded")
		}
		r.Exp(a, b, nil)
	case opBitAnd:
		r.And(a, b)
	case opBitOr:
		r.Or(a, b)
	case opBitXor:
		r.Xor(a, b)
	case opShl, opSar:
		if !b.IsInt64() || b.Int64() > maxBigIntBits || b.Int64() < -maxBigIntBits {
			// a huge count: 0n stays 0n and a right shift gives 0n or -1n;
			// only a left shift of a non-zero value is too big
			right := (op == opSar) == (b.Sign() > 0)
			switch {
			case a.Sign() == 0:
				return bigVal(r), nil
			case right && a.Sign() < 0:
				return bigVal(r.SetInt64(-1)), nil
			case right:
				return bigVal(r), nil
			}
			return Undefined, rt.rangeError("Maximum BigInt size exceeded")
		}
		s := b.Int64()
		if op == opSar {
			s = -s
		}
		if s >= 0 {
			// bound the result, not just the shift count: repeated shifts
			// would otherwise grow a value without limit
			if a.Sign() != 0 && int64(a.BitLen())+s > maxBigIntBits {
				return Undefined, rt.rangeError("Maximum BigInt size exceeded")
			}
			r.Lsh(a, uint(s))
		} else {
			r.Rsh(a, uint(-s))
		}
	case opShr:
		return Undefined, rt.typeError("BigInts have no unsigned right shift, use >> instead")
	}
	return rt.bigResult(r)
}

func (rt *Runtime) compare(op int32, a, b Value) (bool, error) {
	switch op {
	case opLt:
		r, undef, err := rt.lessThan(a, b, true)
		return r && !undef, err
	case opGt:
		r, undef, err := rt.lessThan(b, a, false)
		return r && !undef, err
	case opLe:
		r, undef, err := rt.lessThan(b, a, false)
		return !r && !undef, err
	default:
		r, undef, err := rt.lessThan(a, b, true)
		return !r && !undef, err
	}
}

// ---- iteration ----

type arrayIter struct {
	obj  *Object // nil when exhausted
	ta   *typedArray
	idx  int64
	kind int // 0 values, 1 keys, 2 entries
}

func (vm *vm) getIterator(v Value, async bool) (Value, Value, error) {
	return vm.getIteratorAt(v, async, nil, 0)
}

// getIteratorAt is getIterator for the instruction at pc of code, whose
// recorded source text (if any) names the value that is not iterable.
func (vm *vm) getIteratorAt(v Value, async bool, code *FuncCode, pc int) (Value, Value, error) {
	rt := vm.rt
	if async {
		m, err := rt.getMethod(v, SymKey(SymAsyncIterator))
		if err != nil {
			return Undefined, Undefined, err
		}
		if m == nil {
			it, next, err := vm.getIteratorAt(v, false, code, pc)
			if err != nil {
				return Undefined, Undefined, err
			}
			ai := rt.createAsyncFromSyncIterator(it, next)
			n, err := ai.getV(rt, wkey("next"))
			return ai.Value(), n, err
		}
		it, err := rt.call(m, v, nil)
		if err != nil {
			return Undefined, Undefined, err
		}
		if it.kind != KindObject {
			return Undefined, Undefined, rt.typeError("Result of the Symbol.asyncIterator method is not an object")
		}
		next, err := it.obj().getV(rt, wkey("next"))
		return it, next, err
	}
	if v.kind == KindObject && rt.isPlainArray(v.obj()) {
		it := rt.newArrayIterator(v.obj(), 0)
		return it.Value(), rt.arrayIterNext.Value(), nil
	}
	if v.IsNullish() {
		return Undefined, Undefined, vm.notIterableAt(code, pc, v, async)
	}
	var mv Value
	var err error
	if v.kind == KindObject {
		mv, err = v.obj().get(rt, SymKey(SymIterator), v)
	} else {
		mv, err = rt.getV(v, SymKey(SymIterator))
	}
	if err != nil {
		return Undefined, Undefined, err
	}
	if !mv.IsCallable() {
		return Undefined, Undefined, vm.notIterableAt(code, pc, v, async)
	}
	m := mv.obj()
	it, err := rt.call(m, v, nil)
	if err != nil {
		return Undefined, Undefined, err
	}
	if it.kind != KindObject {
		return Undefined, Undefined, rt.typeError("Result of the Symbol.iterator method is not an object")
	}
	next, err := it.obj().getV(rt, wkey("next"))
	return it, next, err
}

// iterStepValues performs one step; returns (value, done).
func (rt *Runtime) iterStepValues(it, next Value) (Value, bool, error) {
	if next.kind == KindObject && next.obj() == rt.arrayIterNext && it.kind == KindObject {
		if ai, ok := it.obj().internal.(*arrayIter); ok {
			v, done, err := rt.arrayIterStep(ai)
			return v, done, err
		}
	}
	if next.kind == KindObject && next.obj() == rt.genNext && it.kind == KindObject && it.obj().class == classGenerator {
		if g, ok := it.obj().internal.(*generator); ok {
			return rt.generatorStep(g)
		}
	}
	if next.kind == KindObject && it.kind == KindObject {
		if ni, ok := it.obj().internal.(*nativeIter); ok && it.obj().proto != nil && rt.nativeIterNexts[next.obj()] {
			if ni.next == nil {
				return Undefined, true, nil
			}
			v, done, err := ni.next()
			if err != nil {
				return Undefined, true, err
			}
			if done {
				ni.next = nil
				return Undefined, true, nil
			}
			return v, false, nil
		}
	}
	res, err := rt.callValue(next, it, nil)
	if err != nil {
		return Undefined, true, err
	}
	return rt.iterResultValues(res)
}

// iterResultValues performs IteratorComplete and IteratorValue on an
// iterator result.
func (rt *Runtime) iterResultValues(res Value) (Value, bool, error) {
	if res.kind != KindObject {
		return Undefined, true, rt.typeError("Iterator result %s is not an object", rt.describeValue(res))
	}
	dv, err := res.obj().getV(rt, wkey("done"))
	if err != nil {
		return Undefined, true, err
	}
	if toBoolean(dv) {
		return Undefined, true, nil
	}
	v, err := res.obj().getV(rt, wkey("value"))
	if err != nil {
		return Undefined, true, err
	}
	return v, false, nil
}

// virtIterTag marks a virtual array iterator. opGetIteratorV (for-of and
// array destructuring) over a plain array whose iteration protocol is
// intact (isPlainArray) leaves the array itself in iterator slot r and
// Value{kind: kindInternal, num: next index, ref: virtIterTag} in slot
// r+1 instead of allocating an %ArrayIterator%: the iterator object is
// never visible to script there, and the steps are the same as
// %ArrayIteratorPrototype%.next's (arrayIterStep), whose original was
// captured when the protocol was checked, as GetIterator does. Only
// iterStep and iterClose (and destructStep/destructRest through them) read
// these slots; closing materializes an iterator when a "return" method has
// been added to its prototype chain.
var virtIterTag = &struct{ _ byte }{}

func isVirtIter(next Value) bool { return next.kind == kindInternal && next.ref == any(virtIterTag) }

func (vm *vm) iterStep(r int) (Value, bool, error) {
	var v Value
	var done bool
	var err error
	if n := &vm.stack[r+1]; isVirtIter(*n) {
		v, done, err = vm.virtIterStep(vm.stack[r].obj(), n)
	} else {
		v, done, err = vm.rt.iterStepValues(vm.stack[r], *n)
	}
	if done || err != nil {
		vm.stack[r+2] = valTrue
	}
	return v, done, err
}

// virtIterStep is arrayIterStep (values) for a virtual iterator whose next
// index is n.num.
func (vm *vm) virtIterStep(o *Object, n *Value) (Value, bool, error) {
	i := int64(n.num)
	if o.ex == nil && i < int64(len(o.elems)) && i < int64(o.alen) {
		if v := o.elems[i]; v.kind != kindEmpty {
			n.num++
			return v, false, nil
		}
	}
	l, err := vm.rt.arrayIterLen(o)
	if err != nil {
		return Undefined, true, err
	}
	if i >= l {
		return Undefined, true, nil
	}
	n.num++
	v, err := vm.rt.arrayIterElem(o, i)
	if err != nil {
		return Undefined, true, err
	}
	return v, false, nil
}

func (vm *vm) iterClose(r int) error {
	if toBoolean(vm.stack[r+2]) {
		return nil
	}
	vm.stack[r+2] = valTrue
	if n := vm.stack[r+1]; isVirtIter(n) {
		rt := vm.rt
		if rt.arrayIterProtoNoReturn(rt.arrayIteratorProto) {
			return nil
		}
		it := rt.newArrayIterator(vm.stack[r].obj(), 0)
		it.internal.(*arrayIter).idx = int64(n.num)
		return rt.iteratorClose(it.Value())
	}
	return vm.rt.iteratorClose(vm.stack[r])
}

// asyncIterReturn is the first half of AsyncIteratorClose for the
// iterator in registers r..r+2: it marks the iterator closed and calls its
// return method. ok is false when there is nothing to await (already
// closed or done, or no return method).
func (vm *vm) asyncIterReturn(r int) (res Value, ok bool, err error) {
	if toBoolean(vm.stack[r+2]) {
		return Undefined, false, nil
	}
	vm.stack[r+2] = valTrue
	it := vm.stack[r]
	m, err := vm.rt.getMethod(it, wkey("return"))
	if err != nil || m == nil {
		return Undefined, false, err
	}
	res, err = vm.rt.call(m, it, nil)
	if err != nil {
		return Undefined, false, err
	}
	return res, true, nil
}

// iteratorClose calls iterator.return() if present (normal completion).
func (rt *Runtime) iteratorClose(it Value) error {
	if it.kind == KindObject {
		if _, ok := it.obj().internal.(*arrayIter); ok && rt.arrayIterNoReturn(it.obj()) {
			return nil
		}
	}
	m, err := rt.getMethod(it, wkey("return"))
	if err != nil || m == nil {
		return err
	}
	res, err := rt.call(m, it, nil)
	if err != nil {
		return err
	}
	if res.kind != KindObject {
		return rt.typeError("Iterator result %s is not an object", rt.describeValue(res))
	}
	return nil
}

func (vm *vm) destructStep(r int) (Value, error) {
	if toBoolean(vm.stack[r+2]) {
		return Undefined, nil
	}
	v, done, err := vm.iterStep(r)
	if err != nil {
		return Undefined, err
	}
	if done {
		return Undefined, nil
	}
	return v, nil
}

func (vm *vm) destructRest(r int) (Value, error) {
	rt := vm.rt
	a := rt.newArray(0)
	for !toBoolean(vm.stack[r+2]) {
		v, done, err := vm.iterStep(r)
		if err != nil {
			return Undefined, err
		}
		if done {
			break
		}
		if len(a.elems) >= maxDenseElems {
			return Undefined, rt.rangeError("Invalid array length")
		}
		a.elems = append(a.elems, v)
		a.alen++
		if a.alen&4095 == 0 {
			if err := rt.checkInterrupt(); err != nil {
				return Undefined, err
			}
			if err := rt.chargeMem(4096 * 32); err != nil {
				return Undefined, err
			}
		}
	}
	return a.Value(), nil
}

// iterate calls fn for each value produced by iterable v.
func (rt *Runtime) iterate(v Value, fn func(Value) error) error {
	it, next, err := rt.vm.getIterator(v, false)
	if err != nil {
		return err
	}
	return rt.iterateFrom(it, next, fn)
}

// iterateMethod is iterate with the @@iterator method m already read from
// v (GetIteratorFromMethod: callers that test iterability must not read
// the property a second time).
func (rt *Runtime) iterateMethod(v Value, m *Object, fn func(Value) error) error {
	if v.kind == KindObject && rt.isPlainArray(v.obj()) {
		return rt.iterate(v, fn) // unobservable: the built-in array iterator
	}
	it, err := rt.call(m, v, nil)
	if err != nil {
		return err
	}
	if it.kind != KindObject {
		return rt.typeError("Result of the Symbol.iterator method is not an object")
	}
	next, err := it.obj().getV(rt, wkey("next"))
	if err != nil {
		return err
	}
	return rt.iterateFrom(it, next, fn)
}

func (rt *Runtime) iterateFrom(it, next Value, fn func(Value) error) error {
	count := 0
	for {
		x, done, err := rt.iterStepValues(it, next)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		if err := fn(x); err != nil {
			if isCatchable(err) {
				rt.iteratorCloseQuiet(it)
			}
			return err
		}
		count++
		if count&1023 == 0 {
			if err := rt.checkInterrupt(); err != nil {
				return err
			}
		}
	}
}

func (rt *Runtime) iteratorCloseQuiet(it Value) {
	m, err := rt.getMethod(it, wkey("return"))
	if err != nil || m == nil {
		return
	}
	rt.call(m, it, nil)
}

type forInIter struct {
	obj   *Object
	keys  []PropertyKey
	i     int
	vals  []Value // fast path: the keys as strings (a shared enum cache)
	shape *Shape  // fast path: obj's shape when the loop started
	ver   uint32  // fast path: the shape's version then (dictionaries change in place)
}

// dictEnumKeys returns the enumerable string keys of a dictionary shape
// (buildEnumCache), cached on the shape until its next change
// (Shape.version). Its keys are never nil, which tells it apart from the
// key-less caches Object.keys leaves on dictionaries.
func dictEnumKeys(sh *Shape) *enumCache {
	if e := sh.enum; e != nil && sh.enumVer == sh.version && e.keys != nil && len(e.keys) == len(e.vals) {
		return e
	}
	e := buildEnumCache(sh)
	sh.enum, sh.enumVer = e, sh.version
	return e
}

// forInWithElems merges the present indices of o's elements with the
// shape's enumerable keys e (whose array-index keys come first, sorted).
func forInWithElems(rt *Runtime, o *Object, e *enumCache) ([]PropertyKey, error) {
	keys := make([]PropertyKey, 0, len(o.elems)+len(e.keys))
	j := 0
	for i, v := range o.elems {
		if err := rt.tick(int64(i)); err != nil {
			return nil, err
		}
		if v.kind == kindEmpty {
			continue
		}
		for ; j < e.nIdx; j++ {
			if n, _ := arrayIndex(e.keys[j].name); n > uint32(i) {
				break
			}
			keys = append(keys, e.keys[j])
		}
		keys = append(keys, idxKey(uint32(i)))
	}
	return append(keys, e.keys[j:]...), nil
}

func (vm *vm) forInStart(v Value) (Value, error) {
	rt := vm.rt
	it := &forInIter{}
	if v.IsNullish() {
		return Value{kind: kindInternal, ref: it}, nil
	}
	o, err := rt.ToObject(v)
	if err != nil {
		return Undefined, err
	}
	it.obj = o
	// fast path: an ordinary object whose prototypes contribute no
	// enumerable keys: its own keys are unique, no seen set is needed. The
	// shape's part is its enum cache (for a dictionary, valid until it
	// changes), merged with the elements' indices
	if o.ex == nil && o.flags&ofKeyOrder == 0 {
		fast := true
		depth := 0
		for p := o.proto; p != nil; p = p.proto {
			if depth++; depth > 10000 || !p.noEnumerables() {
				fast = false
				break
			}
		}
		if fast {
			var e *enumCache
			if o.shape.dict {
				e = dictEnumKeys(o.shape)
			} else {
				e = o.shape.enumKeys()
			}
			if len(o.elems) == 0 {
				it.keys, it.vals, it.shape, it.ver = e.keys, e.vals, o.shape, o.shape.version
			} else if it.keys, err = forInWithElems(rt, o, e); err != nil {
				return Undefined, err
			}
			return Value{kind: kindInternal, ref: it}, nil
		}
	}
	seen := map[PropertyKey]bool{}
	depth := 0
	for p := o; p != nil; {
		keys, err := p.ownKeys(rt)
		if err != nil {
			return Undefined, err
		}
		next, err := p.getPrototypeOf(rt)
		if err != nil {
			return Undefined, err
		}
		for i, k := range keys {
			if err := rt.tick(int64(i)); err != nil {
				return Undefined, err
			}
			if k.sym != nil || seen[k] {
				continue
			}
			seen[k] = true
			d, ok, err := p.getOwnProperty(rt, k)
			if err != nil {
				return Undefined, err
			}
			if ok && d.Enumerable {
				it.keys = append(it.keys, k)
			}
		}
		p = next
		depth++
		if depth > 10000 {
			return Undefined, rt.rangeError("prototype chain too long")
		}
	}
	return Value{kind: kindInternal, ref: it}, nil
}

func (vm *vm) forInNext(iv Value) (Value, bool, error) {
	it := iv.ref.(*forInIter)
	if it.vals != nil && it.obj.shape == it.shape && it.shape.version == it.ver && it.i < len(it.vals) {
		// unchanged shape: every key is still present
		it.i++
		return it.vals[it.i-1], false, nil
	}
	for it.i < len(it.keys) {
		k := it.keys[it.i]
		it.i++
		// skip properties deleted or made non-enumerable during
		// iteration (proxies are not re-queried, like V8)
		if _, isProxy := it.obj.ex.(*proxyHandler); isProxy {
			return wstr(k.name), false, nil
		}
		vis, err := forInVisible(vm.rt, it.obj, k)
		if err != nil {
			return Undefined, true, err
		}
		if vis {
			return wstr(k.name), false, nil
		}
	}
	return Undefined, true, nil
}

// forInVisible reports whether for-in still visits key k, collected when
// the loop started: the first object on o's prototype chain that has k
// must have it enumerable. (HasProperty is not enough: a deleted own key
// may be shadowed by a non-enumerable inherited one.) A proxy on the chain
// is asked with HasProperty.
func forInVisible(rt *Runtime, o *Object, k PropertyKey) (bool, error) {
	for depth := 0; o != nil; depth++ {
		if depth > 10000 {
			return false, rt.rangeError("prototype chain too long")
		}
		if _, isProxy := o.ex.(*proxyHandler); isProxy {
			return o.hasProperty(rt, k)
		}
		d, ok, err := o.getOwnProperty(rt, k)
		if err != nil || ok {
			return ok && d.Enumerable, err
		}
		if o, err = o.getPrototypeOf(rt); err != nil {
			return false, err
		}
	}
	return false, nil
}

func (vm *vm) delegateCall(r int, recv Value, f *frame) (Value, error) {
	rt := vm.rt
	it := vm.stack[r]
	next := vm.stack[r+1]
	mode := int(vm.stack[r+3].num)
	switch mode {
	case resumeNext:
		return rt.callValue(next, it, []Value{recv})
	case resumeThrow:
		m, err := rt.getMethod(it, wkey("throw"))
		if err != nil {
			return Undefined, err
		}
		if m == nil {
			if err := rt.iteratorClose(it); err != nil {
				return Undefined, err
			}
			return Undefined, rt.typeError("The iterator does not provide a 'throw' method")
		}
		return rt.call(m, it, []Value{recv})
	default:
		m, err := rt.getMethod(it, wkey("return"))
		if err != nil {
			return Undefined, err
		}
		if m == nil {
			return rt.iterResult(recv, true).Value(), nil
		}
		return rt.call(m, it, []Value{recv})
	}
}

// iterResult creates {value, done}.
func (rt *Runtime) iterResult(v Value, done bool) *Object {
	rt.alloc(allocObject)
	sh := rt.iterResultShape
	if sh == nil {
		// the shape {value, done} literals and addSlot also arrive at
		sh = rt.emptyShape.withProp(wkey("value"), pDefault).withProp(wkey("done"), pDefault)
		rt.iterResultShape = sh
	}
	o := newObjectSlots(sh, rt.objectProto, 2)
	o.slots = append(o.slots, v, Bool(done))
	return o
}

// jsPowInt avoids importing math in callers.
var _ = math.Pow

// argsExotic implements mapped (sloppy) arguments objects.
type argsExotic struct {
	env    *Env
	mapped []int32 // index -> env slot, -1 if unmapped
}

// argsExoticInline allocates the mapping of up to 4 arguments together
// with it.
type argsExoticInline struct {
	argsExotic
	a [4]int32
}

func (a *argsExotic) slot(k PropertyKey) int {
	if k.sym != nil {
		return -1
	}
	i, ok := arrayIndex(k.name)
	if !ok || int(i) >= len(a.mapped) {
		return -1
	}
	return int(a.mapped[i])
}

func (a *argsExotic) unmap(k PropertyKey) {
	i, _ := arrayIndex(k.name)
	a.mapped[i] = -1
}

func (a *argsExotic) getOwn(rt *Runtime, o *Object, k PropertyKey) (PropertyDescriptor, bool, error) {
	d, ok := o.ordinaryGetOwn(k)
	if !ok {
		return d, false, nil
	}
	if s := a.slot(k); s >= 0 {
		d.Value = a.env.slots[s]
	}
	return d, true, nil
}

func (a *argsExotic) defineOwn(rt *Runtime, o *Object, k PropertyKey, d PropertyDescriptor) (bool, error) {
	s := a.slot(k)
	nd := d
	if s >= 0 && d.isData() && !d.HasValue && d.HasWritable && !d.Writable {
		nd.Value = a.env.slots[s]
		nd.HasValue = true
	}
	ok, err := rt.ordinaryDefineOwn(o, k, nd)
	if err != nil || !ok {
		return ok, err
	}
	if s >= 0 {
		if d.isAccessor() {
			a.unmap(k)
		} else {
			if d.HasValue {
				a.env.slots[s] = d.Value
			}
			if d.HasWritable && !d.Writable {
				a.unmap(k)
			}
		}
	}
	return true, nil
}

func (a *argsExotic) has(rt *Runtime, o *Object, k PropertyKey) (bool, error) {
	if _, ok := o.ordinaryGetOwn(k); ok {
		return true, nil
	}
	if o.proto == nil {
		return false, nil
	}
	return o.proto.hasProperty(rt, k)
}

func (a *argsExotic) get(rt *Runtime, o *Object, k PropertyKey, recv Value) (Value, error) {
	if s := a.slot(k); s >= 0 {
		if _, ok := o.ordinaryGetOwn(k); ok {
			return a.env.slots[s], nil
		}
	}
	return ordinaryGetFrom(rt, o, k, recv)
}

func (a *argsExotic) set(rt *Runtime, o *Object, k PropertyKey, v Value, recv Value) (bool, error) {
	if recv.kind == KindObject && recv.obj() == o {
		if s := a.slot(k); s >= 0 {
			if d, ok := o.ordinaryGetOwn(k); ok && d.Writable {
				a.env.slots[s] = v
				if i, ok := o.findElem(k); ok {
					o.elems[i] = v
					return true, nil
				}
			}
		}
	}
	return rt.ordinarySetGeneric(o, k, v, recv)
}

func (a *argsExotic) del(rt *Runtime, o *Object, k PropertyKey) (bool, error) {
	ok := o.ordinaryDelete(k)
	if ok && a.slot(k) >= 0 {
		a.unmap(k)
	}
	return ok, nil
}

func (a *argsExotic) keys(rt *Runtime, o *Object) ([]PropertyKey, error) {
	return o.ordinaryOwnKeys(), nil
}

func (t *transIC) chainValid(o *Object) bool {
	p := o.proto
	for i := 0; i < t.nprotos; i++ {
		if p != t.protos[i] || p.shape != t.pshapes[i] || p.shape.version != t.pvers[i] {
			return false
		}
		p = p.proto
	}
	return p == nil
}

// polyPut reports whether a put site whose monomorphic entry misses for
// receivers of shape sh should cache sh in its polymorphic entries instead
// of replacing the monomorphic entry: it holds another shape, which is not
// a dictionary shape (those belong to one object).
func (ic *propIC) polyPut(sh *Shape) bool {
	return ic.shape != nil && ic.shape != sh && !ic.shape.dict && !sh.dict
}

// exact reports whether o's prototype chain is exactly the one recorded in
// d (identities and shapes), ending with null.
func (d *protoIC) exact(o *Object) bool {
	p := o.proto
	for i := 0; i < d.n; i++ {
		if p != d.protos[i] || p.shape != d.shapes[i] || p.shape.version != d.vers[i] {
			return false
		}
		p = p.proto
	}
	return p == nil
}

// transFor computes the add-property transition from before to o's shape
// (which just added k), if it is safe to replay.
func transFor(o *Object, before *Shape, k PropertyKey) (transIC, bool) {
	var t transIC
	after := o.shape
	if after.dict || len(after.props) != len(before.props)+1 || len(o.slots) != len(after.props) {
		return t, false
	}
	last := after.props[len(after.props)-1]
	if last.key != k || last.flags != pWritable|pEnumerable|pConfigurable {
		return t, false
	}
	t.newShape = after
	for p := o.proto; p != nil; p = p.proto {
		if t.nprotos == maxTransProtos || p.ex != nil || p.shape.lookup(k) >= 0 {
			return t, false
		}
		if k.sym == nil && p.class == classArray && k.name == "length" {
			return t, false
		}
		t.protos[t.nprotos] = p
		t.pshapes[t.nprotos] = p.shape
		t.pvers[t.nprotos] = p.shape.version
		t.nprotos++
	}
	return t, true
}

// fillTransIC records an add-property transition if it is safe to replay
// (reusing the site's transIC: refills do not allocate).
func fillTransIC(ic *propIC, o *Object, before *Shape, k PropertyKey) {
	t, ok := transFor(o, before, k)
	if !ok {
		return
	}
	if ic.trans == nil {
		ic.trans = new(transIC)
	}
	*ic.trans = t
	ic.shape, ic.version, ic.holder = before, before.version, transSentinel
}

// envLookup finds a binding by name in a declarative environment chain.
func envLookup(env *Env, name string) (Value, bool) {
	for e := env; e != nil; e = e.parent {
		if e.desc == nil {
			continue
		}
		for i, n := range e.desc.names {
			if n == name && i < len(e.slots) {
				return e.slots[i], true
			}
		}
	}
	return Undefined, false
}
