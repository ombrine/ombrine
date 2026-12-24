package webapi

// The WebAssembly JavaScript interface (https://webassembly.github.io/spec/js-api/)
// and its Web embedding (https://webassembly.github.io/spec/web-api/): thin
// bindings over package browser/wasm, which holds every piece of Wasm
// logic. This file: the namespace, per-realm state, value conversions and
// errors. wasm_classes.go: Module, Instance, Memory, Table, Global, Tag,
// Exception. wasm_stream.go: compileStreaming, instantiateStreaming and
// the CSP check.
//
// Each realm (window or worker global, one js.Runtime) has one wasm.Store,
// created on first use. The store polls the runtime's interrupt flag, so a
// Wasm infinite loop is stopped by the script time limit or Stop like
// script. Calls from JS into Wasm go through native functions, which count
// against the JS call depth; Wasm-to-Wasm calls never recurse on the Go
// stack, and the store bounds JS<->Wasm re-entry (Config.MaxHostDepth).

import (
	"bytes"
	"errors"
	"math"
	"math/big"
	"runtime"
	"strconv"

	"browser/internal/sharedmem"
	"browser/js"
	"browser/wasm"
)

// wasmState is the WebAssembly binding state of one realm.
type wasmState struct {
	w     *Window
	store *wasm.Store // created on first use (st)
	ns    *js.Object  // the WebAssembly namespace object

	module, instance, memory, table, global, tag, exception *Class

	errorCtor    js.Value      // %Error%, captured at install
	errCtors     [3]*js.Object // CompileError, LinkError, RuntimeError
	then         js.Value      // %Promise.prototype.then%
	jsTagObj     *js.Object    // WebAssembly.JSTag (jsTag)
	pending      int           // bytes waiting for asynchronous compilation (compileLater)
	pendingCount int           // number of compilations in flight (compileLater)
	refs         wasmRefCaches // GC object wrappers, uncatchable errors (wasm_refs.go)
}

const (
	wasmCompileError = iota
	wasmLinkError
	wasmRuntimeError
)

// Host values of the WebAssembly objects (Object.Host).
type (
	wasmModuleHost struct {
		ws *wasmState
		m  *wasm.Module
	}
	wasmInstanceHost struct {
		ws      *wasmState
		inst    *wasm.Instance
		exports *js.Object
	}
	wasmMemoryHost struct {
		ws  *wasmState
		mem *wasm.Memory
		buf *js.Object // current buffer (nil: none yet, or detached by a grow)
		// resizable: the buffer is resizable (toResizableBuffer)
		resizable bool
	}
	wasmTableHost struct {
		ws *wasmState
		t  *wasm.Table
	}
	wasmGlobalHost struct {
		ws *wasmState
		g  *wasm.Global
	}
	wasmTagHost struct {
		ws *wasmState
		t  *wasm.Tag
	}
	wasmExceptionHost struct {
		ws    *wasmState
		exc   *wasm.Exception
		stack js.Value // ExceptionOptions.traceStack: the stack string, else undefined
	}
	// wasmFuncHost marks an Exported Function ([[FunctionAddress]]).
	wasmFuncHost struct {
		ws *wasmState
		f  *wasm.Func
	}
)

// wasmModuleClone is the serialized form of a WebAssembly.Module: the
// immutable compiled module is shared, never copied. cluster is the agent
// cluster of the sender: deserialization elsewhere fails (messageerror).
type wasmModuleClone struct {
	m       *wasm.Module
	cluster string
}

func (*wasmModuleClone) notForStorage() {}

// st returns the realm's store, creating it on first use.
func (ws *wasmState) st() *wasm.Store {
	if ws.store == nil {
		rt := ws.w.rt
		cfg := wasm.Config{Poll: rt.CheckInterrupt, Agent: rt.Agent()}
		if lim := ws.w.opts.MemoryLimit; lim > 0 {
			cfg.MaxStoreMemory = lim
		}
		ws.store = wasm.NewStore(cfg)
	}
	return ws.store
}

// agentCluster is the realm's agent cluster key (delegates to Window).
func (ws *wasmState) agentCluster() string {
	return ws.w.agentClusterKey()
}

