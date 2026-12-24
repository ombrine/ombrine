package webapi

// WebAssembly.Module, Instance, Memory, Table, Global, Tag and Exception
// (JS API §5). The objects carry their engine object as host value
// (wasm.go); exported engine objects cache their JS wrapper in HostData.

import (
	"bytes"
	"math"
	"strconv"

	"browser/js"
	"browser/wasm"
)

// defClass defines a WebAssembly.<name> interface on the namespace.
func (ws *wasmState) defClass(name string, length int, ctor Fn) *Class {
	w := ws.w
	full := "WebAssembly." + name
	def := js.ClassDef{Name: name, Length: length}
	if ctor != nil {
		def.Constructor = w.wrapFn(full, func(c *Call) js.Value {
			c.Name = full
			return ctor(c)
		})
	}
	cl := &Class{JS: w.rt.DefineClass(def), W: w, Name: full, NoBrand: true}
	cl.Proto().DefineDataPropertyKey(js.SymKey(js.SymToStringTag), js.String(full), false, false, true)
	ws.ns.DefineDataProperty(name, cl.Ctor().Value(), true, false, true)
	return cl
}

func (ws *wasmState) installClasses() {
	ws.installModule()
	ws.installInstance()
	ws.installMemory()
	ws.installTable()
	ws.installGlobal()
	ws.installTag()
	ws.installException()
}

// ---- argument helpers ----

// dictArg returns a dictionary argument (nil for undefined or null).
func (ws *wasmState) dictArg(c *Call, i int, what string) *js.Object {
	v := c.Arg(i)
	if v.IsNullish() {
		return nil
	}
	o := v.Object()
	if o == nil {
		c.TypeError("The provided value is not of type '%s'.", what)
	}
	return o
}

func (ws *wasmState) member(c *Call, o *js.Object, key string) js.Value {
	if o == nil {
		return js.Undefined
	}
	return c.Get(o, key)
}

// enforceULong converts with [EnforceRange] unsigned long.
func (ws *wasmState) enforceULong(c *Call, v js.Value, what string) uint32 {
	f, err := c.RT.ToNumber(v)
	c.Check(err)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		c.TypeError("%s must be a finite number", what)
	}
	f = math.Trunc(f)
	if f < 0 || f > math.MaxUint32 {
		c.TypeError("%s is outside the range of unsigned long", what)
	}
	return uint32(f)
}

// valType parses a ValueType string (Global value, Tag parameters; see
// wasmValueType in wasm_refs.go).
func valType(s string) (wasm.ValType, bool) { return wasmValueType(s) }

func (ws *wasmState) toWasmC(c *Call, v js.Value, t wasm.ValType) wasm.Value {
	x, err := ws.toWasm(v, t)
	c.Check(ws.jsErr(err))
	return x
}

func (ws *wasmState) moduleArg(c *Call, i int) *wasmModuleHost {
	if h, ok := c.Arg(i).Object().Host().(*wasmModuleHost); ok {
		return h
	}
	c.TypeError("Argument %d must be a WebAssembly.Module", i)
	return nil
}

func (ws *wasmState) tagArg(c *Call, i int) *wasmTagHost {
	if h, ok := c.Arg(i).Object().Host().(*wasmTagHost); ok {
		return h
	}
	c.TypeError("Argument %d must be a WebAssembly.Tag", i)
	return nil
}

func thisHost[T any](c *Call, what string) T {
	h, ok := c.This.Object().Host().(T)
	if !ok {
		c.TypeError("Receiver is not a %s", what)
	}
	return h
}

// ---- Module ----

func (ws *wasmState) newModuleObject(m *wasm.Module) *js.Object {
	return ws.w.rt.NewHostObject(ws.module.JS, &wasmModuleHost{ws: ws, m: m})
}

