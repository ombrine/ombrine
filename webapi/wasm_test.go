package webapi_test

import (
	"encoding/hex"
	"net/url"
	"strings"
	"testing"
	"time"

	"browser/internal/csp"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// wasmM1 is m1.wat below, compiled with wat2wasm:
//
//	(module
//	  (import "env" "log" (func $log (param i32)))
//	  (import "env" "g" (global $g i32))
//	  (memory (export "mem") 1 10)
//	  (table (export "tbl") 2 funcref)
//	  (global $mg (export "mg") (mut i64) (i64.const 5))
//	  (func $add (export "add") (param i32 i32) (result i32) local.get 0 local.get 1 i32.add)
//	  (func (export "add64") (param i64 i64) (result i64) local.get 0 local.get 1 i64.add)
//	  (func (export "callLog") (param i32) local.get 0 global.get $g i32.add call $log)
//	  (func (export "grow") (param i32) (result i32) local.get 0 memory.grow)
//	  (func (export "trap") unreachable)
//	  (func (export "loop") (loop br 0))
//	  (func (export "pair") (result i32 i64) i32.const 1 i64.const 2)
//	  (func (export "store") (param i32 i32) local.get 0 local.get 1 i32.store)
//	  (func (export "load") (param i32) (result i32) local.get 0 i32.load)
//	  (elem (i32.const 0) $add)
//	  (export "log" (func $log)))
const wasmM1 = "0061736d0100000001230760017f0060027f7f017f60027e7e017e60017f017f6000006000027f7e60027f7f0002140203656e76036c6f67000003656e760167037f00030a0901020003040405060304040170000205040101010a0606017e0142050b075b0d036d656d02000374626c0100026d67030103616464000105616464363400020763616c6c4c6f6700030467726f77000404747261700005046c6f6f700006047061697200070573746f72650008046c6f61640009036c6f6700000907010041000b01010a47090700200020016a0b0700200020017c0b0900200023006a10000b0600200040000b0300000b070003400c000b0b0600410142020b0900200020013602000b070020002802000b"

// wasmPrelude defines bytes (the module) and inst() (a synchronous
// instance whose log import appends to the array logged).
const wasmPrelude = `
var bytes = new Uint8Array("` + wasmM1 + `".match(/../g).map(function(h) { return parseInt(h, 16) }));
var logged = [];
function inst(log) {
  return new WebAssembly.Instance(new WebAssembly.Module(bytes), {env: {log: log || function(x) { logged.push(x) }, g: 100}});
}
`

func wasmEnv(t *testing.T, opts ...webapitest.Options) *webapitest.Env {
	t.Helper()
	e := webapitest.New(t, "<!doctype html><body></body>", opts...)
	e.Run(wasmPrelude)
	noErrors(t, e)
	return e
}

func TestWasmNamespaceAndClasses(t *testing.T) {
	e := wasmEnv(t)
	check(t, e,
		`String(WebAssembly)`, "[object WebAssembly]",
		`Object.getOwnPropertyDescriptor(window, "WebAssembly").enumerable`, "false",
		`["validate","compile","instantiate","compileStreaming","instantiateStreaming"].map(function(k) { return typeof WebAssembly[k] + WebAssembly[k].length }).join()`,
		"function1,function1,function1,function1,function1",
		`["Module","Instance","Memory","Table","Global","Tag","Exception","CompileError","LinkError","RuntimeError"].map(function(k) { return WebAssembly[k].name }).join()`,
		"Module,Instance,Memory,Table,Global,Tag,Exception,CompileError,LinkError,RuntimeError",
		`String(new WebAssembly.Memory({initial: 0}))`, "[object WebAssembly.Memory]",
		`WebAssembly.validate(bytes) + "," + WebAssembly.validate(new Uint8Array([0, 1, 2]))`, "true,false",
		`try { WebAssembly.Module(bytes) } catch (e) { e instanceof TypeError }`, "true",
		// error classes
		`var ce = new WebAssembly.CompileError("x"); [ce instanceof Error, ce.name, ce.message, Object.getPrototypeOf(WebAssembly.LinkError) === Error, WebAssembly.RuntimeError("m") instanceof WebAssembly.RuntimeError].join()`,
		"true,CompileError,x,true,true",
		`class E extends WebAssembly.LinkError {}; new E("q") instanceof WebAssembly.LinkError`, "true",
		`try { new WebAssembly.Module(new Uint8Array([0, 97, 115, 109, 1, 0, 0, 0, 9])) } catch (e) { e instanceof WebAssembly.CompileError }`, "true",
		// static Module reflection
		`WebAssembly.Module.imports(new WebAssembly.Module(bytes)).map(function(d) { return d.module + "." + d.name + ":" + d.kind }).join()`,
		"env.log:function,env.g:global",
		`WebAssembly.Module.exports(new WebAssembly.Module(bytes)).length`, "13",
	)
	noErrors(t, e)
}

func TestWasmInstanceExports(t *testing.T) {
	e := wasmEnv(t)
	e.Run(`var i = inst(); var x = i.exports;`)
	check(t, e,
		`Object.getPrototypeOf(x) === null && Object.isFrozen(x)`, "true",
		`x.add(2, 3) + "," + x.add.name + "," + x.add.length + "," + (x.add === i.exports.add)`, "5,1,2,true",
		`typeof x.add64(1n, 2n) + ":" + x.add64(2n ** 63n - 1n, 1n)`, "bigint:-9223372036854775808",
		`try { x.add64(1, 2) } catch (e) { e instanceof TypeError }`, "true",
		`x.callLog(5); logged.join()`, "105",
		`x.pair().join()`, "1,2",
		`x.mg instanceof WebAssembly.Global && x.mg.value === 5n`, "true",
		`x.mg.value = 7n; x.mg.valueOf()`, "7",
		`x.tbl.length + ":" + (x.tbl.get(0) === x.add) + ":" + x.tbl.get(1)`, "2:true:null",
		`try { x.trap() } catch (e) { (e instanceof WebAssembly.RuntimeError) + e.message }`, "trueunreachable",
		`try { x.load(70000) } catch (e) { e instanceof WebAssembly.RuntimeError }`, "true",
		// a re-exported import is the JS function wrapped, called directly
		`x.log(1); logged.join()`, "105,1",
		// an exported function imported by another instance is used directly
		`var j = new WebAssembly.Instance(new WebAssembly.Module(bytes), {env: {log: x.log, g: 1}}); j.exports.log === x.log`, "true",
	)
	noErrors(t, e)
}

func TestWasmImportErrors(t *testing.T) {
	e := wasmEnv(t)
	check(t, e,
		`try { new WebAssembly.Instance(new WebAssembly.Module(bytes)) } catch (e) { e.constructor.name }`, "TypeError",
		`try { new WebAssembly.Instance(new WebAssembly.Module(bytes), {env: {log: 1, g: 1}}) } catch (e) { e.constructor.name }`, "LinkError",
		`try { new WebAssembly.Instance(new WebAssembly.Module(bytes), {env: {log: function(){}, g: 1n}}) } catch (e) { e.constructor.name }`, "LinkError",
		// errors thrown by imports propagate unchanged
		`var thrown = {}; try { inst(function() { throw thrown }).exports.callLog(1) } catch (e) { e === thrown }`, "true",
		// unbounded JS <-> Wasm recursion is a RangeError
		`var r; r = inst(function(n) { r.exports.callLog(n) }); try { r.exports.callLog(0) } catch (e) { e instanceof RangeError }`, "true",
	)
	noErrors(t, e)
}

func TestWasmMemoryGrowDetach(t *testing.T) {
	e := wasmEnv(t)
	e.Run(`var x = inst().exports; var b0 = x.mem.buffer;`)
	check(t, e,
		`b0 === x.mem.buffer && b0.byteLength`, "65536",
		`x.store(8, 0x01020304); new Uint8Array(x.mem.buffer)[8]`, "4",
		`try { b0.transfer() } catch (e) { e instanceof TypeError }`, "true",
		`try { postMessage("m", "*", [b0]); "sent" } catch (e) { e.constructor.name }`, "TypeError",
		`try { structuredClone(x.mem) } catch (e) { e.name }`, "DataCloneError",
		// memory.grow in code detaches the old buffer
		`x.grow(1) + ":" + b0.byteLength + ":" + b0.detached + ":" + x.mem.buffer.byteLength`, "1:0:true:131072",
		// Memory.grow too, even by 0 pages
		`var b1 = x.mem.buffer; x.mem.grow(0) + ":" + b1.detached + ":" + (x.mem.buffer !== b1)`, "2:true:true",
		`new Uint8Array(x.mem.buffer)[8]`, "4",
		`try { x.mem.grow(100) } catch (e) { e instanceof RangeError }`, "true",
		`var m = new WebAssembly.Memory({initial: 1, maximum: 2}); m.grow(1) + ":" + m.buffer.byteLength`, "1:131072",
		`try { new WebAssembly.Memory({initial: 70000}) } catch (e) { e instanceof RangeError }`, "true",
		`try { new WebAssembly.Memory({}) } catch (e) { e instanceof TypeError }`, "true",
	)
	noErrors(t, e)
}

func TestWasmTableGlobal(t *testing.T) {
	e := wasmEnv(t)
	check(t, e,
		`var t = new WebAssembly.Table({element: "externref", initial: 2}, "v"); t.get(1) + ":" + t.grow(1) + ":" + t.length + ":" + t.get(2)`, "v:2:3:undefined",
		`t.set(0, null); t.get(0)`, "null",
		`try { t.get(9) } catch (e) { e instanceof RangeError }`, "true",
		`var ft = new WebAssembly.Table({element: "anyfunc", initial: 1}); try { ft.set(0, function() {}) } catch (e) { e instanceof TypeError }`, "true",
		`ft.set(0, inst().exports.add); ft.get(0)(4, 5)`, "9",
		`var g = new WebAssembly.Global({value: "i32"}, 42.9); g.value`, "42",
		`try { g.value = 1 } catch (e) { e instanceof TypeError }`, "true",
		`var gm = new WebAssembly.Global({value: "f32", mutable: true}); gm.value = 0.1; gm.value`, "0.10000000149011612",
		`new WebAssembly.Global({value: "i64"}).value`, "0",
		`typeof new WebAssembly.Global({value: "externref"}).value`, "undefined",
		// An explicit undefined initial value counts as missing (WebIDL).
		`new WebAssembly.Global({value: "i64"}, undefined).value === 0n`, "true",
		`new WebAssembly.Table({element: "anyfunc", initial: 1}, undefined).get(0)`, "null",
		`var gt = new WebAssembly.Table({element: "anyfunc", initial: 0}); gt.grow(1, undefined); gt.get(0)`, "null",
		`var tg = new WebAssembly.Tag({parameters: ["i32", "f64"]}); var ex = new WebAssembly.Exception(tg, [1, 2.5]); ex.getArg(tg, 1) + ":" + ex.is(tg)`, "2.5:true",
	)
	noErrors(t, e)
}

func TestWasmAsync(t *testing.T) {
	e := wasmEnv(t)
	e.Run(`var log = [];
WebAssembly.compile(bytes).then(function(m) { log.push("compile:" + (m instanceof WebAssembly.Module)) });
WebAssembly.instantiate(bytes, {env: {log: function() {}, g: 1}}).then(function(r) { log.push("inst:" + r.instance.exports.add(1, 1)) });
WebAssembly.instantiate(new WebAssembly.Module(bytes), {env: {log: function() {}, g: 1}}).then(function(i) { log.push("mod:" + (i instanceof WebAssembly.Instance)) });
WebAssembly.compile(new Uint8Array(4)).catch(function(e) { log.push("bad:" + e.name) });
WebAssembly.instantiate(bytes).catch(function(e) { log.push("noimp:" + e.name) });
WebAssembly.compile(42).catch(function(e) { log.push("arg:" + e.name) });
log.push("sync");`)
	if !e.WaitJS(5*time.Second, "log.length >= 7") {
		t.Fatalf("log: %s", e.String("log.join()"))
	}
	e.Expect(`log.sort().join()`, "arg:TypeError,bad:CompileError,compile:true,inst:2,mod:true,noimp:TypeError,sync")
	noErrors(t, e)
}

func TestWasmInfiniteLoopTimeLimit(t *testing.T) {
	e := wasmEnv(t, webapitest.Options{Window: webapi.Options{TimeLimit: 100 * time.Millisecond}})
	start := time.Now()
	e.Run(`window.before = 1; inst().exports.loop();`)
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Wasm loop not stopped by the time limit (%v)", d)
	}
	if !strings.Contains(e.ConsoleText(), "Script terminated") {
		t.Errorf("console: %s", e.ConsoleText())
	}
	// not catchable, and the page stays usable
	e.Run(`window.caught = false; try { inst().exports.loop() } catch (e) { window.caught = true }`)
	e.Expect(`window.caught`, "false")
	e.Expect(`inst().exports.add(1, 2)`, "3")
	// The interrupted instance is left trapped, not re-entered half-updated.
	e.Run(`window.kept = inst(); kept.exports.loop();`)
	e.Expect(`try { kept.exports.add(1, 2) } catch (e) { e instanceof WebAssembly.RuntimeError }`, "true")
	e.Expect(`inst().exports.add(1, 2)`, "3")
}

