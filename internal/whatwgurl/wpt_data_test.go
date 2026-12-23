package whatwgurl

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The WPT URL data files (url/resources/*.json) run directly against the
// parser when a WPT checkout is available ($BROWSER_WPT, else
// ~/.cache/wpt); the browser-level WPT run covers the bindings.

func wptResource(t *testing.T, name string) []byte {
	t.Helper()
	dir := os.Getenv("BROWSER_WPT")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".cache", "wpt")
	}
	b, err := os.ReadFile(filepath.Join(dir, "url", "resources", name))
	if err != nil {
		t.Skipf("no WPT checkout: %v", err)
	}
	return b
}

func TestWPTURLTestData(t *testing.T) {
	var data []json.RawMessage
	if err := json.Unmarshal(wptResource(t, "urltestdata.json"), &data); err != nil {
		t.Fatal(err)
	}
	fails := 0
	for _, raw := range data {
		var tc struct {
			Input    string  `json:"input"`
			Base     *string `json:"base"`
			Failure  bool    `json:"failure"`
			Href     string  `json:"href"`
			Origin   *string `json:"origin"`
			Protocol string  `json:"protocol"`
			Username string  `json:"username"`
			Password string  `json:"password"`
			Host     string  `json:"host"`
			Hostname string  `json:"hostname"`
			Port     string  `json:"port"`
			Pathname string  `json:"pathname"`
			Search   string  `json:"search"`
			Hash     string  `json:"hash"`
		}
		if json.Unmarshal(raw, &tc) != nil {
			continue // comment
		}
		var base *URL
		if tc.Base != nil {
			b, ok := Parse(*tc.Base, nil)
			if !ok {
				if !tc.Failure {
					t.Errorf("base %q failed to parse", *tc.Base)
				}
				continue
			}
			base = b
		}
		u, ok := Parse(tc.Input, base)
		if tc.Failure {
			if ok {
				t.Errorf("%q against %v: want failure, got %q", tc.Input, tc.Base, u)
				fails++
			}
			continue
		}
		if !ok {
			t.Errorf("%q against %v: unexpected failure", tc.Input, tc.Base)
			fails++
			continue
		}
		got := [...]string{u.String(), u.Protocol(), u.Username, u.Password, u.HostPort(), u.Hostname(), u.PortString(), u.PathString(), u.Search(), u.Hash()}
		want := [...]string{tc.Href, tc.Protocol, tc.Username, tc.Password, tc.Host, tc.Hostname, tc.Port, tc.Pathname, tc.Search, tc.Hash}
		if got != want {
			t.Errorf("%q against %v:\n got %q\nwant %q", tc.Input, tc.Base, got, want)
			fails++
		}
		if tc.Origin != nil && u.Origin() != *tc.Origin {
			t.Errorf("%q: origin %q, want %q", tc.Input, u.Origin(), *tc.Origin)
		}
		// Idempotence: the serialization parses to itself.
		if v, ok := Parse(u.String(), nil); !ok || v.String() != u.String() {
			t.Errorf("%q: reparse of %q gave %v %v", tc.Input, u.String(), v, ok)
		}
		if fails > 50 {
			t.Fatal("too many failures")
		}
	}
}

func TestWPTSetters(t *testing.T) {
	var data map[string]json.RawMessage
	if err := json.Unmarshal(wptResource(t, "setters_tests.json"), &data); err != nil {
		t.Fatal(err)
	}
	for prop, raw := range data {
		if prop == "comment" {
			continue
		}
		var cases []struct {
			Href     string            `json:"href"`
			NewValue string            `json:"new_value"`
			Expected map[string]string `json:"expected"`
		}
		if err := json.Unmarshal(raw, &cases); err != nil {
			t.Fatal(err)
		}
		for _, tc := range cases {
			u, ok := Parse(tc.Href, nil)
			if !ok {
				t.Errorf("%s: %q does not parse", prop, tc.Href)
				continue
			}
			switch prop {
			case "href":
				if v, ok := Parse(tc.NewValue, nil); ok {
					u = v
				}
			case "protocol":
				u.SetProtocol(tc.NewValue)
			case "username":
				u.SetUsername(tc.NewValue)
			case "password":
				u.SetPassword(tc.NewValue)
			case "host":
				u.SetHost(tc.NewValue)
			case "hostname":
				u.SetHostname(tc.NewValue)
			case "port":
				u.SetPort(tc.NewValue)
			case "pathname":
				u.SetPathname(tc.NewValue)
			case "search":
				u.SetSearch(tc.NewValue, nil)
			case "hash":
				u.SetHash(tc.NewValue)
			}
			for k, want := range tc.Expected {
				var got string
				switch k {
				case "href":
					got = u.String()
				case "protocol":
					got = u.Protocol()
				case "username":
					got = u.Username
				case "password":
					got = u.Password
				case "host":
					got = u.HostPort()
				case "hostname":
					got = u.Hostname()
				case "port":
					got = u.PortString()
				case "pathname":
					got = u.PathString()
				case "search":
					got = u.Search()
				case "hash":
					got = u.Hash()
				}
				if got != want {
					t.Errorf("set %s of %q to %q: %s = %q, want %q", prop, tc.Href, tc.NewValue, k, got, want)
				}
			}
		}
	}
}

func TestWPTToASCII(t *testing.T) {
	for _, file := range []string{"toascii.json", "IdnaTestV2.json"} {
		var data []json.RawMessage
		if err := json.Unmarshal(wptResource(t, file), &data); err != nil {
			t.Fatal(err)
		}
		fails := 0
		for _, raw := range data {
			var tc struct {
				Input   string  `json:"input"`
				Output  *string `json:"output"`
				Comment string  `json:"comment"`
			}
			if json.Unmarshal(raw, &tc) != nil || tc.Input == "" {
				continue
			}
			u, ok := Parse("https://"+tc.Input+"/x", nil)
			if tc.Output == nil {
				if ok {
					t.Errorf("%s: %q (%s): want failure, got host %q", file, tc.Input, tc.Comment, u.Host)
					fails++
				}
			} else if !ok {
				t.Errorf("%s: %q (%s): unexpected failure, want %q", file, tc.Input, tc.Comment, *tc.Output)
				fails++
			} else if u.Host != *tc.Output || u.String() != "https://"+*tc.Output+"/x" {
				t.Errorf("%s: %q (%s): host %q, want %q", file, tc.Input, tc.Comment, u.Host, *tc.Output)
				fails++
			}
			if fails > 40 {
				t.Fatal("too many failures")
			}
		}
	}
}
