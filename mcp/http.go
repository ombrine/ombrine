package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// HTTPOptions configures the Streamable HTTP transport.
type HTTPOptions struct {
	Path  string // default "/mcp"
	Token string // required; compared in constant time ("Authorization: Bearer <token>")
	// AllowedOrigins: Origin header values accepted besides "no Origin".
	// Default none: any request with an Origin header gets 403.
	AllowedOrigins []string
	// Approve is called when a request has a valid token but no session
	// (grant) matches it: a legacy initialize, or a modern request from a
	// client label without an active grant. It blocks until the user
	// answers (bounded by ctx; the handler applies a 2 min timeout) and
	// returns the new session or an error (denied: HTTP 403 with JSON-RPC
	// error CodeNotApproved). nil approves every client with
	// NewSession("http", clientInfo.name). server/discover never needs a
	// grant.
	Approve      func(ctx context.Context, c ClientInfo) (*Session, error)
	IdleTimeout  time.Duration // grant expiry after inactivity, default 15 min
	MaxBodyBytes int64         // default 4 MiB
}

// ClientInfo describes a client asking for approval.
type ClientInfo struct {
	Client     Implementation // self-reported
	RemoteAddr string
	Legacy     bool   // initialize-based client
	Version    string // protocol version requested
}

// GrantHeader carries the per-client secret of a modern (stateless)
// client: the server returns it with the first response after the user
// approved the client, and the client sends it with every later request.
// Approval is bound to it, never to the self-reported client name.
const GrantHeader = "Mcp-Grant"

const (
	approveTimeout = 2 * time.Minute
	maxRevoked     = 1024 // remembered ended grants and legacy sessions (precise error messages)
	denyCooldown   = 5 * time.Second // repeated requests after a denial are refused without prompting
	maxHTTPSess    = 256             // live grants + legacy sessions
)

// HTTPHandler serves MCP over Streamable HTTP (an http.Handler).
type HTTPHandler struct {
	srv      *Server
	o        HTTPOptions
	tokenSum [32]byte

	mu      sync.Mutex
	grants  map[string]*Session       // modern: grantKey(secret) -> grant
	legacy  map[string]*legacySession // Mcp-Session-Id -> session
	pending map[string]*pendingApproval
	denied  map[string]time.Time
	// revoked: grant keys and legacy session ids of ended sessions ->
	// why they ended (bounded; oldest dropped first)
	revoked    map[string]string
	revokedSeq []string
	ending     map[*Session]string // reason recorded just before a session is closed
	stops      uint64              // CloseAll calls (an approval answered across one is void)
}

// grantKey is the map key of a grant secret.
func grantKey(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

const (
	reasonStopped = "the user ended this agent session (Stop or Disconnect in the browser); do not reconnect unless the user asks you to"
	reasonExpired = "this agent session expired after a period of inactivity; reconnect (without the old grant) to ask the user for approval again"
	reasonEnded   = "this agent session has ended; reconnect to ask the user for approval again"
)

// revokeLocked remembers why the session under key ended (h.mu held).
func (h *HTTPHandler) revokeLocked(key string, s *Session) {
	why := h.ending[s]
	delete(h.ending, s)
	if why == "" {
		why = reasonEnded
	}
	if _, ok := h.revoked[key]; !ok {
		h.revokedSeq = append(h.revokedSeq, key)
		if len(h.revokedSeq) > maxRevoked {
			delete(h.revoked, h.revokedSeq[0])
			h.revokedSeq = append(h.revokedSeq[:0:0], h.revokedSeq[1:]...)
		}
	}
	h.revoked[key] = why
}

func newGrantSecret() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("mcp: no randomness: " + err.Error())
	}
	return "g1." + base64.RawURLEncoding.EncodeToString(b[:])
}

type legacySession struct {
	sess *Session
	conn *conn

	mu       sync.Mutex
	inflight map[string]context.CancelFunc
}

type pendingApproval struct {
	done chan struct{} // closed when the user answered
}

