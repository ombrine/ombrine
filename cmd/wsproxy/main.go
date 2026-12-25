// Command wsproxy is the network relay of Ombrine compiled to
// WebAssembly (cmd/wasmdemo): a page cannot open TCP connections, so
// the module opens a WebSocket here and wsproxy dials the TCP connection
// for it, then copies bytes both ways. TLS runs in the module, end to
// end: for https the relay only sees ciphertext. Developer tool.
//
//	wsproxy [-addr 127.0.0.1:8090] [-token T] [-origin http://host:8080] [-allow-private] [-dns 1.1.1.1:53] [-cert server.crt -key server.key -client-ca ca.crt]
//
// Rules: a request needs the token (WebSocket subprotocol "bgo.<token>";
// a random one is generated and printed when -token is empty); only
// ports 80 and 443; the target's addresses must be public (loopback,
// private, link-local, CGNAT, multicast and reserved ranges are refused
// unless -allow-private, checked on the address actually dialed, so DNS
// rebinding gets nowhere); with -origin, only pages of those origins
// may connect. Connections are capped in number and closed when idle.
//
// The page asks for GET /dial?host=example.org&port=443. After the
// upgrade the relay's first message is a text frame: "ok" once the TCP
// connection is up (binary frames carry the stream from then on), or
// "err <code> <reason>" when it could not be made, followed by a close
// frame with the same code and reason (codes below; platform/web turns
// them into net errors for the error page). Token and origin failures
// are refused at the handshake (403) and get no reason.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/net/websocket"
)

const (
	maxConns      = 256
	dialTimeout   = 15 * time.Second
	idleTimeout   = 5 * time.Minute
	statusTimeout = 10 * time.Second
	maxFrame      = 1 << 20
	protoPrefix   = "bgo."
)

// Close codes of a connection the relay could not make (also in
// platform/web/relaystatus.go).
const (
	codeDNS       = 4001 // the DNS lookup failed
	codeNoHost    = 4002 // the name does not exist / has no address
	codeForbidden = 4003 // target host, port or address not allowed
	codeRefused   = 4004 // the TCP connection failed
	codeTimeout   = 4005 // the TCP connection timed out
	codeBusy      = 4006 // too many connections
)

// notAllowed is a dial attempt refused by the address rules.
type notAllowed string

func (e notAllowed) Error() string { return string(e) }

type relay struct {
	token         string
	origins       map[string]bool // empty: any
	allowPrivate  bool
	resolver      *net.Resolver // nil: the system resolver
	dnsServer     string        // -dns ("" for the system resolver)
	active        atomic.Int32
	inFlight      atomic.Int32 // handshakes + active + refusals in handler()
	maxConns      int          // 0 -> maxConns
	idleTimeout   time.Duration
	dialTimeout   time.Duration
	statusTimeout time.Duration
	dialTarget    func(ctx context.Context, host, port string) (net.Conn, int, string) // test hook
}

func (r *relay) connLimit() int {
	if r.maxConns > 0 {
		return r.maxConns
	}
	return maxConns
}

func (r *relay) idleDur() time.Duration {
	if r.idleTimeout > 0 {
		return r.idleTimeout
	}
	return idleTimeout
}

func (r *relay) dialDur() time.Duration {
	if r.dialTimeout > 0 {
		return r.dialTimeout
	}
	return dialTimeout
}

