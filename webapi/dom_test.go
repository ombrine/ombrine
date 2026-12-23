package webapi_test

import (
	"strings"
	"testing"

	"browser/webapi/webapitest"
)

func newEnv(t *testing.T, body string) *webapitest.Env {
	t.Helper()
	return webapitest.New(t, "<!doctype html><html><head><title>Test</title></head><body>"+body+"</body></html>")
}

// check runs a list of expression/expected pairs.
func check(t *testing.T, e *webapitest.Env, pairs ...string) {
	t.Helper()
	for i := 0; i+1 < len(pairs); i += 2 {
		e.Expect(pairs[i], pairs[i+1])
	}
}

func noErrors(t *testing.T, e *webapitest.Env) {
	t.Helper()
	if errs := e.Errors(); len(errs) > 0 {
		t.Errorf("console errors:\n%s", strings.Join(errs, "\n"))
	}
}

func TestDOMClassHierarchy(t *testing.T) {
	e := newEnv(t, `<div id=d></div><svg id=s><circle id=c r=5 /></svg>`)
	check(t, e,
		`document instanceof HTMLDocument && document instanceof Document && document instanceof Node && document instanceof EventTarget`, "true",
		`var d = document.getElementById('d'); d instanceof HTMLDivElement && d instanceof HTMLElement && d instanceof Element && d instanceof Node`, "true",
		`Object.getPrototypeOf(HTMLDivElement.prototype) === HTMLElement.prototype`, "true",
		`Object.getPrototypeOf(HTMLElement) === Element`, "true",
		`String(d)`, "[object HTMLDivElement]",
		`Object.prototype.toString.call(HTMLDivElement.prototype)`, "[object HTMLDivElement]",
		`document.getElementById('c') instanceof SVGCircleElement && document.getElementById('c') instanceof SVGGraphicsElement && document.getElementById('c') instanceof SVGElement`, "true",
		`document.createTextNode('x') instanceof Text && document.createTextNode('x') instanceof CharacterData`, "true",
		`document.createComment('x') instanceof Comment`, "true",
		`document.createDocumentFragment() instanceof DocumentFragment`, "true",
		`document.doctype instanceof DocumentType && document.doctype.name`, "html",
		`document.createElement('foo-bar') instanceof HTMLElement && !(document.createElement('foo-bar') instanceof HTMLUnknownElement)`, "true",
		`document.createElement('blink') instanceof HTMLUnknownElement`, "true",
		`document.createElement('p').constructor === HTMLParagraphElement`, "true",
		`d === document.getElementById('d') && d === document.body.firstChild`, "true",
		`typeof Node.ELEMENT_NODE + Node.ELEMENT_NODE + d.ELEMENT_NODE`, "number11",
		`(function(){ try { Node.prototype.appendChild.call({}, d); } catch (e) { return e instanceof TypeError } })()`, "true",
		`(function(){ try { new Node() } catch (e) { return e instanceof TypeError } })()`, "true",
		`(function(){ try { Object.getOwnPropertyDescriptor(Node.prototype, 'nodeType').get.call(1) } catch (e) { return e.constructor.name } })()`, "TypeError",
		`Object.getOwnPropertyDescriptor(Node.prototype, 'firstChild').get.name`, "get firstChild",
		`Element.prototype.hasOwnProperty('id') && !d.hasOwnProperty('id')`, "true",
		`HTMLElement.prototype.click.length + ':' + Node.prototype.appendChild.length`, "0:1",
		`new DOMException('m', 'NotFoundError').code + new DOMException('m').name`, "8Error",
		`DOMException.prototype.__proto__ === Error.prototype`, "true",
		`(function(){ try { d.appendChild(d) } catch (e) { return e.name + ' ' + e.code + ' ' + (e instanceof DOMException) + ' ' + (e instanceof Error) } })()`, "HierarchyRequestError 3 true true",
	)
	noErrors(t, e)
}

