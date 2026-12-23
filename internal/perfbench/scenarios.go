//go:build linux

package perfbench

import (
	"sort"
	"time"
)

// pageScenario is the standard scenario of a recorded site: load until
// quiet, a fixed wheel sequence, back to the top, hover links, click text,
// type into a text field if there is one.
func pageScenario(s Site) Scenario {
	return Scenario{Name: s.Name, Site: s.Name, Category: s.Category, Steps: []Step{
		{Name: "load", Do: "load", URL: s.URL, Quiet: true},
		{Name: "scroll", Do: "wheel", N: 20, Delta: 100},
		{Name: "top", Do: "scrolltop"},
		{Name: "hover", Do: "hover", N: 6, Pace: 50 * time.Millisecond},
		{Name: "click", Do: "click", N: 3, Pace: 100 * time.Millisecond, Optional: true},
		{Name: "type", Do: "type", Type: "perfbench", Pace: 100 * time.Millisecond, Optional: true},
	}}
}

// Amazon selectors (with fallbacks for layout variants).
var (
	amzResultLink = []string{
		`div[data-component-type="s-search-result"] a h2`, // the title link wraps the h2
		`div[data-component-type="s-search-result"] h2 a`,
		`div[data-component-type="s-search-result"] a.a-link-normal.s-no-outline`,
		`div[data-component-type="s-search-result"] a.a-link-normal[href*="/dp/"]`,
		`a[href*="/dp/"]`,
	}
)

// amzResultsFCP1s is true once the search results document is 1 s past
// its first contentful paint.
const amzResultsFCP1s = `(function(){if(location.pathname.indexOf('/s')!==0)return false;` +
	`var e=performance.getEntriesByName('first-contentful-paint')[0];return !!e&&performance.now()-e.startTime>=1000;})()`

// Scenarios are the named multi-step workflows (-scenario).
//
// amazon-search has no cookie-consent or variant step: the recorded
// session was not shown the consent banner, and the recorded product has
// no variant picker, so those steps found no target in either browser.
var Scenarios = map[string]Scenario{
	"amazon-search": {
		Name: "amazon-search", Site: "amazon-search", Category: "shopping",
		Steps: []Step{
			{Name: "load home", Do: "load", URL: "https://www.amazon.fr/", Quiet: true},
			{Name: "type query", Do: "type", Sel: "#twotabsearchtextbox", Alt: []string{`input[name="field-keywords"]`}, Type: "dentifrice", Pace: 300 * time.Millisecond, Quiet: true},
			// scrolling while the results page is still loading (users scroll
			// right away): from 1 s after its first contentful paint
			{Name: "submit search", Do: "key", Key: "Enter", Nav: true},
			{Name: "results FCP + 1 s", Do: "waitjs", Text: amzResultsFCP1s, Timeout: 30 * time.Second, Poll: 50 * time.Millisecond},
			{Name: "scroll results during load", Do: "wheel", N: 25, Delta: 100, Pace: 30 * time.Millisecond},
			{Name: "results settle", Do: "quiet", Quiet: true},
			{Name: "results top before scroll", Do: "scrolltop"},
			{Name: "scroll results", Do: "wheel", N: 25, Delta: 100, Pace: 30 * time.Millisecond},
			{Name: "results top", Do: "scrolltop"},
			{Name: "hover results", Do: "hover", Sel: amzResultLink[0], Alt: amzResultLink[1:], N: 5, Pace: 200 * time.Millisecond},
			{Name: "open product", Do: "click", Sel: amzResultLink[0], Alt: amzResultLink[1:], First: true, Nav: true, Quiet: true},
			{Name: "scroll product", Do: "wheel", N: 15, Delta: 100, Pace: 30 * time.Millisecond},
			{Name: "product top", Do: "scrolltop"},
			{Name: "change quantity", Do: "selectkey", Sel: "#quantity", Alt: []string{`select[name="quantity"]`}, Key: "ArrowDown", Quiet: true, Optional: true},
		},
	},
}

// ScenarioNames lists the named scenarios.
func ScenarioNames() []string {
	var out []string
	for k := range Scenarios {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
