package contentblock

import (
	"strings"
	"testing"

	"golang.org/x/net/idna"
)

func TestLookalike(t *testing.T) {
	yes := map[string]string{
		"аррӏе.com":      "apple.com",  // all Cyrillic
		"pаypal.com":     "paypal.com", // one Cyrillic а
		"gооgle.com":     "google.com",
		"facebооk.com":   "facebook.com",
		"ebаy.co.uk":     "ebay.co.uk",
		"аррӏе.net":      "apple.com", // another suffix: the name matches
		"www.pаypal.com": "paypal.com",
		"αmazon.de":      "amazon.de",  // Greek alpha
		"pаypa1.com":     "paypal.com", // and a digit
		"microsоft.com":  "microsoft.com",
		"bіnance.com":    "binance.com",
		"übеr.com":       "uber.com", // accents are dropped
	}
	for u, want := range yes {
		a, err := idna.ToASCII(u)
		if err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		if got, ok := Lookalike(a); !ok || got != want {
			t.Errorf("Lookalike(%s = %s) = %q %v, want %s", u, a, got, ok, want)
		}
		if got, ok := Lookalike(strings.ToUpper(a)); !ok || got != want {
			t.Errorf("Lookalike(upper %s) = %q %v", a, got, ok)
		}
	}
	no := []string{
		"apple.com", "paypal.com", "paypa1.com", "example.com", "münchen.de", "bücher.de", "пример.рф", "例え.jp",
		"παράδειγμα.gr", "café.fr", "xn--zz.com", "xn--.com", "localhost", "", "com", "1.2.3.4", "[::1]",
		"pаypal.example.com", // the lookalike label is not the registrable one
		"сосна.com",          // Cyrillic letters without ASCII lookalikes
		strings.Repeat("a", 300) + ".com",
	}
	for _, u := range no {
		a, err := idna.ToASCII(u)
		if err != nil {
			a = u
		}
		if got, ok := Lookalike(a); ok {
			t.Errorf("Lookalike(%s = %s) = %q", u, a, got)
		}
	}
}

func TestPopularDomains(t *testing.T) {
	if len(popularSet) < 400 {
		t.Errorf("%d popular domains", len(popularSet))
	}
	for d := range popularSet {
		if d != strings.ToLower(d) || strings.ContainsAny(d, " /:") || !strings.Contains(d, ".") || isPublicSuffix(d) {
			t.Errorf("bad popular domain %q", d)
		}
	}
	if !IsPopularSite("Accounts.Google.com.") || IsPopularSite("evil.blogspot.com") {
		t.Error("IsPopularSite")
	}
}

// Lookalikes the first skeleton missed: invisible characters, i/l,
// letters of the UTS #39 confusables data and a few more, Cherokee,
// UTS #46 dots.
func TestLookalikeConfusables(t *testing.T) {
	yes := map[string]string{
		"pay\u200cpal.com":                   "paypal.com", // zero-width non-joiner
		"app\u200dle.com":                    "apple.com",  // zero-width joiner
		"аррӏе\u200d.com":                    "apple.com",
		"goo\u00adgle.com":                   "google.com", // soft hyphen (whatwgurl drops it; punycode input keeps it)
		"appіe.com":                          "apple.com",  // Cyrillic і for l
		"paypaі.com":                         "paypal.com",
		"googіe.com":                         "google.com",
		"appıe.com":                          "apple.com", // dotless i for l
		"paypaı.com":                         "paypal.com",
		"appιe.com":                          "apple.com",     // Greek iota for l
		"mӏcrosoft.com":                      "microsoft.com", // palochka for i
		"gӏthub.com":                         "github.com",
		"bӏnance.com":                        "binance.com",
		"ѵerizon.com":                        "verizon.com",
		"reѵolut.com":                        "revolut.com",
		"aмazon.com":                         "amazon.com",
		"cнase.com":                          "chase.com",
		"neтflix.com":                        "netflix.com",
		"eвay.com":                           "ebay.com",
		"stгipe.com":                         "stripe.com",
		"eβay.com":                           "ebay.com",
		"amazoη.com":                         "amazon.com",
		"ƒacebook.com":                       "facebook.com",
		"ǥoogle.com":                         "google.com",
		"amaƶon.com":                         "amazon.com",
		"ȼhase.com":                          "chase.com",
		"giŧhub.com":                         "github.com",
		"\uab7a\uabb2\uabb2\uabae\uab7c.com": "apple.com", // Cherokee small letters (UTS #46 maps them to capitals)
		"\u13aa\u13e2\u13e2\u13de\u13ac.com": "apple.com", // and the capitals
	}
	for u, want := range yes {
		a, err := idna.ToASCII(u)
		if err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		if got, ok := Lookalike(a); !ok || got != want {
			t.Errorf("Lookalike(%q = %s) = %q %v, want %s", u, a, got, ok, want)
		}
		// as the URL parser maps it (UTS #46: Cherokee to capitals)
		if m, err := idna.Lookup.ToASCII(u); err == nil && m != a && strings.Contains(m, "xn--") {
			if got, ok := Lookalike(m); !ok || got != want {
				t.Errorf("Lookalike(%q mapped = %s) = %q %v, want %s", u, m, got, ok, want)
			}
		}
	}
	if got, ok := Lookalike("аррӏе\u3002com"); !ok || got != "apple.com" {
		t.Errorf("ideographic full stop: %q %v", got, ok)
	}
	// still not lookalikes: real words in other scripts, names that only
	// resemble a popular one in part
	for _, u := range []string{"пример.рф", "сосна.com", "ελλάδα.gr", "münchen.de", "日本.jp", "app\u200dlication.com",
		"yoւtube.com", // Armenian yiwn is an i-like letter (UTS #39), not u
		"stրipe.com",  // Armenian re is not in the data
	} {
		a, err := idna.ToASCII(u)
		if err != nil {
			continue
		}
		if got, ok := Lookalike(a); ok {
			t.Errorf("Lookalike(%q) = %q", u, got)
		}
	}
}
