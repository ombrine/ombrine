package webapi_test

import (
	"testing"

	jsrt "browser/js"
	"browser/webapi/webapitest"
)

// secureEnv is newEnv on an https URL (secure context).
func secureEnv(t *testing.T, body string) *webapitest.Env {
	t.Helper()
	return webapitest.New(t, "<!doctype html><html><head><title>Test</title></head><body>"+body+"</body></html>",
		webapitest.Options{URL: "https://example.test/"})
}

func TestClipboardAPI(t *testing.T) {
	e := secureEnv(t, `<textarea id=t>hello world</textarea><p id=p>para text</p>`)
	check(t, e,
		`typeof navigator.clipboard + ',' + typeof navigator.clipboard.writeText + ',' + typeof ClipboardItem`, "object,function,function",
		`navigator.clipboard instanceof EventTarget`, "true",
		`document.queryCommandSupported('copy') + ',' + document.queryCommandSupported('cut') + ',' + document.queryCommandSupported('paste') + ',' + document.queryCommandSupported('bold')`, "true,true,false,false",
	)
	// no user activation: writes fail, the clipboard is untouched
	e.Clipboard = "before"
	e.Run(`var r = []; navigator.clipboard.writeText('x').then(function(){ r.push('ok') }, function(e){ r.push(e.name) });
		document.getElementById('t').select();
		r.push(document.execCommand('copy'), document.queryCommandEnabled('copy'))`)
	e.RunTasks()
	check(t, e, `r.join()`, "false,false,NotAllowedError")
	if e.Clipboard != "before" {
		t.Fatalf("clipboard written without activation: %q", e.Clipboard)
	}
	// with activation
	e.Activation = true
	e.Run(`r = []; navigator.clipboard.writeText('copied text').then(function(){ r.push('ok') }, function(e){ r.push(e.name) })`)
	e.RunTasks()
	check(t, e, `r.join()`, "ok")
	if e.Clipboard != "copied text" {
		t.Fatalf("writeText: clipboard %q", e.Clipboard)
	}
	// execCommand('copy') copies the selection of a script-selected textarea
	e.Run(`var evs = []; document.addEventListener('copy', function(e){ evs.push(e.type + ':' + e.isTrusted + ':' + (e.clipboardData instanceof DataTransfer) + ':' + e.target.id) });
		document.getElementById('t').setSelectionRange(0, 5); r = [document.queryCommandEnabled('copy'), document.execCommand('copy')]`)
	check(t, e, `r.join() + ' ' + evs.join()`, "true,true copy:true:true:t")
	if e.Clipboard != "hello" {
		t.Fatalf("execCommand copy: clipboard %q", e.Clipboard)
	}
	// a copy listener can replace the data
	e.Run(`document.addEventListener('copy', function(e){ e.clipboardData.setData('text', 'custom'); e.preventDefault() }, {once: true});
		document.execCommand('copy')`)
	if e.Clipboard != "custom" {
		t.Fatalf("copy event setData: clipboard %q", e.Clipboard)
	}
	// cut removes the selection from the control
	e.Run(`var t = document.getElementById('t'); t.focus(); t.setSelectionRange(5, 11); var inputs = 0; t.oninput = function(){ inputs++ };
		document.execCommand('cut')`)
	check(t, e, `t.value + '|' + inputs + '|' + t.selectionStart`, "hello|1|5")
	if e.Clipboard != " world" {
		t.Fatalf("cut: clipboard %q", e.Clipboard)
	}
	// document selection
	e.Run(`t.blur(); getSelection().selectAllChildren(document.getElementById('p')); document.execCommand('copy')`)
	if e.Clipboard != "para text" {
		t.Fatalf("copy document selection: clipboard %q", e.Clipboard)
	}
	// write() with a ClipboardItem
	e.Run(`r = []; navigator.clipboard.write([new ClipboardItem({'text/plain': new Blob(['from blob'], {type: 'text/plain'})})]).then(function(){ r.push('ok') }, function(e){ r.push(e.name + e.message) })`)
	e.RunTasks()
	check(t, e, `r.join()`, "ok")
	if e.Clipboard != "from blob" {
		t.Fatalf("write: clipboard %q", e.Clipboard)
	}
	// reads are denied unless the host grants clipboard-read
	e.Run(`r = []; navigator.clipboard.readText().then(function(v){ r.push(v) }, function(e){ r.push(e.name) })`)
	e.RunTasks()
	check(t, e, `r.join()`, "NotAllowedError")
	e.ClipboardRead = "granted"
	e.Run(`r = []; navigator.clipboard.readText().then(function(v){ r.push(v) }, function(e){ r.push(e.name) })`)
	e.RunTasks()
	check(t, e, `r.join()`, "from blob")
	noErrors(t, e)
}

func TestClipboardInsecureContext(t *testing.T) {
	e := webapitest.New(t, `<p>x</p>`, webapitest.Options{URL: "http://example.test/"})
	check(t, e, `typeof navigator.clipboard + ',' + typeof ClipboardItem + ',' + typeof DataTransfer`, "undefined,undefined,function")
}