func (w *Window) installWasm() {
	rt := w.rt
	ws := &wasmState{w: w}
	w.wasm = ws
	ws.errorCtor, _ = w.global.Get(rt, "Error")
	if pv, _ := w.global.Get(rt, "Promise"); pv.IsObject() {
		if proto, _ := pv.Object().Get(rt, "prototype"); proto.IsObject() {
			ws.then, _ = proto.Object().Get(rt, "then")
		}
	}
	ns := rt.NewObject()
	ws.ns = ns
	ns.DefineDataPropertyKey(js.SymKey(js.SymToStringTag), js.String("WebAssembly"), false, false, true)

	ws.installErrors()
	ws.installClasses() // wasm_classes.go

	ws.nsMethod("validate", 1, false, func(c *Call) js.Value {
		c.Need(1)
		b := ws.nonSharedBufferSource(c, 0)
		return js.Bool(wasm.Validate(b) == nil)
	})
	ws.nsMethod("compile", 1, true, func(c *Call) js.Value {
		c.Need(1)
		b := ws.nonSharedBufferSource(c, 0)
		c.Check(ws.cspCheck("WebAssembly.compile()"))
		p, resolve, reject := rt.NewPromise()
		ws.compileLater(b, reject, func(m *wasm.Module) {
			resolve(ws.newModuleObject(m).Value())
		})
		return p.Value()
	})
	ws.nsMethod("instantiate", 1, true, func(c *Call) js.Value {
		c.Need(1)
		importObj := c.Arg(1)
		if mo := c.Arg(0).Object(); mo != nil {
			if mh, ok := mo.Host().(*wasmModuleHost); ok {
				// instantiate(moduleObject, importObject): imports are read
				// now, the instance is created in a task
				imports, err := ws.readImports(mh.m, importObj)
				c.Check(ws.jsErr(err))
				p, resolve, reject := rt.NewPromise()
				ws.later(func() {
					io, err := ws.instantiate(mh.m, imports)
					if err != nil {
						ws.rejectWith(reject, err)
						return
					}
					resolve(io.Value())
				})
				return p.Value()
			}
		}
		b := ws.nonSharedBufferSource(c, 0)
		c.Check(ws.cspCheck("WebAssembly.instantiate()"))
		p, resolve, reject := rt.NewPromise()
		ws.compileLater(b, reject, func(m *wasm.Module) {
			ws.instantiateSource(m, importObj, resolve, reject)
		})
		return p.Value()
	})
	ws.installStreaming() // wasm_stream.go
	jsTagGet := w.Func("get JSTag", 0, func(c *Call) js.Value { return ws.jsTag().Value() })
	ns.DefineAccessor("JSTag", jsTagGet, nil, true, true)

	w.global.DefineDataProperty("WebAssembly", ns.Value(), true, false, true)

	w.RegisterCloneable(func(o *js.Object) (any, bool) {
		h, ok := o.Host().(*wasmModuleHost)
		if !ok {
			return nil, false
		}
		return &wasmModuleClone{m: h.m, cluster: h.ws.agentCluster()}, true
	}, func(v any) js.Value {
		mc, ok := v.(*wasmModuleClone)
		if !ok || mc.cluster != ws.agentCluster() {
			return js.Undefined
		}
		return ws.newModuleObject(mc.m).Value()
	})
	ws.registerMemoryClone()
}

// wasmMemoryClone is the serialized form of a shared WebAssembly.Memory:
// its type and shared block (never copied) and the sender's agent
// cluster. Non-shared memories are not serializable.
type wasmMemoryClone struct {
	typ     wasm.MemoryType
	b       *sharedmem.Buffer
	cluster string
}

func (*wasmMemoryClone) notForStorage() {}

// refusedClone makes a RegisterCloneable serialization throw err.
type refusedClone struct{ err error }

func (r refusedClone) cloneErr() error { return r.err }

