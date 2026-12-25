package webapi

import (
	"math"
	"time"

	"browser/js"
)

// Notifications API (non-persistent notifications: new Notification()).
// The engine owns the permission store, the prompt, rate limits and the
// hand-off to the browser UI (engine/notifications.go). As in Chromium,
// Notification exists on every window, but on insecure contexts (and
// without a NotificationHost) its permission is "denied" and a
// notification only fires error. requestPermission prompts only with
// transient activation; actions need a service worker (not supported:
// a non-empty actions list throws as in Chromium).

// NotificationData is a notification as the page described it (URLs
// resolved; text not yet sanitized: the engine does that).
type NotificationData struct {
	Title, Body, Tag, Lang string
	Dir                    string // "auto", "ltr" or "rtl"
	Icon, Badge, Image     string // absolute URLs or ""
	Silent                 bool
	RequireInteraction     bool
	Renotify               bool
	Timestamp              time.Time
}

// NotificationHost is an optional Host extension implementing
// notifications for the window's document.
type NotificationHost interface {
	// NotificationPermission is Notification.permission: "default",
	// "granted" or "denied".
	NotificationPermission() string
	// RequestNotificationPermission runs requestPermission() (activation,
	// prompt, stored decision); done is called once, on the event loop,
	// with the resulting permission.
	RequestNotificationPermission(done func(state string))
	// ShowNotification shows n if permitted and returns its id (0 when
	// refused: an "error" event follows). events is called on the event
	// loop with "show", "click", "close" or "error"; "close" and "error"
	// end the notification.
	ShowNotification(n NotificationData, events func(kind string)) uint64
	// CloseNotification closes a shown notification (close()); no event
	// follows from the host.
	CloseNotification(id uint64)
}

// notification is a Notification object.
type notification struct {
	Target
	w       *Window
	d       NotificationData
	data    js.Value
	vibrate js.Value
	ts      float64
	id      uint64
	closed  bool // close() was called or the notification ended
}

const (
	maxVibrateEntries = 10
	maxVibrateMS      = 10000
	maxNotifStrLen    = 1 << 16 // longer strings are cut before the engine sanitizes them
)

func (w *Window) notificationHost() (NotificationHost, bool) {
	h, ok := w.host.(NotificationHost)
	return h, ok
}

// notificationPermission is Notification.permission.
func (w *Window) notificationPermission() string {
	h, ok := w.notificationHost()
	if !ok || w.wk != nil || !w.secureContext() {
		return "denied"
	}
	switch s := h.NotificationPermission(); s {
	case "default", "granted", "denied":
		return s
	}
	return "denied"
}

// notificationQueryState is navigator.permissions.query's state for
// "notifications".
func (w *Window) notificationQueryState() string {
	if s := w.notificationPermission(); s != "default" {
		return s
	}
	return "prompt"
}

func clipNotifStr(s string) string {
	if len(s) > maxNotifStrLen {
		return s[:maxNotifStrLen]
	}
	return s
}

