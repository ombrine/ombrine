package pc

import (
	"net"
	"net/netip"
)

// The one direct socket call of the production Net outside netload: a
// UDP connect that only looks up the route (it sends nothing). Kept in
// its own file so netload's TestNoResolverBypass can allow exactly this
// and still scan netreal.go's dials.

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
