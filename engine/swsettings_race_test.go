package engine

import (
	"net/url"
	"sync"
	"testing"

	"browser/profile"
	"browser/webapi"
)

// TestSWScriptAllowedConcurrent: the service worker registry asks for a
// site's JavaScript setting (SWConfig.ScriptAllowed, backed by
// Config.SiteJSTier and the profile's prefs) from its own goroutines,
// while the page loop reads the same settings and the user changes them.
// Config.SiteJavaScript and SiteJSTier are documented as goroutine-safe
// for this reason. Their implementations here and in ui (tabJS) and tui
// (siteJS) hold a mutex. The engine side must add no loop-only state:
// -race checks that (race sweep 2026-12-24).
func TestSWScriptAllowedConcurrent(t *testing.T) {
	prof := profile.OpenInMemory()
	defer prof.Close()
	var mu sync.Mutex
	tier := map[string]profile.JSTier{}
	lookup := func(top *url.URL) (profile.JSTier, bool) {
		mu.Lock()
		defer mu.Unlock()
		v, ok := tier[profile.SiteKey(top)]
		return v, ok
	}
	tp := newWebPage(t, withProfile(prof), func(c *Config) { c.SiteJSTier = lookup })
	tp.load("data:text/html,<p>sw settings")
	var cfg webapi.SWConfig
	tp.do(func(d *Doc) { cfg = d.ds.p.swConfig() })

	key := webapi.SWKey{TopSite: "https://a.example", Origin: "https://a.example"}
	script, _ := url.Parse("https://a.example/sw.js")
	top, _ := url.Parse("https://a.example/")
	site := profile.SiteKey(top)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				cfg.ScriptAllowed(key, script)
			}
		}()
	}
	tiers := []profile.JSTier{profile.JSBlocked, profile.JSFirstParty, profile.JSAllowed}
	for i := range 60 {
		mu.Lock()
		tier[site] = tiers[i%3]
		mu.Unlock()
		_ = prof.Prefs().SetSiteJSTier(site, tiers[(i+1)%3])
		tp.do(func(d *Doc) { d.ds.p.siteSettings(top, nil) })
	}
	close(stop)
	wg.Wait()

	mu.Lock()
	tier[site] = profile.JSBlocked
	mu.Unlock()
	if cfg.ScriptAllowed(key, script) {
		t.Errorf("worker allowed with JavaScript blocked for the site")
	}
	mu.Lock()
	tier[site] = profile.JSAllowed
	mu.Unlock()
	if !cfg.ScriptAllowed(key, script) {
		t.Errorf("worker not allowed with JavaScript allowed for the site")
	}
}
