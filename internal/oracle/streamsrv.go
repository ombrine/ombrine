//go:build linux

package oracle

// Streaming test endpoints of the oracle server (used by the
// js/eventsource-* and js/fetch-streaming cases): server-sent event
// streams with reconnections, and a chunked body whose second part waits
// for the client.
//
//	/oracle/sse/<scenario>?k=<key>   event streams; k separates the
//	                                 connection counts of one page load
//	/oracle/chunked?k=<key>          "first", then (after
//	                                 /oracle/chunked-release?k=<key> or 5 s)
//	                                 "second:released" / "second:timeout"
//
// Every handler is bounded in time (no stream stays open longer than
// streamMaxHold) and the per-key state is capped.

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	streamMaxHold = 10 * time.Second
	streamMaxKeys = 1000
)

type streamState struct {
	mu      sync.Mutex
	conns   map[string]int           // key+scenario -> connections
	release map[string]chan struct{} // chunked keys
}

var streams = &streamState{conns: map[string]int{}, release: map[string]chan struct{}{}}

// connect counts a connection of key and returns its number (1-based).
func (s *streamState) connect(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.conns) >= streamMaxKeys {
		s.conns = map[string]int{}
	}
	s.conns[key]++
	return s.conns[key]
}

func (s *streamState) releaseChan(key string) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.release) >= streamMaxKeys {
		s.release = map[string]chan struct{}{}
	}
	ch := s.release[key]
	if ch == nil {
		ch = make(chan struct{})
		s.release[key] = ch
	}
	return ch
}

// serveStream handles /oracle/sse/ and /oracle/chunked*; false: not one
// of them.
func serveStream(w http.ResponseWriter, r *http.Request, p string) bool {
	key := r.URL.Query().Get("k")
	if len(key) > 64 {
		key = key[:64]
	}
	switch {
	case strings.HasPrefix(p, "/oracle/sse/"):
		serveSSE(w, r, strings.TrimPrefix(p, "/oracle/sse/"), key)
	case p == "/oracle/chunked":
		ch := streams.releaseChan(key)
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "first")
		w.(http.Flusher).Flush()
		how := "released"
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			how = "timeout"
		case <-r.Context().Done():
			return true
		}
		fmt.Fprint(w, "second:"+how)
	case p == "/oracle/chunked-release":
		ch := streams.releaseChan(key)
		streams.mu.Lock()
		select {
		case <-ch:
		default:
			close(ch)
		}
		streams.mu.Unlock()
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "ok")
	default:
		return false
	}
	return true
}

// hold keeps a stream open until the client goes away (bounded).
func hold(r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(streamMaxHold):
	}
}

func serveSSE(w http.ResponseWriter, r *http.Request, scenario, key string) {
	n := streams.connect(key + "/" + scenario)
	flush := func() { w.(http.Flusher).Flush() }
	sse := func() {
		w.Header().Set("Content-Type", "text/event-stream")
	}
	switch scenario {
	case "basic":
		// events of every kind, then the end of the stream; the second
		// connection echoes Last-Event-ID
		sse()
		if n == 1 {
			fmt.Fprint(w, "\xef\xbb\xbf: a comment\nretry: 50\n\ndata: one\n\nevent: named\ndata: two\r\ndata: lines\r\n\r\n"+
				"id: 42\ndata: three\n\nid: bad\x00id\ndata: four\r\rdata\n\nevent: \ndata: empty type\n\nfoo: bar\ndata:five\n\n"+
				"data: caf\xc3\xa9 \xe2\x82\xac\n\ndata: unfinished")
			flush()
			return
		}
		fmt.Fprintf(w, "data: again %s %d\n\n", r.Header.Get("Last-Event-ID"), n)
		flush()
		hold(r)
	case "split":
		sse()
		w.WriteHeader(200)
		flush()
		for _, part := range []string{"da", "ta: sp", "lit\r", "\n", "\nid: 7", "\n\ndata: x\n\n"} {
			time.Sleep(20 * time.Millisecond)
			fmt.Fprint(w, part)
			flush()
		}
		hold(r)
	case "idreset":
		// an empty id resets the last event ID
		sse()
		if n == 1 {
			fmt.Fprint(w, "retry: 30\nid: 5\ndata: a\n\nid\ndata: b\n\n")
			flush()
			return
		}
		fmt.Fprintf(w, "data: header=%q\n\n", r.Header.Get("Last-Event-ID"))
		flush()
		hold(r)
	case "headers":
		sse()
		fmt.Fprintf(w, "data: %s|%s\n\n", r.Header.Get("Accept"), r.Header.Get("Cache-Control"))
		flush()
		hold(r)
	case "redirect":
		http.Redirect(w, r, "/oracle/sse/headers?k="+key, http.StatusFound)
	case "404":
		w.WriteHeader(404)
	case "204":
		sse()
		w.WriteHeader(204)
	case "plain":
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "data: x\n\n")
	case "count":
		// reports how many times this key connected (no reconnection
		// after a failure)
		w.Header().Set("Content-Type", "text/plain")
		streams.mu.Lock()
		var parts []string
		for _, s := range []string{"404", "204", "plain"} {
			parts = append(parts, fmt.Sprintf("%s=%d", s, streams.conns[key+"/"+s]))
		}
		streams.mu.Unlock()
		fmt.Fprint(w, strings.Join(parts, ","))
	default:
		http.NotFound(w, r)
	}
}
