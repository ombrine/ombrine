package engine

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"browser/dom"
)

// Hostile pages against the aggregate budgets (RES-01, RES-02, GO-04):
// each one is stopped by its budget, the process survives, and another
// tab keeps working meanwhile.

func heapInuseMB() uint64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapInuse >> 20
}

// countNodes returns the nodes of the page's current document.
func countNodes(tp *testPage) int {
	n := -1
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	tp.Do(ctx, func(d *Doc) {
		n = 0
		for x := d.Document().Root(); x != nil; {
			n++
			if x.FirstChild != nil {
				x = x.FirstChild
				continue
			}
			for x != nil && x.NextSibling == nil {
				x = x.Parent
			}
			if x != nil {
				x = x.NextSibling
			}
		}
	})
	return n
}

// logResponsive reports how soon a task runs on tp (at most d).
func logResponsive(t *testing.T, tp *testPage, what string, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	start := time.Now()
	ok := tp.Do(ctx, func(*Doc) {})
	t.Logf("%s: task ran %v after %v", what, ok, time.Since(start).Round(time.Microsecond))
}

// responsive checks that a task on tp runs within d.
func responsive(t *testing.T, tp *testPage, what string, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	start := time.Now()
	if !tp.Do(ctx, func(*Doc) {}) {
		t.Errorf("%s: page not responsive within %v", what, d)
		return
	}
	t.Logf("%s: a task ran after %v", what, time.Since(start).Round(time.Microsecond))
}

const termLog = "warn Script terminated: out of memory: DOM size limit"

