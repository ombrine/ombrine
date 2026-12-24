package js

import (
	"strings"
	"testing"
	"time"
)

// Regression tests for the 2026-12-24 VM audit finding: a handler accessor
// that revokes the proxy while its trap is being looked up must not make
// the operation in progress use the cleared target/handler. Per spec the
// operation keeps the target and handler it validated before the lookup.

func proxyRevokeRun(t *testing.T, name, src, want string) {
	t.Helper()
	rt := New()
	rt.SetTimeLimit(2 * time.Second)
	v, err := rt.RunScript(name+".js", src)
	if err != nil {
		t.Fatalf("%s: err=%v", name, err)
	}
	if got := v.StringValue(); got != want {
		t.Fatalf("%s: got %q, want %q", name, got, want)
	}
}

// The two reproductions from the audit report (also in the opt-in
// audit_vm_20261224_test.go, which belongs to the owner).
func TestProxyRevokeDuringTrapLookupAudit(t *testing.T) {
	proxyRevokeRun(t, "fallback",
		`let r; r=Proxy.revocable({x:42},{get get(){r.revoke(); return undefined}}); let out; try {out=String(r.proxy.x)} catch(e){out=e.name} out`,
		"42")
	proxyRevokeRun(t, "trap_receiver",
		`let r; const h={get get(){r.revoke(); return function(t){return String(this===h)+":"+String(t && t.x)}}}; r=Proxy.revocable({x:42},h); let out; try {out=r.proxy.x} catch(e){out=e.name} out`,
		"true:42")
	// The report's long-form reproduction.
	proxyRevokeRun(t, "report", `
let r;
const handler = {
  get get() {
    r.revoke();
    return function (target) {
      return String(this === handler) + ":" + String(target && target.x);
    };
  }
};
r = Proxy.revocable({x: 42}, handler);
let result;
try { result = r.proxy.x; }
catch (e) { result = e.name; }
result;`, "true:42")
	// Same as the "fallback" case, checked as a number.
	rt := New()
	rt.SetTimeLimit(2 * time.Second)
	v, err := rt.RunScript("num.js", `let r; r=Proxy.revocable({x:42},{get get(){r.revoke(); return undefined}}); r.proxy.x`)
	if err != nil || v.Kind() != KindNumber || v.Float() != 42 {
		t.Fatalf("fallback number: got %v, err=%v; want 42", v, err)
	}
}

