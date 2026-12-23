package webapi_test

import (
	"runtime"
	"testing"
	"time"

	"browser/webapi/webapitest"
)

func msgEnv(t *testing.T, url string) *webapitest.Env {
	t.Helper()
	e := webapitest.New(t, "<!doctype html><body><div id=d></div></body>", webapitest.Options{URL: url})
	t.Cleanup(e.W.Close)
	return e
}

func TestMessageChannelPingPong(t *testing.T) {
	e := msgEnv(t, "http://a.test/")
	e.Run(`var log = []; var mc = new MessageChannel();
mc.port1.onmessage = function(e) { log.push("p1:" + e.data); if (e.data < 5) mc.port1.postMessage(e.data + 1); };
mc.port2.onmessage = function(e) { log.push("p2:" + e.data + ":" + (e.target === mc.port2) + ":" + e.origin + ":" + e.source + ":" + e.ports.length); mc.port2.postMessage(e.data + 1); };
mc.port1.postMessage(0);
log.push("sync");`)
	if got := waitLog(t, e, 7); got != "sync,p2:0:true::null:0,p1:1,p2:2:true::null:0,p1:3,p2:4:true::null:0,p1:5" {
		t.Errorf("got %s", got)
	}
}

func TestMessagePortSemantics(t *testing.T) {
	e := msgEnv(t, "http://a.test/")
	e.Run(`var log = [];
// addEventListener needs start(); messages wait in the queue meanwhile
var a = new MessageChannel();
a.port2.addEventListener("message", function(e) { log.push("a:" + e.data) });
a.port1.postMessage(1); a.port1.postMessage(2);
setTimeout(function() { log.push("start"); a.port2.start(); }, 20);
// close drops later messages and disentangles
var b = new MessageChannel();
b.port2.onmessage = function(e) { log.push("b:" + e.data) };
b.port1.postMessage("x"); b.port1.close(); b.port1.postMessage("y");
// a port transferred to this window via window.postMessage
var c = new MessageChannel();
window.onmessage = function(e) {
  var p = e.ports[0];
  log.push("win:" + e.data.tag + ":" + (e.data.p === p) + ":" + Object.isFrozen(e.ports) + ":" + (p !== c.port2));
  p.onmessage = function(ev) { log.push("moved:" + ev.data) };
};
c.port1.postMessage("queued-in-transit");
postMessage({tag: "t", p: c.port2}, "*", [c.port2]);
try { c.port2.postMessage("detached") } catch (e) { log.push("threw") }
try { a.port1.postMessage(1, [a.port1]) } catch (e) { log.push("src:" + e.name) }
try { postMessage(c.port2, "*", [c.port2]) } catch (e) { log.push("neutered:" + e.name) }
try { a.port1.postMessage(a.port2) } catch (e) { log.push("untransferred:" + e.name) }
try { a.port1.postMessage(1, {transfer: [a.port2, a.port2]}) } catch (e) { log.push("dup:" + e.name) }
`)
	waitLog(t, e, 7)
	e.Advance(30 * time.Millisecond) // the start() timer
	got := waitLog(t, e, 10)
	want := "src:DataCloneError,neutered:DataCloneError,untransferred:DataCloneError,dup:DataCloneError,b:x,win:t:true:true:true,moved:queued-in-transit,start,a:1,a:2"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestMessageChannelTransferTargetPort(t *testing.T) {
	// transferring the entangled target port through itself loses the channel
	e := msgEnv(t, "http://a.test/")
	e.Run(`var log = []; var mc = new MessageChannel();
mc.port2.onmessage = function(e) { log.push("got") };
mc.port1.postMessage("doomed", [mc.port2]);
mc.port1.postMessage("after");
setTimeout(function() { log.push("end") }, 0);`)
	e.Advance(10 * time.Millisecond)
	if got := waitLog(t, e, 1); got != "end" {
		t.Errorf("got %s", got)
	}
}

func TestStructuredCloneEdgeCases(t *testing.T) {
	e := msgEnv(t, "http://a.test/")
	cases := []struct{ expr, want string }{
		// cycles and shared references survive
		{`(function(){var o={n:1};o.self=o;o.arr=[o];var c=structuredClone(o);return [c!==o,c.self===c,c.arr[0]===c].join()})()`, "true,true,true"},
		{`(function(){var s={};var c=structuredClone([s,s]);return c[0]===c[1]})()`, "true"},
		{`(function(){var m=new Map();m.set(m,m);var c=structuredClone(m);return c.get(c)===c})()`, "true"},
		// types
		{`(function(){var c=structuredClone({d:new Date(5),r:/a+/gi,s:new Set([1,"x"]),b:Object(1n),n:-0,u:undefined,big:12345678901234567890n});return [c.d.getTime(),String(c.r),c.r.lastIndex,[...c.s].join("|"),typeof c.b,Object.is(c.n,-0),"u" in c,c.big].join()})()`, "5,/a+/gi,0,1|x,object,true,true,12345678901234567890"},
		{`(function(){var e=new RangeError("m",{cause:"c"});e.extra=1;var c=structuredClone(e);return [c instanceof RangeError,c.message,c.cause,"extra" in c].join()})()`, "true,m,c,false"},
		{`(function(){var b=new ArrayBuffer(8);var v=new Uint16Array(b,2,2);v[0]=7;var c=structuredClone({b,v});return [c.v.buffer===c.b,c.v.byteOffset,c.v.length,c.v[0]].join()})()`, "true,2,2,7"},
		{`(function(){var e=new DOMException("msg","AbortError");var c=structuredClone(e);return [c instanceof DOMException,c.name,c.message,c.code].join()})()`, "true,AbortError,msg,20"},
		// transfer detaches the buffer
		{`(function(){var b=new ArrayBuffer(4);new Uint8Array(b)[0]=9;var c=structuredClone(b,{transfer:[b]});return [b.byteLength,c.byteLength,new Uint8Array(c)[0]].join()})()`, "0,4,9"},
		{`(function(){var b=new ArrayBuffer(4);structuredClone(b,{transfer:[b]});try{structuredClone(b)}catch(e){return e.name}})()`, "DataCloneError"},
		{`(function(){var b=new ArrayBuffer(4);structuredClone(b,{transfer:[b]});try{structuredClone(1,{transfer:[b]})}catch(e){return e.name}})()`, "DataCloneError"},
		// a failed clone transfers nothing
		{`(function(){var b=new ArrayBuffer(4);try{structuredClone({b,f(){}},{transfer:[b]})}catch(e){return e.name+":"+b.byteLength}})()`, "DataCloneError:4"},
		// DataCloneError on functions, symbols, DOM nodes, windows
		{`(function(){var r=[];for(var v of [function(){},Symbol("s"),document.getElementById("d"),window,{s:Symbol()}])try{structuredClone(v);r.push("ok")}catch(e){r.push(e.name)}return r.join()})()`, "DataCloneError,DataCloneError,DataCloneError,DataCloneError,DataCloneError"},
		// MessagePort transfer through structuredClone
		{`(function(){var mc=new MessageChannel();var p=structuredClone(mc.port1,{transfer:[mc.port1]});return [p instanceof MessagePort,p!==mc.port1].join()})()`, "true,true"},
		// deep graphs: a RangeError, no Go stack overflow
		{`(function(){var o={};for(var i=0;i<100000;i++)o={o:o};try{structuredClone(o);return "ok"}catch(e){return e.name}})()`, "RangeError"},
		{`(function(){var a=[];for(var i=0;i<100000;i++)a=[a];try{structuredClone(a);return "ok"}catch(e){return e.name}})()`, "RangeError"},
		// Blob/File
		{`(function(){var f=structuredClone(new File(["abc"],"n.txt",{type:"text/plain",lastModified:3}));return [f instanceof File,f.name,f.size,f.type,f.lastModified].join()})()`, "true,n.txt,3,text/plain,3"},
		{`(function(){var d=structuredClone(new ImageData(2,1));return [d instanceof ImageData,d.width,d.data.length].join()})()`, "true,2,8"},
		// ImageBitmap transfer closes the source
		{`(function(){var oc=new OffscreenCanvas(3,2);oc.getContext("2d");var b=oc.transferToImageBitmap();var c=structuredClone(b,{transfer:[b]});var r=[b.width,c.width,c.height];try{structuredClone(b,{transfer:[b]})}catch(e){r.push(e.name)}return r.join()})()`, "0,3,2,DataCloneError"},
	}
	for _, c := range cases {
		v, err := e.W.Eval(c.expr)
		got := "<error>"
		if err == nil {
			got = e.W.Runtime().ToGoString(v)
		} else {
			got = "<error " + err.Error() + ">"
		}
		if got != c.want {
			t.Errorf("%s\n got %q\nwant %q", c.expr, got, c.want)
		}
	}
}

func TestStructuredCloneSizeBound(t *testing.T) {
	e := msgEnv(t, "http://a.test/")
	// 600 MB of string references: over the serialization budget
	e.Expect(`(function(){var s="x".repeat(1<<20);var a=[];for(var i=0;i<600;i++)a.push(s);try{structuredClone(a);return "ok"}catch(e){return e.name}})()`, "DataCloneError")
}

func TestBroadcastChannelIsolation(t *testing.T) {
	a1 := msgEnv(t, "http://a.test/one")
	a2 := msgEnv(t, "http://a.test/two")
	b := msgEnv(t, "http://b.test/")
	// a.test framed in b.test: same origin as a1/a2 but another top-level
	// site, so another storage partition
	framed := msgEnv(t, "http://a.test/framed")
	framed.W.SetFrameParent(b.W, nil)
	for _, e := range []*webapitest.Env{a1, a2, b, framed} {
		e.Run(`var log = []; var bc = new BroadcastChannel("chan"); bc.onmessage = function(e) { log.push(e.data + "@" + e.origin) };
var other = new BroadcastChannel("other"); other.onmessage = function(e) { log.push("other:" + e.data) };`)
	}
	a1.Run(`bc.postMessage("from-a1"); new BroadcastChannel("chan").postMessage({x: 1}.x);`)
	b.Run(`bc.postMessage("from-b")`)
	framed.Run(`bc.postMessage("from-framed")`)
	pump := func() {
		for i := 0; i < 5; i++ {
			for _, e := range []*webapitest.Env{a1, a2, b, framed} {
				e.RunTasks()
			}
		}
	}
	pump()
	check := func(e *webapitest.Env, want string) {
		t.Helper()
		if got := e.String("log.join(',')"); got != want {
			t.Errorf("%s: got %q want %q", e.Doc.URL, got, want)
		}
	}
	check(a1, "1@http://a.test")
	check(a2, "from-a1@http://a.test,1@http://a.test")
	check(b, "")
	check(framed, "")
	// closed channels neither send nor receive
	a2.Run(`bc.close(); try { bc.postMessage(1) } catch (e) { log.push(e.name) }`)
	a1.Run(`bc.postMessage("after-close")`)
	pump()
	check(a2, "from-a1@http://a.test,1@http://a.test,InvalidStateError")
	// a closed window's channels are gone
	a1.W.Close()
	a2.Run(`log = []; other.postMessage("to-closed")`)
	pump()
	check(a2, "")
}

func TestBroadcastChannelWorker(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/w.js": js + "\n" + `var bc = new BroadcastChannel("c"); bc.onmessage = function(e) { bc.postMessage("worker saw " + e.data) }; postMessage("ready");`,
	})
	e := workerEnv(t, s)
	e.Run(`var log = []; var bc = new BroadcastChannel("c"); bc.onmessage = function(e) { log.push(e.data) };
new Worker("/w.js").onmessage = function() { bc.postMessage("hello") };`)
	if got := waitLog(t, e, 1); got != "worker saw hello" {
		t.Errorf("got %s", got)
	}
}

