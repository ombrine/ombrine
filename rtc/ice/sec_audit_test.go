package ice

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"browser/rtc"
	"browser/rtc/mdns"
)

// countingMDNSNet tracks whether ListenMulticast is ever called.
type countingMDNSNet struct {
	rtc.Net
	mcastCalls atomic.Int32
}

func (n *countingMDNSNet) ListenMulticast(group netip.AddrPort, ifaces []string) (mdns.MulticastConn, error) {
	n.mcastCalls.Add(1)
	return nil, rtc.ErrPolicy
}

// TestSecProxiedOnlyAndRelayOnlyNoMDNS verifies that AddRemoteCandidate never
// triggers LAN mDNS UDP multicast lookups under ProxiedOnly or RelayOnly.
func TestSecProxiedOnlyAndRelayOnlyNoMDNS(t *testing.T) {
	for _, tc := range []struct {
		name string
		pol  rtc.Policy
	}{
		{"ProxiedOnly", rtc.Policy{IPHandling: rtc.ProxiedOnly}},
		{"RelayOnly", rtc.Policy{RelayOnly: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, 1)
			h := e.host(nil, "a", "198.51.100.1", time.Millisecond)
			mn := &countingMDNSNet{Net: h}
			mc, err := mdns.Open(mn, mdns.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			defer mc.Close()
			a, err := NewAgent(Config{
				Controlling: true,
				Ufrag:       "ufrag1",
				Pwd:         "passwordpassword123456",
				Policy:      tc.pol,
				Net:         h,
				Clock:       e.clk,
				MDNS:        mc,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()

			c, err := ParseCandidate("candidate:1 1 udp 2122260223 12345678-1234-4123-8123-123456789abc.local 5000 typ host")
			if err != nil {
				t.Fatal(err)
			}
			if err := a.AddRemoteCandidate(c); !errors.Is(err, rtc.ErrPolicy) {
				t.Fatalf("%s AddRemoteCandidate(mDNS) err = %v, want rtc.ErrPolicy", tc.name, err)
			}
			if got := mn.mcastCalls.Load(); got != 0 {
				t.Fatalf("%s triggered %d mDNS multicast ListenMulticast calls", tc.name, got)
			}
		})
	}
}

// TestSecMDNSMaxRemoteCandidatesCap verifies that remote mDNS candidate
// batching cannot bypass Limits.MaxRemoteCandidates.
func TestSecMDNSMaxRemoteCandidatesCap(t *testing.T) {
	e := newEnv(t, 2)
	h := e.host(nil, "a", "198.51.100.1", time.Millisecond)
	mn := &countingMDNSNet{Net: h}
	mc, err := mdns.Open(mn, mdns.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer mc.Close()

	lim := rtc.DefaultLimits()
	lim.MaxRemoteCandidates = 4
	a, err := NewAgent(Config{
		Controlling: true,
		Ufrag:       "ufrag2",
		Pwd:         "passwordpassword123456",
		Net:         h,
		Clock:       e.clk,
		Limits:      lim,
		MDNS:        mc,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	accepted := 0
	for i := 0; i < 3; i++ {
		name := fmt.Sprintf("12345678-1234-4123-8123-123456789a0%d.local", i)
		for p := 5000; p < 5004; p++ {
			c, err := ParseCandidate(fmt.Sprintf("candidate:1 1 udp 2122260223 %s %d typ host", name, p))
			if err != nil {
				t.Fatal(err)
			}
			if err := a.AddRemoteCandidate(c); err == nil {
				accepted++
			}
		}
	}
	totalPending := 0
	for _, list := range a.mdnsWait {
		totalPending += len(list)
	}
	if totalPending > lim.MaxRemoteCandidates {
		t.Fatalf("mdnsWait buffered %d candidates exceeding MaxRemoteCandidates=%d (accepted=%d)",
			totalPending, lim.MaxRemoteCandidates, accepted)
	}
}

// TestSecSrflxRefusedAddrsRejected verifies that addSrflx rejects cloud
// metadata, loopback (when AllowLoopback=false), and Policy.Block addresses.
func TestSecSrflxRefusedAddrsRejected(t *testing.T) {
	e := newEnv(t, 3)
	h := e.host(nil, "a", "198.51.100.1", time.Millisecond)
	a, err := NewAgent(Config{
		Controlling: true,
		Ufrag:       "ufrag3",
		Pwd:         "passwordpassword123456",
		Policy: rtc.Policy{
			AllowLoopback: false,
			Block: func(host string, port uint16, kind string) bool {
				return host == "203.0.113.99"
			},
		},
		Net:   h,
		Clock: e.clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.Gather()
	_ = a.Events()

	var sock *udpSock
	for _, s := range a.socks {
		sock = s
		break
	}
	if sock == nil {
		t.Fatal("no UDP socket gathered")
	}
	u := serverURL{raw: "stun:198.51.100.2:3478", host: "198.51.100.2", port: 3478}
	for _, bad := range []netip.AddrPort{
		netip.MustParseAddrPort("169.254.169.254:80"),
		netip.MustParseAddrPort("127.0.0.1:443"),
		netip.MustParseAddrPort("224.0.0.1:5353"),
		netip.MustParseAddrPort("0.0.0.0:0"),
		netip.MustParseAddrPort("203.0.113.99:5000"),
	} {
		a.addSrflx(sock, bad, u)
	}
	for _, ev := range a.Events() {
		if ev.Kind == EventLocalCandidate && ev.Candidate.Type == ServerReflexive {
			t.Fatalf("addSrflx published refused srflx candidate: %v", ev.Candidate.Addr)
		}
	}
}

// TestSecCandidateCRLFRejected verifies that ParseCandidate rejects embedded
// CR/LF characters so candidates cannot inject arbitrary SDP lines.
func TestSecCandidateCRLFRejected(t *testing.T) {
	for _, bad := range []string{
		"candidate:1 1 udp 1 1.2.3.4 9999 typ host\r\na=fingerprint:sha-256 AA",
		"candidate:1 1 udp 1 1.2.3.4 9999 typ host\na=setup:active",
		"candidate:1 1 udp 1 1.2.3.4 9999 typ host\ra=mid:0",
	} {
		if _, err := ParseCandidate(bad); err == nil {
			t.Fatalf("ParseCandidate accepted CRLF-containing candidate: %q", bad)
		}
	}
}

// TestSecInboxByteCapAndMDNSBudgetRelease verifies that:
// 1. inbox enforces a byte budget in addition to item count.
// 2. closeSock releases ResMDNSNames from Budget when removing a host candidate.
func TestSecInboxByteCapAndMDNSBudgetRelease(t *testing.T) {
	var q inbox
	for i := 0; i < 200; i++ {
		q.push(inItem{kind: itemStream, data: make([]byte, 64<<10)})
	}
	var totalBytes int
	for _, it := range q.take(nil) {
		totalBytes += len(it.data)
	}
	if totalBytes > 4<<20 {
		t.Fatalf("inbox buffered %d bytes (> %d)", totalBytes, 4<<20)
	}

	e := newEnv(t, 4)
	h := e.host(nil, "a", "10.0.0.5", time.Millisecond)
	bus := &mbus{}
	mn := &mnet{Host: h, bus: bus, self: netip.MustParseAddr("10.0.0.5")}
	mc, err := mdns.Open(mn, mdns.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer mc.Close()
	lim := rtc.DefaultLimits()
	bud := rtc.NewBudget(nil, rtc.PeerConnectionCaps(lim))
	a, err := NewAgent(Config{
		Controlling: true,
		Ufrag:       "ufrag4",
		Pwd:         "passwordpassword123456",
		Policy:      rtc.Policy{IPHandling: rtc.DefaultRouteAndPrivate, MDNSHost: true},
		Net:         h,
		Clock:       e.clk,
		Limits:      lim,
		Budget:      bud,
		MDNS:        mc,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.Gather()
	if used := bud.Used(rtc.ResMDNSNames); used == 0 {
		t.Fatalf("expected ResMDNSNames > 0 after mDNS gather")
	}
	for _, s := range a.socks {
		a.closeSock(s)
	}
	if used := bud.Used(rtc.ResMDNSNames); used != 0 {
		t.Fatalf("closeSock leaked ResMDNSNames: used=%d after all sockets closed", used)
	}
}

// dnsSpyNet records whether Resolve or DialProxiedHost is called under
// ProxiedOnly when ProxyHostDialer is implemented.
type dnsSpyNet struct {
	rtc.Net
	resolves atomic.Int32
	dialHost atomic.Int32
	dialCh   chan string
}

func (n *dnsSpyNet) Resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	n.resolves.Add(1)
	return nil, rtc.ErrPolicy
}

func (n *dnsSpyNet) DialProxiedHost(ctx context.Context, host string, port uint16, useTLS bool) (net.Conn, error) {
	n.dialHost.Add(1)
	if n.dialCh != nil {
		select {
		case n.dialCh <- fmt.Sprintf("%s:%d", host, port):
		default:
		}
	}
	return nil, rtc.ErrClosed
}

// TestSecProxiedOnlyTURNNoLocalDNSLeak verifies that in ProxiedOnly mode,
// TURN/TCP and TURN/TLS hostnames use ProxyHostDialer without issuing local
// Resolve() DNS lookups.
func TestSecProxiedOnlyTURNNoLocalDNSLeak(t *testing.T) {
	e := newEnv(t, 5)
	h := e.host(nil, "a", "198.51.100.1", time.Millisecond)
	spy := &dnsSpyNet{Net: h, dialCh: make(chan string, 4)}
	a, err := NewAgent(Config{
		Controlling: true,
		Ufrag:       "ufrag5",
		Pwd:         "passwordpassword123456",
		Policy:      rtc.Policy{IPHandling: rtc.ProxiedOnly},
		Servers:     []Server{{URLs: []string{"turns:turn.attacker.example:443"}, Username: "u", Credential: "p"}},
		Net:         spy,
		Clock:       e.clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.Gather()
	select {
	case <-spy.dialCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("ProxiedOnly did not call DialProxiedHost for TURN/TLS hostname")
	}
	if r := spy.resolves.Load(); r != 0 {
		t.Fatalf("ProxiedOnly leaked %d local DNS Resolve calls for TURN/TLS hostname", r)
	}
}

// TestSecProxiedOnlyTURNServerRefused verifies that ProxiedOnly hostname
// dialing via ProxyHostDialer still enforces serverRefused (Fetch bad ports
// and Policy.Block).
func TestSecProxiedOnlyTURNServerRefused(t *testing.T) {
	e := newEnv(t, 6)
	h := e.host(nil, "a", "198.51.100.1", time.Millisecond)
	spy := &dnsSpyNet{Net: h, dialCh: make(chan string, 8)}
	a, err := NewAgent(Config{
		Controlling: true,
		Ufrag:       "ufrag6",
		Pwd:         "passwordpassword123456",
		Policy: rtc.Policy{
			IPHandling: rtc.ProxiedOnly,
			Block: func(host string, port uint16, kind string) bool {
				return host == "blocked-host.example"
			},
		},
		Servers: []Server{
			{URLs: []string{"turn:internal-smtp.corp:25?transport=tcp"}, Username: "u", Credential: "p"},
			{URLs: []string{"turns:blocked-host.example:443"}, Username: "u", Credential: "p"},
			{URLs: []string{"turns:allowed.example:443"}, Username: "u", Credential: "p"},
		},
		Net:   spy,
		Clock: e.clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.Gather()

	// Wait for the allowed server to be dialed, which also ensures the entire
	// startTURN loop has completed and launched any dial goroutines.
	var dialed []string
	select {
	case got := <-spy.dialCh:
		dialed = append(dialed, got)
	case <-time.After(2 * time.Second):
		t.Fatalf("expected allowed TURN server to be dialed via DialProxiedHost")
	}
	// Close waits for all in-flight dial goroutines (a.wg.Wait) to finish.
	a.Close()
	for len(spy.dialCh) > 0 {
		dialed = append(dialed, <-spy.dialCh)
	}
	for _, target := range dialed {
		if target != "allowed.example:443" {
			t.Fatalf("ProxiedOnly DialProxiedHost dialed refused TURN server %q (all=%v)", target, dialed)
		}
	}
	if r := spy.resolves.Load(); r != 0 {
		t.Fatalf("ProxiedOnly leaked %d local DNS Resolve calls", r)
	}
}

// TestSecFrame4571RejectsOversized verifies that frame4571 rejects payloads
// exceeding 65535 bytes instead of silently truncating them.
func TestSecFrame4571RejectsOversized(t *testing.T) {
	if framed, ok := frame4571(make([]byte, maxStreamMsg+1)); ok || framed != nil {
		t.Fatalf("frame4571 silently truncated oversized payload (%d bytes -> %d bytes)", maxStreamMsg+1, len(framed))
	}
	if framed, ok := frame4571([]byte("ok")); !ok || len(framed) != 4 {
		t.Fatalf("frame4571 failed on valid payload: ok=%v len=%d", ok, len(framed))
	}
}
