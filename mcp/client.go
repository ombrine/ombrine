package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// Client is a small MCP client (stdio or Streamable HTTP) for tests and
// harnesses. It speaks the modern protocol by default; SetLegacy switches
// to the initialize handshake. Methods are goroutine-safe.
type Client struct {
	info     Implementation
	version  string // modern protocol version sent in _meta
	maxBytes int

	hsMu       sync.Mutex // serializes the legacy handshake (held across its requests)
	initMu     sync.Mutex // guards legacy, negotiated, inited and sid (never held across I/O)
	legacy     string     // requested legacy version, "" = modern
	negotiated string // legacy version agreed by initialize
	inited     bool

	nextID atomic.Int64

	// stdio
	w       io.Writer
	wmu     sync.Mutex
	pmu     sync.Mutex
	pending map[string]chan *wireMsg
	prog    map[string]func(p, total float64, msg string)
	rdone   chan struct{}
	rerr    error

	// HTTP
	url, token string
	hc         *http.Client
	sid        string
	gmu        sync.Mutex
	grant      string // modern: the server's GrantHeader secret, sent back on every request
}

// Grant returns the grant secret the server issued (modern HTTP; "" if
// none yet).
func (c *Client) Grant() string {
	c.gmu.Lock()
	defer c.gmu.Unlock()
	return c.grant
}

// SetGrant sets (or clears with "") the grant secret sent with modern
// HTTP requests.
func (c *Client) SetGrant(g string) {
	c.gmu.Lock()
	c.grant = g
	c.gmu.Unlock()
}

// HTTPError is a non-JSON-RPC HTTP failure seen by the Client.
type HTTPError struct {
	StatusCode int
	Body       string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("mcp: HTTP %d: %s", e.StatusCode, strings.TrimSpace(e.Body))
}

// wireMsg is any incoming message, decoded loosely.
type wireMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	} `json:"error"`
}

func (m *wireMsg) rpcError(status int) *RPCError {
	e := &RPCError{Code: m.Error.Code, Message: m.Error.Message, HTTPStatus: status}
	if len(m.Error.Data) > 0 {
		e.Data = m.Error.Data
	}
	return e
}

const clientMaxBytes = 64 << 20

// NewStdioClient returns a client reading server messages from r (the
// server's stdout) and writing to w (the server's stdin).
func NewStdioClient(r io.Reader, w io.Writer, info Implementation) *Client {
	c := &Client{
		info: info, version: LatestVersion, maxBytes: clientMaxBytes,
		w: w, pending: map[string]chan *wireMsg{}, prog: map[string]func(float64, float64, string){},
		rdone: make(chan struct{}),
	}
	go c.readLoop(r)
	return c
}

// NewHTTPClient returns a client POSTing to url with the bearer token.
func NewHTTPClient(url, token string, info Implementation) *Client {
	return &Client{
		info: info, version: LatestVersion, maxBytes: clientMaxBytes,
		url: url, token: token, hc: http.DefaultClient,
		prog: map[string]func(float64, float64, string){},
	}
}

// SetHTTPClient replaces the http.Client used (HTTP clients only).
func (c *Client) SetHTTPClient(hc *http.Client) { c.hc = hc }

// SetVersion sets the protocol version sent by modern requests.
func (c *Client) SetVersion(v string) { c.version = v }

// SetLegacy makes the client open with an initialize handshake requesting
// version (e.g. "2025-11-25"), as legacy clients do. Call before the
// first request.
func (c *Client) SetLegacy(version string) {
	c.initMu.Lock()
	c.legacy = version
	c.inited = false
	c.initMu.Unlock()
}

// NegotiatedVersion is the version agreed by initialize (legacy) or the
// modern version.
func (c *Client) NegotiatedVersion() string {
	c.initMu.Lock()
	defer c.initMu.Unlock()
	if c.legacy != "" {
		return c.negotiated
	}
	return c.version
}

// SessionID is the legacy Mcp-Session-Id (HTTP), if any.
func (c *Client) SessionID() string {
	c.initMu.Lock()
	defer c.initMu.Unlock()
	return c.sid
}

func (c *Client) isHTTP() bool { return c.url != "" }

