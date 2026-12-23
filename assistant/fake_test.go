package assistant

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Fake provider endpoints for the adapter tests: an httptest server that
// records requests and answers with recorded-format streams.

type fakeReq struct {
	Method, Path, RawQuery string
	Header                 http.Header
	Body                   []byte
}

// json decodes the request body into a generic map.
func (r fakeReq) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatalf("request body is not JSON: %v: %s", err, r.Body)
	}
	return m
}

type fakeSrv struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []fakeReq
}

// newFake serves h; n is the 0-based index of the request.
func newFake(t *testing.T, h func(w http.ResponseWriter, r *http.Request, n int)) *fakeSrv {
	t.Helper()
	f := &fakeSrv{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		n := len(f.reqs)
		f.reqs = append(f.reqs, fakeReq{Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery, Header: r.Header.Clone(), Body: body})
		f.mu.Unlock()
		h(w, r, n)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeSrv) req(t *testing.T, i int) fakeReq {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.reqs) {
		t.Fatalf("request %d not made (%d requests)", i, len(f.reqs))
	}
	return f.reqs[i]
}

func (f *fakeSrv) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

// writeSSE writes events (each already formatted, without the trailing
// blank line) as an SSE response, flushing after each.
func writeSSE(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(200)
	fl, _ := w.(http.Flusher)
	for _, e := range events {
		io.WriteString(w, e+"\n\n")
		if fl != nil {
			fl.Flush()
		}
	}
}

// data formats "data: v" events.
func data(vs ...string) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = "data: " + v
	}
	return out
}

// named formats Anthropic-style "event: name\ndata: v" events from
// name, json pairs.
func named(pairs ...string) []string {
	var out []string
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, "event: "+pairs[i]+"\ndata: "+pairs[i+1])
	}
	return out
}

// quickRetries makes retry waits tiny for the test.
func quickRetries(t *testing.T) {
	t.Helper()
	ob, om := baseRetryWait, maxRetryWait
	baseRetryWait, maxRetryWait = time.Millisecond, 2*time.Second
	t.Cleanup(func() { baseRetryWait, maxRetryWait = ob, om })
}

// smallLimits returns DefaultLimits with the given overrides applied.
func smallLimits(f func(l *Limits)) Limits {
	l := DefaultLimits
	f(&l)
	return l
}

// collect records the stream events of one call.
type collect struct {
	mu     sync.Mutex
	text   strings.Builder
	starts []string
	retry  int
}

func (c *collect) emit(e Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch e.Kind {
	case EvText:
		c.text.WriteString(e.Text)
	case EvToolStart:
		c.starts = append(c.starts, e.Name)
	case EvRetry:
		c.retry++
	}
}

func userReq(model, text string) *Request {
	return &Request{Model: model, Messages: []Message{TextMessage(RoleUser, text)}}
}

const testKey = "sk-test-SECRETKEY-1234567890"