// cspListHost provides a parsed list (webapi.CSPHost), as the engine does.
type cspListHost struct {
	*webapitest.Host
	l *csp.List
}

func (h *cspListHost) CSPList() *csp.List { return h.l }

func TestWasmCSPList(t *testing.T) {
	self := csp.SelfOf(&url.URL{Scheme: "https", Host: "example.test"})
	for _, tc := range []struct {
		policy string
		ok     bool
	}{
		{"script-src 'self'", false},
		{"default-src 'none'", false},
		{"script-src 'self' 'wasm-unsafe-eval'", true},
		{"default-src 'none'; script-src 'unsafe-eval'", true},
		{"img-src 'none'", true},
	} {
		l := csp.NewList(csp.ParseHeader(tc.policy, csp.Enforce, self)...)
		e := wasmEnv(t, webapitest.Options{WrapHost: func(h *webapitest.Host) webapi.Host {
			return &cspListHost{Host: h, l: l}
		}})
		want := "ok"
		if !tc.ok {
			want = "CompileError"
		}
		e.Expect(`try { new WebAssembly.Module(bytes); "ok" } catch (e) { e.name }`, want)
	}
}

// A Module serializes for messages only: storage paths throw DataCloneError.
func TestWasmModuleNotForStorage(t *testing.T) {
	e := wasmEnv(t)
	e.Run(`var m = new WebAssembly.Module(bytes), got = [];
try { history.pushState([m], ""); got.push("no") } catch (e) { got.push(e.name) }
try { new Notification("x", {data: {m: m}}); got.push("no") } catch (e) { got.push(e.name) }
got.push(structuredClone(m) instanceof WebAssembly.Module);`)
	e.Expect("got.join()", "DataCloneError,DataCloneError,true")
}

