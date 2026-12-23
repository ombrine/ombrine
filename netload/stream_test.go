package netload

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// streamServer serves /doc as a head, a pause, then the rest, optionally
// gzip-encoded with a flush after the head.
func streamServer(t *testing.T, pause time.Duration) (*httptest.Server, string) {
	brBody := readTestdata(t, "html.br")
	brZstBody := readTestdata(t, "html.br.zst")
	head := "<!DOCTYPE html><html><head><title>x</title></head><body>" + strings.Repeat("a", 3000)
	tail := strings.Repeat("<p>tail</p>", 2000) + "</body></html>"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/r":
			http.Redirect(w, r, "/doc", http.StatusFound)
			return
		case "/br":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Encoding", "br")
			w.Write(brBody)
			return
		case "/brzst":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Encoding", "br, zstd")
			w.Write(brZstBody)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Query().Has("cache") {
			w.Header().Set("Cache-Control", "max-age=600")
		}
		var out io.Writer = w
		var zw *gzip.Writer
		if r.URL.Query().Has("gz") {
			w.Header().Set("Content-Encoding", "gzip")
			zw = gzip.NewWriter(w)
			out = zw
		}
		io.WriteString(out, head)
		if zw != nil {
			zw.Flush()
		}
		w.(http.Flusher).Flush()
		select {
		case <-time.After(pause):
		case <-r.Context().Done():
			return
		}
		io.WriteString(out, tail)
		if zw != nil {
			zw.Close()
		}
	}))
	t.Cleanup(srv.Close)
	return srv, head + tail
}

func TestFetchStream(t *testing.T) {
	srv, want := streamServer(t, 300*time.Millisecond)
	for _, q := range []string{"/doc", "/doc?gz", "/r"} {
		l := NewLoader()
		start := time.Now()
		resp, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+q), Dest: DestDocument})
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if d := time.Since(start); d > 250*time.Millisecond || st == nil {
			t.Fatalf("%s: FetchStream returned after %v, stream %v: it waited for the whole body", q, d, st != nil)
		}
		if resp.ContentType != "text/html" || resp.Header.Get("Content-Encoding") != "" {
			t.Errorf("%s: type %q, Content-Encoding %q", q, resp.ContentType, resp.Header.Get("Content-Encoding"))
		}
		rest, err := st.ReadAll()
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if got := string(resp.Body) + string(rest); got != want {
			t.Errorf("%s: body mismatch (%d bytes, want %d)", q, len(got), len(want))
		}
		if q == "/r" && (!resp.Redirected || !strings.HasSuffix(resp.URL.Path, "/doc")) {
			t.Errorf("redirect: final URL %v", resp.URL)
		}
	}
}

// A streamed body is held to the body limit, and the fetch timeout keeps
// running while it streams.
func TestFetchStreamLimits(t *testing.T) {
	srv, _ := streamServer(t, 100*time.Millisecond)
	l := NewLoader()
	_, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+"/doc?gz"), Dest: DestDocument, MaxBodySize: 10000})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReadAll(); !errors.Is(err, ErrTooLarge) {
		t.Errorf("over the limit: err = %v, want ErrTooLarge", err)
	}
	srv2, _ := streamServer(t, 5*time.Second)
	l2 := NewLoader()
	l2.Timeout = 300 * time.Millisecond
	start := time.Now()
	_, st, err = l2.FetchStream(context.Background(), Request{URL: mustURL(t, srv2.URL+"/doc"), Dest: DestDocument})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReadAll(); err == nil || time.Since(start) > 2*time.Second {
		t.Errorf("stalled stream: err = %v after %v, want the fetch timeout", err, time.Since(start))
	}
	// a compression bomb fails like in Fetch
	bomb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		zw.Write(bytes.Repeat([]byte{'a'}, 40<<20))
		zw.Close()
	}))
	t.Cleanup(bomb.Close)
	_, st, err = NewLoader().FetchStream(context.Background(), Request{URL: mustURL(t, bomb.URL), Dest: DestDocument})
	if err == nil && st != nil {
		_, err = st.ReadAll()
	}
	if !errors.Is(err, ErrDecompressionBomb) {
		t.Errorf("gzip bomb: err = %v, want ErrDecompressionBomb", err)
	}
}

// A complete streamed body is cached as Fetch would cache it; bodies
// that cannot be decoded incrementally come back whole.
func TestFetchStreamCacheAndWhole(t *testing.T) {
	srv, want := streamServer(t, 50*time.Millisecond)
	l := NewLoader()
	resp, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+"/doc?cache"), Dest: DestDocument})
	if err != nil || st == nil {
		t.Fatalf("err %v stream %v", err, st != nil)
	}
	st.ReadAll()
	r2, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/doc?cache"), Dest: DestDocument})
	if err != nil || !r2.FromCache || string(r2.Body) != want {
		t.Errorf("second fetch: err %v fromCache %v len %d (want %d)", err, r2 != nil && r2.FromCache, len(r2.Body), len(want))
	}
	resp, st, err = l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+"/doc?cache"), Dest: DestDocument})
	if err != nil || st != nil || string(resp.Body) != want {
		t.Errorf("cache hit: err %v stream %v", err, st != nil)
	}
	raw := readTestdata(t, "html.raw")
	resp, st, err = l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+"/br"), Dest: DestDocument})
	if err != nil || st == nil {
		t.Fatalf("br: err %v stream %v", err, st != nil)
	}
	if rest, err := st.ReadAll(); err != nil || !bytes.Equal(append(resp.Body, rest...), raw) {
		t.Errorf("br: err %v, body mismatch", err)
	}
	// nested codings are read whole
	resp, st, err = l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+"/brzst"), Dest: DestDocument})
	if err != nil || st != nil || !bytes.Equal(resp.Body, raw) {
		t.Errorf("br, zstd: err %v stream %v", err, st != nil)
	}
}

