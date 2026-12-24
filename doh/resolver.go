package doh

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/publicsuffix"

	"browser/netload"
)

// Resolver is a netload.Resolver answering through DNS over HTTPS, with
// the policy of the settings: which names stay with the system resolver
// (local and company names), when to fall back to it, and what to report
// when neither is allowed. It does not cache: netload's DNS cache keeps
// its answers per network partition, for their TTLs.
type Resolver struct {
	cfg     Config
	client  *Client
	domains []string // resolved by the system resolver (with subdomains)

	mu          sync.Mutex
	downUntil   time.Time // fallback mode: DoH failed recently, use the system resolver
	bypassUntil time.Time // the user asked for the system resolver (network sign-in)
	bypassEnd   *time.Timer
	flush       func() // netload.FlushNotifier
	lastOK      time.Time
	lastErr     string
	lastErrAt   time.Time
	captive     bool
	probeAt     time.Time // last captive portal probe
	probeResult bool

	queries, failures, fallbacks atomic.Int64
}

// Config configures a Resolver.
type Config struct {
	Mode   string // ModeFallback or ModeStrict
	Server Server
	// ECH asks for HTTPS records and passes their ECH configuration on.
	ECH bool
	// SystemDomains are resolved by the system resolver, with their
	// subdomains (on top of the built-in local names and the system's
	// DNS search domains).
	SystemDomains []string
	// System is the system resolver (nil: net.DefaultResolver).
	System func(ctx context.Context, host string) ([]netip.Addr, error)
	// RootCAs replaces the system roots for the DoH server (tests).
	RootCAs *x509.CertPool
	// NoSearchDomains skips reading the system's DNS search domains
	// (tests).
	NoSearchDomains bool
}

// Timeouts of one secure lookup.
const (
	fallbackTimeout = 3 * time.Second  // then the system resolver answers
	strictTimeout   = 10 * time.Second // then the lookup fails
	downFor         = 30 * time.Second // fallback mode: skip DoH after a failure
	probeEvery      = 10 * time.Second
	maxHTTPSWait    = 500 * time.Millisecond
)

// localSuffixes are never sent to a DoH server: multicast DNS, names
// reserved for private networks (RFC 6762, RFC 8375, ICANN's .internal)
// and the common unofficial home and company zones, reverse zones.
// "localhost" is handled locally before UsesSystem (RFC 6761 §6.3).
var localSuffixes = []string{
	"local", "internal", "home.arpa", "lan", "localdomain",
	"home", "corp", "intranet", "private", "in-addr.arpa", "ip6.arpa",
}

var loopbackAddrs = []netip.Addr{
	netip.MustParseAddr("127.0.0.1"),
	netip.MustParseAddr("::1"),
}

func isLocalhostName(host string) bool {
	return host == "localhost" || strings.HasSuffix(host, ".localhost")
}

// New returns a resolver for cfg.
func New(cfg Config) (*Resolver, error) {
	if cfg.Mode != ModeFallback && cfg.Mode != ModeStrict {
		return nil, errors.New("doh: resolver mode must be fallback or strict")
	}
	c, err := NewClient(cfg.Server)
	if err != nil {
		return nil, err
	}
	if cfg.RootCAs != nil {
		c.tr.TLSClientConfig.RootCAs = cfg.RootCAs
	}
	r := &Resolver{cfg: cfg, client: c}
	r.domains = append(r.domains, CleanDomains(cfg.SystemDomains)...)
	if !cfg.NoSearchDomains && cfg.Mode == ModeFallback {
		// the network's own settings (DHCP): never in strict mode, which
		// must not let a hostile network pull names out of secure DNS
		r.domains = append(r.domains, systemSearchDomains()...)
	}
	return r, nil
}

// Close releases the resolver's connections.
func (r *Resolver) Close() {
	r.mu.Lock()
	if r.bypassEnd != nil {
		r.bypassEnd.Stop()
		r.bypassEnd = nil
	}
	r.mu.Unlock()
	r.client.Close()
}

