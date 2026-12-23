package rtc

// Policy is the network policy of one peer connection, recomputed at
// gathering time (a permission grant may have changed it). See the design's
// "Network policy for ICE, STUN and TURN (BG-02)".
type Policy struct {
	IPHandling IPHandling
	// MDNSHost replaces host candidate addresses by <uuid>.local names.
	MDNSHost bool
	// RelayOnly is iceTransportPolicy "relay".
	RelayOnly bool
	// AllowLoopback permits loopback addresses (tests and loopback
	// documents only).
	AllowLoopback bool
	// Block reports whether a destination is refused: content blocker
	// (kind "webrtc"), Fetch bad ports, cloud metadata addresses, private
	// address space named by a public document. host is a name or an
	// address literal; kind is "stun", "turn", "candidate". Nil blocks
	// nothing.
	Block func(host string, port uint16, kind string) bool
}

// IPHandling selects which local addresses ICE may use (RFC 8828 modes).
type IPHandling int

// IP handling modes. The zero value is the most private direct mode the
// browser uses without capture permission.
const (
	// DefaultRouteAndPrivate is RFC 8828 mode 2: the default route only,
	// plus its private address (published as an mDNS name when MDNSHost).
	DefaultRouteAndPrivate IPHandling = iota
	// AllInterfaces is mode 1: every interface (granted when the
	// top-level origin holds camera or microphone permission).
	AllInterfaces
	// DefaultRoutePublicOnly is mode 3: the default route, public
	// addresses only (no host candidates for private addresses).
	DefaultRoutePublicOnly
	// ProxiedOnly is mode 4: no direct UDP; TURN over TCP/TLS (through
	// the proxy when one is configured) only.
	ProxiedOnly
)

func (h IPHandling) String() string {
	switch h {
	case AllInterfaces:
		return "all-interfaces"
	case DefaultRoutePublicOnly:
		return "default-route-public-only"
	case ProxiedOnly:
		return "proxied-only"
	}
	return "default-route-and-private"
}

// Blocked reports whether p refuses the destination.
func (p *Policy) Blocked(host string, port uint16, kind string) bool {
	return p != nil && p.Block != nil && p.Block(host, port, kind)
}
