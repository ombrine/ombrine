package netload

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

// tapObserver records every fetch's streamed chunks and end (the agent
// recorder's use of StreamObserver).
type tapObserver struct {
	mu       sync.Mutex
	done     int
	calls    []bool // ObserveStream's streamed argument, per response
	body     []byte
	end      error
	ends     int
	panicTap bool
}

func (o *tapObserver) ObserveFetch(ctx context.Context, req *Request) (func(*Response, error), error) {
	return func(*Response, error) { o.mu.Lock(); o.done++; o.mu.Unlock() }, nil
}

func (o *tapObserver) ObserveStream(resp *Response, streamed bool) func([]byte, error) {
	o.mu.Lock()
	o.calls = append(o.calls, streamed)
	o.mu.Unlock()
	return func(b []byte, err error) {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.panicTap {
			panic("observer bug")
		}
		if err != nil {
			o.end, o.ends = err, o.ends+1
			return
		}
		o.body = append(o.body, b...)
	}
}

func TestStreamObserver(t *testing.T) {
	srv, want := streamServer(t, 100*time.Millisecond)
	for _, q := range []string{"/doc", "/doc?gz"} {
		o := &tapObserver{}
		l := NewLoader()
		l.Observer = o
		resp, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+q), Dest: DestDocument})
		if err != nil || st == nil {
			t.Fatalf("%s: %v, stream %v", q, err, st != nil)
		}
		rest, err := st.ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		o.mu.Lock()
		if string(resp.Body)+string(o.body) != want || string(o.body) != string(rest) || o.ends != 1 || !errors.Is(o.end, io.EOF) ||
			len(o.calls) != 1 || !o.calls[0] || o.done != 1 {
			t.Errorf("%s: tap saw %d bytes (want %d), ends %d (%v), calls %v", q, len(o.body), len(rest), o.ends, o.end, o.calls)
		}
		o.mu.Unlock()
	}

	// closed early: the end is io.ErrClosedPipe, once
	o := &tapObserver{}
	l := NewLoader()
	l.Observer = o
	_, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+"/doc"), Dest: DestDocument})
	if err != nil || st == nil {
		t.Fatal(err)
	}
	st.Close()
	st.Close()
	if o.ends != 1 || !errors.Is(o.end, io.ErrClosedPipe) {
		t.Errorf("early close: ends %d (%v)", o.ends, o.end)
	}

	// a whole body: ObserveStream says so, and no tap runs
	o = &tapObserver{}
	l = NewLoader()
	l.Observer = o
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/doc"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	if len(o.calls) != 1 || o.calls[0] || o.ends != 0 {
		t.Errorf("whole body: calls %v, ends %d", o.calls, o.ends)
	}

	// a panicking tap does not break the stream
	o = &tapObserver{panicTap: true}
	l = NewLoader()
	l.Observer = o
	resp, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+"/doc"), Dest: DestDocument})
	if err != nil || st == nil {
		t.Fatal(err)
	}
	if rest, err := st.ReadAll(); err != nil || string(resp.Body)+string(rest) != want {
		t.Errorf("panicking tap: %v, %d bytes", err, len(resp.Body)+len(rest))
	}
}