// Mode returns the resolver's mode.
func (r *Resolver) Mode() string { return r.cfg.Mode }

// Server returns the DoH server.
func (r *Resolver) Server() Server { return r.cfg.Server }

// Bypass sends every lookup to the system resolver for d (signing in to
// a network whose sign-in page DoH cannot find); d <= 0 ends it.
func (r *Resolver) Bypass(d time.Duration) {
	r.mu.Lock()
	if r.bypassEnd != nil {
		r.bypassEnd.Stop()
		r.bypassEnd = nil
	}
	if d <= 0 {
		r.bypassUntil = time.Time{}
	} else {
		r.bypassUntil = time.Now().Add(d)
		if r.flush != nil {
			r.bypassEnd = time.AfterFunc(d, r.flush)
		}
	}
	r.downUntil = time.Time{}
	flush := r.flush
	r.mu.Unlock()
	// answers from the sign-in network's resolver must not outlive the
	// bypass, nor cached failures delay the sign-in
	if flush != nil {
		flush()
	}
}

// SetFlush implements netload.FlushNotifier: flush drops the DNS answers
// and connections of the network state the resolver is installed on. A
// Bypass calls it when it starts and when it ends (by the user or on
// expiry).
func (r *Resolver) SetFlush(flush func()) {
	r.mu.Lock()
	r.flush = flush
	r.mu.Unlock()
}

// Status is a snapshot for the settings page.
type Status struct {
	Mode, Server string
	LastOK       time.Time
	LastErr      string
	LastErrAt    time.Time
	Captive      bool
	BypassUntil  time.Time
	Queries      int64 // secure lookups
	Failures     int64
	Fallbacks    int64 // lookups answered by the system resolver after a DoH failure
}

// Status returns the resolver's state.
func (r *Resolver) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := Status{Mode: r.cfg.Mode, Server: r.cfg.Server.Name, LastOK: r.lastOK, LastErr: r.lastErr,
		LastErrAt: r.lastErrAt, Captive: r.captive, Queries: r.queries.Load(),
		Failures: r.failures.Load(), Fallbacks: r.fallbacks.Load()}
	if time.Now().Before(r.bypassUntil) {
		s.BypassUntil = r.bypassUntil
	}
	return s
}

// UsesSystem reports whether host is left to the system resolver: single
// labels, local suffixes, search domains and the configured domains.
func (r *Resolver) UsesSystem(host string) bool {
	if strings.HasSuffix(host, "..") {
		return false
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" || isLocalhostName(host) {
		return false
	}
	if !strings.Contains(host, ".") {
		return true
	}
	for _, s := range localSuffixes {
		if hasDomainSuffix(host, s) {
			return true
		}
	}
	for _, s := range r.domains {
		if hasDomainSuffix(host, s) {
			return true
		}
	}
	return false
}

