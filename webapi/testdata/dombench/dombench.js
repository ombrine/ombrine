// Dromaeo-style DOM micro-benchmarks, shared by webapi/dom_bench_test.go
// (browser-go) and dombench.html (the same cases under Chromium).
// Every case is a function(n) that performs n operations on the fixture
// built by DOMBENCH_setup() and returns a value derived from the work, so
// nothing can be optimized away. Cases must leave the fixture as they
// found it.
var DOMBENCH_root;
var DOMBENCH_sink = 0;

function DOMBENCH_setup() {
	var root = document.createElement('div');
	root.id = 'bench-root';
	document.body.appendChild(root);
	// 20 sections x 10 items x (span + a + text): about 1000 nodes.
	var html = '';
	for (var s = 0; s < 20; s++) {
		html += '<section class="sec s' + s + '" id="sec' + s + '">';
		for (var i = 0; i < 10; i++) {
			html += '<div class="item' + (i % 2 ? ' odd' : ' even') + '" data-idx="' + i + '">' +
				'<span class="label">Item ' + i + '</span> <a href="#x' + i + '" class="lnk">link</a></div>';
		}
		html += '</section>';
	}
	root.innerHTML = html;
	var work = document.createElement('div');
	work.id = 'bench-work';
	work.className = 'a b c';
	work.setAttribute('title', 't');
	work.appendChild(document.createTextNode('hello'));
	root.appendChild(work);
	DOMBENCH_root = root;
}

