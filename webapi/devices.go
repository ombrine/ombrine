package webapi

// WebHID, WebUSB and Web Serial without devices (navigator.hid, .usb,
// .serial), as Chromium 156: [SecureContext], windows and dedicated
// workers (request* in windows only). This browser never shows a device
// chooser nor touches the OS device APIs, so it behaves as Chromium does
// for a user who grants nothing:
//
//   - getDevices()/getPorts() resolve to an empty list;
//   - requestDevice()/requestPort() without transient user activation
//     reject with Chromium's SecurityError; with it they end as a chooser
//     the user closes: WebUSB and Web Serial reject with NotFoundError,
//     WebHID resolves to an empty list;
//   - in a document where the Permissions Policy feature ("hid", "usb",
//     "serial", default allowlist 'self') is disabled, every method
//     rejects with Chromium's SecurityError.

import "browser/js"

type deviceAPIHost struct{ Target }

// deviceAPI describes one of navigator.hid, .usb and .serial.
type deviceAPI struct {
	iface, nav, feature string
	get, request        string // method names
	requestDict         string // request options dictionary ("" for none required)
	cancel              func(c *Call, w *Window, pfx string) js.Value
}

var deviceAPIs = []deviceAPI{
	{iface: "HID", nav: "hid", feature: "hid", get: "getDevices", request: "requestDevice", requestDict: "HIDDeviceRequestOptions",
		cancel: func(c *Call, w *Window, pfx string) js.Value { return w.ResolvedPromise(w.NewArray()) }},
	{iface: "USB", nav: "usb", feature: "usb", get: "getDevices", request: "requestDevice", requestDict: "USBDeviceRequestOptions",
		cancel: func(c *Call, w *Window, pfx string) js.Value {
			c.DOMError("NotFoundError", pfx+"No device selected.")
			return js.Undefined
		}},
	{iface: "Serial", nav: "serial", feature: "serial", get: "getPorts", request: "requestPort",
		cancel: func(c *Call, w *Window, pfx string) js.Value {
			c.DOMError("NotFoundError", pfx+"No port selected by the user.")
			return js.Undefined
		}},
}

// Stub: reports unavailable as Chromium does without granted devices:
// empty device lists, request* end as a closed chooser. A real
// implementation needs a device chooser, per-origin grants and sandboxed
// OS device access (hidraw/usbfs/tty, IOKit, WinUSB); see webapi/TODO.md.
func (w *Window) installDevices() {
	nav := w.classes["Navigator"]
	if w.wk != nil {
		nav = w.classes["WorkerNavigator"]
	}
	if nav == nil || !w.secureContext() {
		return
	}
	for i := range deviceAPIs {
		api := &deviceAPIs[i]
		if w.classes[api.iface] != nil {
			continue
		}
		cl := w.DefineClass(api.iface, "EventTarget", nil, 0)
		cl.Handlers("connect", "disconnect")
		denied := func(c *Call, op string) {
			if !w.featureEnabled(api.feature) {
				c.DOMError("SecurityError", "Failed to execute '"+op+"' on '"+api.iface+"': Access to the feature \""+api.feature+"\" is disallowed by permissions policy.")
			}
		}
		cl.PromiseMethod(api.get, 0, func(c *Call) js.Value {
			HostAs[*deviceAPIHost](c)
			denied(c, api.get)
			return w.ResolvedPromise(w.NewArray())
		})
		if w.wk == nil {
			n := 0
			if api.requestDict != "" {
				n = 1
			}
			cl.PromiseMethod(api.request, n, func(c *Call) js.Value {
				HostAs[*deviceAPIHost](c)
				pfx := "Failed to execute '" + api.request + "' on '" + api.iface + "': "
				if api.requestDict != "" {
					o := dictObj(c, c.Arg(0), pfx, api.requestDict)
					f := required(c, o, "filters", pfx, api.requestDict)
					if f.Object() == nil {
						c.TypeError("%sFailed to read the 'filters' property from '%s': The provided value cannot be converted to a sequence.", pfx, api.requestDict)
					}
				} else {
					dictObj(c, c.Arg(0), pfx, "SerialPortRequestOptions")
				}
				denied(c, api.request)
				if !w.hasTransientActivation() {
					c.DOMError("SecurityError", pfx+"Must be handling a user gesture to show a permission request.")
				}
				return api.cancel(c, w, pfx)
			})
		}
		h := &deviceAPIHost{}
		obj := w.rt.NewHostObject(cl.JS, h)
		h.SetJSObject(obj)
		nav.Getter(api.nav, func(c *Call) js.Value { return obj.Value() })
	}
	w.defineShells(deviceShells)
}
