package main

import (
	"errors"
	"flag"

	"browser/engine"
	"browser/netload"
)

// -strict-egress (EMBED-02): for rendering services and agents that must
// not reach the network they run in. Every request of the run, the
// operator's own URLs (command line, MCP navigate) and their redirects
// included, is held to the rules of a public page: no loopback, private
// or link-local address, no cloud metadata, checked against the resolved
// address when connecting (netload.SetStrictEgress), and no file: URLs.
// WebRTC is turned off, since peer connections do not go through the
// loader. With a proxy, the proxy resolves host names: only IP literals
// and localhost names can be refused, so the proxy must apply its own
// egress policy.
var strictEgressFlag = flag.Bool("strict-egress", false, "headless and MCP runs (also -dump, -text and the window): nothing the run loads may reach loopback, private or link-local networks or cloud metadata, the URLs you give included (checked at connect time, after DNS); file: URLs are refused and WebRTC is off. Through a proxy only IP literals and localhost names can be refused")

// applyStrictEgress installs -strict-egress; webrtc and allowFile are the
// -webrtc and -mcp-allow-file flags it cannot be combined with.
func applyStrictEgress(on, webrtc, allowFile bool) error {
	if !on {
		return nil
	}
	if webrtc {
		return errors.New("-strict-egress turns WebRTC off: it cannot be combined with -webrtc")
	}
	if allowFile {
		return errors.New("-strict-egress refuses file: URLs: it cannot be combined with -mcp-allow-file")
	}
	netload.SetStrictEgress(true)
	off := false
	engine.SetRTCEnabledOverride(&off)
	return nil
}