func TestPermissionsQuery(t *testing.T) {
	// PermissionStatus.name is Chromium's internal name ("clipboard_write"), as measured.
	e := secureEnv(t, `<p>x</p>`)
	e.Run(`var r = []; Promise.all(['clipboard-write', 'clipboard-read', 'geolocation', 'bogus'].map(function(n){
		return navigator.permissions.query({name: n}).then(function(s){ return s.name + '=' + s.state + ':' + (s instanceof PermissionStatus) }, function(e){ return n + '!' + e.name })
	})).then(function(a){ r = a })`)
	e.RunTasks()
	check(t, e, `r.join()`, "clipboard_write=granted:true,clipboard_read=denied:true,geolocation=denied:true,bogus!TypeError")
}

func TestNetworkInformationAndMediaError(t *testing.T) {
	e := newEnv(t, `<video id=v></video>`)
	check(t, e,
		`var c = navigator.connection; [c instanceof NetworkInformation, c instanceof EventTarget, c.effectiveType, c.rtt, c.downlink, c.saveData, 'type' in c].join()`, "true,true,4g,50,10,false,false",
		`[typeof MediaError, MediaError.MEDIA_ERR_ABORTED, MediaError.MEDIA_ERR_SRC_NOT_SUPPORTED, MediaError.prototype.MEDIA_ERR_DECODE, 'code' in MediaError.prototype].join()`, "function,1,4,3,true",
		`(function(){ try { new MediaError(); return 'constructed' } catch (e) { return e.name } })()`, "TypeError",
		`document.getElementById('v').error`, "null",
	)
}

func TestDocumentAll(t *testing.T) {
	e := newEnv(t, `<div id=a></div><form name=f></form><img name=i><span name=s></span><p id=dup></p><b id=dup></b>`)
	check(t, e,
		`typeof document.all`, "undefined",
		`document.all == null && document.all == undefined && document.all !== undefined && !document.all`, "true",
		`document.all === document.all && document.all instanceof HTMLAllCollection`, "true",
		`document.all.length === document.getElementsByTagName('*').length`, "true",
		`document.all[0].localName + ',' + document.all(0).localName + ',' + document.all.item(0).localName`, "html,html,html",
		`document.all.a.id + ',' + document.all('a').id + ',' + document.all.namedItem('f').localName + ',' + document.all.i.localName`, "a,a,form,img",
		`String(document.all.s) + ',' + document.all.namedItem('s')`, "undefined,null",
		`document.all.dup.length + ',' + (document.all('dup') instanceof HTMLCollection)`, "2,true",
		`document.all(1e9) + ',' + document.all.item()`, "null,null",
	)
	noErrors(t, e)
}

func TestWindowNamedAccessFrames(t *testing.T) {
	e := newEnv(t, `<iframe id=byid></iframe><iframe name=byname></iframe><div id=d></div>`)
	// without a frame host there is no WindowProxy: an iframe found by id
	// is the element, one found only by name is not a named element
	check(t, e,
		`window.byid instanceof HTMLIFrameElement`, "true",
		`typeof window.byname`, "undefined",
		`window.d.localName`, "div",
	)
}

// External review 2026-12-23 reproduction: a custom thenable kept the
// fulfillment callback of clipboard.write and called it again after the
// user activation was gone, overwriting the system clipboard.
func TestAuditClipboardRepeatedCompletion(t *testing.T) {
	e := secureEnv(t, `<p>test</p>`)
	e.Activation = true
	e.Run(`var complete; navigator.clipboard.write([new ClipboardItem({'text/plain': {then: function(ok) { complete = ok; ok('first'); }}})]);`)
	e.RunTasks()
	if e.Clipboard != "first" {
		t.Fatalf("setup failed: %q", e.Clipboard)
	}
	e.Activation = false
	e.Clipboard = "user replacement"
	e.Run(`complete('second')`)
	e.RunTasks()
	if e.Clipboard != "user replacement" {
		t.Fatalf("clipboard changed without new authorization: %q", e.Clipboard)
	}
}

