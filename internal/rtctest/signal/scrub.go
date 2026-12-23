package signal

import (
	"fmt"
	"net/netip"
	"strings"
)

// ScrubSDP replaces every IP address in c=, a=candidate and a=rtcp lines
// by an address from the documentation ranges (192.0.2.0/24, then
// 198.51.100.0/24; 2001:db8::/32), consistently within one SDP (the same
// input address always maps to the same output). Unspecified addresses
// (0.0.0.0, ::) and addresses already in documentation ranges are kept;
// mDNS names are kept. Line endings are preserved byte for byte.
func ScrubSDP(sdp string) string {
	m := map[netip.Addr]netip.Addr{}
	var n4, n6 int
	mapAddr := func(a netip.Addr) netip.Addr {
		a = a.Unmap()
		if a.IsUnspecified() || IsDocAddr(a) {
			return a
		}
		if r, ok := m[a]; ok {
			return r
		}
		var r netip.Addr
		if a.Is4() {
			n4++
			if n4 <= 254 {
				r = netip.AddrFrom4([4]byte{192, 0, 2, byte(n4)})
			} else {
				r = netip.AddrFrom4([4]byte{198, 51, 100, byte(1 + (n4-255)%254)})
			}
		} else {
			n6++
			r = netip.MustParseAddr(fmt.Sprintf("2001:db8::%x", n6))
		}
		m[a] = r
		return r
	}
	lines := strings.SplitAfter(sdp, "\n")
	for i, ln := range lines {
		body := strings.TrimRight(ln, "\r\n")
		end := ln[len(body):]
		if !(strings.HasPrefix(body, "c=") || strings.HasPrefix(body, "a=candidate:") || strings.HasPrefix(body, "a=rtcp:")) {
			continue
		}
		f := strings.Split(body, " ")
		changed := false
		for j, tok := range f {
			t := tok
			if j == 0 {
				// "c=IN" / "a=candidate:..." / "a=rtcp:9": never an address.
				continue
			}
			a, err := netip.ParseAddr(t)
			if err != nil {
				continue
			}
			f[j] = mapAddr(a).String()
			changed = true
		}
		if changed {
			lines[i] = strings.Join(f, " ") + end
		}
	}
	return strings.Join(lines, "")
}

// IsDocAddr reports whether a is in a documentation range (RFC 5737,
// RFC 3849).
func IsDocAddr(a netip.Addr) bool {
	for _, p := range docPrefixes {
		if p.Contains(a.Unmap()) {
			return true
		}
	}
	return false
}

var docPrefixes = []netip.Prefix{
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("2001:db8::/32"),
}
