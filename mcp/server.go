package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Options configures a Server. Zero values select the defaults.
type Options struct {
	Info            Implementation
	Instructions    string
	MaxMessageBytes int     // default 4 MiB per incoming message
	MaxResultBytes  int     // default 16 MiB per serialized result; larger -> IsError result
	MaxConcurrent   int     // concurrent requests per session, default 8
	MaxQueued       int     // requests waiting for a slot per session, default 32; beyond: refused
	RatePerSecond   float64 // tools/call token bucket per session, default 20; < 0 disables
	RateBurst       int     // default 40
	// OnCall/OnCallDone: audit hooks around every tools/call (also for
	// rejected calls: err says why). Called on the request goroutine.
	OnCall     func(s *Session, c *Call)
	OnCallDone func(s *Session, c *Call, r *Result, err error, d time.Duration)
	// ToolView, if set, adapts tools/list to the session: it returns the
	// tool as session s sees it (e.g. a changed description) and false to
	// hide it. tools/list is then cached per session ("private"). Hidden
	// tools can still be called (the handler decides).
	ToolView func(s *Session, t Tool) (Tool, bool)
}

// Errors passed to OnCallDone for calls refused before the handler ran.
var (
	ErrRateLimited = errors.New("mcp: rate limited")
	ErrBusy        = errors.New("mcp: too many concurrent requests")
	ErrUnknownTool = errors.New("mcp: unknown tool")
	ErrTooLarge    = errors.New("mcp: result too large")
)

const (
	defaultMaxMessage = 4 << 20
	defaultMaxResult  = 16 << 20

	progressInterval = 100 * time.Millisecond // at most 10 notifications/s per request
	maxProgressMsg   = 4096
	maxURIBytes      = 8192
	maxLabelBytes    = 256
)

// Server is an MCP server: tools, resources and the protocol core shared
// by the stdio and HTTP transports.
type Server struct {
	opts Options

	mu        sync.RWMutex
	tools     map[string]*Tool
	resources map[string]*Resource
	reader    ResourceReader

	toolsCache atomic.Pointer[[]byte] // encoded tools array, reset by AddTool
}

// NewServer returns a Server with o's defaults filled in.
func NewServer(o Options) *Server {
	if o.MaxMessageBytes <= 0 {
		o.MaxMessageBytes = defaultMaxMessage
	}
	if o.MaxResultBytes <= 0 {
		o.MaxResultBytes = defaultMaxResult
	}
	if o.MaxConcurrent <= 0 {
		o.MaxConcurrent = 8
	}
	if o.MaxQueued <= 0 {
		o.MaxQueued = 32
	}
	if o.RatePerSecond == 0 {
		o.RatePerSecond = 20
	}
	if o.RateBurst <= 0 {
		o.RateBurst = 40
	}
	if o.Info.Name == "" {
		o.Info.Name = "mcp-server"
	}
	if o.Info.Version == "" {
		o.Info.Version = "0"
	}
	return &Server{opts: o, tools: map[string]*Tool{}, resources: map[string]*Resource{}}
}

// AddTool registers (or replaces) a tool. tools/list returns tools sorted
// by name. It panics on a programming error (empty name, nil handler,
// invalid InputSchema JSON).
func (s *Server) AddTool(t Tool) {
	if t.Name == "" || t.Handler == nil {
		panic("mcp: AddTool needs a name and a handler")
	}
	if len(bytes.TrimSpace(t.InputSchema)) == 0 {
		t.InputSchema = json.RawMessage(`{"type":"object"}`)
	} else if !json.Valid(t.InputSchema) {
		panic("mcp: AddTool " + t.Name + ": InputSchema is not valid JSON")
	}
	s.mu.Lock()
	s.tools[t.Name] = &t
	s.toolsCache.Store(nil)
	s.mu.Unlock()
}

// AddResource registers (or replaces) a static resource.
func (s *Server) AddResource(r Resource) {
	if r.URI == "" || r.Read == nil {
		panic("mcp: AddResource needs a URI and a Read function")
	}
	s.mu.Lock()
	s.resources[r.URI] = &r
	s.mu.Unlock()
}

