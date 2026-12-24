package webapi_test

import (
	"net/url"
	"strings"
	"testing"

	"browser/webapi"
)

func TestSecurityPolicyViolationEventConstructor(t *testing.T) {
	e := newEnv(t, ``)
	check(t, e,
		`typeof SecurityPolicyViolationEvent + ',' + SecurityPolicyViolationEvent.length + ',' + (Object.getPrototypeOf(SecurityPolicyViolationEvent.prototype) === Event.prototype)`, "function,1,true",
		`Object.getOwnPropertyNames(SecurityPolicyViolationEvent.prototype).join()`,
		"documentURI,referrer,blockedURI,violatedDirective,effectiveDirective,originalPolicy,disposition,sourceFile,statusCode,lineNumber,columnNumber,sample,constructor",
		// the consent-manager probe: isTrusted is an own accessor of each instance
		`typeof Object.getOwnPropertyDescriptor(new SecurityPolicyViolationEvent('securitypolicyviolation'), 'isTrusted').get`, "function",
		`var d0 = new SecurityPolicyViolationEvent('x'); [d0.documentURI, d0.referrer, d0.blockedURI, d0.violatedDirective, d0.effectiveDirective, d0.originalPolicy, d0.disposition, d0.sourceFile, d0.statusCode, d0.lineNumber, d0.columnNumber, d0.sample, d0.isTrusted, d0.bubbles, d0.cancelable, d0.composed].join('|')`,
		"||||||enforce||0|0|0||false|false|false|false",
		`var d1 = new SecurityPolicyViolationEvent('y', {bubbles: true, composed: true, documentURI: 'a', referrer: 'b', blockedURI: 'c', violatedDirective: 'd', effectiveDirective: 'e', originalPolicy: 'f', sourceFile: 'g', sample: 'h', disposition: 'report', statusCode: 70000, lineNumber: 7, columnNumber: 4294967297});
		[d1.type, d1.documentURI, d1.referrer, d1.blockedURI, d1.violatedDirective, d1.effectiveDirective, d1.originalPolicy, d1.disposition, d1.sourceFile, d1.statusCode, d1.lineNumber, d1.columnNumber, d1.sample, d1.bubbles, d1.composed, d1 instanceof Event].join('|')`,
		"y|a|b|c|d|e|f|report|g|4464|7|1|h|true|true|true",
		// readonly: assignment is ignored, getters are on the prototype
		`d1.blockedURI = 'z'; d1.blockedURI + ',' + Object.prototype.hasOwnProperty.call(d1, 'blockedURI')`, "c,false",
		`Object.prototype.toString.call(d1)`, "[object SecurityPolicyViolationEvent]",
		// errors
		`(function(){ try { new SecurityPolicyViolationEvent('x', {disposition: 'nope'}) } catch (e) { return e.name } })()`, "TypeError",
		`(function(){ try { new SecurityPolicyViolationEvent() } catch (e) { return e.name } })()`, "TypeError",
		`(function(){ try { new SecurityPolicyViolationEvent('x', 5) } catch (e) { return e.name } })()`, "TypeError",
		`(function(){ try { SecurityPolicyViolationEvent('x') } catch (e) { return e.name } })()`, "TypeError",
		`(function(){ try { return Object.getOwnPropertyDescriptor(SecurityPolicyViolationEvent.prototype, 'blockedURI').get.call(new Event('x')) } catch (e) { return e.name } })()`, "TypeError",
		// dictionary members are read in lexicographic order
		`var order = []; new SecurityPolicyViolationEvent('x', new Proxy({}, {get: function(t, k){ order.push(String(k)) }})); order.join()`,
		"bubbles,cancelable,composed,blockedURI,columnNumber,disposition,documentURI,effectiveDirective,lineNumber,originalPolicy,referrer,sample,sourceFile,statusCode,violatedDirective",
		// a constructed event dispatches like any other (untrusted)
		`var got; document.addEventListener('securitypolicyviolation', function(e){ got = e.blockedURI + ':' + e.isTrusted }); document.body.dispatchEvent(new SecurityPolicyViolationEvent('securitypolicyviolation', {bubbles: true, blockedURI: 'u'})); got`, "u:false",
		`'onsecuritypolicyviolation' in window && 'onsecuritypolicyviolation' in document.body`, "true",
	)
	noErrors(t, e)
}