// NewHTTPHandler returns the Streamable HTTP handler for s.
func (s *Server) NewHTTPHandler(o HTTPOptions) *HTTPHandler {
	if o.Path == "" {
		o.Path = "/mcp"
	}
	if o.IdleTimeout <= 0 {
		o.IdleTimeout = 15 * time.Minute
	}
	if o.MaxBodyBytes <= 0 {
		o.MaxBodyBytes = 4 << 20
	}
	return &HTTPHandler{
		srv:      s,
		o:        o,
		tokenSum: sha256.Sum256([]byte(o.Token)),
		grants:   map[string]*Session{},
		legacy:   map[string]*legacySession{},
		pending:  map[string]*pendingApproval{},
		denied:   map[string]time.Time{},
		revoked:  map[string]string{},
		ending:   map[*Session]string{},
	}
}

// ListenLoopback listens on 127.0.0.1:port (port 0: random). Never other
// interfaces.
func ListenLoopback(port int) (net.Listener, error) {
	if port < 0 || port > 65535 {
		return nil, errors.New("mcp: invalid port " + strconv.Itoa(port))
	}
	return net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
}

// Sessions returns the live sessions (modern grants and legacy sessions).
func (h *HTTPHandler) Sessions() []*Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked()
	seen := map[*Session]bool{}
	var out []*Session
	add := func(s *Session) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, s := range h.grants {
		add(s)
	}
	for _, ls := range h.legacy {
		add(ls.sess)
	}
	return out
}

// CloseAll ends every session and grant (the Stop button).
func (h *HTTPHandler) CloseAll() {
	h.mu.Lock()
	h.stops++
	var all []*Session
	for k, s := range h.grants {
		all = append(all, s)
		h.ending[s] = reasonStopped
		h.revokeLocked(k, s)
	}
	for k, ls := range h.legacy {
		all = append(all, ls.sess)
		h.ending[ls.sess] = reasonStopped
		h.revokeLocked(k, ls.sess)
	}
	h.grants = map[string]*Session{}
	h.legacy = map[string]*legacySession{}
	h.mu.Unlock()
	for _, s := range all {
		s.Close()
	}
}

// Close ends the session (grant or legacy session) with the given ID.
func (h *HTTPHandler) Close(id string) {
	h.mu.Lock()
	var found []*Session
	for k, s := range h.grants {
		if s.ID == id {
			found = append(found, s)
			h.ending[s] = reasonStopped
			h.revokeLocked(k, s)
			delete(h.grants, k)
		}
	}
	for k, ls := range h.legacy {
		if ls.sess.ID == id {
			found = append(found, ls.sess)
			h.ending[ls.sess] = reasonStopped
			h.revokeLocked(k, ls.sess)
			delete(h.legacy, k)
		}
	}
	h.mu.Unlock()
	for _, s := range found {
		s.Close()
	}
}

func (h *HTTPHandler) pruneLocked() {
	for k, s := range h.grants {
		if s.Closed() {
			h.revokeLocked(k, s)
			delete(h.grants, k)
		}
	}
	for k, ls := range h.legacy {
		if ls.sess.Closed() {
			h.revokeLocked(k, ls.sess)
			delete(h.legacy, k)
		}
	}
	now := time.Now()
	for k, t := range h.denied {
		if now.Sub(t) > denyCooldown {
			delete(h.denied, k)
		}
	}
}

// watchIdle closes sess after IdleTimeout without activity.
func (h *HTTPHandler) watchIdle(sess *Session) {
	idle := h.o.IdleTimeout
	var t *time.Timer
	var check func()
	check = func() {
		if sess.Closed() {
			return
		}
		if sess.active.Load() > 0 {
			t.Reset(idle)
			return
		}
		if rest := idle - time.Since(sess.LastActive()); rest > 0 {
			t.Reset(rest)
			return
		}
		h.mu.Lock()
		if _, ok := h.ending[sess]; !ok {
			h.ending[sess] = reasonExpired
		}
		h.mu.Unlock()
		sess.Close()
	}
	h.mu.Lock() // t must be assigned before check can run
	t = time.AfterFunc(idle, func() { h.mu.Lock(); h.mu.Unlock(); check() })
	h.mu.Unlock()
	sess.afterClose(func() { t.Stop() })
}

