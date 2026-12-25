package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"image"
	"image/color"
	"image/gif"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/anim"
	"browser/css"
	"browser/internal/geom"
	"browser/layout"
	"browser/platform"
)

const testSpinnerSVG = `<svg id="spinner" viewBox="0 0 30 30" fill="none" xmlns="http://www.w3.org/2000/svg">
  <line x1="15" y1="1.5" x2="15" y2="5.5" class="dot"></line>
  <line x1="24.5459" y1="5.45405" x2="24.5459" y2="10.45405" transform="rotate(45 24.5459 5.45405)" class="dot"></line>
  <line x1="28.5" y1="15" x2="28.5" y2="20" transform="rotate(90 28.5 15)" class="dot"></line>
  <line x1="24.5459" y1="24.546" x2="24.5459" y2="29.546" transform="rotate(135 24.5459 24.546)" class="dot"></line>
  <line x1="15" y1="28.5" x2="15" y2="33.5" transform="rotate(180 15 28.5)" class="dot"></line>
  <line x1="5.4541" y1="24.5459" x2="5.4541" y2="29.5459" transform="rotate(-135 5.4541 24.5459)" class="dot"></line>
  <line x1="1.5" y1="15" x2="1.5" y2="20" transform="rotate(-90 1.5 15)" class="dot"></line>
  <line x1="5.45408" y1="5.45404" x2="5.45408" y2="10.45404" transform="rotate(-45 5.45408 5.45404)" class="dot"></line>
</svg>`

const testSpinnerCSS = `
@keyframes spin { 100% { transform: rotate(360deg); } }
#spinner { display: flex; animation: spin 5s linear infinite; width: 30px; height: 30px; }
.dot { stroke-width: 3px; stroke-linecap: round; stroke: #228b49; stroke-dasharray: 0,100,0; stroke-dashoffset: 200; stroke-miterlimit: 1; stroke-linejoin: round; }
`

func rectHash(img *image.RGBA, r image.Rectangle) [32]byte {
	r = r.Intersect(img.Rect)
	h := sha256.New()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		o := img.PixOffset(r.Min.X, y)
		h.Write(img.Pix[o : o+4*r.Dx()])
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func TestCompAnimSpinnerDuringJSBlock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!DOCTYPE html><html><head><style>` + testSpinnerCSS + `</style></head>` +
			`<body style="margin:20px;background:#f8f8f8;">` + testSpinnerSVG + `</body></html>`))
	}))
	defer srv.Close()

	type frameRec struct {
		at    time.Time
		dirty image.Rectangle
		hash  [32]byte
	}
	var mu sync.Mutex
	var frames []frameRec

	p := NewPage(Config{
		Width:            200,
		Height:           200,
		DPR:              1,
		ScriptingEnabled: true,
		OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
			rec := frameRec{
				at:    time.Now(),
				dirty: dirty,
				hash:  rectHash(img, image.Rect(10, 10, 60, 60)),
			}
			mu.Lock()
			frames = append(frames, rec)
			mu.Unlock()
		},
	})
	defer p.Close()

	p.Navigate(srv.URL)

	// Wait until the page has painted the spinner at least twice.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(frames)
		mu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Inspect compositor animation state before blocking the event loop.
	var diagMsg string
	p.Do(context.Background(), func(d *Doc) {
		p.comp.mu.Lock()
		hasComp := p.comp.compAnims != nil
		p.comp.mu.Unlock()
		if !hasComp {
			diagMsg = "compAnims nil"
		}
	})

	// Block the event loop for 500 ms (simulating a long synchronous JS task).
	blockStart := time.Now()
	doneBlock := make(chan struct{})
	go func() {
		p.Do(context.Background(), func(d *Doc) {
			time.Sleep(500 * time.Millisecond)
		})
		close(doneBlock)
	}()
	<-doneBlock
	blockEnd := time.Now()

	mu.Lock()
	var during []frameRec
	uniq := map[[32]byte]bool{}
	for _, f := range frames {
		if f.at.After(blockStart.Add(60*time.Millisecond)) && f.at.Before(blockEnd.Add(-20*time.Millisecond)) {
			during = append(during, f)
			uniq[f.hash] = true
		}
	}
	mu.Unlock()

	if len(uniq) < 5 {
		t.Fatalf("spinner froze during 500ms event-loop block: %d frames (%d unique) delivered during block (diag=%q)",
			len(during), len(uniq), diagMsg)
	}
}

func TestCompAnimCrossOriginIframeShadowSpinner(t *testing.T) {
	cssOneLine := strings.ReplaceAll(testSpinnerCSS, "\n", " ")
	childSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!DOCTYPE html><html><body style="margin:0;border-radius:2px;overflow:hidden;background:#fff;">
<script>
var sr = document.body.attachShadow({mode:'closed'});
sr.innerHTML = '<style>` + cssOneLine + ` body,.w{border-radius:2px;overflow:hidden;}</style><div class="w" style="padding:16px;">' + ` +
			"`" + testSpinnerSVG + "`" + ` + '</div>';
</script></body></html>`))
	}))
	defer childSrv.Close()

	parentSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!DOCTYPE html><html><body style="margin:20px;background:#f8f8f8;">
<div id="host"></div>
<script>
var sr = document.getElementById('host').attachShadow({mode:'closed'});
var f = document.createElement('iframe');
f.src = '` + childSrv.URL + `';
f.style.cssText = 'width:120px;height:80px;border:1px solid #ccc;';
sr.appendChild(f);
</script></body></html>`))
	}))
	defer parentSrv.Close()

	type frameRec struct {
		at   time.Time
		hash [32]byte
	}
	var mu sync.Mutex
	var frames []frameRec

	p := NewPage(Config{
		Width:            240,
		Height:           200,
		DPR:              1,
		ScriptingEnabled: true,
		OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
			rec := frameRec{
				at:   time.Now(),
				hash: rectHash(img, image.Rect(20, 20, 140, 100)),
			}
			mu.Lock()
			frames = append(frames, rec)
			mu.Unlock()
		},
	})
	defer p.Close()

	p.Navigate(parentSrv.URL)

	// Wait until the cross-origin iframe has loaded and animated at least a few frames.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ready := false
		p.Do(context.Background(), func(d *Doc) {
			p.comp.mu.Lock()
			ready = p.comp.compAnims != nil
			p.comp.mu.Unlock()
		})
		if ready {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	blockStart := time.Now()
	doneBlock := make(chan struct{})
	go func() {
		p.Do(context.Background(), func(d *Doc) {
			time.Sleep(500 * time.Millisecond)
		})
		close(doneBlock)
	}()
	<-doneBlock
	blockEnd := time.Now()

	mu.Lock()
	uniq := map[[32]byte]bool{}
	count := 0
	for _, f := range frames {
		if f.at.After(blockStart.Add(60*time.Millisecond)) && f.at.Before(blockEnd.Add(-20*time.Millisecond)) {
			count++
			uniq[f.hash] = true
		}
	}
	mu.Unlock()

	if len(uniq) < 5 {
		t.Fatalf("cross-origin iframe shadow spinner froze during 500ms block: %d frames (%d unique)", count, len(uniq))
	}
}

func TestCompAnimNestedDoubleIframe(t *testing.T) {
	innerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!DOCTYPE html><html><head><style>` + testSpinnerCSS + `</style></head>` +
			`<body style="margin:8px;background:#fff;">` + testSpinnerSVG + `</body></html>`))
	}))
	defer innerSrv.Close()

	midSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!DOCTYPE html><html><body style="margin:8px;background:#eee;">` +
			`<iframe src="` + innerSrv.URL + `" style="width:80px;height:60px;border:0;"></iframe></body></html>`))
	}))
	defer midSrv.Close()

	topSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!DOCTYPE html><html><body style="margin:10px;background:#ddd;">` +
			`<iframe src="` + midSrv.URL + `" style="width:120px;height:100px;border:0;"></iframe></body></html>`))
	}))
	defer topSrv.Close()

	type frameRec struct {
		at   time.Time
		hash [32]byte
	}
	var mu sync.Mutex
	var frames []frameRec

	p := NewPage(Config{
		Width:            200,
		Height:           180,
		DPR:              1,
		ScriptingEnabled: true,
		OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
			rec := frameRec{at: time.Now(), hash: rectHash(img, image.Rect(10, 10, 130, 110))}
			mu.Lock()
			frames = append(frames, rec)
			mu.Unlock()
		},
	})
	defer p.Close()

	p.Navigate(topSrv.URL)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ready := false
		p.Do(context.Background(), func(d *Doc) {
			p.comp.mu.Lock()
			ready = p.comp.compAnims != nil
			p.comp.mu.Unlock()
		})
		if ready {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	blockStart := time.Now()
	doneBlock := make(chan struct{})
	go func() {
		p.Do(context.Background(), func(d *Doc) {
			time.Sleep(450 * time.Millisecond)
		})
		close(doneBlock)
	}()
	<-doneBlock
	blockEnd := time.Now()

	mu.Lock()
	uniq := map[[32]byte]bool{}
	for _, f := range frames {
		if f.at.After(blockStart.Add(60*time.Millisecond)) && f.at.Before(blockEnd.Add(-20*time.Millisecond)) {
			uniq[f.hash] = true
		}
	}
	mu.Unlock()

	if len(uniq) < 5 {
		t.Fatalf("double-nested iframe spinner froze during 450ms block: %d unique frames", len(uniq))
	}
}

