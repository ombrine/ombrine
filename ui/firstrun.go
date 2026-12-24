package ui

import (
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

const welcomeURL = "about:welcome"

// openFirstRun opens the welcome page if this run is a profile's first.
func (b *Browser) openFirstRun() {
	if !b.cfg.FirstRun || b.cfg.AgentStdio != nil || b.cfg.Private {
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
