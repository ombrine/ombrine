package webapi_test

// Trusted Types (trustedtypes.go): the trustedTypes API, the default
// policy, policy name restrictions and the injection sinks under
// require-trusted-types-for 'script'. Expected messages and samples are
// Chromium 156's.

import (
	"strings"
	"testing"
)

func TestTrustedTypesAPI(t *testing.T) {
	e := cspEnv(t, "https://example.test/", "", "", "")
	e.Run(`
const p = trustedTypes.createPolicy("p", {
  createHTML: (s, a, b) => s + "|" + a + "|" + b,
  createScript: s => null,
  createScriptURL: s => ({ toString() { return "obj" } }),
});
const h = p.createHTML("x", 1, "two");
log.push("html=" + h + " " + JSON.stringify({h}) + " " + Object.prototype.toString.call(h));
log.push("isHTML=" + trustedTypes.isHTML(h) + "," + trustedTypes.isHTML("x") + "," + trustedTypes.isScript(h));
log.push("script=[" + p.createScript("y") + "] url=" + p.createScriptURL("z"));
log.push("empty=[" + trustedTypes.emptyHTML + "]" + trustedTypes.isHTML(trustedTypes.emptyHTML) + (trustedTypes.emptyScript === trustedTypes.emptyScript));
try { new TrustedHTML(); } catch (e) { log.push("ctor " + e.name); }
try { TrustedHTML.prototype.toString.call(p.createScriptURL("u")); } catch (e) { log.push("brand " + e.name + ": " + e.message); }
const q = trustedTypes.createPolicy("q", {});
try { q.createHTML("x"); } catch (e) { log.push("missing " + e.message); }
try { trustedTypes.createPolicy("r", { createHTML: 1 }); } catch (e) { log.push("opt " + e.message); }
log.push("dup=" + (trustedTypes.createPolicy("p", {}) !== p));
log.push("default=" + trustedTypes.defaultPolicy);
const d = trustedTypes.createPolicy("default", {});
log.push("default2=" + (trustedTypes.defaultPolicy === d) + " " + d.name);
try { trustedTypes.createPolicy("default", {}); } catch (e) { log.push("default dup " + e.message); }
log.push("types " + [trustedTypes.getAttributeType("SCRIPT", "SRC"), trustedTypes.getAttributeType("img", "onerror"),
  trustedTypes.getAttributeType("img", "onfoo"), trustedTypes.getAttributeType("a", "onclick", "x"),
  trustedTypes.getAttributeType("script", "href", "http://www.w3.org/2000/svg", "http://www.w3.org/1999/xlink"),
  trustedTypes.getAttributeType("iframe", "srcdoc"), trustedTypes.getPropertyType("div", "innerHTML"),
  trustedTypes.getPropertyType("script", "textContent"), trustedTypes.getPropertyType("script", "TEXT"),
  trustedTypes.getPropertyType("div", "onclick")].join(","));
// no require-trusted-types-for: plain strings pass
document.body.innerHTML = "<b>plain</b>";
log.push("plain=" + document.body.innerHTML);
document.body.innerHTML = h;
log.push("trusted=" + document.body.innerHTML);
`)
	got := e.String("log.join('\\n')")
	wantLines(t, got,
		`html=x|1|two {"h":"x|1|two"} [object TrustedHTML]`,
		"isHTML=true,false,false",
		"script=[] url=obj",
		"empty=[]truetrue",
		"ctor TypeError",
		"Illegal invocation",
		"missing Failed to execute 'createHTML' on 'TrustedTypePolicy': Policy q's TrustedTypePolicyOptions did not specify a 'createHTML' member.",
		"opt Failed to execute 'createPolicy' on 'TrustedTypePolicyFactory': Failed to read the 'createHTML' property from 'TrustedTypePolicyOptions': The given value is not a function.",
		"dup=true",
		"default=null",
		"default2=true default",
		`default dup Failed to execute 'createPolicy' on 'TrustedTypePolicyFactory': Policy with name "default" already exists.`,
		"types TrustedScriptURL,TrustedScript,,,TrustedScriptURL,TrustedHTML,TrustedHTML,TrustedScript,,",
		"plain=<b>plain</b>",
		"trusted=x|1|two",
	)
}

