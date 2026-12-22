package webapi_test

import (
	"testing"
)

// WPT css/css-highlight-api: Highlight setlike, HighlightRegistry maplike,
// CSS.highlights.
func TestHighlightSetlike(t *testing.T) {
	e := newEnv(t, `<p id=p>hello world</p>`)
	e.Run(`
	  var r1 = document.createRange(), r2 = document.createRange();
	  var sr = new StaticRange({startContainer: document.body, startOffset: 0, endContainer: document.body, endOffset: 0});
	`)
	T := func(src string) string {
		return `(() => { try { return String(` + src + `) } catch (e) { return 'threw:' + e.name } })()`
	}
	check(t, e,
		T(`(() => { const h = new Highlight(); return [h.type, h.priority, h.size] })()`), "highlight,0,0",
		T(`new Highlight(r1, r1, sr).size`), "2",
		T(`new Highlight(r1, 1)`), "threw:TypeError",
		T(`new Highlight().add(1)`), "threw:TypeError",
		T(`(() => { const h = new Highlight(); h.type = 'bogus'; const a = h.type; h.type = 'spelling-error'; return a + ',' + h.type })()`), "highlight,spelling-error",
		T(`(() => { const h = new Highlight(); h.priority = 2.7; const a = h.priority; h.priority = -1; const b = h.priority; h.priority = 2147483648; return [a, b, h.priority] })()`), "2,-1,-2147483648",
		T(`(() => { const h = new Highlight(); return [h.add(r1) === h, h.add(r1).size, h.has(r1), h.has(r2), h.delete(r1), h.delete(r1), h.has(r1)] })()`), "true,1,true,false,true,false,false",
		T(`new Highlight().delete(5)`), "threw:TypeError",
		T(`new Highlight().has(null)`), "threw:TypeError",
		T(`(() => { const h = new Highlight(r1, r2, sr); const out = []; h.forEach(function (v, k, s) { out.push(v === k, s === h, this.x) }, {x: 7}); return out })()`), "true,true,7,true,true,7,true,true,7",
		T(`(() => { const h = new Highlight(r1, r2); const a = [...h]; const e = [...h.entries()]; return [a[0] === r1, a[1] === r2, e[0][0] === r1, e[0][1] === r1, [...h.keys()].length] })()`), "true,true,true,true,2",
		T(`Object.prototype.toString.call(new Highlight().values())`), "[object Highlight Iterator]",
		T(`Highlight.prototype[Symbol.iterator] === Highlight.prototype.values && Highlight.prototype.keys !== Highlight.prototype.values`), "true",
		T(`(() => { const h = new Highlight(r1, r2); h.clear(); return h.size })()`), "0",
		T(`(() => { const h = new Highlight(r1); const it = h.values(); h.add(r2); it.next(); return it.next().value === r2 })()`), "true",
		T(`Highlight()`), "threw:TypeError",
		T(`String(new Highlight())`), "[object Highlight]",
	)
	noErrors(t, e)
}

func TestHighlightRegistry(t *testing.T) {
	e := newEnv(t, `<p id=p>hello world</p>`)
	T := func(src string) string {
		return `(() => { try { return String(` + src + `) } catch (e) { return 'threw:' + e.name } })()`
	}
	check(t, e,
		T(`String(CSS.highlights)`), "[object HighlightRegistry]",
		T(`(() => { const d = Object.getOwnPropertyDescriptor(CSS, 'highlights'); return [typeof d.get, d.set, d.enumerable, d.configurable] })()`), "function,,true,true",
		T(`CSS.highlights === CSS.highlights`), "true",
		T(`CSS.highlights.set('a', new Highlight()) === CSS.highlights`), "true",
		T(`CSS.highlights.set('b', 1)`), "threw:TypeError",
		T(`(() => { const h = new Highlight(); CSS.highlights.set('x', h); return CSS.highlights.get('x') === h })()`), "true",
		T(`[CSS.highlights.size, [...CSS.highlights.keys()].join(), CSS.highlights.delete('a'), CSS.highlights.delete('zz'), CSS.highlights.has('x'), CSS.highlights.get('zz')]`), "2,a,x,true,false,true,",
		T(`(() => { const out = []; CSS.highlights.forEach((v, k, m) => out.push(k, v instanceof Highlight, m === CSS.highlights)); return out })()`), "x,true,true",
		T(`[...CSS.highlights].map(([k, v]) => k + ':' + (v instanceof Highlight)).join()`), "x:true",
		T(`Object.prototype.toString.call(CSS.highlights.entries())`), "[object HighlightRegistry Iterator]",
		T(`HighlightRegistry.prototype[Symbol.iterator] === HighlightRegistry.prototype.entries`), "true",
		T(`(CSS.highlights.clear(), CSS.highlights.size)`), "0",
		T(`new HighlightRegistry()`), "threw:TypeError",
		T(`CSS.highlights.highlightsFromPoint(1, 1).length`), "0",
		T(`CSS.highlights.highlightsFromPoint(1)`), "threw:TypeError",
	)
	// Go accessor for painting
	e.Run(`
	  var t = document.getElementById('p').firstChild, r = document.createRange();
	  r.setStart(t, 0); r.setEnd(t, 5);
	  var h = new Highlight(r); h.priority = 3; h.type = 'grammar-error';
	  CSS.highlights.set('hl', h);
	`)
	hs := e.W.Highlights()
	if len(hs) != 1 || hs[0].Name != "hl" || hs[0].Priority != 3 || hs[0].Type != "grammar-error" || len(hs[0].Ranges) != 1 ||
		hs[0].Ranges[0].StartOffset != 0 || hs[0].Ranges[0].EndOffset != 5 || hs[0].Ranges[0].StartContainer.Data != "hello world" {
		t.Fatalf("Highlights() = %+v", hs)
	}
	g := e.W.HighlightsGeneration()
	e.Run(`r.setEnd(t, 3); h.add(document.createRange())`)
	if hs := e.W.Highlights(); len(hs[0].Ranges) != 2 || hs[0].Ranges[0].EndOffset != 3 || e.W.HighlightsGeneration() == g {
		t.Fatalf("after change: %+v", hs)
	}
	// hit testing (the fake host lays the paragraph out)
	check(t, e,
		`(() => { const b = r.getBoundingClientRect(); if (!b.width) return 'nolayout'; const hits = CSS.highlights.highlightsFromPoint(b.x + 1, b.y + 1); return hits.length + ':' + (hits[0].highlight === h) + ':' + (hits[0].ranges[0] === r) })()`, "1:true:true",
	)
}