func (c *Client) readLoop(r io.Reader) {
	defer close(c.rdone)
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := readFullLine(br, c.maxBytes)
		if len(bytes.TrimSpace(line)) > 0 {
			var m wireMsg
			if json.Unmarshal(line, &m) == nil {
				c.deliver(&m)
			}
		}
		if err != nil {
			c.pmu.Lock()
			c.rerr = err
			c.pmu.Unlock()
			return
		}
	}
}

func readFullLine(br *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if len(line)+len(chunk) <= max {
			line = append(line, chunk...)
		} else {
			line = nil
			max = -1 // discard the rest of an oversized line
		}
		if err != bufio.ErrBufferFull {
			return line, err
		}
	}
}

// deliver routes an incoming stdio message.
func (c *Client) deliver(m *wireMsg) {
	if m.Method != "" {
		c.notification(m)
		return
	}
	if len(m.ID) == 0 {
		return
	}
	_, key, err := parseID(m.ID)
	if err != nil {
		return
	}
	c.pmu.Lock()
	ch := c.pending[key]
	delete(c.pending, key)
	c.pmu.Unlock()
	if ch != nil {
		ch <- m
	}
}

func (c *Client) notification(m *wireMsg) {
	if m.Method != "notifications/progress" {
		return
	}
	var p struct {
		Token    json.RawMessage `json:"progressToken"`
		Progress float64         `json:"progress"`
		Total    float64         `json:"total"`
		Message  string          `json:"message"`
	}
	if json.Unmarshal(m.Params, &p) != nil {
		return
	}
	_, key, err := parseID(p.Token)
	if err != nil {
		return
	}
	c.pmu.Lock()
	fn := c.prog[key]
	c.pmu.Unlock()
	if fn != nil {
		fn(p.Progress, p.Total, p.Message)
	}
}

// ensureInit runs the legacy initialize handshake once.
func (c *Client) ensureInit(ctx context.Context) error {
	c.hsMu.Lock()
	defer c.hsMu.Unlock()
	c.initMu.Lock()
	legacy, inited := c.legacy, c.inited
	c.initMu.Unlock()
	if legacy == "" || inited {
		return nil
	}
	params, _ := json.Marshal(map[string]any{
		"protocolVersion": legacy,
		"capabilities":    map[string]any{},
		"clientInfo":      c.info,
	})
	var res struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := c.roundTrip(ctx, "initialize", params, "", &res, nil, true); err != nil {
		return err
	}
	c.initMu.Lock()
	c.negotiated = res.ProtocolVersion
	c.inited = true
	c.initMu.Unlock()
	return c.send(ctx, "notifications/initialized", nil, true)
}

// buildParams adds the request _meta to params (verbatim if params is a
// json.RawMessage).
func (c *Client) buildParams(params any, token json.RawMessage) (json.RawMessage, error) {
	if raw, ok := params.(json.RawMessage); ok {
		return raw, nil
	}
	var p map[string]json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &p); err != nil {
			return nil, fmt.Errorf("mcp: params must encode to a JSON object")
		}
	}
	if p == nil {
		p = map[string]json.RawMessage{}
	}
	meta := map[string]json.RawMessage{}
	if raw, ok := p["_meta"]; ok {
		_ = json.Unmarshal(raw, &meta)
	}
	c.initMu.Lock()
	modern := c.legacy == ""
	c.initMu.Unlock()
	if modern {
		meta[metaProtocolVersion], _ = json.Marshal(c.version)
		meta[metaClientInfo], _ = json.Marshal(c.info)
		if _, ok := meta[metaClientCapabilities]; !ok {
			meta[metaClientCapabilities] = json.RawMessage("{}")
		}
	}
	if token != nil {
		meta[metaProgressToken] = token
	}
	if len(meta) > 0 {
		p["_meta"], _ = json.Marshal(meta)
	}
	return json.Marshal(p)
}

// Call sends a request and decodes its result into result (if non-nil).
// The request _meta (protocol version, client info and capabilities) is
// added to params, unless params is a json.RawMessage, which is sent
// verbatim. JSON-RPC errors are returned as *RPCError.
func (c *Client) Call(ctx context.Context, method string, params any, result any) error {
	return c.call(ctx, method, params, result, nil)
}

