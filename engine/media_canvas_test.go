package engine

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/mediatest"
)

// knownColorVideo is a synthetic video whose every frame is the BT.601
// full-range colour Y=100 Cb=150 Cr=170, which is (159, 62, 139) in sRGB.
func knownColorVideo() []byte {
	spec := mediatest.Spec{Video: true, W: 32, H: 16, FPS: 10, Duration: 2 * time.Second}
	var ss []media.Sample
	fd := 100 * time.Millisecond
	for i := 0; i < 20; i++ {
		pts := time.Duration(i) * fd
		ss = append(ss, media.Sample{Track: 1, PTS: pts, DTS: pts, Duration: fd, Key: true, Data: []byte{100, 150, 170}})
	}
	return append(mediatest.Header(spec), mediatest.EncodeSamples(ss)...)
}

// TestVideoFrameToCanvas: the current frame of a <video> reaches 2D
// drawImage, createImageBitmap, WebCodecs VideoFrame and WebGL texImage2D
// with the right colour, and a cross-origin video taints the canvas.
func TestVideoFrameToCanvas(t *testing.T) {
	mediatest.Register()
	file := knownColorVideo()
	serve := func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/v.fake" {
			w.Header().Set("Content-Type", "video/x-fake")
			w.Write(file)
			return true
		}
		return false
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serve(w, r) }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serve(w, r) {
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><body>
<video id=v muted preload=auto src="/v.fake"></video>
<video id=x muted preload=auto src="` + other.URL + `/v.fake"></video>
<script>
const ready = el => new Promise(r => { if (el.readyState >= 2) r(); else el.addEventListener('loadeddata', r, {once: true}); });
function px(ctx) { return Array.from(ctx.getImageData(8, 4, 1, 1).data.slice(0, 3)).join(' '); }
(async () => {
	const out = [];
	try {
		await ready(v); await ready(x);
		const c = document.createElement('canvas'); c.width = 32; c.height = 16;
		const ctx = c.getContext('2d');
		ctx.drawImage(v, 0, 0); out.push('draw ' + px(ctx));
		const bm = await createImageBitmap(v);
		ctx.clearRect(0, 0, 32, 16); ctx.drawImage(bm, 0, 0); out.push('bitmap ' + bm.width + 'x' + bm.height + ' ' + px(ctx));
		if (window.VideoFrame) {
			const f = new VideoFrame(v);
			ctx.clearRect(0, 0, 32, 16); ctx.drawImage(f, 0, 0); out.push('frame ' + px(ctx)); f.close();
		}
		const g = document.createElement('canvas').getContext('webgl');
		const tex = g.createTexture(); g.bindTexture(g.TEXTURE_2D, tex);
		g.texImage2D(g.TEXTURE_2D, 0, g.RGBA, g.RGBA, g.UNSIGNED_BYTE, v);
		const fb = g.createFramebuffer(); g.bindFramebuffer(g.FRAMEBUFFER, fb);
		g.framebufferTexture2D(g.FRAMEBUFFER, g.COLOR_ATTACHMENT0, g.TEXTURE_2D, tex, 0);
		const p = new Uint8Array(4); g.readPixels(8, 4, 1, 1, g.RGBA, g.UNSIGNED_BYTE, p);
		out.push('webgl ' + Array.from(p.slice(0, 3)).join(' '));
		const t = document.createElement('canvas'); t.width = t.height = 4;
		const tc = t.getContext('2d'); tc.drawImage(x, 0, 0);
		try { tc.getImageData(0, 0, 1, 1); out.push('clean'); } catch (e) { out.push(e.name); }
	} catch (e) { out.push('error ' + e); }
	document.body.dataset.done = out.join('|');
})();
</script>`))
	}))
	defer srv.Close()
	tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
	tp.load(srv.URL)
	var got string
	tp.waitFor("script results", func(d *Doc) bool {
		got, _ = d.Document().Body().GetAttribute("data-done")
		return got != ""
	})
	t.Logf("results: %s", got)
	want := [3]int{159, 62, 139}
	seen := map[string]bool{}
	for _, f := range strings.Split(got, "|") {
		p := strings.Fields(f)
		if len(p) == 0 {
			continue
		}
		seen[p[0]] = true
		switch p[0] {
		case "draw", "frame", "webgl", "bitmap":
			if p[0] == "bitmap" {
				if len(p) < 2 || p[1] != "32x16" {
					t.Errorf("createImageBitmap(video) size: %q", f)
					continue
				}
				p = append(p[:1], p[2:]...)
			}
			if len(p) != 4 {
				t.Errorf("bad result %q", f)
				continue
			}
			for i := 0; i < 3; i++ {
				v, _ := strconv.Atoi(p[i+1])
				if d := v - want[i]; d < -3 || d > 3 {
					t.Errorf("%s: got %v, want %v (BT.601 full range)", p[0], p[1:], want)
					break
				}
			}
		case "clean":
			t.Errorf("cross-origin video did not taint the canvas")
		case "error":
			t.Errorf("script: %s", f)
		}
	}
	for _, k := range []string{"draw", "bitmap", "webgl", "SecurityError"} {
		if !seen[k] {
			t.Errorf("missing %s result in %q", k, got)
		}
	}
}
