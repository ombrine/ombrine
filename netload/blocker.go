package netload

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// Content blocking hook (package contentblock implements it).

// ErrBlockedByClient is the error of a request refused by the Blocker,
// Chromium's net::ERR_BLOCKED_BY_CLIENT. No DNS lookup, connection or
// cache lookup is made for such a request.
var ErrBlockedByClient = errors.New("net::ERR_BLOCKED_BY_CLIENT")

// BlockedError is the error of a fetch hop the Blocker refused: it
// carries the URL that was blocked (a redirect hop's, not necessarily
// the request's) and matches ErrBlockedByClient with errors.Is. Callers
// must test with errors.Is / errors.As, never on the error text (a
// server can put that text in a malformed Location header).
type BlockedError struct{ URL *url.URL }

func (e *BlockedError) Error() string {
	if e.URL == nil {
		return ErrBlockedByClient.Error()
	}
	return ErrBlockedByClient.Error() + ": " + e.URL.Redacted()
}

func (e *BlockedError) Unwrap() error { return ErrBlockedByClient }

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

// BlockResult is a Decider's verdict on a fetch hop.
type BlockResult struct {
	// Block refuses the hop (ErrBlockedByClient), unless Local is set.
	Block bool
	// Local, with Block, answers the request with this response instead
	// of failing it (a neutered stand-in such as an empty script: uBO's
	// $redirect). Nothing is dialled or cached.
	Local *LocalResponse
	// Rewrite, if set, is requested instead of the hop's URL (tracking
	// parameters removed: $removeparam). It is not a redirect: the
	// response's URL is the rewritten one. Rewrite is ignored on the
	// rewritten URL itself.
	Rewrite *url.URL
}

// LocalResponse is a response made by the browser itself.
type LocalResponse struct {
	ContentType string
	Body        []byte
}

// Decider is a Blocker that can also answer a blocked fetch locally or
// rewrite its URL. Loader uses Decide for fetch hops when the Blocker
// implements it, Block for the rest.
type Decider interface {
	Blocker
	Decide(ctx context.Context, req *Request, target *url.URL) BlockResult
}

type blockRewrittenKey struct{}

// IsBlockRewritten reports whether ctx is the loader's follow-up
// Blocker check on a URL produced by BlockResult.Rewrite ($removeparam).
// A Decider can use it to skip a second rewrite pass and avoid logging a
// duplicate "allowed" entry after already logging the rewrite.
func IsBlockRewritten(ctx context.Context) bool {
	v, _ := ctx.Value(blockRewrittenKey{}).(bool)
	return v
}

// decide applies the Blocker to a fetch hop: the URL to request (cur or
// its rewrite), or a local response, or ErrBlockedByClient.
func (l *Loader) decide(ctx context.Context, req *Request, cur *url.URL) (*url.URL, *LocalResponse, error) {
	if l.Blocker == nil {
		return cur, nil, nil
	}
	d, ok := l.Blocker.(Decider)
	if !ok {
		if l.Blocker.Block(ctx, req, cur, BlockFetch) {
			return nil, nil, &BlockedError{URL: cur}
		}
		return cur, nil, nil
	}
	r := d.Decide(ctx, req, cur)
	if r.Rewrite != nil && !r.Block && r.Rewrite.Host != "" &&
		SameOrigin(cur, r.Rewrite) && strings.EqualFold(r.Rewrite.Scheme, cur.Scheme) && r.Rewrite.User == nil {
		cur = StripFragment(r.Rewrite)
		r = d.Decide(context.WithValue(ctx, blockRewrittenKey{}, true), req, cur)
	}
	if r.Block {
		if r.Local != nil {
			return cur, r.Local, nil
		}
		return nil, nil, &BlockedError{URL: cur}
	}
	return cur, nil, nil
}

// localResponse builds the Response of a LocalResponse for the hop of
// req at u (method and header are the hop's): readable by the requesting
// origin (CORS), never cached. A CORS preflight of a blocked request
// (OPTIONS with Access-Control-Request-Method) is answered with an empty
// 204 granting the method and headers asked for, so the actual request
// goes on to get the stand-in (uBO's redirect targets are readable by
// every origin likewise); a failed preflight would fail the request just
// as the block would.
func localResponse(req *Request, method string, header http.Header, u *url.URL, urlList []*url.URL, fragment, rawFragment string, lr *LocalResponse) *Response {
	h := http.Header{}
	h.Set("Cache-Control", "no-store")
	if orig := Origin(req.Initiator); orig != "null" {
		h.Set("Access-Control-Allow-Origin", orig)
		h.Set("Access-Control-Allow-Credentials", "true")
	} else {
		h.Set("Access-Control-Allow-Origin", "*")
	}
	if method == "" {
		method = "GET"
	}
	status, statusText, body := 200, "OK", lr.Body
	if acrm := header.Get("Access-Control-Request-Method"); method == "OPTIONS" && acrm != "" {
		status, statusText, body = 204, "No Content", nil
		h.Set("Access-Control-Allow-Methods", localHeaderValue(acrm))
		if acrh := header.Get("Access-Control-Request-Headers"); acrh != "" {
			h.Set("Access-Control-Allow-Headers", localHeaderValue(acrh))
		}
	} else {
		h.Set("Content-Type", lr.ContentType)
	}
	final := *u
	final.Fragment, final.RawFragment = fragment, rawFragment
	resp := &Response{URL: &final, URLList: append(urlList, u), Status: status, StatusText: statusText, Header: h,
		Body: body, Redirected: len(urlList) > 0, Method: method}
	resp.finishType()
	return resp
}

// localHeaderValue bounds a preflight request header echoed into a local
// response: printable ASCII only, at most 4 KiB.
func localHeaderValue(s string) string {
	const max = 4096
	if len(s) > max {
		s = s[:max]
	}
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 0x20 && c < 0x7f {
			b = append(b, c)
		}
	}
	return string(b)
}
