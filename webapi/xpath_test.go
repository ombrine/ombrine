package webapi_test

import (
	"testing"
)

func TestXPathBindings(t *testing.T) {
	e := newEnv(t, `<div id=a class="x" data-n="3"><p>One</p><p lang="en" data-n="4">Two<b>B</b></p><svg><circle/></svg><!--c--></div>`)
	check(t, e,
		// Constructors, prototypes, constants and arities
		`typeof XPathResult + ':' + typeof XPathExpression + ':' + typeof XPathEvaluator`, "function:function:function",
		`XPathResult.ANY_TYPE + ',' + XPathResult.NUMBER_TYPE + ',' + XPathResult.STRING_TYPE + ',' + XPathResult.BOOLEAN_TYPE + ',' + XPathResult.UNORDERED_NODE_ITERATOR_TYPE + ',' + XPathResult.ORDERED_NODE_ITERATOR_TYPE + ',' + XPathResult.UNORDERED_NODE_SNAPSHOT_TYPE + ',' + XPathResult.ORDERED_NODE_SNAPSHOT_TYPE + ',' + XPathResult.ANY_UNORDERED_NODE_TYPE + ',' + XPathResult.FIRST_ORDERED_NODE_TYPE`, "0,1,2,3,4,5,6,7,8,9",
		`XPathResult.prototype.FIRST_ORDERED_NODE_TYPE`, "9",
		`document.evaluate.length + ',' + document.createExpression.length + ',' + document.createNSResolver.length + ',' + XPathExpression.prototype.evaluate.length + ',' + XPathResult.prototype.snapshotItem.length + ',' + XPathResult.prototype.iterateNext.length`, "2,1,1,1,1,0",
		`new XPathEvaluator() instanceof XPathEvaluator`, "true",
		`(function(){ try { XPathEvaluator(); return "ok"; } catch (e) { return e.name; } })()`, "TypeError",
		`(function(){ try { new XPathResult(); return "ok"; } catch (e) { return e.name; } })()`, "TypeError",
		`(function(){ try { new XPathExpression(); return "ok"; } catch (e) { return e.name; } })()`, "TypeError",
		`String(document.evaluate("1", document)) + '|' + String(document.createExpression("1")) + '|' + String(new XPathEvaluator())`, "[object XPathResult]|[object XPathExpression]|[object XPathEvaluator]",

		// Primitive results and conversions
		`var r = document.evaluate("1 + 2", document, null, XPathResult.ANY_TYPE, null); r.resultType + ':' + r.numberValue`, "1:3",
		`document.evaluate("string(//div)", document, null, XPathResult.STRING_TYPE, null).stringValue`, "OneTwoB",
		`document.evaluate("count(//p)", document, null, XPathResult.STRING_TYPE, null).stringValue`, "2",
		`document.evaluate("count(//p)", document, null, XPathResult.BOOLEAN_TYPE, null).booleanValue`, "true",
		`document.evaluate("//missing", document, null, XPathResult.BOOLEAN_TYPE, null).booleanValue`, "false",
		`document.evaluate("1", document, null, 10, null).resultType`, "1",
		`document.evaluate("//p", document, null, 10, null).resultType`, "4",

		// XPathExpression and XPathEvaluator
		`var expr = document.createExpression("count(//p)"); expr.evaluate(document).numberValue + ':' + expr.evaluate(document, XPathResult.STRING_TYPE).stringValue`, "2:2",
		`new XPathEvaluator().evaluate("sum(//@data-n)", document, null, XPathResult.NUMBER_TYPE, null).numberValue`, "7",

		// Snapshots, singleNodeValue, ordered vs unordered
		`(function(){ var r = document.evaluate("//b | //p | //div", document, null, XPathResult.ORDERED_NODE_SNAPSHOT_TYPE, null); var a = []; for (var i = 0; i < r.snapshotLength; i++) a.push(r.snapshotItem(i).nodeName); return a.join(",") + "|" + r.snapshotItem(99) + "|" + r.snapshotItem(-1); })()`, "DIV,P,P,B|null|null",
		`(function(){ var r = document.evaluate("//b | //p | //div", document, null, XPathResult.UNORDERED_NODE_SNAPSHOT_TYPE, null); var a = []; for (var i = 0; i < r.snapshotLength; i++) a.push(r.snapshotItem(i).nodeName); return a.join(","); })()`, "B,P,P,DIV",
		`document.evaluate("//b | //p", document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null).singleNodeValue.nodeName`, "P",
		`document.evaluate("//b | //p", document, null, XPathResult.ANY_UNORDERED_NODE_TYPE, null).singleNodeValue.nodeName`, "B",
		`document.evaluate("//missing", document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null).singleNodeValue === null`, "true",

		// Result argument validation (fresh result returned, bad type rejected)
		`(function(){ var r1 = document.evaluate("//p", document, null, 7, null); var r2 = document.evaluate("count(//p)", document, null, 0, r1); return (r1 === r2) + ':' + r2.resultType; })()`, "false:1",
		`(function(){ try { document.evaluate("//p", document, null, 0, {}); return "ok"; } catch (e) { return e.name; } })()`, "TypeError",
		`(function(){ try { document.createExpression("//p").evaluate(document, 0, {}); return "ok"; } catch (e) { return e.name; } })()`, "TypeError",

		// Wrong-type accessors & non-node-set conversion
		`(function(){ try { document.evaluate("1", document, null, 1, null).stringValue; return "ok"; } catch (e) { return e.name; } })()`, "TypeError",
		`(function(){ try { document.evaluate("'a'", document, null, 2, null).numberValue; return "ok"; } catch (e) { return e.name; } })()`, "TypeError",
		`(function(){ try { document.evaluate("'a'", document, null, 2, null).booleanValue; return "ok"; } catch (e) { return e.name; } })()`, "TypeError",
		`(function(){ try { document.evaluate("//p", document, null, 7, null).iterateNext(); return "ok"; } catch (e) { return e.name; } })()`, "TypeError",
		`(function(){ try { document.evaluate("//p", document, null, 4, null).snapshotLength; return "ok"; } catch (e) { return e.name; } })()`, "TypeError",
		`(function(){ try { document.evaluate("//p", document, null, 4, null).snapshotItem(0); return "ok"; } catch (e) { return e.name; } })()`, "TypeError",
		`(function(){ try { document.evaluate("//p", document, null, 4, null).singleNodeValue; return "ok"; } catch (e) { return e.name; } })()`, "TypeError",
		`(function(){ try { document.evaluate("'a'", document, null, XPathResult.ORDERED_NODE_SNAPSHOT_TYPE, null); return "ok"; } catch (e) { return e.name; } })()`, "TypeError",
		`(function(){ try { document.evaluate("1", document, null, XPathResult.UNORDERED_NODE_ITERATOR_TYPE, null); return "ok"; } catch (e) { return e.name; } })()`, "TypeError",

		// HTML case folding vs SVG vs XML
		`document.evaluate("count(//DIV[@ID='a'])", document, null, 1, null).numberValue`, "1",
		`document.evaluate("count(//svg)", document, null, 1, null).numberValue`, "0",
		`document.evaluate("count(//s:circle)", document, function(p){ return p === "s" ? "http://www.w3.org/2000/svg" : null; }, 1, null).numberValue`, "1",
		`document.evaluate("count(//s:CIRCLE)", document, { lookupNamespaceURI: function(p){ return p === "s" ? "http://www.w3.org/2000/svg" : null; } }, 1, null).numberValue`, "0",
		`document.evaluate("count(//h:DIV)", document, function(){ return "http://www.w3.org/1999/xhtml"; }, 1, null).numberValue`, "1",
		`(function(){ var x = new DOMParser().parseFromString('<r xmlns:q="urn:q"><A/><a/><q:b/></r>', 'application/xml'); return x.evaluate("count(//a)", x, null, 1, null).numberValue + ',' + x.evaluate("count(//A)", x, null, 1, null).numberValue + ',' + x.evaluate("count(//q:b)", x, x.createNSResolver(x.documentElement), 1, null).numberValue; })()`, "1,1,1",

		// createNSResolver returns the node itself and Attr.lookupNamespaceURI works
		`document.createNSResolver(document.body) === document.body`, "true",
		`document.createNSResolver(document.createAttribute("foo")).lookupNamespaceURI("xml") === null`, "true",
		`document.createNSResolver(document.getElementById("a").getAttributeNode("class")).lookupNamespaceURI("xml")`, "http://www.w3.org/XML/1998/namespace",

		// Detached attribute & Shadow DOM
		`(function(){ var at = document.createAttribute("data-q"); at.value = "hi"; var r = document.evaluate("id('a') | .", at, null, XPathResult.ORDERED_NODE_SNAPSHOT_TYPE, null); return r.snapshotLength + ':' + (r.snapshotItem(0) === at || r.snapshotItem(1) === at) + ':' + (r.snapshotItem(0) === document.getElementById('a') || r.snapshotItem(1) === document.getElementById('a')); })()`, "2:true:true",
		`(function(){ var h = document.createElement("div"); document.body.appendChild(h); var sr = h.attachShadow({mode:"open"}); var sp = sr.appendChild(document.createElement("span")); var r = document.evaluate("//span", sp, null, XPathResult.ORDERED_NODE_SNAPSHOT_TYPE, null); h.remove(); return r.snapshotLength + ':' + (r.snapshotItem(0) === sp); })()`, "1:true",

		// Context node & syntax/namespace/type errors
		`(function(){ try { document.evaluate("1", document.doctype); return "ok"; } catch (e) { return e.name; } })()`, "NotSupportedError",
		`(function(){ try { document.evaluate("1", document.createDocumentFragment()); return "ok"; } catch (e) { return e.name; } })()`, "NotSupportedError",
		`(function(){ try { document.evaluate("1", null); return "ok"; } catch (e) { return e.name; } })()`, "TypeError",
		`(function(){ try { document.evaluate("1"); return "ok"; } catch (e) { return e.name; } })()`, "TypeError",
		`(function(){ try { document.evaluate("//*[", document); return "ok"; } catch (e) { return e.name; } })()`, "SyntaxError",
		`(function(){ try { document.evaluate("1 | 2", document); return "ok"; } catch (e) { return e.name; } })()`, "SyntaxError",
		`(function(){ try { document.evaluate("//x:div", document); return "ok"; } catch (e) { return e.name; } })()`, "NamespaceError",
		`(function(){ try { document.evaluate("//x:div", document, 5); return "ok"; } catch (e) { return e.name; } })()`, "TypeError",
	)
	noErrors(t, e)
}