// registerMemoryClone makes shared memories serializable (postMessage to
// a dedicated worker of the same agent cluster, from a cross-origin
// isolated realm, as for SharedArrayBuffer).
func (ws *wasmState) registerMemoryClone() {
	ws.w.RegisterCloneable(func(o *js.Object) (any, bool) {
		h, ok := o.Host().(*wasmMemoryHost)
		if !ok {
			return nil, false
		}
		sb := h.mem.SharedBuffer()
		if sb == nil {
			return refusedClone{dataCloneErr("#<Memory>")}, true
		}
		if !ws.w.sabTransferAllowed() {
			return refusedClone{DOMErr("DataCloneError", "SharedArrayBuffer transfer requires self.crossOriginIsolated.")}, true
		}
		return &wasmMemoryClone{typ: h.mem.Type(), b: sb, cluster: ws.agentCluster()}, true
	}, func(v any) js.Value {
		mc, ok := v.(*wasmMemoryClone)
		if !ok || !ws.w.sabTransferAllowed() || mc.cluster != ws.agentCluster() {
			return js.Undefined
		}
		mem, err := ws.st().NewSharedMemory(mc.typ, mc.b)
		if err != nil {
			return js.Undefined
		}
		return ws.memObj(mem).Value()
	})
}

// instantiateSource instantiates m with importObj (read now) and resolves
// with a WebAssemblyInstantiatedSource {module, instance}.
func (ws *wasmState) instantiateSource(m *wasm.Module, importObj js.Value, resolve, reject func(js.Value)) {
	imports, err := ws.readImports(m, importObj)
	if err != nil {
		ws.rejectWith(reject, err)
		return
	}
	io, err := ws.instantiate(m, imports)
	if err != nil {
		ws.rejectWith(reject, err)
		return
	}
	res := ws.w.rt.NewObject()
	res.DefineDataProperty("module", ws.newModuleObject(m).Value(), true, true, true)
	res.DefineDataProperty("instance", io.Value(), true, true, true)
	resolve(res.Value())
}

// nsMethod defines a namespace operation. A promise-returning one turns
// exceptions (argument conversion included) into a rejected promise.
func (ws *wasmState) nsMethod(name string, length int, promise bool, fn Fn) {
	w := ws.w
	body := fn
	if promise {
		body = func(c *Call) (ret js.Value) {
			defer func() {
				if r := recover(); r != nil {
					ts, ok := r.(throwSignal)
					var ie *js.InterruptedError
					if !ok || errors.As(ts.err, &ie) {
						panic(r)
					}
					ret = w.RejectedPromise(ts.err)
				}
			}()
			return fn(c)
		}
	}
	f := w.rt.NewFunction(name, length, w.wrapFn("WebAssembly."+name, func(c *Call) js.Value {
		c.Name = "WebAssembly." + name
		return body(c)
	}))
	ws.ns.DefineDataProperty(name, f.Value(), true, true, true)
}

// later runs fn in a task of the realm's event loop, inside a JS entry
// (so the script time limit and interrupts apply to Wasm code it runs:
// start functions, imports).
func (ws *wasmState) later(fn func()) {
	ws.w.Post("wasm", func() { ws.inEntry(fn) })
}

// inEntry runs fn inside a JS entry (rt.Call of a native function).
func (ws *wasmState) inEntry(fn func()) {
	w := ws.w
	runner := w.rt.NewFunction("", 0, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		fn()
		return js.Undefined, nil
	})
	if _, err := w.rt.Call(runner.Value(), js.Undefined); err != nil {
		w.reportException(err)
	}
}

// Asynchronous compilation runs off the event loop (wasm.Compile is
// goroutine-safe and its input is a private copy), at most
// wasmCompileSlots modules at a time in the process. The bytes waiting
// for compilation in one realm are bounded by maxPendingCompileBytes:
// each compile()/instantiate() call copies its buffer.
var wasmCompileSlots = make(chan struct{}, max(1, min(4, runtime.GOMAXPROCS(0)/2)))

const (
	maxPendingCompileBytes = 512 << 20
	maxPendingCompiles     = 64
)

