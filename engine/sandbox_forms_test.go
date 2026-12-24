package engine

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Sandboxed forms browsing context flag (iframe sandbox without
// allow-forms, inherited or from a CSP sandbox directive) and CSP
// form-action: blocked submissions send no request (SECURITY_REVIEW WEB-3).

type sfRoute struct {
	body string
	csp  string // Content-Security-Policy header
}

type sfServer struct {
	*httptest.Server
	mu   sync.Mutex
	hits []string // requests to /submitted*
	// redirTo: /redir redirects there (307)
	redirTo string
}

func newSFServer(t *testing.T, routes map[string]sfRoute) *sfServer {
	t.Helper()
	s := &sfServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if strings.HasPrefix(r.URL.Path, "/submitted") {
			b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
			s.mu.Lock()
			s.hits = append(s.hits, r.Method+" "+r.URL.RequestURI()+" "+string(b))
			s.mu.Unlock()
			io.WriteString(w, "submitted")
			return
		}
		if r.URL.Path == "/redir" {
			s.mu.Lock()
			to := s.redirTo
			s.mu.Unlock()
			http.Redirect(w, r, to, http.StatusTemporaryRedirect)
			return
		}
		rt, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if rt.csp != "" {
			w.Header().Set("Content-Security-Policy", rt.csp)
		}
		io.WriteString(w, rt.body)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *sfServer) submitted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.hits...)
}

// waitHit waits up to d for a submission to arrive.
func (s *sfServer) waitHit(d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if len(s.submitted()) > 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// sfHasCSPError reports whether a console error contains every part
// (the URL and directive of a violation; independent of the wording).
func sfHasCSPError(tp *testPage, parts ...string) bool {
	for _, l := range tp.logs.get("error ") {
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(l, p)
		}
		if ok {
			return true
		}
	}
	return false
}

const sfMsg = "' because the form's frame is sandboxed and the 'allow-forms' permission is not set."

// sfBlockedLogs returns the "Blocked form submission" console errors (the
// action part).
func sfBlockedLogs(tp *testPage) []string {
	var out []string
	for _, l := range tp.logs.get("error Blocked form submission to '") {
		out = append(out, strings.TrimSuffix(l, sfMsg))
	}
	return out
}

const sfFrameStyle = `style="border:0;width:300px;height:150px"`

// full-frame submit button / text field (clicked through the iframe's center)
const sfButton = `<button id=b style="display:block;width:300px;height:150px;margin:0">go</button>`
const sfField = `<input id=i name=q value=1 style="display:block;width:300px;height:150px;margin:0;border:0">`

