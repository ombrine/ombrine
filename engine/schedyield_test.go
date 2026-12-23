package engine

import (
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// renderLog is a Tracer recording when each rendering step ("render"
// span) ended.
type renderLog struct {
	mu   sync.Mutex
	ends []time.Time
}

func (r *renderLog) LoopStart()     {}
func (r *renderLog) Begin(s string) {}
func (r *renderLog) End(s string) {
	if s != "render" {
		return
	}
	r.mu.Lock()
	r.ends = append(r.ends, time.Now())
	r.mu.Unlock()
}

func (r *renderLog) between(a, b time.Time) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, t := range r.ends {
		if t.After(a) && t.Before(b) {
			n++
		}
	}
	return n
}

// messageLoopPage is a page that, after load, runs a MessageChannel task
// loop for about 500 ms (React's scheduler: short tasks that yield through
// port messages), each task building detached DOM for 2 ms and, when live
// is set, also changing a connected element.
func messageLoopPage(live bool) string {
	upd := ""
	if live {
		upd = `document.getElementById('live').textContent = n;`
	}
	return `<!doctype html><title>t</title><div id=live>0</div><script>
onload = function() { setTimeout(function() {
  console.log('start');
  var ch = new MessageChannel(), n = 0, t0 = performance.now(), keep = [];
  ch.port1.onmessage = function() {
    var s = performance.now(), root = document.createElement('div');
    while (performance.now() - s < 2) {
      var d = document.createElement('span');
      d.className = 'c' + n;
      d.setAttribute('data-n', n);
      d.appendChild(document.createTextNode('x'));
      root.appendChild(d);
    }
    keep.push(root);
    n++;
    ` + upd + `
    if (performance.now() - t0 < 500) ch.port2.postMessage(0); else console.log('done ' + n);
  };
  ch.port2.postMessage(0);
}, 50) };
</script>`
}

// runMessageLoop loads the page and returns the number of message tasks
// and of rendering steps that ran between 'start' and 'done'.
func runMessageLoop(t *testing.T, live bool) (tasks, renders int) {
	t.Helper()
	rl := &renderLog{}
	var mu sync.Mutex
	var start, done time.Time
	tp := newWebPage(t, func(c *Config) {
		c.Tracer = rl
		prev := c.OnConsole
		c.OnConsole = func(level, msg string) {
			mu.Lock()
			switch {
			case msg == "start":
				start = time.Now()
			case strings.HasPrefix(msg, "done "):
				done = time.Now()
				tasks, _ = strconv.Atoi(strings.TrimPrefix(msg, "done "))
			}
			mu.Unlock()
			prev(level, msg)
		}
	})
	s := newServer(t, map[string]string{"/p": messageLoopPage(live)})
	tp.Navigate(s.URL + "/p")
	tp.waitFor("message loop", func(d *Doc) bool {
		mu.Lock()
		defer mu.Unlock()
		return !done.IsZero()
	})
	mu.Lock()
	defer mu.Unlock()
	return tasks, rl.between(start, done)
}

// TestDetachedDOMNoRenderSteps: tasks that only build DOM outside the
// document (React's render phase between MessageChannel yields) do not
// get a rendering step each; it used to run style, layout and paint after
// every 5 ms slice (tumblr: 45 slices x 55 ms of rendering before the
// post overlay appeared).
func TestDetachedDOMNoRenderSteps(t *testing.T) {
	tasks, renders := runMessageLoop(t, false)
	if tasks < 20 {
		t.Fatalf("only %d message tasks ran in 500 ms", tasks)
	}
	if renders > 3 {
		t.Errorf("%d rendering steps for %d tasks that changed no connected node", renders, tasks)
	}
}

// TestMessageLoopStillRenders: a message task loop that changes the
// document gets rendering opportunities between its tasks (at the frame
// rate), as in Chromium.
func TestMessageLoopStillRenders(t *testing.T) {
	tasks, renders := runMessageLoop(t, true)
	if tasks < 20 {
		t.Fatalf("only %d message tasks ran in 500 ms", tasks)
	}
	if renders < 5 {
		t.Errorf("%d rendering steps in 500 ms of %d tasks changing a connected node", renders, tasks)
	}
}
