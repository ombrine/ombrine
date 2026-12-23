package webapi_test

import (
	"testing"
	"time"
)

// xmlSerPrelude defines helpers for the XML serialization tests.
const xmlSerPrelude = `
var XMLNS = 'http://www.w3.org/2000/xmlns/';
var XMLNS_XML = 'http://www.w3.org/XML/1998/namespace';
var XLINK = 'http://www.w3.org/1999/xlink';
function parse(s) { return new DOMParser().parseFromString(s, 'text/xml').documentElement; }
function ser(n) { return new XMLSerializer().serializeToString(n); }
true`

func TestXMLSerializerDefaultNamespace(t *testing.T) {
	e := newEnv(t, "")
	check(t, e,
		xmlSerPrelude, "true",
		`ser(parse('<root><child1>value1</child1></root>'))`, `<root><child1>value1</child1></root>`,
		`ser(parse('<html><head></head><body><div></div></body></html>').ownerDocument)`, `<html><head/><body><div/></body></html>`,
		// default namespace reset
		`var r = parse('<root><child1>value1</child1></root>'); var el = r.ownerDocument.createElementNS('urn:foo', 'another');
		 var c1 = r.firstChild; r.replaceChild(el, c1); el.appendChild(c1); ser(r)`,
		`<root><another xmlns="urn:foo"><child1 xmlns="">value1</child1></another></root>`,
		`ser(parse('<root xmlns="urn:bar"><outer xmlns=""><inner>value1</inner></outer></root>'))`,
		`<root xmlns="urn:bar"><outer xmlns=""><inner>value1</inner></outer></root>`,
		// redundant declarations are dropped
		`ser(parse('<root><child xmlns=""/></root>'))`, `<root><child/></root>`,
		`ser(parse('<root xmlns=""><child xmlns=""/></root>'))`, `<root><child/></root>`,
		`ser(parse('<root xmlns="u1"><child xmlns="u1"/></root>'))`, `<root xmlns="u1"><child/></root>`,
		// inconsistent declarations are replaced
		`var r = parse('<root xmlns="uri1"/>'); var d = r.ownerDocument;
		 var c = d.createElement('child'); c.setAttributeNS(XMLNS, 'xmlns', 'FAIL1'); r.appendChild(c);
		 c = d.createElementNS('uri2', 'child2'); c.setAttributeNS(XMLNS, 'xmlns', 'FAIL2'); r.appendChild(c);
		 c = d.createElementNS('uri1', 'child3'); c.setAttributeNS(XMLNS, 'xmlns', 'FAIL3'); r.appendChild(c);
		 c = d.createElementNS('uri4', 'child4'); c.setAttributeNS(XMLNS, 'xmlns', 'uri4'); r.appendChild(c);
		 c = d.createElement('child5'); c.setAttributeNS(XMLNS, 'xmlns', ''); r.appendChild(c); ser(r)`,
		`<root xmlns="uri1"><child xmlns=""/><child2 xmlns="uri2"/><child3/><child4 xmlns="uri4"/><child5 xmlns=""/></root>`,
		// a null-namespace attribute named xmlns is not a declaration and is dropped
		`var r = parse('<package/>'); r.setAttribute('xmlns', 'opf');
		 var m = r.appendChild(r.ownerDocument.createElement('manifest')); m.setAttribute('xmlns', 'opf'); ser(r)`,
		`<package><manifest/></package>`,
		`var r = parse('<package xmlns="opf"/>'); var m = r.appendChild(r.ownerDocument.createElement('manifest'));
		 m.setAttribute('xmlns', 'opf'); ser(r)`,
		`<package xmlns="opf"><manifest xmlns=""/></package>`,
		// prefix dropped when the namespace is the inherited default namespace
		`ser(parse('<root xmlns="u1"><p:child xmlns:p="u1"/></root>'))`, `<root xmlns="u1"><child xmlns:p="u1"/></root>`,
		// an ancestor's prefix wins over a local default declaration (spec issue 52)
		`ser(parse('<root xmlns:x="uri1"><table xmlns="uri1"></table></root>'))`, `<root xmlns:x="uri1"><x:table xmlns="uri1"/></root>`,
	)
	noErrors(t, e)
}