// br and zstd documents stream: the part the server flushed before a
// pause is handed over before the rest arrives; bombs and truncation
// behave as with gzip.
func TestFetchStreamBrotliZstd(t *testing.T) {
	head, rest := readTestdata(t, "flush.head.txt"), readTestdata(t, "flush.rest.txt")
	parts := map[string][2][]byte{
		"br":   {readTestdata(t, "flush.part1.br"), readTestdata(t, "flush.part2.br")},
		"zstd": {readTestdata(t, "flush.head.zst"), readTestdata(t, "flush.rest.zst")},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enc := strings.TrimPrefix(r.URL.Path, "/")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if strings.HasSuffix(enc, "bomb") {
			enc = strings.TrimSuffix(enc, "bomb")
			w.Header().Set("Content-Encoding", enc)
			b := map[string]string{"br": "zeros40m.br", "zstd": "zeros40m.zst"}[enc]
			w.Write(readTestdata(t, b))
			return
		}
		cut := strings.HasSuffix(enc, "cut")
		enc = strings.TrimSuffix(enc, "cut")
		w.Header().Set("Content-Encoding", enc)
		p := parts[enc]
		w.Write(p[0])
		w.(http.Flusher).Flush()
		select {
		case <-time.After(400 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		if cut {
			w.Write(p[1][:len(p[1])/2])
			return
		}
		w.Write(p[1])
	}))
	t.Cleanup(srv.Close)
	for _, enc := range []string{"br", "zstd"} {
		l := NewLoader()
		start := time.Now()
		resp, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+"/"+enc), Dest: DestDocument})
		if err != nil || st == nil {
			t.Fatalf("%s: err %v stream %v", enc, err, st != nil)
		}
		if d := time.Since(start); d > 300*time.Millisecond {
			t.Errorf("%s: FetchStream took %v: the flushed head did not stream", enc, d)
		}
		got := append([]byte(nil), resp.Body...)
		for len(got) < len(head) {
			b, err := st.Next()
			if err != nil {
				t.Fatalf("%s: %v", enc, err)
			}
			got = append(got, b...)
		}
		if d := time.Since(start); d > 300*time.Millisecond {
			t.Errorf("%s: the head took %v", enc, d)
		}
		more, err := st.ReadAll()
		if err != nil {
			t.Fatalf("%s: %v", enc, err)
		}
		if got = append(got, more...); !bytes.Equal(got, append(append([]byte(nil), head...), rest...)) {
			t.Errorf("%s: body mismatch (%d bytes)", enc, len(got))
		}

		// a truncated body ends as if complete with what arrived
		resp, st, err = l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+"/"+enc+"cut"), Dest: DestDocument})
		if err != nil || st == nil {
			t.Fatalf("%s cut: err %v stream %v", enc, err, st != nil)
		}
		more, err = st.ReadAll()
		all := append(append([]byte(nil), resp.Body...), more...)
		if err != nil || len(all) < len(head) || !bytes.HasPrefix(append(append([]byte(nil), head...), rest...), all) {
			t.Errorf("%s cut: err %v, %d bytes", enc, err, len(all))
		}

		// a bomb fails with ErrDecompressionBomb (ratio) or ErrTooLarge
		_, st, err = l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+"/"+enc+"bomb"), Dest: DestDocument})
		if err == nil && st != nil {
			_, err = st.ReadAll()
		}
		if !errors.Is(err, ErrDecompressionBomb) {
			t.Errorf("%s bomb: err = %v, want ErrDecompressionBomb", enc, err)
		}
		_, st, err = l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+"/"+enc+"bomb"), Dest: DestDocument, MaxBodySize: 1 << 20})
		if err == nil && st != nil {
			_, err = st.ReadAll()
		}
		if !errors.Is(err, ErrTooLarge) && !errors.Is(err, ErrDecompressionBomb) {
			t.Errorf("%s bomb, 1 MiB limit: err = %v", enc, err)
		}
	}
}

// TextDecoder gives the same text as decoding the whole stream, however
// the bytes are split.
func TestTextDecoderChunks(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
	}{
		{"UTF-8", []byte("\xef\xbb\xbfh\xc3\xa9llo \xe2\x82\xac \xf0\x9f\x98\x80 bad\xff\xc3 end\xe2\x82")},
		{"windows-1252", []byte("caf\xe9 \x80 \x81")},
		{"Shift_JIS", []byte("\x82\xa0\x82\xa2 \x93\xfa\x96\x7b \x82")},
		{"UTF-16LE", []byte("\xff\xfeh\x00i\x00=\xd8\x00\xde")},
		{"replacement", []byte("abc")},
	}
	for _, c := range cases {
		want, err := decodeWith(c.in, c.name)
		if err != nil {
			t.Fatal(err)
		}
		for step := 1; step <= len(c.in); step++ {
			d := NewTextDecoder(c.name)
			var got strings.Builder
			for i := 0; i < len(c.in); i += step {
				j := min(i+step, len(c.in))
				got.WriteString(d.Decode(c.in[i:j], j == len(c.in)))
			}
			if got.String() != want {
				t.Errorf("%s step %d: %q, want %q", c.name, step, got.String(), want)
			}
		}
	}
}