func TestWorkerPlatformObjectsAndMessageError(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/w.js": js + "\n" + `onmessage = function(e) { postMessage([e.data.d instanceof ImageData, e.data.d.width, e.data.f instanceof File, e.data.f.name, e.data.b instanceof ImageBitmap, e.data.b.width].join()) };
onmessageerror = function(e) { postMessage("messageerror:" + e.data + ":" + e.constructor.name) };`,
	})
	e := workerEnv(t, s)
	e.W.RegisterWindowOnlyCloneableForTest()
	e.Run(`var log = []; var w = new Worker("/w.js"); w.onmessage = function(e) { log.push(e.data) };
var oc = new OffscreenCanvas(4, 2); oc.getContext("2d");
w.postMessage({d: new ImageData(3, 1), f: new File(["x"], "f.bin"), b: oc.transferToImageBitmap()});
w.postMessage({t: new EventTarget()});`)
	if got := waitLog(t, e, 2); got != "true,3,true,f.bin,true,4,messageerror:null:MessageEvent" {
		t.Errorf("got %s", got)
	}
}

// HTML "Ports and garbage collection": a message posted on a channel that
// script no longer references is still delivered, a listening port stays
// alive while its entangled peer is reachable, and ports nothing can
// reach any more (closed, or neither side referenced) are collectable.
func TestMessagePortGarbageCollection(t *testing.T) {
	e := msgEnv(t, "http://a.test/")
	// the handlers come from a factory: closures created inside the IIFE
	// would capture its scope, and with it every channel
	e.Run(`var log = [];
function logTo(tag) { return function(e) { log.push(tag + ":" + e.data) } }
(function() {
  // the channel is dropped right after posting
  var a = new MessageChannel();
  a.port1.onmessage = logTo("a");
  a.port2.postMessage(1);
  // started (addEventListener + start) with a queued message
  var b = new MessageChannel();
  b.port2.addEventListener("message", logTo("b"));
  b.port1.postMessage(2);
  b.port2.start();
  // only the sending side stays referenced; it posts after the GC
  var c = new MessageChannel();
  c.port2.onmessage = logTo("c");
  window.keep = c.port1;
})();`)
	for i := 0; i < 3; i++ {
		runtime.GC()
	}
	e.Run(`keep.postMessage(3)`)
	if got := waitLog(t, e, 3); got != "a:1,b:2,c:3" {
		t.Errorf("got %s", got)
	}

	// unreachable ports must not stay owned by the window forever
	e.Run(`(function() {
  for (var i = 0; i < 300; i++) {
    var m = new MessageChannel();
    if (i % 3 == 0) { m.port1.close() }
    else if (i % 3 == 1) { m.port1.onmessage = logTo("unused") }
  }
})();`)
	e.RunTasks()
	var n int
	for i := 0; i < 20; i++ {
		runtime.GC()
		if n = e.W.OwnedPortsForTest(); n <= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n > 2 { // keep.port1 and its peer
		t.Errorf("window still owns %d ports after GC", n)
	}
}
