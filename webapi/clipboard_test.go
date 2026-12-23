package webapi_test

import (
	"testing"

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
	e := secureEnv(t, `<p>x</p>`)
	e.Run(`var r = []; Promise.all(['clipboard-write', 'clipboard-read', 'geolocation', 'bogus'].map(function(n){
		return navigator.permissions.query({name: n}).then(function(s){ return s.name + '=' + s.state + ':' + (s instanceof PermissionStatus) }, function(e){ return n + '!' + e.name })
	})).then(function(a){ r = a })`)
	e.RunTasks()
	check(t, e, `r.join()`, "clipboard-write=granted:true,clipboard-read=denied:true,geolocation=denied:true,bogus!TypeError")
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