// compileLater compiles b asynchronously, then runs then(m) in a task of
// the realm (inside a JS entry); a failure rejects. b may alias a JS
// ArrayBuffer and is copied only after the size and concurrency caps pass.
func (ws *wasmState) compileLater(b []byte, reject func(js.Value), then func(*wasm.Module)) {
	n := len(b)
	switch {
	case n > wasm.MaxModuleSize:
		ws.later(func() { ws.rejectWith(reject, &wasm.CompileError{Msg: "module too large"}) })
		return
	case ws.pendingCount >= maxPendingCompiles || ws.pending+n > maxPendingCompileBytes:
		ws.later(func() {
			ws.rejectWith(reject, RangeErr("WebAssembly: too many compilations in progress"))
		})
		return
	}
	cp := bytes.Clone(b)
	ws.pending += n
	ws.pendingCount++
	w := ws.w
	ctx := w.ctx
	go func() {
		select {
		case wasmCompileSlots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		var m *wasm.Module
		var err error
		if !w.halted() {
			m, err = wasm.Compile(cp)
		}
		<-wasmCompileSlots
		if w.halted() {
			return
		}
		w.Post("wasm", func() {
			ws.pending -= n
			ws.pendingCount--
			ws.inEntry(func() {
				if err != nil {
					ws.rejectWith(reject, err)
					return
				}
				then(m)
			})
		})
	}()
}

// rejectWith rejects a promise with the JS form of err. An uncatchable
// interrupt leaves it pending (the script was terminated).
func (ws *wasmState) rejectWith(reject func(js.Value), err error) {
	err = ws.jsErr(err)
	if js.IsInterrupted(err) {
		return
	}
	reject(ws.w.ErrorValue(err))
}

// nonSharedBufferSource returns the bytes of a non-shared WebIDL
// BufferSource (aliasing the backing store; TypeError for SharedArrayBuffer
// or views on one, per WebAssembly JS API §5.1).
func (ws *wasmState) nonSharedBufferSource(c *Call, i int) []byte {
	v := c.Arg(i)
	if o := v.Object(); o != nil {
		if o.SharedBuffer() != nil {
			c.TypeError("Argument %d must be a buffer source (SharedArrayBuffer is not allowed)", i)
		}
		if vb := o.ViewedBuffer(); vb != nil && vb.SharedBuffer() != nil {
			c.TypeError("Argument %d must be a buffer source (SharedArrayBuffer view is not allowed)", i)
		}
	}
	b, ok := ws.w.bufferSource(v)
	if !ok {
		c.TypeError("Argument %d must be a buffer source", i)
	}
	return b
}

// bytesArg copies a non-shared BufferSource argument (TypeError if it is none).
func (ws *wasmState) bytesArg(c *Call, i int) []byte {
	return bytes.Clone(ws.nonSharedBufferSource(c, i))
}

// ---- errors ----

// installErrors defines CompileError, LinkError and RuntimeError: native
// error constructors (callable with or without new, subclassable) whose
// instances are Error objects.
func (ws *wasmState) installErrors() {
	w, rt := ws.w, ws.w.rt
	errCtor := ws.errorCtor.Object()
	var errProto *js.Object
	if errCtor != nil {
		if p, _ := errCtor.Get(rt, "prototype"); p.IsObject() {
			errProto = p.Object()
		}
	}
	for i, name := range []string{"CompileError", "LinkError", "RuntimeError"} {
		var self *js.Object
		ctor := rt.NewConstructor(name, 1, func(rt *js.Runtime, this js.Value, args []js.Value, nt *js.Object) (js.Value, error) {
			if nt == nil {
				nt = self
			}
			return rt.ConstructWithNewTarget(ws.errorCtor, nt, args...)
		})
		self = ctor
		if errCtor != nil {
			ctor.SetPrototype(errCtor)
		}
		proto := rt.NewObject()
		if errProto != nil {
			proto.SetPrototype(errProto)
		}
		proto.DefineDataProperty("constructor", ctor.Value(), true, false, true)
		proto.DefineDataProperty("name", js.String(name), true, false, true)
		proto.DefineDataProperty("message", js.String(""), true, false, true)
		ctor.DefineDataProperty("prototype", proto.Value(), false, false, false)
		ws.errCtors[i] = ctor
		ws.ns.DefineDataProperty(name, ctor.Value(), true, false, true)
	}
	_ = w
}

// newError returns a throwable WebAssembly.CompileError/LinkError/
// RuntimeError.
func (ws *wasmState) newError(kind int, msg string) error {
	rt := ws.w.rt
	v, err := rt.ConstructWithNewTarget(ws.errorCtor, ws.errCtors[kind], js.String(msg))
	if err != nil {
		return err
	}
	return rt.Throw(v)
}

// jsErr converts an error of the engine (or of script called by it) into
// the JS exception it throws. JS exceptions and interrupts pass unchanged.
func (ws *wasmState) jsErr(err error) error {
	rt := ws.w.rt
	switch e := err.(type) {
	case nil:
		return nil
	case *js.Exception, *js.InterruptedError:
		return err
	case *wasm.Exception:
		return ws.throwExc(e)
	case *wasm.CompileError:
		return ws.newError(wasmCompileError, e.Msg)
	case *wasm.LinkError:
		return ws.newError(wasmLinkError, e.Msg)
	case *wasm.Trap:
		msg := e.Msg
		if msg == "" {
			msg = "trap"
		}
		return ws.markUncatchable(ws.newError(wasmRuntimeError, msg))
	case *wasm.ErrInternal:
		msg := "WebAssembly internal error"
		if ws.w.opts.Debug {
			msg = e.Error()
		}
		return ws.markUncatchable(rt.NewError(js.GenericError, "%s", msg))
	case *wasmLinkErr:
		return ws.newError(wasmLinkError, e.msg)
	case *jsErr:
		return ws.w.toJSError(err)
	}
	if js.IsInterrupted(err) {
		return err
	}
	if errors.Is(err, wasm.ErrStackOverflow) {
		return ws.markUncatchable(rt.NewError(js.RangeError, "Maximum call stack size exceeded"))
	}
	if errors.Is(err, wasm.ErrMemoryLimit) {
		return ws.markUncatchable(rt.NewError(js.RangeError, "WebAssembly memory limit exceeded"))
	}
	var ce *wasm.CompileError
	var le *wasm.LinkError
	var tr *wasm.Trap
	switch {
	case errors.As(err, &ce):
		return ws.newError(wasmCompileError, ce.Msg)
	case errors.As(err, &le):
		return ws.newError(wasmLinkError, le.Msg)
	case errors.As(err, &tr):
		return ws.markUncatchable(ws.newError(wasmRuntimeError, tr.Msg))
	}
	// engine argument errors carry their JS kind as a prefix
	name, msg := splitErrName(err.Error())
	switch name {
	case "TypeError":
		return rt.NewError(js.TypeError, "%s", msg)
	case "RangeError":
		return rt.NewError(js.RangeError, "%s", msg)
	}
	return ws.w.toJSError(err)
}

// wasmLinkErr is a LinkError raised by the bindings (read the imports).
type wasmLinkErr struct{ msg string }

func (e *wasmLinkErr) Error() string { return "LinkError: " + e.msg }

// ---- values ----

var mask64 = new(big.Int).SetUint64(math.MaxUint64)

// toWasm implements ToWebAssemblyValue.
func (ws *wasmState) toWasm(v js.Value, t wasm.ValType) (wasm.Value, error) {
	rt := ws.w.rt
	switch t {
	case wasm.I32:
		f, err := rt.ToNumber(v)
		if err != nil {
			return wasm.Value{}, err
		}
		return wasm.ValueI32(toInt32(f)), nil
	case wasm.I64:
		b, err := rt.ToBigInt(v)
		if err != nil {
			return wasm.Value{}, err
		}
		var u uint64
		if b.IsInt64() {
			u = uint64(b.Int64())
		} else {
			u = new(big.Int).And(b, mask64).Uint64()
		}
		return wasm.Value{Type: wasm.I64, Bits: u}, nil
	case wasm.F32:
		f, err := rt.ToNumber(v)
		if err != nil {
			return wasm.Value{}, err
		}
		return wasm.ValueF32(float32(f)), nil
	case wasm.F64:
		f, err := rt.ToNumber(v)
		if err != nil {
			return wasm.Value{}, err
		}
		return wasm.ValueF64(f), nil
	case wasm.V128:
		return wasm.Value{}, TypeErr(wasmTypeIncompat)
	}
	if t.IsRef() {
		return ws.toWasmRef(v, t) // wasm_refs.go
	}
	return wasm.Value{}, TypeErr("type incompatibility when transforming from/to JS: unsupported value type %s", t)
}

// defaultValue implements DefaultValue(t): externref is undefined.
func (ws *wasmState) defaultValue(t wasm.ValType) wasm.Value {
	if t == wasm.ExternRef {
		return wasm.ValueExternRef(js.Undefined)
	}
	return wasm.ZeroValue(t)
}

// toJS implements ToJSValue.
func (ws *wasmState) toJS(v wasm.Value) js.Value {
	switch v.Type {
	case wasm.I32:
		return js.Number(float64(v.I32()))
	case wasm.I64:
		return js.BigInt(big.NewInt(v.I64()))
	case wasm.F32:
		return js.Number(float64(v.F32()))
	case wasm.F64:
		return js.Number(v.F64())
	}
	if v.Type.IsRef() {
		return ws.refToJS(v.Ref) // wasm_refs.go
	}
	return js.Undefined
}

// funcObj returns the Exported Function of f (cached in f.HostData).
// name is the function index as a string when known from an export.
func (ws *wasmState) funcObj(f *wasm.Func, name string) *js.Object {
	if o, ok := f.HostData.(*js.Object); ok {
		return o
	}
	if idx, ok := f.Index(); ok {
		name = strconv.FormatUint(uint64(idx), 10)
	} else if name == "" {
		name = "0"
	}
	ft := f.Type()
	o := ws.w.rt.NewFunction(name, len(ft.Params), func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		return ws.callExported(f, args)
	})
	o.SetHost(&wasmFuncHost{ws: ws, f: f})
	f.HostData = o
	return o
}

