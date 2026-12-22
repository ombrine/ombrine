//go:build linux

package oracle

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"
)

func TestWebKitWindowCoversPointer(t *testing.T) {
	for _, w := range []int{100, 480, 800, 1000, 1600, 3000} {
		x := wkWindowX(w)
		if x < 0 || !(x <= wkScreenW/2 && wkScreenW/2 < x+w) {
			t.Errorf("width %d: window at x=%d does not cover the pointer at %d", w, x, wkScreenW/2)
		}
	}
}

// TestWebKitLaunchClose starts the WebKitGTK engine, checks an exact
// viewport and evaluation, and that Close leaves no process behind.
func TestWebKitLaunchClose(t *testing.T) {
	exe := FindWebKitDriver()
	if exe == "" || wkFindMiniBrowser() == "" {
		t.Skip("WebKitWebDriver/MiniBrowser not installed")
	}
	if testing.Short() || os.Getenv("BROWSER_ORACLE") == "" {
		t.Skip("starts WebKitGTK; set BROWSER_ORACLE=1 to run")
	}
	b, err := LaunchWebKit(exe, tmpRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	wk := b.(*WebKit)
	defer wk.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, w := range []int{480, 1000} {
		p, err := b.NewPage(ctx, w, DefaultHeight)
		if err != nil {
			t.Fatal(err)
		}
		v, err := p.Eval(ctx, "[innerWidth, innerHeight, devicePixelRatio, document.hasFocus(), undefined]")
		p.Close()
		if err != nil {
			t.Fatal(err)
		}
		if want := `[` + strconv.Itoa(w) + `,800,1,true,null]`; string(v) != want {
			t.Errorf("got %s, want %s", v, want)
		}
	}
	p, _ := b.NewPage(ctx, 800, DefaultHeight)
	if _, err := p.Eval(ctx, "missingThing()"); err == nil {
		t.Error("exception not reported")
	}
	p.Close()
	wk.Close()
	if n := liveWebKitProcesses(wk.token); n != 0 {
		t.Fatalf("%d webkit processes leaked", n)
	}
}