func TestWasmCSP(t *testing.T) {
	for _, tc := range []struct {
		policy string
		ok     bool
	}{
		{"script-src 'self'", false},
		{"default-src 'none'", false},
		{"script-src 'self' 'wasm-unsafe-eval'", true},
		{"default-src 'none'; script-src 'unsafe-eval'", true},
		{"img-src 'none'", true},
		{"script-src 'self', img-src *", false},
	} {
		e := wasmEnv(t, webapitest.Options{WrapHost: func(h *webapitest.Host) webapi.Host {
			self := csp.SelfOf(&url.URL{Scheme: "https", Host: "example.test"})
			return &cspListHost{Host: h, l: csp.NewList(csp.ParseHeader(tc.policy, csp.Enforce, self)...)}
		}})
		want := "ok"
		if !tc.ok {
			want = "CompileError"
		}
		e.Expect(`try { new WebAssembly.Module(bytes); "ok" } catch (e) { e.name }`, want)
		e.Run(`var log = []; document.addEventListener("securitypolicyviolation", function(e) { log.push(e.blockedURI + " " + e.effectiveDirective) });
WebAssembly.compile(bytes).then(function() { log.push("ok") }, function(e) { log.push(e.name) });`)
		n := "1"
		if !tc.ok {
			n = "3"
		}
		e.WaitJS(5*time.Second, "log.length >= "+n)
		if tc.ok {
			e.Expect(`log.join()`, "ok")
		} else {
			e.Expect(`log.sort().join()`, "CompileError,wasm-eval script-src,wasm-eval script-src")
		}
		e.Expect(`WebAssembly.validate(bytes)`, "true")
	}
}