func (c *Client) call(ctx context.Context, method string, params, result any, onProgress func(p, total float64, msg string)) error {
	if err := c.ensureInit(ctx); err != nil {
		return err
	}
	var token json.RawMessage
	if onProgress != nil {
		token, _ = json.Marshal("p" + strconv.FormatInt(c.nextID.Add(1), 10))
		_, key, _ := parseID(token)
		c.pmu.Lock()
		c.prog[key] = onProgress
		c.pmu.Unlock()
		defer func() {
			c.pmu.Lock()
			delete(c.prog, key)
			c.pmu.Unlock()
		}()
	}
	body, err := c.buildParams(params, token)
	if err != nil {
		return err
	}
	return c.roundTrip(ctx, method, body, nameOf(method, body), result, onProgress, false)
}

// nameOf extracts the Mcp-Name source value from params.
func nameOf(method string, params json.RawMessage) string {
	field := ""
	switch method {
	case "tools/call", "prompts/get":
		field = "name"
	case "resources/read":
		field = "uri"
	default:
		return ""
	}
	var p map[string]json.RawMessage
	_ = json.Unmarshal(params, &p)
	var s string
	_ = json.Unmarshal(p[field], &s)
	return s
}

// encodeHeaderValue encodes a value for Mcp-Name / Mcp-Param-* headers.
func encodeHeaderValue(s string) string {
	need := strings.HasPrefix(s, "=?base64?") && strings.HasSuffix(s, "?=")
	if s != "" && (s[0] == ' ' || s[0] == '\t' || s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
		need = true
	}
	for i := 0; i < len(s) && !need; i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			need = true
		}
	}
	if !need {
		return s
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(s)) + "?="
}

func (c *Client) roundTrip(ctx context.Context, method string, params json.RawMessage, name string, result any, onProgress func(float64, float64, string), initializing bool) error {
	id := c.nextID.Add(1)
	idRaw := json.RawMessage(strconv.FormatInt(id, 10))
	req := map[string]any{"jsonrpc": "2.0", "id": idRaw, "method": method}
	if params != nil {
		req["params"] = params
	}
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	var resp *wireMsg
	var status int
	if c.isHTTP() {
		resp, status, err = c.postRequest(ctx, method, name, b, idRaw, initializing)
	} else {
		resp, err = c.stdioRequest(ctx, b, "n:"+strconv.FormatInt(id, 10), idRaw)
	}
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return resp.rpcError(status)
	}
	if result != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, result); err != nil {
			return fmt.Errorf("mcp: decoding %s result: %w", method, err)
		}
	}
	return nil
}

func (c *Client) writeLine(b []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err := c.w.Write(append(append([]byte{}, b...), '\n'))
	return err
}

func (c *Client) stdioRequest(ctx context.Context, b []byte, key string, idRaw json.RawMessage) (*wireMsg, error) {
	ch := make(chan *wireMsg, 1)
	c.pmu.Lock()
	c.pending[key] = ch
	c.pmu.Unlock()
	unregister := func() {
		c.pmu.Lock()
		delete(c.pending, key)
		c.pmu.Unlock()
	}
	if err := c.writeLine(b); err != nil {
		unregister()
		return nil, err
	}
	select {
	case m := <-ch:
		return m, nil
	case <-ctx.Done():
		unregister()
		n, _ := encodeNotification("notifications/cancelled", map[string]any{"requestId": idRaw, "reason": "cancelled by the client"})
		_ = c.writeLine(n)
		return nil, ctx.Err()
	case <-c.rdone:
		c.pmu.Lock()
		err := c.rerr
		c.pmu.Unlock()
		select { // a response may have raced with EOF
		case m := <-ch:
			return m, nil
		default:
		}
		if err == nil || errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, fmt.Errorf("mcp: connection closed: %w", err)
	}
}

func (c *Client) newHTTPRequest(ctx context.Context, httpMethod, method, name string, body []byte, initializing bool) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, httpMethod, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hd := req.Header
	hd.Set("Content-Type", "application/json")
	hd.Set("Accept", "application/json, text/event-stream")
	if c.token != "" {
		hd.Set("Authorization", "Bearer "+c.token)
	}
	if !initializing {
		c.initMu.Lock()
		legacy, negotiated, sid := c.legacy, c.negotiated, c.sid
		c.initMu.Unlock()
		if legacy == "" {
			hd.Set("Mcp-Protocol-Version", c.version)
			if g := c.Grant(); g != "" {
				hd.Set(GrantHeader, g)
			}
		} else {
			hd.Set("Mcp-Protocol-Version", negotiated)
			if sid != "" {
				hd.Set("Mcp-Session-Id", sid)
			}
		}
	}
	if method != "" {
		hd.Set("Mcp-Method", method)
	}
	switch method {
	case "tools/call", "prompts/get", "resources/read":
		hd.Set("Mcp-Name", encodeHeaderValue(name))
	}
	return req, nil
}

