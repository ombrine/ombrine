package ice

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc"
)

// countingNet records what the agent asked of the network.
type countingNet struct {
	rtc.Net
	mu        sync.Mutex
	udp       []netip.AddrPort
	tcp, tls  []netip.AddrPort
	required  []bool // rtc.ProxyRequired of each TCP/TLS dial
	resolved  []string
	listenErr error
}

func (n *countingNet) ListenUDP(l netip.AddrPort) (rtc.PacketConn, error) {
	n.mu.Lock()
	n.udp = append(n.udp, l)
	n.mu.Unlock()
	if n.listenErr != nil {
		return nil, n.listenErr
	}
	return n.Net.ListenUDP(l)
}

func (n *countingNet) DialTCP(ctx context.Context, local netip.Addr, remote netip.AddrPort) (net.Conn, error) {
	n.mu.Lock()
	n.tcp = append(n.tcp, remote)
	n.required = append(n.required, rtc.ProxyRequired(ctx))
	n.mu.Unlock()
	return n.Net.DialTCP(ctx, local, remote)
}

func (n *countingNet) DialTLS(ctx context.Context, remote netip.AddrPort, name string) (net.Conn, error) {
	n.mu.Lock()
	n.tls = append(n.tls, remote)
	n.required = append(n.required, rtc.ProxyRequired(ctx))
	n.mu.Unlock()
	return n.Net.DialTLS(ctx, remote, name)
}

func (n *countingNet) Resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	n.mu.Lock()
	n.resolved = append(n.resolved, host)
	n.mu.Unlock()
	return n.Net.Resolve(ctx, host)
}

// twoIfaceHost has a default private interface and a second public one.
func twoIfaceHost(e *env) *vnet.Host {
	n := e.nat("nat", "198.51.100.50", "10.9.0.0/24", vnet.FullCone)
	h := n.NewHost("multi")
	ifc, err := h.AddInterface("eth0", addr("10.9.0.2"), rtc.NetEthernet, vnet.LinkConfig{Delay: time.Millisecond})
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := h.AddInterfaceOn(e.w.Internet(), "wlan0", addr("198.51.100.60"), rtc.NetWiFi, vnet.LinkConfig{Delay: time.Millisecond}); err != nil {
		e.t.Fatal(err)
	}
	h.SetDefault(ifc)
	return h
}

func gatherOnly(e *env, p *peer) {
	e.t.Helper()
	p.a.Gather()
	if !e.run([]*peer{p}, 10*time.Second, func() bool { return p.gdone }) {
		e.t.Fatalf("%s: gathering did not complete", p.name)
	}
}

func TestPolicyIPHandling(t *testing.T) {
	for _, tc := range []struct {
		name string
		pol  rtc.Policy
		want map[string]int
		addr []string // host addresses that may appear
	}{
		{"all", rtc.Policy{IPHandling: rtc.AllInterfaces}, map[string]int{"udp/host": 2, "tcp/host": 2, "udp/srflx": 1}, []string{"10.9.0.2", "198.51.100.60"}},
		{"default-route", rtc.Policy{IPHandling: rtc.DefaultRouteAndPrivate}, map[string]int{"udp/host": 1, "tcp/host": 1, "udp/srflx": 1}, []string{"10.9.0.2"}},
		{"public-only", rtc.Policy{IPHandling: rtc.DefaultRoutePublicOnly}, map[string]int{"udp/srflx": 1}, nil},
		{"relay-only-without-turn", rtc.Policy{IPHandling: rtc.AllInterfaces, RelayOnly: true}, map[string]int{}, nil},
		{"mdns-without-responder", rtc.Policy{IPHandling: rtc.DefaultRouteAndPrivate, MDNSHost: true}, map[string]int{"udp/srflx": 1}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, 3)
			stunAddr := e.stunServer("203.0.113.1")
			h := twoIfaceHost(e)
			p := e.agent("p", h, true, func(c *Config) {
				c.Policy = tc.pol
				c.Servers = []Server{{URLs: []string{"stun:" + stunAddr.String()}}}
			})
			gatherOnly(e, p)
			got := candTypes(p.cands)
			if len(got) != len(tc.want) {
				t.Fatalf("candidates %v want %v", got, tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Fatalf("candidates %v want %v", got, tc.want)
				}
			}
			for _, c := range p.cands {
				s := c.String()
				if c.Type == Host {
					ok := false
					for _, a := range tc.addr {
						ok = ok || c.Addr.Addr().String() == a
					}
					if !ok {
						t.Errorf("host candidate %s not allowed", s)
					}
				}
				if c.Type == ServerReflexive && tc.pol.IPHandling != rtc.AllInterfaces && !strings.Contains(s, "raddr 0.0.0.0 rport 0") {
					t.Errorf("srflx leaks the related address: %s", s)
				}
				if strings.Contains(s, "10.9.0.2") && tc.pol.IPHandling != rtc.AllInterfaces && tc.pol.IPHandling != rtc.DefaultRouteAndPrivate {
					t.Errorf("private address leaked: %s", s)
				}
				if tc.pol.MDNSHost && strings.Contains(s, "10.9.0.2") {
					t.Errorf("mDNS policy leaked the address: %s", s)
				}
			}
		})
	}
}

