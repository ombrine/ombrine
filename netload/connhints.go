package netload

import (
	"crypto/tls"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
)

// Multiplexing hints for request schedulers.
//
// A scheduler that caps requests per host (six, as for HTTP/1.1 in
// Chrome) wastes round trips on HTTP/2 servers, which take many
// concurrent streams on one connection. The loader records the origins
// it has negotiated h2 with (ALPN at connection time, or the protocol
// of a response) so schedulers can lift the cap for them.

const maxMuxHosts = 4096

type muxHosts struct {
	mu sync.Mutex
	m  map[string]struct{}
}

func muxKey(scheme, host string) string {
	return strings.ToLower(scheme) + "://" + strings.ToLower(host)
}

func (h *muxHosts) add(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.m[key]; ok {
		return
	}
	if h.m == nil || len(h.m) >= maxMuxHosts {
		h.m = make(map[string]struct{}) // a hint: forgetting is harmless
	}
	h.m[key] = struct{}{}
}

func (h *muxHosts) has(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.m[key]
	return ok
}

// Multiplexed reports whether requests to u's origin (scheme and host,
// with port) have been seen going over HTTP/2: a scheduler may then run
// many of them at once. It is a hint (the server may change); false for
// unknown origins.
func (l *Loader) Multiplexed(u *url.URL) bool {
	if u == nil {
		return false
	}
	return l.mux.has(muxKey(u.Scheme, u.Host))
}

// muxTrace wraps t so a connection that negotiated h2 marks u's origin
// as multiplexed as soon as the request gets it (before the response).
func (l *Loader) muxTrace(t *httptrace.ClientTrace, u *url.URL) *httptrace.ClientTrace {
	key := muxKey(u.Scheme, u.Host)
	got := t.GotConn
	t.GotConn = func(ci httptrace.GotConnInfo) {
		if got != nil {
			got(ci)
		}
		if tc, ok := ci.Conn.(interface{ ConnectionState() tls.ConnectionState }); ok && tc.ConnectionState().NegotiatedProtocol == "h2" {
			l.mux.add(key)
		}
	}
	return t
}
