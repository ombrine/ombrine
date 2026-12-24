package ui

import (
	"sync"

	"browser/engine"
	"browser/profile"
)

// The first-run page: on a profile's first GUI run (Config.FirstRun, set
// by cmd/browser for a person's window; never for -mcp -headed, tests or
// tools) the welcome page (engine/welcomepage.go, about:welcome) opens
// after the startup tabs: in the blank new tab of a plain start, else as
// a new foreground tab next to the tabs the user asked for. It opens
// once per profile (engine.FirstRunWelcomeDue / FirstRunBegin, which
// also applies the default Strict posture to a new profile);
// the menu's "Welcome and tour" opens it again.
//
// No network until the user acts: the same first run closes the
// profile's network gate (engine.FirstRunHoldNetwork) before anything
// could connect, and the run's own downloads (the content blocker's
// list updater, shield.go; spelling dictionaries, spellcheck.go) wait
// for it to open (whenNetworkConsented): a starting point confirmed or
// "Start browsing" on the welcome page, or a site opened (the engine's
// navigations, the address bar's host check). Until then the welcome
// page opens again at each start.

const welcomeURL = "about:welcome"

// firstRunApplies reports whether this run may be a profile's first
// (the welcome page and its network gate): a person's window, not an
// agent's, not private.
func (b *Browser) firstRunApplies() bool {
	return b.cfg.FirstRun && b.cfg.AgentStdio == nil && !b.cfg.Private
}

// holdFirstRunNetwork closes a new profile's network gate on its first
// run (before setupContentBlocking may start downloads).
func (b *Browser) holdFirstRunNetwork() {
	if b.firstRunApplies() {
		_ = engine.FirstRunHoldNetwork(b.prof) // a small prefs write at startup
	}
}

// whenNetworkConsented calls start now if prof's network gate is open,
// else once it opens (from the profile's prefs goroutine); the returned
// func cancels a start still waiting.
func whenNetworkConsented(prof *profile.Profile, start func()) (cancel func()) {
	if !engine.FirstRunNetworkHeld(prof) {
		start()
		return func() {}
	}
	var mu sync.Mutex
	done := false
	fire := func() {
		mu.Lock()
		defer mu.Unlock()
		if done || engine.FirstRunNetworkHeld(prof) {
			return
		}
		done = true
		go start() // not on the store's goroutine
	}
	unsub := prof.Prefs().Subscribe(func(c profile.PrefsChange) {
		if c.Extra == engine.FirstRunPrefsKey {
			fire()
		}
	})
	fire() // opened between the check and the subscription
	return func() {
		mu.Lock()
		done = true
		mu.Unlock()
		unsub()
	}
}

// openFirstRun opens the welcome page if this run is a profile's first.
func (b *Browser) openFirstRun() {
	if !b.firstRunApplies() {
		return
	}
	if !engine.FirstRunWelcomeDue(b.prof) {
		return
	}
	t := b.cur()
	if t == nil || !b.startedBlank() {
		if t = b.newTab(""); t == nil {
			return
		}
	} else {
		b.blurAddress()
	}
	b.setAddrOptimistic(t, welcomeURL)
	// a new profile gets the default Strict posture before the page
	// shows it (engine.FirstRunBegin: disk writes, off the UI goroutine)
	prof := b.prof
	go func() {
		engine.FirstRunBegin(prof)
		b.postUser(func() {
			if b.hasTab(t) {
				t.page.Navigate(welcomeURL)
			}
		})
	}()
}

// startedBlank reports whether openStartupTabs left only the blank new
// tab of a plain start (no URL given, no home page, nothing restored).
// Tab URLs are set asynchronously, so it decides from the inputs.
func (b *Browser) startedBlank() bool {
	if b.cfg.Home != "" || len(b.tabs) != 1 || !isNewTabURL(b.tabs[0].url) {
		return false
	}
	if b.set.prefs != nil {
		if p := b.set.prefs.Get(); p.StartupMode == profile.StartupHome && p.HomePage != "" {
			return false
		}
	}
	return true
}

// openWelcome opens the welcome page from the menu.
func (b *Browser) openWelcome() { b.openInternal(welcomeURL) }