func TestPolicyProxiedOnly(t *testing.T) {
	e := newEnv(t, 4)
	stunAddr := e.stunServer("203.0.113.1")
	h := e.host(nil, "p", "198.51.100.10", time.Millisecond)
	cn := &countingNet{Net: h}
	p := e.agent("p", h, true, func(c *Config) {
		c.Net = cn
		c.Policy = rtc.Policy{IPHandling: rtc.ProxiedOnly}
		c.Servers = []Server{{URLs: []string{"stun:" + stunAddr.String(), "turn:198.51.100.99:3478"}, Username: "u", Credential: "p"}}
	})
	gatherOnly(e, p)
	if len(cn.udp) != 0 {
		t.Fatalf("proxied-only mode opened UDP sockets: %v", cn.udp)
	}
	if len(p.cands) != 0 {
		t.Fatalf("candidates %v", p.cands)
	}
	found := false
	for _, w := range p.warns {
		found = found || strings.Contains(w, "no TURN server over TCP or TLS")
	}
	if !found {
		t.Fatalf("no warning about the missing TCP/TLS TURN server: %v", p.warns)
	}
}

func TestPolicyServers(t *testing.T) {
	e := newEnv(t, 5)
	h := e.host(nil, "p", "198.51.100.10", time.Millisecond)
	e.w.AddDNS("stun.blocked.example", addr("203.0.113.5"))
	e.w.AddDNS("stun.rebind.example", addr("10.0.0.1"))
	cn := &countingNet{Net: h}
	var blocked []string
	p := e.agent("p", h, true, func(c *Config) {
		c.Net = cn
		c.Policy.Block = func(host string, port uint16, kind string) bool {
			blocked = append(blocked, kind+" "+host)
			return host == "stun.blocked.example" || host == "10.0.0.1"
		}
		c.Servers = []Server{{URLs: []string{
			"stun:stun.blocked.example",
			"stun:stun.rebind.example", // resolves to a blocked (private) address
			"stun:203.0.113.9:25",      // bad port
			"stun:169.254.169.254",     // metadata
			"stun:127.0.0.1",           // loopback
		}}}
	})
	gatherOnly(e, p)
	for _, r := range cn.resolved {
		if r == "stun.blocked.example" {
			t.Errorf("blocked name was resolved")
		}
	}
	// Nothing but host candidates: every server was refused.
	if got := candTypes(p.cands); got["udp/srflx"] != 0 {
		t.Fatalf("srflx from a refused server: %v", got)
	}
	if len(p.warns) < 4 {
		t.Fatalf("warnings %v", p.warns)
	}
}