// One clipboard.write call writes at most once, whatever a thenable
// ClipboardItem value does with the callbacks it is given (they are the
// one-shot resolving functions of a promise, observed with the original
// Promise.prototype.then).
func TestClipboardThenableSettlesOnce(t *testing.T) {
	e := secureEnv(t, `<p>x</p>`)
	e.Activation = true
	// repeated fulfill: the first value wins, the write settles once
	e.Run(`var r = [], keep = {};
		function item(fn) { return new ClipboardItem({'text/plain': {then: fn}}) }
		navigator.clipboard.write([item(function(ok, err) { keep.ok1 = ok; ok('one'); ok('two'); err(new Error('late')) })])
			.then(function() { r.push('ok') }, function(e) { r.push(e.name) })`)
	e.RunTasks()
	check(t, e, `r.join()`, "ok")
	if e.Clipboard != "one" {
		t.Fatalf("repeated fulfill: clipboard %q, want one", e.Clipboard)
	}
	e.Run(`keep.ok1('three')`)
	e.RunTasks()
	if e.Clipboard != "one" {
		t.Fatalf("retained fulfill wrote again: %q", e.Clipboard)
	}
	// reject then fulfill: nothing is written, the write rejects once
	e.Clipboard = "before"
	e.Run(`r = [];
		navigator.clipboard.write([item(function(ok, err) { keep.ok2 = ok; err(new Error('no')); ok('after-reject') })])
			.then(function() { r.push('ok') }, function(e) { r.push(e.name) })`)
	e.RunTasks()
	check(t, e, `r.join()`, "NotAllowedError")
	e.Run(`keep.ok2('later')`)
	e.RunTasks()
	if e.Clipboard != "before" {
		t.Fatalf("reject then fulfill: clipboard %q, want before", e.Clipboard)
	}
	// a then that throws after fulfilling does not undo or repeat it
	e.Run(`r = [];
		navigator.clipboard.write([item(function(ok) { ok('thrown'); throw new Error('x') })])
			.then(function() { r.push('ok') }, function(e) { r.push(e.name) })`)
	e.RunTasks()
	check(t, e, `r.join()`, "ok")
	if e.Clipboard != "thrown" {
		t.Fatalf("then throwing after fulfill: clipboard %q", e.Clipboard)
	}
	// getType settles once as well
	e.Run(`r = []; var gi = item(function(ok) { keep.ok3 = ok; ok('g1'); ok('g2') });
		gi.getType('text/plain').then(function(b) { return b.text() }).then(function(s) { r.push(s) });
		gi.getType('text/plain').then(function(b) { return b.text() }).then(function(s) { r.push(s) })`)
	e.RunTasks()
	check(t, e, `r.join()`, "g1,g1")
	// Promise.prototype.then replaced by the page is not used to observe
	// the value
	e.Clipboard = "before"
	e.Run(`r = []; var origThen = Promise.prototype.then;
		Promise.prototype.then = function(a, b) { r.push('hooked'); return origThen.call(this, a, b) };
		navigator.clipboard.write([new ClipboardItem({'text/plain': Promise.resolve('via-promise')})]);
		Promise.prototype.then = origThen`)
	e.RunTasks()
	if e.Clipboard != "via-promise" {
		t.Fatalf("promise value: clipboard %q", e.Clipboard)
	}
	check(t, e, `r.join()`, "")
	noErrors(t, e)
}

// The activation checked by write() authorizes that one write: a value
// that arrives after the activation expired is still written once (as in
// Chromium; promise-valued ClipboardItems exist for data that arrives
// later), but the retained callbacks never write again.
func TestClipboardFulfillAfterActivationExpires(t *testing.T) {
	e := secureEnv(t, `<p>x</p>`)
	e.Activation = true
	e.Clipboard = "before"
	e.Run(`var r = [], late;
		navigator.clipboard.write([new ClipboardItem({'text/plain': {then: function(ok) { late = ok }}})])
			.then(function() { r.push('ok') }, function(e) { r.push(e.name) })`)
	e.RunTasks()
	if e.Clipboard != "before" {
		t.Fatalf("written before the value arrived: %q", e.Clipboard)
	}
	e.Activation = false
	e.Run(`late('deferred')`)
	e.RunTasks()
	check(t, e, `r.join()`, "ok")
	if e.Clipboard != "deferred" {
		t.Fatalf("deferred value: clipboard %q", e.Clipboard)
	}
	e.Clipboard = "user copy"
	e.Run(`late('again')`)
	e.RunTasks()
	if e.Clipboard != "user copy" {
		t.Fatalf("retained callback wrote after the activation expired: %q", e.Clipboard)
	}
	// a new write without activation is refused outright
	e.Run(`r = []; navigator.clipboard.write([new ClipboardItem({'text/plain': 'nope'})]).then(function() { r.push('ok') }, function(e) { r.push(e.name) })`)
	e.RunTasks()
	check(t, e, `r.join()`, "NotAllowedError")
	if e.Clipboard != "user copy" {
		t.Fatalf("write without activation: clipboard %q", e.Clipboard)
	}
}

// A completion that arrives after the document was torn down (its window
// closed, e.g. the frame removed or navigated) never reaches the system
// clipboard, even when another realm calls the retained callback.
func TestClipboardFulfillAfterTeardown(t *testing.T) {
	e := secureEnv(t, `<p>x</p>`)
	e.Activation = true
	e.Clipboard = "before"
	e.Run(`var late; navigator.clipboard.write([new ClipboardItem({'text/plain': {then: function(ok) { late = ok }}})]).catch(function() {})`)
	e.RunTasks()
	late := e.Eval(`late`)
	if !late.IsCallable() {
		t.Fatal("thenable not called")
	}
	e.W.Close()
	rt := e.W.Runtime()
	if _, err := rt.Call(late, jsrt.Undefined, jsrt.String("after-teardown")); err != nil {
		t.Fatalf("calling the retained callback: %v", err)
	}
	rt.RunJobs()
	if e.Clipboard != "before" {
		t.Fatalf("clipboard written after teardown: %q", e.Clipboard)
	}
}