func (ws *wasmState) installModule() {
	ws.module = ws.defClass("Module", 1, func(c *Call) js.Value {
		c.Need(1)
		b := ws.nonSharedBufferSource(c, 0)
		c.Check(ws.cspCheck("WebAssembly.Module()"))
		m, err := wasm.Compile(b)
		c.Check(ws.jsErr(err))
		c.This.Object().SetHost(&wasmModuleHost{ws: ws, m: m})
		return js.Undefined
	})
	rt := ws.w.rt
	ws.module.Static("exports", 1, func(c *Call) js.Value {
		h := ws.moduleArg(c, 0)
		var out []js.Value
		for _, e := range h.m.Exports() {
			o := rt.NewObject()
			o.DefineDataProperty("name", js.String(e.Name), true, true, true)
			o.DefineDataProperty("kind", js.String(e.Kind.String()), true, true, true)
			out = append(out, o.Value())
		}
		return rt.NewArray(out...).Value()
	})
	ws.module.Static("imports", 1, func(c *Call) js.Value {
		h := ws.moduleArg(c, 0)
		var out []js.Value
		for _, d := range h.m.Imports() {
			o := rt.NewObject()
			o.DefineDataProperty("module", js.String(d.Module), true, true, true)
			o.DefineDataProperty("name", js.String(d.Name), true, true, true)
			o.DefineDataProperty("kind", js.String(d.Kind.String()), true, true, true)
			out = append(out, o.Value())
		}
		return rt.NewArray(out...).Value()
	})
	ws.module.Static("customSections", 2, func(c *Call) js.Value {
		h := ws.moduleArg(c, 0)
		c.Need(2)
		name := c.Str(1)
		var out []js.Value
		if hasLoneSurrogate(c.Arg(1)) { // no UTF-8 section name equals it
			return rt.NewArray().Value()
		}
		for _, d := range h.m.CustomSections(name) {
			out = append(out, rt.NewArrayBuffer(bytes.Clone(d)).Value())
		}
		return rt.NewArray(out...).Value()
	})
}

// ---- Instance ----

func (ws *wasmState) installInstance() {
	ws.instance = ws.defClass("Instance", 1, func(c *Call) js.Value {
		h := ws.moduleArg(c, 0)
		imports, err := ws.readImports(h.m, c.Arg(1))
		c.Check(ws.jsErr(err))
		inst, err := ws.st().Instantiate(h.m, imports)
		c.Check(ws.jsErr(err))
		c.This.Object().SetHost(&wasmInstanceHost{ws: ws, inst: inst, exports: ws.exportsObject(inst)})
		return js.Undefined
	})
	ws.instance.Getter("exports", func(c *Call) js.Value {
		return thisHost[*wasmInstanceHost](c, "WebAssembly.Instance").exports.Value()
	})
}

// ---- Memory ----

// memObj returns the WebAssembly.Memory object of mem (cached).
func (ws *wasmState) memObj(mem *wasm.Memory) *js.Object {
	if o, ok := mem.HostData.(*js.Object); ok {
		return o
	}
	o := ws.w.rt.NewHostObject(ws.memory.JS, &wasmMemoryHost{ws: ws, mem: mem})
	mem.HostData = o
	return o
}

// buffer returns the memory's ArrayBuffer: the same object until the
// memory grows, which detaches a fixed-length buffer (from Memory.grow or
// memory.grow in code: the engine's grow hook) and updates a resizable
// one in place.
func (h *wasmMemoryHost) buffer() *js.Object {
	if sb := h.mem.SharedBuffer(); sb != nil && !h.resizable && h.buf != nil && abLen(h.buf) != sb.Len() {
		h.buf = nil // grown by another agent: a new SharedArrayBuffer
	}
	if h.buf == nil {
		h.newBuffer()
	}
	return h.buf
}

func (h *wasmMemoryHost) newBuffer() {
	rt := h.ws.w.rt
	if sb := h.mem.SharedBuffer(); sb != nil {
		if h.resizable {
			// toResizableBuffer: a growable SharedArrayBuffer that
			// follows the memory; grow(n) grows the memory by whole pages
			maxPages := uint64(wasm.MaxPages)
			if t := h.mem.Type(); t.HasMax {
				maxPages = uint64(t.Max)
			}
			h.buf = rt.NewHostGrowableSharedArrayBuffer(sb, int(min(maxPages*wasm.PageSize, uint64(sb.Max()))), h.resize)
			h.mem.SetGrowHook(h.refresh)
			return
		}
		// a shared memory's buffer is a frozen, fixed-length
		// SharedArrayBuffer of the current size; growing makes a new one
		// and the old one keeps its length (nothing is detached)
		h.buf = rt.NewFixedSharedArrayBuffer(sb, sb.Len())
		_, _ = h.buf.SetIntegrity(rt, true)
		h.mem.SetGrowHook(h.refresh)
		return
	}
	if h.resizable {
		maxPages := uint64(wasm.MaxPages)
		if t := h.mem.Type(); t.HasMax {
			maxPages = uint64(t.Max)
		}
		h.buf = rt.NewHostResizableArrayBuffer(h.mem.Bytes(), int(min(maxPages*wasm.PageSize, 1<<31-1)), h.resize)
	} else {
		h.buf = rt.NewHostArrayBuffer(h.mem.Bytes())
	}
	h.mem.SetGrowHook(h.refresh)
}

