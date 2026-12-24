package engine

import (
	"strings"
	"testing"
	"time"
)

func TestDOMProcessBudgetScales(t *testing.T) {
	const gib = int64(1) << 30
	for _, c := range []struct{ phys, want int64 }{
		{0, 2 * gib},
		{1 * gib, gib / 10 * 6}, // capped at 60% of memory
		{2 * gib, 768 << 20},    // the floor
		{3 * gib, 768 << 20},    // a 3 GB phone
		{4 * gib, 1 * gib},      // a quarter
		{8 * gib, 2 * gib},      //
		{64 * gib, 16 * gib},    //
	} {
		if got := domProcessBudget(c.phys); got != c.want {
			t.Errorf("domProcessBudget(%d MiB) = %d MiB, want %d MiB", c.phys>>20, got>>20, c.want>>20)
		}
		if c.phys > 0 && domProcessBudget(c.phys) > c.phys/10*6 {
			t.Errorf("domProcessBudget(%d MiB) over 60%% of memory", c.phys>>20)
		}
	}
}

// TestStopOutOfMemoryPreemptsQueuedTasks: once the memory governor stops
// a page, the error page commits before the page's queued tasks run:
// they would find the budget abandoned and every innerHTML refused (the
// dogfood saw dozens of "QuotaExceededError: the DOM size limit of the
// page is exceeded" on reddit and nytimes, pages far under the limit).
func TestStopOutOfMemoryPreemptsQueuedTasks(t *testing.T) {
	s := newServer(t, map[string]string{
		"/busy": `<!DOCTYPE html><title>busy</title><body><script>
let n = 0;
function tick() {
  n++;
  try { document.body.innerHTML = '<p>' + n + '</p>'; } catch (e) { console.log('ERR ' + e.name + ': ' + e.message); }
  if (n < 1000000) setTimeout(tick, 0);
}
for (let i = 0; i < 500; i++) setTimeout(tick, 0);
console.log('started');
</script>`,
	})
	tp := newWebPage(t)
	tp.Navigate(s.URL + "/busy")
	waitUntil(t, "started", func() bool { return len(tp.logs.get("log started")) > 0 })
	time.Sleep(100 * time.Millisecond) // the timer flood is running
	tp.StopOutOfMemory()
	tp.waitFor("error page", func(d *Doc) bool { return d.Document().Title() == "This page used too much memory" })
	for _, l := range tp.logs.get("log ERR ") {
		if strings.Contains(l, "QuotaExceeded") || strings.Contains(l, "DOM size") {
			t.Fatalf("the stopped page's script saw %q (and %d errors in all)", l, len(tp.logs.get("log ERR ")))
		}
	}
	// at most the timer batch running when the page was stopped
	if n := len(tp.logs.get("log ERR ")); n > 500 {
		t.Errorf("%d tasks of the stopped page ran into the abandoned budget", n)
	}
	t.Logf("%d callbacks ran into the abandoned budget", len(tp.logs.get("log ERR ")))
}
