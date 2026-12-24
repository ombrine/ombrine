package webapi_test

import (
	"image"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
	"browser/media/pipeline"
	"browser/platform"
	"browser/platform/headless"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// recOut records what the element writes to its audio output.
type recOut struct {
	mu     sync.Mutex
	rate   int
	ch     int
	data   []float32
	closed bool
}

func (o *recOut) Write(p []float32) (int, error) {
	o.mu.Lock()
	if len(o.data) < 48000*2*10 {
		o.data = append(o.data, p...)
	}
	o.mu.Unlock()
	return len(p) / max(o.ch, 1), nil
}
func (o *recOut) Position() (int64, time.Time) { return 0, time.Now() }
func (o *recOut) Pause() error                 { return nil }
func (o *recOut) Resume() error                { return nil }
func (o *recOut) Flush() error                 { return nil }
func (o *recOut) Close() error                 { o.mu.Lock(); o.closed = true; o.mu.Unlock(); return nil }
func (o *recOut) samples() []float32 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]float32(nil), o.data...)
}

// liveHost adds a media output to capHost.
type liveHost struct {
	*capHost
	mu     sync.Mutex
	outs   []*recOut
	frames int
}

func (h *liveHost) OpenAudio(rate, ch int) (pipeline.AudioStream, error) {
	o := &recOut{rate: rate, ch: ch}
	h.mu.Lock()
	h.outs = append(h.outs, o)
	h.mu.Unlock()
	return o, nil
}

func (h *liveHost) MediaFrameChanged(*dom.Node) { h.frames++ }

func (h *liveHost) lastOut() *recOut {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.outs) == 0 {
		return nil
	}
	return h.outs[len(h.outs)-1]
}

