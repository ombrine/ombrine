package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// Timeouts for ServeStdio shutdown (variables so tests can shorten them).
var (
	stdioDrainTimeout  = 10 * time.Second // EOF: let in-flight requests finish
	stdioCancelTimeout = 2 * time.Second  // after cancelling: wait for handlers
)

// ServeStdio reads newline-delimited JSON-RPC messages from r and writes
// responses/notifications to w (one JSON object per line, never
// interleaved) until EOF, ctx done or sess closed; sess (created if nil)
// is closed on return. Requests run concurrently (bounded per session);
// notifications/cancelled cancels the ctx of the named request (its
// response is then not sent). A line longer than MaxMessageBytes gets a
// parse error and reading resumes after its newline. On EOF in-flight
// requests get up to 10 s to finish before they are cancelled. Never
// panics on input.
//
// If ServeStdio returns because of ctx or sess, a goroutine may stay
// blocked in r.Read until r delivers data or an error; close r to
// release it.
func (s *Server) ServeStdio(ctx context.Context, r io.Reader, w io.Writer, sess *Session) error {
	if sess == nil {
		sess = NewSession("stdio", "")
	}
	defer sess.Close()
	st := &stdioConn{
		srv:      s,
		w:        w,
		conn:     &conn{sess: sess, transport: "stdio"},
		inflight: map[string]*stdioReq{},
		werrCh:   make(chan struct{}),
	}
	base, cancelAll := context.WithCancel(ctx)
	defer cancelAll()

	lines := make(chan stdioLine)
	quit := make(chan struct{})
	defer close(quit)
	go readLines(r, s.opts.MaxMessageBytes, lines, quit)

	for {
		select {
		case <-ctx.Done():
			st.shutdown(cancelAll, 0)
			return ctx.Err()
		case <-sess.Done():
			st.shutdown(cancelAll, 0)
			return nil
		case <-st.werrCh:
			st.shutdown(cancelAll, 0)
			return st.werr
		case l := <-lines:
			if l.err != nil {
				st.shutdown(cancelAll, stdioDrainTimeout)
				if errors.Is(l.err, io.EOF) {
					return st.writeErr()
				}
				return l.err
			}
			if l.tooLong {
				st.write(encodeError(nil, newError(CodeParseError, "parse error: message larger than %d bytes", s.opts.MaxMessageBytes)))
				continue
			}
			st.handle(base, l.data)
		}
	}
}

type stdioLine struct {
	data    []byte
	tooLong bool
	err     error
}

// readLines reads lines of at most max bytes; longer lines are skipped up
// to their newline and reported as tooLong.
func readLines(r io.Reader, max int, out chan<- stdioLine, quit <-chan struct{}) {
	br := bufio.NewReaderSize(r, 64<<10)
	send := func(l stdioLine) bool {
		select {
		case out <- l:
			return true
		case <-quit:
			return false
		}
	}
	for {
		var line []byte
		tooLong := false
		var err error
		for {
			var chunk []byte
			chunk, err = br.ReadSlice('\n')
			if !tooLong {
				if len(line)+len(chunk) > max+2 { // allow for "\r\n"
					tooLong, line = true, nil
				} else {
					line = append(line, chunk...)
				}
			}
			if err != bufio.ErrBufferFull {
				break
			}
		}
		if tooLong {
			if !send(stdioLine{tooLong: true}) {
				return
			}
		} else if len(bytes.TrimSpace(line)) > 0 {
			if !send(stdioLine{data: line}) {
				return
			}
		}
		if err != nil {
			send(stdioLine{err: err})
			return
		}
	}
}

type stdioReq struct {
	cancel    context.CancelFunc
	cancelled atomic.Bool
}

type stdioConn struct {
	srv  *Server
	w    io.Writer
	conn *conn

	wmu     sync.Mutex
	wclosed bool
	werr    error
	werrCh  chan struct{}

	mu       sync.Mutex
	inflight map[string]*stdioReq
	wg       sync.WaitGroup
}

