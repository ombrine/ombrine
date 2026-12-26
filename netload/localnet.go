package netload

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Network-level request blocking: the Fetch "bad port" list, local
// network protection (Chrome's Private/Local Network Access model) and
// cloud metadata endpoints.
//
// The local-network decision is made on the IP address actually being
// connected to, inside the dialer (net.Dialer.ControlContext), so a DNS
// answer that changes between checks (DNS rebinding) cannot get past it.
// Requests are dialed through one of four transports by "network class"
// (see netClass); the transports have separate connection pools, so a
// connection dialed for a less restricted class (for example a typed
// navigation to a router) is never reused by a more restricted one (a
// public page's fetch to the same host).

// AddressSpace is the IP address space of a host or document.
type AddressSpace int

const (
	AddressUnknown  AddressSpace = iota
	AddressPublic                // everything else
	AddressPrivate               // RFC 1918, link-local, CGNAT 100.64/10, ULA fc00::/7
	AddressLoopback              // 127/8, ::1, 0.0.0.0/8, ::, localhost names, file:
)

func (s AddressSpace) String() string {
	switch s {
	case AddressPublic:
		return "public"
	case AddressPrivate:
		return "private"
	case AddressLoopback:
		return "loopback"
	}
	return "unknown"
}

// Errors returned for blocked requests (wrapped; test with errors.Is).
var (
	ErrBadPort            = errors.New("netload: port is restricted (Fetch bad port)")
	ErrLocalNetworkAccess = errors.New("netload: request to a more private address space blocked (local network access)")
	ErrCloudMetadata      = errors.New("netload: request to a cloud metadata endpoint blocked")
)

var (
	prefLoopback = []netip.Prefix{
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("0.0.0.0/8"), // 0.0.0.0 reaches the local host
		netip.MustParsePrefix("::1/128"),
		netip.MustParsePrefix("::/128"),
	}
	prefPrivate = []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("169.254.0.0/16"), // link-local
		netip.MustParsePrefix("100.64.0.0/10"),  // carrier-grade NAT
		netip.MustParsePrefix("fc00::/7"),       // unique local
		netip.MustParsePrefix("fe80::/10"),      // link-local
		netip.MustParsePrefix("fec0::/10"),      // deprecated site-local
	}
	// Special-purpose IPv4/IPv6 ranges that are never public: limited
	// broadcast, RFC 2544 benchmarking, IETF protocol assignments,
	// reserved 240/4 and multicast.
	prefPrivate4Extra = []netip.Prefix{
		netip.MustParsePrefix("255.255.255.255/32"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("224.0.0.0/4"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("ff00::/8"),
	}
	nat64 = netip.MustParsePrefix("64:ff9b::/96")
	// RFC 8215 local-use NAT64: the operator picks the embedding, so the
	// IPv4 address is only guessed (last 32 bits, the /96 embedding) and
	// the whole prefix is at least private.
	nat64Local = netip.MustParsePrefix("64:ff9b:1::/48")
	// RFC 2765 IPv4-translated addresses (::ffff:0:a.b.c.d).
	v4Translated = netip.MustParsePrefix("::ffff:0:0:0/96")
	// Deprecated IPv4-compatible IPv6 (::a.b.c.d, excluding :: and ::1).
	v4Compat = netip.MustParsePrefix("::/96")
	// 6to4 (RFC 3056): 2002:AABB:CCDD::/48 embeds a.b.c.d.
	sixToFour = netip.MustParsePrefix("2002::/16")
	// Teredo (RFC 4380): 2001:0000::/32 embeds the inverted client IPv4 in bytes 12..15.
	teredo = netip.MustParsePrefix("2001::/32")
	// Loopback addresses synthesized locally for localhost and *.localhost (RFC 6761 §6.3).
	loopbackAddrs = []netip.Addr{
		netip.MustParseAddr("127.0.0.1"),
		netip.MustParseAddr("::1"),
	}
	// Cloud instance metadata services: AWS/GCP/Azure/OpenStack
	// (169.254.169.254, AWS IPv6 fd00:ec2::254), AWS ECS task metadata,
	// Alibaba Cloud and the Azure WireServer.
	metadataAddrs = []netip.Addr{
		netip.MustParseAddr("169.254.169.254"),
		netip.MustParseAddr("fd00:ec2::254"),
		netip.MustParseAddr("169.254.170.2"),
		netip.MustParseAddr("100.100.100.200"),
		netip.MustParseAddr("168.63.129.16"),
	}
)

// unmapAddr returns the IPv4 address embedded in an IPv4-mapped,
// IPv4-translated, NAT64 (well-known and local-use) or 6to4 address, and
// ip itself (without zone) otherwise.
func unmapAddr(ip netip.Addr) netip.Addr {
	ip = ip.Unmap().WithZone("")
	if !ip.Is6() {
		return ip
	}
	b := ip.As16()
	switch {
	case nat64.Contains(ip), nat64Local.Contains(ip), v4Translated.Contains(ip):
		ip = netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
	case v4Compat.Contains(ip) && !ip.IsUnspecified() && !ip.IsLoopback():
		ip = netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
	case sixToFour.Contains(ip):
		ip = netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})
	case teredo.Contains(ip):
		ip = netip.AddrFrom4([4]byte{^b[12], ^b[13], ^b[14], ^b[15]})
	}
	return ip
}