// SetResourceReader sets the reader for URIs not in the static list.
func (s *Server) SetResourceReader(fn ResourceReader) {
	s.mu.Lock()
	s.reader = fn
	s.mu.Unlock()
}

func (s *Server) hasResources() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.resources) > 0 || s.reader != nil
}

func (s *Server) capabilities() map[string]any {
	c := map[string]any{"tools": map[string]any{}}
	if s.hasResources() {
		c["resources"] = map[string]any{}
	}
	return c
}

// knownModern reports whether method is served to modern requests.
func (s *Server) knownModern(method string) bool {
	switch method {
	case "server/discover", "tools/list", "tools/call":
		return true
	case "resources/list", "resources/read":
		return s.hasResources()
	}
	return false
}

// knownLegacy reports whether method is served in the legacy era.
func (s *Server) knownLegacy(method string) bool {
	return method == "initialize" || method == "ping" || s.knownModern(method)
}

// conn is the per-connection (stdio) or per-session (HTTP) state.
type conn struct {
	sess      *Session // nil only for HTTP server/discover before approval
	transport string
	legacy    atomic.Pointer[legacyState] // set after initialize
}

type legacyState struct {
	version string
	client  Implementation
}

// env is the per-request protocol context.
type env struct {
	modern        bool
	version       string
	client        Implementation
	progressToken json.RawMessage
}

// metaInfo is the parsed request _meta.
type metaInfo struct {
	hasVersion    bool
	version       string
	hasCaps       bool
	client        Implementation
	progressToken json.RawMessage
}

func errMissingMeta(key string) *RPCError {
	return &RPCError{Code: CodeInvalidParams, Message: "invalid params: missing required _meta field " + key, HTTPStatus: http.StatusBadRequest}
}

func errUnsupportedVersion(v string) *RPCError {
	return &RPCError{
		Code:       CodeUnsupportedProtocolVersion,
		Message:    "Unsupported protocol version",
		Data:       map[string]any{"supported": SupportedVersions, "requested": v},
		HTTPStatus: http.StatusBadRequest,
	}
}

func errMethodNotFound(method string) *RPCError {
	return newError(CodeMethodNotFound, "method not found: %s", sanitize(method, maxMethodBytes))
}

// parseMeta reads params._meta. Type errors are -32602 (HTTP 400).
func parseMeta(p map[string]json.RawMessage) (metaInfo, *RPCError) {
	var mi metaInfo
	raw, ok := p["_meta"]
	if !ok || bytes.Equal(raw, []byte("null")) {
		return mi, nil
	}
	bad := func(what string) *RPCError {
		return &RPCError{Code: CodeInvalidParams, Message: "invalid params: " + what, HTTPStatus: http.StatusBadRequest}
	}
	var meta map[string]json.RawMessage
	if raw[0] != '{' || json.Unmarshal(raw, &meta) != nil {
		return mi, bad("_meta must be an object")
	}
	if v, ok := meta[metaProtocolVersion]; ok {
		if json.Unmarshal(v, &mi.version) != nil || v[0] != '"' {
			return mi, bad(metaProtocolVersion + " must be a string")
		}
		mi.hasVersion = true
	}
	if v, ok := meta[metaClientCapabilities]; ok {
		if v[0] != '{' {
			return mi, bad(metaClientCapabilities + " must be an object")
		}
		mi.hasCaps = true
	}
	if v, ok := meta[metaClientInfo]; ok && !bytes.Equal(v, []byte("null")) {
		var ci Implementation
		if v[0] != '{' || json.Unmarshal(v, &ci) != nil {
			return mi, bad(metaClientInfo + " must be an Implementation object")
		}
		mi.client = sanitizeImpl(ci)
	}
	if v, ok := meta[metaProgressToken]; ok && !bytes.Equal(v, []byte("null")) {
		canon, _, err := parseID(v)
		if err != nil {
			return mi, bad("progressToken must be a string or an integer")
		}
		mi.progressToken = canon
	}
	return mi, nil
}

