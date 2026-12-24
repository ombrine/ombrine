package engine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"browser/media/mediatest"
)

// ytLikePage is a watch page shaped like YouTube's around its player: a
// blurred thumbnail behind the player (filter: blur, rounded clip), the
// player clipped to rounded corners, a hidden (opacity 0) controls bar
// and a translucent watermark over the video, text around it.
const ytLikePage = `<!doctype html><body style="margin:0;font:14px sans-serif;background:#fff">
<div style="height:56px;border-bottom:1px solid #ddd">masthead</div>
<div style="position:relative;margin:12px 16px;width:%dpx;height:%dpx">
 <div style="position:absolute;inset:0;border-radius:8px;overflow:hidden">
  <div style="position:absolute;inset:0;filter:blur(15px);background:linear-gradient(90deg,#c33,#36c)"></div>
 </div>
 <div id=player style="position:absolute;inset:0;border-radius:12px;overflow:hidden;background:#000">
  <video id=v autoplay muted playsinline src="/m.fake" style="position:absolute;left:0;top:0;width:100%%;height:100%%"></video>
  <div style="position:absolute;left:12px;right:12px;bottom:0;height:48px;opacity:0;background:linear-gradient(transparent,#000)">
   <div style="height:4px;background:red;transform:scaleX(.3);transform-origin:0 0"></div>
   <svg width=40 height=40 style="filter:drop-shadow(0 0 1px #000)"><path d="M12 10L30 20L12 30Z" fill=#fff /></svg>
  </div>
  <div style="position:absolute;right:12px;bottom:64px;width:40px;height:40px;opacity:.7;background:#fff;border-radius:50%%"></div>
 </div>
</div>
<h1 style="margin:12px 16px">A video title</h1>
<p style="margin:0 16px">` + "Lorem ipsum dolor sit amet, consectetur adipiscing elit. " + `</p>
<script>v.onplaying = () => document.body.dataset.playing = 1;</script>`

type playStats struct {
	frames, dropped int // frames shown (FrameGen) and not shown (frame rate x time - shown)
	steps           int // rendering steps (tiled frames painted)
	regionPx        int // device pixels repainted in the tile cache
	relayouts       int // layout trees built while playing
	wall            time.Duration
}

// playYTLike plays a w x h fps synthetic video in ytLikePage for d and
// reports what the engine did meanwhile.
func playYTLike(t testing.TB, vw, vh, fps, cssW, cssH int, d time.Duration) playStats {
	mediatest.Register()
	spec := mediatest.Spec{Video: true, W: vw, H: vh, FPS: fps, KeyEvery: fps, Duration: d + 5*time.Second}
	file := mediatest.File(spec)
	page := fmt.Sprintf(ytLikePage, cssW, cssH)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/m.fake" {
			w.Header().Set("Content-Type", "video/x-fake")
			w.Write(file)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(page))
	}))
	defer srv.Close()
	tp := newTestPage(t.(*testing.T), false, func(c *Config) {
		c.ScriptingEnabled = true
		c.AutoplayWithoutGesture = true
		c.Width, c.Height = cssW+64, cssH+240
	})
	tp.Navigate(srv.URL) // not load: a playing video keeps the page from idling
	tp.waitFor("playing", func(d *Doc) bool {
		b := d.Document().Body()
		return b != nil && b.HasAttribute("data-playing")
	})
	time.Sleep(300 * time.Millisecond) // past the start-up frames
	var st0, st1 playStats
	snap := func(s *playStats) {
		tp.do(func(d *Doc) {
			s.steps = tp.Page.tiles.stats.frames
			s.regionPx = tp.Page.tiles.stats.regionPixels
			s.relayouts = d.ds.layouts
			if sw, ok := d.ds.mediaWin().(scaledMediaWindow); ok {
				s.frames = int(sw.VideoFrameGen(d.Document().GetElementByID("v")))
			}
		})
	}
	snap(&st0)
	start := time.Now()
	time.Sleep(d)
	snap(&st1)
	wall := time.Since(start)
	shown := st1.frames - st0.frames
	return playStats{frames: shown, dropped: max(int(wall.Seconds()*float64(fps))-shown, 0), steps: st1.steps - st0.steps,
		regionPx: st1.regionPx - st0.regionPx, relayouts: st1.relayouts - st0.relayouts, wall: wall}
}

// TestVideoPlaybackNoRelayout: a playing video repaints only its own
// rect, frame after frame, without laying the page out again.
func TestVideoPlaybackNoRelayout(t *testing.T) {
	if testing.Short() {
		t.Skip("plays for a second")
	}
	s := playYTLike(t, 640, 360, 30, 640, 360, time.Second)
	t.Logf("%+v", s)
	if s.frames < 10 {
		t.Fatalf("only %d frames shown in %v", s.frames, s.wall)
	}
	if s.relayouts > 2 {
		t.Errorf("%d relayouts while playing %d frames", s.relayouts, s.frames)
	}
	if s.steps > 0 && s.regionPx/s.steps > 2*640*360 {
		t.Errorf("%d px repainted per frame for a 640x360 video", s.regionPx/s.steps)
	}
}

// TestVideoPlaybackPerf (BROWSERGO_VIDEO_PERF=1) reports the presented
// frame rate of 720p60 and 1080p30 synthetic video in the YouTube-like
// page; the decoder is free, so this is the engine's frame path alone.
func TestVideoPlaybackPerf(t *testing.T) {
	if os.Getenv("BROWSERGO_VIDEO_PERF") == "" {
		t.Skip("BROWSERGO_VIDEO_PERF not set")
	}
	cases := []struct{ w, h, fps, cw, ch int }{
		{1280, 720, 60, 854, 480}, {1280, 720, 60, 1280, 720}, {1920, 1080, 30, 1280, 720}, {1920, 1080, 60, 1280, 720},
	}
	if os.Getenv("BROWSERGO_VIDEO_PERF") == "one" {
		cases = cases[1:2]
	}
	for _, c := range cases {
		s := playYTLike(t, c.w, c.h, c.fps, c.cw, c.ch, 3*time.Second)
		sec := s.wall.Seconds()
		t.Logf("%dx%d@%d in %dx%d: %.1f fps shown, %.1f dropped/s, %.1f steps/s, %d px/step, %d relayouts",
			c.w, c.h, c.fps, c.cw, c.ch, float64(s.frames)/sec, float64(s.dropped)/sec, float64(s.steps)/sec,
			s.regionPx/max(s.steps, 1), s.relayouts)
	}
}
