package ice

import (
	"fmt"
	"hash/crc32"
	"net/netip"
	"strconv"
	"strings"

	"browser/rtc"
)

// MaxCandidateLen bounds a candidate attribute from the page.
const MaxCandidateLen = 1024

// Type preferences (libwebrtc's values, RFC 8445 5.1.2.2 and RFC 6544).
const (
	prefHost      = 126
	prefPrflx     = 110
	prefSrflx     = 100
	prefPrflxTCP  = 80
	prefHostTCP   = 90
	prefRelayUDP  = 2
	prefRelayTCP  = 1
	prefRelayTLS  = 0
	componentRTP  = 1
	discardPort   = 9 // RFC 6544: port of active TCP candidates
	maxFoundation = 32
)

func badCand(what string) error { return fmt.Errorf("ice: candidate: %s: %w", what, rtc.ErrCorrupt) }

// ParseCandidate parses the value of an a=candidate attribute (with or
// without the "candidate:" prefix). A host name other than a UUID-shaped
// ".local" mDNS name is refused with rtc.ErrPolicy (never looked up).
func ParseCandidate(attr string) (Candidate, error) {
	var c Candidate
	if len(attr) > MaxCandidateLen {
		return c, fmt.Errorf("ice: candidate longer than %d bytes: %w", MaxCandidateLen, rtc.ErrTooLarge)
	}
	if strings.ContainsAny(attr, "\r\n\x00") {
		return c, badCand("control character")
	}
	attr = strings.TrimSpace(attr)
	attr = strings.TrimPrefix(attr, "a=")
	if len(attr) >= 10 && strings.EqualFold(attr[:10], "candidate:") {
		attr = attr[10:]
	}
	f := strings.Fields(attr)
	if len(f) < 8 || len(f) > 40 {
		return c, badCand("field count")
	}
	c.Foundation = f[0]
	if len(c.Foundation) == 0 || len(c.Foundation) > maxFoundation || !iceChars(c.Foundation) {
		return c, badCand("foundation")
	}
	comp, err := strconv.Atoi(f[1])
	if err != nil || comp < 1 || comp > 256 {
		return c, badCand("component")
	}
	c.Component = comp
	c.Protocol = strings.ToLower(f[2])
	if c.Protocol != "udp" && c.Protocol != "tcp" {
		return c, fmt.Errorf("ice: candidate transport %q: %w", f[2], rtc.ErrUnsupported)
	}
	prio, err := strconv.ParseUint(f[3], 10, 32)
	if err != nil || prio == 0 {
		return c, badCand("priority")
	}
	c.Priority = uint32(prio)
	port, err := strconv.ParseUint(f[5], 10, 16)
	if err != nil {
		return c, badCand("port")
	}
	if a, err := netip.ParseAddr(f[4]); err == nil {
		if a.Zone() != "" {
			return c, badCand("zoned address")
		}
		c.Addr = netip.AddrPortFrom(a.Unmap(), uint16(port))
	} else {
		name := strings.ToLower(f[4])
		if !IsMDNSName(name) {
			return c, fmt.Errorf("ice: candidate host name %q is not an mDNS name: %w", truncate(f[4], 64), rtc.ErrPolicy)
		}
		c.Host = name
		c.Addr = netip.AddrPortFrom(netip.Addr{}, uint16(port))
	}
	if f[6] != "typ" {
		return c, badCand("missing typ")
	}
	switch f[7] {
	case "host":
		c.Type = Host
	case "srflx":
		c.Type = ServerReflexive
	case "prflx":
		c.Type = PeerReflexive
	case "relay":
		c.Type = Relay
	default:
		return c, badCand("type")
	}
	for i := 8; i+1 < len(f); i += 2 {
		k, v := f[i], f[i+1]
		switch k {
		case "raddr":
			if a, err := netip.ParseAddr(v); err == nil {
				c.RelAddr = netip.AddrPortFrom(a.Unmap(), c.RelAddr.Port())
			}
		case "rport":
			if p, err := strconv.ParseUint(v, 10, 16); err == nil {
				c.RelAddr = netip.AddrPortFrom(c.RelAddr.Addr(), uint16(p))
			}
		case "tcptype":
			switch v {
			case "active", "passive", "so":
				c.TCPType = v
			default:
				return c, badCand("tcptype")
			}
		case "generation":
			if g, err := strconv.ParseUint(v, 10, 31); err == nil {
				c.Generation = int(g)
			}
		case "ufrag":
			if len(v) <= 256 && iceChars(v) {
				c.Ufrag = v
			}
		case "network-id":
			if n, err := strconv.ParseUint(v, 10, 31); err == nil {
				c.NetworkID = int(n)
			}
		case "network-cost":
			if n, err := strconv.ParseUint(v, 10, 31); err == nil {
				c.NetworkCost = int(n)
			}
		}
	}
	if c.Protocol == "tcp" && c.TCPType == "" {
		c.TCPType = "passive" // RFC 6544 default is undefined; libwebrtc assumes passive
	}
	return c, nil
}

