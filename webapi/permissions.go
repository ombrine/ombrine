package webapi

import (
	"net/url"

	"browser/js"
)

// navigator.permissions.query (Permissions API): which names exist, which
// descriptors are refused and what each state is. The names, the
// refusals and their texts and the PermissionStatus.name values are
// Chromium's (measured in Chromium 156); the states are this browser's
// own truth:
//
//   - a feature behind a user decision reports the stored decision, or
//     "prompt" (notifications, camera, microphone, display-capture,
//     clipboard-read, storage-access, persistent-storage);
//   - a feature that is implemented and needs no permission is "granted"
//     (clipboard-write, background-sync);
//   - a feature that is not implemented is "denied": a page can never
//     use it here, and no prompt will ever be shown for it
//     (geolocation, midi, the sensors, wake locks, local fonts, idle
//     detection, window management, keyboard and pointer lock, payment
//     handlers, background fetch, push, captured-surface-control);
//     requests to a more private address space are refused without a
//     prompt, so the three local network names are "denied" too;
//   - the names Chromium itself refuses because the feature is switched
//     off there are not implemented here either and are refused with the
//     same TypeError.

// permissionNames is PermissionName as Chromium 156 knows it; the value
// is what PermissionStatus.name reports for the name (Chromium reports
// its internal permission type there, not always the queried name).
var permissionNames = map[string]string{
	"accelerometer":            "sensors",
	"ambient-light-sensor":     "sensors",
	"background-fetch":         "background_fetch",
	"background-sync":          "background_sync",
	"camera":                   "video_capture",
	"captured-surface-control": "captured-surface-control",
	"clipboard-read":           "clipboard_read",
	"clipboard-write":          "clipboard_write",
	"display-capture":          "display_capture",
	"fullscreen":               "fullscreen",
	"geolocation":              "geolocation",
	"gyroscope":                "sensors",
	"idle-detection":           "idle_detection",
	"keyboard-lock":            "keyboard-lock",
	"local-fonts":              "local_fonts",
	"local-network":            "local-network",
	"local-network-access":     "local-network-access",
	"loopback-network":         "loopback-network",
	"magnetometer":             "sensors",
	"microphone":               "audio_capture",
	"midi":                     "midi",
	"nfc":                      "nfc",
	"notifications":            "notifications",
	"payment-handler":          "payment_handler",
	"periodic-background-sync": "periodic_background_sync",
	"persistent-storage":       "durable_storage",
	"pointer-lock":             "pointer-lock",
	"push":                     "notifications",
	"screen-wake-lock":         "screen_wake_lock",
	"speaker-selection":        "speaker-selection",
	"storage-access":           "storage-access",
	"system-wake-lock":         "system_wake_lock",
	"top-level-storage-access": "top-level-storage-access",
	"web-app-installation":     "web-app-installation",
	"window-management":        "window-management",
}

// Stub: for features that are not implemented (geolocation, MIDI, the
// sensors, wake locks, local fonts, idle detection, window management,
// keyboard and pointer lock, payment handlers, background fetch, push,
// captured-surface-control, local network access) query() reports a
// constant "denied" rather than a stored user decision. Each needs the
// feature itself, then a permission prompt and a stored decision.
//
// permissionsDisabled are the names of features that are switched off in
// Chromium on desktop and not implemented here: query() rejects with a
// TypeError that says so.
var permissionsDisabled = map[string]string{
	"ambient-light-sensor": "GenericSensorExtraClasses flag is not enabled.",
	"nfc":                  "Web NFC is not enabled.",
	"speaker-selection":    "The Speaker Selection API is not enabled.",
	"system-wake-lock":     "System Wake Lock is not enabled.",
	"web-app-installation": "The Web App Install API is not enabled.",
}

const permQueryErr = "Failed to execute 'query' on 'Permissions': "

// permissionDescriptor checks the PermissionDescriptor o whose name is
// name. key is the permission whose state the status follows
// (permissionState), report is PermissionStatus.name.
func (w *Window) permissionDescriptor(c *Call, o *js.Object, name string) (key, report string, err error) {
	report, ok := permissionNames[name]
	if !ok {
		return "", "", TypeErr("%s", permQueryErr+"Failed to read the 'name' property from 'PermissionDescriptor': The provided value '"+name+"' is not a valid enum value of type PermissionName.")
	}
	if msg, off := permissionsDisabled[name]; off {
		return "", "", TypeErr("%s", permQueryErr+msg)
	}
	flag := func(member string) bool { return w.toBool(c.Get(o, member)) }
	switch name {
	case "push":
		if !flag("userVisibleOnly") {
			return "", "", DOMErr("NotSupportedError", permQueryErr+"Push Permission without userVisibleOnly:true isn't supported yet.")
		}
	case "fullscreen":
		if !flag("allowWithoutGesture") {
			return "", "", TypeErr("%s", permQueryErr+"Fullscreen Permission only supports allowWithoutGesture:true.")
		}
	case "top-level-storage-access":
		v := c.Get(o, "requestedOrigin")
		u, perr := url.Parse(w.toStr(v))
		if v.IsUndefined() || perr != nil || u.Scheme == "" || u.Host == "" {
			return "", "", TypeErr("%s", permQueryErr+"The requested origin is invalid.")
		}
	case "clipboard-read", "clipboard-write":
		// writing without a user gesture or unsanitized needs the
		// permission that reading needs
		if flag("allowWithoutSanitization") || flag("allowWithoutGesture") {
			return "clipboard-read", permissionNames["clipboard-read"], nil
		}
	}
	return name, report, nil
}

func (w *Window) permissionState(name string) string {
	switch name {
	case "clipboard-write":
		if _, ok := w.host.(ClipboardHost); ok {
			return "granted"
		}
	case "clipboard-read":
		return w.clipboardReadState()
	case "storage-access":
		return w.storageAccessPermission() // storageaccess.go
	case "notifications":
		return w.notificationQueryState() // notification.go
	case "camera", "microphone", "display-capture":
		// the engine's capture permission store: "prompt" until the user
		// decides, whether or not a device is present (Chromium)
		if h, ok := w.captureHost(); ok && w.secureContext() {
			if ca, ok := h.(CaptureAvailability); !ok || ca.CaptureAvailable() {
				return h.PermissionState(name)
			}
		}
	case "persistent-storage":
		// navigator.storage.persist() decides without asking; until it
		// has granted persistence the state is "prompt" (Chromium)
		if b := w.storageBucket(); b != nil {
			if b.Persisted() {
				return "granted"
			}
			return "prompt"
		}
	case "background-sync":
		// SyncManager.register needs no permission (sw_objects.go)
		if w.classes["SyncManager"] != nil {
			return "granted"
		}
	}
	// the other powerful features are not implemented: never granted,
	// never asked for
	return "denied"
}