func TestTrustedTypesPolicyNames(t *testing.T) {
	e := cspEnv(t, "https://example.test/", "trusted-types a 'allow-duplicates'; connect-src 'none'", "", "")
	e.Run(`
trustedTypes.createPolicy("a", {});
trustedTypes.createPolicy("a", {});
try { trustedTypes.createPolicy("b", {}); } catch (e) { log.push("b " + e.name + ": " + e.message); }
`)
	got := cspWait(t, e, 2)
	wantLines(t, got,
		`b TypeError: Failed to execute 'createPolicy' on 'TrustedTypePolicyFactory': Policy "b" disallowed.`,
		`SPV trusted-types-policy|trusted-types|trusted-types|enforce|"b"|#document|`)
	if !strings.Contains(e.ConsoleText(), `Creating a TrustedTypePolicy named 'b' violates the following Content Security policy directive: "trusted-types a 'allow-duplicates'". The action has been blocked.`) {
		t.Errorf("console: %s", e.ConsoleText())
	}

	// report-only: created, reported
	e = cspEnv(t, "https://example.test/", "", "trusted-types a", "")
	e.Run(`log.push("c=" + trustedTypes.createPolicy("c", {}).name)`)
	wantLines(t, cspWait(t, e, 2), "c=c", `SPV trusted-types-policy|trusted-types|trusted-types|report|"c"|#document|`)
}

