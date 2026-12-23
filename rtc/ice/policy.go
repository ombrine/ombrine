package ice

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"browser/rtc"
)

// serverURL is a parsed iceServers URL (RFC 7064, RFC 7065).
type serverURL struct {
	raw        string
	scheme     string // stun, stuns, turn, turns
	host       string // name or address literal (no brackets)
	port       uint16
	transport  string // udp, tcp (turn/turns); "" for stun
	username   string
	credential string
}

func (u serverURL) isTURN() bool { return u.scheme == "turn" || u.scheme == "turns" }

// relayProto is the client-to-server transport of a TURN URL: udp, tcp or tls.
func (u serverURL) relayProto() string {
	if u.scheme == "turns" {
		return "tls"
	}
	return u.transport
}

// parseURL parses one iceServers URL. Only stun, turn and turns are used
// (stuns is parsed and refused: like Chromium, no STUN over TLS).
func parseURL(s string) (serverURL, error) {
	u := serverURL{raw: s}
	if len(s) > 512 {
		return u, fmt.Errorf("ice: server URL too long: %w", rtc.ErrTooLarge)
	}
	i := strings.IndexByte(s, ':')
	if i <= 0 {
		return u, fmt.Errorf("ice: server URL without scheme: %w", rtc.ErrCorrupt)
	}
	u.scheme = strings.ToLower(s[:i])
	rest := s[i+1:]
	switch u.scheme {
	case "stun", "turn":
		u.port = 3478
	case "turns":
		u.port = 5349
	case "stuns":
		return u, fmt.Errorf("ice: stuns URLs: %w", rtc.ErrUnsupported)
	default:
		return u, fmt.Errorf("ice: server URL scheme %q: %w", u.scheme, rtc.ErrPolicy)
	}
	if strings.HasPrefix(rest, "//") {
		return u, fmt.Errorf("ice: server URL with authority form: %w", rtc.ErrCorrupt)
	}
	query := ""
	if q := strings.IndexByte(rest, '?'); q >= 0 {
		rest, query = rest[:q], rest[q+1:]
	}
	if u.isTURN() {
		u.transport = "udp"
		if u.scheme == "turns" {
			u.transport = "tcp"
		}
		if query != "" {
			k, v, ok := strings.Cut(query, "=")
			if !ok || strings.ToLower(k) != "transport" {
				return u, fmt.Errorf("ice: server URL query %q: %w", truncate(query, 32), rtc.ErrCorrupt)
			}
			v = strings.ToLower(v)
			if v != "udp" && v != "tcp" {
				return u, fmt.Errorf("ice: TURN transport %q: %w", truncate(v, 16), rtc.ErrUnsupported)
			}
			if u.scheme == "turns" && v == "udp" {
				return u, fmt.Errorf("ice: turns over udp (DTLS): %w", rtc.ErrUnsupported)
			}
			u.transport = v
		}
	} else if query != "" {
		return u, fmt.Errorf("ice: stun URL with a query: %w", rtc.ErrCorrupt)
	}
	host, portStr := rest, ""
	if strings.HasPrefix(rest, "[") {
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			return u, fmt.Errorf("ice: server URL bracket: %w", rtc.ErrCorrupt)
		}
		host = rest[1:end]
		after := rest[end+1:]
		if after != "" {
			if after[0] != ':' {
				return u, fmt.Errorf("ice: server URL after bracket: %w", rtc.ErrCorrupt)
			}
			portStr = after[1:]
		}
		if a, err := netip.ParseAddr(host); err != nil || !a.Is6() || a.Zone() != "" {
			return u, fmt.Errorf("ice: server URL IPv6 literal: %w", rtc.ErrCorrupt)
		}
	} else if j := strings.LastIndexByte(rest, ':'); j >= 0 {
		host, portStr = rest[:j], rest[j+1:]
	}
	if portStr != "" {
		p, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil || p == 0 {
			return u, fmt.Errorf("ice: server URL port: %w", rtc.ErrCorrupt)
		}
		u.port = uint16(p)
	}
	if host == "" || len(host) > 253 || !hostChars(host) {
		return u, fmt.Errorf("ice: server URL host: %w", rtc.ErrCorrupt)
	}
	u.host = strings.ToLower(host)
	return u, nil
}

func hostChars(s string) bool {
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '.' || ch == ':' || ch == '_') {
			return false
		}
	}
	return true
}

