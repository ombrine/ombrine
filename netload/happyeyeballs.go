package netload

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// Happy Eyeballs (RFC 8305) over the addresses of one host: a host with
// both IPv6 and IPv4 addresses must load on a network where one family
// is broken (no route, a black hole) without the user waiting for a
// connection timeout. The addresses are tried in the resolver's order
// with the families alternating; an attempt that has not connected
// after attemptDelay, or that fails, lets the next one start beside it;
// the first to connect wins and the others are cancelled.
//
// The race only picks among the addresses its caller resolved (the
// secure DNS policy is the caller's, resolver.go and browsernet.go) and
// every attempt goes through the caller's dial function, so the page
// dialers' address checks run per address (localnet.go dialAddr).

// attemptDelay is RFC 8305's Connection Attempt Delay: how long one
// attempt gets before the next address is tried beside it.
const attemptDelay = 250 * time.Millisecond

// addrRace connects to one of a host's addresses.
type addrRace struct {
	// dial makes one attempt, to an "ip:port" address. It must end soon
	// after its context is done.
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// total bounds the whole race (0: dialTimeout).
	total time.Duration
	// delay replaces attemptDelay (tests).
	delay time.Duration
}

// raceOrder returns the addresses of ips that network ("tcp", "tcp4",
// "tcp6") can use, at most dnsMaxAddrs, in the order of the attempts:
// the resolver's order within a family, the families alternating from
// that of the first address (RFC 8305 section 4 with a First Address
// Family Count of 1).
func raceOrder(network string, ips []netip.Addr) []netip.Addr {
	var first, other []netip.Addr
	for _, ip := range ips {
		ip = ip.Unmap()
		if !ip.IsValid() || network == "tcp4" && !ip.Is4() || network == "tcp6" && ip.Is4() {
			continue
		}
		if slices.Contains(first, ip) || slices.Contains(other, ip) {
			continue
		}
		if len(first)+len(other) == dnsMaxAddrs {
			break
		}
		if len(first) == 0 || ip.Is4() == first[0].Is4() {
			first = append(first, ip)
		} else {
			other = append(other, ip)
		}
	}
	if len(other) == 0 {
		return first
	}
	out := make([]netip.Addr, 0, len(first)+len(other))
	for i := 0; i < len(first) || i < len(other); i++ {
		if i < len(first) {
			out = append(out, first[i])
		}
		if i < len(other) {
			out = append(out, other[i])
		}
	}
	return out
}

// raceOrderPreferred is raceOrder preferring pref (if valid) and its
// address family first: if pref is among the usable addresses it goes
// first, followed by alternating addresses starting with the other
// family; if DNS rotated to new addresses, the remembered family still
// goes first.
func raceOrderPreferred(network string, ips []netip.Addr, pref netip.Addr) []netip.Addr {
	pref = pref.Unmap()
	if !pref.IsValid() {
		return raceOrder(network, ips)
	}
	var same, other []netip.Addr
	for _, ip := range ips {
		ip = ip.Unmap()
		if !ip.IsValid() || network == "tcp4" && !ip.Is4() || network == "tcp6" && ip.Is4() {
			continue
		}
		if slices.Contains(same, ip) || slices.Contains(other, ip) {
			continue
		}
		if len(same)+len(other) == dnsMaxAddrs {
			break
		}
		if ip.Is4() == pref.Is4() {
			same = append(same, ip)
		} else {
			other = append(other, ip)
		}
	}
	if i := slices.Index(same, pref); i > 0 {
		copy(same[1:i+1], same[:i])
		same[0] = pref
	}
	if len(same) == 0 {
		return other
	}
	if len(other) == 0 {
		return same
	}
	out := make([]netip.Addr, 0, len(same)+len(other))
	for i := 0; i < len(same) || i < len(other); i++ {
		if i < len(same) {
			out = append(out, same[i])
		}
		if i < len(other) {
			out = append(out, other[i])
		}
	}
	return out
}

type raceResult struct {
	c   net.Conn
	ip  netip.Addr
	err error
}

// run connects to the first of order (raceOrder) to answer. When every
// address fails the error is the first failure (several: a *raceError
// that wraps them all).
func (r addrRace) run(ctx context.Context, network string, order []netip.Addr, port string) (net.Conn, error) {
	c, _, err := r.runIP(ctx, network, order, port)
	return c, err
}

