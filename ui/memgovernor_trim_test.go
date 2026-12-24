package ui

import (
	"strings"
	"testing"
	"time"
)

// TestMemGovernorTrimsFirst: under pressure the governor trims caches
// before it stops any tab, and stops none if the trim was enough.
func TestMemGovernorTrimsFirst(t *testing.T) {
	srv := tabServer(t)
	savePressure, saveEvery, saveCool, saveMin, saveTrimEvery, saveSettle := governorPressure, govCheckEvery, govCooldown, govMinWeight, govTrimEvery, govTrimSettle
	t.Cleanup(func() {
		governorPressure, govCheckEvery, govCooldown, govMinWeight, govTrimEvery, govTrimSettle = savePressure, saveEvery, saveCool, saveMin, saveTrimEvery, saveSettle
		gov.mu.Lock()
		gov.lastStop, gov.lastTrim, gov.stopped, gov.checked, gov.cands = time.Time{}, time.Time{}, nil, nil, nil
		gov.mu.Unlock()
	})
	var pressure bool
	// the pressure ends once the caches were trimmed (gov.mu is held by
	// the caller, tickMemGovernor)
	var trims0 int
	governorPressure = func() bool { return pressure && gov.trims == trims0 }
	govCheckEvery, govCooldown, govMinWeight, govTrimEvery, govTrimSettle = time.Millisecond, time.Hour, 4<<20, time.Hour, 20*time.Millisecond

	h := startTabs(t, Config{Home: srv.URL + "/p/1"}, false)
	h.waitFor("p1", func() bool { return !h.b.cur().loading && tabTitle(h.b.cur()) != "New Tab" })
	var heavy *tab
	h.on(func() { h.b.newTab(srv.URL + "/heavy?0"); heavy = h.b.cur() })
	h.waitFor("heavy", func() bool { return strings.HasPrefix(tabTitle(heavy), "Heavy") && !heavy.loading })
	h.openTabs(srv, 2, 1)
	var stops0 int
	h.on(func() {
		gov.mu.Lock()
		stops0, trims0 = gov.stops, gov.trims
		gov.lastStop, gov.lastTrim, gov.stopped, gov.checked = time.Time{}, time.Time{}, nil, nil
		gov.mu.Unlock()
		pressure = true
	})
	waitUntil(t, "caches trimmed", func() bool {
		gov.mu.Lock()
		defer gov.mu.Unlock()
		return gov.trims > trims0
	})
	time.Sleep(150 * time.Millisecond) // many checks, past govTrimSettle
	h.on(func() {
		pressure = false
		gov.mu.Lock()
		stops, trims := gov.stops-stops0, gov.trims-trims0
		gov.mu.Unlock()
		if trims != 1 {
			t.Errorf("%d trims, want 1", trims)
		}
		if stops != 0 {
			t.Errorf("%d tabs stopped although the trim ended the pressure", stops)
		}
	})
}
