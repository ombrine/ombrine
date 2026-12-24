package webapi_test

import (
	"testing"

	"browser/webapi"
	"browser/webapi/webapitest"
)

// TestTrustedTypesAcrossRealms: trusted values made by a same-origin
// window's policy pass the sinks of another window's document that
// enforces Trusted Types, as in Chromium 156 (the brand is the internal
// slot, not the realm).
func TestTrustedTypesAcrossRealms(t *testing.T) {
	child := cspEnv(t, "https://example.test/", "require-trusted-types-for 'script'", "", "")
	fh := &frameTestHost{child: child}
	parent := webapitest.New(t, `<body><iframe></iframe></body>`, webapitest.Options{
		URL:      "https://example.test/",
		WrapHost: func(h *webapitest.Host) webapi.Host { fh.Host = h; return fh },
	})
	el, _ := parent.Host.Doc.QuerySelector("iframe")
	if el == nil {
		t.Fatal("no iframe")
	}
	child.W.SetFrameParent(parent.W, el)
	parent.Run(`var C = frames[0], p = trustedTypes.createPolicy('qq', { createScript: function (s) { return s }, createHTML: function (s) { return s } })`)
	parent.Expect(`C.eval(p.createScript('3+3'))`, "6")
	parent.Expect(`C.document.body.innerHTML = p.createHTML('<i>n</i>'); C.document.body.innerHTML`, "<i>n</i>")
	parent.Expect(`[C.trustedTypes.isHTML(p.createHTML('x')), C.trustedTypes.isScript(p.createScript('x')), C.trustedTypes.isHTML('x')].join()`, "true,true,false")
	parent.Expect(`(function(){ try { C.document.body.innerHTML = '<b>s</b>'; return 'set' } catch (e) { return e.name } })()`, "TypeError")
}

// TestTrustedTypesEvalBlockedByCSPMessage: in a document that enforces
// Trusted Types, an eval that the default policy lets through but CSP
// blocks throws Chromium's Trusted Types EvalError text.
func TestTrustedTypesEvalBlockedByCSPMessage(t *testing.T) {
	e := cspEnv(t, "https://example.test/", "require-trusted-types-for 'script'; script-src 'self' 'unsafe-inline'", "", "")
	e.Expect(`trustedTypes.createPolicy('default', { createScript: function (s) { return s } }); (function(){ try { eval('1+1'); return 'ran' } catch (e) { return e.name + ': ' + e.message } })()`,
		"EvalError: Evaluating a string as JavaScript violates this document's Trusted Type assignment requirements.")
	plain := cspEnv(t, "https://example.test/", "script-src 'self' 'unsafe-inline'", "", "")
	plain.Expect(`(function(){ try { eval('1+1'); return 'ran' } catch (e) { return e.name + ': ' + e.message } })()`,
		"EvalError: Evaluating a string as JavaScript violates the following Content Security Policy directive because 'unsafe-eval' is not an allowed source of script: script-src 'self' 'unsafe-inline'\".")
}
