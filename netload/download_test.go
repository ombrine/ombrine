package netload

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func readAllStream(resp *Response, st *Stream) ([]byte, error) {
	body := append([]byte(nil), resp.Body...)
	if st == nil {
		return body, nil
	}
	rest, err := st.ReadAll()
	return append(body, rest...), err
}

// A navigation response that becomes a download outlives the fetch
// timeout and the document body limit once promoted.
func TestContinueAsDownload(t *testing.T) {
	const size = 300 << 10
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Length", strconv.Itoa(size))
		w.Write(make([]byte, 20<<10))
		w.(http.Flusher).Flush()
		time.Sleep(300 * time.Millisecond) // longer than the fetch timeout
		w.Write(make([]byte, size-20<<10))
	}))
	defer srv.Close()
	l := NewLoader()
	l.Timeout = 150 * time.Millisecond
	l.MaxBodySize = 100 << 10 // smaller than the file: streamed anyway
	resp, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+"/f.zip"), Dest: DestDocument})
	if err != nil || st == nil {
		t.Fatalf("FetchStream: %v (stream %v)", err, st != nil)
	}
	if !st.ContinueAsDownload(1 << 30) {
		t.Fatal("ContinueAsDownload refused")
	}
	body, err := readAllStream(resp, st)
	if err != nil || len(body) != size {
		t.Fatalf("download body %d bytes, err %v", len(body), err)
	}

	// without promotion the same response fails (timeout or size)
	resp, st, err = l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+"/f.zip"), Dest: DestDocument})
	if err != nil || st == nil {
		t.Fatalf("FetchStream: %v", err)
	}
	_, err = readAllStream(resp, st)
	if err == nil {
		t.Fatal("unpromoted stream read past the limits")
	}
	if errors.Is(err, context.Canceled) {
		t.Errorf("timeout reported as cancellation: %v", err)
	}
}

func TestContinueAsDownloadAfterTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(make([]byte, 20<<10))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	l := NewLoader()
	l.Timeout = 100 * time.Millisecond
	_, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL), Dest: DestDocument})
	if err != nil || st == nil {
		t.Fatalf("FetchStream: %v", err)
	}
	defer st.Close()
	time.Sleep(250 * time.Millisecond)
	if st.ContinueAsDownload(1 << 30) {
		t.Error("promoted a stream whose timeout expired")
	}
	_, err = st.Next()
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		t.Errorf("err %v, want a deadline error", err)
	}
}

// A promoted stream reports a truncated body as io.ErrUnexpectedEOF.
func TestDownloadTruncated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", "100000")
		w.Write(make([]byte, 40000))
		w.(http.Flusher).Flush()
		hj, _ := w.(http.Hijacker)
		c, _, err := hj.Hijack()
		if err == nil {
			c.Close()
		}
	}))
	defer srv.Close()
	l := NewLoader()
	for _, download := range []bool{false, true} {
		req := Request{URL: mustURL(t, srv.URL), Dest: DestDocument}
		if download {
			req.Download, req.MaxBodySize = true, 1<<30
		}
		resp, st, err := l.FetchStream(context.Background(), req)
		if err != nil || st == nil {
			t.Fatalf("FetchStream: %v", err)
		}
		_, err = readAllStream(resp, st)
		if download != errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("download=%v: err %v", download, err)
		}
	}
	// promotion makes a navigation stream strict too
	resp, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL), Dest: DestDocument})
	if err != nil || st == nil {
		t.Fatalf("FetchStream: %v", err)
	}
	st.ContinueAsDownload(1 << 30)
	if _, err := readAllStream(resp, st); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("promoted: err %v", err)
	}
}

// Download requests: identity encoding, Range passed through, no cache,
// no fetch timeout.
func TestDownloadRequest(t *testing.T) {
	var hits atomic.Int32
	var lastAE, lastRange atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		lastAE.Store(r.Header.Get("Accept-Encoding"))
		lastRange.Store(r.Header.Get("Range"))
		w.Header().Set("Cache-Control", "max-age=3600")
		w.Header().Set("Content-Type", "application/octet-stream")
		if r.URL.Path == "/gz" {
			w.Header().Set("Content-Encoding", "gzip")
			zw := gzip.NewWriter(w)
			zw.Write([]byte(strings.Repeat("x", 1000)))
			zw.Close()
			return
		}
		data := strings.Repeat("0123456789", 1000)
		if rg := r.Header.Get("Range"); rg == "bytes=5000-" {
			w.Header().Set("Content-Range", "bytes 5000-9999/10000")
			w.WriteHeader(http.StatusPartialContent)
			io.WriteString(w, data[5000:])
			return
		}
		time.Sleep(150 * time.Millisecond)
		io.WriteString(w, data)
	}))
	defer srv.Close()
	l := NewLoader()
	l.Timeout = 50 * time.Millisecond
	get := func(path string, h http.Header) (*Response, []byte, error) {
		resp, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+path), Dest: DestDocument,
			Download: true, MaxBodySize: 1 << 30, Header: h})
		if err != nil {
			return nil, nil, err
		}
		b, err := readAllStream(resp, st)
		return resp, b, err
	}
	resp, b, err := get("/f", nil)
	if err != nil || len(b) != 10000 || resp.Status != 200 {
		t.Fatalf("download: %v, %d bytes", err, len(b))
	}
	if ae := lastAE.Load(); ae != "identity" {
		t.Errorf("Accept-Encoding %q", ae)
	}
	resp, b, err = get("/f", http.Header{"Range": {"bytes=5000-"}})
	if err != nil || resp.Status != 206 || len(b) != 5000 || lastRange.Load() != "bytes=5000-" {
		t.Fatalf("range: %v status %v, %d bytes, Range %v", err, resp.Status, len(b), lastRange.Load())
	}
	n := hits.Load()
	if _, _, err := get("/f", nil); err != nil || hits.Load() != n+1 {
		t.Errorf("download served from cache (hits %d -> %d) %v", n, hits.Load(), err)
	}
	// the server may still encode: decoded as usual
	if _, b, err := get("/gz", nil); err != nil || string(b) != strings.Repeat("x", 1000) {
		t.Errorf("gzip download: %v %q", err, b)
	}
}
