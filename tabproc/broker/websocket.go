package broker

import (
	"context"
	"net/url"
	"sync"

	"browser/netload"
)

// WebSocketRequest accepts only the target and protocols from the tab.
func (n *Net) WebSocketRequest(id DocID, target string, protocols []string) (netload.WebSocketRequest, error) {
	u, err := netload.ParseURL(target)
	if err != nil || u == nil || u.User != nil || u.Fragment != "" || u.Opaque != "" || u.Hostname() == "" || (u.Scheme != "ws" && u.Scheme != "wss") || len(target) > maxDocURL || len(protocols) > 128 {
		return netload.WebSocketRequest{}, ErrDenied
	}
	// Reuse subresource authority derivation, including the complete ancestor
	// chain and app policy. The handshake dialer applies ws/wss network policy.
	httpURL := *u
	if u.Scheme == "ws" {
		httpURL.Scheme = "http"
	} else {
		httpURL.Scheme = "https"
	}
	q, err := n.Build(NetRequest{Client: id, URL: httpURL.String(), Mode: "no-cors", Credentials: "include", wsTarget: u})
	if err != nil {
		return netload.WebSocketRequest{}, err
	}
	d, ok := n.Docs.Get(id)
	if !ok {
		return netload.WebSocketRequest{}, ErrDenied
	}
	// connect-src (connectcsp.go): as the engine's WebSocket
	// constructor checks the target, ws: URL and all.
	if !connectAllowedWebSocket(d.connect, u) {
		return netload.WebSocketRequest{}, ErrDenied
	}
	seen := map[string]bool{}
	for _, p := range protocols {
		if len(p) > 1024 || !token(p) || seen[p] {
			return netload.WebSocketRequest{}, ErrDenied
		}
		seen[p] = true
	}
	top, ok := n.Docs.Get(d.Top)
	if !ok {
		return netload.WebSocketRequest{}, ErrDenied
	}
	site := q.TopLevel
	if q.CrossSiteAncestor || d.Origin == "" {
		site = &url.URL{Scheme: "data", Opaque: "cross-site"}
	}
	// The dialer decides mixed content, the blocker and app policy from
	// the committed URLs (an opaque https document is still a secure
	// context: Build's about:blank stand-ins would let it reach ws:);
	// cookies follow Build's decision (none for an opaque document) and
	// the site for cookies, the Origin header the document's origin.
	return netload.WebSocketRequest{URL: u, Initiator: copyURL(d.URL), TopLevel: copyURL(top.URL), Origin: d.Origin, SiteForCookies: site,
		InitiatorAddressSpace: n.docSpace(d), Protocols: protocols, OmitCredentials: q.Credentials == netload.CredentialsOmit}, nil
}

// WatchDocument cancels on revocation, with the signal registered before
// checking the record so removals during setup cannot be missed.
func (n *Net) WatchDocument(ctx context.Context, id DocID) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	changed := n.Docs.removedSignal()
	original, exists := n.Docs.Get(id)
	if !exists {
		cancel()
		return ctx, cancel
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-changed:
			}
			changed = n.Docs.removedSignal()
			if current, ok := n.Docs.Get(id); !ok || current.Origin != original.Origin || current.Sandbox != original.Sandbox {
				cancel()
				return
			}
		}
	}()
	return ctx, cancel
}

// AcquireWebSocket bounds sockets (including handshakes) even for a
// compromised tab that ignores page-side admission limits.
func (n *Net) AcquireWebSocket() (func(), bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.wsOpen >= 64 {
		return nil, false
	}
	n.wsOpen++
	var once sync.Once
	return func() { once.Do(func() { n.mu.Lock(); n.wsOpen--; n.mu.Unlock() }) }, true
}
