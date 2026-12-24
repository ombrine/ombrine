package webapi

import (
	"testing"
	"time"

	"browser/js"
)

type memTestHost struct {
	Host
	now time.Time
}

func (h memTestHost) Now() time.Time { return h.now }

func TestMemoryInfoCloseClearsCache(t *testing.T) {
	w := &Window{
		host: memTestHost{now: time.Unix(1_700_000_000, 0)},
		rt:   js.New(),
	}
	used, total := w.heapSizes()
	if used == 0 || total == 0 || w.perf.memInfo.used == 0 || w.perf.memInfo.at.IsZero() {
		t.Fatalf("expected populated per-window cache, got %+v", w.perf.memInfo)
	}
	w.clearMemoryInfo()
	w.closed = true
	if w.perf.memInfo.used != 0 || w.perf.memInfo.total != 0 || !w.perf.memInfo.at.IsZero() {
		t.Fatalf("clearMemoryInfo did not zero cache: %+v", w.perf.memInfo)
	}
	if u, tot := w.heapSizes(); u != 10000000 || tot != 10000000 || w.perf.memInfo.used != 0 {
		t.Fatalf("closed window heapSizes = (%d, %d) cache=%+v", u, tot, w.perf.memInfo)
	}
}
