package engine

import (
	"encoding/json"
	"sync"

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

// firstRunKey is the profile.PrefStore extra section of the first run.
const firstRunKey = "firstRun"

type firstRunState struct {
	Welcome  bool `json:"welcome,omitempty"`  // about:welcome was opened by the GUI
	TextHint bool `json:"textHint,omitempty"` // text mode showed its hint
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
// for prof: an on-disk profile whose welcome page was never opened.
func FirstRunWelcomeDue(prof *profile.Profile) bool {
	if !firstRunEligible(prof) {
		return false
	}
	return !firstRunRead(prof.Prefs()).Welcome
}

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
// offers the postures. Disk writes: call it off the UI goroutine.
func FirstRunBegin(prof *profile.Profile) error {
	if !firstRunEligible(prof) {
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