func TestCompAnimIdleAndHiddenStopCompositor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/static":
			w.Write([]byte(`<!DOCTYPE html><html><body><div style="width:40px;height:40px;background:green;"></div></body></html>`))
		case "/finite":
			w.Write([]byte(`<!DOCTYPE html><html><head><style>
@keyframes spin { 100% { transform: rotate(180deg); } }
#b { width: 30px; height: 30px; background: green; animation: spin 200ms linear 1 forwards; }
</style></head><body><div id="b"></div></body></html>`))
		default:
			w.Write([]byte(`<!DOCTYPE html><html><head><style>` + testSpinnerCSS + `</style></head><body>` + testSpinnerSVG + `</body></html>`))
		}
	}))
	defer srv.Close()

	var mu sync.Mutex
	var frameTimes []time.Time
	count := 0
	p := NewPage(Config{
		Width:            200,
		Height:           200,
		DPR:              1,
		ScriptingEnabled: true,
		OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
			mu.Lock()
			count++
			frameTimes = append(frameTimes, time.Now())
			mu.Unlock()
		},
	})
	defer p.Close()

	// 1. Static page: compAnims stays nil and no frames arrive at rest.
	p.Navigate(srv.URL + "/static")
	time.Sleep(150 * time.Millisecond)
	p.Do(context.Background(), func(d *Doc) {
		p.comp.mu.Lock()
		has := p.comp.compAnims != nil
		p.comp.mu.Unlock()
		if has {
			t.Errorf("static page unexpectedly registered compAnims")
		}
	})
	mu.Lock()
	before := count
	mu.Unlock()
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	after := count
	mu.Unlock()
	if after != before {
		t.Errorf("static page emitted %d frames while idle", after-before)
	}

	// 2. Finite animation: keeps moving during an event-loop stall, then stops
	// emitting mid-stall once finished (exercising st.done in presentCompAnim).
	p.Navigate(srv.URL + "/finite")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ready := false
		p.Do(context.Background(), func(d *Doc) {
			p.comp.mu.Lock()
			has := p.comp.compAnims != nil
			p.comp.mu.Unlock()
			// Wait until start time is resolved (not pending) so main loop and
			// compositor share the exact same animation timeline.
			if has && len(p.compAnim.pending) > 0 && !p.compAnim.pending[0] {
				ready = true
			}
		})
		if ready {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	stallStart := time.Now()
	doneBlock := make(chan struct{})
	go func() {
		p.Do(context.Background(), func(d *Doc) {
			time.Sleep(550 * time.Millisecond)
		})
		close(doneBlock)
	}()
	<-doneBlock
	stallEnd := time.Now()
	mu.Lock()
	var duringFinite, afterDone int
	for _, ts := range frameTimes {
		if ts.After(stallStart.Add(40*time.Millisecond)) && ts.Before(stallStart.Add(280*time.Millisecond)) {
			duringFinite++
		}
		if ts.After(stallStart.Add(340*time.Millisecond)) && ts.Before(stallEnd.Add(-20*time.Millisecond)) {
			afterDone++
		}
	}
	mu.Unlock()
	if duringFinite < 2 {
		t.Errorf("finite animation emitted only %d compositor frames before completion during stall", duringFinite)
	}
	if afterDone > 0 {
		t.Errorf("finite animation kept emitting %d frames mid-stall after completion", afterDone)
	}
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	before = count
	mu.Unlock()
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	after = count
	mu.Unlock()
	if after != before {
		t.Errorf("finished finite animation emitted %d frames at rest", after-before)
	}

	// 3. Hidden page: SetVisible(false) clears compAnims and emits no frames.
	p.Navigate(srv.URL + "/infinite")
	time.Sleep(150 * time.Millisecond)
	p.SetVisible(false)
	time.Sleep(80 * time.Millisecond)
	p.Do(context.Background(), func(d *Doc) {
		p.comp.mu.Lock()
		has := p.comp.compAnims != nil
		p.comp.mu.Unlock()
		if has {
			t.Errorf("hidden page kept compAnims active")
		}
		if p.compAnim.state != nil {
			t.Errorf("hidden page kept cached compAnim bitmaps after dropFrameBuffers")
		}
	})
	mu.Lock()
	before = count
	mu.Unlock()
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	after = count
	mu.Unlock()
	if after != before {
		t.Errorf("hidden page emitted %d frames", after-before)
	}
}