func TestXPathIteratorInvalidation(t *testing.T) {
	e := newEnv(t, `<div id=a><p>One</p><p>Two</p></div>`)
	check(t, e,
		// Normal iteration does not invalidate
		`(function(){ var r = document.evaluate("//p", document, null, XPathResult.ORDERED_NODE_ITERATOR_TYPE, null); var a = []; var n; while ((n = r.iterateNext()) !== null) a.push(n.textContent); return a.join(",") + "|" + r.invalidIteratorState; })()`, "One,Two|false",
		// Attribute mutation invalidates
		`(function(){ var r = document.evaluate("//p", document, null, XPathResult.UNORDERED_NODE_ITERATOR_TYPE, null); r.iterateNext(); document.body.setAttribute("data-z", "1"); var st = r.invalidIteratorState; try { r.iterateNext(); return st + ":ok"; } catch (e) { return st + ":" + e.name; } })()`, "true:InvalidStateError",
		// CharacterData mutation invalidates
		`(function(){ var r = document.evaluate("//p", document, null, XPathResult.ORDERED_NODE_ITERATOR_TYPE, null); r.iterateNext(); document.querySelector("p").firstChild.data = "One!"; var st = r.invalidIteratorState; try { r.iterateNext(); return st + ":ok"; } catch (e) { return st + ":" + e.name; } })()`, "true:InvalidStateError",
		// ChildList mutation invalidates even after exhaustion
		`(function(){ var r = document.evaluate("//p", document, null, XPathResult.ORDERED_NODE_ITERATOR_TYPE, null); while (r.iterateNext()) {} document.body.appendChild(document.createElement("i")); var st = r.invalidIteratorState; try { r.iterateNext(); return st + ":ok"; } catch (e) { return st + ":" + e.name; } })()`, "true:InvalidStateError",
		// Snapshot is NOT invalidated by DOM mutations
		`(function(){ var r = document.evaluate("//p", document, null, XPathResult.ORDERED_NODE_SNAPSHOT_TYPE, null); document.body.appendChild(document.createElement("p")); return r.snapshotLength + ":" + r.invalidIteratorState; })()`, "2:false",
	)
	noErrors(t, e)
}