func TestTrustedTypesSinks(t *testing.T) {
	src := `<!doctype html><body><div id=d></div></body>`
	e := cspEnv(t, "https://example.test/", "require-trusted-types-for 'script'", "", src)
	e.Run(`
var d = document.getElementById("d");
function t(name, f) { try { f(); log.push(name + " ok"); } catch (e) { log.push(name + " " + e.name + ": " + e.message); } }
t("innerHTML", () => d.innerHTML = "<b>x</b>");
t("outerHTML", () => d.outerHTML = "<b>x</b>");
t("insertAdjacentHTML", () => d.insertAdjacentHTML("beforeend", "x"));
t("script.src", () => document.createElement("script").src = "x.js");
t("script.text", () => document.createElement("script").text = "x");
t("script.textContent", () => document.createElement("script").textContent = "x");
t("script.innerText", () => document.createElement("script").innerText = "x");
t("srcdoc", () => document.createElement("iframe").srcdoc = "x");
t("onclick attr", () => d.setAttribute("ONCLICK", "x"));
t("onclick NS", () => d.setAttributeNS(null, "onclick", "x"));
t("srcdoc attr", () => document.createElement("iframe").setAttribute("srcdoc", "x"));
t("title attr", () => d.setAttribute("title", "x"));
t("setTimeout", () => setTimeout("1"));
t("fragment", () => document.createRange().createContextualFragment("x"));
t("DOMParser", () => new DOMParser().parseFromString("x", "text/html"));
t("shadow", () => document.createElement("div").attachShadow({mode: "open"}).innerHTML = "x");
t("attrNode", () => { const a = document.createAttribute("onmouseup"); a.value = "y"; d.setAttributeNode(a); });
t("svg href", () => document.createElementNS("http://www.w3.org/2000/svg", "script").setAttribute("href", "x"));
t("svg baseVal", () => document.createElementNS("http://www.w3.org/2000/svg", "script").href.baseVal = "x");
t("embed", () => document.createElement("embed").src = "x");
t("eval", () => eval("1"));
t("text node", () => document.createElement("script").appendChild(document.createTextNode("x")));
t("innerHTML null", () => d.innerHTML = null);
log.push("d=" + d.innerHTML + " title=" + d.title + " onclick=" + d.getAttribute("onclick"));
`)
	got := e.String("log.join('\\n')")
	wantLines(t, got,
		"innerHTML TypeError: Failed to set the 'innerHTML' property on 'Element': This document requires 'TrustedHTML' assignment.",
		"outerHTML TypeError: Failed to set the 'outerHTML' property on 'Element': This document requires 'TrustedHTML' assignment.",
		"insertAdjacentHTML TypeError: Failed to execute 'insertAdjacentHTML' on 'Element': This document requires 'TrustedHTML' assignment.",
		"script.src TypeError: Failed to set the 'src' property on 'HTMLScriptElement': This document requires 'TrustedScriptURL' assignment.",
		"script.text TypeError: Failed to set the 'text' property on 'HTMLScriptElement': This document requires 'TrustedScript' assignment.",
		"script.textContent TypeError: Failed to set the 'textContent' property on 'HTMLScriptElement': This document requires 'TrustedScript' assignment.",
		"script.innerText TypeError: Failed to set the 'innerText' property on 'HTMLScriptElement': This document requires 'TrustedScript' assignment.",
		"srcdoc TypeError: Failed to set the 'srcdoc' property on 'HTMLIFrameElement': This document requires 'TrustedHTML' assignment.",
		"onclick attr TypeError: Failed to execute 'setAttribute' on 'Element': This document requires 'TrustedScript' assignment.",
		"onclick NS TypeError: Failed to execute 'setAttributeNS' on 'Element': This document requires 'TrustedScript' assignment.",
		"srcdoc attr TypeError: Failed to execute 'setAttribute' on 'Element': This document requires 'TrustedHTML' assignment.",
		"title attr ok",
		"setTimeout TypeError: Failed to execute 'setTimeout' on 'Window': This document requires 'TrustedScript' assignment.",
		"fragment TypeError: Failed to execute 'createContextualFragment' on 'Range': This document requires 'TrustedHTML' assignment.",
		"DOMParser TypeError: Failed to execute 'parseFromString' on 'DOMParser': This document requires 'TrustedHTML' assignment.",
		"shadow TypeError: Failed to set the 'innerHTML' property on 'ShadowRoot': This document requires 'TrustedHTML' assignment.",
		"attrNode TypeError: Failed to execute 'setAttributeNode' on 'Element': This document requires 'TrustedScript' assignment.",
		"svg href TypeError: Failed to execute 'setAttribute' on 'Element': This document requires 'TrustedScriptURL' assignment.",
		"svg baseVal TypeError: Failed to set the 'baseVal' property on 'SVGAnimatedString': This document requires 'TrustedScriptURL' assignment.",
		"embed TypeError: Failed to set the 'src' property on 'HTMLEmbedElement': This document requires 'TrustedScriptURL' assignment.",
		"eval EvalError: Evaluating a string as JavaScript violates this document's Trusted Type assignment requirements.",
		"text node ok",
		"innerHTML null TypeError",
		"d= title=x onclick=null",
	)
	got = cspWait(t, e, 45)
	wantLines(t, got,
		`SPV trusted-types-sink|require-trusted-types-for|require-trusted-types-for|enforce|"Element innerHTML|<b>x</b>"|#document|require-trusted-types-for 'script'`,
		`"Element outerHTML|<b>x</b>"`, `"Element insertAdjacentHTML|x"`, `"HTMLScriptElement src|x.js"`,
		`"HTMLScriptElement text|x"`, `"HTMLScriptElement textContent|x"`, `"HTMLScriptElement innerText|x"`,
		`"HTMLIFrameElement srcdoc|x"`, `"Element onclick|x"`, `"Window setTimeout|1"`,
		`"Range createContextualFragment|x"`, `"DOMParser parseFromString|x"`, `"ShadowRoot innerHTML|x"`,
		`"Element onmouseup|y"`, `"SVGScriptElement href|x"`, `"HTMLEmbedElement src|x"`, `"eval|1"`, `"Element innerHTML|"`)
	if !strings.Contains(e.ConsoleText(), "This document requires 'TrustedHTML' assignment. The action has been blocked.") {
		t.Errorf("console: %s", e.ConsoleText())
	}
}

func TestTrustedTypesTrustedValuesPass(t *testing.T) {
	e := cspEnv(t, "https://example.test/", "require-trusted-types-for 'script'; connect-src 'none'", "", "")
	e.Run(`
const p = trustedTypes.createPolicy("p", { createHTML: s => s, createScript: s => s, createScriptURL: s => s });
document.body.innerHTML = p.createHTML("<i id=i>ok</i>");
const s = document.createElement("script");
s.text = p.createScript("window.ran = (window.ran || 0) + 1");
document.body.appendChild(s);
const f = document.createElement("iframe");
f.srcdoc = p.createHTML("<p>x</p>");
document.body.setAttribute("onclick", p.createScript("1"));
setTimeout(p.createScript("window.timer = 1"), 0);
log.push("i=" + document.getElementById("i").textContent + " ran=" + window.ran + " srcdoc=" + f.srcdoc + " onclick=" + document.body.getAttribute("onclick"));
`)
	got := e.String("log.join('\\n')")
	wantLines(t, got, "i=ok ran=1 srcdoc=<p>x</p> onclick=1")
	if strings.Contains(got, "SPV") {
		t.Errorf("unexpected violation: %s", got)
	}
}