// callExported calls an exported function with JS arguments.
func (ws *wasmState) callExported(f *wasm.Func, args []js.Value) (js.Value, error) {
	ft := f.Type()
	if !jsCompatibleSig(ft) { // v128 / exnref (V8: IsJSCompatibleSignature)
		return js.Undefined, ws.jsErr(TypeErr(wasmTypeIncompat))
	}
	var buf [8]wasm.Value
	vals := buf[:0]
	if len(ft.Params) > len(buf) {
		vals = make([]wasm.Value, 0, len(ft.Params))
	}
	for i, p := range ft.Params {
		a := js.Undefined
		if i < len(args) {
			a = args[i]
		}
		v, err := ws.toWasm(a, p)
		if err != nil {
			return js.Undefined, ws.jsErr(err)
		}
		vals = append(vals, v)
	}
	res, err := f.Call(vals...)
	if err != nil {
		return js.Undefined, ws.jsErr(err)
	}
	switch len(res) {
	case 0:
		return js.Undefined, nil
	case 1:
		return ws.toJS(res[0]), nil
	}
	out := make([]js.Value, len(res))
	for i, r := range res {
		out[i] = ws.toJS(r)
	}
	return ws.w.rt.NewArray(out...).Value(), nil
}

// hostFunc creates a host function calling the JS callable fn. Script
// exceptions and conversion errors are thrown into Wasm as catchable
// exceptions (toWasmThrow); interrupts pass unchanged.
func (ws *wasmState) hostFunc(ft *wasm.FuncType, fn js.Value) *wasm.Func {
	rt := ws.w.rt
	compatible := jsCompatibleSig(ft)
	var hf *wasm.Func
	// checked converts the results: concrete and non-null reference types
	// are checked here, so a mismatch is a catchable TypeError (V8).
	checked := func(out []wasm.Value) ([]wasm.Value, error) {
		if err := hf.CheckResults(out); err != nil {
			return nil, ws.toWasmThrow(TypeErr("%s: %s", wasmTypeIncompat, jsErrMsg(err)))
		}
		return out, nil
	}
	hf = ws.st().NewHostFunc(ft, func(args []wasm.Value) ([]wasm.Value, error) {
		if !compatible {
			return nil, ws.toWasmThrow(TypeErr(wasmTypeIncompat))
		}
		jargs := make([]js.Value, len(args))
		for i, a := range args {
			jargs[i] = ws.toJS(a)
		}
		ret, err := rt.Call(fn, js.Undefined, jargs...)
		if err != nil {
			return nil, ws.toWasmThrow(err)
		}
		switch len(ft.Results) {
		case 0:
			return nil, nil
		case 1:
			v, err := ws.toWasm(ret, ft.Results[0])
			if err != nil {
				return nil, ws.toWasmThrow(err)
			}
			return checked([]wasm.Value{v})
		}
		list, err := ws.iterList(ret, len(ft.Results))
		if err != nil {
			return nil, ws.toWasmThrow(err)
		}
		if len(list) != len(ft.Results) {
			return nil, ws.toWasmThrow(TypeErr("multi-return length mismatch: expected %d values, got %d", len(ft.Results), len(list)))
		}
		out := make([]wasm.Value, len(list))
		for i, x := range list {
			v, err := ws.toWasm(x, ft.Results[i])
			if err != nil {
				return nil, ws.toWasmThrow(err)
			}
			out[i] = v
		}
		return checked(out)
	})
	return hf
}