// write sends one message line; writes after shutdown or a write error
// are dropped.
func (st *stdioConn) write(b []byte) {
	st.wmu.Lock()
	defer st.wmu.Unlock()
	if st.wclosed || st.werr != nil {
		return
	}
	line := make([]byte, 0, len(b)+1)
	line = append(append(line, b...), '\n')
	if _, err := st.w.Write(line); err != nil {
		st.werr = err
		close(st.werrCh)
	}
}

func (st *stdioConn) writeErr() error {
	st.wmu.Lock()
	defer st.wmu.Unlock()
	return st.werr
}

// shutdown waits up to drain for in-flight requests, then cancels them
// and waits briefly; further writes are dropped.
func (st *stdioConn) shutdown(cancelAll context.CancelFunc, drain time.Duration) {
	done := make(chan struct{})
	go func() { st.wg.Wait(); close(done) }()
	if drain > 0 {
		t := time.NewTimer(drain)
		select {
		case <-done:
		case <-t.C:
		case <-st.conn.sess.Done():
		case <-st.werrCh:
		}
		t.Stop()
	}
	cancelAll()
	t := time.NewTimer(stdioCancelTimeout)
	select {
	case <-done:
	case <-t.C:
	}
	t.Stop()
	st.wmu.Lock()
	st.wclosed = true
	st.wmu.Unlock()
}

func (st *stdioConn) handle(base context.Context, line []byte) {
	m, err := decodeMessage(line, st.srv.opts.MaxMessageBytes)
	if err != nil {
		var id json.RawMessage
		if m != nil {
			id = m.id
		}
		st.write(encodeError(id, err))
		return
	}
	switch {
	case m.response:
		return // we never send requests; ignore
	case m.isNotification():
		st.notification(m)
		return
	}
	st.mu.Lock()
	if _, dup := st.inflight[m.idKey]; dup {
		st.mu.Unlock()
		st.write(encodeError(m.id, newError(CodeInvalidRequest, "invalid request: id is already in use by an in-flight request")))
		return
	}
	sess := st.conn.sess
	g := sess.gate(&st.srv.opts)
	if !g.admit() {
		st.mu.Unlock()
		st.refuse(m)
		return
	}
	ctx, cancel := context.WithCancel(base)
	req := &stdioReq{cancel: cancel}
	st.inflight[m.idKey] = req
	st.wg.Add(1)
	st.mu.Unlock()

	go func() {
		defer st.wg.Done()
		defer cancel()
		// The id is released before the response is written: the client
		// may reuse it as soon as it has the response.
		forget := func() {
			st.mu.Lock()
			if st.inflight[m.idKey] == req {
				delete(st.inflight, m.idKey)
			}
			st.mu.Unlock()
		}
		if err := g.acquire(ctx); err != nil {
			g.unadmit()
			forget()
			return
		}
		rctx, end := sess.begin(ctx)
		notify := func(b []byte) {
			if !req.cancelled.Load() {
				st.write(b)
			}
		}
		res, rerr := st.srv.serve(rctx, st.conn, m, notify, false)
		end()
		g.release()
		forget()
		if req.cancelled.Load() || ctx.Err() != nil {
			return
		}
		if rerr != nil {
			st.write(encodeError(m.id, rerr))
			return
		}
		st.write(encodeResult(m.id, res))
	}()
}

// refuse answers a request refused by the concurrency gate.
func (st *stdioConn) refuse(m *message) {
	res, rerr := st.srv.serve(context.Background(), st.conn, m, nil, true)
	if rerr != nil {
		st.write(encodeError(m.id, rerr))
		return
	}
	st.write(encodeResult(m.id, res))
}

func (st *stdioConn) notification(m *message) {
	switch m.method {
	case "notifications/cancelled":
		raw, ok := m.p["requestId"]
		if !ok {
			return
		}
		_, key, err := parseID(raw)
		if err != nil {
			return
		}
		st.mu.Lock()
		req := st.inflight[key]
		st.mu.Unlock()
		if req != nil {
			req.cancelled.Store(true)
			req.cancel()
		}
	}
	// notifications/initialized and unknown notifications: nothing to do.
}
