package webapi

// WebAssembly.compileStreaming / instantiateStreaming (Web API §3) and the
// CSP gate on Wasm compilation (CSP3 "EnsureCSPDoesNotBlockWasmByteCompilation").

import (
	"bytes"
	"strings"

	"browser/js"
	"browser/wasm"
)

// cspCheck implements HostEnsureCanCompileWasmBytes (CSP3
// "EnsureCSPDoesNotBlockWasmByteCompilation") against the window's CSP
// list (CSPHost): script-src, else default-src, must allow
// 'wasm-unsafe-eval' or 'unsafe-eval'. Every violation fires a
// securitypolicyviolation event (blockedURI "wasm-eval"); report-only
// ones are logged, enforced ones are not (Chromium) and the compilation
// throws a CompileError whose message starts with api ("WebAssembly.Module()").
func (ws *wasmState) cspCheck(api string) error {
	l := ws.w.CSPList()
	if l.Empty() {
		return nil
	}
	r := l.CheckWasmEval()
	if len(r.Violations) > 0 {
		file, line, col := ws.w.cspScriptLocation()
		ws.w.ReportCSP(r.Violations, nil, file, line, col)
	}
	if r.Allowed {
		return nil
	}
	return ws.newError(wasmCompileError, api+": Compiling or instantiating WebAssembly module violates the following Content Security policy directive because 'unsafe-eval' is not an allowed source of script in the following Content Security Policy directive: \""+cspBlockedDirective(r.Violations)+"\".")
}

func (ws *wasmState) installStreaming() {
	rt := ws.w.rt
	ws.nsMethod("compileStreaming", 1, true, func(c *Call) js.Value {
		c.Need(1)
		p, resolve, reject := rt.NewPromise()
		ws.whenResponseBytes("WebAssembly.compileStreaming()", c.Arg(0), reject, func(b []byte) {
			ws.compileLater(b, reject, func(m *wasm.Module) {
				resolve(ws.newModuleObject(m).Value())
			})
		})
		return p.Value()
	})
	ws.nsMethod("instantiateStreaming", 1, true, func(c *Call) js.Value {
		c.Need(1)
		importObj := c.Arg(1)
		p, resolve, reject := rt.NewPromise()
		ws.whenResponseBytes("WebAssembly.instantiateStreaming()", c.Arg(0), reject, func(b []byte) {
			ws.compileLater(b, reject, func(m *wasm.Module) {
				ws.instantiateSource(m, importObj, resolve, reject)
			})
		})
		return p.Value()
	})
}

// whenResponseBytes implements "compile a potential WebAssembly response"
// up to the bytes: source is a Response or a promise of one; the response
// must have Content-Type application/wasm, be CORS-same-origin and ok,
// and its body is consumed as an ArrayBuffer. Failures reject. api names
// the calling function in a CSP CompileError.
func (ws *wasmState) whenResponseBytes(api string, source js.Value, reject func(js.Value), onBytes func([]byte)) {
	w, rt := ws.w, ws.w.rt
	src, resolveSrc, _ := rt.NewPromise()
	resolveSrc(source)
	fail := func(err error) (js.Value, error) {
		ws.rejectWith(reject, err)
		return js.Undefined, nil
	}
	onReject := rt.NewFunction("", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		r := js.Undefined
		if len(args) > 0 {
			r = args[0]
		}
		reject(r)
		return js.Undefined, nil
	})
	onBody := rt.NewFunction("", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		var b []byte
		if len(args) > 0 {
			if o := args[0].Object(); o != nil {
				if d, ok := o.ArrayBufferBytes(); ok {
					b = bytes.Clone(d)
				}
			}
		}
		onBytes(b)
		return js.Undefined, nil
	})
	onResponse := rt.NewFunction("", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		var r *response
		if len(args) > 0 {
			r, _ = args[0].Object().Host().(*response)
		}
		if r == nil {
			return fail(TypeErr("WebAssembly: Argument 0 must be provided and must be a Response"))
		}
		var ct string
		ok := false
		if r.nr != nil && r.nr.header != nil {
			ct, ok = r.nr.header.getRaw("content-type")
		}
		if !ok || !strings.EqualFold(strings.Trim(ct, " \t"), "application/wasm") {
			return fail(TypeErr("WebAssembly: Incorrect response MIME type. Expected 'application/wasm'."))
		}
		switch r.nr.typ {
		case "basic", "cors", "default", "":
		default:
			return fail(TypeErr("WebAssembly: Response is not CORS-same-origin"))
		}
		if r.nr.status < 200 || r.nr.status > 299 {
			return fail(TypeErr("WebAssembly: HTTP status code is not ok"))
		}
		if err := ws.cspCheck(api); err != nil {
			return fail(err)
		}
		bp := w.consumeBody(&r.body, r.nr.header, "arrayBuffer")
		if _, err := rt.Call(ws.then, bp, onBody.Value(), onReject.Value()); err != nil {
			if js.IsInterrupted(err) {
				return js.Undefined, err
			}
			return fail(err)
		}
		return js.Undefined, nil
	})
	if _, err := rt.Call(ws.then, src.Value(), onResponse.Value(), onReject.Value()); err != nil {
		if js.IsInterrupted(err) {
			panic(throwSignal{err: err})
		}
		ws.rejectWith(reject, err)
	}
}