var DOMBENCH = {
	createAppendRemove: function (n) {
		var p = document.getElementById('bench-work');
		for (var i = 0; i < n; i++) {
			var e = document.createElement('div');
			p.appendChild(e);
			p.removeChild(e);
		}
		return p.childNodes.length;
	},
	createTree: function (n) {
		var p = document.createElement('div');
		for (var i = 0; i < n; i++) {
			var e = document.createElement('li');
			e.appendChild(document.createTextNode('x'));
			p.appendChild(e);
		}
		return p.childNodes.length;
	},
	insertBefore: function (n) {
		var p = document.createElement('ul');
		var first = null;
		for (var i = 0; i < n; i++) {
			var e = document.createElement('li');
			first = p.insertBefore(e, first);
		}
		return p.childNodes.length;
	},
	attrGetSet: function (n) {
		var e = document.getElementById('bench-work');
		var r = 0;
		for (var i = 0; i < n; i++) {
			e.setAttribute('data-x', 'v' + (i & 7));
			r += e.getAttribute('data-x').length + e.getAttribute('title').length;
		}
		e.removeAttribute('data-x');
		return r;
	},
	attrReflect: function (n) {
		var e = document.getElementById('bench-work');
		var r = 0;
		for (var i = 0; i < n; i++) {
			e.title = (i & 1) ? 'a' : 'b';
			r += e.id.length + e.title.length + e.className.length;
		}
		e.title = 't';
		return r;
	},
	classList: function (n) {
		var e = document.getElementById('bench-work');
		var cl = e.classList, r = 0;
		for (var i = 0; i < n; i++) {
			cl.add('x');
			if (cl.contains('x')) r++;
			cl.remove('x');
			cl.toggle('y');
		}
		cl.remove('y');
		return r;
	},
	textContentSet: function (n) {
		var e = document.getElementById('bench-work');
		for (var i = 0; i < n; i++) {
			e.textContent = 'text ' + (i & 15);
		}
		e.textContent = 'hello';
		return e.firstChild.data.length;
	},
	textContentGet: function (n) {
		var s = document.getElementById('sec3');
		var r = 0;
		for (var i = 0; i < n; i++) r += s.textContent.length;
		return r;
	},
	innerHTMLSet: function (n) {
		var e = document.createElement('div');
		for (var i = 0; i < n; i++) {
			e.innerHTML = '<p class="a">one <b>two</b></p><ul><li>a</li><li>b</li><li id="x' + (i & 7) + '">c</li></ul>';
		}
		return e.childNodes.length;
	},
	innerHTMLGet: function (n) {
		var s = document.getElementById('sec3');
		var r = 0;
		for (var i = 0; i < n; i++) r += s.innerHTML.length;
		return r;
	},
	getElementById: function (n) {
		var r = 0;
		for (var i = 0; i < n; i++) {
			if (document.getElementById('sec' + (i % 20))) r++;
		}
		return r;
	},
	querySelectorId: function (n) {
		var r = 0;
		for (var i = 0; i < n; i++) {
			if (document.querySelector('#bench-work')) r++;
		}
		return r;
	},
	querySelectorClass: function (n) {
		var r = 0;
		for (var i = 0; i < n; i++) {
			if (document.querySelector('.lnk')) r++;
		}
		return r;
	},
	querySelectorComplex: function (n) {
		var r = 0;
		for (var i = 0; i < n; i++) {
			var e = document.querySelector('section.s19 div.odd > a.lnk[href="#x9"]');
			if (e) r++;
		}
		return r;
	},
	querySelectorAll: function (n) {
		var r = 0;
		for (var i = 0; i < n; i++) {
			r += document.querySelectorAll('div.odd span').length;
		}
		return r;
	},
	matches: function (n) {
		var e = document.querySelector('#sec5 .odd .label');
		var r = 0;
		for (var i = 0; i < n; i++) {
			if (e.matches('section .item > span.label')) r++;
			if (e.closest('section')) r++;
		}
		return r;
	},
	getElementsByTagName: function (n) {
		var r = 0;
		for (var i = 0; i < n; i++) {
			var c = document.getElementsByTagName('span');
			r += c.length + (c[i % 100] ? 1 : 0);
		}
		return r;
	},
	getElementsByClassName: function (n) {
		var r = 0;
		var c = document.getElementsByClassName('odd');
		for (var i = 0; i < n; i++) {
			r += c.length;
			if (c[i % 100]) r++;
		}
		return r;
	},
	eventDispatch: function (n) {
		var target = document.querySelector('#sec10 .item .label');
		var hits = 0;
		function h() { hits++; }
		var nodes = [target, target.parentNode, target.parentNode.parentNode, DOMBENCH_root];
		for (var k = 0; k < nodes.length; k++) nodes[k].addEventListener('bench', h);
		document.addEventListener('bench', h, true);
		for (var i = 0; i < n; i++) {
			target.dispatchEvent(new Event('bench', { bubbles: true }));
		}
		for (var k = 0; k < nodes.length; k++) nodes[k].removeEventListener('bench', h);
		document.removeEventListener('bench', h, true);
		return hits;
	},
	styleSetGet: function (n) {
		var e = document.getElementById('bench-work');
		var s = e.style, r = 0;
		for (var i = 0; i < n; i++) {
			s.width = (i & 63) + 'px';
			s.color = (i & 1) ? 'red' : 'blue';
			r += s.width.length + s.color.length;
		}
		e.removeAttribute('style');
		return r;
	},
	dataset: function (n) {
		var e = document.getElementById('bench-work');
		var d = e.dataset, r = 0;
		for (var i = 0; i < n; i++) {
			d.fooBar = 'v' + (i & 7);
			r += d.fooBar.length;
		}
		delete d.fooBar;
		return r;
	},
	traverseSiblings: function (n) {
		// pre-order walk over firstChild/nextSibling/parentNode, n nodes,
		// restarting at the root when the walk ends
		var node = DOMBENCH_root, r = 0;
		for (var i = 0; i < n; i++) {
			r += node.nodeType;
			if (node.firstChild) node = node.firstChild;
			else {
				while (node !== DOMBENCH_root && !node.nextSibling) node = node.parentNode;
				node = node === DOMBENCH_root ? DOMBENCH_root : node.nextSibling;
			}
		}
		return r;
	},
	childNodesIndex: function (n) {
		var s = document.getElementById('sec4');
		var r = 0;
		for (var i = 0; i < n; i++) {
			var cn = s.childNodes;
			r += cn[i % cn.length].nodeType;
		}
		return r;
	}
};

// DOMBENCH_time runs each case for about ms milliseconds (after a warm-up)
// and returns "name ns/op" lines. Used by dombench.html under Chromium.
function DOMBENCH_time(ms) {
	var out = [];
	var names = Object.keys(DOMBENCH);
	for (var k = 0; k < names.length; k++) {
		var f = DOMBENCH[names[k]];
		f(200);
		var n = 0, t0 = performance.now(), t1 = t0;
		var batch = 200;
		while (t1 - t0 < ms) {
			DOMBENCH_sink += f(batch);
			n += batch;
			t1 = performance.now();
		}
		out.push(names[k] + ' ' + ((t1 - t0) * 1e6 / n).toFixed(1));
	}
	return out.join('\n');
}
