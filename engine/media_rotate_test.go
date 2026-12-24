package engine

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"testing"
	"time"

	"browser/media/mediatest"
)

// TestMediaRotationFreesPlayers: a live page that creates a 720p
// <video>, plays it briefly, removes it and drops it, over and over (an
// ad rotation), must not keep the players of the removed elements. Each
// abandoned player holds about 11 MB of decoded frames and its
// goroutines; before the fix they were kept until the window closed
// (16 rounds: about 180 MB and 20 goroutines more).
func TestMediaRotationFreesPlayers(t *testing.T) {
	if testing.Short() {
		t.Skip("plays 32 videos")
	}
	mediatest.Register()
	spec := mediatest.Spec{Video: true, W: 1280, H: 720, FPS: 30, Duration: 4 * time.Second}
	init := mediatest.Header(spec)
	seg := mediatest.EncodeSamples(spec.Samples(0, 4*time.Second))
	file := mediatest.File(spec)
	const rounds = 16
	for _, mode := range []string{"mse", "file"} {
		t.Run(mode, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/init":
					w.Write(init)
				case "/seg":
					w.Write(seg)
				case "/file":
					w.Header().Set("Content-Type", "video/x-fake")
					w.Write(file)
				default:
					w.Header().Set("Content-Type", "text/html")
					w.Write([]byte(`<!doctype html><body><div id=slot></div><script>
const MODE = '` + mode + `', ROUNDS = ` + strconv.Itoa(rounds) + `;
const upd = sb => new Promise(r => sb.addEventListener('updateend', r, { once: true }));
async function round(i, init, seg) {
  const v = document.createElement('video');
  v.muted = true; v.width = 320; v.height = 180;
  slot.appendChild(v);
  if (MODE == 'file') {
    v.src = '/file?' + i;
  } else {
    const ms = new MediaSource();
    const u = URL.createObjectURL(ms);
    v.src = u;
    await new Promise(r => ms.addEventListener('sourceopen', r, { once: true }));
    const sb = ms.addSourceBuffer('video/x-fake; codecs="fakev"');
    sb.appendBuffer(init.slice(0)); await upd(sb);
    sb.appendBuffer(seg.slice(0)); await upd(sb);
    ms.endOfStream();
    URL.revokeObjectURL(u);
  }
  await v.play();
  await new Promise(r => setTimeout(r, 300));
  v.remove(); // and dropped: the source is not cleared
  document.body.dataset.round = i + 1;
}
(async () => {
  const init = await (await fetch('/init')).arrayBuffer();
  const seg = await (await fetch('/seg')).arrayBuffer();
  for (let i = 0; i < ROUNDS; i++) await round(i, init, seg);
  document.body.dataset.done = 1;
})().catch(e => { document.body.dataset.err = '' + e; });
</script>`))
				}
			}))
			defer srv.Close()
			measure := func() (heap uint64, goroutines int) {
				for i := 0; i < 4; i++ { // the cleanup closes a player after one cycle, its frames go in the next
					runtime.GC()
					time.Sleep(50 * time.Millisecond)
				}
				var ms runtime.MemStats
				runtime.ReadMemStats(&ms)
				return ms.HeapAlloc, runtime.NumGoroutine()
			}
			heap0, gr0 := measure()
			tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
			tp.load(srv.URL)
			attr := func(k string) string {
				var s string
				tp.do(func(d *Doc) { s, _ = d.Document().Body().GetAttribute(k) })
				return s
			}
			deadline := time.Now().Add(testTimeout * 4)
			for time.Now().Before(deadline) && attr("data-done") == "" && attr("data-err") == "" {
				time.Sleep(20 * time.Millisecond)
			}
			if e := attr("data-err"); e != "" || attr("data-done") == "" {
				t.Fatalf("rotation did not finish: err=%q round=%q", e, attr("data-round"))
			}
			heap1, gr1 := measure()
			grow := (int64(heap1) - int64(heap0)) >> 20
			t.Logf("%s: heap %d -> %d MB, goroutines %d -> %d", mode, heap0>>20, heap1>>20, gr0, gr1)
			// fixed: about 34 MB and 6 goroutines more (the page, the last
			// players), whatever the number of rounds
			if grow > 80 || gr1-gr0 > 12 {
				t.Fatalf("removed video elements were kept: heap +%d MB, goroutines %d -> %d after %d rounds", grow, gr0, gr1, rounds)
			}
		})
	}
}