// abLen is the byte length of an ArrayBuffer or SharedArrayBuffer object.
func abLen(o *js.Object) int {
	b, _ := o.ArrayBufferBytes()
	return len(b)
}

// resize is resize(n) on the resizable buffer: grow by whole pages.
func (h *wasmMemoryHost) resize(n int) error {
	if n < 0 || n%wasm.PageSize != 0 {
		return h.ws.w.rt.NewError(js.RangeError, "WebAssembly.Memory buffer can only grow by whole pages")
	}
	target := uint32(n / wasm.PageSize)
	if h.mem.SharedBuffer() != nil {
		// Atomic GrowTo avoids read-modify-write overshoot under concurrent agents.
		if !h.mem.GrowTo(target) {
			return h.ws.w.rt.NewError(js.RangeError, "WebAssembly.Memory buffer: maximum memory size exceeded")
		}
		return nil
	}
	cur := int(h.mem.Pages())
	if int(target) < cur {
		return h.ws.w.rt.NewError(js.RangeError, "WebAssembly.Memory buffer can only grow by whole pages")
	}
	if _, ok := h.mem.Grow(target - uint32(cur)); !ok {
		return h.ws.w.rt.NewError(js.RangeError, "WebAssembly.Memory buffer: maximum memory size exceeded")
	}
	return nil
}

// refresh implements "refresh the Memory buffer" after a grow.
func (h *wasmMemoryHost) refresh() {
	if h.buf == nil {
		return
	}
	if h.mem.SharedBuffer() != nil {
		if !h.resizable && abLen(h.buf) != len(h.mem.Bytes()) {
			h.buf = nil // grow(0) keeps the object, as in Chromium
		}
		return
	}
	if h.resizable {
		h.buf.SetHostArrayBufferData(h.mem.Bytes())
		return
	}
	h.buf.ForceDetachArrayBuffer()
	h.buf = nil
}

// setMode implements toFixedLengthBuffer / toResizableBuffer.
func (h *wasmMemoryHost) setMode(resizable bool) *js.Object {
	shared := h.mem.SharedBuffer() != nil
	if h.buf != nil && h.resizable == resizable {
		if shared && !resizable {
			return h.buffer() // a new fixed buffer if the memory grew
		}
		return h.buf
	}
	if shared {
		// a SharedArrayBuffer is never detached: switching modes makes
		// a new object and the old one keeps working
		h.buf = nil
		h.resizable = resizable
		h.newBuffer()
		return h.buf
	}
	if h.buf != nil {
		h.buf.ForceDetachArrayBuffer()
		h.buf = nil
	}
	h.resizable = resizable
	h.newBuffer()
	return h.buf
}

