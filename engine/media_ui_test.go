package engine

import (
	"bytes"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
	"browser/media/controls"
	"browser/media/mediatest"
	"browser/platform"
	"browser/webapi"
)

// Seek bar drag (preview, seek on release), idle auto-hide during
// playback and the media context menu.
func TestMediaControlsDragIdleMenu(t *testing.T) {
	mediatest.Register()
	file := mediatest.File(mediatest.Spec{Video: true, W: 64, H: 32, FPS: 10, Duration: 6 * time.Second})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/m.fake" {
			w.Header().Set("Content-Type", "video/x-fake")
			http.ServeContent(w, r, "m.fake", time.Time{}, bytes.NewReader(file)) // ranges: seekable
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><body style="margin:0">
<video id=v controls preload=auto src="/m.fake" style="display:block;width:320px;height:160px"></video>
<script>v.oncanplaythrough = () => document.body.dataset.ready = 1</script>`))
	}))
	defer srv.Close()
	var mu sync.Mutex
	var menu *ContextMenu
	tp := newTestPage(t, false, func(c *Config) {
		c.ScriptingEnabled = true
		c.OnContextMenu = func(m ContextMenu) { mu.Lock(); menu = &m; mu.Unlock() }
	})
	tp.load(srv.URL)
	tp.waitFor("ready", func(d *Doc) bool { return d.Document().Body().HasAttribute("data-ready") })
	video := func(d *Doc) *dom.Node { return d.Document().GetElementByID("v") }
	state := func() (st *controls.State) {
		tp.do(func(d *Doc) { st, _ = d.ds.controlsState(video(d)) })
		return st
	}

	// seek bar: track from x=16 to 304 at y=114 (panel layout, controls.go)
	x0, x1, y := 16+288/4, 16+288/2, 114
	tp.SendInput(platform.MouseEvent{X: x0, Y: y, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: x0, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.idle()
	if s := state(); !s.Seeking || math.Abs(s.SeekFrac-0.25) > 0.02 || s.Current != 0 {
		t.Fatalf("press: seeking %v frac %v current %v", s.Seeking, s.SeekFrac, s.Current)
	}
	tp.SendInput(platform.MouseEvent{X: x1, Y: y + 40, Kind: platform.MouseMove, Buttons: 1}) // off the bar: still tracked
	tp.idle()
	if s := state(); !s.Seeking || math.Abs(s.SeekFrac-0.5) > 0.02 {
		t.Fatalf("drag: seeking %v frac %v", s.Seeking, s.SeekFrac)
	}
	tp.SendInput(platform.MouseEvent{X: x1, Y: y + 40, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	var last webapi.MediaState
	for i := 0; ; i++ {
		ok := false
		tp.do(func(d *Doc) {
			last, _ = d.ds.mediaWin().MediaElementState(video(d))
			ok = math.Abs(last.Current-3) < 0.3
		})
		if ok {
			break
		}
		if i > 500 {
			t.Fatalf("not seeked to the middle: %+v", last)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if s := state(); s.Seeking {
		t.Fatal("still seeking after release")
	}

	// idle hide while playing and hovered
	tp.do(func(d *Doc) { d.ds.mediaWin().MediaCommand(video(d), "play", 0) })
	tp.SendInput(platform.MouseEvent{X: 160, Y: 50, Kind: platform.MouseMove})
	tp.waitFor("playing", func(d *Doc) bool {
		st, _ := d.ds.mediaWin().MediaElementState(video(d))
		return !st.Paused
	})
	if s := state(); !s.Visible {
		t.Fatal("controls hidden right after a move")
	}
	tp.do(func(d *Doc) { mediaUIOf(video(d)).lastMove = time.Now().Add(-3 * time.Second) })
	if s := state(); s.Visible {
		t.Fatal("controls still shown after the idle delay")
	}
	tp.SendInput(platform.MouseEvent{X: 161, Y: 50, Kind: platform.MouseMove})
	tp.idle()
	if s := state(); !s.Visible {
		t.Fatal("a move did not show the controls")
	}

	// context menu
	tp.SendInput(platform.MouseEvent{X: 160, Y: 50, Kind: platform.MouseDown, Button: platform.ButtonRight, Buttons: 2})
	tp.SendInput(platform.MouseEvent{X: 160, Y: 50, Kind: platform.MouseUp, Button: platform.ButtonRight})
	tp.idle()
	mu.Lock()
	m := menu
	mu.Unlock()
	if m == nil || m.Media == nil || !m.Media.Video || !m.Media.Controls || m.Media.Loop || !strings.HasSuffix(m.Media.URL, "/m.fake") {
		t.Fatalf("media menu %+v", m)
	}
	tp.ContextCommand(m.ID, CmdMediaLoop, "")
	tp.ContextCommand(m.ID, CmdMediaControls, "")
	tp.idle()
	tp.do(func(d *Doc) {
		if !video(d).HasAttribute("loop") {
			t.Error("Loop did not set the loop attribute")
		}
		if mediaControlsShown(video(d)) || !video(d).HasAttribute("controls") {
			t.Error("Show controls did not hide the controls (or changed the attribute)")
		}
	})
}
