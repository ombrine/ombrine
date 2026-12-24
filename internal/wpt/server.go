//go:build linux

package wpt

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/textproto"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// maxServedFile caps a static file the server reads into memory.
const maxServedFile = 64 << 20

// Server is a minimal pure-Go substitute for wptserve: it serves a WPT
// checkout on loopback ports (two HTTP, two HTTPS) for every WPT host
// name, with .headers files, .sub. substitution, ?pipe=, the .any.js /
// .window.js / .worker.js wrappers, a replaced testharnessreport.js and a
// few Python handlers reimplemented in Go (handlers.go).
type Server struct {
	Root  string
	hosts *hostConfig

	token    string // console prefix of the result channel
	servers  []*http.Server
	tlsRoots *x509.CertPool

	// connTests maps the client-side port of a loopback connection to the
	// test that dialed it (attribution of requests to tests).
	connTests sync.Map // int -> *testCtx

	stash *stash
}

// testCtx collects per-test server-side observations.
type testCtx struct {
	id      string
	mu      sync.Mutex
	missing map[string]bool // unsupported handlers requested
	first   time.Time       // when the first unsupported handler was requested
	ports   []int
}

// missingSince returns when the test first requested an unsupported
// handler (zero if never).
func (tc *testCtx) missingSince() time.Time {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.first
}

func (tc *testCtx) noteMissing(p string) {
	if tc == nil {
		return
	}
	tc.mu.Lock()
	if tc.missing == nil {
		tc.missing = map[string]bool{}
		tc.first = time.Now()
	}
	if len(tc.missing) < 50 {
		tc.missing[p] = true
	}
	tc.mu.Unlock()
}

func (tc *testCtx) missingList() []string {
	if tc == nil {
		return nil
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	var out []string
	for k := range tc.missing {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// NewServer starts the server for the WPT checkout at root. ports may be
// zero values for automatic loopback ports; it tries WPT's defaults
// (8000/8001, 8443/8444) first.
func NewServer(root, token string) (*Server, error) {
	if _, err := os.Stat(filepath.Join(root, "resources", "testharness.js")); err != nil {
		return nil, fmt.Errorf("wpt: %s is not a WPT checkout: %v", root, err)
	}
	s := &Server{Root: root, token: token, hosts: &hostConfig{}, stash: newStash()}
	cert, err := tls.LoadX509KeyPair(filepath.Join(root, "tools", "certs", "web-platform.test.pem"),
		filepath.Join(root, "tools", "certs", "web-platform.test.key"))
	if err != nil {
		return nil, fmt.Errorf("wpt: loading WPT certificates: %v", err)
	}
	ca, err := os.ReadFile(filepath.Join(root, "tools", "certs", "cacert.pem"))
	if err != nil {
		return nil, err
	}
	s.tlsRoots = x509.NewCertPool()
	if !s.tlsRoots.AppendCertsFromPEM(ca) {
		return nil, errors.New("wpt: bad cacert.pem")
	}
	listen := func(pref int) (net.Listener, int, error) {
		if pref > 0 {
			if l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", pref)); err == nil {
				return l, pref, nil
			}
		}
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, 0, err
		}
		return l, l.Addr().(*net.TCPAddr).Port, nil
	}
	start := func(pref int, secure bool) (int, error) {
		l, port, err := listen(pref)
		if err != nil {
			return 0, err
		}
		scheme := "http"
		if secure {
			scheme = "https"
		}
		hs := &http.Server{
			Handler:           &portHandler{s: s, scheme: scheme},
			ReadHeaderTimeout: 30 * time.Second,
			MaxHeaderBytes:    1 << 20,
			ErrorLog:          nil,
		}
		hs.ErrorLog = discardLogger()
		if secure {
			hs.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"h2", "http/1.1"}}
			l = tls.NewListener(l, hs.TLSConfig)
		}
		s.servers = append(s.servers, hs)
		go hs.Serve(l)
		return port, nil
	}
	for i, pref := range []int{8000, 8001} {
		p, err := start(pref, false)
		if err != nil {
			s.Close()
			return nil, err
		}
		_ = i
		s.hosts.ports.HTTP = append(s.hosts.ports.HTTP, p)
	}
	for _, pref := range []int{8443, 8444} {
		p, err := start(pref, true)
		if err != nil {
			s.Close()
			return nil, err
		}
		s.hosts.ports.HTTPS = append(s.hosts.ports.HTTPS, p)
	}
	return s, nil
}