func TestCompAnimHiddenStopsDuringJSBlock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!DOCTYPE html><html><head><style>` + testSpinnerCSS + `</style></head>` +
			`<body style="margin:20px;background:#fff;">` + testSpinnerSVG + `</body></html>`))
	}))
	defer srv.Close()

	var mu sync.Mutex
	var times []time.Time
	p := NewPage(Config{
		Width:            200,
		Height:           200,
		DPR:              1,
		ScriptingEnabled: true,
		OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
			mu.Lock()
			times = append(times, time.Now())
			mu.Unlock()
		},
	})
	defer p.Close()

	p.Navigate(srv.URL)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ready := false
		p.Do(context.Background(), func(d *Doc) {
			p.comp.mu.Lock()
			ready = p.comp.compAnims != nil
			p.comp.mu.Unlock()
		})
		if ready {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Block the event loop for 500ms; hide the tab 180ms into the block.
	// Compositor frames must arrive before hiding and stop immediately after.
	blockStart := time.Now()
	doneBlock := make(chan struct{})
	go func() {
		p.Do(context.Background(), func(d *Doc) {
			time.Sleep(500 * time.Millisecond)
		})
		close(doneBlock)
	}()
	time.Sleep(180 * time.Millisecond)
	p.SetVisible(false)
	hideAt := time.Now()
	<-doneBlock

	mu.Lock()
	beforeHide, afterHide := 0, 0
	for _, ts := range times {
		if ts.After(blockStart.Add(40*time.Millisecond)) && ts.Before(hideAt) {
			beforeHide++
		}
		if ts.After(hideAt.Add(30 * time.Millisecond)) {
			afterHide++
		}
	}
	mu.Unlock()
	if beforeHide < 2 {
		t.Fatalf("expected compositor frames during stall before hiding, got %d", beforeHide)
	}
	if afterHide > 0 {
		t.Fatalf("hidden tab emitted %d compositor frames while event loop remained blocked", afterHide)
	}
}

func TestCompAnimNoStaleCompositeDuringScroll(t *testing.T) {
	// Tall scrollable page: top 120px is white with a green rotating spinner
	// at (20,20)-(50,50); below y=120px is solid blue (#0000ff).
	// When the compositor scrolls down by 200px while the event loop is
	// blocked, the spinner at old offset (20,20) must NEVER be composited
	// onto the blue scrolled frame.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!DOCTYPE html><html><head><style>
html, body { margin: 0; padding: 0; }
` + testSpinnerCSS + `
#top { height: 120px; background: #ffffff; padding: 20px; box-sizing: border-box; }
#below { height: 2000px; background: #0000ff; }
</style></head><body><div id="top">` + testSpinnerSVG + `</div><div id="below"></div></body></html>`))
	}))
	defer srv.Close()

	var mu sync.Mutex
	scrolled := false
	staleGreen := 0
	p := NewPage(Config{
		Width:            200,
		Height:           200,
		DPR:              1,
		NoSmoothScroll:   true,
		ScriptingEnabled: true,
		OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
			mu.Lock()
			check := scrolled
			mu.Unlock()
			if !check {
				return
			}
			// Sample (20..50, 20..50): after scrolling 200px into #below, every
			// pixel here must be solid blue (#0000ff), never white/green from #top.
			for y := 20; y < 50; y++ {
				for x := 20; x < 50; x++ {
					px := img.RGBAAt(x, y)
					if px.B < 200 || px.G > 40 || px.R > 40 {
						mu.Lock()
						staleGreen++
						mu.Unlock()
						return
					}
				}
			}
		},
	})
	defer p.Close()

	p.Navigate(srv.URL)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ready := false
		p.Do(context.Background(), func(d *Doc) {
			p.comp.mu.Lock()
			ready = p.comp.compAnims != nil && p.comp.c != nil && p.comp.c.noFast == ""
			p.comp.mu.Unlock()
		})
		if ready {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Block the event loop for 450ms; trigger a compositor wheel scroll 100ms in.
	doneBlock := make(chan struct{})
	go func() {
		p.Do(context.Background(), func(d *Doc) {
			time.Sleep(450 * time.Millisecond)
		})
		close(doneBlock)
	}()
	time.Sleep(100 * time.Millisecond)
	p.SendInput(platform.WheelEvent{X: 100, Y: 100, DY: 200})
	// Allow the compositor scroll frame to present before enabling the stale check.
	time.Sleep(60 * time.Millisecond)
	mu.Lock()
	scrolled = true
	mu.Unlock()
	<-doneBlock

	mu.Lock()
	bad := staleGreen
	mu.Unlock()
	if bad > 0 {
		t.Fatalf("compositor drew %d stale animation frames onto scrolled viewport", bad)
	}
}