func TestSandboxFormsBlocked(t *testing.T) {
	type act int
	const (
		actNone act = iota // the page submits by itself (script)
		actClick
		actEnter
	)
	cases := []struct {
		name     string
		scripts  bool   // page scripting
		sandbox  string // sandbox attribute of the frame (without allow-forms)
		top      string // top page ("" = a frame of /child with sandbox)
		popup    string // Config.Sandbox.Allow of a sandboxed popup loading /child
		child    string
		childCSP string
		act      act
		action   string // expected action in the console message
	}{
		{name: "noscript-page-click", scripts: false, sandbox: "",
			child: `<body style="margin:0"><form method=post action="/submitted"><input name=a value=1>` + sfButton + `</form>`,
			act:   actClick, action: "/submitted"},
		{name: "noscript-page-enter", scripts: false, sandbox: "",
			child: `<body style="margin:0"><form action="/submitted">` + sfField + `</form>`,
			act:   actEnter, action: "/submitted"},
		{name: "no-allow-scripts-click", scripts: true, sandbox: "",
			child: `<body style="margin:0"><form method=post action="/submitted"><input name=a value=1>` + sfButton + `</form>`,
			act:   actClick, action: "/submitted"},
		{name: "click", scripts: true, sandbox: "allow-scripts",
			child: `<body style="margin:0"><form id=f method=post action="/submitted"><input name=a value=1>` + sfButton + `</form>
<script>f.onsubmit = function(){ console.log('SF_SUBMIT_EVENT') }</script>`,
			act: actClick, action: "/submitted"},
		{name: "enter", scripts: true, sandbox: "allow-scripts",
			child: `<body style="margin:0"><form id=f action="/submitted">` + sfField + `</form>
<script>f.onsubmit = function(){ console.log('SF_SUBMIT_EVENT') }</script>`,
			act: actEnter, action: "/submitted"},
		{name: "submit", scripts: true, sandbox: "allow-scripts",
			child: `<form id=f method=post action="/submitted"><input name=a value=1></form>
<script>f.addEventListener('formdata', function(){ console.log('SF_SUBMIT_EVENT') }); f.submit()</script>`,
			action: "URL/submitted"},
		{name: "requestSubmit", scripts: true, sandbox: "allow-scripts",
			child: `<form id=f action="/submitted"><input name=a value=1 required></form>
<script>f.onsubmit = function(){ console.log('SF_SUBMIT_EVENT') }; f.addEventListener('invalid', function(){ console.log('SF_SUBMIT_EVENT') }, true); f.requestSubmit()</script>`,
			action: "/submitted"},
		{name: "nested", scripts: true,
			top:    `<body style="margin:0"><iframe sandbox="allow-scripts SFTOKEN" src="/mid" ` + sfFrameStyle + `></iframe>`,
			child:  `<form id=f method=post action="/submitted"><input name=a value=1></form><script>f.submit()</script>`,
			action: "URL/submitted"},
		{name: "srcdoc", scripts: true,
			top: `<body style="margin:0"><iframe sandbox="allow-scripts SFTOKEN" ` + sfFrameStyle +
				` srcdoc='<form id=f method=post action="/submitted"><input name=a value=1></form><script>f.submit()</script>'></iframe>`,
			action: "URL/submitted"},
		{name: "popup", scripts: true, popup: "allow-scripts allow-popups",
			child:  `<form id=f method=post action="/submitted"><input name=a value=1></form><script>f.requestSubmit()</script>`,
			action: "/submitted"},
		{name: "csp-sandbox", scripts: true, top: "-", childCSP: "sandbox allow-scripts",
			child:  `<form id=f method=post action="/submitted"><input name=a value=1></form><script>f.requestSubmit()</script>`,
			action: "/submitted"},
	}
	for _, c := range cases {
		for _, allow := range []bool{false, true} {
			name := c.name
			if allow {
				name += "/allow-forms"
			}
			t.Run(name, func(t *testing.T) {
				tok := ""
				if allow {
					tok = "allow-forms"
				}
				routes := map[string]sfRoute{
					"/mid": {body: `<body style="margin:0"><iframe src="/child" ` + sfFrameStyle + `></iframe>`},
				}
				child := sfRoute{body: c.child, csp: c.childCSP}
				if c.childCSP != "" && allow {
					child.csp += " allow-forms"
				}
				routes["/child"] = child
				start := "/"
				switch {
				case c.popup != "" || c.top == "-":
					start = "/child"
				case c.top != "":
					routes["/"] = sfRoute{body: strings.ReplaceAll(c.top, "SFTOKEN", tok)}
				default:
					routes["/"] = sfRoute{body: `<body style="margin:0"><iframe id=fr sandbox="` +
						strings.TrimSpace(c.sandbox+" "+tok) + `" src="/child" ` + sfFrameStyle + `></iframe>`}
				}
				s := newSFServer(t, routes)
				mod := func(cfg *Config) {
					cfg.ScriptingEnabled = c.scripts
					if c.popup != "" {
						cfg.Sandbox = Sandbox{On: true, Allow: strings.TrimSpace(c.popup + " " + tok)}
					}
				}
				var tp *testPage
				if c.scripts {
					tp = newWebPage(t, mod)
				} else {
					tp = newTestPage(t, false, mod)
				}
				tp.load(s.URL + start)
				reSettle(tp)
				switch c.act {
				case actClick:
					tp.click("fr")
				case actEnter:
					tp.click("fr") // focus the field
					reSettle(tp)
					tp.key("Enter", 0)
				}
				if allow {
					if !s.waitHit(3 * time.Second) {
						t.Fatalf("control: allowed submission did not arrive; logs: %v", tp.logs.get(""))
					}
					if l := sfBlockedLogs(tp); len(l) > 0 {
						t.Errorf("allowed submission logged %v", l)
					}
					return
				}
				reSettle(tp)
				time.Sleep(200 * time.Millisecond)
				if h := s.submitted(); len(h) > 0 {
					t.Fatalf("sandbox without allow-forms submitted: %v", h)
				}
				want := strings.Replace(c.action, "URL", s.URL, 1)
				if l := sfBlockedLogs(tp); len(l) != 1 || l[0] != want {
					t.Errorf("console: %v, want one %q; all logs: %v", l, want, tp.logs.get(""))
				}
				if l := tp.logs.get("log SF_SUBMIT_EVENT"); len(l) > 0 {
					t.Errorf("events fired before the sandbox check: %d", len(l))
				}
			})
		}
	}
}

