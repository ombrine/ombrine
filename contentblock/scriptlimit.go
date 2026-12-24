package contentblock

import "net/url"

// Script limits: the engine's JavaScript "first-party only" tier
// (engine/sitesettings.go) hands each top-level document's Page a rule
// for script URLs. Every script fetch hop of the page that this blocker
// judges (destination script: module imports, dynamic import(), workers'
// importScripts, redirect hops of script fetches) and that the rule
// refuses is blocked before anything is dialled, whether or not content
// blocking is on for the page. These refusals are not counted in
// Blocked (the shield's count): onBlock reports them to the engine,
// which counts them for the JavaScript button.

// scriptLimit is a Page's rule (Page.LimitScripts).
type scriptLimit struct {
	allow   func(*url.URL) bool
	onBlock func(*url.URL)
}

// scriptRuleText names the rule in the request log (about:blocked).
const scriptRuleText = "JavaScript: first-party scripts only"

// LimitScripts makes the page refuse script fetch hops for which allow
// returns false; onBlock (optional) runs on the network goroutine after
// each refusal. allow must be fast and goroutine-safe. A nil allow
// removes the limit. Safe to call at any time.
func (p *Page) LimitScripts(allow func(target *url.URL) bool, onBlock func(target *url.URL)) {
	if p == nil {
		return
	}
	if allow == nil {
		p.scripts.Store(nil)
		return
	}
	p.scripts.Store(&scriptLimit{allow: allow, onBlock: onBlock})
}

// scriptRefused applies the page's script limit to a script hop at
// target (logging and reporting a refusal).
func (p *Page) scriptRefused(target *url.URL, raw string, logIt bool) bool {
	lim := p.scripts.Load()
	if lim == nil || lim.allow(target) {
		return false
	}
	if logIt {
		p.record(LogEntry{URL: raw, Type: TypeScript, Action: ActionBlocked, Rule: scriptRuleText})
	}
	if lim.onBlock != nil {
		lim.onBlock(target)
	}
	return true
}