// iterList implements IterableToList for an iterable expected to hold
// about want values (TypeError if it is not iterable or yields far more).
func (ws *wasmState) iterList(v js.Value, want int) ([]js.Value, error) {
	rt := ws.w.rt
	o, err := rt.ToObject(v)
	if err != nil {
		return nil, err
	}
	m, err := o.GetKey(rt, js.SymKey(js.SymIterator))
	if err != nil {
		return nil, err
	}
	if !m.IsCallable() {
		return nil, TypeErr("value is not iterable")
	}
	it, err := rt.Call(m, v)
	if err != nil {
		return nil, err
	}
	if !it.IsObject() {
		return nil, TypeErr("iterator is not an object")
	}
	next, err := it.Object().Get(rt, "next")
	if err != nil {
		return nil, err
	}
	limit := want + 1
	if limit < 1<<16 {
		limit = 1 << 16
	}
	var out []js.Value
	for {
		r, err := rt.Call(next, it)
		if err != nil {
			return nil, err
		}
		if !r.IsObject() {
			return nil, TypeErr("iterator result is not an object")
		}
		d, err := r.Object().Get(rt, "done")
		if err != nil {
			return nil, err
		}
		if rt.ToBoolean(d) {
			return out, nil
		}
		x, err := r.Object().Get(rt, "value")
		if err != nil {
			return nil, err
		}
		if len(out) >= limit {
			return nil, TypeErr("too many values")
		}
		out = append(out, x)
	}
}

