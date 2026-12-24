package ui

import (
	"strings"
	"testing"
	"time"

	"browser/engine"
)

// TestMemGovernorStopsHeaviestBackgroundTab: under memory pressure the
// heaviest background tab is stopped with the "too much memory" page;
// the active tab and lighter tabs are left alone, and the browser keeps
// working.
func TestMemGovernorStopsHeaviestBackgroundTab(t *testing.T) {
	srv := tabServer(t)
	savePressure, saveEvery, saveCool, saveMin := governorPressure, govCheckEvery, govCooldown, govMinWeight
	saveSettle := govTrimSettle
	govTrimSettle = time.Millisecond // (the cache trim that comes first)
	t.Cleanup(func() { govTrimSettle = saveSettle })
	// (a cleanup registered before startTabs: it runs after the browser
	// quit, so the UI goroutine no longer reads these)
	t.Cleanup(func() {
		governorPressure, govCheckEvery, govCooldown, govMinWeight = savePressure, saveEvery, saveCool, saveMin
		gov.mu.Lock()
		gov.lastStop, gov.stopped, gov.checked, gov.cands = time.Time{}, nil, nil, nil
		gov.mu.Unlock()
	})
	var pressure bool
	governorPressure = func() bool { return pressure }
	govCheckEvery, govCooldown, govMinWeight = time.Millisecond, time.Hour, 4<<20

	h := startTabs(t, Config{Home: srv.URL + "/p/1"}, false)
	h.waitFor("p1", func() bool { return !h.b.cur().loading && tabTitle(h.b.cur()) != "New Tab" })
	var light, heavy, active *tab
	h.on(func() { light = h.b.cur(); h.b.newTab(srv.URL + "/heavy?0"); heavy = h.b.cur() })
	h.waitFor("heavy", func() bool { return strings.HasPrefix(tabTitle(heavy), "Heavy") && !heavy.loading })
	h.openTabs(srv, 2, 1)
	h.on(func() { active = h.b.cur() })
	// the weight includes the script heap, refreshed now and then by the
	// page loop (engine jsWeightEvery): wait for it rather than sample once
	h.waitFor("heavy tab weighed", func() bool {
		hw := heavy.page.MemoryWeight()
		return hw >= govMinWeight && hw > light.page.MemoryWeight()
	})
	var lw, hw int64
	var stops0 int
	h.on(func() {
		gov.mu.Lock()
		stops0 = gov.stops
		gov.lastStop = time.Time{}
		gov.stopped = nil
		gov.checked = nil
		gov.mu.Unlock()
		lw, hw = light.page.MemoryWeight(), heavy.page.MemoryWeight()
		pressure = true
	})
	t.Logf("weights: light %d KB, heavy %d KB", lw>>10, hw>>10)
	if hw <= lw || hw < govMinWeight {
		t.Fatalf("heavy tab not heavier: %d vs %d", hw, lw)
	}
	waitUntil(t, "heavy tab stopped", func() bool {
		stopped := false
		doc(t, heavy, func(d *engine.Doc) {
			stopped = d.Document() != nil && d.Document().DocumentElement() != nil && strings.Contains(d.Document().DocumentElement().TextContent(), "too much memory")
		})
		return stopped
	})
	h.on(func() {
		pressure = false
		if h.b.cur() != active {
			t.Error("the active tab changed")
		}
		if !strings.Contains(h.b.tx.toast, "too much memory") {
			t.Errorf("toast %q", h.b.tx.toast)
		}
		gov.mu.Lock()
		n := gov.stops - stops0
		gov.mu.Unlock()
		if n != 1 {
			t.Errorf("%d tabs stopped, want 1", n)
		}
	})
	for _, tb := range []*tab{light, active} {
		doc(t, tb, func(d *engine.Doc) {
			if strings.Contains(d.Document().DocumentElement().TextContent(), "too much memory") {
				t.Errorf("tab %q stopped", tabTitle(tb))
			}
		})
	}
	// the active tab still runs script
	h.on(func() { active.page.Eval("document.title='still alive'") })
	h.waitFor("active tab alive", func() bool { return tabTitle(active) == "still alive" })
}
