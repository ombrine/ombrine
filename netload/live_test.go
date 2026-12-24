package netload

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// liveServer sends n events, pause apart, each flushed on its own
// (optionally gzip-encoded with a flush per event).
func liveServer(t *testing.T, n int, pause time.Duration) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		var out io.Writer = w
		var zw *gzip.Writer
		if r.URL.Query().Has("gz") {
			w.Header().Set("Content-Encoding", "gzip")
			zw = gzip.NewWriter(w)
			out = zw
		}
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		for i := 0; i < n; i++ {
			select {
			case <-time.After(pause):
			case <-r.Context().Done():
				return
			}
			io.WriteString(out, "data: "+strconv.Itoa(i)+"\n\n")
			if zw != nil {
				zw.Flush()
			}
			w.(http.Flusher).Flush()
		}
		if zw != nil {
			zw.Close()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A live FetchStream returns at the headers and yields each small chunk
// as it arrives, not after a sniffing prefix.
func TestLiveStreamReturnsAtHeaders(t *testing.T) {
	srv := liveServer(t, 3, 200*time.Millisecond)
	for _, q := range []string{"/", "/?gz"} {
		l := NewLoader()
		start := time.Now()
		resp, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+q), Live: true})
		if err != nil || st == nil {
			t.Fatalf("%s: FetchStream: %v (stream %v)", q, err, st != nil)
		}
		if d := time.Since(start); d > 150*time.Millisecond || len(resp.Body) != 0 {
			t.Fatalf("%s: returned after %v with %d body bytes: it waited for the body", q, d, len(resp.Body))
		}
		var got []string
		for {
			b, err := st.Next()
			if len(b) > 0 {
				got = append(got, string(b))
				if len(got) == 1 && time.Since(start) > 350*time.Millisecond {
					t.Errorf("%s: first event after %v", q, time.Since(start))
				}
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("%s: Next: %v", q, err)
			}
		}
		if s := strings.Join(got, ""); s != "data: 0\n\ndata: 1\n\ndata: 2\n\n" || len(got) < 3 {
			t.Errorf("%s: chunks %q", q, got)
		}
		st.Close()
	}
}

// The fetch timeout covers only the wait for the headers of a live body.
func TestLiveStreamOutlivesTimeout(t *testing.T) {
	srv := liveServer(t, 6, 80*time.Millisecond)
	l := NewLoader()
	l.Timeout = 200 * time.Millisecond
	resp, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL), Live: true})
	if err != nil || st == nil {
		t.Fatalf("FetchStream: %v", err)
	}
	b, err := readAllStream(resp, st)
	if err != nil || bytes.Count(b, []byte("\n\n")) != 6 {
		t.Fatalf("body %q, err %v (the timeout cut the live body)", b, err)
	}
	// without Live the same request times out
	resp, st, err = l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL)})
	if err == nil {
		_, err = readAllStream(resp, st)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("non-live stream: err %v, want a timeout", err)
	}
}

func TestLiveHeadersTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	l := NewLoader()
	l.Timeout = 150 * time.Millisecond
	start := time.Now()
	_, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL), Live: true})
	if st != nil || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatalf("err %v after %v, want ErrTimeout", err, time.Since(start))
	}
}

// A live body cut short by the network is an error, not a complete body.
func TestLiveTruncated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.Write(make([]byte, 100))
		w.(http.Flusher).Flush()
		if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
			c.Close()
		}
	}))
	defer srv.Close()
	resp, st, err := NewLoader().FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL), Live: true})
	if err != nil || st == nil {
		t.Fatalf("FetchStream: %v", err)
	}
	if _, err := readAllStream(resp, st); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("err %v, want io.ErrUnexpectedEOF", err)
	}
}

// The destination's default body limit does not cap a live body (its
// consumer bounds what it keeps); an explicit MaxBodySize does.
func TestLiveLimit(t *testing.T) {
	const size = 64 << 10
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(size))
		w.Write(make([]byte, size))
	}))
	defer srv.Close()
	l := NewLoader()
	l.MaxBodySize = 16 << 10
	resp, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL), Live: true})
	if err != nil {
		t.Fatalf("FetchStream: %v", err)
	}
	if b, err := readAllStream(resp, st); err != nil || len(b) != size {
		t.Errorf("live: %d bytes, err %v", len(b), err)
	}
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL)}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("Fetch: err %v, want ErrTooLarge", err)
	}
	resp, st, err = l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL), Live: true, MaxBodySize: 32 << 10})
	if err == nil {
		_, err = readAllStream(resp, st)
	}
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("live with MaxBodySize: err %v, want ErrTooLarge", err)
	}
}