func (r *relay) statusDur() time.Duration {
	if r.statusTimeout > 0 {
		return r.statusTimeout
	}
	return statusTimeout
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8090", "listen address")
	token := flag.String("token", "", "token the page must present (default: random, printed)")
	origins := flag.String("origin", "", "comma-separated page origins allowed to connect (default: any)")
	allowPrivate := flag.Bool("allow-private", false, "allow loopback, private and link-local targets")
	dns := flag.String("dns", "", "resolve target names with this DNS server (host:port) instead of the system resolver")
	certFile := flag.String("cert", "", "TLS server certificate PEM file (reloaded automatically when updated)")
	keyFile := flag.String("key", "", "TLS server private key PEM file (reloaded automatically when updated)")
	clientCA := flag.String("client-ca", "", "PEM CA bundle for required client certificates (applied to every request including /dial)")
	allowNoClientCert := flag.Bool("allow-no-client-cert", false, "allow WSS without -client-ca (unsafe unless the network already restricts who can connect, e.g. Tailscale)")
	flag.Parse()
	tlsOpts := tlsOptions{
		CertFile:          *certFile,
		KeyFile:           *keyFile,
		ClientCAFile:      *clientCA,
		AllowNoClientCert: *allowNoClientCert,
	}
	tlsCfg, _, err := buildTLSConfig(tlsOpts, log.Printf)
	if err != nil {
		log.Fatalf("wsproxy: %v", err)
	}
	r := &relay{token: *token, allowPrivate: *allowPrivate, origins: map[string]bool{}}
	if *dns != "" {
		if _, _, err := net.SplitHostPort(*dns); err != nil {
			log.Fatal("wsproxy: -dns must be host:port")
		}
		r.setDNS(*dns)
		log.Printf("wsproxy: resolving target names with %s", *dns)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if _, err := r.resolver.LookupNetIP(ctx, "ip", "example.com"); err != nil {
			log.Printf("wsproxy: warning: DNS server %s does not answer properly (%s): lookups will fail", *dns, dnsReason(err))
		}
		cancel()
	}
	if r.token == "" {
		b := make([]byte, 16)
		rand.Read(b)
		r.token = hex.EncodeToString(b)
		fmt.Fprintf(os.Stderr, "wsproxy: token %s\n", r.token)
	} else if !validToken(r.token) {
		log.Fatal("wsproxy: -token must be 1-128 characters of [A-Za-z0-9_-]")
	}
	for _, o := range strings.Split(*origins, ",") {
		if o = strings.TrimSpace(o); o != "" {
			r.origins[strings.TrimSuffix(o, "/")] = true
		}
	}
	mux := http.NewServeMux()
	mux.Handle("/dial", r.handler())
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatalf("wsproxy: listen %s: %v", *addr, err)
	}
	limited := newLimitListener(ln, r.connLimit()+max(r.connLimit(), 16))
	srv := newHTTPServer(*addr, mux, tlsCfg)
	if tlsCfg != nil {
		tlsLn := newHandshakeLimitListener(limited, tlsCfg, defaultMaxTLSHandshakes, statusTimeout)
		if tlsOpts.AllowNoClientCert {
			log.Printf("wsproxy: warning: serving WSS without -client-ca (-allow-no-client-cert); make sure the network restricts who can connect")
			log.Printf("wsproxy: listening on wss://%s/dial (NO client cert check, private targets allowed: %v)", *addr, *allowPrivate)
		} else {
			log.Printf("wsproxy: listening on wss://%s/dial (client cert required, private targets allowed: %v)", *addr, *allowPrivate)
		}
		log.Fatal(srv.Serve(tlsLn))
	}
	log.Printf("wsproxy: listening on ws://%s/dial (private targets allowed: %v)", *addr, *allowPrivate)
	log.Fatal(srv.Serve(limited))
}

// handler bounds the HTTP/WebSocket handshake and admission stages before
// handing upgraded connections to serve.
func (r *relay) handler() http.Handler {
	wsSrv := websocket.Server{Handshake: r.handshake, Handler: r.serve}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		limit := r.connLimit() + max(r.connLimit(), 16)
		if r.inFlight.Add(1) > int32(limit) {
			r.inFlight.Add(-1)
			rc := http.NewResponseController(w)
			_ = rc.SetWriteDeadline(time.Now().Add(r.statusDur()))
			http.Error(w, "relay: too many connections", http.StatusServiceUnavailable)
			return
		}
		defer r.inFlight.Add(-1)
		rc := http.NewResponseController(w)
		dl := time.Now().Add(r.statusDur())
		_ = rc.SetReadDeadline(dl)
		_ = rc.SetWriteDeadline(dl)
		wsSrv.ServeHTTP(w, req)
	})
}