// runIP is run also returning the IP address that won the race.
func (r addrRace) runIP(ctx context.Context, network string, order []netip.Addr, port string) (net.Conn, netip.Addr, error) {
	if len(order) == 0 {
		return nil, netip.Addr{}, &net.OpError{Op: "dial", Net: network, Err: errors.New("no suitable address")}
	}
	total, delay := r.total, r.delay
	if total <= 0 {
		total = dialTimeout
	}
	if delay <= 0 {
		delay = attemptDelay
	}
	// the attempts end with ctx: when the race is won, lost or over its
	// time, and when the caller gives up
	ctx, cancel := context.WithTimeout(ctx, total)
	defer cancel()
	if len(order) == 1 {
		c, err := r.dial(ctx, network, net.JoinHostPort(order[0].String(), port))
		if err != nil {
			return nil, netip.Addr{}, err
		}
		return c, order[0], nil
	}
	ch := make(chan raceResult, len(order)) // attempts never block on it
	next, running := 0, 0
	start := func() {
		ip := order[next]
		addr := net.JoinHostPort(ip.String(), port)
		next++
		running++
		go func() {
			c, err := r.dial(ctx, network, addr)
			if err == nil && c == nil {
				err = &net.OpError{Op: "dial", Net: network, Err: errors.New("no connection")}
			}
			ch <- raceResult{c, ip, err}
		}()
	}
	start()
	timer := time.NewTimer(delay)
	defer timer.Stop()
	var errs []error
	for running > 0 {
		select {
		case res := <-ch:
			running--
			if res.err == nil {
				// the others are cancelled on return; a connection one
				// of them still makes is closed
				if n := running; n > 0 {
					go func() {
						for range n {
							if o := <-ch; o.c != nil {
								o.c.Close()
							}
						}
					}()
				}
				return res.c, res.ip, nil
			}
			errs = append(errs, res.err)
			if next < len(order) && ctx.Err() == nil {
				start() // at once: nothing to wait for (no route, refused)
				timer.Reset(delay)
			}
		case <-timer.C:
			if next < len(order) && ctx.Err() == nil {
				start()
				timer.Reset(delay)
			}
		}
	}
	if len(errs) == 1 {
		return nil, netip.Addr{}, errs[0]
	}
	return nil, netip.Addr{}, &raceError{errs: errs}
}

const (
	addrPrefTTL        = 10 * time.Minute
	addrPrefMaxEntries = 1000
)

type addrPrefEntry struct {
	ip      netip.Addr
	expires time.Time
}

// addrPrefCache remembers the last working IP address (and therefore
// family) per (network partition, host), so dual-stack hosts do not
// repeat Happy Eyeballs fallback delays on networks where one family is
// broken. Opaque partitions ("") are never stored or queried.
type addrPrefCache struct {
	mu  sync.Mutex
	m   map[dnsKey]addrPrefEntry
	now func() time.Time
}

func (c *addrPrefCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *addrPrefCache) get(partition, host string) netip.Addr {
	if c == nil || partition == "" {
		return netip.Addr{}
	}
	k := dnsKey{partition, normHost(host)}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[k]
	if !ok {
		return netip.Addr{}
	}
	if !c.clock().Before(e.expires) {
		delete(c.m, k)
		return netip.Addr{}
	}
	return e.ip
}

func (c *addrPrefCache) record(partition, host string, ip netip.Addr) {
	ip = ip.Unmap()
	if c == nil || partition == "" || !ip.IsValid() {
		return
	}
	now := c.clock()
	k := dnsKey{partition, normHost(host)}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[dnsKey]addrPrefEntry{}
	}
	if _, exists := c.m[k]; !exists && len(c.m) >= addrPrefMaxEntries {
		for key, e := range c.m {
			if !now.Before(e.expires) {
				delete(c.m, key)
			}
		}
		for key := range c.m {
			if len(c.m) < addrPrefMaxEntries*7/8 {
				break
			}
			delete(c.m, key)
		}
	}
	c.m[k] = addrPrefEntry{ip: ip, expires: now.Add(addrPrefTTL)}
}

func (c *addrPrefCache) clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.m = nil
	c.mu.Unlock()
}

// raceError is the failure of every address tried for a host, in the
// order the attempts failed (at least two). It reads as the first
// failure and says how the others ended: on a network without IPv6
// every IPv6 address fails at once with "network is unreachable", which
// alone would hide why the IPv4 addresses failed.
type raceError struct {
	errs []error
}

func (e *raceError) Error() string {
	first := e.errs[0]
	n := len(e.errs) - 1
	noun := "addresses"
	if n == 1 {
		noun = "address"
	}
	for _, o := range e.errs[1:] {
		if dialReason(o) != dialReason(first) {
			return fmt.Sprintf("%v (%d more %s failed: %v)", first, n, noun, o)
		}
	}
	return fmt.Sprintf("%v (%d more %s failed alike)", first, n, noun)
}

// Unwrap returns the failures, the first one first (errors.Is and
// errors.As look at them in that order).
func (e *raceError) Unwrap() []error { return e.errs }

// Timeout reports whether an attempt timed out (net.Error): the host
// did not answer on an address the network could reach.
func (e *raceError) Timeout() bool {
	for _, err := range e.errs {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return true
		}
	}
	return false
}

// Temporary implements net.Error.
func (e *raceError) Temporary() bool { return false }

// dialReason is err without the address it is about.
func dialReason(err error) string {
	var oe *net.OpError
	if errors.As(err, &oe) && oe.Err != nil {
		return oe.Err.Error()
	}
	return err.Error()
}
