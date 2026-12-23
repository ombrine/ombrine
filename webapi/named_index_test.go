package webapi_test

import (
	"strings"
	"testing"
	"time"
)

// TestNamedIndexIncremental checks the incrementally maintained Document
// and Window named-property index against a brute-force computation after
// many random mutations (inserts, removals, moves, id/name changes,
// innerHTML, shadow trees, detached subtrees).
func TestNamedIndexIncremental(t *testing.T) {
	e := newEnv(t, `<div id=root><form name=k1 id=k2></form><img name=k3 id=k4><object id=k5 name=k5></object></div>`)
	got := e.String(`
	var seed = 12345;
	function rnd(n) { seed = (seed * 1103515245 + 12345) & 0x7fffffff; return seed % n; }
	var keys = ['k0','k1','k2','k3','k4','k5','k6','k7'];
	var tags = ['div','span','form','img','object','embed','p','svg'];
	function make() {
		var tag = tags[rnd(tags.length)], el;
		if (tag === 'svg') el = document.createElementNS('http://www.w3.org/2000/svg', 'circle');
		else el = document.createElement(tag);
		if (rnd(2)) el.setAttribute('id', keys[rnd(keys.length)]);
		if (rnd(2)) el.setAttribute('name', keys[rnd(keys.length)]);
		if (rnd(3) === 0) el.appendChild(make());
		return el;
	}
	var detached = [];
	function all() { return Array.prototype.slice.call(document.getElementById('root').querySelectorAll('*')); }
	function expected(key, win) {
		var out = [];
		document.querySelectorAll('*').forEach(function (el) {
			var html = el.namespaceURI === 'http://www.w3.org/1999/xhtml';
			var t = el.localName, nm = el.getAttribute('name'), id = el.getAttribute('id');
			var named = html && (t === 'form' || t === 'iframe' || t === 'embed' || t === 'img' || t === 'object');
			var ok;
			if (win) ok = id === key || (named && nm === key);
			else ok = named && (nm === key || (t === 'object' && id === key) || (t === 'img' && el.hasAttribute('name') && id === key));
			if (ok) out.push(el);
		});
		return out;
	}
	function actual(v) {
		if (v === undefined) return [];
		if (v instanceof HTMLCollection) return Array.prototype.slice.call(v);
		return [v];
	}
	var fails = [];
	function compare(step) {
		keys.forEach(function (k) {
			[false, true].forEach(function (win) {
				var exp = expected(k, win), act = actual(win ? window[k] : document[k]);
				var same = exp.length === act.length && exp.every(function (x, i) { return x === act[i]; });
				if (!same && fails.length < 5) fails.push('step ' + step + ' ' + (win ? 'window.' : 'document.') + k + ': want ' + exp.length + ' got ' + act.length);
			});
		});
	}
	compare(-1);
	for (var step = 0; step < 600; step++) {
		try { mutate(step); } catch (err) { if (fails.length < 5) fails.push('step ' + step + ' threw ' + err + ' ' + err.stack); }
		compare(step);
	}
	function mutate(step) {
		var els = all(), op = rnd(10);
		var target = els.length ? els[rnd(els.length)] : document.getElementById('root');
		if (op === 0 || op === 1 || els.length < 3) {
			var parent = rnd(4) ? target : document.getElementById('root');
			var kids = parent.childNodes;
			parent.insertBefore(make(), kids.length ? kids[rnd(kids.length + 1)] || null : null);
		} else if (op === 2) {
			detached.push(target); target.remove();
		} else if (op === 3) {
			target.setAttribute(rnd(2) ? 'id' : 'name', keys[rnd(keys.length)]);
		} else if (op === 4) {
			target.removeAttribute(rnd(2) ? 'id' : 'name');
		} else if (op === 5 && detached.length) {
			var d = detached.splice(rnd(detached.length), 1)[0];
			d.setAttribute('name', keys[rnd(keys.length)]); // changed while detached
			var p2 = els[rnd(els.length)];
			if (!d.contains(p2)) p2.appendChild(d);
		} else if (op === 6) {
			var other = els[rnd(els.length)];
			if (!other.contains(target)) target.insertBefore(other, target.firstChild); // move
		} else if (op === 7 && target.namespaceURI === 'http://www.w3.org/1999/xhtml' && target.localName !== 'object') {
			target.innerHTML = '<img name=' + keys[rnd(keys.length)] + ' id=' + keys[rnd(keys.length)] + '><form name=' + keys[rnd(keys.length)] + '></form>';
		} else if (op === 8 && (target.localName === 'div' || target.localName === 'span') && !target.shadowRoot) {
			var sr = target.attachShadow({mode: 'open'});
			sr.appendChild(make()); // never named
			sr.innerHTML += '<form name=k0 id=k0></form>';
		} else if (op === 9) {
			var f = document.createDocumentFragment();
			f.appendChild(make()); f.appendChild(make());
			target.appendChild(f);
		}
	}
	fails.join('\n')
	`)
	if got != "" {
		t.Fatalf("named index mismatch:\n%s", got)
	}
	noErrors(t, e)
}

// TestNamedIndexNoRebuildPerRead is the dogfood repro: reading document
// properties after each insertion of an element with an id must not walk
// the whole document (it took 7 s for 4000 lines; Chromium 28 ms).
func TestNamedIndexNoRebuildPerRead(t *testing.T) {
	e := newEnv(t, `<div id=root></div>`)
	start := time.Now()
	got := e.String(`
	var root = document.getElementById('root');
	for (var i = 0; i < 4000; i++) {
		var d = document.createElement('div');
		d.id = 'LC' + i;
		var s = document.createElement('span'); s.textContent = 'x';
		var b = document.createElement('b');
		d.appendChild(s); d.appendChild(b); root.appendChild(d);
	}
	typeof LC3999 + ' ' + document.getElementById('LC10').id
	`)
	el := time.Since(start)
	if !strings.Contains(got, "object LC10") {
		t.Fatalf("got %q", got)
	}
	t.Logf("4000 id'd inserts with document reads: %v", el)
	if el > 3*time.Second {
		t.Errorf("too slow: %v (named index rebuilt per read?)", el)
	}
}