// httpStatus maps a JSON-RPC error to an HTTP status.
func httpStatus(e *RPCError, legacy bool) int {
	if e.HTTPStatus != 0 {
		return e.HTTPStatus
	}
	switch e.Code {
	case CodeParseError, CodeInvalidRequest, CodeHeaderMismatch, CodeMissingRequiredClientCapability, CodeUnsupportedProtocolVersion:
		return http.StatusBadRequest
	case CodeMethodNotFound:
		if !legacy {
			return http.StatusNotFound
		}
	case CodeNotApproved, CodeForbidden:
		return http.StatusForbidden
	case CodeUnauthorized:
		return http.StatusUnauthorized
	case CodeSessionNotFound:
		return http.StatusNotFound
	case CodeBusy:
		return http.StatusTooManyRequests
	}
	return http.StatusOK
}

func setCommonHeaders(hd http.Header) {
	hd.Set("Cache-Control", "no-store")
	hd.Set("X-Content-Type-Options", "nosniff")
}

// writeError writes a JSON-RPC error response (no id unless given).
func writeError(w http.ResponseWriter, status int, id json.RawMessage, e *RPCError) {
	hd := w.Header()
	setCommonHeaders(hd)
	hd.Set("Content-Type", "application/json")
	if status == http.StatusUnauthorized {
		hd.Set("WWW-Authenticate", `Bearer realm="mcp"`)
	}
	w.WriteHeader(status)
	_, _ = w.Write(encodeError(id, e))
}

// hostOK implements the DNS-rebinding check: Host must name the loopback
// interface with the listener's port (when the listener is known).
func hostOK(r *http.Request) bool {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		host, port = r.Host, "80"
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "::1":
	default:
		return false
	}
	la, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if la == nil {
		return true
	}
	if ta, ok := la.(*net.TCPAddr); ok {
		return port == strconv.Itoa(ta.Port)
	}
	if _, lp, err := net.SplitHostPort(la.String()); err == nil {
		return port == lp
	}
	return false
}

func (h *HTTPHandler) originOK(r *http.Request) bool {
	vals, present := r.Header["Origin"]
	if !present {
		return true
	}
	if len(vals) != 1 {
		return false
	}
	for _, o := range h.o.AllowedOrigins {
		if vals[0] == o {
			return true
		}
	}
	return false
}

func (h *HTTPHandler) tokenOK(r *http.Request) bool {
	if h.o.Token == "" {
		return false
	}
	a := r.Header.Get("Authorization")
	if len(a) < 7 || !strings.EqualFold(a[:7], "bearer ") {
		return false
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(a[7:])))
	return subtle.ConstantTimeCompare(sum[:], h.tokenSum[:]) == 1
}

// acceptable parses Accept: which of JSON and SSE the client takes.
func acceptable(r *http.Request) (jsonOK, sseOK bool) {
	vals := r.Header.Values("Accept")
	if len(vals) == 0 {
		return true, true
	}
	for _, v := range vals {
		for _, part := range strings.Split(v, ",") {
			mt, params, err := mime.ParseMediaType(strings.TrimSpace(part))
			if err != nil {
				continue
			}
			if q, ok := params["q"]; ok {
				if f, err := strconv.ParseFloat(q, 64); err == nil && f <= 0 {
					continue
				}
			}
			switch mt {
			case "*/*":
				jsonOK, sseOK = true, true
			case "application/*", "application/json":
				jsonOK = true
			case "text/*", "text/event-stream":
				sseOK = true
			}
		}
	}
	return jsonOK, sseOK
}

func contentTypeOK(r *http.Request) bool {
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return false
	}
	if cs, ok := params["charset"]; ok && !strings.EqualFold(cs, "utf-8") {
		return false
	}
	return true
}

