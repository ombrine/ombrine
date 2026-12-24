package ui

import (
	"context"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/netload"
	"browser/profile"
)

// strictResolver is a secure-DNS-only resolver: single words may not be
// probed (netload.HostProber); its lookups are counted.
type strictResolver struct{ calls atomic.Int64 }

func (r *strictResolver) Resolve(ctx context.Context, host string) (netload.Resolution, error) {
	r.calls.Add(1)
	return netload.Resolution{Addrs: []netip.Addr{netip.MustParseAddr("192.0.2.1")}}, nil
}

func (r *strictResolver) MayProbe(host string) bool { return strings.Contains(host, ".") }

// The address bar's check of ambiguous input follows the profile's
// secure DNS policy: in secure-only mode a single word is a search
// without any lookup (as in Chromium), other names go to the profile's
// resolver, never the system one (the names do not exist there).
func TestAmbiguousInputUsesSecureDNS(t *testing.T) {
	prof := profile.OpenInMemory()
	st := prof.NetworkState()
	r := &strictResolver{}
	st.SetResolver(r)
	h := netload.HostLookup{State: st}
	if HostResolves(context.Background(), h, "weather", time.Second) || r.calls.Load() != 0 {
		t.Fatalf("single word probed (%d lookups)", r.calls.Load())
	}
	if !HostResolves(context.Background(), h, "intranet.invalid", time.Second) || r.calls.Load() != 1 {
		t.Fatalf("name with a dot not resolved by the profile's resolver (%d lookups)", r.calls.Load())
	}
	// nil: the default network state (cmd/browser sets the main profile's)
	old := netload.DefaultNetworkState()
	netload.SetDefaultNetworkState(st)
	defer netload.SetDefaultNetworkState(old)
	if u := ResolveInput(context.Background(), "weather", SearchDDG, nil, time.Second); !strings.HasPrefix(u, ddgPrefix) || r.calls.Load() != 1 {
		t.Fatalf("ResolveInput(weather) = %q (%d lookups)", u, r.calls.Load())
	}
	if u := ResolveInput(context.Background(), "box.qqq", SearchDDG, nil, time.Second); u != "https://box.qqq" || r.calls.Load() != 2 {
		t.Fatalf("ResolveInput(box.qqq) = %q (%d lookups)", u, r.calls.Load())
	}
}

// Dictionary downloads use the profile's network state (its resolver).
func TestSpellFetcherUsesProfileNetwork(t *testing.T) {
	prof := profile.OpenInMemory()
	if l := ownLoader(prof, 1<<20); l.Net == nil || l.Net != prof.NetworkState() {
		t.Fatal("dictionary loader without the profile's network state")
	}
}
