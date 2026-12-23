package engine

import (
	"context"
	"encoding/json"
	"image"
	"os"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/platform"
)

// spanTimes is a Tracer summing the wall time of each top-level span kind.
type spanTimes struct {
	mu    sync.Mutex
	start map[string]time.Time
	sum   map[string]time.Duration
	n     map[string]int
}

func (s *spanTimes) LoopStart() {}
func (s *spanTimes) Begin(span string) {
	s.mu.Lock()
	s.start[span] = time.Now()
	s.mu.Unlock()
}
func (s *spanTimes) End(span string) {
	s.mu.Lock()
	if t, ok := s.start[span]; ok {
		s.sum[span] += time.Since(t)
		s.n[span]++
	}
	s.mu.Unlock()
}
func (s *spanTimes) reset() {
	s.mu.Lock()
	s.sum = map[string]time.Duration{}
	s.n = map[string]int{}
	s.mu.Unlock()
}
func (s *spanTimes) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b strings.Builder
	for k, v := range s.sum {
		if v > time.Millisecond {
			b.WriteString(k + "=" + v.Round(100*time.Microsecond).String() + " ")
		}
	}
	return b.String()
}

// TestPerfClick loads ENGINE_PERF_PAGE and clicks, one after the other,
// the elements matched by the selectors in ENGINE_PERF_CLICK (separated
// by "|"), logging the time from mouse down to idle (the frame included)
// and the engine spans it spent. ENGINE_PERF_PROF writes a CPU profile of
// the clicks only.
//
//	ENGINE_PERF_PAGE=file:///.../block.html ENGINE_PERF_CLICK='a[href="#s5"]|a[href="#s12"]' \
//	  go test ./engine -run TestPerfClick -v
func TestPerfClick(t *testing.T) {
	u, sels := os.Getenv("ENGINE_PERF_PAGE"), os.Getenv("ENGINE_PERF_CLICK")
	if u == "" || sels == "" {
		t.Skip("ENGINE_PERF_PAGE / ENGINE_PERF_CLICK not set")
	}
	tr := &spanTimes{start: map[string]time.Time{}}
	tr.reset()
	logs := &logRecorder{}
	p := NewPage(Config{Width: 1280, Height: 800, ScriptingEnabled: true, Tracer: tr, OnConsole: logs.add,
		ScriptTimeLimit: 120 * time.Second, OnFrame: func(*image.RGBA, image.Rectangle) {}})
	defer p.Close()
	p.Navigate(u)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()
	if err := p.WaitIdle(ctx); err != nil {
		t.Logf("not idle: %v", err)
	}
	if f := os.Getenv("ENGINE_PERF_PROF"); f != "" {
		w, err := os.Create(f)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		if err := pprof.StartCPUProfile(w); err != nil {
			t.Fatal(err)
		}
		defer pprof.StopCPUProfile()
	}
	for k, sel := range strings.Split(sels, "|") {
		js, _ := json.Marshal(sel)
		tag := "CLICKAT" + strconv.Itoa(k) + ":"
		p.Eval(`(function(){var e=document.querySelector(` + string(js) + `);if(!e)return;e.scrollIntoView({block:'center'});var r=e.getClientRects()[0];console.log('` + tag + `'+Math.round(r.left+2)+','+Math.round(r.top+r.height/2))})()`)
		_ = p.WaitIdle(ctx)
		var v string
		for _, l := range logs.get("") {
			if i := strings.Index(l, tag); i >= 0 {
				v = l[i+len(tag):]
			}
		}
		if v == "" {
			t.Fatalf("%s: no element", sel)
		}
		var x, y int
		for i, f := range strings.Split(strings.Trim(v, `"`), ",") {
			n := 0
			for _, c := range f {
				if c >= '0' && c <= '9' {
					n = n*10 + int(c-'0')
				}
			}
			if i == 0 {
				x = n
			} else {
				y = n
			}
		}
		tr.reset()
		t0 := time.Now()
		p.SendInput(platform.MouseEvent{Kind: platform.MouseDown, X: x, Y: y, Button: platform.ButtonLeft})
		_ = p.WaitIdle(ctx)
		down := time.Since(t0)
		p.SendInput(platform.MouseEvent{Kind: platform.MouseUp, X: x, Y: y, Button: platform.ButtonLeft})
		_ = p.WaitIdle(ctx)
		t.Logf("RESULT click %s at %d,%d: down %.1f ms, total %.1f ms; %s", sel, x, y,
			float64(down.Microseconds())/1000, float64(time.Since(t0).Microseconds())/1000, tr)
	}
}