// TestReportCSPViolation: the dispatch hook for the (future) CSP
// enforcement; an element target is used for inline violations.
func TestReportCSPViolation(t *testing.T) {
	e := newEnv(t, `<div id=host></div><script id=s src="https://cdn.test/a.js"></script><img id=i>`)
	e.Run(`
	window.log = [];
	function L(where) { return function(ev) {
		log.push([where, ev.type, ev.target.id || ev.target.nodeName, ev.isTrusted, ev.bubbles, ev.composed, ev.cancelable,
			ev.blockedURI, ev.effectiveDirective, ev.violatedDirective, ev.disposition, ev.documentURI, ev.statusCode, ev.sample,
			ev instanceof SecurityPolicyViolationEvent].join('|'));
	} }
	window.addEventListener('securitypolicyviolation', L('win'));
	document.getElementById('s').onsecuritypolicyviolation = L('el');
	`)
	doc := e.Doc
	script := doc.GetElementByID("s")
	e.W.ReportCSPViolation(webapi.CSPViolation{
		Element: script, BlockedURI: "https://cdn.test/a.js", EffectiveDirective: "script-src-elem",
		OriginalPolicy: "script-src 'self'", StatusCode: 200,
	})
	// queued as a task, not dispatched synchronously
	e.Expect(`log.length`, "0")
	e.RunTasks()
	e.Expect(`log.join('\n')`, strings.Join([]string{
		"el|securitypolicyviolation|s|true|true|true|false|https://cdn.test/a.js|script-src-elem|script-src-elem|enforce|http://example.test/|200||true",
		"win|securitypolicyviolation|s|true|true|true|false|https://cdn.test/a.js|script-src-elem|script-src-elem|enforce|http://example.test/|200||true",
	}, "\n"))

	// no element, or an element outside the document: the document;
	// report-only disposition; the sample is cut to 40 characters
	e.Run(`log = []`)
	detached := doc.CreateElement("img")
	e.W.ReportCSPViolation(webapi.CSPViolation{Element: detached, BlockedURI: "inline", EffectiveDirective: "script-src-elem",
		ReportOnly: true, Sample: strings.Repeat("x", 100)})
	e.W.ReportCSPViolation(webapi.CSPViolation{BlockedURI: "eval", EffectiveDirective: "script-src"})
	e.RunTasks()
	e.Expect(`log.join('\n')`, strings.Join([]string{
		"win|securitypolicyviolation|#document|true|true|true|false|inline|script-src-elem|script-src-elem|report|http://example.test/|0|" + strings.Repeat("x", 40) + "|true",
		"win|securitypolicyviolation|#document|true|true|true|false|eval|script-src|script-src|enforce|http://example.test/|0||true",
	}, "\n"))

	// an element in a shadow tree of the document: composed, so the
	// window sees the event retargeted to the host
	e.Run(`log = []; var sr = document.getElementById('host').attachShadow({mode: 'open'}); sr.innerHTML = '<img id=inner>'; window.inner = sr.firstChild`)
	inner := doc.GetElementByID("host").ShadowRoot().FirstChild
	e.W.ReportCSPViolation(webapi.CSPViolation{Element: inner, BlockedURI: "https://img.test/x.png", EffectiveDirective: "img-src"})
	e.RunTasks()
	e.Expect(`log.join('\n')`, "win|securitypolicyviolation|host|true|true|true|false|https://img.test/x.png|img-src|img-src|enforce|http://example.test/|0||true")

	// bounded: a flood of violations queues at most a fixed number of events
	e.Run(`log = []`)
	for i := 0; i < 1000; i++ {
		e.W.ReportCSPViolation(webapi.CSPViolation{BlockedURI: "eval", EffectiveDirective: "script-src"})
	}
	e.RunTasks()
	if n := e.String(`String(log.length)`); n == "0" || n == "1000" {
		t.Errorf("violation events after a flood: %s, want a bounded nonzero count", n)
	}
	noErrors(t, e)
}

func TestStripURLForReport(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:pw@a.test:8443/p?q=1#frag": "https://a.test:8443/p?q=1",
		"http://a.test/":                         "http://a.test/",
		"data:text/javascript,alert(1)":          "data",
		"blob:https://a.test/uuid":               "blob",
		"HTTPS://a.test/x#y":                     "https://a.test/x",
		"wss://u@a.test/s#f":                     "wss://a.test/s",
	} {
		u, err := url.Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := webapi.StripURLForReport(u); got != want {
			t.Errorf("StripURLForReport(%q) = %q, want %q", in, got, want)
		}
	}
}
