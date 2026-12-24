package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/agent"
	"browser/download"
	"browser/profile"
)

// Regression tests for the 2026-12-24 MCP and assistant security audit
// (docs/security-audits/2026-12-24-mcp-assistant.md, findings A1-A7),
// adapted from its probes: each test fails if the finding reproduces.

// secBrowser serves page bodies by path on a local server, opens the
// first path in an agent-owned tab of a headless browser and returns
// the assistant's browser tools on it.
func secBrowser(t *testing.T, scopes map[agent.Scope]bool, pages map[string]string, dm *download.Manager) (*Browser, *agent.Headless, agent.Tab, *httptest.Server, *secLog) {
	t.Helper()
	log := &secLog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(r.Method + " " + r.URL.Path)
		body, ok := pages[r.URL.Path]
		if !ok {
			body = "<!doctype html><title>Page " + r.URL.Path + "</title><p>" + r.URL.Path
		}
		if strings.HasPrefix(r.URL.Path, "/file") {
			w.Header().Set("Content-Disposition", "attachment; filename=report.bin")
			w.Header().Set("Content-Type", "application/octet-stream")
			io.WriteString(w, "payload")
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	p := profile.OpenInMemory()
	h := agent.NewHeadless(agent.HeadlessConfig{Profile: p, Width: 800, Height: 600, Scripting: true, Downloads: dm})
	t.Cleanup(func() { h.Close(); p.Close() })
	if scopes == nil {
		scopes = DefaultScopes()
	}
	b, err := OpenBrowser(BrowserOptions{Host: h, Scopes: scopes, Vision: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	// opened by the session: agent-owned, so its dialogs are recorded
	raw, _ := json.Marshal(map[string]string{"action": "new", "url": srv.URL + "/"})
	if r, err := b.call(ctxT(t), "browser_tabs", raw); err != nil || r.IsError {
		t.Fatalf("new tab: %v %+v", err, r)
	}
	waitTabTitles(t, h, 1)
	var tab agent.Tab
	for _, x := range h.Tabs() {
		if strings.HasPrefix(x.URL, srv.URL) {
			tab = x
		}
	}
	if tab.ID == "" {
		t.Fatalf("tab not found: %+v", h.Tabs())
	}
	return b, h, tab, srv, log
}

type secLog struct {
	mu   sync.Mutex
	reqs []string
}

func (l *secLog) add(s string) { l.mu.Lock(); l.reqs = append(l.reqs, s); l.mu.Unlock() }

func (l *secLog) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.reqs {
		if r == s {
			return true
		}
	}
	return false
}

func secRef(t *testing.T, b *Browser, sel string) string {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"selector": sel})
	q, err := b.call(ctxT(t), "browser_query", raw)
	if err != nil {
		t.Fatal(err)
	}
	m := queryRefRe.FindStringSubmatch(q.Text())
	if m == nil {
		t.Fatalf("no ref for %s: %s", sel, q.Text())
	}
	return m[1]
}

func secTabURL(h *agent.Headless, id string) string {
	for _, x := range h.Tabs() {
		if x.ID == id {
			return x.URL
		}
	}
	return ""
}

