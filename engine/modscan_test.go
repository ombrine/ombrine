package engine

import (
	"fmt"
	"runtime"
	"runtime/metrics"
	"testing"
	"time"

	"browser/js"
)

// peakHeapDuring returns how far the live heap grew above its starting
// point while f ran (sampled every millisecond).
func peakHeapDuring(f func()) int64 {
	runtime.GC()
	heap := func() int64 {
		s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
		metrics.Read(s)
		return int64(s[0].Value.Uint64())
	}
	base := heap()
	peak := base
	stop := make(chan struct{})
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		for {
			if h := heap(); h > peak {
				peak = h
			}
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	f()
	close(stop)
	<-sampled
	return peak - base
}

// Many script-inserted module scripts sharing one large source: finding
// each one's imports used to parse it to a full tree on a goroutine of
// its own, all at once (12 copies of 1 MB: +670 MB; 48: out of memory).
// The scans now go through a process-wide semaphore and keep no
// statement trees, so the heap grows about as much as for the same
// number of classic scripts (whose execution parses and compiles them
// too).
func TestModuleScriptFanoutBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("runs 32 scripts of 1 MB")
	}
	const k, n = 16, 250000
	peak := func(typ string) int64 {
		s := newServer(t, map[string]string{
			"/p": fmt.Sprintf(`<!DOCTYPE html><html><head><script>
var big = "import '/dep.js'; var x;" + "x=1;".repeat(%d) + "window.ran=(window.ran||0)+1; if (window.ran == %d) console.log('allran');";
if (%q != 'module') big = big.replace("import '/dep.js';", "");
for (var i = 0; i < %d; i++) { var s = document.createElement('script'); s.type = %q; s.textContent = big; document.head.appendChild(s); }
</script></head><body>x</body></html>`, n, k, typ, k, typ),
			"/dep.js": "window.dep=1",
		})
		// (memory is measured here, not time: 16 compiles of 1 MB can take
		// longer than the default time limit on a loaded machine)
		tp := newWebPage(t, func(c *Config) { c.ScriptTimeLimit = 2 * time.Minute })
		defer tp.Close()
		// start cold: with the script already in the code cache (an
		// earlier run of this test in the process), the classic half
		// compiles nothing and the comparison below means nothing
		js.ClearCodeCache()
		return peakHeapDuring(func() {
			tp.load(s.URL + "/p")
			tp.waitFor(typ+" scripts", func(d *Doc) bool { return tp.logs.has("log allran") })
		})
	}
	classic := peak("text/javascript")
	module := peak("module")
	t.Logf("%d scripts of 1 MB: peak heap +%d MiB as classic scripts, +%d MiB as modules", k, classic>>20, module>>20)
	if module > 3*classic+64<<20 {
		t.Errorf("module scripts grew the heap by %d MiB, classic scripts by %d MiB", module>>20, classic>>20)
	}
}
