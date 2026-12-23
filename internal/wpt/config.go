//go:build linux

package wpt

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
)

// Host names WPT expects (tools/serve/serve.py ConfigBuilder defaults).
const (
	BrowserHost = "web-platform.test"
	AltHost     = "not-web-platform.test"
)

// subdomains are WPT's valid subdomain labels (serve.py _subdomains); the
// served set is their products up to depth 2, as in serve.py.
var subdomainLabels = []string{"www", "www1", "www2", "天気の良い日", "élève"}

// punycode forms of the non-ASCII labels (IDNA, matching the WPT certs).
var subdomainASCII = map[string]string{
	"天気の良い日": "xn--n8j6ds53lwwkrqhv28a",
	"élève":  "xn--lve-6lad",
}

func asciiLabel(s string) string {
	if a, ok := subdomainASCII[s]; ok {
		return a
	}
	return s
}

// Ports are the server's listening ports by scheme, in WPT's
// config["ports"] shape: ports[http][0] is the primary HTTP port.
type Ports struct {
	HTTP  []int
	HTTPS []int
}

// hostConfig answers {{host}}, {{domains[..]}}, {{hosts[..][..]}} and
// {{ports[..][..]}} substitutions.
type hostConfig struct {
	ports Ports
}

// domains returns all_domains[alt]: subdomain label -> host name.
// alt is "" (web-platform.test) or "alt" (not-web-platform.test).
func (hc *hostConfig) domains(alt string) map[string]string {
	base := BrowserHost
	if alt == "alt" {
		base = AltHost
	}
	m := map[string]string{"": base}
	for _, a := range subdomainLabels {
		m[a] = asciiLabel(a) + "." + base
		for _, b := range subdomainLabels {
			m[a+"."+b] = asciiLabel(a) + "." + asciiLabel(b) + "." + base
		}
	}
	m["nonexistent"] = "nonexistent." + base
	m["nonexistent.nonexistent"] = "nonexistent.nonexistent." + base
	return m
}

// isWPTHost reports whether host is one of the names the server answers
// for (any subdomain of the two base hosts, except nonexistent ones).
func isWPTHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	if h == BrowserHost || h == AltHost || h == "localhost" {
		return true
	}
	if !strings.HasSuffix(h, "."+BrowserHost) && !strings.HasSuffix(h, "."+AltHost) {
		return false
	}
	for _, lab := range strings.Split(h, ".") {
		if lab == "nonexistent" {
			return false
		}
	}
	return true
}

var errNoSuchHost = errors.New("wpt: no such host")

// LookupIP resolves the WPT host names to loopback without touching
// /etc/hosts or DNS. Other names fail.
func LookupIP(_ context.Context, host string) ([]netip.Addr, error) {
	if isWPTHost(host) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	return nil, &net.DNSError{Err: errNoSuchHost.Error(), Name: host, IsNotFound: true}
}
