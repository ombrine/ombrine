package rtc

import (
	"context"
	"net"
	"net/netip"
)

// Net is the only way rtc code touches the network. The real
// implementation is in rtc/pc (netreal.go, policy checks included); tests
// use internal/rtctest/vnet.
//
// Implementations must be goroutine-safe.
type Net interface {
	// Interfaces lists the usable interfaces, already filtered by Policy
	// (no loopback unless AllowLoopback; default route first).
	Interfaces() ([]Interface, error)
	// ListenUDP opens a UDP socket. An unspecified address binds the
	// default interface; port 0 picks an ephemeral port.
	ListenUDP(local netip.AddrPort) (PacketConn, error)
	// DialTCP opens a TCP connection (ICE-TCP active candidates, TURN/TCP).
	// An invalid local address lets the implementation choose. The real
	// Net tunnels through the user's proxy when one applies, and fails a
	// dial marked WithProxyRequired rather than connecting directly
	// (DialTLS too).
	DialTCP(ctx context.Context, local netip.Addr, remote netip.AddrPort) (net.Conn, error)
	// DialTLS opens a TLS connection with normal certificate and host name
	// verification against serverName (TURN/TLS).
	DialTLS(ctx context.Context, remote netip.AddrPort, serverName string) (net.Conn, error)
	// Resolve looks up a STUN/TURN server name. It is never used for
	// candidate addresses (those are literals or mDNS names).
	Resolve(ctx context.Context, host string) ([]netip.Addr, error)
}

// ProxyHostDialer is an optional interface implemented by an rtc.Net that can
// open proxied TCP/TLS tunnels by hostname without local DNS resolution
// (preventing DNS leaks in ProxiedOnly mode).
type ProxyHostDialer interface {
	DialProxiedHost(ctx context.Context, host string, port uint16, useTLS bool) (net.Conn, error)
}

type proxyRequiredKey struct{}

// WithProxyRequired marks the dials made with ctx as ones that must go
// through the user's proxy (IPHandling ProxiedOnly): a Net fails them
// rather than connecting directly when no proxy applies.
func WithProxyRequired(ctx context.Context) context.Context {
	return context.WithValue(ctx, proxyRequiredKey{}, true)
}

// ProxyRequired reports whether ctx carries WithProxyRequired.
func ProxyRequired(ctx context.Context) bool {
	v, _ := ctx.Value(proxyRequiredKey{}).(bool)
	return v
}

// PacketConn is a UDP socket.
type PacketConn interface {
	// ReadFrom blocks until a datagram arrives or the socket is closed
	// (then it returns ErrClosed). A datagram longer than p is truncated
	// and reported with n == len(p); callers drop such datagrams.
	ReadFrom(p []byte) (n int, from netip.AddrPort, err error)
	// WriteTo never blocks: when the send buffer is full the datagram is
	// dropped and counted, and WriteTo still returns len(p), nil.
	WriteTo(p []byte, to netip.AddrPort) (int, error)
	LocalAddr() netip.AddrPort
	Close() error
}

// Interface is one network interface.
type Interface struct {
	Name    string
	Addrs   []netip.Prefix
	Default bool // carries the default route
	Kind    NetKind
}

// NetKind is the link type of an interface (ICE network-cost hints and the
// RTCIceCandidate networkType of getStats).
type NetKind int

// Interface kinds.
const (
	NetUnknown NetKind = iota
	NetEthernet
	NetWiFi
	NetVPN
	NetCellular
	NetLoopback
)

func (k NetKind) String() string {
	switch k {
	case NetEthernet:
		return "ethernet"
	case NetWiFi:
		return "wifi"
	case NetVPN:
		return "vpn"
	case NetCellular:
		return "cellular"
	case NetLoopback:
		return "loopback"
	}
	return "unknown"
}