// ClassifyIP returns the address space of ip. IPv4-mapped, IPv4-translated,
// NAT64 (64:ff9b::/96, and the local-use 64:ff9b:1::/48, which is at least
// private) and 6to4 addresses are classified by their IPv4 address.
func ClassifyIP(ip netip.Addr) AddressSpace {
	if !ip.IsValid() {
		return AddressUnknown
	}
	localUse := nat64Local.Contains(ip.WithZone(""))
	ip = unmapAddr(ip)
	for _, p := range prefLoopback {
		if p.Contains(ip) {
			return AddressLoopback
		}
	}
	for _, p := range prefPrivate {
		if p.Contains(ip) {
			return AddressPrivate
		}
	}
	for _, p := range prefPrivate4Extra {
		if p.Contains(ip) {
			return AddressPrivate
		}
	}
	if localUse {
		return AddressPrivate
	}
	return AddressPublic
}

// IsCloudMetadataIP reports whether ip is a cloud metadata endpoint.
func IsCloudMetadataIP(ip netip.Addr) bool {
	ip = unmapAddr(ip)
	for _, m := range metadataAddrs {
		if ip == m {
			return true
		}
	}
	return false
}

// badPorts is the Fetch Standard's "bad port" list.
var badPorts = map[int]bool{
	0: true, 1: true, 7: true, 9: true, 11: true, 13: true, 15: true, 17: true, 19: true, 20: true,
	21: true, 22: true, 23: true, 25: true, 37: true, 42: true, 43: true, 53: true, 69: true, 77: true,
	79: true, 87: true, 95: true, 101: true, 102: true, 103: true, 104: true, 109: true, 110: true,
	111: true, 113: true, 115: true, 117: true, 119: true, 123: true, 135: true, 137: true, 139: true,
	143: true, 161: true, 179: true, 389: true, 427: true, 465: true, 512: true, 513: true, 514: true,
	515: true, 526: true, 530: true, 531: true, 532: true, 540: true, 548: true, 554: true, 556: true,
	563: true, 587: true, 601: true, 636: true, 989: true, 990: true, 993: true, 995: true, 1719: true,
	1720: true, 1723: true, 2049: true, 3659: true, 4045: true, 4190: true, 5060: true, 5061: true,
	6000: true, 6566: true, 6665: true, 6666: true, 6667: true, 6668: true, 6669: true, 6679: true,
	6697: true, 10080: true,
}

// IsBadPort reports whether port is on the Fetch "bad port" list.
func IsBadPort(port int) bool { return badPorts[port] }

// checkPort applies the bad-port rule to an http(s)/ws(s) URL. An
// unparsable port is refused as well (the dialer would reinterpret it).
func checkPort(u *url.URL) error {
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ws", "wss":
	default:
		return nil
	}
	p := u.Port()
	if p == "" {
		return nil // the scheme's default port
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 0 || n > 65535 {
		return fmt.Errorf("%w: %q", ErrBadPort, p)
	}
	if IsBadPort(n) {
		return fmt.Errorf("%w: %d", ErrBadPort, n)
	}
	return nil
}

