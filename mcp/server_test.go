package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDiscover(t *testing.T) {
	f := newFixture(t, Options{})
	c, _ := stdioClient(t, f.srv)
	d, err := c.Discover(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.SupportedVersions, SupportedVersions) {
		t.Errorf("supportedVersions = %v", d.SupportedVersions)
	}
	if d.ResultType != "complete" || d.ServerInfo.Name != "test-server" || d.ServerInfo.Version != "1.0" {
		t.Errorf("resultType %q serverInfo %+v", d.ResultType, d.ServerInfo)
	}
	if d.TTLMs <= 0 || d.CacheScope != "public" || d.Instructions != "test instructions" {
		t.Errorf("ttl %d scope %q instructions %q", d.TTLMs, d.CacheScope, d.Instructions)
	}
	if string(d.Capabilities["tools"]) != "{}" || string(d.Capabilities["resources"]) != "{}" || len(d.Capabilities) != 2 {
		t.Errorf("capabilities = %v", d.Capabilities)
	}
}

func TestDiscoverNoResources(t *testing.T) {
	s := NewServer(Options{})
	r := startRaw(t, s)
	r.send(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{` + modernMeta + `}}`)
	m := r.recv()
	caps := m.Result["capabilities"].(map[string]any)
	if _, ok := caps["resources"]; ok || len(caps) != 1 {
		t.Errorf("capabilities = %v", caps)
	}
	r.send(`{"jsonrpc":"2.0","id":2,"method":"resources/list","params":{` + modernMeta + `}}`)
	if m := r.recv(); m.Error == nil || m.Error.Code != CodeMethodNotFound {
		t.Errorf("resources/list without resources: %s", m.raw)
	}
}

func TestToolsList(t *testing.T) {
	f := newFixture(t, Options{})
	c, _ := stdioClient(t, f.srv)
	tools, err := c.ListTools(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools {
		names = append(names, tl.Name)
		if !json.Valid(tl.InputSchema) {
			t.Errorf("%s: invalid schema", tl.Name)
		}
	}
	if !sort.StringsAreSorted(names) || len(names) != 10 {
		t.Errorf("tools not sorted / wrong count: %v", names)
	}
	var raw map[string]any
	if err := c.Call(ctxT(t), "tools/list", nil, &raw); err != nil {
		t.Fatal(err)
	}
	meta, _ := raw["_meta"].(map[string]any)
	if raw["resultType"] != "complete" || meta[metaServerInfo] == nil || raw["cacheScope"] == nil || raw["ttlMs"] == nil {
		t.Errorf("tools/list result missing modern fields: %v", raw)
	}
}

func TestToolsCall(t *testing.T) {
	f := newFixture(t, Options{})
	c, _ := stdioClient(t, f.srv)
	ctx := ctxT(t)
	r, err := c.CallTool(ctx, "echo", map[string]string{"text": "hi"}, nil)
	if err != nil || r.IsError || r.Text() != "hi" || r.ResultType != "complete" {
		t.Fatalf("echo: %+v %v", r, err)
	}
	r, err = c.CallTool(ctx, "fail", nil, nil)
	if err != nil || !r.IsError || r.Text() != "boom" {
		t.Fatalf("fail: %+v %v", r, err)
	}
	_, err = c.CallTool(ctx, "rpcfail", nil, nil)
	wantRPCError(t, err, -31050)
	_, err = c.CallTool(ctx, "nope", nil, nil)
	wantRPCError(t, err, CodeInvalidParams)
	_, err = c.CallTool(ctx, "panic", nil, nil)
	wantRPCError(t, err, CodeInternalError)
	r, err = c.CallTool(ctx, "structured", nil, nil)
	if err != nil || string(r.StructuredContent) != `{"n":1}` {
		t.Fatalf("structured: %+v %v", r, err)
	}
	err = c.Call(ctx, "tools/call", map[string]any{"name": "echo", "arguments": []int{1}}, nil)
	wantRPCError(t, err, CodeInvalidParams)
	err = c.Call(ctx, "tools/call", map[string]any{"arguments": map[string]any{}}, nil)
	wantRPCError(t, err, CodeInvalidParams)
	err = c.Call(ctx, "tools/list", map[string]any{"cursor": "x"}, nil)
	wantRPCError(t, err, CodeInvalidParams)
}

func TestRawProtocolErrors(t *testing.T) {
	f := newFixture(t, Options{MaxMessageBytes: 4096})
	r := startRaw(t, f.srv)
	deep := strings.Repeat("[", 100) + strings.Repeat("]", 100)
	cases := []struct {
		name, line string
		code       int
		id         string // expected id ("" = absent)
	}{
		{"parse", `{bad json`, CodeParseError, ""},
		{"batch", `[{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{` + modernMeta + `}}]`, CodeInvalidRequest, ""},
		{"not object", `42`, CodeInvalidRequest, ""},
		{"version", `{"jsonrpc":"1.0","id":2,"method":"tools/list"}`, CodeInvalidRequest, "2"},
		{"no jsonrpc", `{"id":"a","method":"tools/list"}`, CodeInvalidRequest, `"a"`},
		{"null id", `{"jsonrpc":"2.0","id":null,"method":"tools/list"}`, CodeInvalidRequest, ""},
		{"float id", `{"jsonrpc":"2.0","id":1.5,"method":"tools/list"}`, CodeInvalidRequest, ""},
		{"object id", `{"jsonrpc":"2.0","id":{},"method":"tools/list"}`, CodeInvalidRequest, ""},
		{"long id", `{"jsonrpc":"2.0","id":"` + strings.Repeat("i", 300) + `","method":"tools/list"}`, CodeInvalidRequest, ""},
		{"no method", `{"jsonrpc":"2.0","id":3}`, CodeInvalidRequest, "3"},
		{"long method", `{"jsonrpc":"2.0","id":3,"method":"` + strings.Repeat("m", 200) + `"}`, CodeInvalidRequest, "3"},
		{"missing meta", `{"jsonrpc":"2.0","id":4,"method":"tools/list"}`, CodeInvalidParams, "4"},
		{"missing caps", `{"jsonrpc":"2.0","id":5,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`, CodeInvalidParams, "5"},
		{"bad meta", `{"jsonrpc":"2.0","id":5,"method":"tools/list","params":{"_meta":[1]}}`, CodeInvalidParams, "5"},
		{"unsupported", `{"jsonrpc":"2.0","id":6,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"1900-01-01","io.modelcontextprotocol/clientCapabilities":{}}}}`, CodeUnsupportedProtocolVersion, "6"},
		{"unknown method", `{"jsonrpc":"2.0","id":7,"method":"prompts/list","params":{` + modernMeta + `}}`, CodeMethodNotFound, "7"},
		{"modern ping", `{"jsonrpc":"2.0","id":8,"method":"ping","params":{` + modernMeta + `}}`, CodeMethodNotFound, "8"},
		{"array params", `{"jsonrpc":"2.0","id":9,"method":"tools/list","params":[1]}`, CodeInvalidParams, "9"},
		{"string params", `{"jsonrpc":"2.0","id":10,"method":"tools/list","params":"x"}`, CodeInvalidRequest, "10"},
		{"deep", deep, CodeParseError, ""},
		{"oversized", `{"jsonrpc":"2.0","id":11,"method":"tools/list","params":{"x":"` + strings.Repeat("a", 8000) + `"}}`, CodeParseError, ""},
		{"bad progress token", `{"jsonrpc":"2.0","id":12,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"progressToken":1.5}}}`, CodeInvalidParams, "12"},
	}
	for _, tc := range cases {
		r.send(tc.line)
		m := r.recv()
		if m.Error == nil || m.Error.Code != tc.code {
			t.Errorf("%s: got %s, want code %d", tc.name, m.raw, tc.code)
			continue
		}
		if string(m.ID) != tc.id {
			t.Errorf("%s: id = %s, want %q", tc.name, m.ID, tc.id)
		}
		if tc.name == "unsupported" {
			if m.Error.Data["requested"] != "1900-01-01" || len(m.Error.Data["supported"].([]any)) != len(SupportedVersions) {
				t.Errorf("unsupported data = %v", m.Error.Data)
			}
		}
	}
	// Notifications get no response; the reader resynced after the oversized line.
	r.send(`{"jsonrpc":"2.0","method":"notifications/whatever","params":{}}`)
	r.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":12345}}`)
	r.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	r.send(`{"jsonrpc":"2.0","id":99,"result":{}}`) // a response from the client: ignored
	r.send(`{"jsonrpc":"2.0","id":"last","method":"server/discover","params":{` + modernMeta + `}}`)
	if m := r.recv(); string(m.ID) != `"last"` || m.Result["resultType"] != "complete" {
		t.Errorf("after notifications: %s", m.raw)
	}
	// A pre-initialize legacy ping is answered.
	r.send(`{"jsonrpc":"2.0","id":13,"method":"ping"}`)
	if m := r.recv(); m.Error != nil || m.Result == nil {
		t.Errorf("ping: %s", m.raw)
	}
}

