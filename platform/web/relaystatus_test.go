package web

import (
	"errors"
	"net"
	"os"
	"strings"
	"testing"
)

func TestParseStatus(t *testing.T) {
	if ok, err := parseStatus("ok", "h"); !ok || err != nil {
		t.Fatalf("ok: %v %v", ok, err)
	}
	ok, err := parseStatus("err 4001 relay: DNS lookup of hckrnews.com failed (DNS server 9.9.9.9:53): server misbehaving", "hckrnews.com")
	if ok || err == nil || !strings.Contains(err.Error(), "DNS server 9.9.9.9:53") {
		t.Fatalf("dns: %v %v", ok, err)
	}
	var de *net.DNSError
	if !errors.As(err, &de) || de.Name != "hckrnews.com" || de.IsNotFound {
		t.Errorf("dns: not a DNSError: %#v", err)
	}
	_, err = parseStatus("err 4002 relay: no such host nx.example", "nx.example")
	if !errors.As(err, &de) || !de.IsNotFound || !strings.Contains(err.Error(), "no such host") {
		t.Errorf("nxdomain: %v", err)
	}
	_, err = parseStatus("err 4005 relay: connection to a:443 failed: timeout", "a")
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("timeout: %v", err)
	}
	_, err = parseStatus("err 4003 relay: address 10.0.0.1 not allowed (not public; see -allow-private)", "a")
	var re *RelayError
	if !errors.As(err, &re) || re.Code != CodeForbidden || re.Timeout() {
		t.Errorf("forbidden: %v", err)
	}
	for _, bad := range []string{"", "OK", "err", "err x y", "hello"} {
		if ok, err := parseStatus(bad, "a"); ok || err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCloseError(t *testing.T) {
	if err := closeError(1006, "", "a"); !strings.Contains(err.Error(), "unreachable") {
		t.Errorf("1006: %v", err)
	}
	if err := closeError(4004, "relay: connection to a:443 failed: connection refused", "a"); !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("4004: %v", err)
	}
	long := strings.Repeat("x", 1000) + "\x00\n\xff"
	err := closeError(4004, long, "a")
	if len(err.Error()) > maxReasonLen+len("relay: ") || strings.ContainsAny(err.Error(), "\x00\n") {
		t.Errorf("not cleaned: %d bytes", len(err.Error()))
	}
}

func TestValidateRelayURL(t *testing.T) {
	// Allowed combinations.
	for _, tc := range []struct {
		raw, proto string
	}{
		{"ws://127.0.0.1:8090/dial", "http:"},
		{"wss://relay.example/dial", "http:"},
		{"wss://relay.example/dial", "https:"},
		{"WSS://relay.example/dial", "HTTPS:"},
		{"ws://127.0.0.1:8090/dial", ""},
	} {
		u, err := validateRelayURL(tc.raw, tc.proto, "example.org")
		if err != nil || u == nil {
			t.Errorf("validateRelayURL(%q, %q) = %v, %v; want valid", tc.raw, tc.proto, u, err)
		}
	}

	// Mixed content: ws:// relay on an https: page must fail immediately with
	// a clear RelayError naming mixed content and wss://.
	for _, tc := range []struct {
		raw, proto string
	}{
		{"ws://relay.example:8090/dial", "https:"},
		{"ws://127.0.0.1:8090/dial", "https:"},
		{"WS://relay.example/dial", "HTTPS:"},
	} {
		_, err := validateRelayURL(tc.raw, tc.proto, "example.org")
		if err == nil {
			t.Fatalf("validateRelayURL(%q, %q) succeeded, want mixed-content error", tc.raw, tc.proto)
		}
		var re *RelayError
		if !errors.As(err, &re) {
			t.Fatalf("validateRelayURL(%q, %q): err = %T (%v), want *RelayError", tc.raw, tc.proto, err, err)
		}
		if re.Code != 0 || re.Timeout() || re.Host != "example.org" || re.Unwrap() != nil {
			t.Errorf("unexpected RelayError fields: %+v", re)
		}
		msg := err.Error()
		for _, want := range []string{"mixed content", "ws://", "https://", "wss://"} {
			if !strings.Contains(msg, want) {
				t.Errorf("mixed-content error %q missing %q", msg, want)
			}
		}
	}

	// Non-WebSocket or malformed URLs are still rejected.
	for _, bad := range []string{"", "http://127.0.0.1:8090/dial", "https://relay.example/dial", "://bad"} {
		if _, err := validateRelayURL(bad, "https:", "example.org"); err == nil {
			t.Errorf("validateRelayURL(%q) unexpectedly succeeded", bad)
		}
	}
}