// netClass selects the transport (and so the address rules and the
// connection pool) for a request.
type netClass int

const (
	classBrowser netClass = iota // browser-initiated: no address rule
	classPage                    // page-initiated: no cloud metadata
	classPrivate                 // + no loopback (private initiator)
	classPublic                  // + no private (public initiator)
	numClasses
)

// addrAllowed applies class c's address rules to a connect target.
func (c netClass) addrAllowed(ip netip.Addr) error {
	if c == classBrowser {
		return nil
	}
	if IsCloudMetadataIP(ip) {
		return fmt.Errorf("%w: %s", ErrCloudMetadata, ip)
	}
	sp := ClassifyIP(ip)
	switch {
	case c == classPublic && (sp == AddressPrivate || sp == AddressLoopback),
		c == classPrivate && sp == AddressLoopback:
		ini := AddressPublic
		if c == classPrivate {
			ini = AddressPrivate
		}
		return fmt.Errorf("%w: %s initiator to %s address %s", ErrLocalNetworkAccess, ini, sp, ip)
	}
	return nil
}

// hostAllowed applies class c's rules to a URL host without resolving it
// (IP literals and localhost names); used when a proxy resolves the name.
// Numeric IPv4 spellings the proxy's resolver would accept (0x7f000001,
// 2130706433, 0177.0.0.1, 127.1) count as the address they denote, and a
// host that ends in a number but is no valid IPv4 address is refused
// (WHATWG URL host parsing fails for it).
func (c netClass) hostAllowed(host string) error {
	h := normHost(host)
	ip, isIP, err := hostIP(h)
	if err != nil {
		return err
	}
	if isIP {
		return c.addrAllowed(ip)
	}
	if isLocalhostName(h) {
		return c.addrAllowed(netip.MustParseAddr("127.0.0.1"))
	}
	return nil
}

// hostIP parses a normalized URL host as an IP address: an IP literal or
// a WHATWG IPv4 number (decimal, octal, hex, 1-4 parts). isIP is false
// for domain names; err is set for hosts that end in a number but are no
// valid IPv4 address.
func hostIP(h string) (ip netip.Addr, isIP bool, err error) {
	if a, perr := netip.ParseAddr(h); perr == nil {
		return a, true, nil
	}
	if !endsInNumber(h) {
		return netip.Addr{}, false, nil
	}
	a, ok := parseIPv4Number(h)
	if !ok {
		return netip.Addr{}, false, fmt.Errorf("%w: invalid IPv4 host %q", ErrInvalidURL, h)
	}
	return a, true, nil
}

func isLocalhostName(h string) bool {
	return h == "localhost" || strings.HasSuffix(h, ".localhost")
}

// hostSpaces remembers the most public address space each host name was
// connected at, so that the documents of that host get an address space
// as initiators. A host seen at a public address stays public, one seen
// at a private address never becomes loopback, so a DNS answer rebound
// to a more private address later never widens what an already-loaded
// document may reach. Bounded: the oldest names are forgotten first (a
// forgotten name is public).
type hostSpaces struct {
	mu    sync.Mutex
	m     map[string]AddressSpace
	order []string // insertion ring for eviction
	next  int
}

const maxHostSpaces = 1 << 14

// publicness orders address spaces: public > private > loopback.
func publicness(s AddressSpace) int {
	switch s {
	case AddressPublic:
		return 3
	case AddressPrivate:
		return 2
	case AddressLoopback:
		return 1
	}
	return 0
}

func (h *hostSpaces) get(host string) (AddressSpace, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.m[host]
	return s, ok
}