func TestCompAnimReducedMotionRespected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!DOCTYPE html><html><head><style>` + testSpinnerCSS + `
@media (prefers-reduced-motion: reduce) { #spinner { animation: none; } }
</style></head><body style="margin:20px;background:#fff;">` + testSpinnerSVG + `</body></html>`))
	}))
	defer srv.Close()

	var mu sync.Mutex
	var times []time.Time
	p := NewPage(Config{
		Width:            200,
		Height:           200,
		DPR:              1,
		ScriptingEnabled: true,
		OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
			mu.Lock()
			times = append(times, time.Now())
			mu.Unlock()
		},
	})
	defer p.Close()

	// 1. With ReducedMotion=false, spinner registers compAnims.
	p.Navigate(srv.URL)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ready := false
		p.Do(context.Background(), func(d *Doc) {
			p.comp.mu.Lock()
			ready = p.comp.compAnims != nil
			p.comp.mu.Unlock()
		})
		if ready {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 2. Enabling ReducedMotion mid-block stops compositor animation immediately.
	blockStart := time.Now()
	doneBlock := make(chan struct{})
	go func() {
		p.Do(context.Background(), func(d *Doc) {
			time.Sleep(450 * time.Millisecond)
		})
		close(doneBlock)
	}()
	time.Sleep(160 * time.Millisecond)
	p.SetMediaPrefs(MediaPrefs{ReducedMotion: true})
	rmAt := time.Now()
	<-doneBlock

	mu.Lock()
	beforeRM, duringRM := 0, 0
	for _, ts := range times {
		if ts.After(blockStart.Add(40*time.Millisecond)) && ts.Before(rmAt) {
			beforeRM++
		}
		if ts.After(rmAt.Add(30*time.Millisecond)) && ts.Before(rmAt.Add(250*time.Millisecond)) {
			duringRM++
		}
	}
	mu.Unlock()
	if beforeRM < 2 {
		t.Fatalf("expected compositor frames during stall before ReducedMotion, got %d", beforeRM)
	}
	if duringRM > 0 {
		t.Fatalf("compositor emitted %d frames after ReducedMotion was enabled during block", duringRM)
	}

	// 3. After the loop unblocks and re-evaluates @media (prefers-reduced-motion: reduce),
	// compAnims remains nil and no further frames are emitted at rest.
	time.Sleep(120 * time.Millisecond)
	p.Do(context.Background(), func(d *Doc) {
		p.comp.mu.Lock()
		has := p.comp.compAnims != nil
		p.comp.mu.Unlock()
		if has {
			t.Errorf("compAnims remained active under prefers-reduced-motion: reduce")
		}
	})
	mu.Lock()
	before := len(times)
	mu.Unlock()
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	after := len(times)
	mu.Unlock()
	if after != before {
		t.Errorf("page under prefers-reduced-motion emitted %d frames at rest", after-before)
	}
}

func TestCompAnimOverlappingGroupAndForegroundDecline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/overlap" {
			w.Write([]byte(`<!DOCTYPE html><html><head><style>` + testSpinnerCSS + `
#cover { position: absolute; left: 20px; top: 20px; width: 30px; height: 30px; background: rgba(255,0,0,0.5); }
</style></head><body style="margin:20px;position:relative;">` + testSpinnerSVG + `<div id="cover"></div></body></html>`))
			return
		}
		w.Write([]byte(`<!DOCTYPE html><html><head><style>
@keyframes lds-ring { 0% { transform: rotate(0deg); } 100% { transform: rotate(360deg); } }
.ring { position: relative; width: 32px; height: 32px; }
.ring div { box-sizing: border-box; position: absolute; width: 28px; height: 28px; border: 3px solid transparent; border-top-color: #228b49; border-radius: 50%; animation: lds-ring 1.2s cubic-bezier(.5,0,.5,1) infinite; }
.ring div:nth-child(1) { animation-delay: -0.45s; }
.ring div:nth-child(2) { animation-delay: -0.3s; }
.ring div:nth-child(3) { animation-delay: -0.15s; }
</style></head><body style="margin:20px;background:#fff;"><div class="ring"><div></div><div></div><div></div><div></div></div></body></html>`))
	}))
	defer srv.Close()

	var mu sync.Mutex
	type frameRec struct {
		at   time.Time
		hash [32]byte
	}
	var frames []frameRec
	p := NewPage(Config{
		Width:            200,
		Height:           200,
		DPR:              1,
		ScriptingEnabled: true,
		OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
			rec := frameRec{at: time.Now(), hash: rectHash(img, image.Rect(10, 10, 70, 70))}
			mu.Lock()
			frames = append(frames, rec)
			mu.Unlock()
		},
	})
	defer p.Close()

	// 4 overlapping animated rings merge into one group and animate during a block.
	p.Navigate(srv.URL + "/ring")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ok := false
		p.Do(context.Background(), func(d *Doc) {
			p.comp.mu.Lock()
			ok = p.comp.compAnims != nil && len(p.comp.compAnims.groups) == 1 && len(p.comp.compAnims.groups[0].sprites) == 4
			p.comp.mu.Unlock()
		})
		if ok {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	blockStart := time.Now()
	doneBlock := make(chan struct{})
	go func() {
		p.Do(context.Background(), func(d *Doc) {
			time.Sleep(450 * time.Millisecond)
		})
		close(doneBlock)
	}()
	<-doneBlock
	blockEnd := time.Now()

	mu.Lock()
	uniq := map[[32]byte]bool{}
	for _, f := range frames {
		if f.at.After(blockStart.Add(60*time.Millisecond)) && f.at.Before(blockEnd.Add(-20*time.Millisecond)) {
			uniq[f.hash] = true
		}
	}
	mu.Unlock()
	if len(uniq) < 5 {
		t.Fatalf("overlapping 4-ring group froze during block: %d unique frames", len(uniq))
	}

	// Foreground overlay painted after the spinner must cause compAnims to decline
	// so z-order stays accurate. Wait for /overlap to load and present a frame first.
	var framesBefore uint64
	p.Do(context.Background(), func(d *Doc) { framesBefore = p.frames })
	p.Navigate(srv.URL + "/overlap")
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		loaded := false
		p.Do(context.Background(), func(d *Doc) {
			if p.cur != nil && p.cur.url != nil && strings.HasSuffix(p.cur.url.Path, "/overlap") &&
				p.cur.loadFired && p.cur.tree != nil && p.frames > framesBefore {
				loaded = true
			}
		})
		if loaded {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	p.Do(context.Background(), func(d *Doc) {
		if p.cur == nil || p.cur.url == nil || !strings.HasSuffix(p.cur.url.Path, "/overlap") || !p.cur.loadFired {
			t.Fatalf("/overlap did not finish loading")
		}
		p.comp.mu.Lock()
		has := p.comp.compAnims != nil
		p.comp.mu.Unlock()
		if has {
			t.Errorf("expected compAnims to decline when a foreground element overlaps the spinner")
		}
	})
}

func makeTwoFrameGIF(t *testing.T, w, h int, c0, c1 color.RGBA, delay0CS, delay1CS int) []byte {
	t.Helper()
	pal := color.Palette{c0, c1}
	mk := func(idx uint8) *image.Paletted {
		im := image.NewPaletted(image.Rect(0, 0, w, h), pal)
		for i := range im.Pix {
			im.Pix[i] = idx
		}
		return im
	}
	g := &gif.GIF{
		Image:     []*image.Paletted{mk(0), mk(1)},
		Delay:     []int{delay0CS, delay1CS},
		LoopCount: 0,
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		t.Fatalf("gif.EncodeAll: %v", err)
	}
	return buf.Bytes()
}

func TestCompAnimTimerRearmedAfterNormalFramesAndScrollbarRelease(t *testing.T) {
	t.Run("present-setCompAnims-gap", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(`<!DOCTYPE html><html><head><style>` + testSpinnerCSS + `</style></head>` +
				`<body style="margin:20px;background:#fff;">` + testSpinnerSVG + `</body></html>`))
		}))
		defer srv.Close()

		type frameRec struct {
			at   time.Time
			hash [32]byte
		}
		var mu sync.Mutex
		var frames []frameRec
		p := NewPage(Config{
			Width:            200,
			Height:           200,
			DPR:              1,
			ScriptingEnabled: true,
			OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
				rec := frameRec{at: time.Now(), hash: rectHash(img, image.Rect(10, 10, 60, 60))}
				mu.Lock()
				frames = append(frames, rec)
				mu.Unlock()
			},
		})
		defer p.Close()

		p.Navigate(srv.URL)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			ready := false
			p.Do(context.Background(), func(d *Doc) {
				p.comp.mu.Lock()
				ready = p.comp.compAnims != nil
				p.comp.mu.Unlock()
			})
			if ready {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		// Reproduce the 60 fps present()/syncCompAnims() window: prevGen bumps
		// ahead of compAnimsGen, compositor.run() wakes and sees prevGen != compAnimsGen
		// (disarming timer), then syncCompAnims calls setCompAnims on the cache-hit path.
		// Immediately hold the loop for 400ms afterwards.
		blockStart := time.Now()
		doneBlock := make(chan struct{})
		go func() {
			p.Do(context.Background(), func(d *Doc) {
				st := p.compAnim.state
				p.comp.mu.Lock()
				p.comp.prevGen++
				gen := p.comp.prevGen
				p.comp.lastLoopAt = time.Now()
				p.comp.mu.Unlock()
				select {
				case p.comp.wake <- struct{}{}:
				default:
				}
				// Let compositor.run() process the wakeup while prevGen != compAnimsGen.
				time.Sleep(25 * time.Millisecond)
				p.comp.setCompAnims(st, gen)
				blockStart = time.Now()
				time.Sleep(400 * time.Millisecond)
			})
			close(doneBlock)
		}()
		<-doneBlock
		blockEnd := time.Now()

		mu.Lock()
		uniq := map[[32]byte]bool{}
		for _, f := range frames {
			if f.at.After(blockStart.Add(60*time.Millisecond)) && f.at.Before(blockEnd.Add(-20*time.Millisecond)) {
				uniq[f.hash] = true
			}
		}
		mu.Unlock()
		if len(uniq) < 4 {
			t.Fatalf("compositor timer stayed disarmed after present/setCompAnims gap: %d unique frames", len(uniq))
		}
	})

	t.Run("scrollbar-press-release-without-move", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(`<!DOCTYPE html><html><head><style>
html, body { margin: 0; padding: 0; }
` + testSpinnerCSS + `
#top { height: 100px; padding: 20px; box-sizing: border-box; background: #fff; }
#tall { height: 2000px; background: #eee; }
</style></head><body><div id="top">` + testSpinnerSVG + `</div><div id="tall"></div></body></html>`))
		}))
		defer srv.Close()

		type frameRec struct {
			at   time.Time
			hash [32]byte
		}
		var mu sync.Mutex
		var frames []frameRec
		p := NewPage(Config{
			Width:            200,
			Height:           200,
			DPR:              1,
			NoSmoothScroll:   true,
			ScriptingEnabled: true,
			OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
				rec := frameRec{at: time.Now(), hash: rectHash(img, image.Rect(10, 10, 60, 60))}
				mu.Lock()
				frames = append(frames, rec)
				mu.Unlock()
			},
		})
		defer p.Close()

		p.Navigate(srv.URL)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			ready := false
			p.Do(context.Background(), func(d *Doc) {
				p.comp.mu.Lock()
				ready = p.comp.compAnims != nil && p.comp.c != nil && p.comp.c.noFast == "" && p.comp.c.bar.show
				p.comp.mu.Unlock()
			})
			if ready {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		// Block the loop while pressing and releasing the scrollbar thumb without moving:
		// while drag != nil, the timer fires and stops; MouseUp must re-arm it.
		var blockStart time.Time
		doneBlock := make(chan struct{})
		go func() {
			p.Do(context.Background(), func(d *Doc) {
				time.Sleep(550 * time.Millisecond)
			})
			close(doneBlock)
		}()
		time.Sleep(20 * time.Millisecond)
		p.SendInput(platform.MouseEvent{Kind: platform.MouseDown, Button: platform.ButtonLeft, X: 195, Y: 5})
		time.Sleep(80 * time.Millisecond)
		blockStart = time.Now()
		p.SendInput(platform.MouseEvent{Kind: platform.MouseUp, Button: platform.ButtonLeft, X: 195, Y: 5})
		<-doneBlock
		blockEnd := time.Now()

		mu.Lock()
		uniq := map[[32]byte]bool{}
		for _, f := range frames {
			if f.at.After(blockStart.Add(60*time.Millisecond)) && f.at.Before(blockEnd.Add(-20*time.Millisecond)) {
				uniq[f.hash] = true
			}
		}
		mu.Unlock()
		if len(uniq) < 4 {
			t.Fatalf("compositor timer stayed disarmed after scrollbar release: %d unique frames", len(uniq))
		}
	})
}

func TestCompAnimCacheInvalidatesOnOtherAnimCanvasAndGIF(t *testing.T) {
	t.Run("non-transform-backdrop-animation", func(t *testing.T) {
		// #bg is a sibling (not ancestor) behind #bar so #bg's background-color
		// animation does not restyle #bar (leaving #bar's base style pointer
		// and resGen-animGen unchanged).
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(`<!DOCTYPE html><html><head><style>
body { margin: 0; position: relative; }
@keyframes bgc {
  0% { background-color: rgb(255, 0, 0); }
  40% { background-color: rgb(0, 0, 255); }
  100% { background-color: rgb(0, 0, 255); }
}
@keyframes spin { 100% { transform: rotate(360deg); } }
#bg { position: absolute; left: 0; top: 0; width: 80px; height: 80px; animation: bgc 150ms linear 1 forwards; }
#bar { position: absolute; left: 25px; top: 37px; width: 30px; height: 6px; background: #00cc00; animation: spin 4s steps(4) infinite; }
</style></head><body><div id="bg"></div><div id="bar"></div></body></html>`))
		}))
		defer srv.Close()

		p := NewPage(Config{
			Width:            120,
			Height:           120,
			DPR:              1,
			ScriptingEnabled: true,
			OnFrame:          func(img *image.RGBA, dirty image.Rectangle) {},
		})
		defer p.Close()

		p.Navigate(srv.URL)
		// Wait past the 150ms background-color animation finishing (blue).
		time.Sleep(320 * time.Millisecond)

		p.Do(context.Background(), func(d *Doc) {
			if p.compAnim.state == nil || len(p.compAnim.state.groups) == 0 {
				t.Fatalf("expected active compAnim state")
			}
			under := p.compAnim.state.groups[0].under
			px := under.RGBAAt(under.Rect.Dx()/2, under.Rect.Dy()/2)
			if px.R > 180 || px.B < 180 {
				t.Fatalf("compAnimCache kept stale frame-1 backdrop %v after non-transform animation turned blue", px)
			}
		})
	})

	t.Run("top-level-canvas-behind-spinner", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(`<!DOCTYPE html><html><head><style>
body { margin: 0; position: relative; }
@keyframes spin { 100% { transform: rotate(360deg); } }
#c { position: absolute; left: 0; top: 0; width: 80px; height: 80px; }
#bar { position: absolute; left: 25px; top: 37px; width: 30px; height: 6px; background: #00cc00; animation: spin 4s steps(4) infinite; }
</style></head><body><canvas id="c" width="80" height="80"></canvas><div id="bar"></div>
<script>
var ctx = document.getElementById('c').getContext('2d');
ctx.fillStyle = '#ff0000';
ctx.fillRect(0, 0, 80, 80);
window.turnBlue = function() {
  ctx.fillStyle = '#0000ff';
  ctx.fillRect(0, 0, 80, 80);
};
</script></body></html>`))
		}))
		defer srv.Close()

		p := NewPage(Config{
			Width:            120,
			Height:           120,
			DPR:              1,
			ScriptingEnabled: true,
			OnFrame:          func(img *image.RGBA, dirty image.Rectangle) {},
		})
		defer p.Close()

		p.Navigate(srv.URL)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			ready := false
			p.Do(context.Background(), func(d *Doc) {
				ready = p.compAnim.state != nil
			})
			if ready {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		// Repaint the <canvas> behind the spinner from red to blue.
		var framesBefore uint64
		p.Do(context.Background(), func(d *Doc) {
			if p.cur != nil && p.cur.win != nil {
				p.cur.win.ExecuteScript(nil, "window.turnBlue()", "")
			}
			p.dirty = true
			framesBefore = p.frames
		})
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var f uint64
			p.Do(context.Background(), func(d *Doc) { f = p.frames })
			if f >= framesBefore+2 {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		p.Do(context.Background(), func(d *Doc) {
			if p.compAnim.state == nil || len(p.compAnim.state.groups) == 0 {
				t.Fatalf("expected active compAnim state")
			}
			under := p.compAnim.state.groups[0].under
			px := under.RGBAAt(under.Rect.Dx()/2, under.Rect.Dy()/2)
			if px.R > 180 || px.B < 180 {
				t.Fatalf("compAnimCache kept stale frame-1 red <canvas> backdrop %v after canvas turned blue", px)
			}
		})
	})

	t.Run("top-level-animated-gif-behind-spinner", func(t *testing.T) {
		gifData := makeTwoFrameGIF(t, 80, 80, color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 255, 255}, 8, 5000)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/bg.gif" {
				w.Header().Set("Content-Type", "image/gif")
				w.Write(gifData)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(`<!DOCTYPE html><html><head><style>
body { margin: 0; position: relative; }
@keyframes spin { 100% { transform: rotate(360deg); } }
#g { position: absolute; left: 0; top: 0; width: 80px; height: 80px; }
#bar { position: absolute; left: 25px; top: 37px; width: 30px; height: 6px; background: #00cc00; animation: spin 4s steps(4) infinite; }
</style></head><body><img id="g" src="/bg.gif"><div id="bar"></div></body></html>`))
		}))
		defer srv.Close()

		var mu sync.Mutex
		sawBlueMain := false
		p := NewPage(Config{
			Width:            120,
			Height:           120,
			DPR:              1,
			ScriptingEnabled: true,
			OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
				px := img.RGBAAt(5, 5)
				if px.B > 180 && px.R < 60 {
					mu.Lock()
					sawBlueMain = true
					mu.Unlock()
				}
			},
		})
		defer p.Close()

		p.Navigate(srv.URL)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			blue := sawBlueMain
			mu.Unlock()
			if blue {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		time.Sleep(60 * time.Millisecond)

		p.Do(context.Background(), func(d *Doc) {
			if p.compAnim.state == nil || len(p.compAnim.state.groups) == 0 {
				t.Fatalf("expected active compAnim state")
			}
			under := p.compAnim.state.groups[0].under
			px := under.RGBAAt(under.Rect.Dx()/2, under.Rect.Dy()/2)
			if px.R > 180 || px.B < 180 {
				t.Fatalf("compAnimCache kept stale frame-0 red animated GIF backdrop %v after GIF advanced to blue", px)
			}
		})
	})
}

func TestSweepDeviceRectNarrowKeyframeOvershootAndScaleRot(t *testing.T) {
	layer := layout.TransformLayer{
		BoxW:    20,
		BoxH:    20,
		OriginX: 50,
		OriginY: 50,
		InkRect: geom.RectXYWH(40, 40, 20, 20),
	}
	clip := image.Rect(0, 0, 500, 500)

	t.Run("narrow-keyframe-between-grid-points", func(t *testing.T) {
		ta := anim.TransformAnim{
			Duration:   1,
			Iterations: math.Inf(1),
			Timing:     css.EaseLinear,
			Stops: []anim.TransformStop{
				{Offset: 0, Transform: css.TransformList{{Kind: css.TfTranslateX, L: [3]css.Length{css.Px(0)}}}},
				{Offset: 0.03, Transform: css.TransformList{{Kind: css.TfTranslateX, L: [3]css.Length{css.Px(150)}}}},
				{Offset: 0.06, Transform: css.TransformList{{Kind: css.TfTranslateX, L: [3]css.Length{css.Px(0)}}}},
				{Offset: 1, Transform: css.TransformList{{Kind: css.TfTranslateX, L: [3]css.Length{css.Px(0)}}}},
			},
		}
		r, ok := sweepDeviceRect(&ta, layer, geom.Identity, clip)
		if !ok {
			t.Fatal("sweepDeviceRect returned !ok")
		}
		if r.Max.X < 210 {
			t.Fatalf("sweepDeviceRect = %v missed 3%% keyframe peak at x=210", r)
		}
	})

	t.Run("overshooting-cubic-bezier", func(t *testing.T) {
		// Narrow segment 0..0.06 with overshooting cubic-bezier: the peak falls
		// strictly between the 0/16 and 1/16 uniform grid samples.
		ta := anim.TransformAnim{
			Duration:   1,
			Iterations: math.Inf(1),
			Timing:     css.TimingFunction{Kind: css.TimingCubicBezier, X1: 0.5, Y1: 3.0, X2: 0.5, Y2: 3.0},
			Stops: []anim.TransformStop{
				{Offset: 0, Transform: css.TransformList{{Kind: css.TfTranslateX, L: [3]css.Length{css.Px(0)}}}},
				{Offset: 0.06, Transform: css.TransformList{{Kind: css.TfTranslateX, L: [3]css.Length{css.Px(100)}}}},
				{Offset: 1, Transform: css.TransformList{{Kind: css.TfTranslateX, L: [3]css.Length{css.Px(0)}}}},
			},
		}
		r, ok := sweepDeviceRect(&ta, layer, geom.Identity, clip)
		if !ok {
			t.Fatal("sweepDeviceRect returned !ok")
		}
		// Peak y for cubic-bezier(0.5, 3.0, 0.5, 3.0) is > 2.3 -> translateX > 230 -> Max.X >= 290.
		if r.Max.X < 280 {
			t.Fatalf("sweepDeviceRect = %v missed cubic-bezier overshoot peak (want Max.X >= 280)", r)
		}
	})

	t.Run("overshooting-linear-stop", func(t *testing.T) {
		ta := anim.TransformAnim{
			Duration:   1,
			Iterations: math.Inf(1),
			Timing: css.TimingFunction{
				Kind: css.TimingLinear,
				Points: []css.LinearStop{
					{Output: 0, Input: 0},
					{Output: 2.5, Input: 0.03},
					{Output: 0, Input: 0.06},
					{Output: 1, Input: 1},
				},
			},
			Stops: []anim.TransformStop{
				{Offset: 0, Transform: css.TransformList{{Kind: css.TfTranslateX, L: [3]css.Length{css.Px(0)}}}},
				{Offset: 1, Transform: css.TransformList{{Kind: css.TfTranslateX, L: [3]css.Length{css.Px(50)}}}},
			},
		}
		r, ok := sweepDeviceRect(&ta, layer, geom.Identity, clip)
		if !ok {
			t.Fatal("sweepDeviceRect returned !ok")
		}
		// 2.5 * 50px = 125px -> box right edge reaches 60 + 125 = 185.
		if r.Max.X < 185 {
			t.Fatalf("sweepDeviceRect = %v missed linear() 3%% overshoot peak (want Max.X >= 185)", r)
		}
	})

	t.Run("scaled-multi-revolution-rotation", func(t *testing.T) {
		ta := anim.TransformAnim{
			Duration:   1,
			Iterations: math.Inf(1),
			Timing:     css.EaseLinear,
			Stops: []anim.TransformStop{
				{Offset: 0, Transform: css.TransformList{
					{Kind: css.TfScale, N: []float64{2, 2}},
					{Kind: css.TfRotate, N: []float64{0}},
				}},
				{Offset: 1, Transform: css.TransformList{
					{Kind: css.TfScale, N: []float64{2, 2}},
					{Kind: css.TfRotate, N: []float64{5760}}, // 16*360deg: every 1/16 sample hits 0deg!
				}},
			},
		}
		r, ok := sweepDeviceRect(&ta, layer, geom.Identity, clip)
		if !ok {
			t.Fatal("sweepDeviceRect returned !ok")
		}
		// Scaled 20x20 rotated 45deg has half-diagonal 2 * 10 * sqrt(2) ~= 28.3 -> Max.X >= 78.
		if r.Max.X < 78 || r.Min.X > 22 {
			t.Fatalf("sweepDeviceRect = %v underestimated scale(2)+rotate(5760deg) diagonal (want Min.X<=22, Max.X>=78)", r)
		}
	})
}

func TestCompAnimTransitiveGroupMergeAndPaintOrder(t *testing.T) {
	t.Run("transitive-merge", func(t *testing.T) {
		// With 4px total ink+sweep padding on each side:
		//   #a=(0,0)-(24,14)  -> sweep ~(0,0)-(29,18)
		//   #b=(0,50)-(6,56)  -> sweep ~(0,46)-(11,60)
		//   #c=(40,50)-(56,64)-> sweep ~(36,46)-(61,68)
		//   #bridge=(22,12)-(44,54) -> sweep ~(18,8)-(49,58)
		// #bridge overlaps #a (x:18..29, y:8..18) and #c (x:36..49, y:46..58),
		// does NOT overlap #b (x:18 vs 11), while union(#a,#bridge,#c) = (0,0)-(61,68)
		// completely contains #b. All 4 must transitively merge into 1 group.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(`<!DOCTYPE html><html><head><style>
body { margin: 0; position: relative; }
@keyframes w { 0% { transform: translateX(0px); } 100% { transform: translateX(1px); } }
div { position: absolute; background: green; animation: w 4s linear infinite; }
#a { left: 0px; top: 0px; width: 24px; height: 14px; }
#b { left: 0px; top: 50px; width: 6px; height: 6px; }
#c { left: 40px; top: 50px; width: 16px; height: 14px; }
#bridge { left: 22px; top: 12px; width: 22px; height: 42px; }
</style></head><body><div id="a"></div><div id="b"></div><div id="c"></div><div id="bridge"></div></body></html>`))
		}))
		defer srv.Close()

		p := NewPage(Config{
			Width:            120,
			Height:           120,
			DPR:              1,
			ScriptingEnabled: true,
			OnFrame:          func(img *image.RGBA, dirty image.Rectangle) {},
		})
		defer p.Close()

		p.Navigate(srv.URL)
		var nGroups, nSprites int
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			p.Do(context.Background(), func(d *Doc) {
				p.comp.mu.Lock()
				if p.comp.compAnims != nil {
					nGroups = len(p.comp.compAnims.groups)
					nSprites = 0
					for _, g := range p.comp.compAnims.groups {
						nSprites += len(g.sprites)
					}
				}
				p.comp.mu.Unlock()
			})
			if nSprites == 4 {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if nGroups != 1 || nSprites != 4 {
			t.Fatalf("got %d groups with %d sprites, want 1 transitively merged group with 4 sprites", nGroups, nSprites)
		}
	})

	t.Run("paint-order-preserved-when-animation-starts-out-of-dom-order", func(t *testing.T) {
		// #back (red) is earlier in DOM than #front (blue), so #front must paint
		// on top of #back. Start #front's animation BEFORE #back's so tl.order
		// has [#front, #back] (opposite of paint order).
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(`<!DOCTYPE html><html><head><style>
body { margin: 0; position: relative; }
@keyframes spin { 100% { transform: rotate(360deg); } }
#back { position: absolute; left: 20px; top: 20px; width: 30px; height: 30px; background: #ff0000; }
#front { position: absolute; left: 20px; top: 20px; width: 30px; height: 30px; background: #0000ff; animation: spin 2s linear infinite; }
.anim { animation: spin 2s linear infinite; }
</style></head><body><div id="back"></div><div id="front"></div>
<script>
setTimeout(function() { document.getElementById('back').className = 'anim'; }, 40);
</script></body></html>`))
		}))
		defer srv.Close()

		var mu sync.Mutex
		checking := false
		wrongRed := 0
		compFrames := 0
		p := NewPage(Config{
			Width:            120,
			Height:           120,
			DPR:              1,
			ScriptingEnabled: true,
			OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
				mu.Lock()
				check := checking
				mu.Unlock()
				if !check {
					return
				}
				mu.Lock()
				compFrames++
				px := img.RGBAAt(35, 35) // center of both 30x30 rotating boxes
				if px.R > 180 && px.B < 60 {
					wrongRed++
				}
				mu.Unlock()
			},
		})
		defer p.Close()

		p.Navigate(srv.URL)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			ready := false
			p.Do(context.Background(), func(d *Doc) {
				p.comp.mu.Lock()
				if p.comp.compAnims != nil && len(p.comp.compAnims.groups) == 1 && len(p.comp.compAnims.groups[0].sprites) == 2 {
					ready = true
				}
				p.comp.mu.Unlock()
			})
			if ready {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		mu.Lock()
		checking = true
		mu.Unlock()
		doneBlock := make(chan struct{})
		go func() {
			p.Do(context.Background(), func(d *Doc) {
				time.Sleep(300 * time.Millisecond)
			})
			close(doneBlock)
		}()
		<-doneBlock

		mu.Lock()
		red, cf := wrongRed, compFrames
		mu.Unlock()
		if cf < 2 {
			t.Fatalf("expected compositor frames during stall, got %d", cf)
		}
		if red > 0 {
			t.Fatalf("compositor drew #back (red) on top of #front (blue) on %d frames (wrong z-order)", red)
		}
	})
}

func TestCompAnimDeclinesWhenAncestorOverlayActive(t *testing.T) {
	childSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!DOCTYPE html><html><head><style>` + testSpinnerCSS + `</style></head>` +
			`<body style="margin:8px;background:#fff;">` + testSpinnerSVG + `</body></html>`))
	}))
	defer childSrv.Close()

	parentSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!DOCTYPE html><html><body style="margin:10px;background:#fff;">