// The probe of the security review (WEB-3), kept as a regression test.
func TestSandboxWithoutAllowFormsReviewProbe(t *testing.T) {
	s := newSFServer(t, map[string]sfRoute{
		"/":      {body: `<body><iframe sandbox="allow-scripts" src="/child"></iframe>`},
		"/child": {body: `<body><form id=f method=post action="/submitted"><input name=probe value=synthetic></form><script>f.submit()</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	if s.waitHit(time.Second) {
		t.Errorf("sandbox without allow-forms submitted: %v", s.submitted())
	}
}

func TestCSPFormAction(t *testing.T) {
	other := newSFServer(t, nil)
	for _, scripts := range []bool{true, false} {
		for _, method := range []string{"get", "post"} {
			name := method
			if !scripts {
				name += "/noscript"
			}
			t.Run(name, func(t *testing.T) {
				page := func(action string) string {
					return `<body style="margin:0"><form method=` + method + ` action="` + action + `"><input name=a value=1>` + sfButton + `</form>`
				}
				s := newSFServer(t, map[string]sfRoute{
					"/other": {body: page(other.URL + "/submitted"), csp: "default-src 'none'; form-action 'self'"},
					"/self":  {body: page("/submitted"), csp: "form-action 'self'"},
					// form-action does not fall back to default-src
					"/nofallback": {body: page(other.URL + "/submitted"), csp: "default-src 'none'"},
				})
				mod := func(cfg *Config) { cfg.ScriptingEnabled = scripts }
				newPage := func() *testPage {
					if scripts {
						return newWebPage(t, mod)
					}
					return newTestPage(t, false, mod)
				}
				// blocked
				tp := newPage()
				tp.load(s.URL + "/other")
				tp.click("b")
				reSettle(tp)
				time.Sleep(200 * time.Millisecond)
				if h := other.submitted(); len(h) > 0 {
					t.Fatalf("form-action 'self' allowed a cross-origin submission: %v", h)
				}
				blocked := other.URL + "/submitted"
				if method == "get" {
					blocked += "?a=1"
				}
				if !sfHasCSPError(tp, "'"+blocked+"'", `form-action 'self'`) {
					t.Errorf("no form-action violation for %s logged: %v", blocked, tp.logs.get(""))
				}
				// allowed
				for _, p := range []string{"/self", "/nofallback"} {
					srv := s
					if p == "/nofallback" {
						srv = other
					}
					tp := newPage()
					tp.load(s.URL + p)
					tp.click("b")
					if !srv.waitHit(3 * time.Second) {
						t.Fatalf("%s: submission did not arrive; logs %v", p, tp.logs.get(""))
					}
					srv.mu.Lock()
					srv.hits = nil
					srv.mu.Unlock()
				}
			})
		}
	}
}

// A javascript: form action is a javascript: navigation: script-src
// applies (checked where javascript: URLs run, not by the form code).
func TestCSPFormJavascriptAction(t *testing.T) {
	for _, policy := range []string{"script-src 'self'", "form-action 'self'"} {
		t.Run(policy, func(t *testing.T) {
			s := newSFServer(t, map[string]sfRoute{
				"/": {csp: policy, body: `<body style="margin:0"><form action="javascript:console.log('SF_JS_RAN')">` + sfButton + `</form>`},
			})
			tp := newWebPage(t)
			tp.load(s.URL + "/")
			tp.click("b")
			reSettle(tp)
			if l := tp.logs.get("log SF_JS_RAN"); len(l) > 0 {
				t.Errorf("javascript: form action ran under %q", policy)
			}
			if !sfHasCSPError(tp, policy) {
				t.Errorf("no CSP violation logged: %v", tp.logs.get(""))
			}
		})
	}
}

// form-action applies to the redirects of a form submission: the
// navigation is cancelled and the violation names the URL the form was
// sent to (Chromium).
func TestCSPFormActionRedirect(t *testing.T) {
	other := newSFServer(t, nil)
	for _, scripts := range []bool{true, false} {
		for _, method := range []string{"get", "post"} {
			name := method
			if !scripts {
				name += "/noscript"
			}
			t.Run(name, func(t *testing.T) {
				s := newSFServer(t, map[string]sfRoute{
					"/page": {csp: "form-action 'self'", body: `<body style="margin:0"><form method=` + method +
						` action="/redir"><input name=a value=1>` + sfButton + `</form>`},
				})
				s.redirTo = other.URL + "/submitted"
				mod := func(cfg *Config) { cfg.ScriptingEnabled = scripts }
				var tp *testPage
				if scripts {
					tp = newWebPage(t, mod)
				} else {
					tp = newTestPage(t, false, mod)
				}
				tp.load(s.URL + "/page")
				tp.click("b")
				reSettle(tp)
				time.Sleep(200 * time.Millisecond)
				tp.idle()
				if u := tp.url(); u != s.URL+"/page" {
					t.Errorf("navigated to %s", u)
				}
				if !sfHasCSPError(tp, "'"+s.URL+"/redir", `form-action 'self'`) {
					t.Errorf("no form-action violation naming /redir: %v", tp.logs.get(""))
				}
				// refused before the redirect was followed (netload
				// CheckRedirect): the other origin never sees the request
				if h := other.submitted(); len(h) != 0 {
					t.Errorf("blocked redirect target was contacted: %v", h)
				}
			})
		}
	}
}