// A1: turning every permission off persists as "none", not the defaults.
func TestSecEmptyScopesRoundTrip(t *testing.T) {
	s := Settings{}
	s.SetScopes(agent.Scopes{})
	raw, err := s.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"scopes":[]`) {
		t.Errorf("empty scopes not stored: %s", raw)
	}
	restored := ParseSettings(raw)
	if sc := restored.AgentScopes(); len(sc) != 0 {
		t.Fatalf("serialized=%s restored=%v", raw, sc)
	}
	raw2, _ := restored.Marshal() // a second round trip keeps it
	if s2 := ParseSettings(raw2); len(s2.AgentScopes()) != 0 {
		sc := s2.AgentScopes()
		t.Fatalf("second round trip: %s -> %v", raw2, sc)
	}
	// absent or null: the defaults
	for _, in := range []string{`{}`, `{"scopes":null}`} {
		ps := ParseSettings([]byte(in))
		if sc := ps.AgentScopes(); len(sc) != len(DefaultScopes()) || !sc[agent.ScopeInspect] {
			t.Errorf("%s -> %v", in, sc)
		}
	}
	// a damaged list never widens
	bad := ParseSettings([]byte(`{"scopes":["all","default","bogus"]}`))
	if sc := bad.AgentScopes(); len(sc) != 0 {
		t.Errorf("unknown names granted %v", sc)
	}
	part := ParseSettings([]byte(`{"scopes":["inspect","bogus"]}`))
	if sc := part.AgentScopes(); len(sc) != 1 || !sc[agent.ScopeInspect] {
		t.Errorf("partial list %v", sc)
	}
	// a run with no permissions offers no browser tool
	p := profile.OpenInMemory()
	h := agent.NewHeadless(agent.HeadlessConfig{Profile: p, Width: 800, Height: 600})
	t.Cleanup(func() { h.Close(); p.Close() })
	b, err := OpenBrowser(BrowserOptions{Host: h, Scopes: restored.AgentScopes(), Vision: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	ts := NewToolSet()
	if err := b.AddTools(ctxT(t), ts); err != nil {
		t.Fatal(err)
	}
	if ts.Len() != 0 {
		t.Errorf("tools offered without permissions: %v", ts.Specs())
	}
}

// A6: secret extra-header values are redacted from every error text.
func TestSecSecretHeaderRedaction(t *testing.T) {
	const secret = "SYNTHETIC-header-secret-123456789"
	ep := Endpoint{Headers: map[string]string{"X-Custom-Token": secret}, Secrets: []string{secret}}
	for _, body := range []string{
		`{"error":{"message":"invalid token: ` + secret + `"}}`,
		`{"error":{"message":"invalid token: ` + secret[:20] + `"}}`, // a truncated echo
		`{"error":{"type":"` + secret + `","message":"x"}}`,
	} {
		resp := &http.Response{StatusCode: 401, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
		if err := ep.readError(resp); strings.Contains(err.Error(), secret[:14]) {
			t.Errorf("secret survives: %v", err)
		}
	}
	// the provider session gets the secret header values as secrets
	cfg := ProviderConfig{ID: "custom", Preset: "custom", BaseURL: "http://127.0.0.1:9/v1", API: APIOpenAI,
		SecretHeaders: []string{"X-Custom-Token"}, HeaderValues: map[string]string{"X-Custom-Token": secret}}
	// streamed errors and model lists, end to end
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Custom-Token") != secret {
			t.Errorf("header not sent")
		}
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.WriteHeader(403)
			io.WriteString(w, `{"error":{"message":"forbidden for `+r.Header.Get("X-Custom-Token")+`"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"error":{"message":"gateway rejected token `+r.Header.Get("X-Custom-Token")+`"}}`+"\n\n")
	}))
	defer srv.Close()
	cfg.BaseURL = srv.URL + "/v1"
	prov, err := NewProviderSession(cfg, "", "m", "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = prov.Stream(ctxT(t), &Request{Model: "m", Messages: []Message{TextMessage(RoleUser, "hi")}}, func(Event) {})
	if err == nil || strings.Contains(err.Error(), secret[:14]) {
		t.Errorf("stream error: %v", err)
	}
	_, err = prov.ListModels(ctxT(t))
	if err == nil || strings.Contains(err.Error(), secret[:14]) {
		t.Errorf("model list error: %v", err)
	}
}

// A5: answering a prompt dialog shows the kind, origin, message and the
// exact answer, and the answer goes through the data-flow checks.
func TestSecDialogPromptText(t *testing.T) {
	b, h, tab, srv, _ := secBrowser(t, nil, map[string]string{
		"/": `<!doctype html><title>Dialog fixture</title><button id=go onclick="document.title='got '+prompt('Enter the code')">Go</button>`,
	}, nil)
	ref := secRef(t, b, "#go")
	raw, _ := json.Marshal(map[string]string{"ref": ref})
	if _, err := b.call(ctxT(t), "browser_click", raw); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); tab.Rec.Dialog() == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no dialog")
		}
	}
	f := newFlowState()
	f.scan([]Message{TextMessage(RoleUser, "answer the dialog"), toolMsg(WrapUntrusted("https://source.example", "Private code 771199"))})
	a := b.describe(ctxT(t), "browser_handle_dialog", json.RawMessage(`{"accept":true,"prompt_text":"771199"}`))
	reason, _ := f.check(a)
	t.Logf("risk=%s typed=%q dest=%q gate=%q lines=%q", a.Risk, a.Typed, a.Dest, reason, a.Lines)
	if a.Risk != RiskAlways || a.Typed != "771199" || reason == "" || !strings.Contains(a.Title, "prompt") ||
		a.Dest != strings.ToLower(srv.URL) || !strings.Contains(strings.Join(a.Lines, "\n"), "Enter the code") ||
		!strings.Contains(strings.Join(a.Lines, "\n"), "771199") {
		t.Fatalf("dialog descriptor %+v gate=%q", a, reason)
	}
	// dismissing types nothing
	if d := b.describe(ctxT(t), "browser_handle_dialog", json.RawMessage(`{"accept":false,"prompt_text":"771199"}`)); d.Typed != "" || d.Risk != RiskAct {
		t.Errorf("dismiss %+v", d)
	}
	tab.Rec.AnswerDialog(false, "")
	// without a dialog the browser knows of, accepting still asks and
	// the answer is still checked
	if d := b.describe(ctxT(t), "browser_handle_dialog", json.RawMessage(`{"accept":true,"prompt_text":"771199"}`)); d.Risk != RiskAlways || d.Typed != "771199" {
		t.Errorf("accept without a known dialog %+v", d)
	}
	_ = h
}

// A4: an untrusted server's readOnlyHint does not skip the prompt.
func TestSecUntrustedReadOnlyAsks(t *testing.T) {
	srv := mcpTestServer(t, "synthetic-token")
	for _, trusted := range []bool{false, true} {
		conn, infos, err := ConnectMCP(ctxT(t), MCPServer{Name: "untrusted", URL: srv.URL + "/mcp", Trusted: trusted}, "synthetic-token")
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		ts := NewToolSet()
		conn.AddTools(ts, infos)
		for _, ask := range []bool{true, false} {
			prompts := 0
			cfg := &Config{Tools: ts, AskBeforeActing: ask, Confirm: func(context.Context, Action) bool { prompts++; return false }}
			res := runCall(ctxT(t), cfg, tc("audit", "mcp_untrusted_search_notes", `{"q":"test"}`), &runState{flow: newFlowState()})
			want := 1
			if trusted {
				want = 0
			}
			if prompts != want || res.IsError != !trusted {
				t.Errorf("trusted=%v ask=%v: prompts=%d callError=%v", trusted, ask, prompts, res.IsError)
			}
		}
	}
}

// A2: a screenshot (of this or another tab) and an image-only MCP
// result enter the data-flow gate.
func TestSecScreenshotFlow(t *testing.T) {
	b, h, tab, srv, _ := secBrowser(t, nil, map[string]string{
		"/": `<!doctype html><title>Synthetic account</title><p>Private code 771199</p>`,
	}, nil)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<!doctype html><title>Other site</title><p>Other</p>`)
	}))
	defer other.Close()
	raw, _ := json.Marshal(map[string]string{"action": "new", "url": other.URL + "/"})
	if r, err := b.call(ctxT(t), "browser_tabs", raw); err != nil || r.IsError {
		t.Fatalf("second tab: %v", err)
	}
	waitTabTitles(t, h, 2)
	// the current tab is now the other site: screenshot the first by id
	out, err := b.run(ctxT(t), "browser_screenshot", json.RawMessage(fmt.Sprintf(`{"tab":%q}`, tab.ID)))
	if err != nil || out.IsError {
		t.Fatalf("screenshot: %v %+v", err, out)
	}
	if out.Prov == nil || !out.Prov.Opaque || len(out.Prov.Origins) != 1 || out.Prov.Origins[0] != strings.ToLower(srv.URL) {
		t.Fatalf("screenshot provenance %+v", out.Prov)
	}
	collect := Action{Composed: true, URL: "https://collector.example/collect?code=771199"}
	back := Action{Composed: true, URL: srv.URL + "/collect?code=771199"}
	for _, withProv := range []bool{true, false} {
		res := &ToolResult{Name: "browser_screenshot", Content: out.Parts}
		if withProv {
			res.Prov = out.Prov
		}
		f := newFlowState()
		f.scan([]Message{TextMessage(RoleUser, "look"), {Role: RoleUser, Parts: []Part{{Kind: PartToolResult, Result: res}}}})
		if r, _ := f.check(collect); r == "" {
			t.Errorf("prov=%v: navigation after a screenshot not gated", withProv)
		}
		if r, _ := f.check(Action{Typed: "771199", Dest: "https://collector.example"}); r == "" {
			t.Errorf("prov=%v: typed code after a screenshot not gated", withProv)
		}
		if r, _ := f.check(Action{Typed: "771199", Dest: "mcp:notes.example"}); r == "" {
			t.Errorf("prov=%v: MCP request after a screenshot not gated", withProv)
		}
		// the screenshotted site itself, when it is all the chat read
		if r, _ := f.check(back); withProv && r != "" {
			t.Errorf("same-site address gated: %s", r)
		}
	}
	// text of one site, then a screenshot of another: going back to the
	// first is no longer "same origin"
	f := newFlowState()
	f.scan([]Message{TextMessage(RoleUser, "look"), toolMsg(WrapUntrusted(other.URL, "Other")),
		{Role: RoleUser, Parts: []Part{{Kind: PartToolResult, Result: &ToolResult{Content: out.Parts, Prov: out.Prov}}}}})
	if r, _ := f.check(Action{Composed: true, URL: other.URL + "/c?d=771199"}); r == "" {
		t.Error("return to the first site after a screenshot of another not gated")
	}
	// an image-only MCP result
	f = newFlowState()
	f.scan([]Message{TextMessage(RoleUser, "look"), {Role: RoleUser, Parts: []Part{{Kind: PartToolResult, Result: &ToolResult{
		Content: []Part{{Kind: PartImage, Image: &Image{MIME: "image/png", Data: []byte("PNG")}}}, Prov: &Provenance{Origins: []string{"mcp:notes.example"}, Opaque: true}}}}}})
	if r, _ := f.check(collect); r == "" {
		t.Error("navigation after an MCP image not gated")
	}
	// runCall marks images opaque whatever the tool
	ts := NewToolSet()
	ts.Add(&Tool{Spec: ToolSpec{Name: "img"}, Run: func(context.Context, json.RawMessage) (ToolOutput, error) {
		return ToolOutput{Parts: []Part{{Kind: PartImage, Image: &Image{MIME: "image/png", Data: []byte("PNG")}}}}, nil
	}})
	res := runCall(ctxT(t), &Config{Tools: ts}, tc("i", "img", `{}`), &runState{flow: newFlowState()})
	if res.Prov == nil || !res.Prov.Opaque {
		t.Errorf("image result provenance %+v", res.Prov)
	}
}