func (h *hostSpaces) record(host string, s AddressSpace) {
	if host == "" || s == AddressUnknown {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.m == nil {
		h.m = make(map[string]AddressSpace)
	}
	if old, ok := h.m[host]; ok {
		if publicness(s) > publicness(old) {
			h.m[host] = s
		}
		return
	}
	if len(h.order) < maxHostSpaces {
		h.order = append(h.order, host)
	} else {
		delete(h.m, h.order[h.next])
		h.order[h.next] = host
		h.next = (h.next + 1) % maxHostSpaces
	}
	h.m[host] = s
}

func normHost(host string) string {
	return strings.ToLower(strings.TrimRight(strings.Trim(host, "[]"), ".")) // "localhost.." too
}

// HostAddressSpace returns the address space of a URL host as an
// initiator: IP literals by address, localhost names as loopback, other
// names as last connected through this loader (public when unknown).
func (l *Loader) HostAddressSpace(host string) AddressSpace {
	h := normHost(host)
	if ip, isIP, err := hostIP(h); err != nil {
		return AddressPublic
	} else if isIP {
		return ClassifyIP(ip)
	}
	if isLocalhostName(h) {
		return AddressLoopback
	}
	if s, ok := l.spaces.get(h); ok {
		return s
	}
	return AddressPublic
}

// hostSpaceKnown reports whether HostAddressSpace has real information
// about host (a literal, a localhost name or a recorded connection).
func (l *Loader) hostSpaceKnown(host string) bool {
	h := normHost(host)
	if _, isIP, err := hostIP(h); err != nil || isIP || isLocalhostName(h) {
		return true
	}
	_, ok := l.spaces.get(h)
	return ok
}

// initiatorSpace returns the address space of the document that started
// req: Request.InitiatorAddressSpace if set; else that of the initiator
// URL's host (blob: URLs: their inner URL's); file: documents are
// loopback. Every other initiator (about:blank, about:srcdoc, data:, ...)
// is public unless the caller passes its space: such a document inherits
// the space of the document that created it, which the URL does not tell
// (the top-level document's would let a public frame's srcdoc child
// reach the loopback services of the page embedding it).
func (l *Loader) initiatorSpace(req *Request) AddressSpace {
	if req.InitiatorAddressSpace != AddressUnknown {
		return req.InitiatorAddressSpace
	}
	if u := siteURL(req.Initiator); u != nil {
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "ws", "wss":
			return l.HostAddressSpace(u.Hostname())
		case "file":
			return AddressLoopback
		}
	}
	return AddressPublic
}

// netClassFor decides the network class of a request to target.
// redirected is set for the hops after a redirect: a server's redirect
// is never a browser-initiated request (a typed URL may name a cloud
// metadata address, a redirect to one is refused).
func (l *Loader) netClassFor(req *Request, target *url.URL, method string, redirected bool) netClass {
	if l.strictEgress() {
		return classPublic // the operator's own URLs too (EMBED-02)
	}
	if req.Initiator == nil {
		if redirected {
			return classPage
		}
		return classBrowser // typed URL, bookmark, reload, history
	}
	if l.AllowPrivateNetwork {
		return classPage
	}
	if req.Dest == DestDocument && (method == "GET" || method == "HEAD") {
		// Top-level navigations replace the page in view (as in Chrome,
		// they are not subject to local network access); form POSTs are.
		return classPage
	}
	switch l.initiatorSpace(req) {
	case AddressLoopback:
		return classPage
	case AddressPrivate:
		// Also for same-origin requests: the document's host name may
		// have been rebound to a loopback address since it was loaded.
		return classPrivate
	}
	return classPublic
}

// strictEgressAll is SetStrictEgress.
var strictEgressAll atomic.Bool

// SetStrictEgress turns strict egress on (or off) for every Loader of the
// process, as Loader.StrictEgress does for one (the -strict-egress flag
// of headless and MCP runs).
func SetStrictEgress(on bool) { strictEgressAll.Store(on) }

// strictEgress reports whether l holds every request, browser-initiated
// navigations and their redirects included, to the public address rules
// and refuses file: URLs (Loader.StrictEgress, SetStrictEgress).
func (l *Loader) strictEgress() bool { return l.StrictEgress || strictEgressAll.Load() }

// transportClasses returns the transports a request of logical class c
// to host tries, in order. A connection may serve every class whose
// address rules its peer passes, so a less restricted request (a typed
// or clicked navigation) first tries the pool of the class its
// subresources will use: the most restricted class that admits the
// host's known address space. The document's connection is then reused
// by the page's own requests instead of a second TCP+TLS handshake on
// the critical path (Chrome shares one pool). A dial refused by a
// stricter class (ErrLocalNetworkAccess, ErrCloudMetadata: refused
// before any byte is sent) moves on to the next class; the last one is
// always c itself. The cache partition stays c's.
func (l *Loader) transportClasses(c netClass, host string) []netClass {
	start := classPublic
	if l.AllowPrivateNetwork {
		start = classPage
	} else {
		switch l.HostAddressSpace(host) {
		case AddressPrivate:
			start = classPrivate
		case AddressLoopback:
			start = classPage
		}
	}
	if start <= c {
		return []netClass{c}
	}
	out := make([]netClass, 0, 4)
	for k := start; k > c; k-- {
		out = append(out, k)
	}
	return append(out, c)
}