<input id="inp" value="hello"><br>
<iframe src="` + childSrv.URL + `" style="width:100px;height:80px;border:0;"></iframe>
</body></html>`))
	}))
	defer parentSrv.Close()

	p := NewPage(Config{
		Width:            200,
		Height:           180,
		DPR:              1,
		ScriptingEnabled: true,
		OnFrame:          func(img *image.RGBA, dirty image.Rectangle) {},
	})
	defer p.Close()

	p.Navigate(parentSrv.URL)
	// First wait until the iframe spinner is active.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ready := false
		p.Do(context.Background(), func(d *Doc) {
			p.comp.mu.Lock()
			ready = p.comp.compAnims != nil
			p.comp.mu.Unlock()
		})
		if ready {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Activate an overlay on the top-level document (editing caret / editNode)
	// and trigger a main-loop repaint.
	var framesBefore uint64
	p.Do(context.Background(), func(d *Doc) {
		inp := p.cur.doc.GetElementByID("inp")
		p.cur.in.editNode = inp
		p.dirty = true
		framesBefore = p.frames
	})
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		done := false
		p.Do(context.Background(), func(d *Doc) {
			done = p.frames > framesBefore
		})
		if done {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	p.Do(context.Background(), func(d *Doc) {
		p.comp.mu.Lock()
		has := p.comp.compAnims != nil
		p.comp.mu.Unlock()
		if has {
			t.Fatal("compAnims stayed active for iframe spinner while top-level ancestor had overlaysActive()")
		}
	})
}

func TestCompAnimHostileMatrixGuarded(t *testing.T) {
	t.Run("sweepDeviceRect-rejects-non-finite", func(t *testing.T) {
		layer := layout.TransformLayer{
			BoxW:    20,
			BoxH:    20,
			OriginX: 50,
			OriginY: 50,
			InkRect: geom.RectXYWH(40, 40, 20, 20),
		}
		ta := anim.TransformAnim{
			Duration:   1,
			Iterations: math.Inf(1),
			Timing: css.TimingFunction{
				Kind: css.TimingLinear,
				Points: []css.LinearStop{
					{Output: 0, Input: 0},
					{Output: 1e300, Input: 0.03},
					{Output: 1, Input: 1},
				},
			},
			Stops: []anim.TransformStop{
				{Offset: 0, Transform: css.TransformList{{Kind: css.TfScale, N: []float64{1, 1}}}},
				{Offset: 1, Transform: css.TransformList{{Kind: css.TfScale, N: []float64{2, 2}}}},
			},
		}
		if r, ok := sweepDeviceRect(&ta, layer, geom.Identity, image.Rect(0, 0, 200, 200)); ok {
			t.Fatalf("sweepDeviceRect accepted hostile 1e300 scale overshoot: %v", r)
		}
	})

	t.Run("presentCompAnim-skips-hostile-sprite-keeps-valid", func(t *testing.T) {
		// Group contains one hostile sprite (NaN matrix) and one valid green sprite.
		// presentCompAnim must skip the hostile sprite without panicking or clearing
		// compAnims, and still composite the valid green sprite.
		var presented *image.RGBA
		p := &Page{
			cfg: Config{
				OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
					presented = image.NewRGBA(img.Rect)
					copy(presented.Pix, img.Pix)
				},
			},
		}
		p.comp.p = p
		p.comp.prev = image.NewRGBA(image.Rect(0, 0, 40, 40))
		p.comp.prevGen = 1
		p.comp.lastLoopAt = time.Now().Add(-time.Second)

		under := image.NewRGBA(image.Rect(0, 0, 40, 40))
		green := image.NewRGBA(image.Rect(0, 0, 10, 10))
		for i := 0; i < len(green.Pix); i += 4 {
			green.Pix[i+1] = 200
			green.Pix[i+3] = 255
		}
		hostileTrack := anim.TransformAnim{
			Duration:   1,
			Iterations: math.Inf(1),
			Timing:     css.EaseLinear,
			Stops: []anim.TransformStop{
				{Offset: 0, Transform: css.TransformList{{Kind: css.TfScale, N: []float64{1e12, 1e12}}}},
				{Offset: 1, Transform: css.TransformList{{Kind: css.TfScale, N: []float64{1e12, 1e12}}}},
			},
		}
		validTrack := anim.TransformAnim{
			Duration:   1,
			Iterations: math.Inf(1),
			Timing:     css.EaseLinear,
			Stops: []anim.TransformStop{
				{Offset: 0, Transform: css.TransformList{{Kind: css.TfTranslateX, L: [3]css.Length{css.Px(0)}}}},
				{Offset: 1, Transform: css.TransformList{{Kind: css.TfTranslateX, L: [3]css.Length{css.Px(0)}}}},
			},
		}
		now := time.Now()
		st := &compAnimState{
			frameRect: image.Rect(0, 0, 40, 40),
			groups: []*compAnimGroup{{
				rect:  image.Rect(0, 0, 40, 40),
				under: under,
				sprites: []compAnimSprite{
					{
						track:     hostileTrack,
						startWall: now,
						boxW:      10,
						boxH:      10,
						originX:   5,
						originY:   5,
						inkRect:   geom.RectXYWH(0, 0, 10, 10),
						baseDev:   geom.Identity,
						clipDev:   image.Rect(0, 0, 40, 40),
						sprite:    green,
					},
					{
						track:     validTrack,
						startWall: now,
						boxW:      10,
						boxH:      10,
						originX:   25,
						originY:   25,
						inkRect:   geom.RectXYWH(20, 20, 10, 10),
						baseDev:   geom.Identity,
						clipDev:   image.Rect(0, 0, 40, 40),
						sprite:    green,
					},
				},
			}},
		}
		p.comp.compAnims = st
		p.comp.compAnimsGen = 1

		done := p.comp.presentCompAnim(now)
		if done || p.comp.compAnims != st {
			t.Fatalf("presentCompAnim aborted/cleared compAnims on hostile sprite: done=%v compAnims=%v", done, p.comp.compAnims)
		}
		if presented == nil {
			t.Fatal("presentCompAnim did not composite valid sibling sprite")
		}
		// Hostile sprite at (5,5) must NOT have drawn; valid sprite at (25,25) MUST have drawn green.
		if px := presented.RGBAAt(5, 5); px.A != 0 {
			t.Fatalf("hostile Inf-scale sprite drew pixel %v at (5,5)", px)
		}
		if px := presented.RGBAAt(25, 25); px.G < 180 || px.A < 250 {
			t.Fatalf("valid sibling sprite pixel at (25,25) = %v, want opaque green", px)
		}
	})
}

func TestCompAnimCacheStableWhenSecondGroupFailsCapture(t *testing.T) {
	// Place one small valid spinner and 16 large 500x500 disjoint animated boxes
	// (each 500x500 backdrop = 250,000 px, sprite supersampled 512x512 = 262,144 px).
	// Total validGroups fit inside backdrop budget (16 * 250,000 = 4,000,000 <= 4<<20 = 4,194,304),
	// so all 16 enter validGroups, while sprite capture exceeds maxCompAnimPixels and drops
	// the trailing groups. Subsequent frames must STILL hit p.compAnim cache without thrashing.
	var htmlBuf bytes.Buffer
	htmlBuf.WriteString(`<!DOCTYPE html><html><head><style>