// badPorts is the Fetch "bad port" list (fetch.spec.whatwg.org/#port-blocking).
var badPorts = map[uint16]bool{
	0: true, 1: true, 7: true, 9: true, 11: true, 13: true, 15: true, 17: true, 19: true, 20: true,
	21: true, 22: true, 23: true, 25: true, 37: true, 42: true, 43: true, 53: true, 69: true, 77: true,
	79: true, 87: true, 95: true, 101: true, 102: true, 103: true, 104: true, 109: true, 110: true,
	111: true, 113: true, 115: true, 117: true, 119: true, 123: true, 135: true, 137: true, 139: true,
	143: true, 161: true, 179: true, 389: true, 427: true, 465: true, 512: true, 513: true, 514: true,
	515: true, 526: true, 530: true, 531: true, 532: true, 540: true, 548: true, 554: true, 556: true,
	563: true, 587: true, 601: true, 636: true, 989: true, 990: true, 993: true, 995: true, 1719: true,
	1720: true, 1723: true, 2049: true, 3659: true, 4045: true, 4190: true, 5060: true, 5061: true,
	6000: true, 6566: true, 6665: true, 6666: true, 6667: true, 6668: true, 6669: true, 6679: true,
	6697: true, 10080: true,
}

// IsBadPort reports whether port is on the Fetch bad-port list.
func IsBadPort(port uint16) bool { return badPorts[port] }

// metadataAddrs are cloud instance-metadata endpoints, refused as STUN/TURN
// servers and as remote candidates.
var metadataAddrs = []netip.Addr{
	netip.MustParseAddr("169.254.169.254"), // AWS, GCP, Azure, OpenStack
	netip.MustParseAddr("169.254.170.2"),   // AWS ECS task metadata
	netip.MustParseAddr("100.100.100.200"), // Alibaba Cloud
	netip.MustParseAddr("fd00:ec2::254"),   // AWS IPv6
}

// IsMetadataAddr reports whether a is a cloud metadata address.
func IsMetadataAddr(a netip.Addr) bool {
	a = a.Unmap()
	for _, m := range metadataAddrs {
		if a == m {
			return true
		}
	}
	return false
}

// addrRefused applies the address rules every destination shares: no
// unspecified, multicast, broadcast or metadata address; loopback only when
// the policy allows it.
func addrRefused(p *rtc.Policy, a netip.Addr) string {
	a = a.Unmap()
	switch {
	case !a.IsValid() || a.IsUnspecified():
		return "unspecified address"
	case a.IsMulticast() || a == netip.AddrFrom4([4]byte{255, 255, 255, 255}):
		return "multicast or broadcast address"
	case IsMetadataAddr(a):
		return "cloud metadata address"
	case a.IsLoopback() && !p.AllowLoopback:
		return "loopback address"
	case a.Zone() != "":
		return "zoned address"
	}
	return ""
}

// remoteRefused checks a resolved remote candidate address.
func remoteRefused(p *rtc.Policy, ap netip.AddrPort, proto string) string {
	if ap.Port() == 0 {
		return "port 0"
	}
	if why := addrRefused(p, ap.Addr()); why != "" {
		return why
	}
	if proto == "tcp" && IsBadPort(ap.Port()) {
		return "bad port"
	}
	if p.Blocked(ap.Addr().String(), ap.Port(), "candidate") {
		return "blocked by policy"
	}
	return ""
}

// serverRefused checks a STUN/TURN server destination (the name, then each
// resolved address at connect time).
func serverRefused(p *rtc.Policy, host string, a netip.Addr, port uint16, kind string) string {
	if IsBadPort(port) {
		return "bad port"
	}
	if host != "" && p.Blocked(host, port, kind) {
		return "blocked by policy"
	}
	if a.IsValid() {
		if why := addrRefused(p, a); why != "" {
			return why
		}
		if p.Blocked(a.Unmap().String(), port, kind) {
			return "blocked by policy"
		}
	}
	return ""
}

// usableLocal reports whether a local interface address may be gathered:
// never unspecified, multicast, link-local or (unless allowed) loopback.
func usableLocal(p *rtc.Policy, a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() {
		return false
	}
	if a.IsLoopback() {
		return p.AllowLoopback
	}
	if a.Is6() {
		// Deprecated site-local and IPv4-compatible/6to4/Teredo forms:
		// libwebrtc skips them too.
		for _, p := range skipV6 {
			if p.Contains(a) {
				return false
			}
		}
	}
	return true
}

var (
	skipV6 = []netip.Prefix{
		netip.MustParsePrefix("fec0::/10"), // site-local (deprecated)
		netip.MustParsePrefix("2002::/16"), // 6to4
		netip.MustParsePrefix("2001::/32"), // Teredo
		netip.MustParsePrefix("::/96"),     // IPv4-compatible
	}
	cgnat = netip.MustParsePrefix("100.64.0.0/10")
)

// isPublic reports whether a is a public (globally routable) address, for
// the DefaultRoutePublicOnly mode.
func isPublic(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && !cgnat.Contains(a)
}
