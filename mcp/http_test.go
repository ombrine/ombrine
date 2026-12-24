package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testToken = "secret-token"

func startHTTP(t testing.TB, s *Server, o HTTPOptions) (string, *HTTPHandler) {
	if o.Token == "" {
		o.Token = testToken
	}
	h := s.NewHTTPHandler(o)
	ts := httptest.NewServer(h)
	t.Cleanup(func() {
		h.CloseAll()
		ts.Close()
	})
	return ts.URL + "/mcp", h
}

func httpClient(url, label string) *Client {
	return NewHTTPClient(url, testToken, Implementation{Name: label, Version: "1"})
}

type rawResp struct {
	status int
	header http.Header
	body   []byte
	msg    rawMsg
}

// post sends a raw POST with default modern headers; hdr overrides them
// (an empty value deletes the header). host overrides the Host header.
func post(t testing.TB, url, body string, hdr map[string]string) *rawResp {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Mcp-Protocol-Version", LatestVersion)
	var m struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if json.Unmarshal([]byte(body), &m) == nil && m.Method != "" {
		req.Header.Set("Mcp-Method", m.Method)
		if n, ok := m.Params["name"].(string); ok {
			req.Header.Set("Mcp-Name", encodeHeaderValue(n))
		} else if u, ok := m.Params["uri"].(string); ok {
			req.Header.Set("Mcp-Name", encodeHeaderValue(u))
		}
	}
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	return do(t, req)
}

func do(t testing.TB, req *http.Request) *rawResp {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	r := &rawResp{status: resp.StatusCode, header: resp.Header, body: b}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		_ = json.Unmarshal(b, &r.msg)
	}
	return r
}

func (r *rawResp) check(t testing.TB, name string, status, code int) {
	t.Helper()
	if r.status != status {
		t.Errorf("%s: HTTP %d, want %d (body %s)", name, r.status, status, r.body)
		return
	}
	if code != 0 && (r.msg.Error == nil || r.msg.Error.Code != code) {
		t.Errorf("%s: body %s, want error %d", name, r.body, code)
	}
}

func req(method, params string) string {
	if params != "" {
		params = "," + params
	}
	return `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":{` + modernMeta + params + `}}`
}