func TestDOMManipulation(t *testing.T) {
	e := newEnv(t, `<ul id=l><li>a</li><li class=x>b</li><li>c</li></ul><p id=p>text <b>bold</b></p>`)
	check(t, e,
		`var l = document.getElementById('l'); l.children.length`, "3",
		`l.childNodes.length`, "3",
		`var live = l.getElementsByTagName('li'); var nl = l.querySelectorAll('li'); l.appendChild(document.createElement('li')); live.length + ',' + nl.length`, "4,3",
		`l.firstElementChild.textContent + l.lastElementChild.textContent`, "a",
		`l.children[1].className`, "x",
		`l.children.item(2).textContent`, "c",
		`var li = document.createElement('li'); li.textContent = 'z'; l.insertBefore(li, l.firstChild); l.firstChild.textContent`, "z",
		`l.replaceChild(document.createTextNode('t'), li).textContent`, "z",
		`l.firstChild.nodeType`, "3",
		`l.removeChild(l.firstChild).nodeValue`, "t",
		`var p = document.getElementById('p'); p.textContent`, "text bold",
		`p.innerHTML`, "text <b>bold</b>",
		`p.innerHTML = '<i>x</i>&amp;<br>'; p.innerHTML`, "<i>x</i>&amp;<br>",
		`p.outerHTML`, `<p id="p"><i>x</i>&amp;<br></p>`,
		`p.insertAdjacentHTML('beforeend', '<span>e</span>'); p.lastChild.tagName`, "SPAN",
		`p.insertAdjacentText('afterbegin', 'S'); p.firstChild.data`, "S",
		`p.insertAdjacentElement('beforebegin', document.createElement('hr')).tagName + p.previousElementSibling.tagName`, "HRHR",
		`p.append('a', document.createElement('em')); p.lastChild.tagName`, "EM",
		`p.prepend('0'); p.firstChild.data`, "0",
		`p.replaceChildren('only'); p.childNodes.length + p.textContent`, "1only",
		`var c = p.cloneNode(true); c.id + c.textContent + (c.parentNode === null)`, "ponlytrue",
		`p.contains(p.firstChild) && document.contains(p) && !p.contains(null)`, "true",
		`p.isEqualNode(c)`, "true",
		`p.compareDocumentPosition(l) & Node.DOCUMENT_POSITION_PRECEDING`, "2",
		`var f = document.createDocumentFragment(); f.append(document.createElement('a'), document.createElement('b')); document.body.appendChild(f); f.childNodes.length + document.body.lastChild.tagName`, "0B",
		`document.body.lastChild.remove(); document.body.lastChild.tagName`, "A",
		`document.body.lastChild.replaceWith('x', 'y'); document.body.lastChild.data`, "y",
		`var t = document.createTextNode('hello world'); var t2 = t.splitText(5); t.data + '|' + t2.data`, "hello| world",
		`t.appendData('!'); t.length + t.substringData(0, 2)`, "6he",
		`document.body.normalize(); typeof document.body.normalize`, "function",
		`p.getRootNode() === document`, "true",
		`document.createElement('div').getRootNode().nodeName`, "DIV",
		`p.hasChildNodes() + ',' + document.createElement('a').hasChildNodes()`, "true,false",
		`document.documentElement.tagName + document.head.tagName + document.body.tagName`, "HTMLHEADBODY",
		`document.title`, "Test",
		`document.title = 'New'; document.querySelector('title').textContent`, "New",
		`document.nodeName + document.nodeType`, "#document9",
		`p.nodeName + p.localName + p.tagName + p.namespaceURI`, "PpPhttp://www.w3.org/1999/xhtml",
		`p.ownerDocument === document && document.ownerDocument === null`, "true",
		`p.parentElement === document.body && document.documentElement.parentElement === null && document.documentElement.parentNode === document`, "true",
	)
	noErrors(t, e)
}

