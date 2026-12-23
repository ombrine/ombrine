package webapi_test

import "testing"

// window.event is the event being handled while a listener runs (DOM "inner
// invoke"), for any target type, restored after nested dispatches, and left
// unset for listeners inside shadow trees. React reads it to choose the
// priority of state updates made from native listeners.
func TestWindowEventDuringDispatch(t *testing.T) {
	e := msgEnv(t, "http://a.test/")
	e.Run(`var log = [String(window.event)];
var d = document.getElementById('d');
d.addEventListener('foo', function(ev) {
  log.push('foo:' + (window.event === ev));
  d.dispatchEvent(new Event('bar'));
  log.push('after-nested:' + (window.event === ev));
});
d.addEventListener('bar', function(ev) { log.push('bar:' + (window.event === ev)) });
d.dispatchEvent(new Event('foo'));
log.push('outside:' + String(window.event));
var host = document.createElement('div'); document.body.appendChild(host);
var sr = host.attachShadow({mode: 'open'}); var inner = document.createElement('span'); sr.appendChild(inner);
inner.addEventListener('s', function(ev) { log.push('shadow:' + String(window.event)) });
host.addEventListener('s', function(ev) { log.push('host:' + (window.event === ev)) });
inner.dispatchEvent(new Event('s', {bubbles: true, composed: true}));
d.setAttribute('onclick', "log.push('inline:' + (window.event === event) + ':' + window.event.type)");
d.click();
var mc = new MessageChannel();
mc.port2.onmessage = function(ev) { log.push('port:' + (window.event === ev) + ':' + window.event.type) };
mc.port1.postMessage(1);`)
	got := waitLog(t, e, 9)
	want := "undefined,foo:true,bar:true,after-nested:true,outside:undefined,shadow:undefined,host:true,inline:true:click,port:true:message"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if v := e.String("String(window.event)"); v != "undefined" {
		t.Errorf("window.event after dispatch = %s", v)
	}
}
