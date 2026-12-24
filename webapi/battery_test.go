package webapi_test

import (
	"testing"

	"browser/webapi/webapitest"
)

// navigator.getBattery() and BatteryManager, compared with Chromium 156
// on a machine without battery.
func TestBatteryStatus(t *testing.T) {
	e := webapitest.New(t, "<!doctype html><p>x", webapitest.Options{URL: "https://battery.example/"})
	e.Run(`var out = {}; var D = (o, k) => { var d = Object.getOwnPropertyDescriptor(o, k); return d ? [d.configurable, d.enumerable, d.writable, typeof d.value, typeof d.get, typeof d.set].join() : 'none'; };
		var p = navigator.getBattery();
		p.then(b => { out.b = b; return navigator.getBattery(); }).then(b2 => { out.same = b2 === out.b; });
		Navigator.prototype.getBattery.call({}).then(() => { out.bad = 'resolved'; }, e => { out.bad = e.name + ': ' + e.message; });`)
	e.RunTasks()
	expectAll(e,
		`[typeof navigator.getBattery, navigator.getBattery.length, navigator.getBattery.name, D(Navigator.prototype, "getBattery")].join("|")`,
		"function|0|getBattery|true,true,true,function,undefined,undefined",
		`[p === navigator.getBattery(), p instanceof Promise, out.same].join()`, "true,true,true",
		`var b = out.b; [b.charging, b.chargingTime, b.dischargingTime, b.level].map(v => typeof v + ":" + v).join()`,
		"boolean:true,number:0,number:Infinity,number:1",
		`[Object.prototype.toString.call(b), b instanceof BatteryManager, b instanceof EventTarget, Object.getPrototypeOf(BatteryManager.prototype) === EventTarget.prototype, Reflect.ownKeys(b).length].join()`,
		"[object BatteryManager],true,true,true,0",
		`Object.getOwnPropertyNames(BatteryManager.prototype).sort().join()`,
		"charging,chargingTime,constructor,dischargingTime,level,onchargingchange,onchargingtimechange,ondischargingtimechange,onlevelchange",
		`[D(BatteryManager.prototype, "level"), D(BatteryManager.prototype, "onlevelchange"), BatteryManager.length, BatteryManager.name].join("|")`,
		"true,true,,undefined,function,undefined|true,true,,undefined,function,function|0|BatteryManager",
		`[b.onchargingchange, b.onchargingtimechange, b.ondischargingtimechange, b.onlevelchange].join()`, ",,,",
		`b.onlevelchange === null`, "true",
		`var f = function(){}; b.onlevelchange = f; var r = [b.onlevelchange === f]; b.onlevelchange = 5; r.push(b.onlevelchange); r.join()`, "true,",
		`var n = 0; b.addEventListener("levelchange", () => n++); b.onchargingchange = () => { n += 10; }; b.dispatchEvent(new Event("levelchange")); b.dispatchEvent(new Event("chargingchange")); n`, "11",
		`try { new BatteryManager(); "no" } catch (e) { e.name + ": " + e.message }`, "TypeError: Failed to construct 'BatteryManager': Illegal constructor",
		`(function(){ "use strict"; try { b.level = 0.5; return "no" } catch (e) { return e.name } })()`, "TypeError",
		`try { Object.getOwnPropertyDescriptor(BatteryManager.prototype, "level").get.call({}); "no" } catch (e) { e.name + /Illegal invocation$/.test(e.message) }`, "TypeErrortrue",
		// (a promise-returning operation rejects instead of throwing)
		`/^TypeError: .*Illegal invocation$/.test(out.bad)`, "true",
	)
}

// [SecureContext]: neither getBattery nor BatteryManager exists on an
// insecure origin.
func TestBatteryStatusInsecure(t *testing.T) {
	e := webapitest.New(t, "<!doctype html><p>x", webapitest.Options{URL: "http://battery.example/"})
	e.Expect(`[typeof navigator.getBattery, typeof BatteryManager, "getBattery" in navigator].join()`, "undefined,undefined,false")
}

// expectAll checks pairs of (expression, expected string value).
func expectAll(e *webapitest.Env, pairs ...string) {
	e.T.Helper()
	for i := 0; i+1 < len(pairs); i += 2 {
		e.Expect(pairs[i], pairs[i+1])
	}
}