// ServeHTTP implements http.Handler.
func (h *HTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != h.o.Path {
		http.NotFound(w, r)
		return
	}
	if !hostOK(r) {
		writeError(w, http.StatusForbidden, nil, newError(CodeForbidden, "forbidden: Host header must be 127.0.0.1, localhost or [::1] with the server's port"))
		return
	}
	if !h.originOK(r) {
		writeError(w, http.StatusForbidden, nil, newError(CodeForbidden, "forbidden: Origin not allowed"))
		return
	}
	if !h.tokenOK(r) {
		writeError(w, http.StatusUnauthorized, nil, newError(CodeUnauthorized, "unauthorized: missing or invalid bearer token"))
		return
	}
	switch r.Method {
	case http.MethodPost:
		h.post(w, r)
	case http.MethodDelete:
		h.delete(w, r)
	default:
		w.Header().Set("Allow", "POST, DELETE")
		setCommonHeaders(w.Header())
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (h *HTTPHandler) delete(w http.ResponseWriter, r *http.Request) {
	sid := r.Header.Get("Mcp-Session-Id")
	if sid == "" {
		// Modern clients have no protocol sessions.
		w.Header().Set("Allow", "POST")
		setCommonHeaders(w.Header())
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	h.mu.Lock()
	ls := h.legacy[sid]
	delete(h.legacy, sid)
	if ls != nil {
		h.ending[ls.sess] = "the client ended this session"
		h.revokeLocked(sid, ls.sess)
	}
	h.mu.Unlock()
	if ls == nil || ls.sess.Closed() {
		writeError(w, http.StatusNotFound, nil, newError(CodeSessionNotFound, "session not found"))
		return
	}
	ls.sess.Close()
	setCommonHeaders(w.Header())
	w.WriteHeader(http.StatusOK)
}

func (h *HTTPHandler) post(w http.ResponseWriter, r *http.Request) {
	if !contentTypeOK(r) {
		writeError(w, http.StatusUnsupportedMediaType, nil, newError(CodeInvalidRequest, "Content-Type must be application/json"))
		return
	}
	jsonOK, sseOK := acceptable(r)
	if !jsonOK && !sseOK {
		writeError(w, http.StatusNotAcceptable, nil, newError(CodeInvalidRequest, "Accept must allow application/json or text/event-stream"))
		return
	}
	limit := h.o.MaxBodyBytes
	if ml := int64(h.srv.opts.MaxMessageBytes); ml < limit {
		limit = ml
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, nil, newError(CodeInvalidRequest, "request body larger than %d bytes", limit))
			return
		}
		writeError(w, http.StatusBadRequest, nil, newError(CodeParseError, "parse error: could not read body"))
		return
	}
	m, rerr := decodeMessage(body, int(limit))
	if rerr != nil {
		var id json.RawMessage
		if m != nil {
			id = m.id
		}
		writeError(w, httpStatus(rerr, false), id, rerr)
		return
	}
	rep := &httpReply{w: w, jsonOK: jsonOK, sseOK: sseOK}

	// Legacy era: initialize, or a request naming a live legacy session
	// (unless it declares the modern protocol version).
	pv := r.Header.Get("Mcp-Protocol-Version")
	modernHeader := pv == LatestVersion
	// (initialize naming a session goes to that session: refused there)
	if m.method == "initialize" && m.isRequest() && !modernHeader && r.Header.Get("Mcp-Session-Id") == "" {
		h.legacyInitialize(r, m, rep)
		return
	}
	if sid := r.Header.Get("Mcp-Session-Id"); sid != "" && !modernHeader {
		h.mu.Lock()
		h.pruneLocked()
		ls := h.legacy[sid]
		why := h.revoked[sid]
		h.mu.Unlock()
		if ls == nil || ls.sess.Closed() {
			if why == reasonStopped {
				// not 404: that would make the client re-initialize at
				// once and prompt the user again
				writeError(w, http.StatusForbidden, m.id, newError(CodeNotApproved, "%s", why))
				return
			}
			msg := "session not found: start a new session with initialize"
			if why != "" {
				msg = why
			}
			writeError(w, http.StatusNotFound, m.id, newError(CodeSessionNotFound, "%s", msg))
			return
		}
		h.legacyRequest(r, m, ls, rep)
		return
	}
	h.modern(r, m, rep)
}

// headerValue decodes an Mcp-Name style header value (plain visible
// ASCII or the "=?base64?...?=" sentinel form).
func headerValue(v string) (string, bool) {
	const pre, suf = "=?base64?", "?="
	if len(v) >= len(pre)+len(suf) && strings.HasPrefix(v, pre) && strings.HasSuffix(v, suf) {
		inner := v[len(pre) : len(v)-len(suf)]
		b, err := base64.StdEncoding.DecodeString(inner)
		if err != nil {
			if b, err = base64.RawStdEncoding.DecodeString(inner); err != nil {
				return "", false
			}
		}
		if !utf8.Valid(b) {
			return "", false
		}
		return string(b), true
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; (c < 0x20 && c != '\t') || c > 0x7e {
			return "", false
		}
	}
	return v, true
}

func singleHeader(r *http.Request, name string) (string, bool, *RPCError) {
	vals, ok := r.Header[http.CanonicalHeaderKey(name)]
	if !ok {
		return "", false, nil
	}
	if len(vals) != 1 {
		return "", true, &RPCError{Code: CodeHeaderMismatch, Message: "Header mismatch: repeated " + name + " header", HTTPStatus: http.StatusBadRequest}
	}
	return vals[0], true, nil
}

func headerMismatch(format string, args ...any) *RPCError {
	e := newError(CodeHeaderMismatch, "Header mismatch: "+format, args...)
	e.HTTPStatus = http.StatusBadRequest
	return e
}

// checkHeaders validates the modern request metadata headers against the body.
func checkHeaders(r *http.Request, m *message) *RPCError {
	pv, ok, err := singleHeader(r, "Mcp-Protocol-Version")
	if err != nil {
		return err
	}
	if !ok {
		return headerMismatch("missing MCP-Protocol-Version header")
	}
	if !isSupportedVersion(pv) {
		return errUnsupportedVersion(sanitize(pv, 64))
	}
	mh, ok, err := singleHeader(r, "Mcp-Method")
	if err != nil {
		return err
	}
	if !ok {
		return headerMismatch("missing Mcp-Method header")
	}
	if mh != m.method {
		return headerMismatch("Mcp-Method header does not match the body method")
	}
	field := ""
	switch m.method {
	case "tools/call", "prompts/get":
		field = "name"
	case "resources/read":
		field = "uri"
	}
	if field != "" {
		nh, ok, err := singleHeader(r, "Mcp-Name")
		if err != nil {
			return err
		}
		if !ok {
			return headerMismatch("missing Mcp-Name header")
		}
		hv, valid := headerValue(nh)
		if !valid {
			return headerMismatch("Mcp-Name header has invalid characters or encoding")
		}
		var bv string
		raw, present := m.p[field]
		if !present || raw[0] != '"' || json.Unmarshal(raw, &bv) != nil || bv != hv {
			return headerMismatch("Mcp-Name header does not match params.%s", field)
		}
	}
	return nil
}

func (h *HTTPHandler) modern(r *http.Request, m *message, rep *httpReply) {
	if m.response {
		rep.error(nil, newError(CodeInvalidRequest, "invalid request: clients must not send responses"), false)
		return
	}
	if m.isNotification() {
		// No client notifications are defined for modern Streamable HTTP;
		// accept and ignore them.
		rep.accepted()
		return
	}
	if !h.srv.knownModern(m.method) {
		rep.error(m.id, errMethodNotFound(m.method), false)
		return
	}
	if err := checkHeaders(r, m); err != nil {
		rep.error(m.id, err, false)
		return
	}
	mi, err := parseMeta(m.p)
	if err == nil {
		err = mi.validateModern()
	}
	if err != nil {
		rep.error(m.id, err, false)
		return
	}
	if pv := r.Header.Get("Mcp-Protocol-Version"); pv != mi.version {
		rep.error(m.id, headerMismatch("MCP-Protocol-Version header does not match _meta protocolVersion"), false)
		return
	}
	c := &conn{transport: "http"}
	if m.method != "server/discover" {
		sess, secret, aerr := h.grant(r, mi)
		if aerr != nil {
			rep.error(m.id, aerr, false)
			return
		}
		if secret != "" {
			rep.w.Header().Set(GrantHeader, secret)
		}
		c.sess = sess
		h.dispatch(r.Context(), c, m, rep, nil)
		return
	}
	res, rerr := h.srv.serve(r.Context(), c, m, nil, false)
	rep.finish(m.id, res, rerr, false)
}

// grant returns the session of a modern request. A request carrying a
// grant secret (GrantHeader) gets that grant's session, or an error when
// it ended; one without asks Approve (once for concurrent requests of a
// client label) and returns a new grant with its secret, which the
// client must send back. Grants are never found by the self-reported
// client name: a second client with the same token and name is a new
// client and needs the user's approval.
func (h *HTTPHandler) grant(r *http.Request, mi metaInfo) (*Session, string, *RPCError) {
	if gs := strings.TrimSpace(r.Header.Get(GrantHeader)); gs != "" {
		key := grantKey(gs)
		h.mu.Lock()
		h.pruneLocked()
		s := h.grants[key]
		why := h.revoked[key]
		h.mu.Unlock()
		if s != nil && !s.Closed() {
			return s, "", nil
		}
		if why == "" {
			why = "unknown " + GrantHeader + " value: reconnect without it to ask the user for approval"
		}
		return nil, "", &RPCError{Code: CodeNotApproved, Message: why, HTTPStatus: http.StatusForbidden}
	}
	key := mi.client.Name
	h.mu.Lock()
	if t, ok := h.denied[key]; ok && time.Since(t) < denyCooldown {
		h.mu.Unlock()
		return nil, "", &RPCError{Code: CodeNotApproved, Message: "not approved by the user", HTTPStatus: http.StatusForbidden}
	}
	p := h.pending[key]
	if p == nil {
		stops := h.stops
		h.pruneLocked()
		if len(h.grants)+len(h.legacy) >= maxHTTPSess {
			h.mu.Unlock()
			return nil, "", &RPCError{Code: CodeBusy, Message: "too many sessions", HTTPStatus: http.StatusServiceUnavailable}
		}
		p = &pendingApproval{done: make(chan struct{})}
		h.pending[key] = p
		h.mu.Unlock()
		ci := ClientInfo{Client: mi.client, RemoteAddr: r.RemoteAddr, Version: mi.version}
		// Detached from this request: other requests of the client may
		// wait for the same answer.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), approveTimeout)
		sess, err := h.approve(ctx, ci)
		cancel()
		secret := ""
		h.mu.Lock()
		delete(h.pending, key)
		switch {
		case err != nil:
			h.denied[key] = time.Now()
		case sess.Closed() || h.stops != stops:
			// Stop while the prompt was open or right after the answer:
			// the session never starts
			err = &RPCError{Code: CodeNotApproved, Message: reasonStopped, HTTPStatus: http.StatusForbidden}
		default:
			secret = newGrantSecret()
			h.grants[grantKey(secret)] = sess
		}
		close(p.done)
		h.mu.Unlock()
		if err != nil {
			if sess != nil {
				sess.Close()
			}
			return nil, "", err
		}
		h.watchIdle(sess)
		return sess, secret, nil
	}
	h.mu.Unlock()
	// Another request without a grant and with the same client label is
	// waiting for the user. Its approval (and grant secret) belongs to
	// that request's client only: the label is self-reported, so this
	// request may come from a different client. Wait for the answer, then
	// let the client retry: with the Mcp-Grant header if the approved
	// response was its own, otherwise with a prompt of its own.
	select {
	case <-p.done:
		return nil, "", &RPCError{Code: CodeBusy, Message: "another request with this client name was waiting for the user's approval; retry, sending the " + GrantHeader + " header if a response gave you one", HTTPStatus: http.StatusServiceUnavailable}
	case <-r.Context().Done():
		return nil, "", newError(CodeNotApproved, "request cancelled while waiting for approval")
	}
}

func (h *HTTPHandler) approve(ctx context.Context, ci ClientInfo) (sess *Session, rerr *RPCError) {
	if h.o.Approve == nil {
		return NewSession("http", ci.Client.Name), nil
	}
	defer func() {
		if p := recover(); p != nil {
			sess, rerr = nil, &RPCError{Code: CodeInternalError, Message: "internal error in approval", HTTPStatus: http.StatusInternalServerError}
		}
	}()
	s, err := h.o.Approve(ctx, ci)
	if err != nil || s == nil {
		var re *RPCError
		if errors.As(err, &re) {
			return nil, re
		}
		return nil, &RPCError{Code: CodeNotApproved, Message: "not approved by the user", HTTPStatus: http.StatusForbidden}
	}
	return s, nil
}

// dispatch runs a request on an approved session through its
// concurrency gate. track registers the request's cancel function
// (legacy notifications/cancelled); it may be nil.
func (h *HTTPHandler) dispatch(ctx context.Context, c *conn, m *message, rep *httpReply, track func(context.CancelFunc) func()) {
	legacy := c.legacy.Load() != nil
	sess := c.sess
	g := sess.gate(&h.srv.opts)
	if !g.admit() {
		res, rerr := h.srv.serve(ctx, c, m, nil, true)
		rep.finish(m.id, res, rerr, legacy)
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	untrack := func() {}
	if track != nil {
		untrack = track(cancel)
	}
	if err := g.acquire(ctx); err != nil {
		g.unadmit()
		untrack()
		rep.cancelled()
		return
	}
	rctx, end := sess.begin(ctx)
	res, rerr := h.srv.serve(rctx, c, m, rep.notify, false)
	cancelled := rctx.Err() != nil
	// Release the slot before answering: the client may send its next
	// request as soon as it has the response.
	end()
	g.release()
	untrack()
	if cancelled {
		rep.cancelled()
		return
	}
	rep.finish(m.id, res, rerr, legacy)
}

func (h *HTTPHandler) legacyInitialize(r *http.Request, m *message, rep *httpReply) {
	if pv := r.Header.Get("Mcp-Protocol-Version"); pv != "" && !isSupportedVersion(pv) {
		rep.error(m.id, errUnsupportedVersion(sanitize(pv, 64)), false)
		return
	}
	v, client, err := parseInitialize(m.p)
	if err != nil {
		rep.error(m.id, err, true)
		return
	}
	h.mu.Lock()
	h.pruneLocked()
	full := len(h.grants)+len(h.legacy) >= maxHTTPSess
	_, denied := h.denied["legacy\x00"+client.Name]
	h.mu.Unlock()
	if full {
		rep.error(m.id, &RPCError{Code: CodeBusy, Message: "too many sessions", HTTPStatus: http.StatusServiceUnavailable}, true)
		return
	}
	if denied {
		rep.error(m.id, &RPCError{Code: CodeNotApproved, Message: "not approved by the user", HTTPStatus: http.StatusForbidden}, true)
		return
	}
	h.mu.Lock()
	stops := h.stops
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), approveTimeout)
	sess, aerr := h.approve(ctx, ClientInfo{Client: client, RemoteAddr: r.RemoteAddr, Legacy: true, Version: v})
	cancel()
	if aerr != nil {
		h.mu.Lock()
		h.denied["legacy\x00"+client.Name] = time.Now()
		h.mu.Unlock()
		rep.error(m.id, aerr, true)
		return
	}
	ls := &legacySession{sess: sess, conn: &conn{sess: sess, transport: "http"}, inflight: map[string]context.CancelFunc{}}
	ls.conn.legacy.Store(&legacyState{version: v, client: client})
	h.mu.Lock()
	if sess.Closed() || h.stops != stops {
		h.mu.Unlock()
		sess.Close()
		rep.error(m.id, &RPCError{Code: CodeNotApproved, Message: reasonStopped, HTTPStatus: http.StatusForbidden}, true)
		return
	}
	h.legacy[sess.ID] = ls
	h.mu.Unlock()
	h.watchIdle(sess)
	sess.touch()
	rep.w.Header().Set("Mcp-Session-Id", sess.ID)
	rep.finish(m.id, h.srv.initializeResult(v), nil, true)
}