func TestHTTPModernFlow(t *testing.T) {
	f := newFixture(t, Options{})
	url, _ := startHTTP(t, f.srv, HTTPOptions{})
	c := httpClient(url, "flow")
	ctx := ctxT(t)
	d, err := c.Discover(ctx)
	if err != nil || d.ResultType != "complete" || d.ServerInfo.Name != "test-server" {
		t.Fatalf("discover: %+v %v", d, err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil || len(tools) != 10 {
		t.Fatalf("tools: %d %v", len(tools), err)
	}
	r, err := c.CallTool(ctx, "echo", map[string]string{"text": "over http"}, nil)
	if err != nil || r.Text() != "over http" {
		t.Fatalf("echo: %+v %v", r, err)
	}
	r, err = c.CallTool(ctx, "fail", nil, nil)
	if err != nil || !r.IsError {
		t.Fatalf("fail: %+v %v", r, err)
	}
	r, err = c.CallTool(ctx, "écho ü", nil, nil) // Mcp-Name in the base64 sentinel form
	if err != nil || r.Text() != "unicode" {
		t.Fatalf("unicode tool: %+v %v", r, err)
	}
	_, err = c.CallTool(ctx, "nope", nil, nil)
	if re := wantRPCError(t, err, CodeInvalidParams); re.HTTPStatus != 200 {
		t.Errorf("unknown tool HTTP status %d", re.HTTPStatus)
	}
	rc, err := c.ReadResource(ctx, "test://blob")
	if err != nil || len(rc) != 1 || len(rc[0].Blob) != 4 {
		t.Fatalf("blob: %+v %v", rc, err)
	}
	// Responses are plain JSON without a progressToken.
	resp := post(t, url, req("tools/list", ""), nil)
	if resp.status != 200 || resp.header.Get("Content-Type") != "application/json" || resp.msg.Result["resultType"] != "complete" {
		t.Errorf("tools/list raw: %d %v %s", resp.status, resp.header, resp.body)
	}
	if resp.header.Get("Access-Control-Allow-Origin") != "" || resp.header.Get("Mcp-Session-Id") != "" {
		t.Errorf("unexpected headers %v", resp.header)
	}
}

func TestHTTPSecurity(t *testing.T) {
	f := newFixture(t, Options{})
	url, _ := startHTTP(t, f.srv, HTTPOptions{MaxBodyBytes: 2048})
	host := strings.TrimSuffix(strings.TrimPrefix(url, "http://"), "/mcp")
	port := host[strings.LastIndex(host, ":")+1:]
	body := req("tools/list", "")

	r := post(t, url, body, map[string]string{"Authorization": ""})
	r.check(t, "no token", 401, CodeUnauthorized)
	if !strings.HasPrefix(r.header.Get("WWW-Authenticate"), "Bearer") {
		t.Errorf("WWW-Authenticate = %q", r.header.Get("WWW-Authenticate"))
	}
	post(t, url, body, map[string]string{"Authorization": "Bearer wrong"}).check(t, "bad token", 401, CodeUnauthorized)
	post(t, url, body, map[string]string{"Authorization": "Basic " + testToken}).check(t, "basic auth", 401, CodeUnauthorized)
	post(t, url, body, map[string]string{"Authorization": "bearer " + testToken}).check(t, "lowercase scheme", 200, 0)
	post(t, url, body, map[string]string{"Origin": "http://evil.example"}).check(t, "origin", 403, CodeForbidden)
	post(t, url, body, map[string]string{"Origin": "null"}).check(t, "null origin", 403, CodeForbidden)
	post(t, url, body, map[string]string{"Host": "evil.example:" + port}).check(t, "rebinding host", 403, CodeForbidden)
	post(t, url, body, map[string]string{"Host": "127.0.0.1:1"}).check(t, "wrong port", 403, CodeForbidden)
	post(t, url, body, map[string]string{"Host": "127.0.0.1"}).check(t, "no port", 403, CodeForbidden)
	post(t, url, body, map[string]string{"Host": "localhost:" + port}).check(t, "localhost", 200, 0)
	post(t, url, body, map[string]string{"Host": "[::1]:" + port}).check(t, "ipv6 loopback", 200, 0)
	post(t, url, body, map[string]string{"Content-Type": "text/plain"}).check(t, "content type", 415, 0)
	post(t, url, body, map[string]string{"Content-Type": ""}).check(t, "no content type", 415, 0)
	post(t, url, body, map[string]string{"Content-Type": "application/json; charset=utf-8"}).check(t, "charset", 200, 0)
	post(t, url, body, map[string]string{"Accept": "text/html"}).check(t, "accept", 406, 0)
	post(t, url, body, map[string]string{"Accept": "application/json;q=0, text/html"}).check(t, "accept q=0", 406, 0)
	post(t, url, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"x":"`+strings.Repeat("a", 4000)+`"}}`, nil).check(t, "too large", 413, 0)
	post(t, strings.TrimSuffix(url, "/mcp")+"/other", body, nil).check(t, "path", 404, 0)

	for _, m := range []string{http.MethodGet, http.MethodDelete, http.MethodPut} {
		rq, _ := http.NewRequest(m, url, nil)
		rq.Header.Set("Authorization", "Bearer "+testToken)
		rq.Header.Set("Accept", "text/event-stream")
		do(t, rq).check(t, m, 405, 0)
	}

	// Allowed origins.
	url2, _ := startHTTP(t, f.srv, HTTPOptions{AllowedOrigins: []string{"http://ok.example"}})
	post(t, url2, body, map[string]string{"Origin": "http://ok.example"}).check(t, "allowed origin", 200, 0)
	post(t, url2, body, map[string]string{"Origin": "http://evil.example"}).check(t, "other origin", 403, CodeForbidden)

	// No token configured: everything is refused.
	h := f.srv.NewHTTPHandler(HTTPOptions{})
	rec := httptest.NewRecorder()
	hr := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9/mcp", strings.NewReader(body))
	hr.Header.Set("Authorization", "Bearer ")
	h.ServeHTTP(rec, hr)
	if rec.Code != 401 {
		t.Errorf("empty token config: HTTP %d", rec.Code)
	}
}

func TestHTTPHeaders(t *testing.T) {
	f := newFixture(t, Options{})
	url, _ := startHTTP(t, f.srv, HTTPOptions{})
	call := req("tools/call", `"name":"echo","arguments":{"text":"a"}`)

	post(t, url, call, nil).check(t, "valid", 200, 0)
	post(t, url, call, map[string]string{"Mcp-Protocol-Version": ""}).check(t, "no version header", 400, CodeHeaderMismatch)
	r := post(t, url, call, map[string]string{"Mcp-Protocol-Version": "1900-01-01"})
	r.check(t, "unsupported version header", 400, CodeUnsupportedProtocolVersion)
	if r.msg.Error != nil && r.msg.Error.Data["requested"] != "1900-01-01" {
		t.Errorf("data = %v", r.msg.Error.Data)
	}
	post(t, url, call, map[string]string{"Mcp-Protocol-Version": "2025-11-25"}).check(t, "header != _meta version", 400, CodeHeaderMismatch)
	post(t, url, call, map[string]string{"Mcp-Method": ""}).check(t, "no method header", 400, CodeHeaderMismatch)
	post(t, url, call, map[string]string{"Mcp-Method": "tools/list"}).check(t, "method mismatch", 400, CodeHeaderMismatch)
	post(t, url, call, map[string]string{"Mcp-Name": ""}).check(t, "no name header", 400, CodeHeaderMismatch)
	post(t, url, call, map[string]string{"Mcp-Name": "fail"}).check(t, "name mismatch", 400, CodeHeaderMismatch)
	post(t, url, call, map[string]string{"Mcp-Name": "=?base64?ZWNobw==?="}).check(t, "base64 name", 200, 0)
	post(t, url, call, map[string]string{"Mcp-Name": "=?base64?ZmFpbA==?="}).check(t, "base64 mismatch", 400, CodeHeaderMismatch)
	post(t, url, call, map[string]string{"Mcp-Name": "=?base64?!!!?="}).check(t, "bad base64", 400, CodeHeaderMismatch)
	post(t, url, req("tools/call", `"name":"écho ü"`), map[string]string{"Mcp-Name": "écho ü"}).check(t, "raw non-ASCII name", 400, CodeHeaderMismatch)
	post(t, url, req("resources/read", `"uri":"test://hello"`), map[string]string{"Mcp-Name": "test://other"}).check(t, "uri mismatch", 400, CodeHeaderMismatch)
	post(t, url, req("resources/read", `"uri":"test://hello"`), nil).check(t, "uri ok", 200, 0)
	post(t, url, req("resources/read", `"uri":"test://missing"`), nil).check(t, "resource not found", 200, CodeInvalidParams)

	post(t, url, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`, nil).check(t, "missing _meta", 400, CodeInvalidParams)
	post(t, url, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`, nil).check(t, "missing caps", 400, CodeInvalidParams)
	post(t, url, req("prompts/list", ""), nil).check(t, "unknown method", 404, CodeMethodNotFound)
	post(t, url, req("ping", ""), nil).check(t, "modern ping", 404, CodeMethodNotFound)
	post(t, url, `{"jsonrpc":"2.0","method":"notifications/whatever"}`, nil).check(t, "notification", 202, 0)
	post(t, url, `[`+req("tools/list", "")+`]`, nil).check(t, "batch", 400, CodeInvalidRequest)
	post(t, url, `{"jsonrpc":"2.0",`, nil).check(t, "parse error", 400, CodeParseError)
	post(t, url, `{"jsonrpc":"2.0","id":null,"method":"tools/list"}`, nil).check(t, "null id", 400, CodeInvalidRequest)
	post(t, url, `{"jsonrpc":"2.0","id":5,"result":{}}`, nil).check(t, "client response", 400, CodeInvalidRequest)
	post(t, url, req("tools/call", `"name":"echo","arguments":"x"`), nil).check(t, "invalid params", 200, CodeInvalidParams)
}

func TestHTTPLegacy(t *testing.T) {
	f := newFixture(t, Options{})
	var approvals atomic.Int32
	url, h := startHTTP(t, f.srv, HTTPOptions{Approve: func(ctx context.Context, ci ClientInfo) (*Session, error) {
		approvals.Add(1)
		if !ci.Legacy || ci.Version != "2025-11-25" || ci.Client.Name != "legacy" {
			t.Errorf("client info %+v", ci)
		}
		return NewSession("http", ci.Client.Name), nil
	}})
	c := httpClient(url, "legacy")
	c.SetLegacy("2025-11-25")
	ctx := ctxT(t)
	tools, err := c.ListTools(ctx)
	if err != nil || len(tools) != 10 {
		t.Fatalf("legacy tools: %v", err)
	}
	sid := c.SessionID()
	if len(sid) != 32 {
		t.Fatalf("session id %q", sid)
	}
	if r, err := c.CallTool(ctx, "echo", map[string]string{"text": "x"}, nil); err != nil || r.Text() != "x" {
		t.Fatalf("legacy call: %+v %v", r, err)
	}
	if err := c.Call(ctx, "ping", nil, nil); err != nil {
		t.Fatalf("ping: %v", err)
	}
	_, err = c.CallTool(ctx, "nope", nil, nil)
	if re := wantRPCError(t, err, CodeInvalidParams); re.HTTPStatus != 200 {
		t.Errorf("legacy error status %d", re.HTTPStatus)
	}
	if approvals.Load() != 1 || len(h.Sessions()) != 1 {
		t.Errorf("approvals %d sessions %d", approvals.Load(), len(h.Sessions()))
	}
	sess := h.Sessions()[0]
	// Legacy notifications are accepted.
	legacyHdr := map[string]string{"Mcp-Session-Id": sid, "Mcp-Protocol-Version": "2025-11-25"}
	post(t, url, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, legacyHdr).check(t, "initialized", 202, 0)
	post(t, url, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`, legacyHdr).check(t, "legacy raw", 200, 0)
	// GET is not offered, even to legacy clients.
	rq, _ := http.NewRequest(http.MethodGet, url, nil)
	rq.Header.Set("Authorization", "Bearer "+testToken)
	rq.Header.Set("Mcp-Session-Id", sid)
	do(t, rq).check(t, "legacy GET", 405, 0)

	if err := c.Close(); err != nil {
		t.Fatalf("close (DELETE): %v", err)
	}
	select {
	case <-sess.Done():
	case <-time.After(testTimeout):
		t.Fatal("session not ended by DELETE")
	}
	post(t, url, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`, legacyHdr).check(t, "ended session", 404, CodeSessionNotFound)
	rq, _ = http.NewRequest(http.MethodDelete, url, nil)
	rq.Header.Set("Authorization", "Bearer "+testToken)
	rq.Header.Set("Mcp-Session-Id", sid)
	do(t, rq).check(t, "DELETE again", 404, 0)
	// Without a session header a legacy client gets the modern 400.
	post(t, url, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`, map[string]string{"Mcp-Protocol-Version": "2025-11-25"}).check(t, "no session", 400, CodeInvalidParams)
}

func TestHTTPLegacyCancel(t *testing.T) {
	f := newFixture(t, Options{})
	url, _ := startHTTP(t, f.srv, HTTPOptions{})
	init := post(t, url, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"old","version":"1"}}}`, map[string]string{"Mcp-Protocol-Version": "", "Mcp-Method": ""})
	init.check(t, "initialize", 200, 0)
	sid := init.header.Get("Mcp-Session-Id")
	if init.msg.Result["protocolVersion"] != "2025-03-26" || sid == "" {
		t.Fatalf("initialize: %s %v", init.body, init.header)
	}
	hdr := map[string]string{"Mcp-Session-Id": sid, "Mcp-Protocol-Version": "", "Mcp-Method": ""}
	done := make(chan *rawResp, 1)
	go func() {
		done <- post(t, url, `{"jsonrpc":"2.0","id":"c1","method":"tools/call","params":{"name":"block"}}`, hdr)
	}()
	recvName(t, f.started, "block")
	post(t, url, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"c1"}}`, hdr).check(t, "cancel", 202, 0)
	recvName(t, f.cancelled, "block")
	if r := <-done; r.status != http.StatusNoContent {
		t.Errorf("cancelled request: HTTP %d %s", r.status, r.body)
	}
}

