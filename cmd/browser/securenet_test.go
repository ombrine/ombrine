package main

import (
	"context"
	"net/netip"
	"sync/atomic"
	"testing"

	"browser/netload"
	"browser/rtc/mdns"
	"browser/rtc/pc"
)

type countingResolver struct{ calls atomic.Int64 }

func (r *countingResolver) Resolve(ctx context.Context, host string) (netload.Resolution, error) {
	r.calls.Add(1)
	return netload.Resolution{Addrs: []netip.Addr{netip.MustParseAddr("::ffff:192.0.2.5")}}, nil
}

// STUN/TURN server names resolve with the main profile's secure DNS
// resolver; the wrapper keeps the multicast network for mDNS.
func TestSecureRTCNet(t *testing.T) {
	r := &countingResolver{}
	st := netload.NewNetworkState(false)
	st.SetResolver(r)
	old := netload.DefaultNetworkState()
	netload.SetDefaultNetworkState(st)
	defer netload.SetDefaultNetworkState(old)
	n := secureRTCNet(pc.SystemNet())
	if _, ok := n.(mdns.MulticastNet); !ok {
		t.Fatal("multicast network lost")
	}
	addrs, err := n.Resolve(context.Background(), "turn.invalid")
	if err != nil || len(addrs) != 1 || addrs[0] != netip.MustParseAddr("192.0.2.5") || r.calls.Load() != 1 {
		t.Fatalf("Resolve: %v %v (%d lookups)", addrs, err, r.calls.Load())
	}
}
