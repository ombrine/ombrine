package engine

import (
	"fmt"
	"net/url"

	"browser/netload"
)

// WebSocketURL implements the optional webapi host extension for
// `new WebSocket(url)` (webapi/TODO.md "Requests from engine"): it applies
// the Mixed Content rules (ws: from an https context, or from an
// about:blank/srcdoc frame of an https page, fails with
// netload.ErrMixedContent and a console warning) and upgrades ws: URLs of
// HSTS hosts to wss:. It returns the URL to connect to.
func (h webHost) WebSocketURL(u *url.URL) (*url.URL, error) {
	ds := h.ds
	if u == nil {
		return nil, netload.ErrNilURL
	}
	l := ds.p.loader
	if !l.AllowMixedContent {
		req := netload.Request{URL: u, Dest: netload.DestEmpty, Initiator: ds.url, TopLevel: ds.top().url}
		if netload.MixedContentPolicy(&req, u) == netload.MixedContentBlock {
			docURL := ds.url
			if n := aboutName(docURL); n == "blank" || n == "srcdoc" {
				docURL = ds.top().url
			}
			ds.p.console("warn", "Mixed Content: The page at '"+redactURL(docURL)+
				"' was loaded over HTTPS, but attempted to connect to the insecure WebSocket endpoint '"+
				redactURL(u)+"'. This request has been blocked; this endpoint must be available over WSS.")
			return nil, fmt.Errorf("%w: %s", netload.ErrMixedContent, u.Redacted())
		}
	}
	if l.HSTS != nil {
		if up, ok := l.HSTS.Upgrade(u); ok {
			return up, nil
		}
	}
	return u, nil
}
