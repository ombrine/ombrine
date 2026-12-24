package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The removed updater's sections ("updates", "updateState") are dropped
// silently when prefs.json is read, other feature sections are kept, and
// the next save writes the file without them. Imported settings
// documents lose them too.
func TestObsoleteUpdaterPrefsDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), prefsFileName)
	old := `{"version":1,"gpc":true,
 "updates":{"autoCheck":true},
 "updateState":{"lastCheck":"2026-12-20T10:00:00Z","latestVersion":"0.2.0","notified":"0.2.0","hstsReleased":"2026-12-01T00:00:00Z"},
 "secureDNS":{"mode":"off"}}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	ps := openPrefs(path)
	if ps.Extra("updates") != nil || ps.Extra("updateState") != nil {
		t.Fatal("obsolete updater sections kept")
	}
	if !ps.Get().GPC {
		t.Fatal("the other settings were not read")
	}
	if got := string(ps.Extra("secureDNS")); !strings.Contains(got, `"off"`) {
		t.Fatalf("an unrelated section was dropped: %q", got)
	}
	if err := ps.Update(func(p *Prefs) { p.GPC = false }); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["updates"]; ok {
		t.Fatalf("saved file still has \"updates\": %s", b)
	}
	if _, ok := m["updateState"]; ok {
		t.Fatalf("saved file still has \"updateState\": %s", b)
	}
	if _, ok := m["secureDNS"]; !ok {
		t.Fatalf("saved file lost \"secureDNS\": %s", b)
	}

	// a settings document exported by an older version
	info, err := ParsePrefsDocument([]byte(old))
	if err != nil {
		t.Fatal(err)
	}
	if info.Sections != 1 {
		t.Fatalf("document counts %d feature sections, want 1 (secureDNS)", info.Sections)
	}
	mem := NewMemoryPrefs(DefaultPrefs())
	if err := mem.ImportPrefsDocument([]byte(old), true); err != nil {
		t.Fatal(err)
	}
	if mem.Extra("updates") != nil || mem.Extra("updateState") != nil || mem.Extra("secureDNS") == nil {
		t.Fatal("import kept the updater sections or lost the others")
	}
}