body { margin: 0; position: relative; }
@keyframes w { 0% { transform: translateX(0px); } 100% { transform: translateX(2px); } }
#s { position: absolute; left: 0; top: 0; width: 30px; height: 30px; background: #00aa00; animation: w 4s linear infinite; }
.big { position: absolute; width: 490px; height: 490px; background: #0000aa; animation: w 4s linear infinite; }
</style></head><body><div id="s"></div>`)
	coords := [][2]string{
		{"40", "0"}, {"540", "0"}, {"1040", "0"}, {"1540", "0"}, {"2040", "0"},
		{"40", "500"}, {"540", "500"}, {"1040", "500"}, {"1540", "500"}, {"2040", "500"},
		{"40", "1000"}, {"540", "1000"}, {"1040", "1000"}, {"1540", "1000"}, {"2040", "1000"},
	}
	for _, xy := range coords {
		htmlBuf.WriteString(`<div class="big" style="left:` + xy[0] + `px;top:` + xy[1] + `px;"></div>`)
	}
	htmlBuf.WriteString(`</body></html>`)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(htmlBuf.Bytes())
	}))
	defer srv.Close()

	p := NewPage(Config{
		Width:            2600,
		Height:           1600,
		DPR:              1,
		ScriptingEnabled: true,
		OnFrame:          func(img *image.RGBA, dirty image.Rectangle) {},
	})
	defer p.Close()

	p.Navigate(srv.URL)
	var st1 *compAnimState
	var under1 *image.RGBA
	var f1 uint64
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		p.Do(context.Background(), func(d *Doc) {
			if p.compAnim.state != nil && len(p.compAnim.state.groups) > 0 &&
				len(p.compAnim.pending) > 0 && !p.compAnim.pending[0] && p.frames >= 3 {
				st1 = p.compAnim.state
				under1 = st1.groups[0].under
				f1 = p.frames
			}
		})
		if st1 != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st1 == nil {
		t.Fatal("compAnim.state never populated")
	}

	// Wait for at least 3 more animation frames on the main loop.
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var f2 uint64
		p.Do(context.Background(), func(d *Doc) { f2 = p.frames })
		if f2 >= f1+3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	var st2 *compAnimState
	var under2 *image.RGBA
	p.Do(context.Background(), func(d *Doc) {
		st2 = p.compAnim.state
		if st2 != nil && len(st2.groups) > 0 {
			under2 = st2.groups[0].under
		}
	})
	if st2 != st1 || under2 != under1 {
		t.Fatalf("compAnimCache thrashed on every frame when trailing group exceeded pixel budget (st1=%p st2=%p under1=%p under2=%p)",
			st1, st2, under1, under2)
	}
}