func TestDOMAttributes(t *testing.T) {
	e := newEnv(t, `<div id=d class="a b" data-foo-bar="1" title=t></div><a id=a href="/x?y#z">l</a><input id=i type=checkbox checked>`)
	check(t, e,
		`var d = document.getElementById('d'); d.getAttribute('class')`, "a b",
		`d.className`, "a b",
		`d.classList.contains('a') + ',' + d.classList.length`, "true,2",
		`d.classList.add('c', 'd'); d.className`, "a b c d",
		`d.classList.remove('a'); d.className`, "b c d",
		`d.classList.toggle('b') + d.className`, "falsec d",
		`d.classList.toggle('e', true) + d.className`, "truec d e",
		`d.classList.replace('c', 'x') + d.className`, "truex d e",
		`d.classList.value`, "x d e",
		`d.classList[0] + d.classList.item(1)`, "xd",
		`Array.from(d.classList).join('-')`, "x-d-e",
		`[...d.classList].length`, "3",
		`(function(){ try { d.classList.add('') } catch(e) { return e.name } })()`, "SyntaxError",
		`(function(){ try { d.classList.add('a b') } catch(e) { return e.name } })()`, "InvalidCharacterError",
		`d.dataset.fooBar`, "1",
		`d.dataset.newThing = 'v'; d.getAttribute('data-new-thing')`, "v",
		`delete d.dataset.newThing; d.hasAttribute('data-new-thing')`, "false",
		`Object.keys(d.dataset).join()`, "fooBar",
		`'fooBar' in d.dataset`, "true",
		`d.attributes.length`, "4",
		`d.attributes[0].name + '=' + d.attributes[0].value`, "id=d",
		`d.attributes.title.value`, "t",
		`d.attributes.getNamedItem('title').ownerElement === d`, "true",
		`d.setAttribute('Foo', 'bar'); d.getAttribute('foo') + d.hasAttribute('FOO')`, "bartrue",
		`d.getAttributeNames().join()`, "id,class,data-foo-bar,title,foo",
		`d.removeAttribute('foo'); d.getAttribute('foo')`, "null",
		`d.toggleAttribute('hidden') + ',' + d.hidden`, "true,true",
		`d.hidden = false; d.hasAttribute('hidden')`, "false",
		`d.id = 'e'; d.getAttribute('id')`, "e",
		`d.title`, "t",
		`d.lang = 'fr'; d.getAttribute('lang')`, "fr",
		`d.tabIndex`, "-1",
		`document.getElementById('a').tabIndex`, "0",
		`d.tabIndex = 3; d.getAttribute('tabindex')`, "3",
		`document.getElementById('a').href`, "http://example.test/x?y#z",
		`document.getElementById('a').getAttribute('href')`, "/x?y#z",
		`document.getElementById('i').defaultChecked`, "true",
		`d.dir = 'RTL'; d.dir`, "rtl",
		`d.dir = 'bogus'; d.dir`, "",
		`var a = document.createAttribute('x'); a.value = '1'; d.setAttributeNode(a); d.getAttribute('x')`, "1",
		`d.setAttributeNS('http://www.w3.org/1999/xlink', 'xlink:href', 'u'); d.getAttributeNS('http://www.w3.org/1999/xlink', 'href')`, "u",
		`(function(){ try { d.setAttribute('a b', 'v') } catch(e) { return e.name } })()`, "InvalidCharacterError",
		`d.matches('#e.x') + ',' + d.matches('div > div')`, "true,false",
		`d.closest('body').tagName`, "BODY",
		`(function(){ try { d.matches('[[') } catch(e) { return e.name } })()`, "SyntaxError",
		`document.querySelectorAll('div, a').length`, "2",
		`document.querySelector('a[href^="/x"]').id`, "a",
		`document.getElementsByClassName('x d').length`, "1",
		`document.body.querySelector(':scope > a').id`, "a",
	)
	noErrors(t, e)
}