func TestWasmWorkerModuleClone(t *testing.T) {
	m1, _ := hex.DecodeString(wasmM1)
	s := newWorkerServer(t, map[string]string{
		"/w.js": js + "\n" + `
onmessage = function(e) {
  var m = e.data;
  var i = new WebAssembly.Instance(m, {env: {log: function() {}, g: 0}});
  postMessage({r: i.exports.add(20, 22), m: m, ok: m instanceof WebAssembly.Module});
};`,
		"/m.wasm":   "application/wasm\n" + string(m1),
		"/bad.wasm": "application/octet-stream\n" + string(m1),
	})
	e := workerEnv(t, s)
	e.Run(wasmPrelude + `var log = [];
var w = new Worker("/w.js");
w.onmessage = function(e) { log.push(e.data.r + ":" + e.data.ok + ":" + (e.data.m instanceof WebAssembly.Module)) };
w.postMessage(new WebAssembly.Module(bytes));
WebAssembly.instantiateStreaming(fetch("/m.wasm"), {env: {log: function() {}, g: 0}}).then(function(r) { log.push("stream:" + r.instance.exports.add(1, 2)) }, function(e) { log.push("stream-err:" + e) });
WebAssembly.compileStreaming(fetch("/bad.wasm")).catch(function(e) { log.push("mime:" + e.name) });`)
	got := waitLog(t, e, 3)
	for _, want := range []string{"42:true:true", "stream:3", "mime:TypeError"} {
		if !strings.Contains(got, want) {
			t.Errorf("log %q lacks %q (console %s)", got, want, e.ConsoleText())
		}
	}
}

