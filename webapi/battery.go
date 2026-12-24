package webapi

// Battery Status API (https://w3c.github.io/battery/): navigator.getBattery()
// and BatteryManager, in secure window contexts.
//
// No platform backend reports battery state to the browser, so the
// BatteryManager has the values the specification gives for a user agent
// that is unable to report them (and that a mains-powered desktop
// reports): charging true, chargingTime 0, dischargingTime Infinity,
// level 1.0. They never change, hence no chargingchange, levelchange,
// chargingtimechange or dischargingtimechange event is ever fired; the
// event handler attributes and listeners work as on any EventTarget.

import (
	"math"

	"browser/js"
)

// Stub: BatteryManager always reports a charged, mains-powered device
// (charging true, chargingTime 0, dischargingTime Infinity, level 1) and
// never fires its change events. A real implementation needs a battery
// backend per platform (UPower on Linux, IOKit on macOS, the Windows
// power API, Android's BatteryManager) feeding state changes to windows.
//
// batteryManager is the host of the BatteryManager object.
type batteryManager struct {
	Target
}

func (w *Window) installBattery() {
	nav := w.classes["Navigator"]
	if w.wk != nil || w.doc == nil || nav == nil || !w.secureContext() || w.classes["BatteryManager"] != nil {
		return // [SecureContext, Exposed=Window]
	}
	bm := w.DefineClass("BatteryManager", "EventTarget", nil, 0)
	bm.Getter("charging", func(c *Call) js.Value { HostAs[*batteryManager](c); return Bool(true) })
	bm.Getter("chargingTime", func(c *Call) js.Value { HostAs[*batteryManager](c); return Num(0) })
	bm.Getter("dischargingTime", func(c *Call) js.Value { HostAs[*batteryManager](c); return Num(math.Inf(1)) })
	bm.Getter("level", func(c *Call) js.Value { HostAs[*batteryManager](c); return Num(1) })
	bm.Handlers("chargingchange", "chargingtimechange", "dischargingtimechange", "levelchange")

	// [[BatteryPromise]] and [[BatteryManager]] of the Navigator: every
	// call returns the same promise, resolved with the same manager.
	var promise js.Value
	nav.PromiseMethod("getBattery", 0, func(c *Call) js.Value {
		if promise.Object() == nil {
			m := &batteryManager{}
			o := w.rt.NewHostObject(bm.JS, m)
			m.SetJSObject(o)
			promise = w.ResolvedPromise(o.Value())
		}
		return promise
	})
}