func (h *HTTPHandler) legacyRequest(r *http.Request, m *message, ls *legacySession, rep *httpReply) {
	if pv := r.Header.Get("Mcp-Protocol-Version"); pv != "" && !isSupportedVersion(pv) {
		rep.error(m.id, errUnsupportedVersion(sanitize(pv, 64)), true)
		return
	}
	ls.sess.touch()
	if m.response {
		rep.accepted()
		return
	}
	if m.isNotification() {
		if m.method == "notifications/cancelled" {
			if raw, ok := m.p["requestId"]; ok {
				if _, key, err := parseID(raw); err == nil {
					ls.mu.Lock()
					cancel := ls.inflight[key]
					ls.mu.Unlock()
					if cancel != nil {
						cancel()
					}
				}
			}
		}
		rep.accepted()
		return
	}
	if m.method == "initialize" {
		rep.error(m.id, newError(CodeInvalidRequest, "invalid request: session already initialized"), true)
		return
	}
	track := func(cancel context.CancelFunc) func() {
		ls.mu.Lock()
		if _, dup := ls.inflight[m.idKey]; !dup && len(ls.inflight) < 1024 {
			ls.inflight[m.idKey] = cancel
			ls.mu.Unlock()
			return func() {
				ls.mu.Lock()
				delete(ls.inflight, m.idKey)
				ls.mu.Unlock()
			}
		}
		ls.mu.Unlock()
		return func() {}
	}
	h.dispatch(r.Context(), ls.conn, m, rep, track)
}