func validToken(t string) bool {
	if len(t) == 0 || len(t) > 128 {
		return false
	}
	for _, c := range t {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// setDNS makes the relay resolve names with the DNS server at addr.
func (r *relay) setDNS(addr string) {
	r.dnsServer = addr
	r.resolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		// the address given here is resolv.conf's server: ignored
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
	}}
}

// handshake checks the token and origin before the upgrade.
func (r *relay) handshake(cfg *websocket.Config, req *http.Request) error {
	ok := false
	for _, p := range cfg.Protocol {
		if t, found := strings.CutPrefix(p, protoPrefix); found &&
			subtle.ConstantTimeCompare([]byte(t), []byte(r.token)) == 1 {
			ok = true
			cfg.Protocol = []string{p}
			break
		}
	}
	if !ok {
		return errors.New("bad token")
	}
	if len(r.origins) > 0 && !r.origins[req.Header.Get("Origin")] {
		return errors.New("origin not allowed")
	}
	return nil
}

// target is the host and port asked for, ports 80/443 only.
func target(req *http.Request) (string, string, error) {
	q := req.URL.Query()
	host, port := q.Get("host"), q.Get("port")
	if port != "80" && port != "443" {
		return "", "", fmt.Errorf("port %.8q not allowed (80 and 443 only)", port)
	}
	if host == "" || len(host) > 253 || strings.ContainsAny(host, "/?#@ \t\r\n%") {
		return "", "", errors.New("bad host name")
	}
	return strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"), port, nil
}

func (r *relay) serve(ws *websocket.Conn) {
	defer ws.Close()
	if r.active.Add(1) > int32(r.connLimit()) {
		r.active.Add(-1)
		r.refuse(ws, codeBusy, "relay: too many connections")
		return
	}
	defer r.active.Add(-1)
	host, port, err := target(ws.Request())
	if err != nil {
		r.refuse(ws, codeForbidden, "relay: "+err.Error())
		return
	}
	ws.MaxPayloadBytes = maxFrame
	ctx := ws.Request().Context()
	tc, code, reason := r.dialContext(ctx, host, port)
	if tc == nil {
		log.Printf("wsproxy: %s:%s: %s", host, port, reason)
		r.refuse(ws, code, reason)
		return
	}
	defer tc.Close()
	if err := ws.SetWriteDeadline(time.Now().Add(r.statusDur())); err != nil {
		return
	}
	if err := websocket.Message.Send(ws, "ok"); err != nil {
		return
	}
	ws.PayloadType = websocket.BinaryFrame
	log.Printf("wsproxy: %s:%s via %v", host, port, tc.RemoteAddr())
	relaySession(ctx, ws, tc, r.idleDur())
}

// dial connects to host:port, or says why not (a close code and reason).
func (r *relay) dial(host, port string) (net.Conn, int, string) {
	return r.dialContext(context.Background(), host, port)
}

func (r *relay) dialContext(ctx context.Context, host, port string) (net.Conn, int, string) {
	if r.dialTarget != nil {
		return r.dialTarget(ctx, host, port)
	}
	d := net.Dialer{Timeout: r.dialDur(), Control: r.control, Resolver: r.resolver}
	ctx, cancel := context.WithTimeout(ctx, r.dialDur())
	defer cancel()
	addr := net.JoinHostPort(host, port)
	tc, err := d.DialContext(ctx, "tcp", addr)
	if err == nil {
		return tc, 0, ""
	}
	code, reason := r.classify(host, addr, err)
	return nil, code, reason
}