// proxyRevokeOps lists, per internal method, a script fragment run with
// P (the revocable proxy), T (its target) in scope, and its expected result.
//
// fbWant, when set, is the expected result of the fallback variant: with
// no trap, [[Set]] and [[Construct]] on the target pass the proxy itself
// as receiver / new.target, and touching the now revoked proxy throws.
var proxyRevokeOps = []struct{ trap, target, op, want, fbWant string }{
	{"getOwnPropertyDescriptor", `{x:42}`, `Object.getOwnPropertyDescriptor(P,'x').value`, "42", ""},
	{"getOwnPropertyDescriptor", `{x:42}`, `Reflect.getOwnPropertyDescriptor(P,'x').value`, "42", ""},
	{"getOwnPropertyDescriptor", `{x:42}`, `Object.prototype.hasOwnProperty.call(P,'x')`, "true", ""},
	{"defineProperty", `{x:42}`, `Object.defineProperty(P,'y',{value:1,writable:true,enumerable:true,configurable:true}), T.y`, "1", ""},
	{"defineProperty", `{x:42}`, `Reflect.defineProperty(P,'y',{value:2,writable:true,enumerable:true,configurable:true})+":"+T.y`, "true:2", ""},
	{"has", `{x:42}`, `'x' in P`, "true", ""},
	{"has", `{x:42}`, `Reflect.has(P,'x')`, "true", ""},
	{"get", `{x:42}`, `P.x`, "42", ""},
	{"get", `{x:42}`, `Reflect.get(P,'x')`, "42", ""},
	{"get", `{x:42}`, `P['x']`, "42", ""},
	{"set", `{x:42}`, `P.x=7, T.x`, "7", "TypeError"},
	{"set", `{x:42}`, `Reflect.set(P,'x',8)+":"+T.x`, "true:8", "TypeError"},
	{"deleteProperty", `{x:42}`, `delete P.x, 'x' in T`, "false", ""},
	{"deleteProperty", `{x:42}`, `Reflect.deleteProperty(P,'x')+":"+('x' in T)`, "true:false", ""},
	{"ownKeys", `{x:42}`, `Reflect.ownKeys(P).join()`, "x", ""},
	{"ownKeys", `{x:42}`, `Object.getOwnPropertyNames(P).join()`, "x", ""},
	{"getPrototypeOf", `{x:42}`, `Object.getPrototypeOf(P)===Object.prototype`, "true", ""},
	{"getPrototypeOf", `{x:42}`, `Reflect.getPrototypeOf(P)===Object.prototype`, "true", ""},
	{"getPrototypeOf", `{x:42}`, `Object.prototype.isPrototypeOf.call(Object.prototype,P)`, "true", ""},
	{"getPrototypeOf", `{x:42}`, `P instanceof Object`, "true", ""},
	{"setPrototypeOf", `{x:42}`, `Object.setPrototypeOf(P,null), Object.getPrototypeOf(T)===null`, "true", ""},
	{"setPrototypeOf", `{x:42}`, `Reflect.setPrototypeOf(P,null)+":"+(Object.getPrototypeOf(T)===null)`, "true:true", ""},
	{"isExtensible", `{x:42}`, `Object.isExtensible(P)`, "true", ""},
	{"isExtensible", `{x:42}`, `Reflect.isExtensible(P)`, "true", ""},
	{"preventExtensions", `{x:42}`, `Object.preventExtensions(P), Object.isExtensible(T)`, "false", ""},
	{"preventExtensions", `{x:42}`, `Reflect.preventExtensions(P)+":"+Object.isExtensible(T)`, "true:false", ""},
	{"apply", `function(a){ return 40+a }`, `P(2)`, "42", ""},
	{"apply", `function(a){ return 40+a }`, `Reflect.apply(P,null,[2])`, "42", ""},
	{"apply", `function(a){ return 40+a }`, `P.call(null,2)`, "42", ""},
	{"apply", `function(a){ return 40+a }`, `P.apply(null,[2])`, "42", ""},
	{"construct", `function(a){ this.x=40+a }`, `new P(2).x`, "42", "TypeError"},
	{"construct", `function(a){ this.x=40+a }`, `Reflect.construct(P,[2]).x`, "42", "TypeError"},
}

// TestProxyRevokeDuringTrapLookupFallback: the getter revokes the proxy
// and returns undefined, so the operation falls back to the target.
func TestProxyRevokeDuringTrapLookupFallback(t *testing.T) {
	for _, c := range proxyRevokeOps {
		src := `const T=(` + c.target + `); let r; const h={get ` + c.trap + `(){ r.revoke(); return undefined }};
r=Proxy.revocable(T,h); const P=r.proxy;
let out; try { out=String((` + c.op + `)) } catch(e) { out=e.name } out`
		want := c.want
		if c.fbWant != "" {
			want = c.fbWant
		}
		proxyRevokeRun(t, c.trap+"/"+c.op, src, want)
		// Afterwards the proxy is revoked: any trap throws a TypeError
		// the script can catch.
		after := src + `; let a; try { Reflect.ownKeys(P); a="no throw" } catch(e) { a=String(e instanceof TypeError) } a`
		proxyRevokeRun(t, c.trap+"/after/"+c.op, after, "true")
	}
}