func (ws *wasmState) installMemory() {
	ws.memory = ws.defClass("Memory", 1, func(c *Call) js.Value {
		c.Need(1)
		d := ws.dictArg(c, 0, "MemoryDescriptor")
		is64 := ws.addressType(c, d) // memory64: BigInt sizes
		maxPages := uint64(wasm.MaxPages)
		if is64 {
			maxPages = maxMemory64Pages
		}
		iv := ws.member(c, d, "initial")
		if iv.IsUndefined() {
			c.TypeError("Property 'initial' is required")
		}
		initial64 := ws.addrArg(c, iv, is64, "Property 'initial'")
		if initial64 > maxPages {
			c.RangeError("WebAssembly.Memory(): Property 'initial': value %d is above the upper bound %d", initial64, maxPages)
		}
		var maximum64 uint64
		hasMax := false
		if mv := ws.member(c, d, "maximum"); !mv.IsUndefined() {
			maximum64, hasMax = ws.addrArg(c, mv, is64, "Property 'maximum'"), true
			if maximum64 < initial64 {
				c.RangeError("WebAssembly.Memory(): Property 'maximum': value %d is below the lower bound %d", maximum64, initial64)
			}
			if maximum64 > maxPages {
				c.RangeError("WebAssembly.Memory(): Property 'maximum': value %d is above the upper bound %d", maximum64, maxPages)
			}
		}
		initial, maximum := uint32(initial64), uint32(maximum64)
		shared := c.RT.ToBoolean(ws.member(c, d, "shared"))
		if shared && !hasMax {
			c.TypeError("If shared is true, maximum property should be defined.")
		}
		mem, err := ws.st().NewMemory(wasm.MemoryType{Limits: wasm.Limits{Min: initial, Max: maximum, HasMax: hasMax}, Shared: shared, Is64: is64})
		c.Check(ws.jsErr(err))
		o := c.This.Object()
		o.SetHost(&wasmMemoryHost{ws: ws, mem: mem})
		mem.HostData = o
		return js.Undefined
	})
	ws.memory.Method("grow", 1, func(c *Call) js.Value {
		h := thisHost[*wasmMemoryHost](c, "WebAssembly.Memory")
		is64 := h.mem.Type().Is64
		delta64 := ws.addrArg(c, c.Arg(0), is64, "Argument 0")
		if delta64 > maxMemory64Pages {
			c.RangeError("WebAssembly.Memory.grow(): Maximum memory size exceeded")
		}
		old, ok := h.mem.Grow(uint32(delta64))
		if !ok {
			c.RangeError("WebAssembly.Memory.grow(): Maximum memory size exceeded")
		}
		h.refresh() // also when no grow hook is set yet (grow(0))
		return addrVal(uint64(old), is64)
	})
	ws.memory.Getter("buffer", func(c *Call) js.Value {
		return thisHost[*wasmMemoryHost](c, "WebAssembly.Memory").buffer().Value()
	})
	ws.memory.Method("toFixedLengthBuffer", 0, func(c *Call) js.Value {
		return thisHost[*wasmMemoryHost](c, "WebAssembly.Memory").setMode(false).Value()
	})
	ws.memory.Method("toResizableBuffer", 0, func(c *Call) js.Value {
		h := thisHost[*wasmMemoryHost](c, "WebAssembly.Memory")
		return h.setMode(true).Value()
	})
}

// ---- Table ----

func (ws *wasmState) tableObj(t *wasm.Table) *js.Object {
	if o, ok := t.HostData.(*js.Object); ok {
		return o
	}
	o := ws.w.rt.NewHostObject(ws.table.JS, &wasmTableHost{ws: ws, t: t})
	t.HostData = o
	return o
}

