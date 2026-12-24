package engine

// Form submission gates of the engine (SECURITY.md "Sandboxed frames"):
// the sandboxed forms browsing context flag (a sandbox without
// allow-forms) and the CSP form-action directive. The engine's own
// submission (submitForm, documents without scripting) checks both here;
// with scripting, webapi's formsSubmit checks them through the host
// (FormsSandboxed below, CSPList), and webHost.SubmitForm refuses
// sandboxed POST submissions again as defence in depth.

import (
	"net/url"
	"strings"

	"browser/dom"
	"browser/internal/csp"
)

// formsSandboxed reports whether the document's active sandboxing flag
// set has the sandboxed forms browsing context flag. ds.sandbox is the
// effective set: frame attribute, inherited from ancestors (srcdoc and
// nested frames included), a sandboxed popup's Config.Sandbox and the
// CSP sandbox directive.
func (ds *docState) formsSandboxed() bool {
	return ds != nil && ds.sandbox.on && !ds.sandbox.forms
}

// FormsSandboxed implements webapi.FormsSandboxHost.
func (h webHost) FormsSandboxed() bool { return h.ds.formsSandboxed() }

// formSubmissionSandboxed implements the first check of the HTML form
// submission algorithm for the engine's submission path: if the form's
// document has the sandboxed forms flag, it logs Chromium's message
// (HTMLFormElement::PrepareForSubmission, with the form's action
// attribute as written) and reports true; the submission stops before
// validation, the submit event and navigation.
func (ds *docState) formSubmissionSandboxed(form *dom.Node) bool {
	if !ds.formsSandboxed() {
		return false
	}
	action := strings.Trim(form.GetAttr("action"), " \t\n\f\r")
	ds.h.Console("error", "Blocked form submission to '"+action+
		"' because the form's frame is sandboxed and the 'allow-forms' permission is not set.")
	return true
}

// formActionAllowed checks a form submission's action URL (with the GET
// query) against the document's CSP form-action directive and reports
// violations. form-action has no default-src fallback (internal/csp).
func (ds *docState) formActionAllowed(u *url.URL) bool {
	l := ds.cspList()
	if l.Empty() || u == nil {
		return true
	}
	r := l.CheckRequest(csp.Request{Directive: csp.FormAction, URL: u})
	ds.cspReport(r.Violations, nil)
	return r.Allowed
}

// formActionURLAllowed is formActionAllowed for a serialized action URL
// (an unparsable URL fails closed).
func (ds *docState) formActionURLAllowed(raw string) bool {
	if ds.cspList().Empty() {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return ds.formActionAllowed(u)
}

// SubmitFormGet implements webapi.FormGetSubmitter: a GET form
// submission of the script window, navigated as a form submission (CSP
// form-action applies to its redirects too).
func (h webHost) SubmitFormGet(rawURL, target string) {
	ds := h.ds
	if ds.unloaded || ds.formsSandboxed() { // webapi checked already; defence in depth
		return
	}
	ds.afPageNavigated() // password manager (autofill.go)
	ds.navigateNamed(target, navRequest{url: rawURL, formSubmit: true})
}