func TestTrustedTypesDefaultPolicy(t *testing.T) {
	e := cspEnv(t, "https://example.test/", "require-trusted-types-for 'script'; script-src 'self' 'unsafe-inline' 'unsafe-eval'", "", "")
	e.Run(`
var calls = [];
trustedTypes.createPolicy("default", {
  createHTML: function(s, type, sink) { calls.push([s, type, sink, arguments.length].join(",")); if (s == "null") return null; if (s == "throw") throw new Error("boom"); return s.toUpperCase(); },
  createScript: function(s, type, sink) { calls.push([s, type, sink].join(",")); return s == "null" ? null : s; },
});
document.body.innerHTML = "<b>x</b>";
log.push("body=" + document.body.innerHTML);
try { document.body.innerHTML = "null"; } catch (e) { log.push("null " + e.message); }
try { document.body.innerHTML = "throw"; } catch (e) { log.push("throw " + e.message); }
try { document.createElement("script").src = "y.js"; } catch (e) { log.push("url " + e.message); }
document.body.setAttribute("onclick", "window.c = 1");
const s = document.createElement("script");
s.appendChild(document.createTextNode("window.child = 1"));
document.body.appendChild(s);
const s2 = document.createElement("script");
s2.appendChild(document.createTextNode("null"));
document.body.appendChild(s2);
log.push("calls=" + calls.join(";"));
log.push("child=" + window.child);
`)
	got := e.String("log.join('\\n')")
	wantLines(t, got,
		"body=<b>X</b>",
		"null Failed to set the 'innerHTML' property on 'Element': This document requires 'TrustedHTML' assignment and the 'default' policy failed to execute.",
		"throw boom",
		"url Failed to set the 'src' property on 'HTMLScriptElement': This document requires 'TrustedScriptURL' assignment and the 'default' policy failed to execute.",
		"<b>x</b>,TrustedHTML,Element innerHTML,3",
		"window.c = 1,TrustedScript,Element onclick",
		"window.child = 1,TrustedScript,HTMLScriptElement text",
		"child=1",
	)
	got = cspWait(t, e, 7)
	wantLines(t, got, `"Element innerHTML|null"`, `"HTMLScriptElement src|y.js"`, `"HTMLScriptElement text|null"`)
	if !strings.Contains(e.ConsoleText(), "This document requires 'TrustedScript' assignment. An HTMLScriptElement was directly modified and will not be executed.") {
		t.Errorf("console: %s", e.ConsoleText())
	}
}

func TestTrustedTypesReportOnly(t *testing.T) {
	e := cspEnv(t, "https://example.test/", "", "require-trusted-types-for 'script'", "")
	e.Run(`
document.body.innerHTML = "<i>x</i>";
log.push("body=" + document.body.innerHTML + " eval=" + eval("1+2"));
`)
	got := cspWait(t, e, 3)
	wantLines(t, got, "body=<i>x</i> eval=3",
		`SPV trusted-types-sink|require-trusted-types-for|require-trusted-types-for|report|"Element innerHTML|<i>x</i>"|#document|`)
	if !strings.Contains(e.ConsoleText(), "This document requires 'TrustedHTML' assignment. The policy is report-only, so the violation has been logged but no further action has been taken.") {
		t.Errorf("console: %s", e.ConsoleText())
	}
}