func (w *Window) installNotifications() {
	if w.wk != nil {
		return
	}
	const ctorErr = "Failed to construct 'Notification': "
	cl := w.DefineClass("Notification", "EventTarget", func(c *Call) js.Value {
		c.Need(1)
		n := &notification{w: w, data: js.Null}
		n.d.Title = clipNotifStr(c.Str(0))
		n.d.Dir = "auto"
		var opts *js.Object
		if v := c.Arg(1); !v.IsNullish() {
			if opts = v.Object(); opts == nil {
				c.TypeError("%s", ctorErr+"The provided value is not of type 'NotificationOptions'.")
			}
		}
		var actions []js.Value
		hasVibrate := false
		if opts != nil {
			// dictionary members in lexicographic order (WebIDL)
			if v := c.Get(opts, "actions"); !v.IsUndefined() {
				c.iterate(v, 2, func(x js.Value) { actions = append(actions, x) })
			}
			if v := c.Get(opts, "badge"); !v.IsUndefined() {
				n.d.Badge = w.notificationURL(c, v)
			}
			if v := c.Get(opts, "body"); !v.IsUndefined() {
				n.d.Body = clipNotifStr(w.toStr(v))
			}
			if v := c.Get(opts, "data"); !v.IsUndefined() {
				d, err := w.cloneDirectForStorage(v)
				c.Check(err)
				n.data = d
			}
			if v := c.Get(opts, "dir"); !v.IsUndefined() {
				s := w.toStr(v)
				if s != "auto" && s != "ltr" && s != "rtl" {
					c.TypeError("%s", ctorErr+"Failed to read the 'dir' property from 'NotificationOptions': The provided value '"+clipNotifStr(s)+"' is not a valid enum value of type NotificationDirection.")
				}
				n.d.Dir = s
			}
			if v := c.Get(opts, "icon"); !v.IsUndefined() {
				n.d.Icon = w.notificationURL(c, v)
			}
			if v := c.Get(opts, "image"); !v.IsUndefined() {
				n.d.Image = w.notificationURL(c, v)
			}
			if v := c.Get(opts, "lang"); !v.IsUndefined() {
				n.d.Lang = clipNotifStr(w.toStr(v))
			}
			if v := c.Get(opts, "renotify"); !v.IsUndefined() {
				n.d.Renotify = c.RT.ToBoolean(v)
			}
			if v := c.Get(opts, "requireInteraction"); !v.IsUndefined() {
				n.d.RequireInteraction = c.RT.ToBoolean(v)
			}
			if v := c.Get(opts, "silent"); !v.IsNullish() {
				n.d.Silent = c.RT.ToBoolean(v)
			}
			if v := c.Get(opts, "tag"); !v.IsUndefined() {
				n.d.Tag = clipNotifStr(w.toStr(v))
			}
			if v := c.Get(opts, "timestamp"); !v.IsUndefined() {
				f := w.toNum(v)
				if math.IsNaN(f) || math.IsInf(f, 0) {
					c.TypeError("%s", ctorErr+"Failed to read the 'timestamp' property from 'NotificationOptions': Value is not a finite number.")
				}
				n.ts = math.Max(0, math.Trunc(f))
			} else {
				n.ts = float64(w.host.Now().UnixMilli())
			}
			if v := c.Get(opts, "vibrate"); !v.IsUndefined() {
				hasVibrate = true
				n.vibrate = w.vibratePattern(c, v)
			}
		} else {
			n.ts = float64(w.host.Now().UnixMilli())
		}
		if n.vibrate.IsUndefined() {
			n.vibrate = w.frozenArray(nil)
		}
		if n.d.Silent && hasVibrate {
			c.TypeError("%s", ctorErr+"Silent notifications must not specify vibration patterns.")
		}
		if n.d.Renotify && n.d.Tag == "" {
			c.TypeError("%s", ctorErr+"Notifications which set the renotify flag must specify a non-empty tag.")
		}
		if len(actions) > 0 {
			c.TypeError("%s", ctorErr+"Actions are only supported for persistent notifications shown using ServiceWorkerRegistration.showNotification().")
		}
		n.d.Timestamp = time.UnixMilli(int64(n.ts))
		o := c.This.Object()
		o.SetHost(n)
		n.SetJSObject(o)
		w.host.PostTask("notification", func() { n.show() })
		return js.Undefined
	}, 1)
	nh := func(c *Call) *notification { return HostAs[*notification](c) }
	str := func(name string, get func(n *notification) string) {
		cl.Getter(name, func(c *Call) js.Value { return Str(get(nh(c))) })
	}
	str("title", func(n *notification) string { return n.d.Title })
	str("dir", func(n *notification) string { return n.d.Dir })
	str("lang", func(n *notification) string { return n.d.Lang })
	str("body", func(n *notification) string { return n.d.Body })
	str("tag", func(n *notification) string { return n.d.Tag })
	str("image", func(n *notification) string { return n.d.Image })
	str("icon", func(n *notification) string { return n.d.Icon })
	str("badge", func(n *notification) string { return n.d.Badge })
	cl.Getter("vibrate", func(c *Call) js.Value { return nh(c).vibrate })
	cl.Getter("timestamp", func(c *Call) js.Value { return Num(nh(c).ts) })
	cl.Getter("renotify", func(c *Call) js.Value { return Bool(nh(c).d.Renotify) })
	cl.Getter("silent", func(c *Call) js.Value { return Bool(nh(c).d.Silent) })
	cl.Getter("requireInteraction", func(c *Call) js.Value { return Bool(nh(c).d.RequireInteraction) })
	cl.Getter("data", func(c *Call) js.Value { return nh(c).data })
	cl.Getter("actions", func(c *Call) js.Value { return w.frozenArray(nil) })
	cl.Handlers("click", "show", "error", "close")
	cl.Method("close", 0, func(c *Call) js.Value {
		nh(c).close()
		return js.Undefined
	})
	// statics
	ctor := cl.Ctor()
	ctor.DefineAccessor("permission", w.Func("get permission", 0, func(c *Call) js.Value {
		return Str(w.notificationPermission())
	}), nil, true, true)
	ctor.DefineAccessor("maxActions", w.Func("get maxActions", 0, func(c *Call) js.Value {
		return Int(2) // Chromium's value; actions need a service worker
	}), nil, true, true)
	cl.Static("requestPermission", 0, func(c *Call) js.Value {
		var cb js.Value
		if v := c.Arg(0); !v.IsUndefined() {
			if !v.IsCallable() {
				c.TypeError("%s", "Failed to execute 'requestPermission' on 'Notification': The callback provided as parameter 1 is not a function.")
			}
			cb = v
		}
		p, resolve, _ := w.rt.NewPromise()
		answered := false
		finish := func(state string) {
			// always from a task: the legacy callback never runs inside
			// requestPermission itself
			w.host.PostTask("permission", func() {
				if answered || w.closed {
					return
				}
				answered = true
				if cb.IsCallable() {
					w.CallFunction(cb, js.Undefined, Str(state))
				}
				resolve(Str(state))
				w.PerformMicrotaskCheckpoint()
			})
		}
		h, ok := w.notificationHost()
		if !ok || !w.secureContext() || !w.fullyActive() {
			finish("denied")
			return p.Value()
		}
		h.RequestNotificationPermission(func(state string) {
			switch state {
			case "default", "granted", "denied":
			default:
				state = "denied"
			}
			finish(state)
		})
		return p.Value()
	})
}