// ---- imports and instantiation ----

// readImports implements "read the imports".
func (ws *wasmState) readImports(m *wasm.Module, importObj js.Value) ([]wasm.Extern, error) {
	rt := ws.w.rt
	imps := m.Imports()
	if len(imps) > 0 && importObj.IsUndefined() {
		return nil, TypeErr("imports argument must be present and must be an object")
	}
	if !importObj.IsUndefined() && !importObj.IsObject() {
		return nil, TypeErr("imports argument must be an object")
	}
	out := make([]wasm.Extern, 0, len(imps))
	for i := range imps {
		d := &imps[i]
		mv, err := importObj.Object().Get(rt, d.Module)
		if err != nil {
			return nil, err
		}
		if !mv.IsObject() {
			return nil, TypeErr("import #%d %q: module is not an object or function", i, d.Module)
		}
		v, err := mv.Object().Get(rt, d.Name)
		if err != nil {
			return nil, err
		}
		where := strconv.Quote(d.Module) + "." + strconv.Quote(d.Name)
		o := v.Object()
		switch d.Kind {
		case wasm.KindFunc:
			if !v.IsCallable() {
				return nil, &wasmLinkErr{"import " + where + ": function import requires a callable"}
			}
			if fh, ok := o.Host().(*wasmFuncHost); ok && fh.f.Store() == ws.st() {
				out = append(out, fh.f)
			} else {
				out = append(out, ws.hostFunc(d.Func, v))
			}
		case wasm.KindGlobal:
			if gh, ok := o.Host().(*wasmGlobalHost); ok {
				out = append(out, gh.g)
				continue
			}
			t := d.Global.Type
			if t == wasm.V128 {
				return nil, &wasmLinkErr{"import " + where + ": global import of type v128 must be a WebAssembly.Global"}
			}
			if d.Global.Mutable {
				return nil, &wasmLinkErr{"import " + where + ": imported mutable global must be a WebAssembly.Global object"}
			}
			if t.IsRef() {
				val, err := ws.toWasmRef(v, t)
				if err != nil {
					return nil, &wasmLinkErr{"import " + where + ": " + jsErrMsg(err)}
				}
				g, err := ws.st().NewGlobal(*d.Global, val)
				if err != nil {
					return nil, &wasmLinkErr{"import " + where + ": " + jsErrMsg(err)}
				}
				out = append(out, g)
				continue
			}
			if t == wasm.I64 && !v.IsBigInt() {
				return nil, &wasmLinkErr{"import " + where + ": global import must be a BigInt or WebAssembly.Global object"}
			}
			if (t == wasm.I32 || t == wasm.F32 || t == wasm.F64) && !v.IsNumber() {
				return nil, &wasmLinkErr{"import " + where + ": global import must be a number or WebAssembly.Global object"}
			}
			val, err := ws.toWasm(v, t)
			if err != nil {
				return nil, err
			}
			g, err := ws.st().NewGlobal(*d.Global, val)
			if err != nil {
				return nil, err
			}
			out = append(out, g)
		case wasm.KindMemory:
			mh, ok := o.Host().(*wasmMemoryHost)
			if !ok {
				return nil, &wasmLinkErr{"import " + where + ": memory import must be a WebAssembly.Memory object"}
			}
			out = append(out, mh.mem)
		case wasm.KindTable:
			th, ok := o.Host().(*wasmTableHost)
			if !ok {
				return nil, &wasmLinkErr{"import " + where + ": table import requires a WebAssembly.Table"}
			}
			out = append(out, th.t)
		case wasm.KindTag:
			th, ok := o.Host().(*wasmTagHost)
			if !ok {
				return nil, &wasmLinkErr{"import " + where + ": tag import requires a WebAssembly.Tag"}
			}
			out = append(out, th.t)
		default:
			return nil, &wasmLinkErr{"import " + where + ": unsupported import kind"}
		}
	}
	return out, nil
}

