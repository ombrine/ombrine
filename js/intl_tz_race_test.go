package js

import (
	"sync"
	"testing"
)

// TestIntlSystemZoneConcurrent: independent runtimes, one goroutine each
// (pages, workers), resolve the default time zone at the same moment.
// The system zone name used to be a package-level string filled lazily
// without synchronisation: concurrent first use raced on it (external
// review docs/js-native-surface-review.md; race sweep 2026-12-24) and a
// torn string read is memory corruption. Run alone under -race to
// exercise the first use (-run TestIntlSystemZoneConcurrent).
func TestIntlSystemZoneConcurrent(t *testing.T) {
	const n = 16
	rts := make([]*Runtime, n)
	for i := range rts {
		rts[i] = New()
	}
	start := make(chan struct{})
	got := make([]string, n)
	var wg sync.WaitGroup
	for i, rt := range rts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			v, err := rt.RunScript("tz.js", `new Intl.DateTimeFormat().resolvedOptions().timeZone`)
			if err != nil {
				t.Error(err)
				return
			}
			got[i] = v.StringValue()
		}()
	}
	close(start)
	wg.Wait()
	for i, s := range got {
		if s == "" || s != got[0] {
			t.Fatalf("runtime %d: time zone %q, runtime 0: %q", i, s, got[0])
		}
	}
}
