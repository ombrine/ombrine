package ice

import (
	"errors"
	"strings"
	"testing"

	"browser/internal/fuzzcheck"
	"browser/rtc"
)

func TestParseCandidateChromium(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string // String() of the parsed candidate
	}{
		{
			"candidate:1467250027 1 udp 2122260223 192.168.0.196 46243 typ host generation 0 ufrag 2+Ft network-id 1 network-cost 10",
			"candidate:1467250027 1 udp 2122260223 192.168.0.196 46243 typ host generation 0 ufrag 2+Ft network-id 1 network-cost 10",
		},
		{
			"candidate:3011353271 1 udp 2122262783 2f2d4a3e-7e33-4b0c-8d4f-3c0a8b3a1f42.local 54321 typ host generation 0 ufrag abcd network-cost 999",
			"candidate:3011353271 1 udp 2122262783 2f2d4a3e-7e33-4b0c-8d4f-3c0a8b3a1f42.local 54321 typ host generation 0 ufrag abcd network-cost 999",
		},
		{
			"candidate:842163049 1 udp 1677729535 203.0.113.7 61431 typ srflx raddr 0.0.0.0 rport 0 generation 0 ufrag abcd network-cost 999",
			"candidate:842163049 1 udp 1677729535 203.0.113.7 61431 typ srflx raddr 0.0.0.0 rport 0 generation 0 ufrag abcd network-cost 999",
		},
		{
			"candidate:1 1 TCP 1518280447 2001:db8::5 9 typ host tcptype active generation 0",
			"candidate:1 1 tcp 1518280447 2001:db8::5 9 typ host tcptype active generation 0",
		},
		{
			"a=candidate:2 1 udp 41885439 198.51.100.4 3478 typ relay raddr 203.0.113.7 rport 61431",
			"candidate:2 1 udp 41885439 198.51.100.4 3478 typ relay raddr 203.0.113.7 rport 61431 generation 0",
		},
	} {
		c, err := ParseCandidate(tc.in)
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		if got := c.String(); got != tc.want {
			t.Errorf("String:\n got %s\nwant %s", got, tc.want)
		}
		c2, err := ParseCandidate(c.String())
		if err != nil || c2.String() != c.String() {
			t.Errorf("round trip of %q: %v", c.String(), err)
		}
	}
}

func TestParseCandidateRejects(t *testing.T) {
	for _, in := range []string{
		"",
		"candidate:1 1 udp 1 1.2.3.4 5 typ",
		"candidate:1 1 sctp 1 1.2.3.4 5 typ host",
		"candidate:1 0 udp 1 1.2.3.4 5 typ host",
		"candidate:1 1 udp 0 1.2.3.4 5 typ host",
		"candidate:1 1 udp 1 1.2.3.4 70000 typ host",
		"candidate:1 1 udp 1 1.2.3.4 5 type host",
		"candidate:1 1 udp 1 1.2.3.4 5 typ bogus",
		"candidate:f\x00 1 udp 1 1.2.3.4 5 typ host",
		"candidate:1 1 udp 1 fe80::1%eth0 5 typ host",
		"candidate:1 1 tcp 1 1.2.3.4 5 typ host tcptype sideways",
		"candidate:" + strings.Repeat("a", 33) + " 1 udp 1 1.2.3.4 5 typ host",
		"candidate:1 1 udp 1 1.2.3.4 5 typ host " + strings.Repeat("x ", 600),
	} {
		if _, err := ParseCandidate(in); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
	// Host names other than UUID .local names are a policy refusal.
	for _, in := range []string{
		"candidate:1 1 udp 1 example.com 5 typ host",
		"candidate:1 1 udp 1 printer.local 5 typ host",
		"candidate:1 1 udp 1 2f2d4a3e-7e33-4b0c-8d4f-3c0a8b3a1f42.local.evil 5 typ host",
	} {
		if _, err := ParseCandidate(in); !errors.Is(err, rtc.ErrPolicy) {
			t.Errorf("%q: %v, want ErrPolicy", in, err)
		}
	}
}

func TestParseURL(t *testing.T) {
	for _, tc := range []struct {
		in                    string
		scheme, host, tr, err string
		port                  uint16
	}{
		{in: "stun:stun.l.google.com:19302", scheme: "stun", host: "stun.l.google.com", port: 19302},
		{in: "stun:198.51.100.1", scheme: "stun", host: "198.51.100.1", port: 3478},
		{in: "turn:[2001:db8::1]:3479?transport=tcp", scheme: "turn", host: "2001:db8::1", port: 3479, tr: "tcp"},
		{in: "turns:turn.example.org", scheme: "turns", host: "turn.example.org", port: 5349, tr: "tcp"},
		{in: "TURN:turn.example.org?transport=UDP", scheme: "turn", host: "turn.example.org", port: 3478, tr: "udp"},
		{in: "stuns:x.example", err: "unsupported"},
		{in: "http://x", err: "policy"},
		{in: "stun://x", err: "malformed"},
		{in: "turn:x?transport=sctp", err: "unsupported"},
		{in: "turns:x?transport=udp", err: "unsupported"},
		{in: "turn:x?foo=bar", err: "malformed"},
		{in: "stun:x:0", err: "malformed"},
		{in: "stun:x:99999", err: "malformed"},
		{in: "stun:[::1", err: "malformed"},
		{in: "stun:", err: "malformed"},
		{in: "stun:a b", err: "malformed"},
	} {
		u, err := parseURL(tc.in)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%q: err %v, want %s", tc.in, err, tc.err)
			}
			continue
		}
		if err != nil || u.scheme != tc.scheme || u.host != tc.host || u.port != tc.port || u.transport != tc.tr {
			t.Errorf("%q: %+v %v", tc.in, u, err)
		}
	}
}

func TestPriorities(t *testing.T) {
	// RFC 8445 5.1.2: host UDP from the first address.
	if p := priority(prefHost, 65535); p != 126<<24|65535<<8|255 {
		t.Fatalf("host priority %d", p)
	}
	// Pair priority is symmetric between the two agents.
	if pairPriority(true, 100, 200) != pairPriority(false, 200, 100) {
		t.Fatal("pair priority not symmetric")
	}
	if pairPriority(true, 200, 100)&1 != 1 || pairPriority(true, 100, 200)&1 != 0 {
		t.Fatal("pair priority tie bit")
	}
}

func FuzzCandidateParse(f *testing.F) {
	f.Add("candidate:1467250027 1 udp 2122260223 192.168.0.196 46243 typ host generation 0 ufrag 2+Ft network-id 1")
	f.Add("candidate:1 1 tcp 1518280447 2f2d4a3e-7e33-4b0c-8d4f-3c0a8b3a1f42.local 9 typ host tcptype active")
	f.Add("candidate:2 1 udp 41885439 198.51.100.4 3478 typ relay raddr 203.0.113.7 rport 61431")
	f.Fuzz(func(t *testing.T, s string) {
		fuzzcheck.Run(t, func() {
			c, err := ParseCandidate(s)
			if err != nil {
				return
			}
			out := c.String()
			c2, err := ParseCandidate(out)
			if err != nil {
				t.Fatalf("String() of a parsed candidate does not parse: %q -> %q: %v", s, out, err)
			}
			if c2.String() != out {
				t.Fatalf("not stable: %q -> %q", out, c2.String())
			}
		}, s)
	})
}