func (c *Client) postRequest(ctx context.Context, method, name string, body []byte, idRaw json.RawMessage, initializing bool) (*wireMsg, int, error) {
	req, err := c.newHTTPRequest(ctx, http.MethodPost, method, name, body, initializing)
	if err != nil {
		return nil, 0, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	c.initMu.Lock()
	if initializing {
		if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
			c.sid = sid
		}
	}
	modern := c.legacy == ""
	c.initMu.Unlock()
	if g := resp.Header.Get(GrantHeader); g != "" && modern {
		c.SetGrant(g)
	}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch mt {
	case "application/json":
		data, err := io.ReadAll(io.LimitReader(resp.Body, int64(c.maxBytes)))
		if err != nil {
			return nil, resp.StatusCode, err
		}
		var m wireMsg
		if err := json.Unmarshal(data, &m); err != nil || (m.Error == nil && m.Result == nil) {
			return nil, resp.StatusCode, &HTTPError{resp.StatusCode, string(data)}
		}
		return &m, resp.StatusCode, nil
	case "text/event-stream":
		return c.readSSE(resp, idRaw)
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return nil, resp.StatusCode, &HTTPError{resp.StatusCode, string(data)}
}

// readSSE reads events until the response to idRaw arrives.
// Bounds of an HTTP response's event stream (readSSE).
const (
	sseStreamFactor = 4
	sseMaxEvents    = 100000
)

func (c *Client) readSSE(resp *http.Response, idRaw json.RawMessage) (*wireMsg, int, error) {
	// bounded: one event's data at most maxBytes, the whole stream
	// sseStreamFactor times that, at most sseMaxEvents events
	br := bufio.NewReaderSize(io.LimitReader(resp.Body, int64(c.maxBytes)*sseStreamFactor), 64<<10)
	_, want, _ := parseID(idRaw)
	var data []byte
	events := 0
	for {
		line, err := readFullLine(br, c.maxBytes)
		line = bytes.TrimRight(line, "\r\n")
		switch {
		case len(line) == 0 && len(data) > 0:
			if events++; events > sseMaxEvents {
				return nil, resp.StatusCode, errors.New("mcp: too many events in the response stream")
			}
			var m wireMsg
			if json.Unmarshal(data, &m) == nil {
				if m.Method != "" {
					c.notification(&m)
				} else if _, key, perr := parseID(m.ID); perr == nil && key == want {
					return &m, resp.StatusCode, nil
				}
			}
			data = data[:0]
		case bytes.HasPrefix(line, []byte("data:")):
			v := bytes.TrimPrefix(line[5:], []byte(" "))
			if len(data)+len(v)+1 > c.maxBytes {
				return nil, resp.StatusCode, errors.New("mcp: event too large")
			}
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, v...)
		}
		if err != nil {
			return nil, resp.StatusCode, fmt.Errorf("mcp: event stream ended without a response: %w", err)
		}
	}
}

// Notify sends a notification (params verbatim; nil omits them).
func (c *Client) Notify(method string, params any) error {
	return c.send(context.Background(), method, params, false)
}

func (c *Client) send(ctx context.Context, method string, params any, initializing bool) error {
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if !c.isHTTP() {
		return c.writeLine(b)
	}
	req, err := c.newHTTPRequest(ctx, http.MethodPost, method, "", b, false)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &HTTPError{resp.StatusCode, string(data)}
	}
	return nil
}

// Close ends the client: stdio closes w (if it is an io.Closer); a legacy
// HTTP client DELETEs its session.
func (c *Client) Close() error {
	if !c.isHTTP() {
		if cl, ok := c.w.(io.Closer); ok {
			return cl.Close()
		}
		return nil
	}
	c.initMu.Lock()
	sid := c.sid
	c.sid = ""
	c.inited = false
	c.initMu.Unlock()
	if sid == "" {
		return nil
	}
	req, err := http.NewRequest(http.MethodDelete, c.url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Mcp-Session-Id", sid)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return &HTTPError{StatusCode: resp.StatusCode}
	}
	return nil
}

