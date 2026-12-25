package pc

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"browser/netload"
	"browser/rtc"
	"browser/rtc/mdns"
)

// SystemNet returns the process's real network for peer connections
// (engine.SetRTCNet). It reports every up interface and marks the one
// carrying the default route; rtc/ice applies the per-connection Policy
// (IP handling mode, loopback, blocked destinations). It also implements
// mdns.MulticastNet, so the process-wide mDNS responder can be opened on
// it.
func SystemNet() rtc.Net { return systemNet{MulticastNet: mdns.SystemMulticast()} }

type systemNet struct {
	mdns.MulticastNet
	// Stream connections (TURN/TCP, TURN/TLS, proxies) go through dial,
	// netload.DialContext by default (the profile's DNS policy), never a
	// dialer of their own; proxy picks the user's proxy for a
	// destination (envProxy by default). Tests set both.
	dial  netload.DialFunc
	proxy func(netip.AddrPort) (*url.URL, error)
	roots *x509.CertPool // nil: the system roots
}

var _ mdns.MulticastNet = systemNet{}

// maxInterfaces bounds what Interfaces reports (hosts with hundreds of
// container veths).
const maxInterfaces = 64

// writeWait is how long a UDP write may wait for socket buffer space
// before the datagram is dropped (PacketConn.WriteTo never blocks the
// transport loop for longer).
const writeWait = 2 * time.Millisecond

func (systemNet) Interfaces() ([]rtc.Interface, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	def4, def6 := defaultSource("udp4", "192.0.2.1:9"), defaultSource("udp6", "[2001:db8::1]:9")
	var out []rtc.Interface
	for _, ifc := range ifs {
		if len(out) >= maxInterfaces {
			break
		}
		if ifc.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		ri := rtc.Interface{Name: ifc.Name, Kind: interfaceKind(ifc)}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(ipn.IP)
			if !ok {
				continue
			}
			ip = ip.Unmap()
			ones, _ := ipn.Mask.Size()
			ri.Addrs = append(ri.Addrs, netip.PrefixFrom(ip, ones))
			if (def4.IsValid() && ip == def4) || (def6.IsValid() && ip == def6) {
				ri.Default = true
			}
			if len(ri.Addrs) >= 16 {
				break
			}
		}
		if len(ri.Addrs) == 0 {
			continue
		}
		if ri.Default {
			out = append([]rtc.Interface{ri}, out...)
		} else {
			out = append(out, ri)
		}
	}
	return out, nil
}

// interfaceKind guesses the link type from the name (network-cost hints
// and getStats networkType only).
func interfaceKind(ifc net.Interface) rtc.NetKind {
	if ifc.Flags&net.FlagLoopback != 0 {
		return rtc.NetLoopback
	}
	n := strings.ToLower(ifc.Name)
	switch {
	case strings.HasPrefix(n, "wl") || strings.HasPrefix(n, "wifi") || strings.Contains(n, "wi-fi") || strings.Contains(n, "wireless"):
		return rtc.NetWiFi
	case strings.HasPrefix(n, "tun") || strings.HasPrefix(n, "tap") || strings.HasPrefix(n, "wg") || strings.HasPrefix(n, "utun") ||
		strings.HasPrefix(n, "ppp") || strings.HasPrefix(n, "ipsec") || strings.Contains(n, "vpn"):
		return rtc.NetVPN
	case strings.HasPrefix(n, "wwan") || strings.HasPrefix(n, "rmnet") || strings.HasPrefix(n, "pdp_ip"):
		return rtc.NetCellular
	case strings.HasPrefix(n, "en") || strings.HasPrefix(n, "eth") || strings.HasPrefix(n, "ethernet"):
		return rtc.NetEthernet
	}
	return rtc.NetUnknown
}

func (systemNet) ListenUDP(local netip.AddrPort) (rtc.PacketConn, error) {
	c, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(local))
	if err != nil {
		return nil, err
	}
	return &systemPacketConn{c: c}, nil
}

type systemPacketConn struct {
	c *net.UDPConn
}

func (s *systemPacketConn) ReadFrom(p []byte) (int, netip.AddrPort, error) {
	n, from, err := s.c.ReadFromUDPAddrPort(p)
	if err != nil {
		if errors.Is(err, net.ErrClosed) {
			err = rtc.ErrClosed
		}
		return 0, netip.AddrPort{}, err
	}
	return n, netip.AddrPortFrom(from.Addr().Unmap(), from.Port()), nil
}