func TestXMLSerializerElementPrefixes(t *testing.T) {
	e := newEnv(t, "")
	check(t, e,
		xmlSerPrelude, "true",
		// the nearest prefix for the namespace is used, also for end tags
		`var r = parse('<root xmlns:p1="u1"><child xmlns:p2="u1"/></root>'); var d = r.ownerDocument;
		 var c2 = d.createElementNS('u1', 'child2'); c2.appendChild(d.createElementNS('u1', 'grandchild'));
		 r.firstChild.appendChild(c2); ser(r)`,
		`<root xmlns:p1="u1"><child xmlns:p2="u1"><p2:child2><p2:grandchild/></p2:child2></child></root>`,
		// the element's prefix is bound locally to another namespace: generate one
		`var r = new Document().createElementNS('uri1', 'p:root'); r.setAttributeNS(XMLNS, 'xmlns:p', 'uri2'); ser(r)`,
		`<ns1:root xmlns:ns1="uri1" xmlns:p="uri2"/>`,
		// an ancestor binding of the prefix is overridden on the element
		`var r = new Document().createElement('root'); r.setAttributeNS(XMLNS, 'xmlns:p', 'uri2');
		 r.appendChild(r.ownerDocument.createElementNS('uri1', 'p:child')); ser(r)`,
		`<root xmlns:p="uri2"><p:child xmlns:p="uri1"/></root>`,
		// the XML namespace always uses xml: and is never declared
		`var r = parse('<root/>'); var d = r.ownerDocument; var c = d.createElementNS(XMLNS_XML, 'foo');
		 c.appendChild(d.createElementNS(XMLNS_XML, 'bar')); r.appendChild(c); ser(r)`,
		`<root><xml:foo><xml:bar/></xml:foo></root>`,
		// unprefixed element in a new namespace gets a default declaration
		`ser(new Document().createElementNS('urn:a', 'a'))`, `<a xmlns="urn:a"/>`,
		// prefixed element in a new namespace keeps its prefix
		`ser(new Document().createElementNS('urn:a', 'q:a'))`, `<q:a xmlns:q="urn:a"/>`,
	)
	noErrors(t, e)
}

func TestXMLSerializerAttributePrefixes(t *testing.T) {
	e := newEnv(t, "")
	check(t, e,
		xmlSerPrelude, "true",
		`var r = parse('<r xmlns:xx="uri"></r>'); r.setAttributeNS('uri', 'name', 'v'); ser(r)`, `<r xmlns:xx="uri" xx:name="v"/>`,
		`var r = parse('<r xmlns:xx="uri"><b/></r>'); r.firstChild.setAttributeNS('uri', 'name', 'v'); ser(r)`,
		`<r xmlns:xx="uri"><b xx:name="v"/></r>`,
		`var r = parse('<r xmlns:x0="uri" xmlns:x2="uri"><b xmlns:x1="uri"/></r>'); r.firstChild.setAttributeNS('uri', 'name', 'v'); ser(r)`,
		`<r xmlns:x0="uri" xmlns:x2="uri"><b xmlns:x1="uri" x1:name="v"/></r>`,
		`var r = parse('<el1 xmlns:p="u1" xmlns:q="u1"><el2 xmlns:q="u2"/></el1>'); r.firstChild.setAttributeNS('u1', 'name', 'v'); ser(r)`,
		`<el1 xmlns:p="u1" xmlns:q="u1"><el2 xmlns:q="u2" q:name="v"/></el1>`,
		`var r = parse('<r xmlns:xx="uri"></r>'); r.setAttributeNS('uri', 'p:name', 'v'); ser(r)`, `<r xmlns:xx="uri" xx:name="v"/>`,
		`var r = parse('<r xmlns:xx="uri"></r>'); r.setAttributeNS('uri2', 'xx:name', 'value'); ser(r)`,
		`<r xmlns:xx="uri" xmlns:ns1="uri2" ns1:name="value"/>`,
		// following xmlns:* attributes are taken into account
		`var r = new Document().createElement('root'); r.setAttributeNS('uri1', 'p:foobar', 'value1');
		 r.setAttributeNS(XMLNS, 'xmlns:p', 'uri2'); ser(r)`,
		`<root xmlns:ns1="uri1" ns1:foobar="value1" xmlns:p="uri2"/>`,
		// a prefix bound in an ancestor is not redeclared for an attribute
		`var r = parse('<root xmlns:p="uri1"><child/></root>'); r.firstChild.setAttributeNS('uri2', 'p:foobar', 'v'); ser(r)`,
		`<root xmlns:p="uri1"><child xmlns:ns1="uri2" ns1:foobar="v"/></root>`,
		// generated prefixes count through the whole serialization
		`var r = parse('<root><child1/><child2/></root>'); r.firstChild.setAttributeNS('uri1', 'attr1', 'value1');
		 r.firstChild.setAttributeNS('uri2', 'attr2', 'value2'); r.lastChild.setAttributeNS('uri3', 'attr3', 'value3'); ser(r)`,
		`<root><child1 xmlns:ns1="uri1" ns1:attr1="value1" xmlns:ns2="uri2" ns2:attr2="value2"/><child2 xmlns:ns3="uri3" ns3:attr3="value3"/></root>`,
		// generate a prefix does not check collisions (spec issue 44, as WPT expects)
		`var r = parse('<root xmlns:ns2="uri2"><child xmlns:ns1="uri1"/></root>'); r.firstChild.setAttributeNS('uri3', 'attr1', 'value1'); ser(r)`,
		`<root xmlns:ns2="uri2"><child xmlns:ns1="uri1" xmlns:ns1="uri3" ns1:attr1="value1"/></root>`,
		// no special case for XLink
		`var r = new Document().createElement('root'); r.setAttributeNS(XLINK, 'href', 'v'); ser(r)`,
		`<root xmlns:ns1="http://www.w3.org/1999/xlink" ns1:href="v"/>`,
		`var r = new Document().createElement('root'); r.setAttributeNS(XLINK, 'xl:type', 'v'); ser(r)`,
		`<root xmlns:xl="http://www.w3.org/1999/xlink" xl:type="v"/>`,
		// xml: attributes are never declared
		`var r = new Document().createElement('root'); r.setAttributeNS(XMLNS_XML, 'xml:lang', 'en'); ser(r)`,
		`<root xml:lang="en"/>`,
		// declarations of the XML namespace are dropped
		`var r = new Document().createElement('root'); r.setAttributeNS(XMLNS, 'xmlns:x', XMLNS_XML); ser(r)`,
		`<root/>`,
		// a prefix bound to no namespace
		`var r = parse('<root xmlns:foo="urn:bar"/>'); r.setAttributeNS(XMLNS, 'xmlns:foo', ''); ser(r)`,
		`<root xmlns:foo=""/>`,
		// attribute value escaping
		`var r = new Document().createElement('root'); r.setAttribute('a', '<>&"\'\t\n\r'); ser(r)`,
		`<root a="&lt;&gt;&amp;&quot;'&#x9;&#xA;&#xD;"/>`,
	)
	noErrors(t, e)
}

