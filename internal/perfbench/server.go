//go:build linux

package perfbench

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// RecordUA is the User-Agent sent upstream while recording (a current
// desktop Chrome, so sites serve their normal desktop pages to both
// browsers' requests).
const RecordUA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36"

// Server serves an archive over HTTPS and HTTP on loopback; in record
// mode it fetches what the archive lacks from the real site and adds it.
type Server struct {
	Archive *Archive
	ca      *CA

	record atomic.Bool  // fill misses from the live site
	live   atomic.Bool  // always fetch live (last response wins)
	by     atomic.Value // string: who records
	off    atomic.Int64 // determinism clock offset (ms)

	tlsLn, httpLn net.Listener
	srvs          []*http.Server
	upstream      *http.Client

	mu        sync.Mutex
	requests  int
	misses    []string
	nmiss     int
	fetchErr  int
	exactHits int
	fuzzyHits int
}

// NewServer starts a server for a. Close it when done.
func NewServer(a *Archive, ca *CA) (*Server, error) {
	s := &Server{Archive: a, ca: ca}
	s.by.Store("")
	s.SetRunStart(time.Now())
	var err error
	if s.tlsLn, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
		return nil, err
	}
	if s.httpLn, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
		s.tlsLn.Close()
		return nil, err
	}
	quiet := log.New(io.Discard, "", 0)
	ts := &http.Server{Handler: s, ErrorLog: quiet, ReadHeaderTimeout: 30 * time.Second,
		TLSConfig: &tls.Config{GetCertificate: ca.GetCertificate, NextProtos: []string{"h2", "http/1.1"}}}
	hs := &http.Server{Handler: s, ErrorLog: quiet, ReadHeaderTimeout: 30 * time.Second}
	s.srvs = []*http.Server{ts, hs}
	go ts.ServeTLS(s.tlsLn, "", "")
	go hs.Serve(s.httpLn)
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ForceAttemptHTTP2:     true,
		DisableCompression:    true,
		MaxIdleConnsPerHost:   6,
	}
	s.upstream = &http.Client{Transport: tr, Timeout: 60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return s, nil
}

// TLSAddr and HTTPAddr are the listening addresses (127.0.0.1:port).
func (s *Server) TLSAddr() string  { return s.tlsLn.Addr().String() }
func (s *Server) HTTPAddr() string { return s.httpLn.Addr().String() }

// Recording modes.
const (
	ModeReplay = iota // archive only; misses are 404
	ModeFill          // archive first, misses fetched live and added
	ModeLive          // every request fetched live; the last response wins
)

// SetMode sets the recording mode; by names the browser whose requests
// are recorded.
func (s *Server) SetMode(mode int, by string) {
	s.record.Store(mode == ModeFill)
	s.live.Store(mode == ModeLive)
	s.by.Store(by)
}

// lookup is Archive.Lookup with hit statistics.
func (s *Server) lookup(method string, u *url.URL) *Entry {
	e, exact := s.Archive.LookupExact(method, u)
	if e != nil {
		s.mu.Lock()
		if exact {
			s.exactHits++
		} else {
			s.fuzzyHits++
		}
		s.mu.Unlock()
	}
	return e
}

// SetRunStart fixes the determinism clock: Date in replayed pages reads
// fixedEpoch at t.
func (s *Server) SetRunStart(t time.Time) {
	s.off.Store(fixedEpoch.UnixMilli() - t.UnixMilli())
}

// ServerStats counts requests since the last reset.
type ServerStats struct {
	Requests int      `json:"requests"`
	Exact    int      `json:"exact"`
	Fuzzy    int      `json:"fuzzy"`
	Misses   int      `json:"misses"`
	Missed   []string `json:"missed,omitempty"` // first misses
	FetchErr int      `json:"fetch_errors,omitempty"`
}

// ResetStats returns the counters and clears them.
func (s *Server) ResetStats() ServerStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := ServerStats{Requests: s.requests, Exact: s.exactHits, Fuzzy: s.fuzzyHits, Misses: s.nmiss, Missed: s.misses, FetchErr: s.fetchErr}
	s.requests, s.nmiss, s.misses, s.fetchErr, s.exactHits, s.fuzzyHits = 0, 0, nil, 0, 0, 0
	return st
}

// Close stops the listeners.
func (s *Server) Close() {
	for _, h := range s.srvs {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		h.Shutdown(ctx)
		cancel()
		h.Close()
	}
}

var hopHeaders = []string{"Connection", "Keep-Alive", "Proxy-Connection", "Transfer-Encoding", "Upgrade", "Te", "Trailer"}

