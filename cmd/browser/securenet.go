package main

import (
	"context"
	"net/netip"

	"browser/netload"
	"browser/rtc"
	"browser/rtc/mdns"
)

// rtcNet is the system network for peer connections with STUN/TURN
// server names resolved by netload.LookupNetIP: the main profile's
// secure DNS policy, never the system resolver in secure-DNS-only mode.
type rtcNet struct {
	rtc.Net
	mdns.MulticastNet // the process-wide mDNS responder (mdns.Open)
}

func secureRTCNet(n rtc.Net) rtc.Net {
	mn, _ := n.(mdns.MulticastNet)
	if mn == nil {
		return resolveOnly{n}
	}
	return rtcNet{Net: n, MulticastNet: mn}
}

func (n rtcNet) Resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	return lookupRTC(ctx, host)
}

// resolveOnly is rtcNet for a network without multicast.
type resolveOnly struct{ rtc.Net }

func (n resolveOnly) Resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	return lookupRTC(ctx, host)
}

func lookupRTC(ctx context.Context, host string) ([]netip.Addr, error) {
	addrs, err := netload.LookupNetIP(ctx, host)
	if len(addrs) > 16 {
		addrs = addrs[:16]
	}
	out := make([]netip.Addr, len(addrs))
	for i, a := range addrs {
		out[i] = a.Unmap()
	}
	return out, err
}