func (s *systemPacketConn) WriteTo(p []byte, to netip.AddrPort) (int, error) {
	_ = s.c.SetWriteDeadline(time.Now().Add(writeWait))
	if _, err := s.c.WriteToUDPAddrPort(p, to); err != nil && errors.Is(err, net.ErrClosed) {
		return 0, rtc.ErrClosed
	}
	return len(p), nil // dropped datagrams are not errors (contract)
}

func (s *systemPacketConn) LocalAddr() netip.AddrPort {
	if ua, ok := s.c.LocalAddr().(*net.UDPAddr); ok {
		ap := ua.AddrPort()
		return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	}
	return netip.AddrPort{}
}

func (s *systemPacketConn) Close() error { return s.c.Close() }

// DialTCP opens a TCP connection to remote through netload's dialer.
// When the user's proxy applies to remote (the environment's HTTPS
// proxy, as for an https URL to it, the way the page's own requests
// pick it), the connection is an HTTP CONNECT tunnel through that proxy
// (as Chromium's TURN over a proxy), else a direct connection. It never
// falls back to a direct connection: a proxy that cannot be used (an
// unsupported scheme, a refused CONNECT) fails the dial, and a dial
// marked rtc.WithProxyRequired (ProxiedOnly) fails when no proxy applies.
// local is ignored (no caller binds one: TURN/TCP and TURN/TLS only).
func (n systemNet) DialTCP(ctx context.Context, local netip.Addr, remote netip.AddrPort) (net.Conn, error) {
	return n.dialStream(ctx, remote)
}

// DialTLS is DialTCP with TLS to serverName over the connection (or the
// tunnel), with normal certificate verification.
func (n systemNet) DialTLS(ctx context.Context, remote netip.AddrPort, serverName string) (net.Conn, error) {
	c, err := n.dialStream(ctx, remote)
	if err != nil {
		return nil, err
	}
	tc := tls.Client(c, browserTLS(serverName, n.roots))
	if err := tc.HandshakeContext(ctx); err != nil {
		c.Close()
		return nil, err
	}
	return tc, nil
}

// browserTLS is the browser's TLS client configuration (the ClientHello
// of page loads: netload.NewTLSConfig) for serverName, with roots (nil:
// the system's).
func browserTLS(serverName string, roots *x509.CertPool) *tls.Config {
	c := netload.NewTLSConfig()
	c.ServerName, c.RootCAs = serverName, roots
	return c
}

// ErrProxyRequired is returned for a dial that must go through a proxy
// (rtc.WithProxyRequired) when none applies to the destination.
var ErrProxyRequired = errors.New("rtc: a proxy is required and none applies to this destination")

// maxProxyHead bounds a proxy's CONNECT response head.
const maxProxyHead = 8 << 10

func (n systemNet) dialStream(ctx context.Context, remote netip.AddrPort) (net.Conn, error) {
	if !remote.IsValid() || remote.Port() == 0 || remote.Addr().Zone() != "" {
		return nil, errors.New("rtc: invalid address")
	}
	remote = netip.AddrPortFrom(remote.Addr().Unmap(), remote.Port())
	proxy, dial := n.proxy, n.dial
	if proxy == nil {
		proxy = envProxy
	}
	if dial == nil {
		dial = netload.DialContext
	}
	pu, err := proxy(remote)
	if err != nil {
		return nil, fmt.Errorf("rtc: proxy: %w", err) // never direct instead
	}
	if pu == nil {
		if rtc.ProxyRequired(ctx) {
			return nil, ErrProxyRequired
		}
		return dial(ctx, "tcp", remote.String())
	}
	return connectTunnel(ctx, dial, pu, remote.String(), n.roots)
}

// validProxyHost restricts hostnames sent in an HTTP CONNECT request line to
// printable non-control ASCII excluding ':' and URI delimiters.
func validProxyHost(host string) bool {
	if host == "" || len(host) > 255 {
		return false
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		if c <= 0x20 || c >= 0x7f {
			return false
		}
		switch c {
		case ':', '/', '@', '?', '#', '[', ']', '\\':
			return false
		}
	}
	return true
}

