package engine

import (
	"context"
	"image"
	"os"
	"runtime/pprof"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/platform"
)

// TestPerfPage loads ENGINE_PERF_PAGE (a URL or file) with scripts and
// prints the console lines starting with RESULT, under a CPU profile
// written to ENGINE_PERF_PROF when set. It measures the dogfood
// incremental-layout repros (forced layouts, hover, scroll):
//
//	ENGINE_PERF_PAGE=file:///.../index.html go test ./engine -run TestPerfPage -v
//
// ENGINE_PERF_SCROLL=n then sends n wheel events of 100px at 16 ms
// intervals and logs RESULT with the page's window.frameStats() (the
// scroll-linked restyle repro), ENGINE_PERF_HOVER=n moves the mouse over
// n points across the viewport and logs the time per move.
func TestPerfPage(t *testing.T) {
	u := os.Getenv("ENGINE_PERF_PAGE")
	if u == "" {
		t.Skip("ENGINE_PERF_PAGE not set")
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
	logs := &logRecorder{}
	p := NewPage(Config{Width: 1280, Height: 800, ScriptingEnabled: true, OnConsole: logs.add,
		ScriptTimeLimit: 120 * time.Second, OnFrame: func(*image.RGBA, image.Rectangle) {}})
	defer p.Close()
	p.Navigate(u)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()
	if err := p.WaitIdle(ctx); err != nil {
		t.Logf("not idle: %v", err)
	}
	if d := os.Getenv("ENGINE_PERF_WAIT"); d != "" {
		w, _ := time.ParseDuration(d)
		time.Sleep(w)
		_ = p.WaitIdle(ctx)
	}
	if n, _ := strconv.Atoi(os.Getenv("ENGINE_PERF_SCROLL")); n > 0 {
		p.Eval("resetStats()")
		_ = p.WaitIdle(ctx)
		for i := 0; i < n; i++ {
			p.SendInput(platform.WheelEvent{X: 640, Y: 400, DY: 100})
			time.Sleep(16 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
		p.Eval("console.log('RESULT scroll ' + JSON.stringify(frameStats()))")
		time.Sleep(100 * time.Millisecond)
		_ = p.WaitIdle(ctx)
	}
	if n, _ := strconv.Atoi(os.Getenv("ENGINE_PERF_HOVER")); n > 0 {
		t0 := time.Now()
		for i := 0; i < n; i++ {
			p.SendInput(platform.MouseEvent{Kind: platform.MouseMove, X: 20 + i*1240/n, Y: 100 + (i*37)%600})
			_ = p.WaitIdle(ctx)
		}
		t.Logf("RESULT hover: %d moves, %.1f ms per move", n, float64(time.Since(t0).Microseconds())/1000/float64(n))
	}
	for _, l := range logs.get("") {
		if strings.Contains(l, "RESULT") {
			t.Log(l)
		}
	}
}
