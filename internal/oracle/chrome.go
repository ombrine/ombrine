//go:build linux

package oracle

import "context"

// runChrome runs a case in Chromium (fresh tab, metrics set before
// navigation).
func runChrome(ctx context.Context, ch *Chrome, srv *Server, c *Case) sideResult {
	return runRef(ctx, chromeRef{ch}, srv, c)
}