func TestDuplicateInflightID(t *testing.T) {
	f := newFixture(t, Options{})
	r := startRaw(t, f.srv)
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"block",` + modernMeta + `}}`
	r.send(call)
	recvName(t, f.started, "block")
	r.send(call)
	if m := r.recv(); m.Error == nil || m.Error.Code != CodeInvalidRequest || string(m.ID) != "1" {
		t.Fatalf("duplicate id: %s", m.raw)
	}
	close(f.release)
	if m := r.recv(); m.Result == nil || string(m.ID) != "1" {
		t.Fatalf("release: %s", m.raw)
	}
}

func TestLegacyStdio(t *testing.T) {
	f := newFixture(t, Options{})
	c, _ := stdioClient(t, f.srv)
	c.SetLegacy("2025-06-18")
	ctx := ctxT(t)
	tools, err := c.ListTools(ctx)
	if err != nil || len(tools) == 0 {
		t.Fatalf("legacy tools/list: %v", err)
	}
	if c.NegotiatedVersion() != "2025-06-18" {
		t.Errorf("negotiated %q", c.NegotiatedVersion())
	}
	r, err := c.CallTool(ctx, "echo", map[string]string{"text": "legacy"}, nil)
	if err != nil || r.Text() != "legacy" {
		t.Fatalf("legacy call: %+v %v", r, err)
	}
	if err := c.Call(ctx, "ping", nil, nil); err != nil {
		t.Fatalf("ping: %v", err)
	}
	var raw map[string]any
	if err := c.Call(ctx, "tools/list", nil, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["resultType"]; ok {
		t.Errorf("legacy result has resultType")
	}
	_, err = c.ReadResource(ctx, "test://missing")
	wantRPCError(t, err, CodeResourceNotFoundLegacy)
	// Modern requests are still served on the same connection.
	var d DiscoverResult
	if err := c.Call(ctx, "server/discover", json.RawMessage(`{`+modernMeta+`}`), &d); err != nil || d.ResultType != "complete" {
		t.Fatalf("modern request after initialize: %v", err)
	}
}

func TestLegacyNegotiation(t *testing.T) {
	f := newFixture(t, Options{})
	r := startRaw(t, f.srv)
	r.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-01-01","capabilities":{},"clientInfo":{"name":"old","version":"1"}}}`)
	m := r.recv()
	if m.Result["protocolVersion"] != "2025-11-25" || m.Result["serverInfo"] == nil || m.Result["capabilities"] == nil {
		t.Fatalf("initialize: %s", m.raw)
	}
	r.send(`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{}}`)
	if m := r.recv(); m.Error == nil || m.Error.Code != CodeInvalidParams {
		t.Fatalf("initialize without version: %s", m.raw)
	}
}

