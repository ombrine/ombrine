package engine

import (
	"encoding/json"
	"sync"
	"sync/atomic"

	"browser/profile"
)

// First run of a profile (welcomepage.go). The GUI opens about:welcome
// once per profile (ui/firstrun.go: Config.FirstRun, set by cmd/browser
// for a person's window only) and text mode shows a one-line hint
// instead (tui). Both remember that they did in the profile's
// feature-owned prefs section "firstRun", so neither shows again; the
// welcome page itself stays reachable from the menu ("Welcome and tour").
//
// Never for automation or tools: MCP (headless and headed), -headless,
// -dump, the oracle, perfbench and tests do not ask (the GUI asks only
// when its caller sets Config.FirstRun), and an in-memory or private
// profile (a locked profile's fallback, -private) never qualifies.
//
// No network until the user acts (owner decision 2026-12-24): when the
// GUI starts a new profile's first run (FirstRunHoldNetwork) it records
// "awaitingConsent" in the same section, and while that is set the
// browser makes no connection of its own: no filter, threat list or
// dictionary download (the GUI starts its list updater only once the
// gate opens: FirstRunNetworkHeld, and the PrefStore subscription on
// firstRunKey), and no DNS over HTTPS query, since nothing is looked up
// before a page loads. The gate opens (FirstRunConsent) when the user
// confirms a starting point or presses "Start browsing" on the welcome
// page, or navigates to a web page (FirstRunUserNavigated: typed input,
// a bookmark, a link, a command-line URL), in any window of the run
// (private windows and containers included: the gate is the run's, see
// firstRunHeld). Until then the welcome page opens again at each start.
// Profiles that never had the flag (every profile set up before this
// rule) are not held, and runs that do not show the welcome page (MCP,
// -no-first-run, tools) neither hold the gate nor open it.

// firstRunKey is the profile.PrefStore extra section of the first run.
const firstRunKey = "firstRun"

type firstRunState struct {
	Welcome  bool `json:"welcome,omitempty"`  // about:welcome was opened by the GUI
	TextHint bool `json:"textHint,omitempty"` // text mode showed its hint
	// AwaitConsent is the network gate: a new profile whose first run
	// started and whose user has not acted yet (no connection of the
	// browser's own until it is cleared).
	AwaitConsent bool `json:"awaitingConsent,omitempty"`
}

// firstRunMu serializes the read-modify-write of the section.
var firstRunMu sync.Mutex

func firstRunRead(ps *profile.PrefStore) firstRunState {
	var st firstRunState
	if raw := ps.Extra(firstRunKey); len(raw) > 0 {
		_ = json.Unmarshal(raw, &st) // a corrupt section reads as "never shown"
	}
	return st
}

// firstRunEligible reports whether prof is a profile a first-run page may
// be shown for: on disk, not private.
func firstRunEligible(prof *profile.Profile) bool {
	return prof != nil && !prof.Private() && !prof.InMemory() && prof.Prefs() != nil
}

// FirstRunWelcomeDue reports whether the GUI should open about:welcome
// for prof: an on-disk profile whose welcome page was never opened, or
// whose user has not acted on it yet (FirstRunNetworkHeld).
func FirstRunWelcomeDue(prof *profile.Profile) bool {
	if !firstRunEligible(prof) {
		return false
	}
	st := firstRunRead(prof.Prefs())
	return !st.Welcome || st.AwaitConsent
}

// firstRunHeld is the profile whose network gate this run holds (set by
// FirstRunHoldNetwork: the GUI's main profile), so that the user's
// navigations in any of the run's windows, private windows and containers
// included, open it, and runs that never hold one (MCP, tools, tests of
// other features) never open a gate.
var firstRunHeld atomic.Pointer[profile.Profile]

// FirstRunHoldNetwork closes the network gate for the GUI's first run of
// a new profile, or keeps it closed for a profile whose user has not
// acted yet, and makes it this run's gate (call it before anything may
// connect, with the same conditions as the welcome page: a person's
// window, not private, not an agent). A profile already past its first
// run, or one used before (it has history, bookmarks or a JavaScript
// choice), is not held. A disk write on the first run.
func FirstRunHoldNetwork(prof *profile.Profile) error {
	if !firstRunEligible(prof) {
		return nil
	}
	st := firstRunRead(prof.Prefs())
	if st.AwaitConsent {
		firstRunHeld.Store(prof)
		return nil
	}
	if st.Welcome || !firstRunNewProfile(prof) {
		return nil
	}
	firstRunHeld.Store(prof)
	return firstRunMark(prof, func(st *firstRunState) { st.AwaitConsent = true })
}

// FirstRunRelease ends this run's hold on prof's gate (the run ends; the
// flag stays in the profile for the next start).
func FirstRunRelease(prof *profile.Profile) {
	if prof != nil {
		firstRunHeld.CompareAndSwap(prof, nil)
	}
}

// FirstRunHeldNow reports whether this run's network gate is closed (no
// download of the browser's own may start).
func FirstRunHeldNow() bool { return FirstRunNetworkHeld(firstRunHeld.Load()) }

// FirstRunNetworkHeld reports whether prof's network gate is closed: the
// browser must not connect anywhere on its own for it yet.
func FirstRunNetworkHeld(prof *profile.Profile) bool {
	if !firstRunEligible(prof) {
		return false
	}
	return firstRunRead(prof.Prefs()).AwaitConsent
}

