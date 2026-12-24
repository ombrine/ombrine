// Command wsproxy is the network relay of Ombrine compiled to
// WebAssembly (cmd/wasmdemo): a page cannot open TCP connections, so
// the module opens a WebSocket here and wsproxy dials the TCP connection
// for it, then copies bytes both ways. TLS runs in the module, end to
// end: for https the relay only sees ciphertext. Developer tool.
//
//	wsproxy [-addr 127.0.0.1:8090] [-token T] [-origin http://host:8080] [-allow-private] [-dns 1.1.1.1:53]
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
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/net/websocket"
)

const (
	maxConns    = 256
	dialTimeout = 15 * time.Second
	idleTimeout = 5 * time.Minute
	maxFrame    = 1 << 20
	protoPrefix = "bgo."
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
	token        string
	origins      map[string]bool // empty: any
	allowPrivate bool
	resolver     *net.Resolver // nil: the system resolver
	dnsServer    string        // -dns ("" for the system resolver)
	active       atomic.Int32
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8090", "listen address")
	token := flag.String("token", "", "token the page must present (default: random, printed)")
	origins := flag.String("origin", "", "comma-separated page origins allowed to connect (default: any)")
	allowPrivate := flag.Bool("allow-private", false, "allow loopback, private and link-local targets")
	dns := flag.String("dns", "", "resolve target names with this DNS server (host:port) instead of the system resolver")
	flag.Parse()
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
	mux.Handle("/dial", websocket.Server{Handshake: r.handshake, Handler: r.serve})
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Printf("wsproxy: listening on ws://%s/dial (private targets allowed: %v)", *addr, *allowPrivate)
	log.Fatal(srv.ListenAndServe())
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
	// the server closes the underlying connection when serve returns
	if r.active.Add(1) > maxConns {
		r.active.Add(-1)
		refuse(ws, codeBusy, "relay: too many connections")
		return
	}
	defer r.active.Add(-1)
	host, port, err := target(ws.Request())
	if err != nil {
		refuse(ws, codeForbidden, "relay: "+err.Error())
		return
	}
	ws.MaxPayloadBytes = maxFrame
	tc, code, reason := r.dial(host, port)
	if tc == nil {
		log.Printf("wsproxy: %s:%s: %s", host, port, reason)
		refuse(ws, code, reason)
		return
	}
	defer tc.Close()
	defer ws.Close()
	if err := websocket.Message.Send(ws, "ok"); err != nil {
		return
	}
	ws.PayloadType = websocket.BinaryFrame
	log.Printf("wsproxy: %s:%s via %v", host, port, tc.RemoteAddr())
	done := make(chan struct{}, 2)
	go func() { pipe(tc, ws, ws); done <- struct{}{} }()
	go func() { pipe(ws, tc, tc); done <- struct{}{} }()
	<-done
}

// dial connects to host:port, or says why not (a close code and reason).
func (r *relay) dial(host, port string) (net.Conn, int, string) {
	d := net.Dialer{Timeout: dialTimeout, Control: r.control, Resolver: r.resolver}
	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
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

// refuse tells the page why no connection was made: a status text
// frame, then a close frame with code and reason.
func refuse(ws *websocket.Conn, code int, reason string) {
	websocket.Message.Send(ws, fmt.Sprintf("err %d %s", code, reason))
	if len(reason) > maxReason {
		reason = reason[:maxReason]
		for !utf8.ValidString(reason) {
			reason = reason[:len(reason)-1]
		}
	}
	msg := make([]byte, 2, 2+len(reason))
	binary.BigEndian.PutUint16(msg, uint16(code))
	ws.PayloadType = websocket.CloseFrame
	ws.Write(append(msg, reason...))
}

// pipe copies src to dst until either ends or src is idle too long.
func pipe(dst io.Writer, src io.Reader, deadline interface{ SetReadDeadline(time.Time) error }) {
	buf := make([]byte, 64<<10)
	for {
		deadline.SetReadDeadline(time.Now().Add(idleTimeout))
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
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