func TestCancelStdio(t *testing.T) {
	f := newFixture(t, Options{})
	r := startRaw(t, f.srv)
	r.send(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"block",` + modernMeta + `}}`)
	recvName(t, f.started, "block")
	r.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7,"reason":"test"}}`)
	recvName(t, f.cancelled, "block")
	r.send(`{"jsonrpc":"2.0","id":8,"method":"server/discover","params":{` + modernMeta + `}}`)
	if m := r.recv(); string(m.ID) != "8" {
		t.Fatalf("expected the discover response only, got %s", m.raw)
	}
	r.expectNone(200 * time.Millisecond)
}

func TestCancelStdioClient(t *testing.T) {
	f := newFixture(t, Options{})
	c, _ := stdioClient(t, f.srv)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := c.CallTool(ctx, "block", nil, nil)
		errc <- err
	}()
	recvName(t, f.started, "block")
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("CallTool after cancel: %v", err)
	}
	recvName(t, f.cancelled, "block")
}

func TestProgressStdio(t *testing.T) {
	f := newFixture(t, Options{})
	c, _ := stdioClient(t, f.srv)
	var mu sync.Mutex
	var got []float64
	r, err := c.CallTool(ctxT(t), "slow", map[string]int{"steps": 3, "ms": 120}, func(p, total float64, msg string) {
		mu.Lock()
		got = append(got, p)
		mu.Unlock()
		if total != 3 || !strings.HasPrefix(msg, "step ") {
			t.Errorf("progress total %v msg %q", total, msg)
		}
	})
	if err != nil || r.Text() != "done" {
		t.Fatalf("slow: %+v %v", r, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 || !sort.Float64sAreSorted(got) {
		t.Errorf("progress = %v", got)
	}
}

func TestProgressThrottle(t *testing.T) {
	f := newFixture(t, Options{})
	r := startRaw(t, f.srv)
	r.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"spam","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"progressToken":"tok"}}}`)
	n := 0
	for {
		m := r.recv()
		if m.Method == "notifications/progress" {
			n++
			var p map[string]any
			_ = json.Unmarshal(m.Params, &p)
			if p["progressToken"] != "tok" {
				t.Errorf("progress params %v", p)
			}
			continue
		}
		if string(m.ID) != "1" {
			t.Fatalf("unexpected %s", m.raw)
		}
		break
	}
	if n < 1 || n > 3 {
		t.Errorf("got %d progress notifications for 1000 rapid calls", n)
	}
	// Without a progressToken no notifications are sent.
	r.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"spam",` + modernMeta + `}}`)
	if m := r.recv(); string(m.ID) != "2" {
		t.Errorf("unexpected %s", m.raw)
	}
}

func TestRateLimit(t *testing.T) {
	var mu sync.Mutex
	var doneErrs []error
	calls := 0
	f := newFixture(t, Options{
		RatePerSecond: 0.01, RateBurst: 2,
		OnCall: func(s *Session, c *Call) { mu.Lock(); calls++; mu.Unlock() },
		OnCallDone: func(s *Session, c *Call, r *Result, err error, d time.Duration) {
			mu.Lock()
			doneErrs = append(doneErrs, err)
			mu.Unlock()
		},
	})
	c, _ := stdioClient(t, f.srv)
	ctx := ctxT(t)
	for i := 0; i < 2; i++ {
		if r, err := c.CallTool(ctx, "echo", map[string]string{"text": "x"}, nil); err != nil || r.IsError {
			t.Fatalf("call %d: %+v %v", i, r, err)
		}
	}
	r, err := c.CallTool(ctx, "echo", map[string]string{"text": "x"}, nil)
	if err != nil || !r.IsError || !strings.Contains(r.Text(), "rate limited, retry in") {
		t.Fatalf("third call: %+v %v", r, err)
	}
	_, _ = c.CallTool(ctx, "nope", nil, nil)
	mu.Lock()
	defer mu.Unlock()
	if calls != 4 || len(doneErrs) != 4 || doneErrs[0] != nil || doneErrs[2] != ErrRateLimited || doneErrs[3] != ErrUnknownTool {
		t.Errorf("hooks: calls %d errs %v", calls, doneErrs)
	}
}

func TestResultTooLarge(t *testing.T) {
	var lastErr error
	f := newFixture(t, Options{MaxResultBytes: 2000, OnCallDone: func(s *Session, c *Call, r *Result, err error, d time.Duration) { lastErr = err }})
	c, _ := stdioClient(t, f.srv)
	ctx := ctxT(t)
	if r, err := c.CallTool(ctx, "big", map[string]int{"n": 100}, nil); err != nil || r.IsError {
		t.Fatalf("small: %+v %v", r, err)
	}
	r, err := c.CallTool(ctx, "big", map[string]int{"n": 5000}, nil)
	if err != nil || !r.IsError || !strings.Contains(r.Text(), "too large") {
		t.Fatalf("big: %+v %v", r, err)
	}
	if lastErr != ErrTooLarge {
		t.Errorf("OnCallDone err = %v", lastErr)
	}
}

func TestConcurrencyBound(t *testing.T) {
	f := newFixture(t, Options{MaxConcurrent: 1, MaxQueued: 1})
	r := startRaw(t, f.srv)
	for i := 1; i <= 3; i++ {
		r.send(`{"jsonrpc":"2.0","id":` + string(rune('0'+i)) + `,"method":"tools/call","params":{"name":"block",` + modernMeta + `}}`)
	}
	m := r.recv()
	if string(m.ID) != "3" || m.Result["isError"] != true || !strings.Contains(string(m.raw), "busy") {
		t.Fatalf("third call: %s", m.raw)
	}
	r.send(`{"jsonrpc":"2.0","id":4,"method":"tools/list","params":{` + modernMeta + `}}`)
	if m := r.recv(); string(m.ID) != "4" || m.Error == nil || m.Error.Code != CodeBusy {
		t.Fatalf("tools/list while full: %s", m.raw)
	}
	close(f.release)
	for i := 0; i < 2; i++ {
		if m := r.recv(); m.Result == nil || m.Result["isError"] != false {
			t.Fatalf("released: %s", m.raw)
		}
	}
}

func TestResources(t *testing.T) {
	f := newFixture(t, Options{})
	c, _ := stdioClient(t, f.srv)
	ctx := ctxT(t)
	list, err := c.ListResources(ctx)
	if err != nil || len(list) != 1 || list[0].URI != "test://hello" || list[0].Name != "hello" {
		t.Fatalf("list: %+v %v", list, err)
	}
	rc, err := c.ReadResource(ctx, "test://hello")
	if err != nil || len(rc) != 1 || rc[0].Text != "hello world" || rc[0].URI != "test://hello" {
		t.Fatalf("read: %+v %v", rc, err)
	}
	rc, err = c.ReadResource(ctx, "test://blob")
	if err != nil || len(rc) != 1 || !reflect.DeepEqual(rc[0].Blob, []byte{0, 1, 2, 255}) {
		t.Fatalf("blob: %+v %v", rc, err)
	}
	_, err = c.ReadResource(ctx, "test://missing")
	re := wantRPCError(t, err, CodeInvalidParams)
	if !strings.Contains(string(re.Data.(json.RawMessage)), "test://missing") {
		t.Errorf("not found data = %v", re.Data)
	}
	var raw map[string]any
	if err := c.Call(ctx, "resources/read", map[string]string{"uri": "test://hello"}, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["resultType"] != "complete" || raw["cacheScope"] != "private" {
		t.Errorf("read result %v", raw)
	}
}

func TestStdioEOF(t *testing.T) {
	f := newFixture(t, Options{})
	p := startStdio(t, f.srv)
	p.in.Close()
	select {
	case err := <-p.done:
		if err != nil {
			t.Errorf("ServeStdio returned %v", err)
		}
		p.done <- err // for cleanup
	case <-time.After(testTimeout):
		t.Fatal("no exit on EOF")
	}
	select {
	case <-p.sess.Done():
	default:
		t.Error("session not closed after EOF")
	}
}

func TestStdioSessionClose(t *testing.T) {
	f := newFixture(t, Options{})
	r := startRaw(t, f.srv)
	r.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"block",` + modernMeta + `}}`)
	recvName(t, f.started, "block")
	r.p.sess.Close()
	recvName(t, f.cancelled, "block")
	select {
	case err := <-r.p.done:
		r.p.done <- err
	case <-time.After(testTimeout):
		t.Fatal("ServeStdio did not return after session close")
	}
}

func TestContentEncoding(t *testing.T) {
	b, _ := json.Marshal([]Content{Text(""), Image([]byte{1, 2}, "image/png"), Link("x://y", "", "", "", 0),
		Embedded(ResourceContents{URI: "x://z", Blob: []byte{}})})
	want := `[{"type":"text","text":""},{"type":"image","data":"AQI=","mimeType":"image/png"},{"type":"resource_link","uri":"x://y","name":"x://y"},{"type":"resource","resource":{"uri":"x://z","blob":""}}]`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}