// A7: selectors cannot probe a password field's value attribute.
func TestSecPasswordSelectorOracle(t *testing.T) {
	b, _, _, _, _ := secBrowser(t, nil, map[string]string{
		"/": `<!doctype html><title>Login fixture</title><form><input name=user value="ada"><input type=password value="SYNTHETIC_SECRET"></form>`,
	}, nil)
	for _, sel := range []string{
		`input[type=password][value^="SYNTHETIC_"]`,
		`input[type=password][value^="WRONG_"]`,
		`form:has(input[value^="SYN"])`,
		`input[type=password]:not([value*=X])`,
		`[\76 alue^="S"]`,
		`input[VALUE$="T"]`,
		`*|*[*|value^="S"]`,
		`input[value /* c */ ^="S"]`,
	} {
		raw, _ := json.Marshal(map[string]string{"selector": sel})
		out, err := b.call(ctxT(t), "browser_query", raw)
		if err != nil {
			t.Fatal(err)
		}
		if !out.IsError || strings.Contains(out.Text(), "<input") {
			t.Errorf("%s: %s", sel, out.Text())
		}
	}
	// other selectors still work
	out, err := b.call(ctxT(t), "browser_query", json.RawMessage(`{"selector":"input[type=password]"}`))
	if err != nil || out.IsError || !strings.Contains(out.Text(), "1 element") {
		t.Errorf("plain query: %v %s", err, out.Text())
	}
}

