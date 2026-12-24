package contentblock

import (
	"net/url"
	"strings"
	"testing"
)

var threatFuzzSeeds = []string{
	"plain.example\n0.0.0.0 a.example b.example # c\n||c.example^$doc\n||d.example/x/^$all\n",
	"|https://e.example/login.php|\nhttp://f.example/x\n[2001:db8::1]\n1.2.3.4\n||5.6.7.8:8080/p^\n",
	"# Title: t\n! Expires: 1 day\n[Adblock Plus 2.0]\n||*\n/re/\na.com##.x\n@@||b^\n||c^$script\n",
	"docs.google.com\nco.uk\n||docs.google.com/forms/x^\n\x00\xff\n" + strings.Repeat("a.", 200) + "b\n",
	"0 x.example\n:: y.example\n::1 localhost\n127.0.0.1\n||[::ffff:1.2.3.4]^\n||h:99999/^\n",
}

func FuzzThreatParse(f *testing.F) {
	for _, s := range threatFuzzSeeds {
		f.Add(s, "https://sub.d.example/x/?y")
	}
	f.Fuzz(func(t *testing.T, list, raw string) {
		if len(list) > 1<<16 || len(raw) > 4096 {
			return
		}
		b := NewThreatBuilder()
		st := b.AddList("f", ThreatDeceptive, []byte(list))
		ix := b.Build()
		if s := ix.Stats(); s.Hosts > st.Hosts || s.URLs > st.URLs {
			t.Fatalf("index %+v larger than parsed %+v", s, st)
		}
		if u, err := url.Parse(raw); err == nil {
			ix.matchURLValue(u, true, nil)
			ix.matchURLValue(u, false, nil)
		}
		ix.Match(raw, raw, raw, true)
		// every kept host entry matches itself
		for _, line := range strings.Split(list, "\n") {
			h := strings.TrimSpace(line)
			if n, ip, ok := normThreatHost(h); ok && !ip && !tooBroad(n) {
				if _, ok := ix.Match(n, "", "/", true); !ok {
					t.Fatalf("plain host %q (%q) not matched", h, n)
				}
			}
		}
	})
}

func FuzzLookalike(f *testing.F) {
	for _, s := range []string{"xn--80ak6aa92e.com", "xn--pypal-4ve.com", "example.com", "xn--", "xn--zz.xn--p1ai", "a..b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, host string) {
		if d, ok := Lookalike(host); ok && !popularSet[d] {
			t.Fatalf("Lookalike(%q) = %q, not a popular domain", host, d)
		}
		skeleton(host)
	})
}