// Ports returns the listening ports.
func (s *Server) Ports() Ports { return s.hosts.ports }

// Close stops all listeners.
func (s *Server) Close() {
	for _, hs := range s.servers {
		hs.Close()
	}
}

// URL returns the URL of a test path ("/dom/x.html?v") on the primary
// host, over https when secure.
func (s *Server) URL(p string, secure bool, host string) string {
	if host == "" {
		host = BrowserHost
	}
	if secure {
		return fmt.Sprintf("https://%s:%d%s", host, s.hosts.ports.HTTPS[0], p)
	}
	return fmt.Sprintf("http://%s:%d%s", host, s.hosts.ports.HTTP[0], p)
}

// NewTransport returns an HTTP transport for one test page: every WPT
// host dials loopback, the WPT CA is trusted, and each connection is
// attributed to tc so the server can tell which test requested what.
func (s *Server) NewTransport(tc *testCtx) *http.Transport {
	d := &net.Dialer{Timeout: 5 * time.Second}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if !isWPTHost(host) && host != "127.0.0.1" {
			return nil, &net.DNSError{Err: errNoSuchHost.Error(), Name: host, IsNotFound: true}
		}
		c, err := d.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
		if err != nil {
			return nil, err
		}
		if tc != nil {
			if la, ok := c.LocalAddr().(*net.TCPAddr); ok {
				s.connTests.Store(la.Port, tc)
				tc.mu.Lock()
				tc.ports = append(tc.ports, la.Port)
				tc.mu.Unlock()
			}
		}
		return c, nil
	}
	return &http.Transport{
		DialContext:            dial,
		TLSClientConfig:        &tls.Config{RootCAs: s.tlsRoots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  90 * time.Second,
		MaxIdleConnsPerHost:    6,
		IdleConnTimeout:        30 * time.Second,
		DisableCompression:     true,
		ForceAttemptHTTP2:      true,
		MaxResponseHeaderBytes: 1 << 20,
	}
}

// releaseTest forgets tc's connection attributions.
func (s *Server) releaseTest(tc *testCtx) {
	tc.mu.Lock()
	ports := tc.ports
	tc.ports = nil
	tc.mu.Unlock()
	for _, p := range ports {
		if v, ok := s.connTests.Load(p); ok && v == tc {
			s.connTests.Delete(p)
		}
	}
}

func (s *Server) testFor(r *http.Request) *testCtx {
	_, ps, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return nil
	}
	p, _ := strconv.Atoi(ps)
	if v, ok := s.connTests.Load(p); ok {
		return v.(*testCtx)
	}
	return nil
}

type portHandler struct {
	s      *Server
	scheme string
}

// response is a buffered response that pipes can rewrite.
type response struct {
	status  int
	reason  string
	headers [][2]string
	body    []byte
	trickle string
	raw     bool // .asis or handler-written: already complete
}

func (r *response) set(name, value string) {
	for i := range r.headers {
		if strings.EqualFold(r.headers[i][0], name) {
			r.headers[i][1] = value
			// drop later duplicates
			out := r.headers[:i+1]
			for _, h := range r.headers[i+1:] {
				if !strings.EqualFold(h[0], name) {
					out = append(out, h)
				}
			}
			r.headers = out
			return
		}
	}
	r.headers = append(r.headers, [2]string{name, value})
}

