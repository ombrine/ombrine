package main

import (
	"browser/engine"
	"browser/profile"
)

// The default Strict posture (engine/welcomepage.go) for the profiles a
// person starts with: the GUI applies it to a new profile on its first
// run (ui/firstrun.go), text mode does the same (FirstRunTextBegin), and
// a standalone -private run (no regular profile set up to inherit
// settings from) starts in Strict. Headless runs, -dump, -mcp and the
// test harnesses keep the plain defaults; so do -no-first-run sessions.

// applyPersonPosture applies the posture to prof, opened for dir (GUI or
// text mode) before its first page loads.
func applyPersonPosture(prof *profile.Profile, dir string, private, noFirstRun bool) {
	if noFirstRun || prof == nil {
		return
	}
	var err error
	switch {
	case private || prof.Private():
		if !profile.PrefsExist(dir) {
			err = engine.StandalonePrivatePosture(prof)
		}
	case textModeStart:
		err = engine.FirstRunTextBegin(prof)
	}
	if err != nil {
		warn("privacy settings:", err)
	}
}

// textModeStart is set by runTUI: text mode applies the first-run posture
// itself (the GUI does it in ui/firstrun.go when the welcome page opens).
var textModeStart bool
