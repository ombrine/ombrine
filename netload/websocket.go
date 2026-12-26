package netload

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// WebSocket transport: DialWebSocket opens a ws:/wss: connection with the
// same network policy as Fetch (Mixed Content, HSTS, bad ports, local
// network protection decided on the connected IP, cloud metadata, the
// loader's proxy settings) and performs the opening handshake with
// bounded response headers. Framing is the caller's job (webapi).

// WebSocket handshake limits.
const (
	maxWSHeaderBytes = 256 << 10 // whole handshake response head
	maxWSHeaderLine  = 8 << 10   // one status or header line
	maxWSProxyHead   = 64 << 10  // proxy CONNECT response head
)

// ErrWebSocketHandshake is wrapped by handshake failures.
var ErrWebSocketHandshake = errors.New("netload: WebSocket handshake failed")

// WebSocketRequest describes a WebSocket connection.
type WebSocketRequest struct {
	URL *url.URL // ws: or wss: (http:/https: are accepted as aliases)
	// Initiator and TopLevel are the document's URL and its top-level
	// document's URL, as for Request (Mixed Content, local network
	// access, cookies). A nil Initiator is treated as a public document.
	Initiator *url.URL
	TopLevel  *url.URL
	// InitiatorAddressSpace overrides the address space derived from
	// Initiator (see Request).
	InitiatorAddressSpace AddressSpace
	// Origin is the serialized Origin header ("null" if empty).
	Origin    string
	Protocols []string
	// SiteForCookies is the document's site for cookies (cross-site
	// frames and opaque origins: a URL cross-site with everything); nil
	// derives it from Initiator/TopLevel like a fetch.
	SiteForCookies *url.URL
	// UserAgent overrides the loader's User-Agent.
	UserAgent string
	// DisableCompression disables offering RFC 7692 permessage-deflate.
	DisableCompression bool
}

// WebSocketConn is an open WebSocket connection after a successful
// opening handshake.
type WebSocketConn struct {
	Conn net.Conn
	// Reader reads from Conn; it may already hold the first frames.
	Reader     *bufio.Reader
	URL        *url.URL         // URL connected to (after an HSTS upgrade)
	Protocol   string           // selected subprotocol ("" if none)
	Extensions string           // negotiated Sec-WebSocket-Extensions ("" if none)
	Deflate    WebSocketDeflate // negotiated permessage-deflate parameters
	Header     http.Header
}

// WebSocketAccept computes Sec-WebSocket-Accept for a key (RFC 6455).
func WebSocketAccept(key string) string {
	h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(h[:])
}

func wsErr(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrWebSocketHandshake, fmt.Sprintf(format, a...))
}

