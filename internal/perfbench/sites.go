//go:build linux

package perfbench

// Site is one recorded page.
type Site struct {
	Name     string // archive name
	Category string // news, shopping, social, docs, apps, reference
	URL      string
}

// DefaultSites are public pages (no login) drawn from the dogfood groups.
// Sites that bot-wall headless Chromium (nytimes, reuters, amazon, ebay,
// reddit, x.com) are left out: the recording would be a challenge page.
var DefaultSites = []Site{
	// news
	{"lemonde", "news", "https://www.lemonde.fr/"},
	{"bbc-news", "news", "https://www.bbc.com/news"},
	{"guardian", "news", "https://www.theguardian.com/international"},
	{"spiegel", "news", "https://www.spiegel.de/"},
	{"aljazeera", "news", "https://www.aljazeera.com/"},
	// shopping
	{"cdiscount", "shopping", "https://www.cdiscount.com/"},
	{"decathlon", "shopping", "https://www.decathlon.fr/"},
	{"zalando", "shopping", "https://www.zalando.fr/"},
	{"ikea", "shopping", "https://www.ikea.com/fr/fr/"},
	// social
	{"mastodon", "social", "https://mastodon.social/explore"},
	{"bsky", "social", "https://bsky.app/profile/bsky.app"},
	{"linkedin", "social", "https://www.linkedin.com/"},
	{"tumblr", "social", "https://www.tumblr.com/explore/trending"},
	// docs / developer
	{"mdn-array", "docs", "https://developer.mozilla.org/en-US/docs/Web/JavaScript/Reference/Global_Objects/Array"},
	{"go-dev", "docs", "https://go.dev/"},
	{"pkg-go-net-http", "docs", "https://pkg.go.dev/net/http"},
	{"python-docs", "docs", "https://docs.python.org/3/library/functions.html"},
	{"rust-book", "docs", "https://doc.rust-lang.org/book/ch04-01-what-is-ownership.html"},
	{"github-repo", "docs", "https://github.com/golang/go"},
	{"hn", "docs", "https://news.ycombinator.com/"},
	// apps / product sites
	{"apple", "apps", "https://www.apple.com/fr/"},
	{"stripe", "apps", "https://stripe.com/fr"},
	{"vercel", "apps", "https://vercel.com/"},
	{"discord", "apps", "https://discord.com/"},
	{"excalidraw", "apps", "https://excalidraw.com/"},
	// reference
	{"wikipedia-pythagoras", "reference", "https://en.wikipedia.org/wiki/Pythagorean_theorem"},
	{"wikipedia-fr", "reference", "https://fr.wikipedia.org/wiki/Wikip%C3%A9dia:Accueil_principal"},
	{"duckduckgo", "reference", "https://duckduckgo.com/"},
	{"archive-org", "reference", "https://archive.org/"},
}

// FindSite returns the default site called name.
func FindSite(name string) (Site, bool) {
	for _, s := range DefaultSites {
		if s.Name == name {
			return s, true
		}
	}
	return Site{}, false
}