func (r *response) add(name, value string) { r.headers = append(r.headers, [2]string{name, value}) }

func (r *response) get(name string) string {
	for _, h := range r.headers {
		if strings.EqualFold(h[0], name) {
			return h[1]
		}
	}
	return ""
}

func (h *portHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if x := recover(); x != nil {
			if x == http.ErrAbortHandler {
				panic(x)
			}
			http.Error(w, fmt.Sprint("wpt server panic: ", x), 500)
		}
	}()
	h.s.serve(w, r, h.scheme)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request, scheme string) {
	tc := s.testFor(r)
	p := r.URL.Path
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	clean := path.Clean(p)
	if rw, ok := rewrites[clean]; ok {
		clean = rw
	}
	if strings.HasPrefix(clean, "/tools/") || strings.HasPrefix(clean, "/_certs/") {
		http.NotFound(w, r) // wptserve's forbidden routes
		return
	}
	sc := &subContext{srv: s, req: r, scheme: scheme}
	if hf := goHandlers[clean]; hf != nil {
		hf(&handlerCtx{s: s, w: w, r: r, scheme: scheme, tc: tc, sc: sc})
		return
	}
	if clean == "/resources/testharnessreport.js" {
		resp := &response{status: 200, body: []byte(reportJS(s.token))}
		resp.set("Content-Type", "text/javascript; charset=utf-8")
		resp.set("Cache-Control", "no-cache")
		s.write(w, r, resp, sc)
		return
	}
	if clean == "/resources/testdriver-vendor.js" {
		resp := &response{status: 200, body: []byte(vendorJS(s.token))}
		resp.set("Content-Type", "text/javascript; charset=utf-8")
		resp.set("Cache-Control", "no-cache")
		s.write(w, r, resp, sc)
		return
	}
	if strings.HasSuffix(clean, ".py") {
		tc.noteMissing(clean)
		http.Error(w, "wpt (Go server): Python handler not implemented: "+clean, 404)
		return
	}
	if strings.HasSuffix(clean, "_wsh.py") || r.Header.Get("Upgrade") != "" {
		http.Error(w, "websocket handlers not supported", 404)
		return
	}
	resp, ok := s.wrapper(clean, r)
	if !ok {
		resp = s.static(clean, r, sc)
	}
	if resp == nil {
		http.NotFound(w, r)
		return
	}
	s.write(w, r, resp, sc)
}

// rewrites are wptserve's path rewrites (tools/serve/serve.py).
var rewrites = map[string]string{"/resources/WebIDLParser.js": "/resources/webidl2/lib/webidl2.js"}

// static serves a file from the tree.
func (s *Server) static(clean string, r *http.Request, sc *subContext) *response {
	fp, ok := s.resolve(clean)
	if !ok {
		return nil
	}
	st, err := os.Stat(fp)
	if err != nil {
		return nil
	}
	if st.IsDir() {
		idx := filepath.Join(fp, "index.html")
		if _, err := os.Stat(idx); err != nil {
			return &response{status: 200, headers: [][2]string{{"Content-Type", "text/html"}}, body: []byte("<!doctype html><title>directory</title>")}
		}
		fp = idx
		st, _ = os.Stat(fp)
	}
	if st.Size() > maxServedFile {
		return &response{status: 500, body: []byte("file too large for the Go WPT server")}
	}
	body, err := os.ReadFile(fp)
	if err != nil {
		return nil
	}
	base := filepath.Base(fp)
	if strings.HasSuffix(base, ".asis") {
		if resp := parseAsis(body); resp != nil {
			return resp
		}
		return &response{status: 500, body: []byte("bad .asis file")}
	}
	resp := &response{status: 200, body: body}
	// wptserve FileHandler: the .headers files, plus a guessed
	// Content-Type only when they set none.
	hs := s.loadHeaders(fp, sc)
	hasType := false
	for _, hd := range hs {
		hasType = hasType || strings.EqualFold(hd[0], "Content-Type")
	}
	if !hasType {
		resp.set("Content-Type", contentType(base))
	}
	for _, hd := range hs {
		resp.add(hd[0], hd[1])
	}
	if strings.Contains(base, ".sub.") {
		resp.body = sc.substitute(resp.body, subFileEscape(base))
	}
	applyRange(resp, r)
	return resp
}