// refusedByClass reports whether err is a connection refused by a
// network class's address rules (nothing was sent).
func refusedByClass(err error) bool {
	return errors.Is(err, ErrLocalNetworkAccess) || errors.Is(err, ErrCloudMetadata)
}

// cacheTag is appended to the HTTP cache partition of a request of
// class c (http.go).
func (c netClass) cacheTag() string {
	switch c {
	case classBrowser:
		return " #browser"
	case classPage:
		return " #page"
	case classPrivate:
		return " #private"
	}
	return " #public"
}

// dialInfo travels in the request context to the dialer and proxy
// function of the transport.
type dialInfo struct {
	partition string // network partition key (netPartition; "": none)
	proxied   atomic.Bool
	remote    atomic.Pointer[netip.Addr] // address of the connection used
}

// trace records the remote address of the connection the request is
// sent on (a new or a reused one).
func (di *dialInfo) trace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{GotConn: func(ci httptrace.GotConnInfo) {
		if ci.Conn == nil {
			return
		}
		if ta, ok := ci.Conn.RemoteAddr().(*net.TCPAddr); ok {
			if ip, ok := netip.AddrFromSlice(ta.IP); ok {
				di.remote.Store(&ip)
			}
		}
	}}
}

// space is the address space of the server the request reached:
// unknown when it went through a proxy (the proxy connected) or no
// connection was seen.
func (di *dialInfo) space() AddressSpace {
	if di == nil || di.proxied.Load() {
		return AddressUnknown
	}
	if ip := di.remote.Load(); ip != nil {
		return ClassifyIP(*ip)
	}
	return AddressUnknown
}

type dialInfoKey struct{}

func withDialInfo(ctx context.Context) (context.Context, *dialInfo) {
	di := &dialInfo{}
	return context.WithValue(ctx, dialInfoKey{}, di), di
}

func dialInfoFrom(ctx context.Context) *dialInfo {
	di, _ := ctx.Value(dialInfoKey{}).(*dialInfo)
	return di
}

// guardDialer dials with class c's address rules, checking every
// address the connection is actually attempted to.
type guardDialer struct {
	class  netClass
	d      net.Dialer
	spaces *hostSpaces
	// lookup replaces the system resolver if set (Loader.LookupIP).
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// state caches lookups and TLS sessions (nil: no cache, the dialer
	// resolves names itself)
	state *NetworkState
	// tr is the transport whose TLSClientConfig DialTLSContext uses
	tr *http.Transport
	// warm holds preconnected connections (preconnect.go)
	warm *warmPool
	// key is the pool the dialer serves (pools.go): its partition keys
	// the DNS and TLS session caches and the preconnected connections
	key poolKey
	// limits caps the loader's connections (nil: none)
	limits *connLimits
	// stale reports that the network state this dialer was made for has
	// changed since (pools.go: added roots, resolver, clearing): a
	// connection it finishes setting up is then closed, never used
	// (ErrNetworkChanged). nil: never stale.
	stale func() bool
	// dialIP replaces the connection to one resolved address, after its
	// checks (tests)
	dialIP func(ctx context.Context, network, addr string) (net.Conn, error)
}

func newGuardDialer(c netClass, spaces *hostSpaces, lookup func(context.Context, string) ([]netip.Addr, error)) *guardDialer {
	g := &guardDialer{class: c, spaces: spaces, lookup: lookup}
	g.d = net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	g.d.ControlContext = func(ctx context.Context, network, address string, _ syscall.RawConn) error {
		return g.checkDial(ctx, address)
	}
	return g
}

