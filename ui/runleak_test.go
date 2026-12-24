package ui

import (
	"runtime"
	"testing"
	"time"
	"weak"

	"browser/profile"
	"browser/profile/vault"
)

// TestRunEndReleasesProfileRegistries: a profile outlives the run that
// used it (tests, and a later run with the same profile), so the
// process-wide registries keyed by profile (assistant state, password
// vault, containers) drop the run's entries when it ends, and its
// windows end their prefs subscriptions: each of them reached the run's
// windows and every page of their tabs, which stayed in memory for good.
func TestRunEndReleasesProfileRegistries(t *testing.T) {
	srv := tabServer(t)
	prof, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer prof.Close()
	h := startTabs(t, Config{Profile: prof, Home: srv.URL + "/p/0"}, false)
	h.waitFor("first tab", func() bool { return len(h.b.tabs) == 1 && !h.b.tabs[0].loading })
	var wb weak.Pointer[Browser]
	var wp weak.Pointer[tab]
	h.on(func() {
		b := h.b
		wb, wp = weak.Make(b), weak.Make(b.tabs[0])
		if assistAppFor(b.app, prof) == nil {
			t.Error("no assistant state")
		}
		if b.ctrState() == nil {
			t.Error("no container state")
		}
		// as vault() registers it, without the OS keyring
		pwVaults.mu.Lock()
		if pwVaults.m == nil {
			pwVaults.m = map[*profile.Profile]*vault.Vault{}
			pwVaults.owner = map[*profile.Profile]*app{}
		}
		pwVaults.m[prof], pwVaults.owner[prof] = vault.NewPending(prof.Dir()), b.app
		pwVaults.mu.Unlock()
	})
	h.stop()
	h.b = nil

	assistReg.mu.Lock()
	_, a := assistReg.byProf[prof]
	assistReg.mu.Unlock()
	pwVaults.mu.Lock()
	_, v := pwVaults.m[prof]
	pwVaults.mu.Unlock()
	ctrReg.mu.Lock()
	_, c := ctrReg.m[prof]
	ctrReg.mu.Unlock()
	if a || v || c {
		t.Errorf("registries keep the ended run's profile: assistant %v, vault %v, containers %v", a, v, c)
	}
	// the window and its tab are collectable while the profile lives on
	deadline := time.Now().Add(5 * time.Second)
	for (wb.Value() != nil || wp.Value() != nil) && time.Now().Before(deadline) {
		runtime.GC()
		time.Sleep(20 * time.Millisecond)
	}
	if wb.Value() != nil || wp.Value() != nil {
		t.Errorf("the ended run's window (%v) or tab (%v) is still reachable", wb.Value() != nil, wp.Value() != nil)
	}
	runtime.KeepAlive(prof)
}