// String formats the candidate in the RTCIceCandidate.candidate form
// ("candidate:<foundation> 1 udp ..."); ParseCandidate accepts it with or
// without the "candidate:" prefix (an a= line value has none). An mDNS
// candidate prints its name, never an address.
func (c Candidate) String() string {
	var b strings.Builder
	comp := c.Component
	if comp == 0 {
		comp = componentRTP
	}
	proto := c.Protocol
	if proto == "" {
		proto = "udp"
	}
	addr := c.Host
	if addr == "" {
		addr = c.Addr.Addr().String()
	}
	fmt.Fprintf(&b, "candidate:%s %d %s %d %s %d typ %s", c.Foundation, comp, proto, c.Priority, addr, c.Addr.Port(), c.Type)
	if c.Type != Host && c.RelAddr.Addr().IsValid() {
		fmt.Fprintf(&b, " raddr %s rport %d", c.RelAddr.Addr(), c.RelAddr.Port())
	}
	if proto == "tcp" && c.TCPType != "" {
		fmt.Fprintf(&b, " tcptype %s", c.TCPType)
	}
	fmt.Fprintf(&b, " generation %d", c.Generation)
	if c.Ufrag != "" {
		fmt.Fprintf(&b, " ufrag %s", c.Ufrag)
	}
	if c.NetworkID != 0 {
		fmt.Fprintf(&b, " network-id %d", c.NetworkID)
	}
	if c.NetworkCost != 0 {
		fmt.Fprintf(&b, " network-cost %d", c.NetworkCost)
	}
	return b.String()
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// iceChars reports whether s uses only ice-char (ALPHA / DIGIT / "+" / "/").
func iceChars(s string) bool {
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '+' || ch == '/') {
			return false
		}
	}
	return true
}

// IsMDNSName reports whether name is a UUID-shaped ".local" name (the only
// host names accepted in remote candidates, RFC 8839 / mDNS ICE draft).
func IsMDNSName(name string) bool {
	if !strings.HasSuffix(name, ".local") {
		return false
	}
	u := strings.TrimSuffix(name, ".local")
	if len(u) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		ch := u[i]
		switch i {
		case 8, 13, 18, 23:
			if ch != '-' {
				return false
			}
		default:
			if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f' || ch >= 'A' && ch <= 'F') {
				return false
			}
		}
	}
	return true
}

// priority computes the RFC 8445 candidate priority.
func priority(typePref, localPref int) uint32 {
	return uint32(typePref)<<24 | uint32(localPref&0xffff)<<8 | uint32(256-componentRTP)
}

// pairPriority is RFC 8445 6.1.2.3.
func pairPriority(controlling bool, local, remote uint32) uint64 {
	g, d := uint64(local), uint64(remote)
	if !controlling {
		g, d = d, g
	}
	lo, hi := min(g, d), max(g, d)
	p := lo<<32 | hi<<1
	if g > d {
		p |= 1
	}
	return p
}

// foundation derives a stable numeric foundation from what RFC 8445 5.1.1.3
// says candidates sharing it have in common.
func foundation(typ CandidateType, proto string, base netip.Addr, server string) string {
	h := crc32.NewIEEE()
	fmt.Fprintf(h, "%d|%s|%s|%s", typ, proto, base, server)
	return strconv.FormatUint(uint64(h.Sum32()), 10)
}
