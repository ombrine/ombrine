package engine

import "testing"

// TestCrossRealmBrandChecks: platform objects of a same-origin iframe's
// realm pass the parent's WebIDL conversions (brand checks do not depend
// on the realm): an iframe's AbortSignal in Request, addEventListener,
// AbortSignal.any (aborting it aborts the parent's followers, with the
// reason seen in the parent's realm), and its Blob and Headers (dogfood2
// news abortsignal-cross-realm, washingtonpost).
func TestCrossRealmBrandChecks(t *testing.T) {
	got := sivResult(t, `<!doctype html><iframe id=f></iframe><script>
var W = f.contentWindow, out = [];
function t(fn) { try { out.push(fn()) } catch (e) { out.push(e.name) } }
var ac = new W.AbortController();
var req; t(function () { req = new Request('/x', {signal: ac.signal}); return 'req' });
var calls = 0; t(function () { addEventListener('x', function () { calls++ }, {signal: ac.signal}); return 'listen' });
var any; t(function () { any = AbortSignal.any([ac.signal]); return 'any' });
dispatchEvent(new Event('x'));
ac.abort(new W.Error('why'));
dispatchEvent(new Event('x'));
out.push(calls, req.signal.aborted, any.aborted, req.signal.reason instanceof W.Error, req.signal.reason.message);
var ac2 = new W.AbortController(); ac2.abort();
t(function () { return new Request('/y', {signal: ac2.signal}).signal.reason.name });
var b = new W.Blob(['ab', 'c'], {type: 'text/plain'});
t(function () { return new Blob([b, 'd']).size });
t(function () { var fd = new FormData(); fd.append('f', b, 'n.txt'); return fd.get('f').size + fd.get('f').name });
t(function () { return URL.createObjectURL(b).slice(0, 5) });
t(function () { var h = new W.Headers({'X-A': '1'}); return new Headers(h).get('x-a') });
t(function () { new Request('/z', {signal: {}}); return 'bad' });
console.log('RESULT ' + out.join(' '));
</script>`)
	if want := "req listen any 1 true true true why AbortError 4 3n.txt blob: 1 TypeError"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
