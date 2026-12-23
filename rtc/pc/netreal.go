package pc

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"strings"
	"time"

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

// defaultSource returns the local address the OS would use toward a
// destination routed through the default route (a documentation-range
// address; a UDP connect only looks up the route and sends nothing).
func defaultSource(network, dst string) netip.Addr {
	c, err := net.Dial(network, dst)
	if err != nil {
		return netip.Addr{}
	}
	defer c.Close()
	if ua, ok := c.LocalAddr().(*net.UDPAddr); ok {
		return ua.AddrPort().Addr().Unmap()
	}
	return netip.Addr{}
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

func (systemNet) DialTCP(ctx context.Context, local netip.Addr, remote netip.AddrPort) (net.Conn, error) {
	d := net.Dialer{}
	if local.IsValid() {
		d.LocalAddr = &net.TCPAddr{IP: local.AsSlice(), Zone: local.Zone()}
	}
	return d.DialContext(ctx, "tcp", remote.String())
}

func (systemNet) DialTLS(ctx context.Context, remote netip.AddrPort, serverName string) (net.Conn, error) {
	d := tls.Dialer{Config: &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}}
	return d.DialContext(ctx, "tcp", remote.String())
}

func (systemNet) Resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if len(addrs) > 16 {
		addrs = addrs[:16]
	}
	for i, a := range addrs {
		addrs[i] = a.Unmap()
	}
	return addrs, err
}