// checkDial applies the dialer's rules to address ("ip:port"), an
// address a connection of ctx's request is about to be made to: no bad
// port, and the address rules of the dialer's class.
func (g *guardDialer) checkDial(ctx context.Context, address string) error {
	if di := dialInfoFrom(ctx); di != nil && di.proxied.Load() {
		return nil // connecting to the proxy, not to the target
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("netload: unexpected dial address %q", address)
	}
	if IsBadPort(int(ap.Port())) {
		return fmt.Errorf("%w: %d", ErrBadPort, ap.Port())
	}
	return g.class.addrAllowed(ap.Addr())
}

// DialContext dials addr and records the address space the host name
// was reached at. A connection preconnected for the same server and
// pool is used first.
func (g *guardDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	di := dialInfoFrom(ctx)
	if g.warm != nil && di != nil && !di.proxied.Load() {
		if c := g.warm.takeWait(ctx, warmKey{addr: addr, pool: g.key}, true); c != nil {
			return c, nil
		}
	}
	return g.dialRecord(ctx, network, addr)
}

// dialRecord dials (never from the warm pool) under the loader's
// connection caps and records the address space of the host.
func (g *guardDialer) dialRecord(ctx context.Context, network, addr string) (net.Conn, error) {
	c, _, err := g.dialRecordAns(ctx, network, addr)
	return c, err
}

// dialRecordAns is dialRecord also returning the DNS answer used (zero
// for IP literals, proxies and test resolvers).
func (g *guardDialer) dialRecordAns(ctx context.Context, network, addr string) (net.Conn, dnsAnswer, error) {
	release := func() {}
	if g.limits != nil {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			host = addr
		}
		if release, err = g.limits.acquire(ctx, normHost(host)); err != nil {
			return nil, dnsAnswer{}, err
		}
	}
	c, ans, err := g.dial(ctx, network, addr)
	if err != nil {
		release()
		return nil, dnsAnswer{}, err
	}
	if g.limits != nil {
		c = &countedConn{Conn: c, release: release}
	}
	if g.stale != nil && g.stale() {
		c.Close()
		return nil, dnsAnswer{}, ErrNetworkChanged
	}
	if di := dialInfoFrom(ctx); di != nil && di.proxied.Load() {
		return c, ans, nil
	}
	if host, _, err := net.SplitHostPort(addr); err == nil && g.spaces != nil {
		h := normHost(host)
		if _, isIP, err := hostIP(h); err == nil && !isIP && !isLocalhostName(h) {
			if ta, ok := c.RemoteAddr().(*net.TCPAddr); ok {
				if ip, ok := netip.AddrFromSlice(ta.IP); ok {
					g.spaces.record(h, ClassifyIP(ip))
				}
			}
		}
	}
	return c, ans, nil
}

// DialTLSContext dials addr and runs the TLS handshake with the
// transport's TLS configuration, resuming a session of the pool's
// network partition (and credentials mode) when the state has a session
// cache. A connection preconnected (handshake done) for the same server
// and pool is used first. Proxied requests never get here (the
// transport does TLS itself through the tunnel, without resumption).
func (g *guardDialer) DialTLSContext(ctx context.Context, network, addr string) (net.Conn, error) {
	var c net.Conn
	var err error
	if g.warm != nil {
		c = g.warm.takeWait(ctx, warmKey{addr: addr, pool: g.key, tls: true}, true)
	}
	if c == nil {
		c, err = g.dialTLS(ctx, network, addr)
		if err != nil {
			return nil, err
		}
	}
	if g.key.h2 == h2ProfileChromium {
		c = wrapH2ShapeConn(c)
	}
	return c, nil
}

func (g *guardDialer) dialTLS(ctx context.Context, network, addr string) (net.Conn, error) {
	return g.dialTLSProtos(ctx, network, addr, nil)
}