// subFileEscape is the escaping of a .sub. file's substitutions: HTML only
// in markup files (wptserve FileHandler: sub(html) for .html, .htm, .xht,
// .xhtml, .xml and .svg, sub(none) otherwise), so a value in a .sub.js
// script or a .sub.css sheet is inserted as is.
func subFileEscape(base string) string {
	switch strings.ToLower(filepath.Ext(base)) {
	case ".html", ".htm", ".xht", ".xhtml", ".xml", ".svg":
		return "html"
	}
	return "none"
}

// applyRange serves a single byte range of a static file (wptserve's
// RangeParser; multiple ranges are answered with the first one).
func applyRange(resp *response, r *http.Request) {
	h := r.Header.Get("Range")
	if h == "" || resp.status != 200 {
		return
	}
	spec, ok := strings.CutPrefix(strings.TrimSpace(h), "bytes=")
	if !ok {
		return
	}
	first, _, _ := strings.Cut(spec, ",")
	a, b, ok := strings.Cut(strings.TrimSpace(first), "-")
	if !ok {
		return
	}
	n := int64(len(resp.body))
	var start, end int64
	switch {
	case a == "" && b != "":
		k, err := strconv.ParseInt(b, 10, 64)
		if err != nil {
			return
		}
		start, end = max(0, n-k), n-1
	case a != "":
		x, err := strconv.ParseInt(a, 10, 64)
		if err != nil {
			return
		}
		start, end = x, n-1
		if b != "" {
			y, err := strconv.ParseInt(b, 10, 64)
			if err != nil {
				return
			}
			end = min(y, n-1)
		}
	default:
		return
	}
	if start >= n || start > end {
		resp.status = 416
		resp.set("Content-Range", "bytes */"+strconv.FormatInt(n, 10))
		resp.body = nil
		return
	}
	resp.status = 206
	resp.set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, n))
	resp.body = resp.body[start : end+1]
}

// loadHeaders reads __dir__[.sub].headers and <file>[.sub].headers.
func (s *Server) loadHeaders(fp string, sc *subContext) [][2]string {
	var out [][2]string
	load := func(base string) {
		data, err := os.ReadFile(base + ".sub.headers")
		useSub := err == nil
		if !useSub {
			data, err = os.ReadFile(base + ".headers")
			if err != nil {
				return
			}
		}
		if useSub && sc != nil {
			data = sc.substitute(data, "none")
		}
		for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			if line == "" {
				continue
			}
			k, v, _ := strings.Cut(line, ":")
			out = append(out, [2]string{strings.TrimSpace(k), strings.TrimSpace(v)})
		}
	}
	load(filepath.Join(filepath.Dir(fp), "__dir__"))
	load(fp)
	return out
}

// parseAsis parses a raw HTTP response file.
func parseAsis(b []byte) *response {
	br := bufio.NewReader(bytes.NewReader(b))
	line, err := br.ReadString('\n')
	if err != nil {
		return nil
	}
	f := strings.SplitN(strings.TrimRight(line, "\r\n"), " ", 3)
	if len(f) < 2 {
		return nil
	}
	code, err := strconv.Atoi(f[1])
	if err != nil {
		return nil
	}
	resp := &response{status: code}
	if len(f) == 3 {
		resp.reason = f[2]
	}
	tp := textproto.NewReader(br)
	for {
		l, err := tp.ReadLine()
		if err != nil || l == "" {
			break
		}
		k, v, _ := strings.Cut(l, ":")
		resp.add(strings.TrimSpace(k), strings.TrimSpace(v))
	}
	resp.body, _ = io.ReadAll(br)
	return resp
}