func TestXPathResolverExceptions(t *testing.T) {
	e := newEnv(t, `<div id=a></div>`)
	check(t, e,
		// Throwing resolver reports exception to window error event and throws NamespaceError
		`(function(){ var errs = []; window.addEventListener("error", function(ev){ errs.push(ev.error && ev.error.message); ev.preventDefault(); }); try { document.evaluate("//x:div", document, function(){ throw new RangeError("boom"); }); return "ok"; } catch (e) { return e.name + ":" + errs.join(","); } })()`, "NamespaceError:boom",
		// Object without callable lookupNamespaceURI reports TypeError and throws NamespaceError
		`(function(){ var errs = []; window.addEventListener("error", function(ev){ errs.push(ev.error && ev.error.name); ev.preventDefault(); }); try { document.evaluate("//x:div", document, {}); return "ok"; } catch (e) { return e.name + ":" + errs.join(","); } })()`, "NamespaceError:TypeError",
		// Resolver returning Symbol fails ToString, reports TypeError and throws NamespaceError
		`(function(){ var errs = []; window.addEventListener("error", function(ev){ errs.push(ev.error && ev.error.name); ev.preventDefault(); }); try { document.evaluate("//x:div", document, function(){ return Symbol(); }); return "ok"; } catch (e) { return e.name + ":" + errs.join(","); } })()`, "NamespaceError:TypeError",
	)
}

func TestXPathLimits(t *testing.T) {
	e := newEnv(t, `<div id=a><span>x</span></div>`)
	check(t, e,
		// Over-long expression fails cleanly with SyntaxError
		`(function(){ try { document.evaluate("a".repeat(300000), document); return "ok"; } catch (e) { return e.name; } })()`, "SyntaxError",
		// Over-deep nesting fails cleanly with SyntaxError
		`(function(){ var s = "(".repeat(1200) + "1" + ")".repeat(1200); try { document.evaluate(s, document); return "ok"; } catch (e) { return e.name; } })()`, "SyntaxError",
	)
	noErrors(t, e)
}