func TestXMLSerializerHTMLAndOtherNodes(t *testing.T) {
	e := newEnv(t, "")
	check(t, e,
		xmlSerPrelude, "true",
		`var f = new DocumentFragment(); f.append(document.createElement('div')); f.append(document.createElement('br')); ser(f)`,
		`<div xmlns="http://www.w3.org/1999/xhtml"></div><br xmlns="http://www.w3.org/1999/xhtml" />`,
		`var i = document.createElement('img'); i.append(document.createElement('style')); ser(i)`,
		`<img xmlns="http://www.w3.org/1999/xhtml"><style></style></img>`,
		`var t = document.createElement('template'); t.innerHTML = '<b>x</b><br>'; ser(t)`,
		`<template xmlns="http://www.w3.org/1999/xhtml"><b>x</b><br /></template>`,
		`ser(document.createAttribute('foobar'))`, ``,
		`ser(document.createTextNode('a<b>&c'))`, `a&lt;b&gt;&amp;c`,
		`ser(document.createComment('x'))`, `<!--x-->`,
		`ser(document.createProcessingInstruction('a', ''))`, `<?a ?>`,
		`ser(document.implementation.createDocumentType('html', 'p', 's'))`, `<!DOCTYPE html PUBLIC "p" "s">`,
		// innerHTML/outerHTML of XML documents use the XML serialization
		`var r = parse('<root xmlns="u1" xmlns:p="u2"><a/><p:b c="d"/></root>'); r.innerHTML`,
		`<a xmlns="u1"/><p:b xmlns:p="u2" c="d"/>`,
		`r.firstChild.outerHTML`, `<a xmlns="u1"/>`,
		`var r = parse('<root/>'); r.setAttributeNS('u1', 'x', '1'); var c = r.ownerDocument.createElement('c');
		 c.setAttributeNS('u2', 'y', '2'); r.appendChild(c); r.appendChild(c.cloneNode()); r.innerHTML`,
		`<c xmlns:ns1="u2" ns1:y="2"/><c xmlns:ns2="u2" ns2:y="2"/>`,
	)
	noErrors(t, e)
}

// TestXMLSerializerBounds checks that deep and wide trees serialize
// promptly without crashing.
func TestXMLSerializerBounds(t *testing.T) {
	e := newEnv(t, "")
	start := time.Now()
	check(t, e,
		xmlSerPrelude, "true",
		// a 5000-deep chain, each level declaring a new prefix: output is cut
		// at the depth bound
		`var d = new Document(); var root0 = d.createElement('r'), cur = root0;
		 for (var i = 0; i < 5000; i++) { var c = d.createElementNS('u' + i, 'p' + i + ':e'); cur.appendChild(c); cur = c; }
		 var s = ser(root0); s.length > 1000 && s.length < 2000000 && s.startsWith('<r><p0:e xmlns:p0="u0"><p1:e')`, "true",
		// many prefix declarations for one namespace plus many attributes in it
		`var r = new Document().createElement('r');
		 for (var i = 0; i < 4000; i++) r.setAttributeNS(XMLNS, 'xmlns:p' + i, 'u');
		 for (var i = 0; i < 4000; i++) r.setAttributeNS('u', 'q' + i + ':a' + i, 'v');
		 var s = ser(r); s.indexOf(' p3999:a0="v"') > 0 && s.indexOf('ns1') < 0`, "true",
	)
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("serialization took %v", d)
	}
	noErrors(t, e)
}