var mimeTypes = map[string]string{
	".html": "text/html", ".htm": "text/html", ".xhtml": "application/xhtml+xml", ".xht": "application/xhtml+xml",
	".xml": "application/xml", ".svg": "image/svg+xml", ".js": "text/javascript", ".mjs": "text/javascript",
	".json": "application/json", ".css": "text/css", ".txt": "text/plain", ".png": "image/png",
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp", ".bmp": "image/bmp",
	".ico": "image/x-icon", ".avif": "image/avif", ".wav": "audio/wav", ".mp3": "audio/mpeg", ".ogg": "application/ogg",
	".oga": "audio/ogg", ".ogv": "video/ogg", ".webm": "video/webm", ".mp4": "video/mp4", ".m4a": "audio/mp4",
	".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".otf": "font/otf", ".pdf": "application/pdf",
	".wasm": "application/wasm", ".vtt": "text/vtt", ".manifest": "text/cache-manifest", ".xsl": "application/xslt+xml",
	".csv": "text/csv", ".md": "text/markdown", ".zip": "application/zip", ".gz": "application/gzip",
}

func contentType(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if t, ok := mimeTypes[ext]; ok {
		return t
	}
	return "application/octet-stream"
}

// write applies ?pipe= and sends resp.
func (s *Server) write(w http.ResponseWriter, r *http.Request, resp *response, sc *subContext) {
	if pipe := r.URL.Query().Get("pipe"); pipe != "" {
		applyPipes(resp, pipe, sc)
	}
	hdr := w.Header()
	for k := range hdr {
		delete(hdr, k)
	}
	hasLen := false
	for _, hd := range resp.headers {
		if !validHeaderName(hd[0]) {
			continue
		}
		if strings.EqualFold(hd[0], "Content-Length") {
			hasLen = true
		}
		hdr[textproto.CanonicalMIMEHeaderKey(hd[0])] = append(hdr[textproto.CanonicalMIMEHeaderKey(hd[0])], hd[1])
	}
	if _, ok := hdr["Content-Type"]; !ok {
		// Go would sniff one; wptserve sends none.
		hdr["Content-Type"] = nil
	}
	if !hasLen && resp.trickle == "" {
		hdr.Set("Content-Length", strconv.Itoa(len(resp.body)))
	}
	status := resp.status
	if status < 100 || status > 999 {
		status = 200
	}
	w.WriteHeader(status)
	if r.Method == "HEAD" {
		return
	}
	if resp.trickle != "" {
		writeTrickle(w, resp.body, resp.trickle)
		return
	}
	w.Write(resp.body)
}

func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c >= 0x7f || strings.IndexByte("()<>@,;:\\\"/[]?={}", c) >= 0 {
			return false
		}
	}
	return true
}

// splitPipes splits "a(x,y)|b" into functions with arguments (wptserve
// PipeTokenizer: '|' separates, ',' separates arguments, '\' escapes).
func splitPipes(s string) [][]string {
	var out [][]string
	var cur []string
	var buf strings.Builder
	inArgs := false
	flushName := func() {
		name := strings.TrimSpace(buf.String())
		buf.Reset()
		if name != "" {
			cur = []string{name}
		}
	}
	for i := 0; i < len(s) && len(out) < 32; i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			i++
			buf.WriteByte(s[i])
		case !inArgs && c == '(':
			flushName()
			inArgs = true
		case !inArgs && c == '|':
			flushName()
			if cur != nil {
				out = append(out, cur)
			}
			cur = nil
		case inArgs && c == ',':
			cur = append(cur, buf.String())
			buf.Reset()
		case inArgs && c == ')':
			if buf.Len() > 0 || len(cur) > 1 {
				cur = append(cur, buf.String())
			}
			buf.Reset()
			inArgs = false
			out = append(out, cur)
			cur = nil
		default:
			buf.WriteByte(c)
		}
	}
	if !inArgs {
		flushName()
	}
	if cur != nil {
		out = append(out, cur)
	}
	return out
}