// notificationURL parses an icon/badge/image URL ("" when it fails).
func (w *Window) notificationURL(c *Call, v js.Value) string {
	s := clipNotifStr(w.toStr(v))
	if s == "" {
		return ""
	}
	u, err := w.resolveURL(s)
	if err != nil || u == nil {
		return ""
	}
	return u.String()
}

// vibratePattern validates a VibratePattern (a number or a sequence of
// them) into a frozen array, clipped as the Vibration API does.
func (w *Window) vibratePattern(c *Call, v js.Value) js.Value {
	var vals []js.Value
	clipMS := func(x js.Value) js.Value {
		return Num(math.Min(maxVibrateMS, float64(toUint32(w.toNum(x)))))
	}
	if v.IsObject() {
		for i, x := range c.Sequence(v) {
			if i >= maxVibrateEntries {
				break
			}
			vals = append(vals, clipMS(x))
		}
	} else {
		vals = append(vals, clipMS(v))
	}
	if len(vals)%2 == 0 && len(vals) > 0 {
		vals = vals[:len(vals)-1] // a trailing pause means nothing
	}
	return w.frozenArray(vals)
}

// show runs the show steps (a task after construction).
func (n *notification) show() {
	w := n.w
	if w.closed || n.closed {
		return
	}
	h, ok := w.notificationHost()
	if !ok || !w.secureContext() || !w.fullyActive() || w.notificationPermission() != "granted" {
		n.closed = true
		w.FireEvent(n, "error", false, false)
		w.PerformMicrotaskCheckpoint()
		return
	}
	n.id = h.ShowNotification(n.d, n.event)
}

// event delivers an event from the host.
func (n *notification) event(kind string) {
	w := n.w
	if w.closed || n.closed {
		return
	}
	switch kind {
	case "show":
		w.FireEvent(n, "show", false, false)
	case "click":
		w.FireEvent(n, "click", false, true)
	case "close", "error":
		n.closed = true
		w.FireEvent(n, kind, false, false)
	default:
		return
	}
	w.PerformMicrotaskCheckpoint()
}

// close is Notification.close().
func (n *notification) close() {
	if n.closed {
		return
	}
	n.closed = true
	if n.id == 0 {
		return // not shown (yet): nothing to close, no event
	}
	if h, ok := n.w.notificationHost(); ok {
		h.CloseNotification(n.id)
	}
	n.w.host.PostTask("notification", func() {
		if !n.w.closed {
			n.w.FireEvent(n, "close", false, false)
			n.w.PerformMicrotaskCheckpoint()
		}
	})
}
