package netload

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"sync/atomic"
)

// DialFunc opens a stream connection to addr ("host:port").
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

var dialOverride atomic.Pointer[DialFunc]

// SetDialOverride routes every connection the loaders dial (http, https,
// WebSocket, preconnect) through fn instead of the system network,
// process-wide; nil restores the system network. fn gets the host name
// unresolved: DNS, the address checks of the dialer (private network
// access, bad ports) and the HTTP proxy are its business. TLS still runs
// here, over the returned connection. Used by the browser compiled to
// WebAssembly (platform/web: a WebSocket relay, in-page servers).
func SetDialOverride(fn DialFunc) {
	if fn == nil {
		dialOverride.Store(nil)
		return
	}
	dialOverride.Store(&fn)
}

// dialOverridden dials through the override if one is set (ok true),
// refusing bad ports as the system dialer's checks do.
func dialOverridden(ctx context.Context, network, addr string) (c net.Conn, ok bool, err error) {
	d := dialOverride.Load()
	if d == nil {
		return nil, false, nil
	}
	if _, p, err := net.SplitHostPort(addr); err == nil {
		if n, err := strconv.Atoi(p); err == nil && IsBadPort(n) {
			return nil, true, fmt.Errorf("%w: %d", ErrBadPort, n)
		}
	}
	c, err = (*d)(ctx, network, addr)
	return c, true, err
}