func (ws *wasmState) installTable() {
	ws.table = ws.defClass("Table", 1, func(c *Call) js.Value {
		c.Need(1)
		d := ws.dictArg(c, 0, "TableDescriptor")
		ev := ws.member(c, d, "element")
		if ev.IsUndefined() {
			c.TypeError("Property 'element' is required")
		}
		es := c.W.toStr(ev)
		elem, ok := wasmTableType(es)
		if !ok {
			c.TypeError("Property 'element': '%s' is not a valid table element type", es)
		}
		is64 := ws.addressType(c, d) // table64
		iv := ws.member(c, d, "initial")
		if iv.IsUndefined() {
			c.TypeError("Property 'initial' is required")
		}
		initial64 := ws.addrArg(c, iv, is64, "Property 'initial'")
		var maximum64 uint64
		hasMax := false
		if mv := ws.member(c, d, "maximum"); !mv.IsUndefined() {
			maximum64, hasMax = ws.addrArg(c, mv, is64, "Property 'maximum'"), true
		}
		if initial64 > wasm.MaxTableSize {
			c.RangeError("WebAssembly.Table(): Property 'initial': value %d is above the upper bound %d", initial64, wasm.MaxTableSize)
		}
		if hasMax && maximum64 < initial64 {
			c.RangeError("WebAssembly.Table(): Property 'maximum': value %d is below the lower bound %d", maximum64, initial64)
		}
		initial, maximum := uint32(initial64), uint32(min(maximum64, math.MaxUint32)) // the effective maximum is capped anyway
		init := ws.defaultValue(elem)
		if c.Has(1) && !c.Arg(1).IsUndefined() { // WebIDL: undefined = missing
			init = ws.toWasmC(c, c.Arg(1), elem)
		}
		t, err := ws.st().NewTable(wasm.TableType{Elem: elem, Limits: wasm.Limits{Min: initial, Max: maximum, HasMax: hasMax}, Is64: is64}, init)
		c.Check(ws.jsErr(err))
		o := c.This.Object()
		o.SetHost(&wasmTableHost{ws: ws, t: t})
		t.HostData = o
		return js.Undefined
	})
	ws.table.Getter("length", func(c *Call) js.Value {
		t := thisHost[*wasmTableHost](c, "WebAssembly.Table").t
		return addrVal(uint64(t.Size()), t.Type().Is64)
	})
	ws.table.Method("grow", 1, func(c *Call) js.Value {
		h := thisHost[*wasmTableHost](c, "WebAssembly.Table")
		tt := h.t.Type()
		delta64 := ws.addrArg(c, c.Arg(0), tt.Is64, "Argument 0")
		elem := tt.Elem
		init := ws.defaultValue(elem)
		if c.Has(1) && !c.Arg(1).IsUndefined() { // WebIDL: undefined = missing
			init = ws.toWasmC(c, c.Arg(1), elem)
		} else if !elem.Nullable() {
			c.TypeError("Argument 1 must be specified for non-nullable element type")
		}
		if delta64 > math.MaxUint32 {
			c.RangeError("WebAssembly.Table.grow(): failed to grow table by %d", delta64)
		}
		old, ok := h.t.Grow(uint32(delta64), init)
		if !ok {
			c.RangeError("WebAssembly.Table.grow(): failed to grow table by %d", delta64)
		}
		return addrVal(uint64(old), tt.Is64)
	})
	ws.table.Method("get", 1, func(c *Call) js.Value {
		h := thisHost[*wasmTableHost](c, "WebAssembly.Table")
		i64 := ws.addrArg(c, c.Arg(0), h.t.Type().Is64, "Argument 0")
		i := uint32(min(i64, math.MaxUint32)) // tables hold fewer than 2^32-1 entries
		v, err := h.t.Get(i)
		if err != nil {
			c.RangeError("WebAssembly.Table.get(): invalid address %d in table of size %d", i, h.t.Size())
		}
		jv, err := ws.toJSChecked(v, h.t.Type().Elem)
		c.Check(ws.jsErr(err))
		return jv
	})
	ws.table.Method("set", 1, func(c *Call) js.Value {
		h := thisHost[*wasmTableHost](c, "WebAssembly.Table")
		i64 := ws.addrArg(c, c.Arg(0), h.t.Type().Is64, "Argument 0")
		i := uint32(min(i64, math.MaxUint32))
		elem := h.t.Type().Elem
		v := ws.defaultValue(elem)
		if len(c.Args) > 1 { // an explicit undefined is converted (WPT table/get-set)
			v = ws.toWasmC(c, c.Arg(1), elem)
		} else if !elem.Nullable() {
			c.TypeError("Table of non-defaultable type %s needs explicit element", elem)
		}
		if i >= h.t.Size() {
			c.RangeError("WebAssembly.Table.set(): invalid address %d in table of size %d", i, h.t.Size())
		}
		c.Check(ws.jsErr(h.t.Set(i, v)))
		return js.Undefined
	})
}

// ---- Global ----

func (ws *wasmState) globalObj(g *wasm.Global) *js.Object {
	if o, ok := g.HostData.(*js.Object); ok {
		return o
	}
	o := ws.w.rt.NewHostObject(ws.global.JS, &wasmGlobalHost{ws: ws, g: g})
	g.HostData = o
	return o
}

