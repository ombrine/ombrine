package webapi_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/webapi/webapitest"
)

func testFontBytes(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "testdata", "oracle", "fonts", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// setBytes stores b as a Uint8Array in globalThis[name].
func setBytes(t *testing.T, e *webapitest.Env, name string, b []byte) {
	t.Helper()
	v, err := e.W.NewUint8Array(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.W.Runtime().Global().Set(e.W.Runtime(), name, v); err != nil {
		t.Fatal(err)
	}
}

func TestFontFaceConstructorAndAttributes(t *testing.T) {
	e := webapitest.New(t, `<p>x</p>`)
	e.Expect(`typeof self.FontFace + ' ' + typeof FontFaceSet + ' ' + typeof FontFaceSetLoadEvent`, "function function function")
	e.Eval(`var f = new FontFace('My Font', 'url(a.woff2) format("woff2"), local(Arial)')`)
	e.Expect(`[f.family, f.status, f.style, f.weight, f.stretch, f.unicodeRange, f.featureSettings, f.variationSettings, f.display, f.ascentOverride, f.descentOverride, f.lineGapOverride, f.sizeAdjust].join('|')`,
		"My Font|unloaded|normal|normal|normal|U+0-10FFFF|normal|normal|auto|normal|normal|normal|100%")
	e.Eval(`var g = new FontFace('G', 'url(g.ttf)', {weight: '100 900', style: 'oblique 10deg', display: 'swap', unicodeRange: 'U+0-FF, U+2000-206F', sizeAdjust: '90%', ascentOverride: '80%', featureSettings: '"liga" 0'})`)
	e.Expect(`[g.weight, g.style, g.display, g.unicodeRange, g.sizeAdjust, g.ascentOverride, g.featureSettings, g.status].join('|')`,
		"100 900|oblique 10deg|swap|U+0-FF, U+2000-206F|90%|80%|\"liga\" 0|unloaded")
	// setters validate
	e.Expect(`g.weight = 'bold'; g.weight`, "bold")
	e.Expect(`try { g.weight = 'heavy'; 'no' } catch (x) { x.name + ' ' + (x instanceof DOMException) }`, "SyntaxError true")
	e.Expect(`try { g.display = 'sometimes'; 'no' } catch (x) { x.name }`, "SyntaxError")
	e.Expect(`try { g.sizeAdjust = '-5%'; 'no' } catch (x) { x.name }`, "SyntaxError")
	e.Expect(`g.family = 'Other'; g.family`, "Other")
	// invalid constructor arguments: status error, loaded rejects with SyntaxError
	e.Eval(`var bad = new FontFace('B', 'not a url'); var badDesc = new FontFace('D', 'url(x)', {weight: 'nope'});
		var why = []; bad.loaded.catch(function (x) { why.push(x.name) }); badDesc.load().catch(function (x) { why.push(x.name) })`)
	e.RunTasks()
	e.Expect(`bad.status + ' ' + badDesc.status + ' ' + why.join()`, "error error SyntaxError,SyntaxError")
	e.Expect(`try { new FontFace('x'); 'no' } catch (x) { x.name }`, "TypeError")
}

func TestFontFaceBinarySource(t *testing.T) {
	e := webapitest.New(t, `<p>x</p>`)
	setBytes(t, e, "boxBytes", testFontBytes(t, "wfbox.ttf"))
	setBytes(t, e, "woff2Bytes", testFontBytes(t, "wfbox.woff2"))
	e.Eval(`var a = new FontFace('A', boxBytes.buffer); var b = new FontFace('B', woff2Bytes);
		var c = new FontFace('C', new Uint8Array([1, 2, 3, 4]));
		var res = []; a.loaded.then(function (f) { res.push('a ' + (f === a)) });
		c.loaded.catch(function (x) { res.push('c ' + x.name) })`)
	e.RunTasks()
	e.Expect(`a.status + ' ' + b.status + ' ' + c.status + ' ' + res.sort().join()`, "loaded loaded error a true,c SyntaxError")
	e.Expect(`a.load() === a.loaded`, "true")
}

func TestFontFaceSetMembership(t *testing.T) {
	e := webapitest.New(t, `<p>x</p>`)
	setBytes(t, e, "boxBytes", testFontBytes(t, "wfbox.ttf"))
	e.Eval(`var s = document.fonts; var a = new FontFace('A', boxBytes); var b = new FontFace('B', 'url(b.ttf)')`)
	e.Expect(`s.size + ' ' + s.status + ' ' + s.has(a)`, "0 loaded false")
	e.Expect(`s.add(a) === s`, "true")
	e.Eval(`s.add(b); s.add(a)`)
	e.Expect(`s.size + ' ' + s.has(a) + ' ' + s.has(b)`, "2 true true")
	e.Expect(`var o = []; s.forEach(function (f, g, set) { o.push(f.family + (f === g) + (set === s)) }); o.join()`, "Atruetrue,Btruetrue")
	e.Expect(`[...s].map(function (f) { return f.family }).join() + ' ' + [...s.values()].length + ' ' + [...s.entries()][0][1].family + ' ' + [...s.keys()].length`, "A,B 2 A 2")
	e.Expect(`s.delete(a) + ' ' + s.delete(a) + ' ' + s.size`, "true false 1")
	e.Eval(`s.clear()`)
	e.Expect(`s.size`, "0")
	e.Expect(`try { s.add({}); 'no' } catch (x) { x.name }`, "TypeError")
	e.Expect(`try { s.check('not a font'); 'no' } catch (x) { x.name }`, "SyntaxError")
	e.Eval(`var rej; s.load('also not a font').catch(function (x) { rej = x.name })`)
	e.RunTasks()
	e.Expect(`rej`, "SyntaxError")
}

func TestFontFaceSetLoading(t *testing.T) {
	box := testFontBytes(t, "wfbox.ttf")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/cors/"):
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Write(box)
		case r.URL.Path == "/plain.ttf":
			w.Write(box) // no ACAO: fails the CORS check
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := webapitest.New(t, `<p>x</p>`)
	e.Eval(`var log = []; var s = document.fonts; var base = '` + srv.URL + `';
		s.onloading = function (ev) { log.push('loading:' + ev.fontfaces.length + ':' + (ev instanceof FontFaceSetLoadEvent)) };
		s.addEventListener('loadingdone', function (ev) { log.push('done:' + ev.fontfaces.map(function (f) { return f.family }).join('+')) });
		s.addEventListener('loadingerror', function (ev) { log.push('error:' + ev.fontfaces.map(function (f) { return f.family }).join('+')) });
		var good = new FontFace('Good', 'url(' + base + '/cors/box.ttf)', {unicodeRange: 'U+0-FF'});
		var other = new FontFace('Good', 'url(' + base + '/cors/other.ttf)', {unicodeRange: 'U+400-4FF'});
		var nocors = new FontFace('NoCors', 'url(' + base + '/plain.ttf)');
		var fallback = new FontFace('Fallback', 'url(' + base + '/missing.ttf), url(' + base + '/cors/box2.ttf)');
		s.add(good); s.add(other); s.add(nocors); s.add(fallback);
		log.push('check:' + s.check('10px Good', 'abc'));
		var ready = false; var r0 = s.ready; s.ready.then(function (x) { ready = (x === s) });
		var loaded;
		s.load('bold 10px Good, serif', 'hello').then(function (l) { loaded = l.map(function (f) { return f.family + ' ' + f.unicodeRange }).join() });
		log.push('status:' + s.status + ':' + good.status + ':' + other.status);
		var r1 = s.ready; log.push('replaced:' + (r1 !== r0));
		var errName; nocors.load().catch(function (x) { errName = x.name });
		fallback.load();`)
	if !e.WaitJS(10*time.Second, `loaded !== undefined && errName !== undefined && fallback.status == 'loaded' && ready`) {
		t.Fatalf("not loaded: %s", e.String(`JSON.stringify({log, loaded, errName, f: fallback.status, ready})`))
	}
	e.RunTasks()
	e.Expect(`loaded`, "Good U+0-FF")
	e.Expect(`errName + ' ' + nocors.status + ' ' + other.status`, "NetworkError error unloaded")
	e.Expect(`s.check('10px Good', 'abc') + ' ' + s.check('10px Good', '\u0410') + ' ' + s.check('10px Unknown')`, "true false true")
	e.Expect(`s.status + ' ' + (s.ready === r1)`, "loaded true")
	got := e.String(`log.join(' ')`)
	for _, want := range []string{"check:false", "status:loading:loading:unloaded", "replaced:true", "loading:0:true", "error:NoCors"} {
		if !strings.Contains(got, want) {
			t.Errorf("log %q lacks %q", got, want)
		}
	}
	if !strings.Contains(got, "done:") || !strings.Contains(got, "Good") || !strings.Contains(got, "Fallback") {
		t.Errorf("loadingdone: %q", got)
	}
	e.Expect(`var ev = new FontFaceSetLoadEvent('x', {fontfaces: [good]}); ev.type + ' ' + ev.fontfaces[0].family + ' ' + Object.isFrozen(ev.fontfaces)`, "x Good true")
	e.Expect(`new FontFaceSetLoadEvent('y').fontfaces.length`, "0")
}
