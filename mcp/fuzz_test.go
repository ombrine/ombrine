package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

var fuzzSeeds = []string{
	`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{` + modernMeta + `}}`,
	`{"jsonrpc":"2.0","id":"a","method":"tools/list","params":{` + modernMeta + `}}`,
	`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{"text":"x"},` + modernMeta + `}}`,
	`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"progressToken":7}}}`,
	`{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"test://hello",` + modernMeta + `}}`,
	`{"jsonrpc":"2.0","id":5,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"x","version":"1"}}}`,
	`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}`,
	`{"jsonrpc":"2.0","id":6,"method":"ping"}`,
	`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`,
	`{"jsonrpc":"2.0","id":null,"method":"x"}`,
	`{"jsonrpc":"2.0","id":1e3,"method":"x","params":[]}`,
	strings.Repeat("[", 80),
	`{"a":"\u0000\ud800"}`,
}

func FuzzDecode(f *testing.F) {
	for _, s := range fuzzSeeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := decodeMessage(data, 1<<16)
		if err != nil {
			if !json.Valid(encodeError(nil, err)) {
				t.Fatalf("invalid error encoding")
			}
			return
		}
		if m.response {
			return
		}
		if m.method == "" {
			t.Fatalf("request without method")
		}
		if m.id != nil {
			if !json.Valid(encodeResult(m.id, json.RawMessage(`{}`))) {
				t.Fatalf("invalid result encoding for id %s", m.id)
			}
			if _, key, err := parseID(m.id); err != nil || key != m.idKey {
				t.Fatalf("canonical id %s does not round-trip", m.id)
			}
		}
		if m.params != nil {
			if _, err := parseMeta(m.p); err == nil {
				_, _, _ = parseInitialize(m.p)
			}
		}
	})
}

// lockedBuffer is a goroutine-safe bytes.Buffer.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func fuzzServer() *Server {
	s := NewServer(Options{Info: Implementation{Name: "fuzz", Version: "1"}, MaxMessageBytes: 1 << 16, RatePerSecond: -1})
	s.AddTool(Tool{Name: "echo", Handler: func(ctx context.Context, c *Call) (*Result, error) {
		c.Progress(1, 2, "half")
		return &Result{Content: []Content{Text(string(c.Args))}, Structured: c.Args}, nil
	}})
	s.AddResource(Resource{URI: "test://hello", Read: func(ctx context.Context, s *Session) ([]ResourceContents, error) {
		return []ResourceContents{{Text: "hi"}}, nil
	}})
	return s
}

func FuzzServeStdio(f *testing.F) {
	f.Add([]byte(strings.Join(fuzzSeeds, "\n")))
	for _, s := range fuzzSeeds {
		f.Add([]byte(s + "\n"))
	}
	f.Add([]byte("\n\r\n  \n{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\"}\r\n"))
	s := fuzzServer()
	f.Fuzz(func(t *testing.T, data []byte) {
		var out lockedBuffer
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		start := time.Now()
		if err := s.ServeStdio(ctx, bytes.NewReader(data), &out, nil); err != nil {
			t.Fatalf("ServeStdio: %v", err)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("ServeStdio took %v", d)
		}
		out.mu.Lock()
		defer out.mu.Unlock()
		for _, line := range bytes.Split(out.b.Bytes(), []byte("\n")) {
			if len(line) > 0 && !json.Valid(line) {
				t.Fatalf("invalid output line %q", line)
			}
		}
	})
}

func FuzzHTTP(f *testing.F) {
	for _, s := range fuzzSeeds {
		var m struct {
			Method string
			Params struct{ Name, URI string }
		}
		_ = json.Unmarshal([]byte(s), &m)
		name := m.Params.Name
		if name == "" {
			name = m.Params.URI
		}
		f.Add([]byte(s), m.Method, name, LatestVersion, "application/json", "application/json, text/event-stream", "")
	}
	f.Add([]byte(fuzzSeeds[2]), "tools/call", "=?base64?ZWNobw==?=", LatestVersion, "application/json", "*/*", "")
	f.Add([]byte(fuzzSeeds[1]), "tools/list", "", "2025-11-25", "application/json; charset=utf-8", "text/event-stream", "deadbeef")
	s := fuzzServer()
	f.Fuzz(func(t *testing.T, body []byte, method, name, version, ctype, accept, sid string) {
		h := s.NewHTTPHandler(HTTPOptions{Token: "tok", IdleTimeout: time.Minute})
		defer h.CloseAll()
		run := func(b []byte, sessionID string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/mcp", bytes.NewReader(b))
			req.Header = http.Header{}
			req.Header.Set("Authorization", "Bearer tok")
			for k, v := range map[string]string{"Content-Type": ctype, "Accept": accept, "Mcp-Method": method, "Mcp-Name": name, "Mcp-Protocol-Version": version, "Mcp-Session-Id": sessionID} {
				if v != "" && !strings.ContainsAny(v, "\r\n") {
					req.Header[k] = []string{v}
				}
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code < 200 || rec.Code > 599 {
				t.Fatalf("status %d", rec.Code)
			}
			ct := rec.Header().Get("Content-Type")
			if ct == "application/json" && !json.Valid(rec.Body.Bytes()) {
				t.Fatalf("invalid JSON body %q", rec.Body.Bytes())
			}
			return rec
		}
		rec := run(body, sid)
		// Follow up on a legacy session the input created.
		if got := rec.Header().Get("Mcp-Session-Id"); got != "" {
			run(body, got)
		}
	})
}