func TestHostilePagesBudgets(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy")
	}
	// The default run is scaled down by 10 (shared test machines); set
	// BROWSER_HOSTILE_FULL=1 for the full sizes (a million nodes, several
	// GB of heap, a few minutes).
	k := 10
	if os.Getenv("BROWSER_HOSTILE_FULL") != "" {
		k = 1
	}
	million := 1000000 / k
	// guardLayout stops an over-budget page whose layout pass outlasts
	// this; at 2 s whether /text trips depends on the host's speed
	saveGuard := layoutOverBudget.Swap(int64(time.Millisecond))
	defer layoutOverBudget.Store(saveGuard)
	// Safety for shared machines: a soft memory limit for the run, and a
	// watchdog that ends the test binary (with stacks) if a page escapes
	// its budgets anyway, before it can exhaust the host.
	old := debug.SetMemoryLimit(int64(6<<30) / int64(k))
	defer debug.SetMemoryLimit(old)
	ceiling := uint64(24<<30) / uint64(k)
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	deadline := time.Now().Add(time.Duration(30/k) * 2 * time.Minute) // 6 min scaled, 1 h full
	go func() {
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stopWatch:
				return
			case <-tick.C:
			}
			if h := heapInuseMB(); h<<20 > ceiling {
				panic(fmt.Sprintf("TestHostilePagesBudgets: heap in use %d MB over the test ceiling %d MB: a hostile page escaped its budgets", h, ceiling>>20))
			}
			if time.Now().After(deadline) {
				panic("TestHostilePagesBudgets: past its deadline (a hostile page hung its loop)")
			}
		}
	}()
	s := newServer(t, map[string]string{
		// a million nodes: allowed (under the default page limit)
		// (built by the parser: a million appendChild calls take longer
		// than the 30 s script time limit)
		"/million": fmt.Sprintf(`<!DOCTYPE html><body><script>
var t0=performance.now();
document.body.innerHTML = '<i></i>'.repeat(%d);
console.log('million ' + document.body.childNodes.length + ' ' + Math.round(performance.now()-t0));
</script>`, million),
		// unbounded node creation, script catching what it can
		"/nodes": `<!DOCTYPE html><body><script>
var n = 0;
try { for (;;) { document.body.appendChild(document.createElement('div')); n++ } } catch (e) { console.log('caught ' + e) }
</script><script>console.log('next script runs ' + n)</script>`,
		// huge text (with break opportunities: a multi-megabyte unbroken
		// word is a layout problem, see layout/TODO.md)
		"/text": `<!DOCTYPE html><body><script>
var big = 'lorem ipsum '.repeat((1 << 18) / ` + fmt.Sprint(k) + `), keep = [];
for (;;) keep.push(document.body.appendChild(document.createTextNode(big + keep.length)));
</script>`,
		// huge innerHTML
		"/inner": `<!DOCTYPE html><body><div id=old></div><script>
document.body.innerHTML = '<p>x</p>'.repeat(` + fmt.Sprint(3000000/k) + `);
</script><script>console.log('inner old kept ' + !!document.getElementById('old'))</script>`,
		// thousands of sockets
		"/sockets": `<!DOCTYPE html><body><script>
var ok = 0, refused = 0;
for (let i = 0; i < 5000; i++) { try { new WebSocket('ws://' + location.host + '/ws' + i); ok++ } catch (e) { refused++ } }
console.log('sockets ' + ok + ' ' + refused);
</script>`,
		"/plain": `<!DOCTYPE html><title>plain</title><p id=p>hello</p><script>console.log('plain ok ' + (1+1))</script>`,
	})
	other := newWebPage(t)
	defer other.Close()
	other.Navigate(s.URL + "/plain")
	other.waitFor("plain", func(d *Doc) bool { return d.ds != nil && d.ds.parseDone })

	heap0 := heapInuseMB()
	type hostile struct {
		path         string
		nodes        int64 // page limits (0: default)
		weight       int64
		maxNodes     int // after the run
		wantLog      string
		wantExceeded bool
		wantStopped  bool // replaced by the out-of-memory page (guardLayout)
	}
	cases := []hostile{
		{path: "/million", wantLog: fmt.Sprintf("log million %d", million)},
		// (the termination is uncatchable, and the parser stops at the
		// next element: the page is over its budget)
		{path: "/nodes", nodes: 300000 / int64(k), maxNodes: 400000 / k, wantLog: termLog, wantExceeded: true},
		{path: "/text", weight: 48 << 20 / int64(k), maxNodes: 1000, wantLog: termLog, wantExceeded: true, wantStopped: true},
		// (the parse is abandoned before the old children are replaced;
		// its nodes stop counting, so the next script runs)
		{path: "/inner", nodes: 300000 / int64(k), maxNodes: 1000, wantLog: "log inner old kept true", wantExceeded: true},
		{path: "/sockets", wantLog: "log sockets"},
	}
	for _, c := range cases {
		tp := newWebPage(t)
		// a background tab, the other one in front; except the page that
		// must be stopped by guardLayout, so it lays out on any host
		tp.SetVisible(c.wantStopped)
		if c.nodes > 0 || c.weight > 0 {
			tp.DOMBudget().SetLimits(c.weight, c.nodes)
		}
		start := time.Now()
		tp.Navigate(s.URL + c.path)
		waitUntilT(t, c.path+" parsed", time.Minute, func() bool {
			ok := false
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			tp.Do(ctx, func(d *Doc) { ok = d.ds != nil && d.ds.url.Path == c.path && d.ds.parseDone })
			return ok
		})
		if c.wantLog != "" {
			deadline := time.Now().Add(30 * time.Second)
			for len(tp.logs.get(c.wantLog)) == 0 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if len(tp.logs.get(c.wantLog)) == 0 {
				t.Errorf("%s: no %q; logs: %.600v", c.path, c.wantLog, tp.logs.get(""))
			}
		}
		if c.wantStopped {
			waitUntilT(t, c.path+" stopped", 30*time.Second, func() bool {
				ok := false
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				tp.Do(ctx, func(d *Doc) {
					ok = d.ds != nil && d.Document().DocumentElement() != nil &&
						strings.Contains(d.Document().DocumentElement().TextContent(), "too much memory")
				})
				return ok
			})
		}
		el := time.Since(start)
		w, n := tp.DOMBudget().Usage()
		nodes := countNodes(tp)
		t.Logf("%s: done after %v; budget weight %d MB, %d nodes (exceeded %v); document %d nodes; heap in use %d MB (start %d MB); logs %.300v",
			c.path, el.Round(time.Millisecond), w>>20, n, tp.DOMBudget().Exceeded(), nodes, heapInuseMB(), heap0, tp.logs.get("log "))
		if c.maxNodes > 0 && nodes > c.maxNodes {
			t.Errorf("%s: %d nodes past the budget", c.path, nodes)
		}
		if c.wantExceeded && len(tp.logs.get(termLog)) == 0 {
			t.Errorf("%s: no termination logged; logs %.600v", c.path, tp.logs.get(""))
		}
		logResponsive(t, tp, c.path+" (hostile page itself)", 30*time.Second)
		// another tab keeps working meanwhile
		responsive(t, other, c.path+" (other tab)", time.Second)
		before := len(other.logs.get("log plain ok 2"))
		other.Navigate(s.URL + "/plain?" + strings.TrimPrefix(c.path, "/"))
		other.waitFor("plain reload", func(d *Doc) bool { return len(other.logs.get("log plain ok 2")) > before })
		tp.Close()
	}
	runtime.GC()
	t.Logf("heap in use after closing the hostile pages: %d MB (process DOM total %d MB)", heapInuseMB(), dom.ProcessBudgetUsage()>>20)
}