// classify turns a dial error into a close code and a reason that names
// what failed (the DNS server actually used, the refused address).
func (r *relay) classify(host, addr string, err error) (int, string) {
	var de *net.DNSError
	switch {
	case errors.As(err, &de):
		server := "the system resolver"
		if r.dnsServer != "" {
			server = r.dnsServer
		}
		if de.IsNotFound {
			return codeNoHost, fmt.Sprintf("relay: no such host %s (DNS server %s)", host, server)
		}
		return codeDNS, fmt.Sprintf("relay: DNS lookup of %s failed (DNS server %s): %s", host, server, dnsReason(err))
	case errors.As(err, new(notAllowed)):
		var na notAllowed
		errors.As(err, &na)
		return codeForbidden, "relay: " + string(na)
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return codeTimeout, "relay: connection to " + addr + " failed: timeout"
	}
	msg := err.Error()
	var se *os.SyscallError
	if errors.As(err, &se) {
		msg = se.Err.Error()
	}
	return codeRefused, "relay: connection to " + addr + " failed: " + msg
}

func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}

// dnsReason is the resolver's own words without its server name (which
// is resolv.conf's even when -dns sends the query elsewhere).
func dnsReason(err error) string {
	var de *net.DNSError
	if errors.As(err, &de) {
		if de.IsTimeout {
			return "timed out"
		}
		return de.Err
	}
	return err.Error()
}

// maxReason is the longest close reason a close frame carries.
const maxReason = 123

func (r *relay) refuse(ws *websocket.Conn, code int, reason string) {
	refuseWithTimeout(ws, code, reason, r.statusDur())
}

// refuse tells the page why no connection was made: a status text
// frame, then a close frame with code and reason, bounded by statusTimeout.
func refuse(ws *websocket.Conn, code int, reason string) {
	refuseWithTimeout(ws, code, reason, statusTimeout)
}

func refuseWithTimeout(ws *websocket.Conn, code int, reason string, timeout time.Duration) {
	if timeout <= 0 {
		timeout = statusTimeout
	}
	deadline := time.Now().Add(timeout)
	_ = ws.SetWriteDeadline(deadline)
	if err := websocket.Message.Send(ws, fmt.Sprintf("err %d %s", code, reason)); err != nil {
		return
	}
	if len(reason) > maxReason {
		reason = reason[:maxReason]
		for !utf8.ValidString(reason) {
			reason = reason[:len(reason)-1]
		}
	}
	msg := make([]byte, 2, 2+len(reason))
	binary.BigEndian.PutUint16(msg, uint16(code))
	ws.PayloadType = websocket.CloseFrame
	_ = ws.SetWriteDeadline(deadline)
	_, _ = ws.Write(append(msg, reason...))
}

type writeDeadliner interface {
	SetWriteDeadline(time.Time) error
}

// relaySession copies bytes both ways between a and b until either direction
// finishes, errors, stalls past idle, or ctx is canceled. The supervisor closes
// both connections on timeout, cancellation, or copier exit and waits for both
// copiers and the supervisor to finish before returning.
func relaySession(ctx context.Context, a, b net.Conn, idle time.Duration) {
	if idle <= 0 {
		idle = idleTimeout
	}
	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			_ = a.Close()
			_ = b.Close()
		})
	}
	defer closeBoth()

	done := make(chan struct{})
	activity := make(chan struct{}, 1)
	var supWG sync.WaitGroup
	supWG.Add(1)
	go func() {
		defer supWG.Done()
		t := time.NewTimer(idle)
		defer t.Stop()
		for {
			select {
			case <-activity:
				if !t.Stop() {
					select {
					case <-t.C:
					default:
					}
				}
				t.Reset(idle)
			case <-t.C:
				closeBoth()
				return
			case <-ctx.Done():
				closeBoth()
				return
			case <-done:
				return
			}
		}
	}()
	touch := func() {
		select {
		case activity <- struct{}{}:
		default:
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer closeBoth()
		pipeBounded(b, a, a, idle, touch)
	}()
	go func() {
		defer wg.Done()
		defer closeBoth()
		pipeBounded(a, b, b, idle, touch)
	}()
	wg.Wait()
	close(done)
	supWG.Wait()
}