// DialProxiedHost implements rtc.ProxyHostDialer: opens an HTTP CONNECT tunnel
// directly to host:port through the user's proxy without performing a local
// DNS lookup (preventing DNS leaks in ProxiedOnly mode), and wraps TLS when
// useTLS is true.
func (n systemNet) DialProxiedHost(ctx context.Context, host string, port uint16, useTLS bool) (net.Conn, error) {
	if port == 0 || !validProxyHost(host) {
		return nil, errors.New("rtc: invalid host")
	}
	dial := n.dial
	if dial == nil {
		dial = netload.DialContext
	}
	target := net.JoinHostPort(host, fmt.Sprintf("%d", port))
	var pu *url.URL
	var err error
	if n.proxy != nil {
		// Test proxy override expects an AddrPort; pass an unspecified AddrPort
		// when no IP was resolved so test hooks still apply.
		pu, err = n.proxy(netip.AddrPortFrom(netip.IPv4Unspecified(), port))
	} else {
		pu, err = http.ProxyFromEnvironment(&http.Request{URL: &url.URL{Scheme: "https", Host: target}})
	}
	if err != nil {
		return nil, fmt.Errorf("rtc: proxy: %w", err)
	}
	if pu == nil {
		return nil, ErrProxyRequired
	}
	c, err := connectTunnel(ctx, dial, pu, target, n.roots)
	if err != nil {
		return nil, err
	}
	if !useTLS {
		return c, nil
	}
	tc := tls.Client(c, browserTLS(host, n.roots))
	if err := tc.HandshakeContext(ctx); err != nil {
		c.Close()
		return nil, err
	}
	return tc, nil
}

// envProxy is the user's proxy for remote: the environment's, for an
// https URL to it (engine's proxied() asks the same for the page).
func envProxy(remote netip.AddrPort) (*url.URL, error) {
	return http.ProxyFromEnvironment(&http.Request{URL: &url.URL{Scheme: "https", Host: remote.String()}})
}

// connectTunnel opens an HTTP CONNECT tunnel to target through the
// proxy pu (http or https; netload's WebSocket tunnel does the same).
// The response head is read byte by byte (bounded), so nothing of the
// tunnelled stream is consumed.
func connectTunnel(ctx context.Context, dial netload.DialFunc, pu *url.URL, target string, roots *x509.CertPool) (net.Conn, error) {
	scheme := strings.ToLower(pu.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("rtc: unsupported proxy scheme %q", pu.Scheme)
	}
	port := pu.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[scheme]
	}
	c, err := dial(ctx, "tcp", net.JoinHostPort(pu.Hostname(), port))
	if err != nil {
		return nil, fmt.Errorf("rtc: proxy: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			c.Close()
		}
	}()
	raw := c
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	if dl, has := ctx.Deadline(); has {
		_ = c.SetDeadline(dl)
	}
	if scheme == "https" {
		tc := tls.Client(c, browserTLS(pu.Hostname(), roots))
		if err := tc.HandshakeContext(ctx); err != nil {
			return nil, fmt.Errorf("rtc: proxy: %w", err)
		}
		c = tc
	}
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if pu.User != nil {
		pw, _ := pu.User.Password()
		req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(pu.User.Username()+":"+pw)) + "\r\n"
	}
	if _, err := io.WriteString(c, req+"\r\n"); err != nil {
		return nil, fmt.Errorf("rtc: proxy: %w", err)
	}
	head := make([]byte, 0, 256)
	var b [1]byte
	endMark := []byte("\r\n\r\n")
	for !bytes.HasSuffix(head, endMark) {
		if len(head) >= maxProxyHead {
			return nil, errors.New("rtc: proxy: CONNECT response too long")
		}
		if _, err := io.ReadFull(c, b[:]); err != nil {
			return nil, fmt.Errorf("rtc: proxy: %w", err)
		}
		head = append(head, b[0])
	}
	line, _, _ := strings.Cut(string(head), "\r\n")
	proto, rest, hasSP := strings.Cut(line, " ")
	code, _, _ := strings.Cut(rest, " ")
	if !hasSP || (proto != "HTTP/1.1" && proto != "HTTP/1.0") ||
		len(code) != 3 || code[0] != '2' ||
		code[1] < '0' || code[1] > '9' || code[2] < '0' || code[2] > '9' {
		return nil, fmt.Errorf("rtc: proxy refused the tunnel: %.64q", line)
	}
	_ = c.SetDeadline(time.Time{})
	if !stop() {
		return nil, ctx.Err()
	}
	ok = true
	return c, nil
}

func (systemNet) Resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	addrs, err := netload.LookupNetIP(ctx, host) // the profile's DNS policy
	if len(addrs) > 16 {
		addrs = addrs[:16]
	}
	for i, a := range addrs {
		addrs[i] = a.Unmap()
	}
	return addrs, err
}
