package engine

import (
	"image"
	"image/color"
	"sync"
	"testing"
	"time"
)

// OffscreenCanvas transferred to a dedicated worker: the worker's frames
// reach the page's presented frames through the placeholder canvas
// (webapi/offscreen_xfer.go), with no page script per frame.

// frameProbe records the colour of one device pixel in every presented
// frame.
type frameProbe struct {
	mu     sync.Mutex
	x, y   int
	last   color.RGBA
	frames int
	seen   map[color.RGBA]int
}

func (p *frameProbe) onFrame(img *image.RGBA, _ image.Rectangle) {
	if img == nil || !image.Pt(p.x, p.y).In(img.Rect) {
		return
	}
	c := img.RGBAAt(p.x, p.y)
	p.mu.Lock()
	p.last = c
	p.frames++
	p.seen[c]++
	p.mu.Unlock()
}

func (p *frameProbe) state() (color.RGBA, int, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last, p.frames, len(p.seen)
}

func (p *frameProbe) waitColor(t *testing.T, what string, want color.RGBA) {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if c, _, _ := p.state(); c == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	c, n, _ := p.state()
	t.Fatalf("%s: presented pixel %v after %d frames, want %v", what, c, n, want)
}

func TestOffscreenWorkerPlaceholderFrames(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><body style="margin:0"><canvas id=c width=100 height=50 style="display:block"></canvas><script>
var oc = document.getElementById('c').transferControlToOffscreen();
var w = new Worker('/w.js');
w.onmessage = function(e) { console.log(e.data) };
w.postMessage(oc, [oc]);
</script></body>`,
		"/w.js": `
var oc, ctx, n = 0, anim = false;
onmessage = function(e) {
  if (e.data === 'animate') { anim = true; requestAnimationFrame(frame); return; }
  oc = e.data; ctx = oc.getContext('2d');
  requestAnimationFrame(function() { ctx.fillStyle = 'rgb(255,0,0)'; ctx.fillRect(0, 0, 100, 50); postMessage('red'); });
};
function frame() {
  // alternate blue and lime every worker frame for 60 frames
  ctx.fillStyle = n % 2 ? 'rgb(0,255,0)' : 'rgb(0,0,255)';
  ctx.fillRect(0, 0, 100, 50);
  if (++n < 60) requestAnimationFrame(frame); else postMessage('done');
}`,
	})
	probe := &frameProbe{x: 50, y: 25, seen: map[color.RGBA]int{}}
	tp := newWebPage(t, func(c *Config) { c.OnFrame = probe.onFrame })
	tp.load(s.URL + "/p")
	tp.waitFor("red", func(d *Doc) bool { return tp.logs.has("log red") })
	probe.waitColor(t, "first worker frame", color.RGBA{255, 0, 0, 255})

	// the worker animates on its own requestAnimationFrame; the page runs
	// no script, yet its frames follow
	_, before, _ := probe.state()
	start := time.Now()
	tp.Eval(`w.postMessage('animate')`)
	tp.waitFor("done", func(d *Doc) bool { return tp.logs.has("log done") })
	el := time.Since(start)
	probe.waitColor(t, "last worker frame", color.RGBA{0, 255, 0, 255})
	_, after, _ := probe.state()
	probe.mu.Lock()
	blues, limes := probe.seen[color.RGBA{0, 0, 255, 255}], probe.seen[color.RGBA{0, 255, 0, 255}]
	probe.mu.Unlock()
	t.Logf("worker animation: %d presented frames in %v (blue %d, lime %d)", after-before, el, blues, limes)
	// 60 worker frames at ~60 Hz take about a second
	if el < 700*time.Millisecond {
		t.Errorf("60 worker frames took %v: not paced by requestAnimationFrame", el)
	}
	if after-before < 20 || blues < 5 || limes < 5 {
		t.Errorf("presented %d frames during the animation (blue %d, lime %d)", after-before, blues, limes)
	}

	// navigating away terminates the worker and frees the placeholder
	tp.load(s.URL + "/echo")
	tp.waitFor("echo", func(d *Doc) bool { return d.Loaded() })
	probe.waitColor(t, "page after navigation", color.RGBA{255, 255, 255, 255})
}