func applyPipes(resp *response, pipe string, sc *subContext) {
	for _, f := range splitPipes(pipe) {
		if len(f) == 0 {
			continue
		}
		args := f[1:]
		switch f[0] {
		case "status":
			if len(args) >= 1 {
				if n, err := strconv.Atoi(strings.TrimSpace(args[0])); err == nil {
					resp.status = n
				}
				if len(args) >= 2 {
					resp.reason = args[1]
				}
			}
		case "header":
			if len(args) >= 2 {
				if len(args) >= 3 && strings.EqualFold(strings.TrimSpace(args[2]), "true") {
					resp.add(args[0], args[1])
				} else {
					resp.set(args[0], args[1])
				}
			}
		case "sub":
			esc := "html"
			if len(args) >= 1 && args[0] != "" {
				esc = args[0]
			}
			resp.body = sc.substitute(resp.body, esc)
		case "slice":
			start, end := 0, len(resp.body)
			if len(args) >= 1 && args[0] != "" && args[0] != "null" {
				start, _ = strconv.Atoi(args[0])
			}
			if len(args) >= 2 && args[1] != "" && args[1] != "null" {
				end, _ = strconv.Atoi(args[1])
			}
			n := len(resp.body)
			if start < 0 {
				start += n
			}
			if end < 0 {
				end += n
			}
			start = max(0, min(start, n))
			end = max(start, min(end, n))
			resp.body = resp.body[start:end]
		case "gzip":
			var b bytes.Buffer
			zw := gzip.NewWriter(&b)
			zw.Write(resp.body)
			zw.Close()
			resp.body = b.Bytes()
			resp.set("Content-Encoding", "gzip")
			resp.set("Content-Length", strconv.Itoa(len(resp.body)))
		case "trickle":
			if len(args) >= 1 {
				resp.trickle = args[0]
			}
		}
	}
}

// writeTrickle sends body in parts with delays (wptserve trickle pipe).
func writeTrickle(w http.ResponseWriter, body []byte, spec string) {
	type op struct {
		delay bool
		v     float64
	}
	var ops []op
	repeat := 0
	for _, it := range strings.Split(spec, ":") {
		switch {
		case strings.HasPrefix(it, "d"):
			f, _ := strconv.ParseFloat(it[1:], 64)
			ops = append(ops, op{true, min(f, 30)})
		case strings.HasPrefix(it, "r"):
			repeat, _ = strconv.Atoi(it[1:])
		default:
			n, _ := strconv.Atoi(it)
			ops = append(ops, op{false, float64(n)})
		}
	}
	fl, _ := w.(http.Flusher)
	run := func(ops []op) bool {
		for _, o := range ops {
			if o.delay {
				time.Sleep(time.Duration(o.v * float64(time.Second)))
				continue
			}
			n := min(int(o.v), len(body))
			if n > 0 {
				if _, err := w.Write(body[:n]); err != nil {
					return false
				}
				body = body[n:]
			}
			if fl != nil {
				fl.Flush()
			}
		}
		return true
	}
	if !run(ops) {
		return
	}
	if repeat > 0 && repeat <= len(ops) {
		tail := ops[len(ops)-repeat:]
		moves := false
		for _, o := range tail {
			moves = moves || (!o.delay && o.v > 0)
		}
		if !moves {
			tail = nil
		}
		for i := 0; tail != nil && len(body) > 0 && i < 10000; i++ {
			if !run(tail) {
				return
			}
		}
	}
	if len(body) > 0 {
		w.Write(body)
	}
}

func discardLogger() *log.Logger { return log.New(io.Discard, "", 0) }