// wasmEH and wasmGC are built with WPT's wasm-module-builder.js (no text
// tool here handles the EH and GC proposals together).
//
// wasmEH imports m.f (func), m.g (func (param v128)), m.tag (tag (param
// i32)) and m.jstag (tag (param externref)), defines tag $l exported as
// "ltag" and exports: callF (call f); catchAll (try call f catch_all ->
// 1, else 0); catchJS (try call f catch jstag -> the externref, else
// null); rethrowAll (try call f catch_all rethrow); catchT (try call f
// catch tag -> the i32, else -1); throwL (param i32) (throw $l); throwJS
// (param externref) (throw jstag); callV (try call g(v128.const 0)
// catch_all -> 1, else 0); v128ret (result v128).
const wasmEH = "0061736d0100000001360e60000060017b0060017f0060016f0060017f006000006000017f6000016f6000006000017f60017f0060016f006000017f6000017b022104016d01660000016d01670001016d03746167040002016d056a73746167040003030a0905060708090a0b0c0d0d0301000407600a046c74616704020563616c6c460002086361746368416c6c00030763617463684a5300040a72657468726f77416c6c0005066361746368540006067468726f774c0007077468726f774a5300080563616c6c5600090776313238726574000a0a7c09040010000b0d00064010001941010f0b41000b0c000640100007010f0bd06f0b0a00064010001909000b0b0c000640100007000f0b417f0b0600200008020b0600200008010b1f000640fd0c0000000000000000000000000000000010011941010f0b41000b1400fd0c000000000000000000000000000000000b0057046e616d65015009020563616c6c4603086361746368416c6c040763617463684a53050a72657468726f77416c6c060663617463685407067468726f774c08077468726f774a53090563616c6c560a0776313238726574"

