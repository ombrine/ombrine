package main

import (
	"slices"
	"testing"

	"browser/contentblock"
	"browser/engine"
	"browser/profile"
)

// A -private run starts in Strict only without a set-up profile; with one
// it keeps that profile's settings, and -no-first-run keeps the defaults.
func TestApplyPersonPosturePrivate(t *testing.T) {
	empty := t.TempDir()
	p := openProfileDir(empty, true)
	applyPersonPosture(p, empty, true, false)
	if engine.CurrentPosture(p.Prefs()) != engine.PostureStrict {
		t.Fatalf("standalone -private: %q", engine.CurrentPosture(p.Prefs()))
	}
	for _, id := range contentblock.RecommendedThreatLists() { // every posture turns them on
		if !slices.Contains(p.Prefs().Get().BlockLists, id) {
			t.Fatalf("standalone -private without threat list %s", id)
		}
	}
	p = openProfileDir(empty, true)
	applyPersonPosture(p, empty, true, true)
	if p.Prefs().Get().HTTPSOnly {
		t.Fatal("-no-first-run got Strict")
	}
	// a set-up profile: its settings are inherited, not replaced
	dir := t.TempDir()
	reg, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	_ = engine.ApplyPosture(reg.Prefs(), engine.PostureChromeLike)
	reg.Close()
	p = openProfileDir(dir, true)
	applyPersonPosture(p, dir, true, false)
	if got := engine.CurrentPosture(p.Prefs()); got != engine.PostureChromeLike {
		t.Fatalf("-private next to a Chrome-like profile: %q", got)
	}
}