// TestTrustedTypesEvalTrustedScript: eval and the Function constructors
// take TrustedScript arguments (HostGetCodeForEval, TC39 Dynamic Code
// Brand Checks, as Chromium), so code generation keeps working under
// require-trusted-types-for 'script'. BotGuard (YouTube's PO token
// minter) tests eval(policy.createScript("1")) === 1 and falls back to
// eval of a string, which the policy blocks; YouTube then never sends its
// watch-page request after an in-page navigation.
func TestTrustedTypesEvalTrustedScript(t *testing.T) {
	script := `
const p = trustedTypes.createPolicy("p", { createScript: s => s, createHTML: s => s });
function t(name, f) { try { log.push(name + " " + f()); } catch (e) { log.push(name + " " + e.name); } }
t("direct", () => eval(p.createScript("1+1")));
t("indirect", () => (0, eval)(p.createScript("2+1")));
t("botguard", () => window.eval(p.createScript("1")) === 1);
t("scope", () => { let x = 7; return eval(p.createScript("x * 2")); });
t("Function", () => new Function(p.createScript("return 4"))());
t("Function params", () => new Function(p.createScript("a"), p.createScript("return a * 2"))(5));
t("async Function", () => typeof Object.getPrototypeOf(async function () {}).constructor(p.createScript("return 1")));
t("Function mixed", () => new Function("a", p.createScript("return a"))(1));
t("plain", () => eval("1"));
t("plain Function", () => new Function("return 1")());
t("object", () => { const o = {}; return eval(o) === o; });
t("html", () => { const h = p.createHTML("1"); return eval(h) === h; });
`
	e := cspEnv(t, "https://example.test/", "require-trusted-types-for 'script'; script-src 'self' 'unsafe-inline' 'unsafe-eval'", "", "")
	e.Run(script)
	wantLines(t, e.String("log.join('\\n')"),
		"direct 2", "indirect 3", "botguard true", "scope 14", "Function 4", "Function params 10",
		"async Function function", "Function mixed EvalError", "plain EvalError", "plain Function EvalError",
		"object true", "html true")
	got := cspWait(t, e, 15) // 12 lines and 3 violations
	wantLines(t, got, `"Function|(a\n) {\nreturn a\n})"`, `"eval|1"`, `"Function|(\n) {\nreturn 1\n})"`)

	// without Trusted Types a TrustedScript is code too (Chromium)
	e = cspEnv(t, "https://example.test/", "", "", "")
	e.Run(`const q = trustedTypes.createPolicy("q", { createScript: s => s });
log.push("noTT " + eval(q.createScript("3*3")) + " " + (0, eval)(q.createScript("2*2")) + " " + new Function(q.createScript("return 5"))());`)
	wantLines(t, e.String("log.join('\\n')"), "noTT 9 4 5")

	// CSP without 'unsafe-eval' still blocks a TrustedScript
	e = cspEnv(t, "https://example.test/", "require-trusted-types-for 'script'; script-src 'self' 'unsafe-inline'", "", "")
	e.Run(`const r = trustedTypes.createPolicy("r", { createScript: s => s });
try { eval(r.createScript("1")); log.push("csp ran"); } catch (e) { log.push("csp " + e.name); }`)
	wantLines(t, e.String("log.join('\\n')"), "csp EvalError")
}

// TestTrustedTypesEvalDefaultPolicy: plain strings compiled by eval and
// the Function constructors go through the default policy's
// createScript (sink "eval" / "Function", the whole function source);
// a null result or a changed string still blocks.
func TestTrustedTypesEvalDefaultPolicy(t *testing.T) {
	e := cspEnv(t, "https://example.test/", "require-trusted-types-for 'script'; script-src 'self' 'unsafe-inline' 'unsafe-eval'", "", "")
	e.Run(`
var calls = [];
trustedTypes.createPolicy("default", {
  createScript: (s, type, sink) => { calls.push(sink + ":" + s); if (s === "null") return null; if (s === "change") return "1"; if (s === "throw") throw new Error("boom"); return s; },
});
function t(name, f) { try { log.push(name + " " + f()); } catch (e) { log.push(name + " " + e.name + (e.name === "Error" ? " " + e.message : "")); } }
t("pass", () => eval("1+2"));
t("indirect", () => (0, eval)("2+2"));
t("null", () => eval("null"));
t("change", () => eval("change"));
t("throw", () => eval("throw"));
t("Function", () => new Function("a", "return a + 1")(1));
log.push("calls=" + calls.join(";"));
`)
	wantLines(t, e.String("log.join('\\n')"),
		"pass 3", "indirect 4", "null EvalError", "change EvalError", "throw Error boom", "Function 2",
		"calls=eval:1+2;eval:2+2;eval:null;eval:change;eval:throw;Function:(function anonymous(a\n) {\nreturn a + 1\n})")
	got := cspWait(t, e, 8) // 7 lines and the null result's violation
	wantLines(t, got, `"eval|null"`)
}
