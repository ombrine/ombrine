package webapi_test

import (
	"net/url"
	"strings"
	"testing"

	"browser/internal/csp"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// formsGateHost adds the sandboxed forms flag, a CSP list and POST
// submission to the test host.
type formsGateHost struct {
	*webapitest.Host
	sandboxed bool
	list      *csp.List
	subs      []webapi.FormSubmission
}

func (h *formsGateHost) FormsSandboxed() bool               { return h.sandboxed }
func (h *formsGateHost) CSPList() *csp.List                 { return h.list }
func (h *formsGateHost) SubmitForm(s webapi.FormSubmission) { h.subs = append(h.subs, s) }

func formsGateEnv(t *testing.T, src string, sandboxed bool, policy string) (*webapitest.Env, *formsGateHost) {
	var gh *formsGateHost
	e := formsEnv(t, src, webapitest.Options{WrapHost: func(h *webapitest.Host) webapi.Host {
		gh = &formsGateHost{Host: h, sandboxed: sandboxed}
		if policy != "" {
			u, _ := url.Parse("http://example.test/")
			gh.list = csp.NewList(csp.ParseHeader(policy, csp.Enforce, csp.SelfOf(u))...)
		}
		return gh
	}})
	return e, gh
}

const formsSandboxMsg = "' because the form's frame is sandboxed and the 'allow-forms' permission is not set."

func TestFormsSandboxedNoSubmission(t *testing.T) {
	src := `<!doctype html>
<form id=g action=" /get "><input id=q name=q value=1 required><input name=r required><button id=gb formaction="/fa">go</button></form>
<form id=p method=post action="/post"><input id=pq name=q value=1></form>
<form id=d method=dialog><button id=db>x</button></form>`
	e, h := formsGateEnv(t, src, true, "")
	e.Run(`var log = []; ['submit', 'formdata', 'invalid'].forEach(function(t){ document.addEventListener(t, function(ev){ log.push(t) }, true) })`)
	e.Run(`g.requestSubmit()`)
	e.Run(`gb.click()`)
	e.Run(`p.submit()`)
	e.Run(`p.requestSubmit()`)
	e.W.ImplicitSubmission(e.W.Document().GetElementByID("pq"))
	e.RunTasks()
	if len(e.Navigations) != 0 || len(h.subs) != 0 {
		t.Fatalf("sandboxed form submitted: %v %v", e.Navigations, h.subs)
	}
	// no validation, no submit or formdata event
	e.Expect(`log.join()`, "")
	errs := e.Errors()
	want := []string{
		"Blocked form submission to '/get" + formsSandboxMsg,
		"Blocked form submission to '/get" + formsSandboxMsg, // the form's action, not formaction
		"Blocked form submission to 'http://example.test/post" + formsSandboxMsg,
		"Blocked form submission to '/post" + formsSandboxMsg,
		"Blocked form submission to '/post" + formsSandboxMsg,
	}
	if strings.Join(errs, "\n") != strings.Join(want, "\n") {
		t.Errorf("console errors:\n%s\nwant:\n%s", strings.Join(errs, "\n"), strings.Join(want, "\n"))
	}
}

func TestFormsNotSandboxedSubmits(t *testing.T) {
	e, h := formsGateEnv(t, `<!doctype html><form id=g action="/get"><input name=q value=1></form>
<form id=p method=post action="/post"><input name=q value=1></form>`, false, "")
	e.Run(`g.submit(); p.submit()`)
	e.RunTasks()
	if len(e.Navigations) != 1 || e.Navigations[0].URL != "http://example.test/get?q=1" || len(h.subs) != 1 {
		t.Fatalf("navigations %v, posts %v", e.Navigations, h.subs)
	}
	formsNoErrors(t, e)
}

func TestFormsCSPFormAction(t *testing.T) {
	src := `<!doctype html>
<form id=g action="http://other.test/get"><input name=q value=1></form>
<form id=p method=post action="http://other.test/post"><input name=q value=1></form>
<form id=s action="/self"><input name=q value=2></form>
<form id=sp method=post action="/selfpost"><input name=q value=2></form>`
	e, h := formsGateEnv(t, src, false, "default-src 'none'; form-action 'self'")
	e.Run(`var ev = []; document.addEventListener('securitypolicyviolation', function(e){ ev.push(e.effectiveDirective + ' ' + e.blockedURI) })`)
	e.Run(`g.submit(); p.submit(); s.submit(); sp.submit()`)
	e.RunTasks()
	if len(e.Navigations) != 1 || e.Navigations[0].URL != "http://example.test/self?q=2" {
		t.Errorf("navigations: %v", e.Navigations)
	}
	if len(h.subs) != 1 || h.subs[0].Action != "http://example.test/selfpost" {
		t.Errorf("posts: %v", h.subs)
	}
	errs := strings.Join(e.Errors(), "\n")
	for _, want := range []string{
		`'http://other.test/get?q=1' `, `'http://other.test/post' `, `"form-action 'self'"`,
	} {
		if !strings.Contains(errs, want) {
			t.Errorf("console lacks %q:\n%s", want, errs)
		}
	}
	e.Expect(`ev.join()`, "form-action http://other.test/get?q=1,form-action http://other.test/post")

	// form-action does not fall back to default-src
	e2, _ := formsGateEnv(t, `<!doctype html><form id=g action="http://other.test/get"></form>`, false, "default-src 'none'")
	e2.Run(`g.submit()`)
	e2.RunTasks()
	if len(e2.Navigations) != 1 {
		t.Errorf("default-src blocked a form submission: %v", e2.Navigations)
	}
}