// DialWebSocket connects and performs the opening handshake. Cancel ctx
// (or give it a deadline) to bound the whole connection setup.
func (l *Loader) DialWebSocket(ctx context.Context, wr WebSocketRequest) (*WebSocketConn, error) {
	l.init()
	if wr.URL == nil {
		return nil, ErrNilURL
	}
	u := StripFragment(wr.URL)
	u.User = nil
	switch strings.ToLower(u.Scheme) {
	case "ws", "wss":
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedScheme, u.Scheme)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Hostname() == "" {
		return nil, ErrInvalidURL
	}
	if l.Blocker != nil {
		br := Request{URL: u, Initiator: wr.Initiator, TopLevel: wr.TopLevel}
		if l.blocked(ctx, &br, u, BlockWebSocket) {
			return nil, fmt.Errorf("%w: %s", ErrBlockedByClient, u.Redacted())
		}
	}
	// The host and path go into a raw request line and Host header:
	// callers may pass a *url.URL that net/url accepted with spaces or
	// controls in it (ParseURL never produces one).
	if !netHostOK(u.Host) || !requestLineSafe(u.Host) || !requestLineSafe(u.EscapedPath()) || !requestLineSafe(u.RawQuery) {
		return nil, ErrInvalidURL
	}
	if _, has := ctx.Deadline(); !has {
		// the handshake is always bounded, also for callers without a
		// deadline
		timeout := l.Timeout
		if timeout <= 0 {
			timeout = DefaultTimeout
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	initiator := wr.Initiator
	space := wr.InitiatorAddressSpace
	if initiator == nil {
		// a WebSocket always belongs to a document; without one, judge it
		// as a page on a public address
		initiator = nullSite
		if space == AddressUnknown {
			space = AddressPublic
		}
	}
	freq := &Request{URL: u, Dest: DestEmpty, Initiator: initiator, TopLevel: wr.TopLevel, InitiatorAddressSpace: space}
	if !l.AllowMixedContent && MixedContentPolicy(freq, u) == MixedContentBlock {
		return nil, fmt.Errorf("%w: %s", ErrMixedContent, u.Redacted())
	}
	if l.HSTS != nil {
		if up, ok := l.HSTS.Upgrade(u); ok {
			u = up
			freq.URL = u
			if l.Blocker != nil && l.blocked(ctx, freq, u, BlockWebSocket) {
				return nil, fmt.Errorf("%w: %s", ErrBlockedByClient, u.Redacted())
			}
		}
	}
	if err := checkPort(u); err != nil {
		return nil, err
	}
	secure := u.Scheme == "wss"
	httpURL := *u
	httpURL.Scheme = "http"
	if secure {
		httpURL.Scheme = "https"
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if secure {
			port = "443"
		}
	}
	hostname := u.Hostname()
	addr := net.JoinHostPort(hostname, port)
	class := l.netClassFor(freq, u, "GET", false)

	conn, tlsDone, stale, err := l.wsConnectTLSStale(ctx, class, netPartition(freq, &httpURL), &httpURL, addr, secure)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			conn.Close()
		}
	}()
	// The handshake is bounded by ctx: a deadline and cancellation.
	// Closing the TCP connection aborts TLS too; the closure must not
	// read conn, which is reassigned below.
	raw := conn
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	if dl, has := ctx.Deadline(); has {
		conn.SetDeadline(dl)
	}
	if secure && !tlsDone {
		// through a proxy tunnel (never ECH, as for http requests) or a
		// supplied client: the same handshake bound as the dialer's
		tc := tls.Client(conn, l.wsTLSConfig(hostname))
		hctx, cancel := context.WithTimeout(ctx, tlsHandshakeLimit)
		err := tc.HandshakeContext(hctx)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("netload: %w", tlsHandshakeError(err))
		}
		if stale != nil && stale() {
			return nil, ErrNetworkChanged
		}
		conn = tc
	}

	var kb [16]byte
	rand.Read(kb[:])
	key := base64.StdEncoding.EncodeToString(kb[:])
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	if u.RawQuery != "" || u.ForceQuery {
		path += "?" + u.RawQuery
	}
	origin := wr.Origin
	if origin == "" {
		origin = "null"
	}
	ua := wr.UserAgent
	if ua == "" {
		ua = l.userAgentFor(ctx, freq, u)
	}
	uap := UAProfileOf(ua)
	cctx := l.cookieContext(freq, &httpURL, "GET")
	cctx.TopLevelNav = false
	if wr.SiteForCookies != nil {
		cctx.SiteForCookies = wr.SiteForCookies
	}
	var ch string
	if l.Jar != nil {
		if j, ok := l.Jar.(*CookieJar); ok {
			ch = j.CookieHeader(&httpURL, cctx)
		} else if SameSite(&httpURL, cctx.SiteForCookies) {
			var parts []string
			for _, c := range l.Jar.Cookies(&httpURL) {
				parts = append(parts, c.Name+"="+c.Value)
			}
			ch = strings.Join(parts, "; ")
		}
	}
	offerDeflate := !wr.DisableCompression
	gpc := l.GPC != nil && l.GPC()
	var b strings.Builder
	b.WriteString("GET " + path + " HTTP/1.1\r\n")
	if uap.Family == UAFamilyChromium {
		// Chrome 156 opening handshake header set and wire order.
		b.WriteString("Host: " + u.Host + "\r\n")
		b.WriteString("Connection: Upgrade\r\n")
		b.WriteString("Pragma: no-cache\r\n")
		b.WriteString("Cache-Control: no-cache\r\n")
		b.WriteString("User-Agent: " + headerSafe(ua) + "\r\n")
		b.WriteString("Upgrade: websocket\r\n")
		b.WriteString("Origin: " + headerSafe(origin) + "\r\n")
		b.WriteString("Sec-WebSocket-Version: 13\r\n")
		if ae := uap.AcceptEncoding(DestEmpty); ae != "" {
			b.WriteString("Accept-Encoding: " + headerSafe(ae) + "\r\n")
		}
		if al := l.acceptLanguageFor(uap); al != "" {
			b.WriteString("Accept-Language: " + headerSafe(al) + "\r\n")
		}
		if gpc {
			b.WriteString("Sec-GPC: 1\r\n")
		}
		if ch != "" {
			b.WriteString("Cookie: " + headerSafe(ch) + "\r\n")
		}
		b.WriteString("Sec-WebSocket-Key: " + key + "\r\n")
		if offerDeflate {
			b.WriteString("Sec-WebSocket-Extensions: " + wsOfferDeflate + "\r\n")
		}
		if len(wr.Protocols) > 0 {
			b.WriteString("Sec-WebSocket-Protocol: " + headerSafe(strings.Join(wr.Protocols, ", ")) + "\r\n")
		}
	} else {
		b.WriteString("Host: " + u.Host + "\r\n")
		b.WriteString("Upgrade: websocket\r\nConnection: Upgrade\r\n")
		b.WriteString("Sec-WebSocket-Key: " + key + "\r\n")
		b.WriteString("Sec-WebSocket-Version: 13\r\n")
		b.WriteString("Origin: " + headerSafe(origin) + "\r\n")
		b.WriteString("User-Agent: " + headerSafe(ua) + "\r\n")
		if gpc {
			b.WriteString("Sec-GPC: 1\r\n")
		}
		if offerDeflate {
			b.WriteString("Sec-WebSocket-Extensions: " + wsOfferDeflate + "\r\n")
		}
		if len(wr.Protocols) > 0 {
			b.WriteString("Sec-WebSocket-Protocol: " + headerSafe(strings.Join(wr.Protocols, ", ")) + "\r\n")
		}
		if ch != "" {
			b.WriteString("Cookie: " + headerSafe(ch) + "\r\n")
		}
	}
	b.WriteString("\r\n")
	if _, err := io.WriteString(conn, b.String()); err != nil {
		return nil, fmt.Errorf("netload: %w", err)
	}
	br := bufio.NewReaderSize(conn, 64<<10)
	head, err := readBoundedHead(br, maxWSHeaderBytes)
	if err != nil {
		return nil, err
	}
	hreq, err := httpRequest(context.Background(), "GET", &httpURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidURL, err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(head)), hreq)
	if err != nil {
		return nil, wsErr("%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 101 || !resp.ProtoAtLeast(1, 1) {
		return nil, wsErr("Unexpected response code: %d (%s)", resp.StatusCode, resp.Proto)
	}
	upVals := resp.Header.Values("Upgrade")
	if len(upVals) != 1 || !strings.EqualFold(trimHTTPWhitespace(upVals[0]), "websocket") || !headerHasToken(resp.Header, "Connection", "upgrade") {
		return nil, wsErr("missing Upgrade/Connection headers")
	}
	accVals := resp.Header.Values("Sec-WebSocket-Accept")
	if len(accVals) != 1 || accVals[0] != WebSocketAccept(key) {
		return nil, wsErr("Incorrect 'Sec-WebSocket-Accept' header value")
	}
	protoVals := resp.Header.Values("Sec-WebSocket-Protocol")
	if len(protoVals) > 1 {
		return nil, wsErr("duplicate 'Sec-WebSocket-Protocol' header")
	}
	proto := ""
	if len(protoVals) == 1 {
		proto = protoVals[0]
	}
	if proto != "" && !containsString(wr.Protocols, proto) {
		return nil, wsErr("Sent non-empty 'Sec-WebSocket-Protocol' header but no response was received")
	}
	exts, defl, err := parseWSExtensions(resp.Header.Values("Sec-WebSocket-Extensions"), offerDeflate)
	if err != nil {
		return nil, err
	}
	if l.Jar != nil {
		if cks := responseCookies(resp.Header); len(cks) > 0 {
			if j, ok := l.Jar.(*CookieJar); ok {
				j.SetCookiesFromResponse(&httpURL, cks, cctx)
			} else if SameSite(&httpURL, cctx.SiteForCookies) {
				l.Jar.SetCookies(&httpURL, cks)
			}
		}
	}
	if !stop() {
		return nil, fmt.Errorf("netload: %w", context.Cause(ctx))
	}
	conn.SetDeadline(time.Time{})
	ok = true
	return &WebSocketConn{Conn: conn, Reader: br, URL: u, Protocol: proto, Extensions: exts, Deflate: defl, Header: resp.Header}, nil
}