// TestProxyRevokeDuringTrapLookupTrap: the getter revokes the proxy and
// returns a forwarding trap; the trap must see the original handler as
// its receiver and the original target as its first argument.
func TestProxyRevokeDuringTrapLookupTrap(t *testing.T) {
	for _, c := range proxyRevokeOps {
		src := `const T=(` + c.target + `); let r; const seen=[];
// set and construct forward without the proxy as receiver/new.target.
const fwd={set:a=>Reflect.set(a[0],a[1],a[2]), construct:a=>Reflect.construct(a[0],a[1])};
const h={get ` + c.trap + `(){ r.revoke(); return function(...a){ seen.push(this===h && a[0]===T); return (fwd.` + c.trap + `||(a=>Reflect.` + c.trap + `(...a)))(a) } }};
r=Proxy.revocable(T,h); const P=r.proxy;
let out; try { out=String((` + c.op + `)) } catch(e) { out=e.name } out+"|"+seen.join()`
		proxyRevokeRun(t, c.trap+"/"+c.op, src, c.want+"|true")
	}
}

// TestProxyRevokeDuringTrapLookupInvariants: the invariant checks after
// the trap call must still run against the original target.
func TestProxyRevokeDuringTrapLookupInvariants(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"get_nonconfig", `const T={}; Object.defineProperty(T,'x',{value:42}); let r;
r=Proxy.revocable(T,{get get(){ r.revoke(); return ()=>1 }});
try { r.proxy.x; "no throw" } catch(e) { String(e instanceof TypeError) }`, "true"},
		{"gopd_nonconfig", `const T={}; Object.defineProperty(T,'x',{value:42}); let r;
r=Proxy.revocable(T,{get getOwnPropertyDescriptor(){ r.revoke(); return ()=>undefined }});
try { Object.getOwnPropertyDescriptor(r.proxy,'x'); "no throw" } catch(e) { String(e instanceof TypeError) }`, "true"},
		{"has_nonconfig", `const T={}; Object.defineProperty(T,'x',{value:42}); let r;
r=Proxy.revocable(T,{get has(){ r.revoke(); return ()=>false }});
try { 'x' in r.proxy; "no throw" } catch(e) { String(e instanceof TypeError) }`, "true"},
		{"ownKeys_nonext", `const T=Object.preventExtensions({x:1}); let r;
r=Proxy.revocable(T,{get ownKeys(){ r.revoke(); return ()=>[] }});
try { Reflect.ownKeys(r.proxy); "no throw" } catch(e) { String(e instanceof TypeError) }`, "true"},
		{"isExtensible_mismatch", `const T={}; let r;
r=Proxy.revocable(T,{get isExtensible(){ r.revoke(); return ()=>false }});
try { Object.isExtensible(r.proxy); "no throw" } catch(e) { String(e instanceof TypeError) }`, "true"},
		{"preventExtensions_lie", `const T={}; let r;
r=Proxy.revocable(T,{get preventExtensions(){ r.revoke(); return ()=>true }});
try { Reflect.preventExtensions(r.proxy); "no throw" } catch(e) { String(e instanceof TypeError) }`, "true"},
		{"getPrototypeOf_nonext", `const T=Object.preventExtensions({}); let r;
r=Proxy.revocable(T,{get getPrototypeOf(){ r.revoke(); return ()=>null }});
try { Object.getPrototypeOf(r.proxy); "no throw" } catch(e) { String(e instanceof TypeError) }`, "true"},
		{"defineProperty_nonext", `const T=Object.preventExtensions({}); let r;
r=Proxy.revocable(T,{get defineProperty(){ r.revoke(); return ()=>true }});
try { Object.defineProperty(r.proxy,'y',{value:1}); "no throw" } catch(e) { String(e instanceof TypeError) }`, "true"},
		{"deleteProperty_nonconfig", `const T={}; Object.defineProperty(T,'x',{value:1}); let r;
r=Proxy.revocable(T,{get deleteProperty(){ r.revoke(); return ()=>true }});
try { Reflect.deleteProperty(r.proxy,'x'); "no throw" } catch(e) { String(e instanceof TypeError) }`, "true"},
		{"set_readonly", `const T={}; Object.defineProperty(T,'x',{value:1}); let r;
r=Proxy.revocable(T,{get set(){ r.revoke(); return ()=>true }});
try { Reflect.set(r.proxy,'x',2); "no throw" } catch(e) { String(e instanceof TypeError) }`, "true"},
		{"construct_nonobject", `const T=function(){}; let r;
r=Proxy.revocable(T,{get construct(){ r.revoke(); return ()=>1 }});
try { new r.proxy(); "no throw" } catch(e) { String(e instanceof TypeError) }`, "true"},
	}
	for _, c := range cases {
		proxyRevokeRun(t, c.name, c.src, c.want)
	}
}