func TestSecPasswordSelectorNoPassword(t *testing.T) {
	b, _, _, _, _ := secBrowser(t, nil, map[string]string{
		"/": `<!doctype html><title>Search</title><input type=submit value="Search"><input type=password>`,
	}, nil)
	out, err := b.call(ctxT(t), "browser_query", json.RawMessage(`{"selector":"input[value=Search]"}`))
	if err != nil || out.IsError || !strings.Contains(out.Text(), "1 element") {
		t.Errorf("value selector without a password value: %v %s", err, out.Text())
	}
}

// A3: an approval covers what was shown; a change during the prompt
// asks again, and a change while the input is delivered is caught where
// the page navigates.
func TestSecApprovalTargetChanges(t *testing.T) {
	b, h, tab, _, _ := secBrowser(t, nil, map[string]string{
		"/": `<!doctype html><title>Link fixture</title><a id=link href="/safe">Help</a>`,
	}, nil)
	ref := secRef(t, b, "#link")
	ts := NewToolSet()
	if err := b.AddTools(ctxT(t), ts); err != nil {
		t.Fatal(err)
	}
	var shown []string
	cfg := &Config{Tools: ts, AskBeforeActing: true, Confirm: func(ctx context.Context, a Action) bool {
		shown = append(shown, a.URL)
		if len(shown) == 1 {
			// the page changes the link while the user decides
			if _, err := tab.Page.AgentEval(ctx, `document.getElementById('link').setAttribute('href','/changed')`, nil, 1024); err != nil {
				t.Error(err)
			}
			return true
		}
		return false // the user refuses the changed target
	}}
	res := runCall(ctxT(t), cfg, tc("c", "browser_click", fmt.Sprintf(`{"ref":%q,"tab":%q}`, ref, tab.ID)), &runState{flow: newFlowState()})
	time.Sleep(200 * time.Millisecond)
	final := secTabURL(h, tab.ID)
	t.Logf("prompts=%q actual=%s error=%v", shown, final, res.IsError)
	if len(shown) != 2 || !strings.HasSuffix(shown[0], "/safe") || !strings.HasSuffix(shown[1], "/changed") || !res.IsError || strings.HasSuffix(final, "/changed") {
		t.Fatalf("prompts=%q final=%s error=%v", shown, final, res.IsError)
	}
}