// DiscoverResult is the server/discover result.
type DiscoverResult struct {
	ResultType        string                     `json:"resultType"`
	SupportedVersions []string                   `json:"supportedVersions"`
	Capabilities      map[string]json.RawMessage `json:"capabilities"`
	Instructions      string                     `json:"instructions,omitempty"`
	TTLMs             int64                      `json:"ttlMs"`
	CacheScope        string                     `json:"cacheScope"`
	Meta              map[string]json.RawMessage `json:"_meta,omitempty"`
	ServerInfo        Implementation             `json:"-"` // from _meta serverInfo
}

// ToolInfo is one tools/list entry.
type ToolInfo struct {
	Name        string           `json:"name"`
	Title       string           `json:"title,omitempty"`
	Description string           `json:"description,omitempty"`
	InputSchema json.RawMessage  `json:"inputSchema"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
}

// ResourceInfo is one resources/list entry.
type ResourceInfo struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

// CallToolResult is a tools/call result.
type CallToolResult struct {
	ResultType        string          `json:"resultType"`
	Content           []Content       `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError"`
}

// Text concatenates the result's text blocks.
func (r *CallToolResult) Text() string {
	var b strings.Builder
	for _, c := range r.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

// Discover calls server/discover.
func (c *Client) Discover(ctx context.Context) (*DiscoverResult, error) {
	var r DiscoverResult
	if err := c.Call(ctx, "server/discover", nil, &r); err != nil {
		return nil, err
	}
	if raw, ok := r.Meta[metaServerInfo]; ok {
		_ = json.Unmarshal(raw, &r.ServerInfo)
	}
	return &r, nil
}

const maxPages = 100

// ListTools calls tools/list (following pagination).
func (c *Client) ListTools(ctx context.Context) ([]ToolInfo, error) {
	var all []ToolInfo
	cursor := ""
	for i := 0; i < maxPages; i++ {
		var params any
		if cursor != "" {
			params = map[string]any{"cursor": cursor}
		}
		var r struct {
			Tools      []ToolInfo `json:"tools"`
			NextCursor string     `json:"nextCursor"`
		}
		if err := c.Call(ctx, "tools/list", params, &r); err != nil {
			return nil, err
		}
		all = append(all, r.Tools...)
		if r.NextCursor == "" {
			break
		}
		cursor = r.NextCursor
	}
	return all, nil
}

// CallTool calls tools/call; onProgress (optional) receives progress
// notifications. Cancelling ctx cancels the request (stdio:
// notifications/cancelled; HTTP: the response stream is closed).
func (c *Client) CallTool(ctx context.Context, name string, args any, onProgress func(p, total float64, msg string)) (*CallToolResult, error) {
	params := map[string]any{"name": name}
	if args != nil {
		params["arguments"] = args
	}
	var r CallToolResult
	if err := c.call(ctx, "tools/call", params, &r, onProgress); err != nil {
		return nil, err
	}
	return &r, nil
}

// ListResources calls resources/list (following pagination).
func (c *Client) ListResources(ctx context.Context) ([]ResourceInfo, error) {
	var all []ResourceInfo
	cursor := ""
	for i := 0; i < maxPages; i++ {
		var params any
		if cursor != "" {
			params = map[string]any{"cursor": cursor}
		}
		var r struct {
			Resources  []ResourceInfo `json:"resources"`
			NextCursor string         `json:"nextCursor"`
		}
		if err := c.Call(ctx, "resources/list", params, &r); err != nil {
			return nil, err
		}
		all = append(all, r.Resources...)
		if r.NextCursor == "" {
			break
		}
		cursor = r.NextCursor
	}
	return all, nil
}

// ReadResource calls resources/read.
func (c *Client) ReadResource(ctx context.Context, uri string) ([]ResourceContents, error) {
	var r struct {
		Contents []ResourceContents `json:"contents"`
	}
	if err := c.Call(ctx, "resources/read", map[string]any{"uri": uri}, &r); err != nil {
		return nil, err
	}
	return r.Contents, nil
}
