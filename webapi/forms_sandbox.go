package webapi

// Form submission gates: the sandboxed forms browsing context flag (an
// iframe sandbox, or an inherited sandbox, without allow-forms) and the
// CSP form-action directive.

import (
	"net/url"
	"strings"

	"browser/dom"
	"browser/internal/csp"
)

// FormsSandboxHost is implemented by hosts whose document can have the
// sandboxed forms browsing context flag set (HTML "sandboxing flag set";
// the effective set, inherited flags and the CSP sandbox directive
// included). FormsSandboxed reports whether form submission is
// forbidden. Hosts that do not implement it have no such flag.
type FormsSandboxHost interface {
	FormsSandboxed() bool
}

// FormGetSubmitter may be implemented by hosts that navigate GET form
// submissions themselves (not through Host.Navigate / TargetNavigator),
// so that the navigation is known to come from a form (CSP form-action
// also applies to its redirects). rawURL is the action URL with the
// query; target the form's (or submitter's) target attribute.
type FormGetSubmitter interface {
	SubmitFormGet(rawURL, target string)
}

// formsSandboxed reports whether the window's document has the sandboxed
// forms browsing context flag.
func (w *Window) formsSandboxed() bool {
	if w == nil || w.host == nil {
		return false
	}
	h, ok := w.host.(FormsSandboxHost)
	return ok && h.FormsSandboxed()
}

// formsBlockedBySandbox is step 3 of the form submission algorithm: a
// document with the sandboxed forms flag submits nothing (before
// validation, the submit and formdata events and navigation). It logs
// Chromium's message: for user submission and requestSubmit() the
// form's action attribute as written (HTMLFormElement::
// PrepareForSubmission); for submit() the resolved action URL (Chromium
// logs it from ScheduleFormSubmission, after building the entry list,
// with the GET query; here the entry list is not built).
func (w *Window) formsBlockedBySandbox(form *dom.Node, fromMethod bool) bool {
	if !w.formsSandboxed() {
		return false
	}
	action := strings.Trim(form.GetAttr("action"), " \t\n\f\r")
	if fromMethod {
		raw := action
		if raw == "" && form.OwnerDocument != nil {
			raw = form.OwnerDocument.URL
		}
		if u, err := w.baseURL().Parse(raw); err == nil {
			action = u.String()
		}
	}
	w.consoleOut("error", "Blocked form submission to '"+action+
		"' because the form's frame is sandboxed and the 'allow-forms' permission is not set.")
	return true
}

// formsActionAllowed checks a submission's action URL (with the GET
// query) against the CSP form-action directive and reports violations.
func (w *Window) formsActionAllowed(u *url.URL) bool {
	return w.cspAllowsRequest(csp.FormAction, u)
}