// TestStopOutOfMemory: the governor's action replaces the document by the
// error page and frees the page's DOM.
func TestStopOutOfMemory(t *testing.T) {
	s := newServer(t, map[string]string{
		"/heavy": `<!DOCTYPE html><title>heavy</title><body><script>
for (let i = 0; i < 200000; i++) document.body.appendChild(document.createElement('div'));
setInterval(function () { for (let i = 0; i < 1000; i++) document.body.appendChild(document.createElement('div')) }, 10);
console.log('built');
</script>`,
	})
	tp := newWebPage(t)
	defer tp.Close()
	tp.Navigate(s.URL + "/heavy")
	deadline := time.Now().Add(testTimeout)
	for len(tp.logs.get("log built")) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	w0 := tp.MemoryWeight()
	if w0 < 200000*dom.BudgetNodeCost {
		t.Fatalf("MemoryWeight %d after 200k nodes", w0)
	}
	tp.StopOutOfMemory()
	tp.waitFor("error page", func(d *Doc) bool {
		return d.ds != nil && d.ds.parseDone && d.Document().DocumentElement() != nil && strings.Contains(d.Document().DocumentElement().TextContent(), "too much memory")
	})
	waitUntilT(t, "weight drops", 10*time.Second, func() bool { return tp.MemoryWeight() < w0/10 })
	dw, dn := tp.DOMBudget().Usage()
	t.Logf("after: DOM %d MB (%d nodes), images %d MB, JS %d MB", dw>>20, dn, tp.mem.imgBytes.Load()>>20, tp.jsWeight.Load()>>20)
	t.Logf("MemoryWeight %d MB before, %d MB after", w0>>20, tp.MemoryWeight()>>20)
	if n := countNodes(tp); n > 200 {
		t.Errorf("error page has %d nodes", n)
	}
	if u := tp.url(); !strings.HasSuffix(u, "/heavy") {
		t.Errorf("address after the stop %q (Reload must load the page again)", u)
	}
}

// TestStopOutOfMemoryCutsLayout: a page whose render step is stuck in
// layout (multi-megabyte unbroken words, under the DOM budget; see
// layout/TODO.md) is still replaced by the error page: StopOutOfMemory
// abandons the layout, outside script.
func TestStopOutOfMemoryCutsLayout(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy")
	}
	old := debug.SetMemoryLimit(2 << 30)
	defer debug.SetMemoryLimit(old)
	s := newServer(t, map[string]string{
		"/words": `<!DOCTYPE html><body><script>
var big = 'x'.repeat(8 << 20);
for (let i = 0; i < 4; i++) document.body.appendChild(document.createTextNode(big + i));
console.log('built');
</script>`,
	})
	tp := newWebPage(t)
	defer tp.Close()
	tp.Navigate(s.URL + "/words")
	waitUntilT(t, "built", testTimeout, func() bool { return len(tp.logs.get("log built")) > 0 })
	time.Sleep(300 * time.Millisecond) // the render step is under way
	start := time.Now()
	tp.StopOutOfMemory()
	waitUntilT(t, "error page", time.Minute, func() bool {
		ok := false
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		tp.Do(ctx, func(d *Doc) {
			ok = d.ds != nil && d.ds.parseDone && d.Document().DocumentElement() != nil &&
				strings.Contains(d.Document().DocumentElement().TextContent(), "too much memory")
		})
		return ok
	})
	t.Logf("error page after %v; heap in use %d MB", time.Since(start).Round(time.Millisecond), heapInuseMB())
	if el := time.Since(start); el > 15*time.Second {
		t.Errorf("the stuck page was replaced after %v", el)
	}
}

func waitUntilT(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Errorf("timeout waiting for %s", what)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}