// dialTLSProtos is dialTLS offering the ALPN protocols protos (nil: the
// transport's, h2 and http/1.1); WebSocket connections (websocket.go)
// offer http/1.1 only.
func (g *guardDialer) dialTLSProtos(ctx context.Context, network, addr string, protos []string) (net.Conn, error) {
	raw, ans, err := g.dialRecordAns(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		raw.Close()
		return nil, err
	}
	var cfg *tls.Config
	if g.tr != nil && g.tr.TLSClientConfig != nil {
		cfg = g.tr.TLSClientConfig.Clone()
	} else {
		cfg = NewTLSConfig()
	}
	if cfg.MinVersion < tls.VersionTLS12 {
		cfg.MinVersion = tls.VersionTLS12
	}
	if cfg.ServerName == "" {
		cfg.ServerName = host
	}
	if protos != nil {
		cfg.NextProtos = protos
	}
	if len(cfg.NextProtos) == 0 {
		cfg.NextProtos = []string{"h2", "http/1.1"}
	}
	cfg.NextProtos = ans.nextProtos(cfg.NextProtos)
	// no resumption unless the partition has a session cache, but the
	// same ClientHello either way (tlsconfig.go)
	cfg.ClientSessionCache = g.sessionCacheFor(raw, port)
	if cfg.RootCAs == nil {
		if ta := g.state.anchors(); ta != nil { // added roots (trust.go)
			g.state.useAnchors(cfg, ta)
		}
	}
	c, err := g.handshakeECH(ctx, network, addr, raw, cfg, ans.echFor(port))
	if err == nil {
		g.noteIPVerified(host, cfg, c)
	}
	return c, err
}

// connRemoteIP returns the unmapped IP address of c's remote endpoint,
// or "" if c has no TCP remote address.
func connRemoteIP(c net.Conn) string {
	if c == nil {
		return ""
	}
	if ta, ok := c.RemoteAddr().(*net.TCPAddr); ok {
		if ip, ok := netip.AddrFromSlice(ta.IP); ok {
			return ip.Unmap().String()
		}
	}
	return ""
}

// sessionCacheFor returns the TLS session cache view for a connection
// to raw on port, keyed by network partition, port, destination IP,
// credentials mode and UA identity (as in Chromium's
// SSLClientSessionCache).
func (g *guardDialer) sessionCacheFor(raw net.Conn, port string) tls.ClientSessionCache {
	if g.state == nil || g.key.part == "" {
		return noopSessionCache{}
	}
	sp := g.key.part + "\x00" + port
	if ip := connRemoteIP(raw); ip != "" {
		sp += "\x00" + ip
	}
	if g.key.anon {
		sp += " anon" // Chromium keys sessions by privacy mode too
	}
	if g.key.ua != "" {
		sp += "\x00ua:" + g.key.ua
	}
	sc := g.state.TLS.forPartition(sp)
	if sc == nil {
		return noopSessionCache{}
	}
	if g.stale != nil {
		// no session from a handshake that finishes after a trust
		// or clearing change (tlserror.go)
		sc = genSessionCache{c: sc, stale: g.stale}
	}
	return sc
}

// noteIPVerified records for site information whether the connection c
// to an IP literal host was verified only by added roots: crypto/tls
// sends no SNI to an IP and leaves ConnectionState.ServerName empty, so
// useAnchors' VerifyConnection cannot tell the host (trust.go).
func (g *guardDialer) noteIPVerified(host string, cfg *tls.Config, c net.Conn) {
	tc, ok := c.(*tls.Conn)
	if !ok || g.state == nil || cfg.RootCAs == nil {
		return
	}
	if _, isIP, err := hostIP(normHost(host)); err != nil || !isIP {
		return
	}
	if ta := g.state.anchors(); ta != nil && ta.pool == cfg.RootCAs {
		g.state.noteVerified(host, ta, tc.ConnectionState())
	}
}