func TestDOMInnerHTMLRoundTrip(t *testing.T) {
	e := newEnv(t, ``)
	cases := []string{
		`<p>Hello <b>world</b></p>`,
		`<table><tbody><tr><td>1</td></tr></tbody></table>`,
		`<div title="a &quot;q&quot; &amp; b">x &lt; y</div>`,
		`<ul><li>a</li><li>b</li></ul>`,
		`<svg><circle r="1"></circle></svg>`,
		`<template><p>t</p></template>`,
		`<br><img src="x"><input value="v">`,
		`<!--comment--><pre>  x</pre>`,
		`<textarea>a&lt;b</textarea>`,
		`<script>if (a < b) {}</script>`,
	}
	for _, c := range cases {
		e.Expect(`(function(){ var d = document.createElement('div'); d.innerHTML = `+jsQuote(c)+`; return d.innerHTML })()`, c)
	}
	check(t, e,
		`var d = document.createElement('div'); d.innerHTML = '<p>a<p>b'; d.innerHTML`, "<p>a</p><p>b</p>",
		`d.innerHTML = '<td>x</td>'; d.innerHTML`, "x",
		`var tb = document.createElement('tbody'); tb.innerHTML = '<tr><td>x</td></tr>'; tb.rows.length`, "1",
		`d.textContent = '<b>'; d.innerHTML`, "&lt;b&gt;",
		`new XMLSerializer().serializeToString(d)`, `<div xmlns="http://www.w3.org/1999/xhtml">&lt;b&gt;</div>`,
		`var doc = new DOMParser().parseFromString('<p id=q>x</p>', 'text/html'); doc.getElementById('q').textContent + (doc instanceof Document)`, "xtrue",
		`var x = new DOMParser().parseFromString('<root><a b="c"/></root>', 'application/xml'); x.documentElement.firstChild.getAttribute('b')`, "c",
		`new XMLSerializer().serializeToString(x)`, `<root><a b="c"/></root>`,
		`new DOMParser().parseFromString('<root>', 'text/xml').getElementsByTagName('parsererror').length > 0`, "true",
	)
	noErrors(t, e)
}

func jsQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`)
	return "'" + r.Replace(s) + "'"
}

func TestDOMDocumentAPIs(t *testing.T) {
	e := newEnv(t, `<form name=f id=f1></form><img name=pic src=a.png><a href=x>1</a><a name=anc>2</a><script>var s=1</script>`)
	check(t, e,
		`document.forms.length + ',' + document.forms.f.id + ',' + document.forms[0].id`, "1,f1,f1",
		`document.images.length + ',' + document.images.pic.tagName`, "1,IMG",
		`document.links.length + ',' + document.anchors.length`, "1,1",
		`document.scripts.length`, "1",
		`document.getElementsByName('pic').length`, "1",
		`document.URL + ' ' + document.documentURI`, "http://example.test/ http://example.test/",
		`document.compatMode`, "CSS1Compat",
		`document.characterSet`, "UTF-8",
		`document.contentType`, "text/html",
		`document.readyState`, "complete",
		`document.defaultView === window`, "true",
		`document.location === window.location && location.href`, "http://example.test/",
		`document.activeElement === document.body`, "true",
		`document.hasFocus()`, "true",
		`document.createElementNS('http://www.w3.org/2000/svg', 'rect') instanceof SVGRectElement`, "true",
		`document.createElementNS('http://www.w3.org/1999/xhtml', 'x:div').prefix`, "x",
		`document.implementation.createHTMLDocument('t').title`, "t",
		`document.implementation.createDocument(null, 'r', null).documentElement.nodeName`, "r",
		`document.implementation.hasFeature()`, "true",
		`document.importNode(document.body, false).childNodes.length`, "0",
		`var ev = document.createEvent('MouseEvents'); ev.initMouseEvent('click', true, true, window, 0,0,0,0,0,false,false,false,false,0,null); ev.type + ev.bubbles`, "clicktrue",
		`document.createEvent('CustomEvent') instanceof CustomEvent`, "true",
		`var r = document.createRange(); r.selectNodeContents(document.body); r.toString().length > 0`, "true",
		`var tw = document.createTreeWalker(document.body, NodeFilter.SHOW_ELEMENT); var n = 0; while (tw.nextNode()) n++; n`, "5",
		`var it = document.createNodeIterator(document.body, NodeFilter.SHOW_ELEMENT, function(n){ return n.tagName == 'A' ? NodeFilter.FILTER_ACCEPT : NodeFilter.FILTER_SKIP }); it.nextNode().textContent + it.nextNode().textContent`, "12",
		`document.cookie = 'a=1'; document.cookie = 'b=2; path=/'; document.cookie`, "a=1; b=2",
		`document.domain`, "example.test",
		`(function(){ try { document.domain = 'test'; } catch(e) { return e.name } })()`, "SecurityError",
		`document.referrer`, "",
		`document.visibilityState + document.hidden`, "visiblefalse",
		`typeof document.lastModified`, "string",
		`document.dir`, "",
		`document.getSelection().rangeCount`, "0",
		`document.scrollingElement === document.documentElement`, "true",
		`typeof document.fonts.ready.then`, "function",
		`document.styleSheets.length`, "0",
	)
	noErrors(t, e)
}

func TestDOMDocumentWrite(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body><script>document.write('<p id=w>written</p>')</script><p id=after>a</p></body>`, webapitest.Options{Scripts: true})
	check(t, e,
		`document.getElementById('w').textContent`, "written",
		`document.getElementById('w').nextElementSibling.id`, "after",
	)
	// document.write after load replaces the document
	e.Run(`document.write('<p id=n>new</p>'); document.close();`)
	check(t, e,
		`document.getElementById('n').textContent`, "new",
		`document.getElementById('after')`, "null",
	)
	noErrors(t, e)
}

