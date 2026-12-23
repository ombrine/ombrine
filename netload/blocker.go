package netload

import (
	"context"
	"errors"
	"net/url"
)

// Content blocking hook (package contentblock implements it).

// ErrBlockedByClient is the error of a request refused by the Blocker,
// Chromium's net::ERR_BLOCKED_BY_CLIENT. No DNS lookup, connection or
// cache lookup is made for such a request.
var ErrBlockedByClient = errors.New("net::ERR_BLOCKED_BY_CLIENT")

// BlockKind tells a Blocker what is about to be dialled.
type BlockKind uint8

const (
	// BlockFetch: a fetch or one of its redirect hops (Request.Dest is
	// the request type; DestDocument is a top-level navigation).
	BlockFetch BlockKind = iota
	// BlockWebSocket: a WebSocket opening handshake.
	BlockWebSocket
	// BlockPreconnect: a preconnect or DNS prefetch for requests like
	// the given one.
	BlockPreconnect
)

// Blocker decides whether a request may go to the network (ad and
// tracker blocking). Block is called before every http(s) hop (redirects
// included, before the cache is consulted), WebSocket and preconnect /
// DNS prefetch, on the goroutine making the request; target is the URL
// about to be requested and ctx the request's context. It must be fast
// and goroutine-safe.
type Blocker interface {
	Block(ctx context.Context, req *Request, target *url.URL, kind BlockKind) bool
}

func (l *Loader) blocked(ctx context.Context, req *Request, target *url.URL, kind BlockKind) bool {
	return l.Blocker != nil && l.Blocker.Block(ctx, req, target, kind)
}