// TestProxyRevokeDuringTrapLookupMultiOp: operations that issue several
// internal methods (spread, for-in, JSON.stringify, Object.keys/assign,
// instanceof, Array.isArray, ...). The getter revokes on the first trap
// lookup; that internal method completes on the snapshot and a later one
// throws a TypeError. In every case the script must see either a normal
// result or a catchable TypeError, never an uncatchable internal error.
func TestProxyRevokeDuringTrapLookupMultiOp(t *testing.T) {
	ops := []string{
		`[...P]`,
		`Array.from(P)`,
		`(()=>{ const o=[]; for (const k in P) o.push(k); return o })()`,
		`JSON.stringify(P)`,
		`JSON.stringify({a:P})`,
		`JSON.stringify([1],(k,v)=>P)`,
		`Object.keys(P)`,
		`Object.values(P)`,
		`Object.entries(P)`,
		`Object.assign({},P)`,
		`({...P})`,
		`Object.freeze(P)`,
		`Object.seal(P)`,
		`Object.isFrozen(P)`,
		`Object.isSealed(P)`,
		`Object.getOwnPropertyDescriptors(P)`,
		`Object.fromEntries([[1,2]].map(()=>[0,P]))`,
		`Array.isArray(P)`,
		`Array.prototype.concat.call([],P)`,
		`Array.prototype.slice.call(P)`,
		`Array.prototype.join.call(P)`,
		`Array.prototype.reverse.call(P)`,
		`Array.prototype.sort.call(P)`,
		`Array.prototype.includes.call(P,1)`,
		`Array.prototype.flat.call([P])`,
		`String(P)`,
		`P+""`,
		`({}) instanceof P`,
		`P instanceof Function`,
		`Function.prototype.bind.call(P,null)`,
		`Object.prototype.toString.call(P)`,
		`structuredClone ? 1 : 0`,
		`new Proxy(P,{}).x`,
		`Reflect.ownKeys(new Proxy(P,{}))`,
		`(()=>{ const {x, ...rest} = P; return rest })()`,
		`Promise.resolve(P)`,
		`new Map([[P,1]]).size`,
	}
	for _, trap := range []string{"get", "has", "ownKeys", "getOwnPropertyDescriptor", "getPrototypeOf", "apply", "construct", "isExtensible", "defineProperty", "preventExtensions"} {
		for _, tgt := range []string{`[1,2,3]`, `{x:1,y:2}`, `function(){ return 1 }`} {
			for _, op := range ops {
				src := `const T=(` + tgt + `); let r; const h={get ` + trap + `(){ r.revoke(); return undefined }};
r=Proxy.revocable(T,h); const P=r.proxy;
let out; try { ` + op + `; out="ok" } catch(e) { out = (e instanceof TypeError || e instanceof ReferenceError) ? "ok" : "threw "+e } out`
				rt := New()
				rt.SetTimeLimit(2 * time.Second)
				v, err := rt.RunScript("multi.js", src)
				if err != nil {
					t.Errorf("%s %s %s: err=%v", trap, tgt, op, err)
					continue
				}
				if got := v.StringValue(); got != "ok" || strings.Contains(got, "internal") {
					t.Errorf("%s %s %s: got %q", trap, tgt, op, got)
				}
			}
		}
	}
}