// FirstRunConsent opens prof's network gate: the user confirmed a
// starting point, skipped the welcome page or opened a site. Subscribers
// of the prefs section firstRunKey (the GUI's list updater) see the
// change. A disk write; nothing when the gate is open.
func FirstRunConsent(prof *profile.Profile) error {
	if !FirstRunNetworkHeld(prof) {
		return nil
	}
	return firstRunMark(prof, func(st *firstRunState) { st.AwaitConsent = false })
}

// FirstRunUserNavigated opens this run's network gate, off the caller's
// goroutine, for a navigation the user started to a web page (the
// engine's top-level navigations to http and https URLs, the address
// bar's host check), in any window: opening a site is consent to
// connect. Nothing in runs that hold no gate.
func FirstRunUserNavigated() {
	if h := firstRunHeld.Load(); h != nil && FirstRunNetworkHeld(h) {
		go FirstRunConsent(h)
	}
}

// firstRunActed opens the gates of prof (the welcome page's profile) and
// of this run: the user confirmed a starting point or skipped the page.
func firstRunActed(prof *profile.Profile) {
	_ = FirstRunConsent(prof)
	if h := firstRunHeld.Load(); h != nil && h != prof {
		_ = FirstRunConsent(h)
	}
}

// FirstRunPrefsKey is the prefs section of the first run, for
// subscribers that follow the network gate (profile.PrefsChange.Extra).
const FirstRunPrefsKey = firstRunKey

// FirstRunTextHintDue reports whether text mode should show its one-line
// first-run hint for prof.
func FirstRunTextHintDue(prof *profile.Profile) bool {
	if !firstRunEligible(prof) {
		return false
	}
	return !firstRunRead(prof.Prefs()).TextHint
}

// MarkFirstRunWelcome records that about:welcome was opened for prof (a
// disk write: call it off the UI goroutine).
func MarkFirstRunWelcome(prof *profile.Profile) error {
	return firstRunMark(prof, func(st *firstRunState) { st.Welcome = true })
}

// MarkFirstRunTextHint records that text mode showed its hint.
func MarkFirstRunTextHint(prof *profile.Profile) error {
	return firstRunMark(prof, func(st *firstRunState) { st.TextHint = true })
}

func firstRunMark(prof *profile.Profile, set func(*firstRunState)) error {
	if !firstRunEligible(prof) {
		return nil
	}
	firstRunMu.Lock()
	defer firstRunMu.Unlock()
	ps := prof.Prefs()
	st := firstRunRead(ps)
	set(&st)
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return ps.SetExtra(firstRunKey, data)
}

// FirstRunBegin is the GUI's first run of prof (FirstRunWelcomeDue):
// it records that the welcome page opened and, for a new profile, applies
// the default Strict posture (welcomepage.go), so the page opens with
// Strict selected and closing it without a choice keeps Strict. A
// profile that was used before this page existed (it has history,
// bookmarks or a JavaScript choice) keeps its settings: the page only
// offers the postures. The welcome page opened again while the network
// gate is closed changes nothing (the settings may have been adjusted
// since). Applying the posture writes settings only: nothing connects
// before the gate opens. Disk writes: call it off the UI goroutine.
func FirstRunBegin(prof *profile.Profile) error {
	if !firstRunEligible(prof) || firstRunRead(prof.Prefs()).Welcome {
		return nil
	}
	var err error
	if firstRunNewProfile(prof) {
		err = ApplyPosture(prof.Prefs(), PostureStrict)
	}
	if merr := MarkFirstRunWelcome(prof); err == nil {
		err = merr
	}
	return err
}

// FirstRunTextBegin is text mode's first run of prof: a new on-disk
// profile that neither the GUI nor text mode has started before gets the
// default Strict posture, as in the GUI (FirstRunBegin). Call it before
// the first page loads; the hint is recorded by MarkFirstRunTextHint.
func FirstRunTextBegin(prof *profile.Profile) error {
	if !firstRunEligible(prof) {
		return nil
	}
	st := firstRunRead(prof.Prefs())
	if st.Welcome || st.TextHint || !firstRunNewProfile(prof) {
		return nil
	}
	return ApplyPosture(prof.Prefs(), PostureStrict)
}

// StandalonePrivatePosture gives a private profile that does not start
// from a regular profile's settings (cmd/browser -private without a set
// up profile) the default Strict posture, in memory. Private windows
// opened from a profile keep that profile's settings instead.
func StandalonePrivatePosture(prof *profile.Profile) error {
	if prof == nil || !prof.Private() || prof.Prefs() == nil {
		return nil
	}
	return ApplyPosture(prof.Prefs(), PostureStrict)
}

// firstRunNewProfile reports whether prof looks unused: no history, no
// bookmarks, no JavaScript choice.
func firstRunNewProfile(prof *profile.Profile) bool {
	if prof.Prefs().Get().JavaScriptSet {
		return false
	}
	if h := prof.History(); h != nil && h.Len() > 0 {
		return false
	}
	if b := prof.Bookmarks(); b != nil && b.Len() > 0 {
		return false
	}
	return true
}

// FirstRunTextHint is text mode's one-line first-run hint.
const FirstRunTextHint = "New here? J cycles a site's JavaScript (blocked, first-party only, allowed). ? lists the keys."