// pipe copies src to dst until either ends or src/dst stalls past idleTimeout.
func pipe(dst io.Writer, src io.Reader, deadline interface{ SetReadDeadline(time.Time) error }) {
	pipeBounded(dst, src, deadline, idleTimeout, nil)
}

// pipeBounded copies src to dst with bounded read and write deadlines.
// Reading and writing use a bounded two-buffer handoff so an expired source
// read deadline also interrupts a blocked destination write.
func pipeBounded(dst io.Writer, src io.Reader, deadline interface{ SetReadDeadline(time.Time) error }, timeout time.Duration, onWrite func()) {
	if timeout <= 0 {
		timeout = idleTimeout
	}
	wd, hasWD := dst.(writeDeadliner)
	abortDst := func() {
		if hasWD {
			_ = wd.SetWriteDeadline(time.Unix(1, 0))
		} else if c, ok := dst.(io.Closer); ok {
			_ = c.Close()
		}
	}
	abortSrc := func() {
		if deadline != nil {
			_ = deadline.SetReadDeadline(time.Unix(1, 0))
		}
	}

	chunks := make(chan []byte, 1)
	free := make(chan []byte, 2)
	free <- make([]byte, 64<<10)
	free <- make([]byte, 64<<10)
	stop := make(chan struct{})
	var stopOnce sync.Once
	stopAll := func() { stopOnce.Do(func() { close(stop) }) }

	var rwg sync.WaitGroup
	rwg.Add(1)
	go func() {
		defer rwg.Done()
		defer close(chunks)
		for {
			var buf []byte
			select {
			case buf = <-free:
			case <-stop:
				return
			}
			if deadline != nil {
				_ = deadline.SetReadDeadline(time.Now().Add(timeout))
			}
			n, err := src.Read(buf)
			if n > 0 {
				select {
				case chunks <- buf[:n]:
				case <-stop:
					return
				}
			} else {
				select {
				case free <- buf[:cap(buf)]:
				case <-stop:
					return
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					abortDst()
				}
				return
			}
		}
	}()

	for chunk := range chunks {
		if hasWD {
			_ = wd.SetWriteDeadline(time.Now().Add(timeout))
		}
		_, werr := dst.Write(chunk)
		if werr != nil {
			stopAll()
			abortSrc()
			break
		}
		if onWrite != nil {
			onWrite()
		}
		select {
		case free <- chunk[:cap(chunk)]:
		case <-stop:
		}
	}
	stopAll()
	abortSrc()
	rwg.Wait()
}

// control refuses non-public addresses (unless allowed) at connect time.
func (r *relay) control(network, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if p := ap.Port(); p != 80 && p != 443 {
		return notAllowed(fmt.Sprintf("port %d not allowed", p))
	}
	if !r.allowPrivate && !public(ap.Addr()) {
		return notAllowed(fmt.Sprintf("address %v not allowed (not public; see -allow-private)", ap.Addr()))
	}
	return nil
}

var reserved = func() []netip.Prefix {
	var ps []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3",
		"::/127", "64:ff9b:1::/48", "100::/64", "2001:db8::/32", "2002::/16", "fc00::/7", "fe80::/10", "ff00::/8",
	} {
		ps = append(ps, netip.MustParsePrefix(s))
	}
	return ps
}()

// public reports whether a is a globally routable unicast address.
func public(a netip.Addr) bool {
	a = a.Unmap()
	if nat64 := netip.MustParsePrefix("64:ff9b::/96"); nat64.Contains(a) {
		b := a.As16()
		a = netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
	}
	if !a.IsValid() || a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsMulticast() || a.IsUnspecified() {
		return false
	}
	for _, p := range reserved {
		if p.Contains(a) {
			return false
		}
	}
	return true
}