// wasmGC: types $s (struct (mut i32)), $a (array (mut i32)), $ft (func),
// imports m.h (func (result (ref $s))), exports callH (try_table call h
// catch_all -> 1, else 0), makeStruct (ref $s){42}, makeArray (ref $a)
// [7 7 7], structArg (param (ref $s)) (result i32), makeI31 (param i32)
// (result i31ref),
// getI31 (param (ref i31)) (result i32) (i31.get_s), anyId (param anyref)
// (result anyref), eqArg (param eqref), isI31Any (param anyref) (ref.test
// i31), isI31Extern / isStructExtern (param externref) (any.convert_extern,
// ref.test i31 / struct), nofunc (param nullfuncref), typedFunc (param
// (ref $ft)), vv (func), iv (func (result i32)),
// exnret (result exnref), global anyg (mut anyref) and table eqt (2 eqref).
const wasmGC = "0061736d0100000001641550005f017f0150005e7f016000006000017f60000164006000016400600001640160016400017f60017f016c6001646c017f60016e016e60016d0060016e017f60016f017f60016f017f60016373006001640200600001696000017f6000006000017f020701016d0168000403111005060708090a0b0c0d0e0f1011121314040501636d00020606016e01d06e0b07b001120a6d616b655374727563740001096d616b6541727261790002097374727563744172670003076d616b65493331000406676574493331000505616e79496400060565714172670007086973493331416e7900080b697349333145787465726e00090e697353747275637445787465726e000a066e6f66756e63000b09747970656446756e63000c0665786e726574000d0563616c6c48000e027676000f026976001004616e796703000365717401000a75100700412afb00000b090041034107fb06010b08002000fb0200000b06002000fb1c0b06002000fb1d0b040020000b02000b07002000fb146c0b09002000fb1afb146c0b09002000fb1afb146b0b02000b02000b0400d0690b130002401f4001020010001a41000f0b0b41010b02000b040041010b009b01046e616d6501930110010a6d616b6553747275637402096d616b654172726179030973747275637441726704076d616b6549333105066765744933310605616e7949640705657141726708086973493331416e79090b697349333145787465726e0a0e697353747275637445787465726e0b066e6f66756e630c09747970656446756e630d0665786e7265740e0563616c6c480f02767610026976"

const wasmHexFn = `function wasmHex(h) { return new Uint8Array(h.match(/../g).map(function(x) { return parseInt(x, 16) })) }
`

const wasmEHPrelude = wasmHexFn + `
var jsT = new WebAssembly.Tag({parameters: ["i32"]});
var thrower = function() {};
var eh = new WebAssembly.Instance(new WebAssembly.Module(wasmHex("` + wasmEH + `")),
  {m: {f: function() { thrower() }, g: function() {}, tag: jsT, jstag: WebAssembly.JSTag}}).exports;
`

func TestWasmExceptionInterop(t *testing.T) {
	e := wasmEnv(t)
	e.Run(wasmEHPrelude)
	noErrors(t, e)
	check(t, e,
		`WebAssembly.JSTag === WebAssembly.JSTag && WebAssembly.JSTag instanceof WebAssembly.Tag`, "true",
		`try { new WebAssembly.Exception(WebAssembly.JSTag, [1]) } catch (e) { e.constructor.name }`, "TypeError",
		// JS exceptions are catchable by catch_all and catch $JSTag, and
		// rethrow as the same value
		`thrower = function() { throw {} }; eh.catchAll()`, "1",
		`var o = {}; thrower = function() { throw o }; eh.catchJS() === o`, "true",
		`thrower = function() { throw "s" }; eh.catchJS()`, "s",
		`thrower = function() { throw null }; eh.catchJS()`, "null",
		`thrower = function() { throw o }; try { eh.rethrowAll() } catch (e) { e === o }`, "true",
		`thrower = function() { null.x }; eh.catchAll()`, "1",
		`thrower = function() { throw new WebAssembly.RuntimeError("x") }; eh.catchAll()`, "1",
		// a WebAssembly.Exception is caught by its tag, and keeps its identity
		`var x = new WebAssembly.Exception(jsT, [7]); thrower = function() { throw x }; eh.catchT()`, "7",
		`try { eh.rethrowAll() } catch (e) { e === x }`, "true",
		`var y = new WebAssembly.Exception(new WebAssembly.Tag({parameters: ["i32"]}), [1]); thrower = function() { throw y }; try { eh.catchT() } catch (e) { e === y }`, "true",
		// Wasm exceptions escaping to JS
		`try { eh.throwL(5) } catch (e) { [e instanceof WebAssembly.Exception, e.is(eh.ltag), e.getArg(eh.ltag, 0), e.is(jsT), e.stack].join() }`, "true,true,5,false,",
		`var ex1; try { eh.throwL(1) } catch (e) { ex1 = e }; thrower = function() { throw ex1 }; try { eh.rethrowAll() } catch (e) { e === ex1 }`, "true",
		`var z = {}; try { eh.throwJS(z) } catch (e) { e === z }`, "true",
		// traps and stack overflows stay uncatchable after crossing JS (V8)
		`thrower = function() { inst().exports.trap() }; try { eh.catchAll() } catch (e) { e instanceof WebAssembly.RuntimeError }`, "true",
		`thrower = function() { try { inst().exports.trap() } catch (e) { throw e } }; try { eh.catchAll() } catch (e) { e.message }`, "unreachable",
		// v128 / exnref at the boundary
		`eh.callV()`, "1",
		`try { eh.v128ret() } catch (e) { e.constructor.name }`, "TypeError",
		`var tv = new WebAssembly.Tag({parameters: ["v128"]}); try { new WebAssembly.Exception(tv, [0]) } catch (e) { e.constructor.name }`, "TypeError",
		`try { new WebAssembly.Exception(new WebAssembly.Tag({parameters: ["exnref"]}), [null]) } catch (e) { e.constructor.name }`, "TypeError",
		// array-likes, options
		`var ta = new WebAssembly.Tag({parameters: {length: 2, 0: "f64", 1: "externref"}}); new WebAssembly.Exception(ta, {length: 2, 0: 1.5, 1: "v"}).getArg(ta, 1)`, "v",
		`try { new WebAssembly.Exception(ta, [1]) } catch (e) { e.constructor.name }`, "TypeError",
		`try { new WebAssembly.Tag({parameters: ["i32", "u32"]}) } catch (e) { e.constructor.name }`, "TypeError",
		`typeof new WebAssembly.Exception(jsT, [1], {traceStack: true}).stack + typeof new WebAssembly.Exception(jsT, [1]).stack`, "stringundefined",
		`try { new WebAssembly.Exception(jsT, [1]).getArg(jsT, 1) } catch (e) { e.constructor.name }`, "RangeError",
		`try { new WebAssembly.Exception(jsT, [1]).getArg(ta, 0) } catch (e) { e.constructor.name }`, "TypeError",
	)
	noErrors(t, e)
}