func (ws *wasmState) installGlobal() {
	ws.global = ws.defClass("Global", 1, func(c *Call) js.Value {
		c.Need(1)
		d := ws.dictArg(c, 0, "GlobalDescriptor")
		mutable := c.RT.ToBoolean(ws.member(c, d, "mutable"))
		vv := ws.member(c, d, "value")
		if vv.IsUndefined() {
			c.TypeError("Property 'value' is required")
		}
		s := c.W.toStr(vv)
		t, ok := valType(s)
		if !ok {
			c.TypeError("Property 'value': '%s' is not a valid value type", s)
		}
		if t == wasm.V128 {
			c.TypeError("A global of type 'v128' cannot be created in JavaScript")
		}
		val := ws.defaultValue(t)
		if c.Has(1) && !c.Arg(1).IsUndefined() { // WebIDL: undefined = missing
			val = ws.toWasmC(c, c.Arg(1), t)
		}
		g, err := ws.st().NewGlobal(wasm.GlobalType{Type: t, Mutable: mutable}, val)
		c.Check(ws.jsErr(err))
		o := c.This.Object()
		o.SetHost(&wasmGlobalHost{ws: ws, g: g})
		g.HostData = o
		return js.Undefined
	})
	get := func(c *Call) js.Value {
		g := thisHost[*wasmGlobalHost](c, "WebAssembly.Global").g
		t := g.Type().Type
		if t == wasm.V128 {
			c.TypeError("Can't get the value of s128 WebAssembly.Global")
		}
		v, err := ws.toJSChecked(g.Get(), t)
		c.Check(ws.jsErr(err))
		return v
	}
	ws.global.Prop("value", get, func(c *Call, v js.Value) {
		h := thisHost[*wasmGlobalHost](c, "WebAssembly.Global")
		gt := h.g.Type()
		if !gt.Mutable {
			c.TypeError("Can't set the value of an immutable global.")
		}
		if gt.Type == wasm.V128 {
			c.TypeError("Can't set the value of s128 WebAssembly.Global")
		}
		c.Check(ws.jsErr(h.g.Set(ws.toWasmC(c, v, gt.Type))))
	})
	ws.global.Method("valueOf", 0, get)
}

// ---- Tag and Exception ----

// tagObj returns the WebAssembly.Tag object of t (cached in t.HostData;
// tags belong to no Store, so an object of another realm is not reused).
func (ws *wasmState) tagObj(t *wasm.Tag) *js.Object {
	if t == wasm.JSTag {
		return ws.jsTag()
	}
	if o, ok := t.HostData.(*js.Object); ok {
		if h, ok := o.Host().(*wasmTagHost); ok && h.ws == ws {
			return o
		}
	}
	o := ws.w.rt.NewHostObject(ws.tag.JS, &wasmTagHost{ws: ws, t: t})
	if t.HostData == nil {
		t.HostData = o
	}
	return o
}

// jsTag returns WebAssembly.JSTag: this realm's object for the
// process-wide wasm.JSTag (one externref parameter), created on first use.
func (ws *wasmState) jsTag() *js.Object {
	if ws.jsTagObj == nil {
		ws.jsTagObj = ws.w.rt.NewHostObject(ws.tag.JS, &wasmTagHost{ws: ws, t: wasm.JSTag})
	}
	return ws.jsTagObj
}

// maxTagParams is V8's kV8MaxWasmFunctionParams.
const maxTagParams = 1000

func (ws *wasmState) installTag() {
	ws.tag = ws.defClass("Tag", 1, func(c *Call) js.Value {
		// V8: parameters is read as an array-like (length, then indices).
		d := c.Arg(0).Object()
		if d == nil {
			c.TypeError("Argument 0 must be a tag type")
		}
		po := c.Get(d, "parameters").Object()
		if po == nil {
			c.TypeError("Argument 0 must be a tag type with 'parameters'")
		}
		n, ok, err := ws.arrayLikeLen(po)
		c.Check(err)
		if !ok {
			c.TypeError("Argument 0 contains parameters without 'length'")
		}
		if n > maxTagParams {
			c.TypeError("Argument 0 contains too many parameters")
		}
		params := make([]wasm.ValType, 0, n)
		for i := uint32(0); i < n; i++ {
			x := c.Get(po, strconv.FormatUint(uint64(i), 10))
			t, ok := valType(c.W.toStr(x))
			if !ok {
				c.TypeError("Argument 0 parameter type at index #%d must be a value type", i)
			}
			params = append(params, t)
		}
		t := wasm.NewTag(&wasm.FuncType{Params: params})
		o := c.This.Object()
		o.SetHost(&wasmTagHost{ws: ws, t: t})
		t.HostData = o
		return js.Undefined
	})
}