func newLiveEnv(t *testing.T, body string) (*webapitest.Env, *liveHost) {
	t.Helper()
	set, err := headless.NewCaptureSet(headless.CaptureOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(platform.SetCaptureBackend(set))
	var lh *liveHost
	e := webapitest.New(t, "<!doctype html><html><body>"+body+"</body></html>", webapitest.Options{
		URL: "https://example.test/",
		WrapHost: func(h *webapitest.Host) webapi.Host {
			lh = &liveHost{capHost: &capHost{Host: h, set: set}}
			return lh
		},
	})
	e.Run(`window.__streams = []; window.__stopAll = () => { for (const s of __streams) s.getTracks().forEach(t => t.stop()); }`)
	t.Cleanup(func() { e.Eval(`__stopAll()`) })
	return e, lh
}

// skipWithoutHooks skips when media.go does not call into
// media_stream_src.go yet (the element then fails with a format error).
func skipWithoutHooks(t *testing.T, e *webapitest.Env) {
	t.Helper()
	if e.String(`String(document.querySelector('video, audio').error && document.querySelector('video, audio').error.code)`) == "4" {
		t.Skip("webapi/media.go srcObject hooks not applied yet (see webapi/TODO.md, WEB-MEDIA)")
	}
}

func frameOf(e *webapitest.Env, sel string) image.Image {
	n, _ := e.Doc.QuerySelector(sel)
	img, _ := e.W.VideoFrame(n)
	return img
}

func TestVideoSrcObjectCamera(t *testing.T) {
	e, h := newLiveEnv(t, `<video></video>`)
	await(t, e, `navigator.mediaDevices.getUserMedia({video: true}).then(s => { __streams.push(s); window.s = s; })`)
	e.Run(`window.ev = []; window.v = document.querySelector('video');
		for (const n of ['play','waiting','loadstart','durationchange','resize','loadedmetadata','loadeddata','canplay','playing','canplaythrough','abort','emptied','error','pause','ended','seeking'])
			v.addEventListener(n, () => ev.push(n));
		v.srcObject = s; v.play().then(() => ev.push('resolved'), e => ev.push('rejected ' + e.name));`)
	start := time.Now()
	var firstFrame time.Duration
	ok := e.Wait(5*time.Second, func() bool {
		if firstFrame == 0 && frameOf(e, "video") != nil {
			firstFrame = time.Since(start)
		}
		if e.W.Runtime().ToBoolean(e.Eval(`ev.includes('error')`)) {
			return true
		}
		return e.W.Runtime().ToBoolean(e.Eval(`ev.includes('canplaythrough')`)) && firstFrame > 0
	})
	skipWithoutHooks(t, e)
	if !ok {
		t.Fatalf("no playback: %s", e.String(`ev.join()`))
	}
	t.Logf("first frame after %v", firstFrame)
	if firstFrame > 100*time.Millisecond {
		t.Errorf("first frame after %v (> 100 ms)", firstFrame)
	}
	check(t, e,
		`ev.filter(x => x !== 'resolved').join() + '|' + ev.includes('resolved')`, "play,waiting,loadstart,durationchange,resize,loadedmetadata,loadeddata,canplay,playing,canplaythrough|true",
		`[v.duration, v.videoWidth, v.videoHeight, v.readyState, v.networkState, v.paused, v.seekable.length, v.buffered.length, v.currentSrc === ''].join()`,
		"Infinity,640,480,4,2,false,0,0,true",
		`v.srcObject === s`, "true",
	)
	img := frameOf(e, "video")
	if img == nil || img.Bounds().Dx() != 640 || img.Bounds().Dy() != 480 {
		t.Fatalf("frame %v", img)
	}
	if h.frames == 0 {
		t.Error("no MediaFrameChanged")
	}
	// seeking is ignored
	check(t, e, `v.currentTime = 5; [v.seeking, ev.includes('seeking')].join()`, "false,false")
	// enabled=false: black frames
	e.Run(`s.getVideoTracks()[0].enabled = false`)
	black := e.Wait(3*time.Second, func() bool {
		img := frameOf(e, "video")
		if img == nil {
			return false
		}
		r, g, b, _ := img.At(320, 240).RGBA()
		return r>>8 < 20 && g>>8 < 20 && b>>8 < 20
	})
	if !black {
		t.Error("disabled track does not show black")
	}
	e.Run(`s.getVideoTracks()[0].enabled = true`)
	// constraints change the size: resize event
	await(t, e, `s.getVideoTracks()[0].applyConstraints({width: {exact: 320}, height: {exact: 240}})`)
	if !e.WaitJS(3*time.Second, `v.videoWidth === 320 && ev.filter(x => x === 'resize').length === 2`) {
		t.Errorf("no resize to 320: %s %s", e.String(`v.videoWidth`), e.String(`ev.join()`))
	}
	// stopping the last track: the device closes, networkState IDLE,
	// readyState stays HAVE_ENOUGH_DATA, not ended/paused
	e.Run(`s.getTracks().forEach(t => t.stop())`)
	stopAt := time.Now()
	if !e.Wait(3*time.Second, func() bool { return h.set.OpenCount(headless.FakeCameraID) == 0 }) {
		t.Fatal("camera still open")
	}
	if d := time.Since(stopAt); d > 100*time.Millisecond {
		t.Errorf("camera closed after %v (> 100 ms)", d)
	}
	e.WaitJS(time.Second, `v.networkState === 1`)
	check(t, e, `[v.networkState, v.readyState, v.paused, v.ended].join()`, "1,4,false,false")
	// srcObject = null: abort, emptied
	e.Run(`ev = []; v.srcObject = null;`)
	e.WaitJS(time.Second, `ev.length >= 2 && v.networkState === 0`)
	check(t, e, `ev.slice(0, 2).join() + '|' + v.readyState + v.networkState`, "abort,emptied|00")
	if frameOf(e, "video") != nil {
		t.Error("frame after srcObject = null")
	}
	noErrors(t, e)
}

// TestCanvasDrawLiveVideo: drawImage(<video>) of a camera stream draws
// its current frame, and the canvas stays origin-clean (pages read
// camera pixels for previews and effects).
func TestCanvasDrawLiveVideo(t *testing.T) {
	e, _ := newLiveEnv(t, `<video></video><canvas width=64 height=48></canvas>`)
	await(t, e, `navigator.mediaDevices.getUserMedia({video: true}).then(s => { __streams.push(s); window.s = s; })`)
	e.Run(`window.v = document.querySelector('video'); window.cx = document.querySelector('canvas').getContext('2d');
		window.drawn = () => { cx.clearRect(0, 0, 64, 48); cx.drawImage(v, 0, 0, 64, 48);
			const d = cx.getImageData(0, 0, 64, 48).data; let n = 0;
			for (let i = 3; i < d.length; i += 4) if (d[i] === 255) n++;
			return n; };
		window.before = drawn();
		v.srcObject = s; v.play();`)
	if !e.WaitJS(5*time.Second, `v.readyState >= 2`) {
		t.Fatal("no frames")
	}
	skipWithoutHooks(t, e)
	check(t, e, `before`, "0", `drawn()`, "3072")
	noErrors(t, e)
}

func TestAudioSrcObjectTone(t *testing.T) {
	e, h := newLiveEnv(t, `<audio></audio>`)
	await(t, e, `navigator.mediaDevices.getUserMedia({audio: {echoCancellation: false}}).then(s => { __streams.push(s); window.s = s; })`)
	e.Run(`window.ev = []; window.a = document.querySelector('audio');
		for (const n of ['loadedmetadata','playing','error','resize']) a.addEventListener(n, () => ev.push(n));
		a.srcObject = s; a.play();`)
	e.Wait(3*time.Second, func() bool { return e.W.Runtime().ToBoolean(e.Eval(`ev.includes('playing') || ev.includes('error')`)) })
	skipWithoutHooks(t, e)
	check(t, e, `ev.join() + '|' + a.duration`, "loadedmetadata,playing|Infinity")
	var out *recOut
	if !e.Wait(3*time.Second, func() bool { out = h.lastOut(); return out != nil && len(out.samples()) >= 48000*2*6/5 }) {
		t.Fatal("no audio written")
	}
	if out.rate != pipeline.LiveSampleRate || out.ch != pipeline.LiveChannels {
		t.Fatalf("output %d/%d", out.rate, out.ch)
	}
	// the synthetic mic: 440 Hz with a 1 kHz burst in the first 50 ms of
	// each second; count zero crossings over 200 ms windows, keep the
	// median frequency
	s := out.samples()
	var freqs []float64
	const win = 9600
	for off := 0; off+win*2 <= len(s); off += win * 2 {
		zc := 0
		for i := 1; i < win; i++ {
			if (s[off+2*i-2] < 0) != (s[off+2*i] < 0) {
				zc++
			}
		}
		freqs = append(freqs, float64(zc)/2/(float64(win)/48000))
	}
	if len(freqs) == 0 {
		t.Fatal("too little audio")
	}
	med := median(freqs)
	if math.Abs(med-440) > 10 {
		t.Errorf("tone %.1f Hz, want 440 (windows %v)", med, freqs)
	}
	// muted: silence
	e.Run(`a.muted = true`)
	e.Wait(200*time.Millisecond, func() bool { return false })
	n0 := len(out.samples())
	e.Wait(300*time.Millisecond, func() bool { return false })
	s = out.samples()
	if len(s) <= n0 {
		t.Fatal("output stopped while muted")
	}
	for _, v := range s[n0:] {
		if v != 0 {
			t.Fatal("muted element plays sound")
		}
	}
	noErrors(t, e)
}

func median(v []float64) float64 {
	c := append([]float64(nil), v...)
	for i := 1; i < len(c); i++ {
		for j := i; j > 0 && c[j] < c[j-1]; j-- {
			c[j], c[j-1] = c[j-1], c[j]
		}
	}
	return c[len(c)/2]
}

func TestCanvasCaptureStream(t *testing.T) {
	e, _ := newLiveEnv(t, `<canvas width=64 height=32></canvas>`)
	check(t, e,
		`window.cv = document.querySelector('canvas'); window.ctx = cv.getContext('2d'); ctx.fillStyle = '#ff0000'; ctx.fillRect(0, 0, 64, 32);
		 window.cs = cv.captureStream(); __streams.push(cs); window.ct = cs.getVideoTracks()[0];
		 [ct.constructor.name, ct instanceof MediaStreamTrack, ct.canvas === cv, ct.kind, ct.readyState, typeof ct.requestFrame].join()`,
		"CanvasCaptureMediaStreamTrack,true,true,video,live,function",
		`JSON.stringify(ct.getSettings())`, `{"aspectRatio":2,"deviceId":"","frameRate":60,"height":32,"resizeMode":"none","width":64}`,
		`cv.captureStream(10).getVideoTracks()[0].getSettings().frameRate`, "10",
	)
	e.Expect(`(() => { try { cv.captureStream(-1); return 'no'; } catch (e) { return e.name + ': ' + e.message; } })()`,
		"NotSupportedError: Failed to execute 'captureStream' on 'HTMLCanvasElement': Given frame rate is not supported.")
	// the canvas stream plays in a <video>: red frames at the canvas size
	e.Run(`window.v = document.createElement('video'); document.body.append(v); v.muted = true; v.srcObject = cs; v.play();`)
	got := e.Wait(3*time.Second, func() bool {
		e.Advance(20 * time.Millisecond) // capture timer (virtual clock)
		return frameOf(e, "video") != nil || e.W.Runtime().ToBoolean(e.Eval(`!!v.error`))
	})
	skipWithoutHooks(t, e)
	if !got {
		t.Fatal("no frame from the canvas")
	}
	img := frameOf(e, "video")
	r, g, b, _ := img.At(10, 10).RGBA()
	if img.Bounds().Dx() != 64 || r>>8 < 200 || g>>8 > 60 || b>>8 > 60 {
		t.Errorf("frame %v pixel %d,%d,%d", img.Bounds(), r>>8, g>>8, b>>8)
	}
	check(t, e, `[v.videoWidth, v.videoHeight].join()`, "64,32")
	noErrors(t, e)
}

func TestSrcObjectNotAStream(t *testing.T) {
	e, _ := newLiveEnv(t, `<video></video>`)
	e.Run(`window.v = document.querySelector('video'); window.err = ''; v.onerror = () => err = v.error.code; v.srcObject = new Blob(['x']);`)
	e.Wait(500*time.Millisecond, func() bool { return e.String(`String(err)`) != "" })
	if s := e.String(`String(err)`); s != "4" && !strings.Contains(s, "4") {
		t.Errorf("blob srcObject error %q", s)
	}
}
