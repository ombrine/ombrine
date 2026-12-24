package ui

import (
	"strings"
	"testing"
	"time"

	"browser/engine"
)

// TestMemGovernorLastResort: with no background tab worth stopping, the
// visible tab is left alone under ordinary pressure, and stopped once the
// live heap is past the hard limit (the system is about to kill the
// browser).
func TestMemGovernorLastResort(t *testing.T) {
	srv := tabServer(t)
	savePressure, saveCritical, saveEvery, saveCool, saveMin := governorPressure, governorCritical, govCheckEvery, govCooldown, govMinWeight
	saveSettle := govTrimSettle
	govTrimSettle = time.Millisecond // (the cache trim that comes first)
	t.Cleanup(func() { govTrimSettle = saveSettle })
	t.Cleanup(func() {
		governorPressure, governorCritical, govCheckEvery, govCooldown, govMinWeight = savePressure, saveCritical, saveEvery, saveCool, saveMin
		gov.mu.Lock()
		gov.lastStop, gov.stopped, gov.checked, gov.cands, gov.critical = time.Time{}, nil, nil, nil, nil
		gov.mu.Unlock()
	})
	var pressure, critical bool
	governorPressure = func() bool { return pressure }
	governorCritical = func() bool { return critical }
	govCheckEvery, govCooldown, govMinWeight = time.Millisecond, time.Hour, 4<<20

	h := startTabs(t, Config{Home: srv.URL + "/heavy?0"}, false)
	var heavy *tab
	h.on(func() { heavy = h.b.cur() })
	h.waitFor("heavy", func() bool { return strings.HasPrefix(tabTitle(heavy), "Heavy") && !heavy.loading })
	h.waitFor("weight", func() bool { return heavy.page.MemoryWeight() >= govMinWeight })
	stopped := func() (s bool) {
		doc(t, heavy, func(d *engine.Doc) {
			s = d.Document() != nil && d.Document().DocumentElement() != nil && strings.Contains(d.Document().DocumentElement().TextContent(), "too much memory")
		})
		return s
	}
	var stops0 int
	h.on(func() {
		gov.mu.Lock()
		stops0 = gov.stops
		gov.lastStop, gov.stopped, gov.checked = time.Time{}, nil, nil
		gov.mu.Unlock()
		pressure = true
	})
	time.Sleep(200 * time.Millisecond) // many checks
	h.on(func() {
		gov.mu.Lock()
		n := gov.stops - stops0
		gov.mu.Unlock()
		if n != 0 {
			t.Errorf("%d tabs stopped under ordinary pressure with only a visible tab", n)
		}
	})
	if stopped() {
		t.Fatal("the visible tab was stopped under ordinary pressure")
	}
	h.on(func() { critical = true })
	waitUntil(t, "visible tab stopped past the hard limit", stopped)
	h.on(func() {
		pressure, critical = false, false
		gov.mu.Lock()
		n := gov.stops - stops0
		gov.mu.Unlock()
		if n != 1 {
			t.Errorf("%d stops, want 1", n)
		}
		if h.b.cur() != heavy {
			t.Error("the active tab changed")
		}
	})
}
