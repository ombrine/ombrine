package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"browser/media/mediatest"
	"browser/platform"
)

// TestMediaVideoPaintControlsAudible plays a <video> (synthetic test
// container) through the real webapi/pipeline: its first frame is painted
// in the element's box, the media's size is its natural size, a click on
// the controls' play button starts playback (a user gesture: unmuted
// autoplay policy satisfied) and the page reports audible output.
func TestMediaVideoPaintControlsAudible(t *testing.T) {
	mediatest.Register()
	spec := mediatest.Spec{Video: true, Audio: true, W: 64, H: 32, FPS: 10, Duration: 3 * time.Second}
	file := mediatest.File(spec)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/m.fake":
			w.Header().Set("Content-Type", "video/x-fake")
			w.Write(file)
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!doctype html><body style="margin:0;background:#fff">
<video id=v controls preload=auto src="/m.fake" style="display:block;width:320px;height:160px;object-fit:fill"></video>
<video id=n preload=metadata src="/m.fake"></video>
<script>
v.oncanplaythrough = () => document.body.dataset.ready = 1;
v.onplaying = () => document.body.dataset.playing = 1;
n.onloadedmetadata = () => document.body.dataset.meta = 1;
</script>`))
		}
	}))
	defer srv.Close()
	var audible atomic.Int32
	tp := newTestPage(t, false, func(c *Config) {
		c.ScriptingEnabled = true
		c.OnAudible = func(on bool) {
			if on {
				audible.Store(1)
			} else {
				audible.Store(2)
			}
		}
	})
	tp.load(srv.URL)
	for i := 0; ; i++ {
		ok, diag := false, ""
		tp.do(func(d *Doc) {
			ok = d.Document().Body().HasAttribute("data-ready") && d.Document().Body().HasAttribute("data-meta")
			for _, id := range []string{"v", "n"} {
				st, _ := d.ds.mediaWin().MediaElementState(d.Document().GetElementByID(id))
				diag += fmt.Sprintf("%s: %+v; ", id, st)
			}
		})
		if ok {
			break
		}
		if i > 500 {
			t.Fatalf("canplaythrough/loadedmetadata: %s", diag)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// natural size from the media's metadata
	var diag string
	for i := 0; ; i++ {
		ok := false
		tp.do(func(d *Doc) {
			n := d.Document().GetElementByID("n")
			bb, _ := d.Layout().BorderBox(n)
			w, h := provider{d.ds}.MediaSize(n)
			ok = bb.W() == 64 && bb.H() == 32
			diag = fmt.Sprintf("box %v media %dx%d ui %+v", bb, w, h, n.UserData(fkMediaUI))
		})
		if ok {
			break
		}
		if i > 500 {
			t.Fatalf("natural size: %s", diag)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// the frame is painted: compare with the decoded frame's pixel
	var want [4]uint8
	tp.do(func(d *Doc) {
		mw := d.ds.mediaWin()
		img, _ := mw.VideoFrame(d.Document().GetElementByID("v"))
		if img == nil {
			t.Fatal("no current frame")
		}
		r, g, b, a := img.At(1, 1).RGBA()
		want = [4]uint8{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), uint8(a >> 8)}
	})
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	shot, err := tp.Screenshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c := shot.RGBAAt(10, 10)
	if d := int(c.R) - int(want[0]); d < -3 || d > 3 || int(c.G)-int(want[1]) < -3 || int(c.G)-int(want[1]) > 3 {
		t.Fatalf("video pixel %v, frame %v", c, want)
	}
	// controls: darker gradient at the bottom of the paused video
	if b := shot.RGBAAt(160, 150); b.R > 200 && b.G > 200 {
		t.Errorf("no controls panel at the bottom: %v", b)
	}
	// click the play button (left of the buttons row)
	x, y := 8+16, 160-4-16
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	tp.waitFor("playing", func(d *Doc) bool { return d.Document().Body().HasAttribute("data-playing") })
	deadline := time.Now().Add(testTimeout)
	for audible.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if audible.Load() != 1 {
		t.Fatal("playing page not reported audible")
	}
	// keyboard: Space toggles the last used media element
	tp.key(" ", 0)
	tp.waitFor("paused by Space", func(d *Doc) bool {
		st, ok := d.ds.mediaWin().MediaElementState(d.Document().GetElementByID("v"))
		return ok && st.Paused
	})
}

// TestMediaRealFiles loads a plain <video src=clip.webm> (VP9 + Opus) and
// <audio src=tone.mp3> from the repository's generated test media through
// the real containers and decoders: the video's first frame is painted
// at its natural size and the audio plays to its end.
func TestMediaRealFiles(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!doctype html><body style="margin:0;background:#fff">
<video id=v preload=auto src="clip-vp9.webm" style="display:block"></video>
<audio id=a preload=auto src="tone.mp3"></audio>
<script>
v.oncanplaythrough = () => document.body.dataset.vready = 1;
a.oncanplaythrough = () => document.body.dataset.aready = 1;
a.onended = () => document.body.dataset.aended = a.currentTime.toFixed(2) + '/' + a.duration.toFixed(2);
a.onerror = v.onerror = e => document.body.dataset.err = e.target.id + ':' + e.target.error.message;
</script>`))
		default:
			http.ServeFile(w, r, "../testdata/oracle/media"+r.URL.Path)
		}
	}))
	defer srv.Close()
	tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
	tp.load(srv.URL + "/")
	tp.waitFor("canplaythrough", func(d *Doc) bool {
		b := d.Document().Body()
		if e, ok := b.GetAttribute("data-err"); ok {
			t.Fatalf("media error %s", e)
		}
		return b.HasAttribute("data-vready") && b.HasAttribute("data-aready")
	})
	tp.waitFor("natural size", func(d *Doc) bool {
		bb, _ := d.Layout().BorderBox(d.Document().GetElementByID("v"))
		return bb.W() == 64 && bb.H() == 36
	})
	// the first frame (ffmpeg testsrc2: not white, not black) is painted
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	shot, err := tp.Screenshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var want [3]uint8
	tp.do(func(d *Doc) {
		img, _ := d.ds.mediaWin().VideoFrame(d.Document().GetElementByID("v"))
		if img == nil {
			t.Fatal("no current frame")
		}
		r, g, b, _ := img.At(32, 18).RGBA()
		want = [3]uint8{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8)}
	})
	c := shot.RGBAAt(32, 18)
	for i, v := range []uint8{c.R, c.G, c.B} {
		if d := int(v) - int(want[i]); d < -3 || d > 3 {
			t.Fatalf("painted pixel %v, frame %v", c, want)
		}
	}
	// audio: play() from script needs a user gesture; muted audio is not
	// exempt (Chromium), so activate the page with a click first
	tp.SendInput(platform.MouseEvent{X: 300, Y: 300, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: 300, Y: 300, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	tp.waitFor("activation", func(d *Doc) bool { return d.ds.stickyActivation })
	tp.Eval("a.play()")
	n := 0
	tp.waitFor("audio ended", func(d *Doc) bool {
		if n++; n%50 == 0 {
			st, _ := d.ds.mediaWin().MediaElementState(d.Document().GetElementByID("a"))
			t.Logf("audio state %+v act %v", st, d.ds.stickyActivation)
		}
		v, ok := d.Document().Body().GetAttribute("data-aended")
		if ok && v != "" {
			t.Logf("audio ended at %s", v)
		}
		return ok
	})
}