// dropped from replayed responses: lengths and codings change, Alt-Svc
// would invite QUIC, CSP would block the determinism script, the others
// would make browsers report to the real site or pin state.
var dropResponse = []string{"Content-Length", "Content-Encoding", "Alt-Svc", "Strict-Transport-Security",
	"Content-Security-Policy", "Content-Security-Policy-Report-Only", "Report-To", "Reporting-Endpoints", "Nel",
	"Expect-Ct", "Public-Key-Pins", "Origin-Agent-Cluster", "Speculation-Rules", "Server-Timing"}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	host := r.Host
	if h, p, err := net.SplitHostPort(host); err == nil && (p == "443" && scheme == "https" || p == "80" && scheme == "http") {
		host = h
	}
	raw := scheme + "://" + host + r.URL.RequestURI()
	u, err := url.Parse(raw)
	if err != nil {
		http.Error(w, "bad url", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.requests++
	s.mu.Unlock()
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "perfbench: no websockets", http.StatusNotFound)
		return
	}
	var e *Entry
	switch {
	case s.live.Load():
		e = s.fetch(r, u)
	default:
		e = s.lookup(r.Method, u)
		if e == nil && s.record.Load() {
			e = s.fetch(r, u)
		}
	}
	if e == nil {
		s.mu.Lock()
		s.nmiss++
		if len(s.misses) < 40 {
			s.misses = append(s.misses, r.Method+" "+raw)
		}
		s.mu.Unlock()
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, "perfbench: not in archive\n")
		return
	}
	s.serveEntry(w, r, e)
}

func (s *Server) serveEntry(w http.ResponseWriter, r *http.Request, e *Entry) {
	h := w.Header()
	for k, vs := range e.Header {
		h[k] = append([]string(nil), vs...)
	}
	for _, k := range hopHeaders {
		h.Del(k)
	}
	for _, k := range dropResponse {
		h.Del(k)
	}
	body := e.Body
	if isHTML(e.Header.Get("Content-Type")) && e.Status == 200 {
		body = injectFirst(body, determinismJS(s.off.Load()))
	}
	status := e.Status
	if status < 100 || status > 999 {
		status = 200
	}
	if status != 204 && status != 304 && status >= 200 {
		h.Set("Content-Length", strconv.Itoa(len(body)))
	}
	w.WriteHeader(status)
	if r.Method != http.MethodHead && status != 204 && status != 304 {
		w.Write(body)
	}
}

func isHTML(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct)), "text/html")
	}
	return mt == "text/html" || mt == "application/xhtml+xml"
}

// fetch performs r against the real site and records the response.
func (s *Server) fetch(r *http.Request, u *url.URL) *Entry {
	var body io.Reader
	if r.Body != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
		body = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, r.Method, u.String(), body)
	if err != nil {
		return nil
	}
	for k, vs := range r.Header {
		req.Header[k] = append([]string(nil), vs...)
	}
	for _, k := range hopHeaders {
		req.Header.Del(k)
	}
	for _, k := range []string{"If-None-Match", "If-Modified-Since", "Range", "If-Range"} {
		req.Header.Del(k)
	}
	req.Header.Set("User-Agent", RecordUA)
	req.Header.Set("Accept-Encoding", "gzip, deflate, br, zstd")
	if req.Header.Get("Accept-Language") == "" || strings.HasPrefix(req.Header.Get("Accept-Language"), "en-US,en;q=0.9") {
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	}
	resp, err := s.upstream.Do(req)
	if err != nil {
		s.mu.Lock()
		s.fetchErr++
		s.mu.Unlock()
		return nil
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxArchiveBody))
	if err != nil {
		s.mu.Lock()
		s.fetchErr++
		s.mu.Unlock()
		return nil
	}
	dec, err := decodeBody(resp.Header.Get("Content-Encoding"), raw)
	if err != nil {
		dec = raw // keep the coded bytes and the header
	} else {
		resp.Header.Del("Content-Encoding")
	}
	resp.Header.Del("Content-Length")
	by, _ := s.by.Load().(string)
	e := &Entry{Method: r.Method, URL: u.String(), Status: resp.StatusCode, Header: resp.Header, Body: dec, By: by}
	if s.live.Load() {
		s.Archive.Put(e)
		return e
	}
	if !s.Archive.Add(e) {
		// a concurrent request recorded it first: serve that one
		if old := s.Archive.Lookup(r.Method, u); old != nil {
			return old
		}
	}
	return e
}

// ChromeReplayArgs are the Chromium flags that send every connection to
// the server and accept its certificates.
func (s *Server) ChromeReplayArgs() []string {
	_, tp, _ := net.SplitHostPort(s.TLSAddr())
	_, hp, _ := net.SplitHostPort(s.HTTPAddr())
	return []string{
		fmt.Sprintf("--host-resolver-rules=MAP *:443 127.0.0.1:%s,MAP *:80 127.0.0.1:%s,MAP * ~NOTFOUND,EXCLUDE localhost", tp, hp),
		"--ignore-certificate-errors",
		"--disable-quic",
		"--disable-component-update",
		"--no-pings",
		"--disable-features=Translate,MediaRouter,OptimizationHints,AutofillServerCommunication,HttpsUpgrades,HttpsFirstBalancedModeAutoEnable,PrivacySandboxSettings4,InterestFeedContentSuggestions,CertificateTransparencyComponentUpdater,DialMediaRouteProvider,IsolateOrigins,site-per-process",
		// one renderer for the page and its cross-site iframes, like our engine; with
		// site isolation, an out-of-process iframe's network events go to a target we do
		// not attach to and its document request looked in flight until it expired
		"--disable-site-isolation-trials",
	}
}