// validateModern checks the required per-request fields of a modern request.
func (mi *metaInfo) validateModern() *RPCError {
	if !mi.hasVersion {
		return errMissingMeta(metaProtocolVersion)
	}
	if !isSupportedVersion(mi.version) {
		return errUnsupportedVersion(mi.version)
	}
	if !mi.hasCaps {
		return errMissingMeta(metaClientCapabilities)
	}
	return nil
}

// sanitize strips control characters and invalid UTF-8 and cuts s at max bytes.
func sanitize(s string, max int) string {
	if len(s) > max {
		s = s[:max]
	}
	var b strings.Builder
	for _, r := range s {
		if r == utf8.RuneError || r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029 {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func sanitizeImpl(i Implementation) Implementation {
	return Implementation{Name: sanitize(i.Name, maxLabelBytes), Title: sanitize(i.Title, maxLabelBytes), Version: sanitize(i.Version, maxLabelBytes)}
}

// requestEnv decides the era of a request (after the method is known to
// exist): modern if it carries the modern _meta version, legacy if the
// connection was initialized; a ping before initialize is legacy too.
func (s *Server) requestEnv(c *conn, m *message) (*env, *RPCError) {
	mi, err := parseMeta(m.p)
	if err != nil {
		return nil, err
	}
	if mi.hasVersion {
		if err := mi.validateModern(); err != nil {
			return nil, err
		}
		if m.method == "ping" || m.method == "initialize" {
			return nil, errMethodNotFound(m.method)
		}
		return &env{modern: true, version: mi.version, client: mi.client, progressToken: mi.progressToken}, nil
	}
	if ls := c.legacy.Load(); ls != nil {
		return &env{version: ls.version, client: ls.client, progressToken: mi.progressToken}, nil
	}
	if m.method == "ping" {
		return &env{version: legacyVersions[0], progressToken: mi.progressToken}, nil
	}
	return nil, errMissingMeta(metaProtocolVersion)
}

// serve handles one request (m.isRequest()) and returns the encoded
// result or an error. notify sends a request-related notification (nil:
// none possible). busy: the session's concurrency limit refused the
// request (tools/call answers with an IsError result, others with
// CodeBusy).
func (s *Server) serve(ctx context.Context, c *conn, m *message, notify func([]byte), busy bool) (json.RawMessage, *RPCError) {
	if !s.knownModern(m.method) && !s.knownLegacy(m.method) {
		return nil, errMethodNotFound(m.method)
	}
	if m.method == "initialize" {
		v, client, err := parseInitialize(m.p)
		if err != nil {
			return nil, err
		}
		c.legacy.Store(&legacyState{version: v, client: client})
		return s.initializeResult(v), nil
	}
	e, err := s.requestEnv(c, m)
	if err != nil {
		return nil, err
	}
	if busy && m.method != "tools/call" {
		return nil, &RPCError{Code: CodeBusy, Message: "server busy: too many concurrent requests", HTTPStatus: http.StatusTooManyRequests}
	}
	switch m.method {
	case "ping":
		return s.finish(e, map[string]any{}, -1, "")
	case "server/discover":
		res := map[string]any{
			"supportedVersions": SupportedVersions,
			"capabilities":      s.capabilities(),
		}
		if s.opts.Instructions != "" {
			res["instructions"] = s.opts.Instructions
		}
		if !e.modern {
			res["serverInfo"] = s.opts.Info
		}
		return s.finish(e, res, 3600000, "public")
	case "tools/list":
		if err := noCursor(m.p); err != nil {
			return nil, err
		}
		if s.opts.ToolView != nil && c.sess != nil {
			return s.finish(e, map[string]any{"tools": s.toolsJSONFor(c.sess)}, 60000, "private")
		}
		return s.finish(e, map[string]any{"tools": s.toolsJSON()}, 300000, "public")
	case "tools/call":
		return s.callTool(ctx, c, e, m, notify, busy)
	case "resources/list":
		if err := noCursor(m.p); err != nil {
			return nil, err
		}
		return s.finish(e, map[string]any{"resources": s.resourceList()}, 0, "private")
	case "resources/read":
		return s.readResource(ctx, c, e, m)
	}
	return nil, errMethodNotFound(m.method)
}

// finish adds the modern per-result fields and encodes res. ttl < 0: not
// a cacheable result.
func (s *Server) finish(e *env, res map[string]any, ttl int64, scope string) (json.RawMessage, *RPCError) {
	if e.modern {
		res["resultType"] = "complete"
		res["_meta"] = map[string]any{metaServerInfo: s.opts.Info}
		if ttl >= 0 {
			res["ttlMs"] = ttl
			res["cacheScope"] = scope
		}
	}
	b, err := json.Marshal(res)
	if err != nil {
		return nil, newError(CodeInternalError, "internal error: result not encodable")
	}
	return b, nil
}

func noCursor(p map[string]json.RawMessage) *RPCError {
	if c, ok := p["cursor"]; ok && !bytes.Equal(c, []byte("null")) {
		return newError(CodeInvalidParams, "invalid params: unknown cursor (this server does not paginate)")
	}
	return nil
}

// parseInitialize validates legacy initialize params and negotiates the version.
func parseInitialize(p map[string]json.RawMessage) (string, Implementation, *RPCError) {
	var v string
	raw, ok := p["protocolVersion"]
	if !ok || raw[0] != '"' || json.Unmarshal(raw, &v) != nil {
		return "", Implementation{}, newError(CodeInvalidParams, "invalid params: initialize needs a protocolVersion string")
	}
	var ci Implementation
	if raw, ok := p["clientInfo"]; ok && !bytes.Equal(raw, []byte("null")) {
		if raw[0] != '{' || json.Unmarshal(raw, &ci) != nil {
			return "", Implementation{}, newError(CodeInvalidParams, "invalid params: clientInfo must be an Implementation object")
		}
	}
	if raw, ok := p["capabilities"]; ok && raw[0] != '{' {
		return "", Implementation{}, newError(CodeInvalidParams, "invalid params: capabilities must be an object")
	}
	return negotiateLegacy(v), sanitizeImpl(ci), nil
}

// negotiateLegacy returns v if it is a legacy version we serve, else our
// newest legacy version (the client disconnects if it cannot use it).
func negotiateLegacy(v string) string {
	for _, l := range legacyVersions {
		if l == v {
			return v
		}
	}
	return legacyVersions[0]
}

func (s *Server) initializeResult(version string) json.RawMessage {
	res := map[string]any{
		"protocolVersion": version,
		"capabilities":    s.capabilities(),
		"serverInfo":      s.opts.Info,
	}
	if s.opts.Instructions != "" {
		res["instructions"] = s.opts.Instructions
	}
	b, _ := json.Marshal(res)
	return b
}

type toolWire struct {
	Name        string           `json:"name"`
	Title       string           `json:"title,omitempty"`
	Description string           `json:"description,omitempty"`
	InputSchema json.RawMessage  `json:"inputSchema"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
}

// toolsJSON returns the encoded tools array, sorted by name.
func (s *Server) toolsJSON() json.RawMessage {
	if p := s.toolsCache.Load(); p != nil {
		return *p
	}
	s.mu.RLock()
	list := make([]toolWire, 0, len(s.tools))
	for _, t := range s.tools {
		list = append(list, toolWire{t.Name, t.Title, t.Description, t.InputSchema, t.Annotations})
	}
	s.mu.RUnlock()
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	b, err := json.Marshal(list)
	if err != nil {
		b = []byte("[]")
	}
	s.toolsCache.Store(&b)
	return b
}

// toolsJSONFor is tools/list as session sess sees it (Options.ToolView).
func (s *Server) toolsJSONFor(sess *Session) json.RawMessage {
	s.mu.RLock()
	tools := make([]Tool, 0, len(s.tools))
	for _, t := range s.tools {
		tools = append(tools, *t)
	}
	s.mu.RUnlock()
	list := make([]toolWire, 0, len(tools))
	for _, t := range tools {
		v, ok := s.opts.ToolView(sess, t)
		if !ok {
			continue
		}
		list = append(list, toolWire{t.Name, v.Title, v.Description, t.InputSchema, v.Annotations})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	b, err := json.Marshal(list)
	if err != nil {
		b = []byte("[]")
	}
	return b
}

type resourceWire struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

func (s *Server) resourceList() []resourceWire {
	s.mu.RLock()
	list := make([]resourceWire, 0, len(s.resources))
	for _, r := range s.resources {
		name := r.Name
		if name == "" {
			name = r.URI
		}
		list = append(list, resourceWire{r.URI, name, r.Title, r.Description, r.MimeType})
	}
	s.mu.RUnlock()
	sort.Slice(list, func(i, j int) bool { return list[i].URI < list[j].URI })
	return list
}

// progressSender throttles notifications/progress for one request.
type progressSender struct {
	mu     sync.Mutex
	notify func([]byte)
	token  json.RawMessage
	ctx    context.Context
	last   time.Time
	value  float64
	sent   bool
	closed bool
}

func (p *progressSender) send(progress, total float64, msg string) {
	if p == nil || math.IsNaN(progress) || math.IsInf(progress, 0) || math.IsNaN(total) || math.IsInf(total, 0) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.ctx.Err() != nil {
		return
	}
	now := time.Now()
	if p.sent && (progress <= p.value || now.Sub(p.last) < progressInterval) {
		return
	}
	params := map[string]any{"progressToken": p.token, "progress": progress}
	if total > 0 {
		params["total"] = total
	}
	if msg != "" {
		params["message"] = sanitize(msg, maxProgressMsg)
	}
	b, err := encodeNotification("notifications/progress", params)
	if err != nil {
		return
	}
	p.notify(b)
	p.last, p.value, p.sent = now, progress, true
}

func (p *progressSender) close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
}

func (s *Server) callTool(ctx context.Context, c *conn, e *env, m *message, notify func([]byte), busy bool) (json.RawMessage, *RPCError) {
	var name string
	if raw, ok := m.p["name"]; !ok || raw[0] != '"' || json.Unmarshal(raw, &name) != nil {
		return nil, newError(CodeInvalidParams, "invalid params: tools/call needs a name string")
	}
	args := json.RawMessage("{}")
	if raw, ok := m.p["arguments"]; ok && !bytes.Equal(raw, []byte("null")) {
		if raw[0] != '{' {
			return nil, newError(CodeInvalidParams, "invalid params: arguments must be an object")
		}
		args = raw
	}
	sess := c.sess
	if sess == nil { // cannot happen for approved sessions; be safe
		return nil, newError(CodeInternalError, "internal error: no session")
	}
	var ps *progressSender
	call := &Call{Name: name, Args: args, Session: sess, Client: e.client, Progress: func(float64, float64, string) {}}
	if notify != nil && e.progressToken != nil {
		ps = &progressSender{notify: notify, token: e.progressToken, ctx: ctx}
		call.Progress = ps.send
	}
	start := time.Now()
	if s.opts.OnCall != nil {
		s.opts.OnCall(sess, call)
	}
	done := func(r *Result, err error) {
		if s.opts.OnCallDone != nil {
			s.opts.OnCallDone(sess, call, r, err, time.Since(start))
		}
	}
	s.mu.RLock()
	tool := s.tools[name]
	s.mu.RUnlock()
	if tool == nil {
		done(nil, ErrUnknownTool)
		return nil, newError(CodeInvalidParams, "Unknown tool: %s", sanitize(name, 128))
	}
	if busy {
		r := ErrorResult("server busy: too many concurrent requests in this session, retry later")
		done(r, ErrBusy)
		return s.toolResult(e, r)
	}
	if ok, wait := sess.gate(&s.opts).allowCall(start); !ok {
		r := ErrorResult("rate limited, retry in %.1fs", math.Max(wait.Seconds(), 0.1))
		done(r, ErrRateLimited)
		return s.toolResult(e, r)
	}
	r, herr := runHandler(ctx, tool, call)
	ps.close()
	if herr != nil {
		var re *RPCError
		if errors.As(herr, &re) {
			done(nil, herr)
			return nil, re
		}
		r = &Result{Content: []Content{Text(herr.Error())}, IsError: true}
	}
	if r == nil {
		r = &Result{}
	}
	b, rerr := s.toolResult(e, r)
	if rerr == nil && len(b) > s.opts.MaxResultBytes {
		r = ErrorResult("tool result too large (%d bytes, limit %d)", len(b), s.opts.MaxResultBytes)
		if herr == nil {
			herr = ErrTooLarge
		}
		b, rerr = s.toolResult(e, r)
	} else if rerr != nil {
		r = ErrorResult("tool result could not be encoded")
		b, rerr = s.toolResult(e, r)
	}
	done(r, herr)
	return b, rerr
}

func (s *Server) toolResult(e *env, r *Result) (json.RawMessage, *RPCError) {
	content := r.Content
	if content == nil {
		content = []Content{}
	}
	res := map[string]any{"content": content, "isError": r.IsError}
	if r.Structured != nil {
		res["structuredContent"] = r.Structured
	}
	return s.finish(e, res, -1, "")
}

// runHandler runs a tool handler, turning a panic into an internal error.
func runHandler(ctx context.Context, t *Tool, c *Call) (r *Result, err error) {
	defer func() {
		if p := recover(); p != nil {
			r, err = nil, &RPCError{Code: CodeInternalError, Message: "internal error in tool " + t.Name}
		}
	}()
	return t.Handler(ctx, c)
}

func (s *Server) readResource(ctx context.Context, c *conn, e *env, m *message) (json.RawMessage, *RPCError) {
	if c.sess != nil {
		if ok, wait := c.sess.gate(&s.opts).allowCall(time.Now()); !ok {
			return nil, newError(CodeInternalError, "rate limited, retry in %.1fs", math.Max(wait.Seconds(), 0.1))
		}
	}
	var uri string
	if raw, ok := m.p["uri"]; !ok || raw[0] != '"' || json.Unmarshal(raw, &uri) != nil || uri == "" {
		return nil, newError(CodeInvalidParams, "invalid params: resources/read needs a uri string")
	}
	if len(uri) > maxURIBytes {
		return nil, newError(CodeInvalidParams, "invalid params: uri longer than %d bytes", maxURIBytes)
	}
	s.mu.RLock()
	res := s.resources[uri]
	reader := s.reader
	s.mu.RUnlock()
	var contents []ResourceContents
	var err error
	switch {
	case res != nil:
		contents, err = safeRead(func() ([]ResourceContents, error) { return res.Read(ctx, c.sess) })
	case reader != nil:
		contents, err = safeRead(func() ([]ResourceContents, error) { return reader(ctx, c.sess, uri) })
	default:
		err = ErrResourceNotFound
	}
	if err != nil {
		var re *RPCError
		switch {
		case errors.As(err, &re):
			return nil, re
		case errors.Is(err, ErrResourceNotFound):
			code := CodeInvalidParams
			if !e.modern {
				code = CodeResourceNotFoundLegacy
			}
			return nil, &RPCError{Code: code, Message: "Resource not found", Data: map[string]any{"uri": uri}}
		}
		return nil, newError(CodeInternalError, "internal error reading resource: %s", sanitize(err.Error(), 1024))
	}
	var est int64
	for i := range contents {
		if contents[i].URI == "" {
			contents[i].URI = uri
		}
		// Reject oversized blobs before base64/JSON encoding allocates them.
		est += int64(len(contents[i].Text)) + int64(len(contents[i].Blob))*4/3 + int64(len(contents[i].URI))
		if est > int64(s.opts.MaxResultBytes) {
			return nil, newError(CodeInternalError, "resource too large (%d bytes, limit %d)", est, s.opts.MaxResultBytes)
		}
	}
	if contents == nil {
		contents = []ResourceContents{}
	}
	b, rerr := s.finish(e, map[string]any{"contents": contents}, 0, "private")
	if rerr == nil && len(b) > s.opts.MaxResultBytes {
		return nil, newError(CodeInternalError, "resource too large (%d bytes, limit %d)", len(b), s.opts.MaxResultBytes)
	}
	return b, rerr
}

func safeRead(f func() ([]ResourceContents, error)) (rc []ResourceContents, err error) {
	defer func() {
		if p := recover(); p != nil {
			rc, err = nil, fmt.Errorf("resource reader panicked")
		}
	}()
	return f()
}