func TestDOMGeometry(t *testing.T) {
	e := newEnv(t, `<div id=d style="position:absolute; left:10px; top:20px; width:100px; height:50px; padding:5px; border:2px solid black"></div>
	<div id=s style="width:100px;height:100px;overflow:scroll"><div style="height:1000px;width:300px"></div></div>
	<div style="height:3000px"></div>`)
	check(t, e,
		`var r = document.getElementById('d').getBoundingClientRect(); [r.x, r.y, r.width, r.height].join()`, "10,20,114,64",
		`r instanceof DOMRect && r.left + ',' + r.right + ',' + r.bottom`, "10,124,84",
		`JSON.stringify(r.toJSON())`, `{"x":10,"y":20,"width":114,"height":64,"top":20,"right":124,"bottom":84,"left":10}`,
		`var d = document.getElementById('d'); d.offsetWidth + ',' + d.offsetHeight + ',' + d.offsetLeft + ',' + d.offsetTop`, "114,64,10,20",
		`d.clientWidth + ',' + d.clientHeight + ',' + d.clientLeft + ',' + d.clientTop`, "110,60,2,2",
		`d.offsetParent === document.body`, "true",
		`d.getClientRects().length`, "1",
		`var s = document.getElementById('s'); s.scrollHeight > 900`, "true",
		`s.scrollTop = 50; s.scrollTop`, "50",
		`s.scrollTo(0, 100); s.scrollTop`, "100",
		`s.scrollBy(0, 10); s.scrollTop`, "110",
		`window.innerWidth + 'x' + window.innerHeight`, "800x600",
		`window.scrollTo(0, 200); window.scrollY + ',' + window.pageYOffset + ',' + document.documentElement.scrollTop`, "200,200,200",
		`document.getElementById('d').getBoundingClientRect().y`, "-180",
		`window.scrollBy(0, -50); scrollY`, "150",
		`window.scroll({top: 0}); scrollY`, "0",
		`document.elementFromPoint(20, 30).id`, "d",
		// the tall page has a classic 15 px vertical scrollbar (Chrome: 785)
		`document.documentElement.clientWidth + ',' + document.documentElement.scrollWidth`, "785,785",
		`document.documentElement.scrollHeight > 3000`, "true",
	)
	noErrors(t, e)
}