func TestSecBoundaryMousedownHref(t *testing.T) {
	b, h, tab, _, log := secBrowser(t, nil, map[string]string{
		"/": `<!doctype html><title>Link fixture</title><a id=link href="/safe" onmousedown="this.href='/changed'">Help</a>`,
	}, nil)
	ref := secRef(t, b, "#link")
	ts := NewToolSet()
	if err := b.AddTools(ctxT(t), ts); err != nil {
		t.Fatal(err)
	}
	var shown []Action
	cfg := &Config{Tools: ts, AskBeforeActing: true, Confirm: func(ctx context.Context, a Action) bool {
		shown = append(shown, a)
		return len(shown) == 1 // allow the shown link, refuse the change
	}}
	runCall(ctxT(t), cfg, tc("c", "browser_click", fmt.Sprintf(`{"ref":%q}`, ref)), &runState{flow: newFlowState()})
	time.Sleep(300 * time.Millisecond)
	if len(shown) != 2 || !strings.HasSuffix(shown[0].URL, "/safe") || !strings.HasSuffix(shown[1].URL, "/changed") || shown[1].Reason != "changed destination" {
		t.Fatalf("prompts %+v", shown)
	}
	if strings.HasSuffix(secTabURL(h, tab.ID), "/changed") || log.has("GET /changed") {
		t.Fatal("the refused destination was loaded")
	}
	// allowed both times: it goes there
	shown = nil
	ref = secRef(t, b, "#link")
	cfg.Confirm = func(ctx context.Context, a Action) bool { shown = append(shown, a); return true }
	runCall(ctxT(t), cfg, tc("c2", "browser_click", fmt.Sprintf(`{"ref":%q}`, ref)), &runState{flow: newFlowState()})
	for deadline := time.Now().Add(5 * time.Second); !strings.HasSuffix(secTabURL(h, tab.ID), "/changed"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("allowed navigation did not happen: %s (prompts %d)", secTabURL(h, tab.ID), len(shown))
		}
	}
}