// instantiate instantiates m and returns its WebAssembly.Instance object.
func (ws *wasmState) instantiate(m *wasm.Module, imports []wasm.Extern) (*js.Object, error) {
	inst, err := ws.st().Instantiate(m, imports)
	if err != nil {
		return nil, err
	}
	o := ws.w.rt.NewHostObject(ws.instance.JS, nil)
	o.SetHost(&wasmInstanceHost{ws: ws, inst: inst, exports: ws.exportsObject(inst)})
	return o, nil
}

// exportsObject builds the frozen, null-prototype exports object.
func (ws *wasmState) exportsObject(inst *wasm.Instance) *js.Object {
	rt := ws.w.rt
	o := rt.NewObject()
	o.SetPrototype(nil)
	descs := inst.Module().Exports()
	for i, e := range inst.Exports() {
		var v js.Value
		switch x := e.Extern.(type) {
		case *wasm.Func:
			name := ""
			if i < len(descs) {
				name = strconv.FormatUint(uint64(descs[i].Index), 10)
			}
			v = ws.funcObj(x, name).Value()
		case *wasm.Memory:
			v = ws.memObj(x).Value()
		case *wasm.Table:
			v = ws.tableObj(x).Value()
		case *wasm.Global:
			v = ws.globalObj(x).Value()
		case *wasm.Tag:
			v = ws.tagObj(x).Value()
		default:
			v = js.Undefined
		}
		o.DefineDataProperty(e.Name, v, false, true, false)
	}
	o.SetIntegrity(rt, true)
	return o
}