// An interrupt (the script time limit) inside a JS import is not caught by
// catch_all.
func TestWasmExceptionInterrupt(t *testing.T) {
	e := wasmEnv(t, webapitest.Options{Window: webapi.Options{TimeLimit: 100 * time.Millisecond}})
	e.Run(wasmEHPrelude)
	start := time.Now()
	e.Run(`window.r = "none"; thrower = function() { for (;;) {} }; window.r = eh.catchAll();`)
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("not interrupted (%v)", d)
	}
	e.Expect(`window.r`, "none")
	if !strings.Contains(e.ConsoleText(), "Script terminated") {
		t.Errorf("console: %s", e.ConsoleText())
	}
}

func TestWasmGCValues(t *testing.T) {
	e := wasmEnv(t)
	e.Run(wasmHexFn + `var hres = function() { return null }; var g = new WebAssembly.Instance(new WebAssembly.Module(wasmHex("` + wasmGC + `")), {m: {h: function() { return hres() }}}).exports; var s = g.makeStruct(), a = g.makeArray();`)
	noErrors(t, e)
	check(t, e,
		// opaque GC objects, one JS object per Go object
		`[typeof s, Object.getPrototypeOf(s), Object.isExtensible(s), Object.keys(a).length, s.foo, JSON.stringify(a)].join()`, "object,,false,0,,{}",
		`(function() { "use strict"; try { s.x = 1 } catch (e) { return e.constructor.name } })()`, "TypeError",
		`g.anyId(s) === s && g.anyId(a) === a && g.structArg(s)`, "42",
		`try { g.structArg(a) } catch (e) { e.constructor.name }`, "TypeError",
		`try { g.structArg({}) } catch (e) { e.constructor.name }`, "TypeError",
		// i31ref
		`[g.makeI31(42), g.makeI31(2 ** 30), g.makeI31(2 ** 31 - 1), g.getI31(-5)].join()`, "42,-1073741824,-1,-5",
		`try { g.getI31(2 ** 30) } catch (e) { e.constructor.name }`, "TypeError",
		`try { g.getI31(1.5) } catch (e) { e.constructor.name }`, "TypeError",
		`try { g.getI31(null) } catch (e) { e.constructor.name }`, "TypeError",
		// anyref: numbers in i31 range are i31ref, other values host references
		`[g.isI31Any(5), g.isI31Any(2 ** 30), g.isI31Any(-0), g.isI31Any("x"), g.isI31Any(s)].join()`, "1,0,0,0,0",
		`var o = {}; [g.anyId(o) === o, g.anyId(2 ** 31), Object.is(g.anyId(-0), -0), g.anyId("x"), g.anyId(null), g.anyId(undefined)].join()`, "true,2147483648,true,x,,",
		`[g.isI31Extern(7), g.isI31Extern({}), g.isStructExtern(s), g.isStructExtern(a)].join()`, "1,0,1,0",
		`try { g.eqArg("x") } catch (e) { e.constructor.name }`, "TypeError",
		`g.eqArg(s); g.eqArg(3); g.eqArg(null); "ok"`, "ok",
		// null and typed function references
		`g.nofunc(null); try { g.nofunc(g.vv) } catch (e) { e.constructor.name }`, "TypeError",
		`g.typedFunc(g.vv); try { g.typedFunc(g.iv) } catch (e) { e.constructor.name }`, "TypeError",
		`try { g.typedFunc(function() {}) } catch (e) { e.constructor.name }`, "TypeError",
		// globals and tables of GC types
		`g.anyg.value = s; var r1 = g.anyg.value === s; g.anyg.value = 3; r1 + ":" + g.anyg.value`, "true:3",
		`g.eqt.set(0, 9); g.eqt.set(1, s); g.eqt.get(0) + ":" + (g.eqt.get(1) === s)`, "9:true",
		`try { g.eqt.set(0, "x") } catch (e) { e.constructor.name }`, "TypeError",
		`try { g.exnret() } catch (e) { e.constructor.name }`, "TypeError",
		// import results of concrete types are checked: a mismatch is a
		// catchable TypeError
		`[g.callH(), (hres = function() { return a }, g.callH()), (hres = function() { return s }, g.callH()), (hres = function() { return 1 }, g.callH())].join()`, "1,1,0,1",
		`try { new WebAssembly.Global({value: "funcref"}) } catch (e) { e.constructor.name }`, "TypeError",
		// constructors accept Chromium's type names
		`new WebAssembly.Global({value: "anyref"}, "q").value + ":" + new WebAssembly.Global({value: "i31ref"}).value`, "q:null",
		`try { new WebAssembly.Global({value: "v128"}) } catch (e) { e.constructor.name }`, "TypeError",
		`var ge = new WebAssembly.Global({value: "exnref"}); try { ge.value } catch (e) { e.constructor.name }`, "TypeError",
		`try { new WebAssembly.Global({value: "eqref"}, "x") } catch (e) { e.constructor.name }`, "TypeError",
		`new WebAssembly.Table({element: "anyref", initial: 1}).get(0)`, "null",
		`new WebAssembly.Table({element: "structref", initial: 1}, s).get(0) === s`, "true",
		`try { new WebAssembly.Table({element: "exnref", initial: 1}) } catch (e) { e.constructor.name }`, "TypeError",
		// table64
		`var t64 = new WebAssembly.Table({element: "anyref", initial: 2n, maximum: 5n, address: "i64"}); [typeof t64.length, t64.length, t64.grow(1n, 4), t64.get(2n)].join()`, "bigint,2,2,4",
		`try { t64.get(1) } catch (e) { e.constructor.name }`, "TypeError",
		`try { t64.grow(-1n) } catch (e) { e.constructor.name }`, "TypeError",
		`try { new WebAssembly.Table({element: "anyref", initial: 1, address: "i16"}) } catch (e) { e.constructor.name }`, "TypeError",
		// memory64
		`var m64 = new WebAssembly.Memory({initial: 1n, maximum: 3n, address: "i64"}); [m64.grow(1n), typeof m64.grow(0n), m64.buffer.byteLength].join()`, "1,bigint,131072",
		`try { m64.grow(1) } catch (e) { e.constructor.name }`, "TypeError",
		`try { m64.grow(2n) } catch (e) { e.constructor.name }`, "RangeError",
		`try { new WebAssembly.Memory({initial: 1n}) } catch (e) { e.constructor.name }`, "TypeError",
		`try { new WebAssembly.Memory({initial: 262145n, address: "i64"}) } catch (e) { e.constructor.name }`, "RangeError",
	)
	noErrors(t, e)
}