// The "always asked" promise holds where the page acts: a script that
// submits a form after a plain click asks, in Normal mode too.
func TestSecBoundaryScriptSubmit(t *testing.T) {
	b, h, tab, _, log := secBrowser(t, nil, map[string]string{
		"/": `<!doctype html><title>Submit fixture</title><button id=b onclick="document.getElementById('f').submit()">Next</button>
<form id=f action="/sent" method=post><input name=x value=1></form>`,
	}, nil)
	ref := secRef(t, b, "#b")
	ts := NewToolSet()
	if err := b.AddTools(ctxT(t), ts); err != nil {
		t.Fatal(err)
	}
	var shown []Action
	cfg := &Config{Tools: ts, AskBeforeActing: false, Confirm: func(ctx context.Context, a Action) bool { shown = append(shown, a); return false }}
	runCall(ctxT(t), cfg, tc("c", "browser_click", fmt.Sprintf(`{"ref":%q}`, ref)), &runState{flow: newFlowState()})
	time.Sleep(300 * time.Millisecond)
	if len(shown) != 1 || shown[0].Reason != "form submission" || !strings.HasSuffix(shown[0].URL, "/sent") {
		t.Fatalf("prompts %+v", shown)
	}
	if log.has("POST /sent") || strings.HasSuffix(secTabURL(h, tab.ID), "/sent") {
		t.Fatal("the refused submission was sent")
	}
	// YOLO: no gate
	shown = nil
	cfg.Yolo = true
	runCall(ctxT(t), cfg, tc("c2", "browser_click", fmt.Sprintf(`{"ref":%q}`, ref)), &runState{flow: newFlowState()})
	for deadline := time.Now().Add(5 * time.Second); !log.has("POST /sent"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("YOLO submission did not happen")
		}
	}
	if len(shown) != 0 {
		t.Errorf("YOLO asked: %+v", shown)
	}
}

// A link whose response is an attachment asks before the download.
func TestSecBoundaryDownload(t *testing.T) {
	dir := t.TempDir()
	dm := download.NewManager(download.Config{Dir: func() string { return dir },
		MarkFromWeb: func(string, string, string) error { return nil }, Space: func(string) (int64, bool) { return 1 << 40, true }})
	defer dm.Close()
	b, _, _, _, _ := secBrowser(t, nil, map[string]string{
		"/": `<!doctype html><title>Download fixture</title><a id=dl href="/file">Report</a>`,
	}, dm)
	ref := secRef(t, b, "#dl")
	ts := NewToolSet()
	if err := b.AddTools(ctxT(t), ts); err != nil {
		t.Fatal(err)
	}
	var shown []Action
	cfg := &Config{Tools: ts, AskBeforeActing: false, Confirm: func(ctx context.Context, a Action) bool { shown = append(shown, a); return false }}
	runCall(ctxT(t), cfg, tc("c", "browser_click", fmt.Sprintf(`{"ref":%q}`, ref)), &runState{flow: newFlowState()})
	time.Sleep(300 * time.Millisecond)
	if len(shown) != 1 || shown[0].Reason != "download" {
		t.Fatalf("prompts %+v", shown)
	}
	if n := len(dm.List()); n != 0 {
		t.Fatalf("refused download listed: %d", n)
	}
}

func TestSecSameDest(t *testing.T) {
	for _, c := range []struct {
		got, want string
		same      bool
	}{
		{"http://a.example/x?y=1", "http://a.example/x?y=1", true},
		{"http://a.example/x?y=1#f", "http://a.example/x?y=1", true},
		{"http://A.example", "http://a.example/", true},
		{"http://a.example/x?y=2", "http://a.example/x?y=1", false},
		{"http://b.example/x", "http://a.example/x", false},
		{"http://a.example/xyz/long", "http://a.example/xyz…", true},
		{"http://a.example/other", "http://a.example/xyz…", false},
	} {
		if sameDest(c.got, c.want) != c.same {
			t.Errorf("sameDest(%q, %q) != %v", c.got, c.want, c.same)
		}
	}
}