func (ws *wasmState) installException() {
	ws.exception = ws.defClass("Exception", 2, func(c *Call) js.Value {
		th, ok := c.Arg(0).Object().Host().(*wasmTagHost)
		if !ok {
			c.TypeError("Argument 0 must be a WebAssembly tag")
		}
		if th.t == wasm.JSTag {
			c.TypeError("Argument 0 cannot be WebAssembly.JSTag")
		}
		ft := th.t.Type()
		// V8 (EncodeExceptionValues): an array-like whose length must
		// match, converted in order.
		vo := c.Arg(1).Object()
		if vo == nil {
			c.TypeError("Exception values must be an iterable object")
		}
		n, ok, err := ws.arrayLikeLen(vo)
		c.Check(err)
		if !ok {
			c.TypeError("Exception values argument has no length")
		}
		if int(n) != len(ft.Params) {
			c.TypeError("Number of exception values does not match signature length")
		}
		payload := make([]wasm.Value, len(ft.Params))
		for i, t := range ft.Params {
			x := c.Get(vo, strconv.Itoa(i))
			if t == wasm.V128 {
				c.TypeError("Invalid type v128")
			}
			payload[i] = ws.toWasmC(c, x, t)
		}
		stack := js.Undefined
		if opts := ws.dictArg(c, 2, "ExceptionOptions"); opts != nil {
			if c.RT.ToBoolean(ws.member(c, opts, "traceStack")) {
				e, err := c.RT.Construct(ws.errorCtor)
				if js.IsInterrupted(err) {
					c.Check(err)
				}
				if err == nil && e.IsObject() {
					st, err := e.Object().Get(c.RT, "stack")
					if js.IsInterrupted(err) {
						c.Check(err)
					}
					if err == nil && st.IsString() {
						stack = st
					}
				}
			}
		}
		exc, err := ws.st().NewException(th.t, payload)
		c.Check(ws.jsErr(err))
		o := c.This.Object()
		o.SetHost(&wasmExceptionHost{ws: ws, exc: exc, stack: stack})
		exc.HostData = o
		return js.Undefined
	})
	ws.exception.Getter("stack", func(c *Call) js.Value {
		return thisHost[*wasmExceptionHost](c, "WebAssembly.Exception").stack
	})
	ws.exception.Method("getArg", 2, func(c *Call) js.Value {
		h := thisHost[*wasmExceptionHost](c, "WebAssembly.Exception")
		th := ws.tagArg(c, 0)
		i := ws.enforceULong(c, c.Arg(1), "Index")
		if !h.exc.HasTag(th.t) {
			c.TypeError("First argument does not match the exception tag")
		}
		params := th.t.Type().Params
		if uint64(i) >= uint64(len(params)) {
			c.RangeError("Index out of range")
		}
		p := h.exc.Payload()
		if uint64(i) >= uint64(len(p)) {
			c.RangeError("Index out of range")
		}
		v, err := ws.toJSChecked(p[i], params[i])
		c.Check(ws.jsErr(err))
		return v
	})
	ws.exception.Method("is", 1, func(c *Call) js.Value {
		h := thisHost[*wasmExceptionHost](c, "WebAssembly.Exception")
		th := ws.tagArg(c, 0)
		return js.Bool(h.exc.HasTag(th.t))
	})
}

// hasLoneSurrogate reports whether a JS string value holds an unpaired
// surrogate code unit.
func hasLoneSurrogate(v js.Value) bool {
	if !v.IsString() {
		return false
	}
	u := v.UTF16()
	for i := 0; i < len(u); i++ {
		switch c := u[i]; {
		case c >= 0xd800 && c <= 0xdbff:
			if i+1 < len(u) && u[i+1] >= 0xdc00 && u[i+1] <= 0xdfff {
				i++
				continue
			}
			return true
		case c >= 0xdc00 && c <= 0xdfff:
			return true
		}
	}
	return false
}