func (g *guardDialer) dial(ctx context.Context, network, addr string) (net.Conn, dnsAnswer, error) {
	if c, ok, err := dialOverridden(ctx, network, addr); ok { // dialhook.go
		return c, dnsAnswer{}, err
	}
	if g.lookup == nil && g.state == nil && resolverOf(nil) == nil {
		if h, p, err := net.SplitHostPort(addr); err == nil && isLocalhostName(normHost(h)) {
			c, err := g.dialAddrs(ctx, network, loopbackAddrs, p)
			return c, dnsAnswer{}, err
		}
		c, err := g.d.DialContext(ctx, network, addr) // the system resolver
		return c, dnsAnswer{}, err
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, dnsAnswer{}, err
	}
	if _, err := netip.ParseAddr(host); err == nil {
		if _, err := netip.ParseAddrPort(addr); err != nil {
			c, err := g.d.DialContext(ctx, network, addr) // a named port: the dialer's checks
			return c, dnsAnswer{}, err
		}
		// checked before a socket is made, as a resolved address is: a
		// system without IPv6 has no socket for an IPv6 literal, and
		// what refuses a local or metadata address must be its rule
		c, err := g.dialAddr(ctx, network, addr)
		return c, dnsAnswer{}, err
	}
	di := dialInfoFrom(ctx)
	if di != nil && di.proxied.Load() {
		// the proxy's name: resolved by the dialer, never cached with
		// the pages' lookups
		c, err := g.d.DialContext(ctx, network, addr)
		return c, dnsAnswer{}, err
	}
	ans, err := g.resolveHost(ctx, g.key.part, host)
	if err != nil {
		return nil, dnsAnswer{}, &net.OpError{Op: "dial", Net: network, Err: err}
	}
	ips := ans.addrs
	if len(ips) == 0 {
		return nil, dnsAnswer{}, &net.OpError{Op: "dial", Net: network, Err: errors.New("no addresses for " + host)}
	}
	if len(ips) > dnsMaxAddrs {
		ips = ips[:dnsMaxAddrs]
	}
	var pref netip.Addr
	if g.state != nil && g.key.part != "" {
		pref = g.state.addrPrefs.get(g.key.part, host)
	}
	c, wonIP, err := addrRace{dial: g.dialAddr}.runIP(ctx, network, raceOrderPreferred(network, ips, pref), port)
	if err == nil && g.state != nil && g.key.part != "" && wonIP.IsValid() {
		g.state.addrPrefs.record(g.key.part, host, wonIP)
	}
	return c, ans, err
}

// dialAddrs connects to one of ips, the addresses of one host in the
// resolver's order: a race between them, the address families
// alternating (RFC 8305 "Happy Eyeballs", happyeyeballs.go). Every
// attempt goes through the dialer's address checks.
func (g *guardDialer) dialAddrs(ctx context.Context, network string, ips []netip.Addr, port string) (net.Conn, error) {
	return addrRace{dial: g.dialAddr}.run(ctx, network, raceOrder(network, ips), port)
}

// dialAddr is one attempt of dialAddrs, to addr ("ip:port"). The address
// is checked before a socket is made for it, and by the dialer again as
// the address the socket connects to (ControlContext): an address the
// class may not reach only costs the race its turn.
func (g *guardDialer) dialAddr(ctx context.Context, network, addr string) (net.Conn, error) {
	if err := g.checkDial(ctx, addr); err != nil {
		oe := &net.OpError{Op: "dial", Net: network, Err: err}
		if ap, perr := netip.ParseAddrPort(addr); perr == nil {
			oe.Addr = net.TCPAddrFromAddrPort(ap)
		}
		return nil, oe
	}
	if g.dialIP != nil {
		return g.dialIP(ctx, network, addr)
	}
	return g.d.DialContext(ctx, network, addr)
}

// proxyFunc wraps http.ProxyFromEnvironment: requests that go through a
// proxy are marked (the dialer then connects to the proxy without the
// target checks) and their target host is checked as far as possible
// without resolving it.
func (g *guardDialer) proxyFunc(base func(*http.Request) (*url.URL, error)) func(*http.Request) (*url.URL, error) {
	return func(r *http.Request) (*url.URL, error) {
		pu, err := base(r)
		if err != nil || pu == nil {
			return pu, err
		}
		if err := g.class.hostAllowed(r.URL.Hostname()); err != nil {
			return nil, err
		}
		if di := dialInfoFrom(r.Context()); di != nil {
			di.proxied.Store(true)
		}
		return proxyWithAuth(r.Context(), pu), nil // stored proxy credentials (httpauth_fetch.go)
	}
}

// newClassTransport returns the hardened transport for class c. https
// connections are set up by the dialer (DialTLSContext: preconnected
// connections, partitioned session resumption).
func newClassTransport(g *guardDialer) *http.Transport {
	t := NewTransport()
	t.DialContext = g.DialContext
	t.DialTLSContext = g.DialTLSContext
	t.Proxy = g.proxyFunc(http.ProxyFromEnvironment)
	t.OnProxyConnectResponse = proxyConnectResponse // 407 challenges (httpauth_fetch.go)
	g.tr = t
	return t
}