func TestHTTPApproval(t *testing.T) {
	f := newFixture(t, Options{})
	var mu sync.Mutex
	counts := map[string]int{}
	gate := make(chan struct{})
	url, h := startHTTP(t, f.srv, HTTPOptions{Approve: func(ctx context.Context, ci ClientInfo) (*Session, error) {
		mu.Lock()
		counts[ci.Client.Name]++
		mu.Unlock()
		switch ci.Client.Name {
		case "deny":
			return nil, errors.New("user said no")
		case "slow":
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return NewSession("http", ci.Client.Name), nil
	}})
	ctx := ctxT(t)
	a := httpClient(url, "a")
	if _, err := a.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	if counts["a"] != 0 {
		t.Errorf("discover asked for approval")
	}
	for i := 0; i < 3; i++ {
		if _, err := a.ListTools(ctx); err != nil {
			t.Fatal(err)
		}
	}
	_, err := httpClient(url, "deny").ListTools(ctx)
	if re := wantRPCError(t, err, CodeNotApproved); re.HTTPStatus != 403 {
		t.Errorf("denied status %d", re.HTTPStatus)
	}
	_, err = httpClient(url, "deny").ListTools(ctx) // within the cooldown: no second prompt
	wantRPCError(t, err, CodeNotApproved)

	// Concurrent requests of a new label: one prompt; its approval goes
	// to the asking request only (the label is self-reported, the
	// others may be other clients): they are told to retry.
	var wg sync.WaitGroup
	var okN, busyN atomic.Int32
	grants := make(chan string, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := httpClient(url, "slow")
			_, err := c.ListTools(ctx)
			var re *RPCError
			switch {
			case err == nil:
				okN.Add(1)
			case errors.As(err, &re) && re.Code == CodeBusy:
				busyN.Add(1)
			default:
				t.Errorf("slow: %v", err)
			}
			grants <- c.Grant()
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(grants)
	if okN.Load() != 1 || busyN.Load() != 2 {
		t.Errorf("concurrent first requests: %d approved, %d busy", okN.Load(), busyN.Load())
	}
	nGrants := 0
	for g := range grants {
		if g != "" {
			nGrants++
		}
	}
	if nGrants != 1 {
		t.Errorf("%d clients hold a grant after one approval", nGrants)
	}

	mu.Lock()
	if counts["a"] != 1 || counts["deny"] != 1 || counts["slow"] != 1 {
		t.Errorf("approval counts %v", counts)
	}
	mu.Unlock()
	sessions := h.Sessions()
	if len(sessions) != 2 {
		t.Fatalf("sessions %d", len(sessions))
	}
	h.CloseAll()
	for _, s := range sessions {
		select {
		case <-s.Done():
		default:
			t.Errorf("session %s not closed by CloseAll", s.Label)
		}
	}
	if len(h.Sessions()) != 0 {
		t.Errorf("sessions after CloseAll: %d", len(h.Sessions()))
	}
	// the stopped grant is revoked: a clear error, no new prompt
	_, err = a.ListTools(ctx)
	if re := wantRPCError(t, err, CodeNotApproved); !strings.Contains(re.Message, "ended this agent session") {
		t.Errorf("revoked grant message: %q", re.Message)
	}
	a.SetGrant("") // reconnecting as a new client asks the user again
	if _, err := a.ListTools(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if counts["a"] != 2 {
		t.Errorf("no new approval after CloseAll: %v", counts)
	}
	mu.Unlock()
	// Close(id) ends one grant.
	s := h.Sessions()[0]
	h.Close(s.ID)
	if !s.Closed() || len(h.Sessions()) != 0 {
		t.Errorf("Close(id) did not end the grant")
	}
}

// Grants are bound to the secret the server issues at approval, not to
// the self-reported client name (beta test: a second client with the
// same token and name got in without a prompt).
func TestHTTPGrantBinding(t *testing.T) {
	f := newFixture(t, Options{})
	var mu sync.Mutex
	prompts := 0
	url, h := startHTTP(t, f.srv, HTTPOptions{Approve: func(ctx context.Context, ci ClientInfo) (*Session, error) {
		mu.Lock()
		prompts++
		mu.Unlock()
		return NewSession("http", ci.Client.Name), nil
	}})
	ctx := ctxT(t)
	a := httpClient(url, "same")
	if _, err := a.ListTools(ctx); err != nil {
		t.Fatal(err)
	}
	if a.Grant() == "" {
		t.Fatal("no grant secret returned after approval")
	}
	if _, err := a.ListTools(ctx); err != nil { // the secret is reused: no prompt
		t.Fatal(err)
	}
	b := httpClient(url, "same") // same token, same name, no secret
	if _, err := b.ListTools(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if prompts != 2 {
		t.Errorf("prompts = %d, want 2 (one per client)", prompts)
	}
	mu.Unlock()
	if a.Grant() == b.Grant() {
		t.Fatal("two clients share a grant")
	}
	if n := len(h.Sessions()); n != 2 {
		t.Fatalf("sessions = %d, want 2", n)
	}
	var sa *Session
	for _, s := range h.Sessions() {
		sa = s
		break
	}
	h.Close(sa.ID)
	// exactly one of the clients is now refused with the stop message
	_, ea := a.ListTools(ctx)
	_, eb := b.ListTools(ctx)
	if (ea == nil) == (eb == nil) {
		t.Fatalf("after Close: a err=%v b err=%v", ea, eb)
	}
	bad := ea
	if bad == nil {
		bad = eb
	}
	if re := wantRPCError(t, bad, CodeNotApproved); re.HTTPStatus != 403 || !strings.Contains(re.Message, "ended") {
		t.Errorf("stopped grant: %d %q", re.HTTPStatus, re.Message)
	}
	// a forged or unknown grant gets no session
	c := httpClient(url, "same")
	c.SetGrant("g1.forged")
	_, err := c.ListTools(ctx)
	wantRPCError(t, err, CodeNotApproved)
	mu.Lock()
	if prompts != 2 {
		t.Errorf("unknown/stopped grants prompted the user: %d", prompts)
	}
	mu.Unlock()
}

// Legacy sessions ended with Stop are refused with 403 and a clear
// message (a 404 would make clients re-initialize and prompt again).
func TestHTTPLegacyStopped(t *testing.T) {
	f := newFixture(t, Options{})
	url, h := startHTTP(t, f.srv, HTTPOptions{})
	ctx := ctxT(t)
	c := httpClient(url, "legacy")
	c.SetLegacy("2025-11-25")
	if _, err := c.ListTools(ctx); err != nil {
		t.Fatal(err)
	}
	h.CloseAll()
	_, err := c.ListTools(ctx)
	if re := wantRPCError(t, err, CodeNotApproved); re.HTTPStatus != 403 || !strings.Contains(re.Message, "ended this agent session") {
		t.Errorf("stopped legacy session: %d %q", re.HTTPStatus, re.Message)
	}
}

func TestHTTPIdleExpiry(t *testing.T) {
	f := newFixture(t, Options{})
	url, h := startHTTP(t, f.srv, HTTPOptions{IdleTimeout: 150 * time.Millisecond})
	if _, err := httpClient(url, "idle").ListTools(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	s := h.Sessions()[0]
	select {
	case <-s.Done():
	case <-time.After(testTimeout):
		t.Fatal("grant did not expire")
	}
	if len(h.Sessions()) != 0 {
		t.Error("expired grant still listed")
	}
}

func TestHTTPCancel(t *testing.T) {
	f := newFixture(t, Options{})
	url, _ := startHTTP(t, f.srv, HTTPOptions{})
	c := httpClient(url, "cancel")
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := c.CallTool(ctx, "block", nil, nil)
		errc <- err
	}()
	recvName(t, f.started, "block")
	cancel()
	recvName(t, f.cancelled, "block")
	if err := <-errc; err == nil {
		t.Error("CallTool succeeded after cancel")
	}
}

func TestHTTPCancelSSE(t *testing.T) {
	f := newFixture(t, Options{})
	url, _ := startHTTP(t, f.srv, HTTPOptions{})
	c := httpClient(url, "cancel-sse")
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan struct{}, 10)
	errc := make(chan error, 1)
	go func() {
		_, err := c.CallTool(ctx, "slow", map[string]int{"steps": 1000, "ms": 50}, func(p, total float64, msg string) { got <- struct{}{} })
		errc <- err
	}()
	select {
	case <-got: // the SSE stream is open
	case <-time.After(testTimeout):
		t.Fatal("no progress")
	}
	cancel()
	select {
	case err := <-errc:
		if err == nil {
			t.Error("CallTool succeeded after cancel")
		}
	case <-time.After(testTimeout):
		t.Fatal("CallTool did not return")
	}
}

func TestHTTPProgressSSE(t *testing.T) {
	f := newFixture(t, Options{})
	url, _ := startHTTP(t, f.srv, HTTPOptions{})
	body := `{"jsonrpc":"2.0","id":"p","method":"tools/call","params":{"name":"slow","arguments":{"steps":2,"ms":120},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"progressToken":5}}}`
	r := post(t, url, body, nil)
	if r.status != 200 || r.header.Get("Content-Type") != "text/event-stream" || r.header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("SSE response: %d %v", r.status, r.header)
	}
	if n := bytes.Count(r.body, []byte(`"method":"notifications/progress"`)); n != 2 {
		t.Errorf("%d progress events in %s", n, r.body)
	}
	if !bytes.Contains(r.body, []byte(`"progressToken":5`)) || !bytes.HasSuffix(bytes.TrimSpace(r.body), []byte(`"isError":false,"resultType":"complete"}}`)) {
		t.Errorf("SSE body %s", r.body)
	}
	// Client side.
	c := httpClient(url, "progress")
	var n atomic.Int32
	res, err := c.CallTool(ctxT(t), "slow", map[string]int{"steps": 3, "ms": 120}, func(p, total float64, msg string) { n.Add(1) })
	if err != nil || res.Text() != "done" || n.Load() != 3 {
		t.Fatalf("client progress: %+v %v %d", res, err, n.Load())
	}
	// A client accepting only SSE always gets a stream.
	r = post(t, url, req("tools/list", ""), map[string]string{"Accept": "text/event-stream"})
	if r.status != 200 || r.header.Get("Content-Type") != "text/event-stream" || !bytes.Contains(r.body, []byte("data: ")) {
		t.Errorf("SSE-only: %d %v %s", r.status, r.header, r.body)
	}
}

func TestListenLoopback(t *testing.T) {
	l, err := ListenLoopback(0)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if !strings.HasPrefix(l.Addr().String(), "127.0.0.1:") {
		t.Errorf("listening on %s", l.Addr())
	}
	if _, err := ListenLoopback(70000); err == nil {
		t.Error("invalid port accepted")
	}
}

func TestHeaderValue(t *testing.T) {
	for _, s := range []string{"us-west1", "Hello, 世界", " padded ", "line1\nline2", "=?base64?literal?=", ""} {
		enc := encodeHeaderValue(s)
		dec, ok := headerValue(enc)
		if !ok || dec != s {
			t.Errorf("%q -> %q -> %q %v", s, enc, dec, ok)
		}
	}
	if encodeHeaderValue("Hello, 世界") != "=?base64?SGVsbG8sIOS4lueVjA==?=" {
		t.Error("spec example encoding differs")
	}
}

// TestHTTPStopDuringApproval: Stop (CloseAll) while the prompt is open or
// right after the answer voids the approval: no grant secret, no
// session, the stop message (not a reconnect hint).
func TestHTTPStopDuringApproval(t *testing.T) {
	f := newFixture(t, Options{})
	var h *HTTPHandler
	var made []*Session
	var mu sync.Mutex
	url, hh := startHTTP(t, f.srv, HTTPOptions{Approve: func(ctx context.Context, ci ClientInfo) (*Session, error) {
		s := NewSession("http", ci.Client.Name)
		mu.Lock()
		made = append(made, s)
		mu.Unlock()
		h.CloseAll() // the user pressed Stop while the prompt was open
		return s, nil
	}})
	h = hh
	ctx := ctxT(t)
	for _, legacy := range []bool{false, true} {
		c := httpClient(url, "racer")
		if legacy {
			c.SetLegacy("2025-06-18")
		}
		_, err := c.ListTools(ctx)
		if re := wantRPCError(t, err, CodeNotApproved); re.HTTPStatus != 403 || !strings.Contains(re.Message, "ended this agent session") {
			t.Errorf("legacy=%v: %d %q", legacy, re.HTTPStatus, re.Message)
		}
		if c.Grant() != "" || c.SessionID() != "" {
			t.Errorf("legacy=%v: a stopped approval returned grant %q / session %q", legacy, c.Grant(), c.SessionID())
		}
	}
	if n := len(h.Sessions()); n != 0 {
		t.Errorf("sessions after a stopped approval: %d", n)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, s := range made {
		if !s.Closed() {
			t.Errorf("session %s of a stopped approval is open", s.ID)
		}
	}
}

// TestHTTPLegacyReinitialize: initialize naming a live session is
// refused (no second session, no prompt).
func TestHTTPLegacyReinitialize(t *testing.T) {
	f := newFixture(t, Options{})
	var prompts atomic.Int32
	url, h := startHTTP(t, f.srv, HTTPOptions{Approve: func(ctx context.Context, ci ClientInfo) (*Session, error) {
		prompts.Add(1)
		return NewSession("http", ci.Client.Name), nil
	}})
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"old","version":"1"}}}`
	init := post(t, url, body, map[string]string{"Mcp-Protocol-Version": "", "Mcp-Method": ""})
	init.check(t, "initialize", 200, 0)
	sid := init.header.Get("Mcp-Session-Id")
	again := post(t, url, body, map[string]string{"Mcp-Session-Id": sid, "Mcp-Protocol-Version": "", "Mcp-Method": ""})
	again.check(t, "second initialize", 400, CodeInvalidRequest)
	if n := len(h.Sessions()); n != 1 || prompts.Load() != 1 {
		t.Errorf("%d sessions, %d prompts after re-initialize", n, prompts.Load())
	}
}

// TestClientConcurrentLegacy: a legacy HTTP client used from several
// goroutines while it is closed (run with -race).
func TestClientConcurrentLegacy(t *testing.T) {
	f := newFixture(t, Options{})
	url, _ := startHTTP(t, f.srv, HTTPOptions{})
	ctx := ctxT(t)
	c := httpClient(url, "concurrent")
	c.SetLegacy("2025-11-25")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				_, _ = c.ListTools(ctx)
				_ = c.SessionID()
				_ = c.NegotiatedVersion()
			}
		}()
	}
	time.Sleep(5 * time.Millisecond)
	_ = c.Close()
	wg.Wait()
	_ = c.Close()
}
