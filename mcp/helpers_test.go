package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

const testTimeout = 5 * time.Second

// modernMeta is the _meta member of a modern request.
const modernMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"raw","version":"1"}}`

type fixture struct {
	srv       *Server
	started   chan string   // tool names, when a blocking tool starts
	cancelled chan string   // tool names whose ctx was cancelled
	release   chan struct{} // closes/feeds blocking tools
}

func newFixture(t testing.TB, o Options) *fixture {
	if o.Info.Name == "" {
		o.Info = Implementation{Name: "test-server", Version: "1.0"}
	}
	if o.Instructions == "" {
		o.Instructions = "test instructions"
	}
	f := &fixture{
		srv:       NewServer(o),
		started:   make(chan string, 64),
		cancelled: make(chan string, 64),
		release:   make(chan struct{}),
	}
	s := f.srv
	s.AddTool(Tool{
		Name:        "echo",
		Description: "echoes text",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`),
		Handler: func(ctx context.Context, c *Call) (*Result, error) {
			var a struct{ Text string }
			if err := json.Unmarshal(c.Args, &a); err != nil {
				return nil, err
			}
			return &Result{Content: []Content{Text(a.Text)}}, nil
		},
	})
	s.AddTool(Tool{Name: "fail", Handler: func(ctx context.Context, c *Call) (*Result, error) {
		return nil, errors.New("boom")
	}})
	s.AddTool(Tool{Name: "rpcfail", Handler: func(ctx context.Context, c *Call) (*Result, error) {
		return nil, &RPCError{Code: -31050, Message: "custom failure"}
	}})
	s.AddTool(Tool{Name: "panic", Handler: func(ctx context.Context, c *Call) (*Result, error) {
		panic("tool bug")
	}})
	s.AddTool(Tool{Name: "structured", Handler: func(ctx context.Context, c *Call) (*Result, error) {
		return &Result{Content: []Content{Text(`{"n":1}`)}, Structured: map[string]int{"n": 1}}, nil
	}})
	s.AddTool(Tool{Name: "big", Handler: func(ctx context.Context, c *Call) (*Result, error) {
		var a struct{ N int }
		_ = json.Unmarshal(c.Args, &a)
		return &Result{Content: []Content{Text(strings.Repeat("x", a.N))}}, nil
	}})
	s.AddTool(Tool{Name: "block", Handler: func(ctx context.Context, c *Call) (*Result, error) {
		f.started <- "block"
		select {
		case <-ctx.Done():
			f.cancelled <- "block"
			return nil, ctx.Err()
		case <-f.release:
			return &Result{Content: []Content{Text("released")}}, nil
		}
	}})
	s.AddTool(Tool{Name: "slow", Handler: func(ctx context.Context, c *Call) (*Result, error) {
		var a struct{ Steps, MS int }
		_ = json.Unmarshal(c.Args, &a)
		for i := 1; i <= a.Steps; i++ {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(a.MS) * time.Millisecond):
			}
			c.Progress(float64(i), float64(a.Steps), fmt.Sprintf("step %d", i))
		}
		return &Result{Content: []Content{Text("done")}}, nil
	}})
	s.AddTool(Tool{Name: "spam", Handler: func(ctx context.Context, c *Call) (*Result, error) {
		for i := 1; i <= 1000; i++ {
			c.Progress(float64(i), 0, "")
		}
		return &Result{Content: []Content{Text("spammed")}}, nil
	}})
	s.AddTool(Tool{Name: "écho ü", Handler: func(ctx context.Context, c *Call) (*Result, error) {
		return &Result{Content: []Content{Text("unicode")}}, nil
	}})
	s.AddResource(Resource{URI: "test://hello", Name: "hello", MimeType: "text/plain",
		Read: func(ctx context.Context, sess *Session) ([]ResourceContents, error) {
			return []ResourceContents{{MimeType: "text/plain", Text: "hello world"}}, nil
		}})
	s.SetResourceReader(func(ctx context.Context, sess *Session, uri string) ([]ResourceContents, error) {
		if uri == "test://blob" {
			return []ResourceContents{{URI: uri, MimeType: "application/octet-stream", Blob: []byte{0, 1, 2, 255}}}, nil
		}
		return nil, ErrResourceNotFound
	})
	return f
}

func recvName(t testing.TB, ch <-chan string, want string) {
	t.Helper()
	select {
	case got := <-ch:
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	case <-time.After(testTimeout):
		t.Fatalf("timeout waiting for %q", want)
	}
}

// stdioPair runs ServeStdio on pipes.
type stdioPair struct {
	in   *io.PipeWriter // server stdin
	out  *io.PipeReader // server stdout
	done chan error
	sess *Session
}

func startStdio(t testing.TB, s *Server) *stdioPair {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	p := &stdioPair{in: inW, out: outR, done: make(chan error, 1), sess: NewSession("stdio", "test")}
	go func() {
		err := s.ServeStdio(context.Background(), inR, outW, p.sess)
		outW.Close()
		p.done <- err
	}()
	t.Cleanup(func() {
		inW.Close()
		select {
		case <-p.done:
		case <-time.After(testTimeout):
			t.Errorf("ServeStdio did not return after EOF")
		}
		outR.Close()
	})
	return p
}

func stdioClient(t testing.TB, s *Server) (*Client, *stdioPair) {
	p := startStdio(t, s)
	return NewStdioClient(p.out, p.in, Implementation{Name: "test-client", Version: "1"}), p
}

// rawStdio exchanges raw lines with a ServeStdio.
type rawStdio struct {
	t     testing.TB
	p     *stdioPair
	lines chan []byte
}

func startRaw(t testing.TB, s *Server) *rawStdio {
	p := startStdio(t, s)
	r := &rawStdio{t: t, p: p, lines: make(chan []byte, 256)}
	go func() {
		br := bufio.NewReaderSize(p.out, 1<<20)
		for {
			l, err := readFullLine(br, 64<<20)
			if len(l) > 0 {
				r.lines <- l
			}
			if err != nil {
				close(r.lines)
				return
			}
		}
	}()
	return r
}

func (r *rawStdio) send(s string) {
	r.t.Helper()
	if _, err := r.p.in.Write([]byte(s + "\n")); err != nil {
		r.t.Fatalf("write: %v", err)
	}
}

type rawMsg struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result map[string]any  `json:"result"`
	Error  *struct {
		Code    int            `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	} `json:"error"`
	raw []byte
}

func (r *rawStdio) recv() *rawMsg {
	r.t.Helper()
	select {
	case l, ok := <-r.lines:
		if !ok {
			r.t.Fatalf("server output closed")
		}
		var m rawMsg
		if err := json.Unmarshal(l, &m); err != nil {
			r.t.Fatalf("server wrote invalid JSON %q: %v", l, err)
		}
		m.raw = l
		return &m
	case <-time.After(testTimeout):
		r.t.Fatalf("timeout waiting for a server message")
	}
	return nil
}

func (r *rawStdio) expectNone(d time.Duration) {
	r.t.Helper()
	select {
	case l := <-r.lines:
		r.t.Fatalf("unexpected server message %s", l)
	case <-time.After(d):
	}
}

func ctxT(t testing.TB) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	t.Cleanup(cancel)
	return ctx
}

func wantRPCError(t testing.TB, err error, code int) *RPCError {
	t.Helper()
	var re *RPCError
	if !errors.As(err, &re) {
		t.Fatalf("got error %v, want JSON-RPC error %d", err, code)
	}
	if re.Code != code {
		t.Fatalf("got JSON-RPC error %d (%s), want %d", re.Code, re.Message, code)
	}
	return re
}
