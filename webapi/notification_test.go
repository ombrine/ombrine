package webapi_test

import (
	"testing"

	"browser/webapi"
	"browser/webapi/webapitest"
)

// notifHost is a test NotificationHost: perm is the permission, a
// request with activation grants it.
type notifHost struct {
	*webapitest.Host
	perm   string
	asked  int
	shown  []webapi.NotificationData
	events []func(string)
	closed []uint64
}

func (h *notifHost) NotificationPermission() string { return h.perm }

func (h *notifHost) RequestNotificationPermission(done func(string)) {
	h.asked++
	if h.perm == "default" && h.Activation {
		h.perm = "granted"
	}
	done(h.perm)
}

func (h *notifHost) ShowNotification(n webapi.NotificationData, events func(string)) uint64 {
	if h.perm != "granted" {
		h.PostTask("t", func() { events("error") })
		return 0
	}
	h.shown = append(h.shown, n)
	h.events = append(h.events, events)
	return uint64(len(h.shown))
}

func (h *notifHost) CloseNotification(id uint64) { h.closed = append(h.closed, id) }

func notifEnv(t *testing.T, url, perm string) (*webapitest.Env, *notifHost) {
	t.Helper()
	nh := &notifHost{perm: perm}
	e := webapitest.New(t, "<!doctype html><body>", webapitest.Options{URL: url,
		WrapHost: func(h *webapitest.Host) webapi.Host { nh.Host = h; return nh }})
	return e, nh
}

func TestNotificationInsecureContext(t *testing.T) {
	e, nh := notifEnv(t, "http://example.test/", "granted")
	check(t, e,
		`typeof Notification + ',' + Notification.permission + ',' + Notification.maxActions`, "function,denied,2",
	)
	e.Run(`var r = []; var n = new Notification('x'); n.onerror = function(){ r.push('error') }; n.onshow = function(){ r.push('show') };
		Notification.requestPermission().then(function(s){ r.push('req:' + s) });
		navigator.permissions.query({name: 'notifications'}).then(function(s){ r.push('q:' + s.state) })`)
	e.RunTasks()
	check(t, e, `r.sort().join()`, "error,q:denied,req:denied")
	if len(nh.shown) != 0 || nh.asked != 0 {
		t.Fatalf("insecure context reached the host: shown %d asked %d", len(nh.shown), nh.asked)
	}
}

func TestNotificationRequestPermission(t *testing.T) {
	e, nh := notifEnv(t, "https://example.test/", "default")
	check(t, e, `Notification.permission`, "default")
	e.Run(`var r = []; navigator.permissions.query({name: 'notifications'}).then(function(s){ r.push('q:' + s.state) });
		var sync = true; Notification.requestPermission(function(s){ r.push('cb:' + s + ':' + sync) }).then(function(s){ r.push('p:' + s) }); sync = false`)
	e.RunTasks()
	check(t, e, `r.join()`, "q:prompt,cb:default:false,p:default")
	// with activation the (fake) prompt grants
	e.Activation = true
	e.Run(`r = []; Notification.requestPermission().then(function(s){ r.push(s + ':' + Notification.permission) })`)
	e.RunTasks()
	check(t, e, `r.join()`, "granted:granted")
	if nh.asked != 2 {
		t.Fatalf("asked %d", nh.asked)
	}
	// a non-function callback throws
	check(t, e, `(function(){ try { Notification.requestPermission(5) } catch (e) { return e.name } })()`, "TypeError")
}

func TestNotificationShowEvents(t *testing.T) {
	e, nh := notifEnv(t, "https://example.test/a/", "granted")
	e.Run(`var r = []; var n = new Notification('Hello', {body: 'World', tag: 't1', dir: 'rtl', lang: 'en', data: {a: [1]}, icon: 'i.png', requireInteraction: true, vibrate: [100, 200, 300, 400]});
		['show', 'click', 'close', 'error'].forEach(function(k){ n.addEventListener(k, function(ev){ r.push(k + ':' + ev.isTrusted) }) });`)
	check(t, e,
		`[n.title, n.body, n.tag, n.dir, n.lang, n.icon, n.requireInteraction, n.silent, n.renotify, n.data.a[0], n.vibrate.join('/'), Object.isFrozen(n.vibrate), n.actions.length, typeof n.timestamp].join()`,
		"Hello,World,t1,rtl,en,https://example.test/a/i.png,true,false,false,1,100/200/300,true,0,number",
		`n instanceof EventTarget`, "true",
	)
	if len(nh.shown) != 0 {
		t.Fatal("shown before the task ran")
	}
	e.RunTasks()
	if len(nh.shown) != 1 || nh.shown[0].Title != "Hello" || nh.shown[0].Body != "World" || nh.shown[0].Tag != "t1" || !nh.shown[0].RequireInteraction {
		t.Fatalf("shown %+v", nh.shown)
	}
	nh.events[0]("show")
	nh.events[0]("click")
	check(t, e, `r.join()`, "show:true,click:true")
	e.Run(`n.close(); n.close()`)
	e.RunTasks()
	check(t, e, `r.join()`, "show:true,click:true,close:true")
	if len(nh.closed) != 1 || nh.closed[0] != 1 {
		t.Fatalf("closed %v", nh.closed)
	}
	// events after close are ignored
	nh.events[0]("click")
	check(t, e, `r.length`, "3")

	// a host-side close ends it; close() then does nothing
	e.Run(`var n2 = new Notification('two'); var r2 = []; n2.onclose = function(){ r2.push('close') }`)
	e.RunTasks()
	nh.events[1]("close")
	e.Run(`n2.close()`)
	e.RunTasks()
	check(t, e, `r2.join()`, "close")
	if len(nh.closed) != 1 {
		t.Fatalf("close() after the host closed it: %v", nh.closed)
	}
	// close() before the show task: never shown, no event
	e.Run(`var n3 = new Notification('three'); var r3 = 0; n3.onclose = function(){ r3++ }; n3.close()`)
	e.RunTasks()
	check(t, e, `r3`, "0")
	if len(nh.shown) != 2 {
		t.Fatalf("closed notification was shown: %d", len(nh.shown))
	}
}

func TestNotificationConstructorErrors(t *testing.T) {
	e, _ := notifEnv(t, "https://example.test/", "granted")
	for _, src := range []string{
		`new Notification()`,
		`Notification('x')`,
		`new Notification('x', {dir: 'up'})`,
		`new Notification('x', {actions: [{action: 'a', title: 'A'}]})`,
		`new Notification('x', {renotify: true})`,
		`new Notification('x', {silent: true, vibrate: [1]})`,
		`new Notification('x', 5)`,
	} {
		check(t, e, `(function(){ try { `+src+`; return 'ok' } catch (e) { return e.name } })()`, "TypeError")
	}
	check(t, e, `(function(){ try { new Notification('x', {data: function(){}}); return 'ok' } catch (e) { return e.name } })()`, "DataCloneError")
	check(t, e, `new Notification('x', {renotify: true, tag: 'a', silent: null}).renotify`, "true")
}
