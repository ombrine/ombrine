//go:build linux

package soak

import (
	"math/rand/v2"
	"time"

	"browser/internal/perfbench"
)

// act is one user action of a flow.
type act struct {
	Do    string   // nav, scroll, top, type, click, back, forward, pause
	URL   string   // nav
	Sel   []string // type, click: CSS selectors tried in order (first visible match)
	Text  string   // type
	Enter bool     // type: press Enter after the text
	Nav   bool     // the action navigates: wait for the load
	N     int      // scroll: wheel events; click: how many matches to click in turn
	Opt   bool     // a missing target is not an error
	D     time.Duration
}

// flow is a scripted visit of one site (the first act navigates).
type flow struct {
	Name, Category, Archive string
	Acts                    []act
}

// Soak-only recordings (soak record): page types the perfbench site list
// does not have. Recorded once from the live site, at most a few loads.
var soakSites = []perfbench.Site{
	{Name: "youtube-watch", Category: "video", URL: "https://www.youtube.com/watch?v=aqz-KE-bpKQ"},
	{Name: "osm-map", Category: "maps", URL: "https://www.openstreetmap.org/#map=13/48.8566/2.3522"},
	{Name: "wikipedia-long", Category: "article", URL: "https://en.wikipedia.org/wiki/World_War_II"},
}

// SoakSite finds a soak-only or perfbench site by archive name.
func SoakSite(name string) (perfbench.Site, bool) {
	for _, s := range soakSites {
		if s.Name == name {
			return s, true
		}
	}
	return perfbench.FindSite(name)
}

var (
	searchBoxes = []string{`input[type="search"]`, `input[name="q"]`, `input[name="search"]`, `input[name="query"]`, `input[type="text"]`}
	amzResults  = []string{
		`div[data-component-type="s-search-result"] a h2`,
		`div[data-component-type="s-search-result"] h2 a`,
		`div[data-component-type="s-search-result"] a.a-link-normal[href*="/dp/"]`,
		`a[href*="/dp/"]`,
	}
	amzThumbs = []string{`#altImages li.imageThumbnail`, `#altImages li.item`, `#imageBlock img`}
	anyLink   = []string{`main a[href^="/"]`, `article a[href]`, `a[href^="/"]`}
)

// amazonFlow is the flagship: home, search, results, product, gallery,
// back and forward through the back/forward cache.
func amazonFlow() flow {
	return flow{Name: "amazon", Category: "shopping", Archive: "amazon-search", Acts: []act{
		{Do: "nav", URL: "https://www.amazon.fr/", Nav: true},
		{Do: "scroll", N: 8},
		{Do: "top"},
		{Do: "type", Sel: []string{"#twotabsearchtextbox", `input[name="field-keywords"]`}, Text: "dentifrice", Enter: true, Nav: true},
		{Do: "scroll", N: 25},
		{Do: "top"},
		{Do: "click", Sel: amzResults, Nav: true},
		{Do: "scroll", N: 12},
		{Do: "top"},
		{Do: "click", Sel: amzThumbs, N: 3, Opt: true},
		{Do: "back", Nav: true},
		{Do: "scroll", N: 10},
		{Do: "forward", Nav: true},
		{Do: "back", Nav: true},
		{Do: "back", Nav: true},
	}}
}

// siteFlow is a generic visit: load, read (scroll), back to the top,
// sometimes type into the search box and follow a link.
func siteFlow(s perfbench.Site, r *rand.Rand) flow {
	f := flow{Name: s.Name, Category: s.Category, Archive: s.Name}
	f.Acts = append(f.Acts, act{Do: "nav", URL: s.URL, Nav: true})
	n := 10 + r.IntN(30)
	if s.Category == "article" || s.Category == "social" || s.Category == "news" {
		n += 30 // long reads and feeds
	}
	f.Acts = append(f.Acts, act{Do: "scroll", N: n}, act{Do: "pause", D: time.Duration(2+r.IntN(8)) * time.Second}, act{Do: "top"})
	if r.IntN(3) == 0 {
		f.Acts = append(f.Acts, act{Do: "type", Sel: searchBoxes, Text: "memory", Opt: true})
	}
	if r.IntN(4) == 0 {
		// most links lead out of the recording (a light 404 page), which
		// still exercises history and the back/forward cache
		f.Acts = append(f.Acts, act{Do: "click", Sel: anyLink, Nav: true, Opt: true}, act{Do: "back", Nav: true})
	}
	return f
}

// catalog is the flows whose archives exist (names), the amazon flow
// weighted up as the flagship.
type catalog struct {
	sites  []perfbench.Site
	amazon bool
}

func newCatalog(archives []string) *catalog {
	c := &catalog{}
	for _, a := range archives {
		if a == "amazon-search" {
			c.amazon = true
			continue
		}
		if s, ok := SoakSite(a); ok {
			c.sites = append(c.sites, s)
		}
	}
	return c
}

// pick returns a random flow: amazon one time in four.
func (c *catalog) pick(r *rand.Rand) flow {
	if c.amazon && (len(c.sites) == 0 || r.IntN(4) == 0) {
		return amazonFlow()
	}
	return siteFlow(c.sites[r.IntN(len(c.sites))], r)
}

// probeSite is the fixed page of the latency probe: same content every
// time, so that latency over the session compares like with like.
func (c *catalog) probeSite() (perfbench.Site, bool) {
	for _, n := range []string{"wikipedia-pythagoras", "wikipedia-long", "mdn-array"} {
		for _, s := range c.sites {
			if s.Name == n {
				return s, true
			}
		}
	}
	if len(c.sites) > 0 {
		return c.sites[0], true
	}
	return perfbench.Site{}, false
}
