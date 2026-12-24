package pc

import (
	"net/netip"
	"net/url"

	"browser/netload"
	"browser/rtc"
)

// ProxiedNetForTest is the production Net with its stream dialer and
// proxy choice replaced (MR-1 tests). It has no multicast.
func ProxiedNetForTest(dial netload.DialFunc, proxy func(netip.AddrPort) (*url.URL, error)) rtc.Net {
	return systemNet{dial: dial, proxy: proxy}
}