// MayProbe implements netload.HostProber for the address bar's check of
// ambiguous input: in strict mode a single word (which would go to the
// system resolver) is not looked up but searched for, as Chromium does
// in secure mode, so search terms never reach the network's resolver;
// names under the user's own domains and lookups during the network
// sign-in bypass are allowed. Names with a dot are resolved as for
// pages (over DoH, or the documented local suffixes).
func (r *Resolver) MayProbe(host string) bool {
	if r.cfg.Mode != ModeStrict {
		return true
	}
	if strings.HasSuffix(host, "..") {
		return false
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if strings.Contains(host, ".") {
		return validQueryName(host)
	}
	r.mu.Lock()
	bypass := time.Now().Before(r.bypassUntil)
	r.mu.Unlock()
	if bypass {
		return true
	}
	for _, d := range CleanDomains(r.cfg.SystemDomains) {
		if hasDomainSuffix(host, d) {
			return true
		}
	}
	return false
}

func hasDomainSuffix(host, d string) bool {
	return host == d || (len(host) > len(d) && strings.HasSuffix(host, d) && host[len(host)-len(d)-1] == '.')
}

// Resolve implements netload.Resolver.
func (r *Resolver) Resolve(ctx context.Context, host string) (netload.Resolution, error) {
	if strings.HasSuffix(host, "..") {
		return netload.Resolution{}, notFound(host)
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if isLocalhostName(host) {
		// RFC 6761 §6.3: synthesize loopback locally without asking either
		// the system resolver or DoH.
		return netload.Resolution{Addrs: append([]netip.Addr(nil), loopbackAddrs...), TTL: time.Hour}, nil
	}
	if r.UsesSystem(host) {
		return r.system(ctx, host)
	}
	now := time.Now()
	r.mu.Lock()
	bypass := now.Before(r.bypassUntil)
	down := r.cfg.Mode == ModeFallback && now.Before(r.downUntil)
	r.mu.Unlock()
	if bypass {
		res, err := r.system(ctx, host)
		if err == nil {
			// kept no longer than the bypass (netload clamps it to 10 s)
			r.mu.Lock()
			res.TTL = max(time.Until(r.bypassUntil), time.Second)
			r.mu.Unlock()
		}
		return res, err
	}
	if down {
		r.fallbacks.Add(1)
		return r.system(ctx, host)
	}
	if !validQueryName(host) {
		if r.cfg.Mode == ModeFallback {
			return r.system(ctx, host)
		}
		return netload.Resolution{}, notFound(host)
	}
	timeout := strictTimeout
	if r.cfg.Mode == ModeFallback {
		timeout = fallbackTimeout
	}
	qctx, cancel := context.WithTimeout(ctx, timeout)
	res, err := r.secure(qctx, host)
	cancel()
	r.queries.Add(1)
	if err == nil {
		r.noteOK()
		return res, nil
	}
	if ctx.Err() != nil {
		return netload.Resolution{}, ctx.Err()
	}
	if errors.Is(err, errNXDomain) || errors.Is(err, errNoData) {
		// the server works and the name has no address there: an answer,
		// not a failure, in both modes (Chromium's automatic mode too).
		// Asking the network's resolver would undo a filtering
		// provider's blocks and send every typo in clear; names only a
		// company or home network knows are routed by UsesSystem.
		r.noteOK()
		return netload.Resolution{}, notFound(host)
	}
	r.failures.Add(1)
	if r.cfg.Mode == ModeFallback {
		r.noteErr(err, false)
		r.mu.Lock()
		r.downUntil = time.Now().Add(downFor)
		r.mu.Unlock()
		r.fallbacks.Add(1)
		return r.system(ctx, host)
	}
	captive := r.probeCaptive(ctx, err)
	r.noteErr(err, captive)
	return netload.Resolution{}, &netload.SecureDNSError{Provider: r.cfg.Server.Name, Captive: captive, Err: err}
}

func notFound(host string) error {
	return &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

func (r *Resolver) noteOK() {
	r.mu.Lock()
	r.lastOK = time.Now()
	r.captive = false
	r.mu.Unlock()
}

func (r *Resolver) noteErr(err error, captive bool) {
	r.mu.Lock()
	r.lastErr = trunc(err.Error(), 300)
	r.lastErrAt = time.Now()
	r.captive = captive
	r.mu.Unlock()
}

// system resolves through the system resolver.
func (r *Resolver) system(ctx context.Context, host string) (netload.Resolution, error) {
	sys := r.cfg.System
	if sys == nil {
		sys = func(ctx context.Context, h string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", h)
		}
	}
	addrs, err := sys(ctx, host)
	if err != nil {
		return netload.Resolution{}, err
	}
	return netload.Resolution{Addrs: addrs}, nil
}

type queryResult struct {
	qtype uint16
	a     answer
	err   error
}

// secure runs the A, AAAA (and HTTPS) queries for host in parallel. The
// HTTPS answer is awaited a little after the addresses arrive (ECH must
// be known before connecting), then given up.
func (r *Resolver) secure(ctx context.Context, host string) (netload.Resolution, error) {
	start := time.Now()
	types := []uint16{TypeA, TypeAAAA}
	if r.cfg.ECH {
		types = append(types, TypeHTTPS)
	}
	hctx, hcancel := context.WithCancel(ctx)
	defer hcancel()
	ch := make(chan queryResult, len(types))
	for _, t := range types {
		qc := ctx
		if t == TypeHTTPS {
			qc = hctx
		}
		go func() {
			res := queryResult{qtype: t}
			q, err := BuildQuery(host, t)
			if err == nil {
				var raw []byte
				if raw, err = r.client.Exchange(qc, q); err == nil {
					res.a, err = extract(raw, host, t)
				}
			}
			res.err = err
			ch <- res
		}()
	}
	var v4, v6, https *queryResult
	pending := len(types)
	var timer <-chan time.Time
	for pending > 0 {
		select {
		case res := <-ch:
			pending--
			switch res.qtype {
			case TypeA:
				v4 = &res
			case TypeAAAA:
				v6 = &res
			default:
				https = &res
			}
			if v4 != nil && v6 != nil && https == nil && timer == nil && len(types) == 3 {
				wait := min(100*time.Millisecond+time.Since(start)/2, maxHTTPSWait)
				t := time.NewTimer(wait)
				defer t.Stop()
				timer = t.C
			}
		case <-timer:
			hcancel()
			pending = 0
		case <-ctx.Done():
			return netload.Resolution{}, ctx.Err()
		}
	}
	return combine(host, v4, v6, https, r.cfg.ECH)
}

// combine merges the answers of one secure lookup.
func combine(host string, v4, v6, https *queryResult, ech bool) (netload.Resolution, error) {
	var res netload.Resolution
	ttl := ^uint32(0)
	var addrs []netip.Addr
	var firstErr error
	for _, q := range []*queryResult{v4, v6} {
		if q == nil {
			continue
		}
		switch {
		case q.err == nil:
			addrs = append(addrs, q.a.addrs...)
			ttl = min(ttl, q.a.ttl)
		case errors.Is(q.err, errNXDomain):
			return res, errNXDomain
		case errors.Is(q.err, errNoData):
		default:
			if firstErr == nil {
				firstErr = q.err
			}
		}
	}
	if len(addrs) == 0 && firstErr != nil {
		return res, firstErr
	}
	var svc *SVCB
	if https != nil && https.err == nil {
		svc = pickService(host, https.a.svcb, ech)
	}
	if len(addrs) == 0 && svc != nil {
		addrs = append(append(addrs, svc.IPv4Hint...), svc.IPv6Hint...)
		if len(addrs) > 0 {
			ttl = min(ttl, https.a.ttl)
		}
	}
	if len(addrs) == 0 {
		return res, errNoData
	}
	res.Addrs = orderAddrs(addrs)
	if svc != nil {
		if ech && ValidECHConfigList(svc.ECH) {
			res.ECHConfigList = svc.ECH
		}
		res.ALPN = append(res.ALPN, svc.ALPN...)
		if !svc.NoDefaultALPN {
			res.ALPN = append(res.ALPN, "http/1.1")
		}
		ttl = min(ttl, https.a.ttl)
	}
	if ttl != ^uint32(0) {
		res.TTL = time.Duration(ttl) * time.Second
		if res.TTL == 0 {
			res.TTL = time.Second // netload clamps it up; 0 would mean "default"
		}
	}
	return res, nil
}

// pickService returns the ServiceMode record to use for host: the lowest
// priority one whose target is the host itself (".") on the default
// port. Records pointing elsewhere (and AliasMode) are not followed; a
// record whose mandatory ECH configuration cannot be used (ECH off, or
// no usable configuration) is ignored (RFC 9460 2.4.3).
func pickService(host string, recs []*SVCB, ech bool) *SVCB {
	var best *SVCB
	for _, s := range recs {
		if s.Priority == 0 || (s.Target != "" && !strings.EqualFold(s.Target, host)) || (s.HasPort && s.Port != 443) {
			continue
		}
		if s.MandatoryECH && !(ech && ValidECHConfigList(s.ECH)) {
			continue
		}
		if best == nil || s.Priority < best.Priority {
			best = s
		}
	}
	return best
}

// probeCaptive decides whether a DoH failure in strict mode looks like a
// network that needs a sign-in (or blocks DoH) rather than no network:
// the failure itself (certificate errors, redirects, HTML pages, status
// 511) or, as a canary, the DoH server's own name: if the network's
// resolver still answers for it, the network works and only DoH does
// not. Only that name, never the looked-up one, goes to the system
// resolver. The result is reused for probeEvery.
func (r *Resolver) probeCaptive(ctx context.Context, err error) bool {
	var te *transportError
	if errors.As(err, &te) && te.captive {
		return true
	}
	r.mu.Lock()
	if time.Since(r.probeAt) < probeEvery {
		v := r.probeResult
		r.mu.Unlock()
		return v
	}
	r.mu.Unlock()
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, serr := r.system(pctx, r.client.tmpl.u.Hostname())
	v := serr == nil
	if _, perr := netip.ParseAddr(r.client.tmpl.u.Hostname()); perr == nil {
		v = false // an IP address template: nothing to probe
	}
	r.mu.Lock()
	r.probeAt, r.probeResult = time.Now(), v
	r.mu.Unlock()
	return v
}

// resolvConf is the system resolver configuration (a variable for tests).
var resolvConf = "/etc/resolv.conf"

// systemSearchDomains returns the DNS search domains of /etc/resolv.conf
// (Unix): names under them are company or home network names.
func systemSearchDomains() []string {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(resolvConf)
	if err != nil {
		return nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return nil
	}
	return parseSearchDomains(string(data))
}

// parseSearchDomains extracts the search/domain entries of a resolv.conf
// ('#' and ';' start comments). Public suffixes (com, co.uk, github.io:
// a network announcing "search com") are dropped: the entries come
// from the network, and would send whole TLDs to its resolver.
func parseSearchDomains(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if i := strings.IndexAny(line, "#;"); i >= 0 {
			line = line[:i]
		}
		f := strings.Fields(line)
		if len(f) < 2 || (f[0] != "search" && f[0] != "domain") {
			continue
		}
		for _, d := range CleanDomains(f[1:]) {
			if ps, icann := publicsuffix.PublicSuffix(d); ps == d && (icann || strings.Contains(d, ".")) {
				continue // a listed suffix; unlisted single labels (corp) are kept
			}
			out = append(out, d)
		}
	}
	return CleanDomains(out) // deduplicated, bounded
}

// IPv6 connectivity, probed by connecting a UDP socket (no packet is
// sent) and checking that the source address is global.
var v6probe struct {
	mu sync.Mutex
	at time.Time
	ok bool
}

func ipv6Usable() bool {
	v6probe.mu.Lock()
	defer v6probe.mu.Unlock()
	if !v6probe.at.IsZero() && time.Since(v6probe.at) < time.Minute {
		return v6probe.ok
	}
	v6probe.at = time.Now()
	v6probe.ok = false
	c, err := net.Dial("udp6", "[2001:4860:4860::8888]:53")
	if err != nil {
		return false
	}
	defer c.Close()
	if ua, ok := c.LocalAddr().(*net.UDPAddr); ok {
		if a, ok := netip.AddrFromSlice(ua.IP); ok {
			v6probe.ok = a.Is6() && !a.Is4In6() && a.IsGlobalUnicast() && !a.IsPrivate()
		}
	}
	return v6probe.ok
}