// requestLineSafe reports whether s may appear in a raw HTTP/1.1 request
// line or Host header: no spaces, C0 controls, DEL or non-ASCII bytes.
func requestLineSafe(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] >= 0x7f {
			return false
		}
	}
	return true
}

// headerSafe drops CR, LF and NUL so a value cannot inject header lines.
func headerSafe(s string) string {
	if !strings.ContainsAny(s, "\r\n\x00") {
		return s
	}
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == 0 {
			return -1
		}
		return r
	}, s)
}

func headerHasToken(h http.Header, name, tok string) bool {
	for _, v := range h.Values(name) {
		for _, p := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(p), tok) {
				return true
			}
		}
	}
	return false
}

func containsString(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// readBoundedHead reads an HTTP response head (status line, headers and
// the empty line) of at most max bytes, each line at most
// maxWSHeaderLine bytes. Bytes after the head stay in br.
func readBoundedHead(br *bufio.Reader, max int) ([]byte, error) {
	var head []byte
	for lines := 0; ; lines++ {
		line, err := br.ReadSlice('\n')
		if len(line) > maxWSHeaderLine || err == bufio.ErrBufferFull {
			return nil, wsErr("response header line too long")
		}
		if err != nil {
			return nil, wsErr("reading response: %v", err)
		}
		if len(head)+len(line) > max {
			return nil, wsErr("response headers too large")
		}
		head = append(head, line...)
		if lines > 0 && (len(line) == 1 || len(line) == 2 && line[0] == '\r') {
			return head, nil
		}
	}
}

// wsTLSConfig is the TLS configuration for wss: (the supplied client's
// transport configuration if any, so tests' root CAs apply).
func (l *Loader) wsTLSConfig(host string) *tls.Config {
	var c *tls.Config
	if l.client != nil {
		if t, ok := l.client.Transport.(*http.Transport); ok && t.TLSClientConfig != nil {
			c = t.TLSClientConfig.Clone()
		}
	}
	if c == nil {
		c = NewTLSConfig() // tlsconfig.go
	}
	c.ServerName = host
	c.NextProtos = []string{"http/1.1"}
	if ta := l.Net.anchors(); ta != nil && c.RootCAs == nil && l.client == nil {
		l.Net.useAnchors(c, ta) // added roots (trust.go)
	}
	if c.MinVersion < tls.VersionTLS12 {
		c.MinVersion = tls.VersionTLS12
	}
	return c
}

// wsConnect returns a TCP connection to addr (the WebSocket server),
// directly or tunnelled through the HTTP(S) proxy the loader's transport
// would use for target.
func (l *Loader) wsConnect(ctx context.Context, class netClass, part string, target *url.URL, addr string) (net.Conn, error) {
	c, _, err := l.wsConnectTLS(ctx, class, part, target, addr, false)
	return c, err
}

// wsConnectTLS is wsConnect for a wss: URL when secure: a direct
// connection of the loader's own pools then comes back with TLS done
// (tlsDone) by the partition's dialer, exactly as for an https request:
// ECH from the host's HTTPS record (port 443), the TLS handshake timeout,
// partitioned session resumption, added roots and the generation checks
// (localnet.go dialTLSProtos), offering http/1.1 only.
func (l *Loader) wsConnectTLS(ctx context.Context, class netClass, part string, target *url.URL, addr string, secure bool) (net.Conn, bool, error) {
	c, tlsDone, _, err := l.wsConnectTLSStale(ctx, class, part, target, addr, secure)
	return c, tlsDone, err
}

func (l *Loader) wsConnectTLSStale(ctx context.Context, class netClass, part string, target *url.URL, addr string, secure bool) (net.Conn, bool, func() bool, error) {
	// DialWebSocket checks these too; checked again here so no caller can
	// connect for a URL that would inject into the request line
	if target == nil || !netHostOK(target.Host) || !requestLineSafe(target.Host) ||
		!requestLineSafe(target.EscapedPath()) || !requestLineSafe(target.RawQuery) || !requestLineSafe(addr) {
		return nil, false, nil, ErrInvalidURL
	}
	proxy := http.ProxyFromEnvironment
	dial := func(ctx context.Context, network, a string) (net.Conn, error) {
		return (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, network, a)
	}
	var g *guardDialer
	var stale func() bool
	if l.client != nil {
		if t, ok := l.client.Transport.(*http.Transport); ok {
			proxy = t.Proxy
			if t.DialContext != nil {
				dial = t.DialContext
			}
		}
	} else {
		// the partition's dialer (DNS cache, connection caps); the
		// connection itself is never pooled
		g = l.pool(part, class, false).dialer
		stale = g.stale
		proxy = g.proxyFunc(http.ProxyFromEnvironment)
		dial = g.DialContext
	}
	ctx, _ = withDialInfo(ctx)
	var pu *url.URL
	if proxy != nil {
		preq, err := httpRequest(ctx, "GET", target)
		if err != nil {
			return nil, false, nil, fmt.Errorf("%w: %v", ErrInvalidURL, err)
		}
		if pu, err = proxy(preq); err != nil {
			return nil, false, nil, fmt.Errorf("netload: %w", err)
		}
	}
	if pu == nil {
		if secure && g != nil {
			c, err := g.dialTLSProtos(ctx, "tcp", addr, []string{"http/1.1"})
			if err != nil {
				return nil, false, nil, fmt.Errorf("netload: %w", err)
			}
			return c, true, stale, nil
		}
		c, err := dial(ctx, "tcp", addr)
		if err != nil {
			return nil, false, nil, fmt.Errorf("netload: %w", err)
		}
		return c, false, stale, nil
	}
	// Through the proxy: CONNECT tunnel (ws: as well, as browsers do).
	var c net.Conn
	switch strings.ToLower(pu.Scheme) {
	case "http", "https":
	default:
		// never fall back to a direct connection (it would bypass the
		// user's proxy and reveal their address)
		return nil, false, nil, fmt.Errorf("netload: unsupported proxy scheme %q for WebSocket", pu.Scheme)
	}
	pport := pu.Port()
	if pport == "" {
		pport = "80"
		if strings.EqualFold(pu.Scheme, "https") {
			pport = "443"
		}
	}
	c, err := dial(ctx, "tcp", net.JoinHostPort(pu.Hostname(), pport))
	if err != nil {
		return nil, false, nil, fmt.Errorf("netload: proxy: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			c.Close()
		}
	}()
	raw := c // c is reassigned below; the closure must not read it
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	if dl, has := ctx.Deadline(); has {
		c.SetDeadline(dl)
	}
	if strings.EqualFold(pu.Scheme, "https") {
		pcfg := NewTLSConfig() // tlsconfig.go
		pcfg.ServerName = pu.Hostname()
		if ta := l.Net.anchors(); ta != nil && l.client == nil {
			l.Net.useAnchors(pcfg, ta) // added roots (trust.go)
		}
		tc := tls.Client(c, pcfg)
		hctx, cancel := context.WithTimeout(ctx, tlsHandshakeLimit)
		err := tc.HandshakeContext(hctx)
		cancel()
		if err != nil {
			return nil, false, nil, fmt.Errorf("netload: proxy: %w", tlsHandshakeError(err))
		}
		if stale != nil && stale() {
			return nil, false, nil, ErrNetworkChanged
		}
		c = tc
	}
	if !requestLineSafe(addr) {
		return nil, false, nil, ErrInvalidURL
	}
	var b strings.Builder
	b.WriteString("CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\n")
	if pu.User != nil {
		pw, _ := pu.User.Password()
		b.WriteString("Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(pu.User.Username()+":"+pw)) + "\r\n")
	}
	b.WriteString("\r\n")
	if _, err := io.WriteString(c, b.String()); err != nil {
		return nil, false, nil, fmt.Errorf("netload: proxy: %w", err)
	}
	// Read the CONNECT response byte-exactly: a buffered reader could
	// swallow the start of the TLS or WebSocket stream.
	head, err := readHeadUnbuffered(c, maxWSProxyHead)
	if err != nil {
		return nil, false, nil, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(head)), nil)
	if err != nil {
		return nil, false, nil, fmt.Errorf("netload: proxy: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, false, nil, fmt.Errorf("netload: proxy CONNECT: %s", resp.Status)
	}
	if !stop() {
		return nil, false, nil, fmt.Errorf("netload: %w", context.Cause(ctx))
	}
	c.SetDeadline(time.Time{})
	ok = true
	return c, false, stale, nil
}

// readHeadUnbuffered reads a response head one byte at a time up to the
// empty line (bounded by max).
func readHeadUnbuffered(r io.Reader, max int) ([]byte, error) {
	var head []byte
	var one [1]byte
	for len(head) < max {
		if _, err := io.ReadFull(r, one[:]); err != nil {
			return nil, fmt.Errorf("netload: proxy: %w", err)
		}
		head = append(head, one[0])
		if bytes.HasSuffix(head, []byte("\r\n\r\n")) || bytes.HasSuffix(head, []byte("\n\n")) {
			return head, nil
		}
	}
	return nil, errors.New("netload: proxy: response headers too large")
}