func TestRemoteCandidatePolicy(t *testing.T) {
	e := newEnv(t, 6)
	h := e.host(nil, "p", "198.51.100.10", time.Millisecond)
	p := e.agent("p", h, true, func(c *Config) {
		c.Limits.MaxRemoteCandidates = 10
		c.Policy.Block = func(host string, port uint16, kind string) bool { return host == "192.0.2.66" }
	})
	p.a.SetRemote("rmte", "remotepasswordremotepassword", false)
	p.a.Gather()
	for _, s := range []string{
		"candidate:1 1 udp 1 127.0.0.1 5000 typ host",
		"candidate:1 1 udp 1 169.254.169.254 5000 typ host",
		"candidate:1 1 udp 1 192.0.2.1 0 typ host",
		"candidate:1 1 tcp 1 192.0.2.1 25 typ host tcptype passive",
		"candidate:1 1 udp 1 192.0.2.66 5000 typ host",
		"candidate:1 1 udp 1 224.0.0.1 5000 typ host",
		"candidate:1 1 udp 1 0.0.0.0 5000 typ host",
	} {
		c, err := ParseCandidate(s)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.a.AddRemoteCandidate(c); !errors.Is(err, rtc.ErrPolicy) {
			t.Errorf("%s: %v, want ErrPolicy", s, err)
		}
	}
	// Stale generation: ignored without error.
	c, _ := ParseCandidate("candidate:1 1 udp 1 192.0.2.1 5000 typ host ufrag old1")
	if err := p.a.AddRemoteCandidate(c); err != nil || len(p.a.cur.remotes) != 0 {
		t.Fatalf("stale candidate: %v", err)
	}
	// The cap counts refused-by-cap candidates too and warns once.
	var lastErr error
	for i := 0; i < 20; i++ {
		c, _ := ParseCandidate("candidate:1 1 udp 1 192.0.2.1 " + itoa(5000+i) + " typ host")
		lastErr = p.a.AddRemoteCandidate(c)
	}
	if !errors.Is(lastErr, rtc.ErrBudget) || len(p.a.cur.remotes) != 10 {
		t.Fatalf("cap: %v, %d remotes", lastErr, len(p.a.cur.remotes))
	}
	// Pairs are bounded too.
	if len(p.a.cur.pairs) > p.a.lim.MaxCandidatePairs {
		t.Fatalf("%d pairs", len(p.a.cur.pairs))
	}
}

func itoa(i int) string {
	b := []byte{}
	if i == 0 {
		return "0"
	}
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

func TestPairCap(t *testing.T) {
	e := newEnv(t, 8)
	h := e.host(nil, "p", "198.51.100.10", time.Millisecond)
	p := e.agent("p", h, true, func(c *Config) { c.Limits.MaxCandidatePairs = 5 })
	p.a.SetRemote("rmte", "remotepasswordremotepassword", false)
	p.a.Gather()
	for i := 0; i < 50; i++ {
		c, _ := ParseCandidate("candidate:1 1 udp " + itoa(1000+i) + " 192.0.2.1 " + itoa(5000+i) + " typ host")
		p.a.AddRemoteCandidate(c)
	}
	if n := len(p.a.cur.pairs); n != 5 {
		t.Fatalf("%d pairs", n)
	}
	// The kept pairs are the highest-priority ones.
	for _, q := range p.a.cur.pairs {
		if q.remote.c.Priority < 1045 {
			t.Fatalf("kept low-priority pair %d", q.remote.c.Priority)
		}
	}
}

// Pacing: one new check per Ta across the agent.
func TestCheckPacing(t *testing.T) {
	e := newEnv(t, 9)
	h := e.host(nil, "p", "198.51.100.10", time.Millisecond)
	p := e.agent("p", h, true, nil)
	p.a.SetRemote("rmte", "remotepasswordremotepassword", false)
	p.a.Gather()
	for i := 0; i < 40; i++ {
		c, _ := ParseCandidate("candidate:1 1 udp " + itoa(1000+i) + " 192.0.2.1 " + itoa(5000+i) + " typ host")
		p.a.AddRemoteCandidate(c)
	}
	e.run([]*peer{p}, 200*time.Millisecond, nil)
	var first uint64
	for _, ps := range p.a.Stats().Pairs {
		if ps.RequestsSent > 0 {
			first++
		}
	}
	// 200 ms / 20 ms = 10 (+1 at t=0).
	if first < 9 || first > 11 {
		t.Fatalf("%d pairs checked in 200 ms", first)
	}
}