// httpReply writes one POST's response: plain JSON, or an SSE stream
// that is started lazily by the first progress notification (or always,
// if the client only accepts text/event-stream).
type httpReply struct {
	w             http.ResponseWriter
	jsonOK, sseOK bool

	mu   sync.Mutex
	sse  bool
	done bool
}

func (rp *httpReply) startSSELocked() {
	hd := rp.w.Header()
	setCommonHeaders(hd)
	hd.Set("Content-Type", "text/event-stream")
	hd.Set("X-Accel-Buffering", "no")
	rp.w.WriteHeader(http.StatusOK)
	rp.sse = true
}

func (rp *httpReply) eventLocked(b []byte) {
	var buf bytes.Buffer
	buf.Grow(len(b) + 24)
	buf.WriteString("event: message\ndata: ")
	buf.Write(b)
	buf.WriteString("\n\n")
	_, _ = rp.w.Write(buf.Bytes())
	_ = http.NewResponseController(rp.w).Flush()
}

// notify sends a request-related notification on the SSE stream.
func (rp *httpReply) notify(b []byte) {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	if rp.done || !rp.sseOK {
		return
	}
	if !rp.sse {
		rp.startSSELocked()
	}
	rp.eventLocked(b)
}

func (rp *httpReply) write(b []byte, status int) {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	if rp.done {
		return
	}
	rp.done = true
	if !rp.sse && !rp.jsonOK {
		rp.startSSELocked()
	}
	if rp.sse {
		rp.eventLocked(b)
		return
	}
	hd := rp.w.Header()
	setCommonHeaders(hd)
	hd.Set("Content-Type", "application/json")
	rp.w.WriteHeader(status)
	_, _ = rp.w.Write(b)
}

func (rp *httpReply) error(id json.RawMessage, e *RPCError, legacy bool) {
	rp.write(encodeError(id, e), httpStatus(e, legacy))
}

func (rp *httpReply) finish(id, res json.RawMessage, e *RPCError, legacy bool) {
	if e != nil {
		st := httpStatus(e, legacy)
		if legacy && e.HTTPStatus == 0 {
			st = http.StatusOK
		}
		rp.write(encodeError(id, e), st)
		return
	}
	rp.write(encodeResult(id, res), http.StatusOK)
}

func (rp *httpReply) accepted() {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	if rp.done {
		return
	}
	rp.done = true
	setCommonHeaders(rp.w.Header())
	rp.w.WriteHeader(http.StatusAccepted)
}

// cancelled ends the response of a cancelled request without a message.
func (rp *httpReply) cancelled() {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	if rp.done {
		return
	}
	rp.done = true
	if !rp.sse {
		setCommonHeaders(rp.w.Header())
		rp.w.WriteHeader(http.StatusNoContent)
	}
}
