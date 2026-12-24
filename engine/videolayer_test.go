package engine

import (
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/mediatest"
	"browser/profile"
)

// fakeSurfaceDecoder simulates Android MediaCodec direct-to-Surface decoding
// and Buffer <-> Surface mode switching for engine unit tests.
type fakeSurfaceCounters struct {
	presents atomic.Int64
	drops    atomic.Int64
	switches atomic.Int64
}

type fakeSurfaceDecoder struct {
	cnt     *fakeSurfaceCounters
	mu      sync.Mutex
	layerID uint32
	nextFID uint64
}

func (d *fakeSurfaceDecoder) SetOptions(o video.Options) {
	d.mu.Lock()
	d.layerID = o.SurfaceLayer
	d.mu.Unlock()
}

func (d *fakeSurfaceDecoder) Implementation() (string, bool) { return "mediacodec", true }

func (d *fakeSurfaceDecoder) SetSurfaceLayer(layerID uint32) bool {
	d.mu.Lock()
	changed := d.layerID != layerID
	d.layerID = layerID
	d.mu.Unlock()
	if changed {
		d.cnt.switches.Add(1)
	}
	return true
}

func (d *fakeSurfaceDecoder) Configure([]byte, int, int) error { return nil }

func (d *fakeSurfaceDecoder) Decode(s media.Sample) ([]*video.Frame, error) {
	d.mu.Lock()
	lid := d.layerID
	if lid != 0 {
		d.nextFID++
		fid := d.nextFID
		d.mu.Unlock()
		f := &video.Frame{
			Width: 32, Height: 16, BitDepth: 8,
			PTS: s.PTS, Duration: s.Duration,
			SurfaceFrame: fid,
		}
		var done atomic.Bool
		f.SetPresenter(func(render bool, _ time.Duration) {
			if done.CompareAndSwap(false, true) {
				if render {
					d.cnt.presents.Add(1)
				} else {
					d.cnt.drops.Add(1)
				}
			}
		})
		f.SetRelease(func() {
			if done.CompareAndSwap(false, true) {
				d.cnt.drops.Add(1)
			}
		})
		return []*video.Frame{f}, nil
	}
	d.mu.Unlock()
	// Software fallback mode: solid YUV frame.
	f := video.NewI420(32, 16)
	for i := range f.Y {
		f.Y[i] = 150
	}
	for i := range f.U {
		f.U[i] = 44
	}
	for i := range f.V {
		f.V[i] = 21
	}
	f.PTS, f.Duration = s.PTS, s.Duration
	return []*video.Frame{f}, nil
}

func (d *fakeSurfaceDecoder) Flush() []*video.Frame { return nil }
func (d *fakeSurfaceDecoder) Close()                {}

func registerFakeSurfaceCodec(t *testing.T) (*fakeSurfaceCounters, func()) {
	t.Helper()
	mediatest.Register()
	orig := video.FactoryOf(mediatest.CodecV)
	cnt := &fakeSurfaceCounters{}
	video.Register(mediatest.CodecV, func() video.Decoder {
		return &fakeSurfaceDecoder{cnt: cnt}
	})
	return cnt, func() {
		if orig != nil {
			video.Register(mediatest.CodecV, orig)
		}
	}
}

func TestHardwareVideoLayerLifecycleAndFallbacks(t *testing.T) {
	cnt, restore := registerFakeSurfaceCodec(t)
	defer restore()

	file := knownColorVideo()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v.fake":
			w.Header().Set("Content-Type", "video/x-fake")
			_, _ = w.Write(file)
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!doctype html>
			<body style="margin:0;background:#ffffff">
				<div style="position:relative;width:200px;height:100px">
					<video id="v" autoplay muted loop src="/v.fake" style="display:block;width:200px;height:100px"></video>
					<div id="ov" style="position:absolute;left:10px;top:10px;width:30px;height:20px;background:#ff0000"></div>
				</div>
				<canvas id="c" width="32" height="16"></canvas>
			</body>`))
		case "/six":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!doctype html><body style="margin:0">
				<video autoplay muted loop src="/v.fake" style="display:inline-block;width:60px;height:30px"></video>
				<video autoplay muted loop src="/v.fake" style="display:inline-block;width:60px;height:30px"></video>
				<video autoplay muted loop src="/v.fake" style="display:inline-block;width:60px;height:30px"></video>
				<video autoplay muted loop src="/v.fake" style="display:inline-block;width:60px;height:30px"></video>
				<video autoplay muted loop src="/v.fake" style="display:inline-block;width:60px;height:30px"></video>
				<video autoplay muted loop src="/v.fake" style="display:inline-block;width:60px;height:30px"></video>
			</body>`))
		case "/blank":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!doctype html><body>nothing</body>`))
		}
	}))
	defer srv.Close()

	var vlMu sync.Mutex
	var gotLayers []VideoLayer
	var lastFrame *image.RGBA
	var frMu sync.Mutex

	prof := profile.OpenInMemory()
	defer prof.Close()
	if err := SetHWVideoMode(prof.Prefs(), HWVideoAll); err != nil {
		t.Fatal(err)
	}

	p := NewPage(Config{
		Width:                  400,
		Height:                 300,
		DPR:                    1,
		Profile:                prof,
		ScriptingEnabled:       true,
		AutoplayWithoutGesture: true,
		OnFrame: func(img *image.RGBA, _ image.Rectangle) {
			cp := image.NewRGBA(img.Rect)
			copy(cp.Pix, img.Pix)
			frMu.Lock()
			lastFrame = cp
			frMu.Unlock()
		},
		OnVideoLayers: func(layers []VideoLayer) {
			vlMu.Lock()
			gotLayers = append([]VideoLayer(nil), layers...)
			vlMu.Unlock()
		},
	})
	defer p.Close()

	getLayers := func() []VideoLayer {
		vlMu.Lock()
		defer vlMu.Unlock()
		return append([]VideoLayer(nil), gotLayers...)
	}
	getPixel := func(x, y int) color.RGBA {
		frMu.Lock()
		defer frMu.Unlock()
		if lastFrame == nil {
			return color.RGBA{1, 2, 3, 4}
		}
		return lastFrame.RGBAAt(x, y)
	}

	p.Navigate(srv.URL + "/page")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ls := getLayers()
		if len(ls) == 1 && ls[0].Visible && cnt.presents.Load() > 0 && getPixel(100, 50) == (color.RGBA{0, 0, 0, 0}) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	ls := getLayers()
	if len(ls) != 1 || !ls[0].Visible || ls[0].ID == 0 {
		t.Fatalf("expected 1 visible hardware video layer, got %+v (presents=%d)", ls, cnt.presents.Load())
	}
	if ls[0].Dst != image.Rect(0, 0, 200, 100) {
		t.Errorf("layer Dst = %v, want (0,0)-(200,100)", ls[0].Dst)
	}
	if px := getPixel(100, 50); px != (color.RGBA{0, 0, 0, 0}) {
		t.Errorf("video hole pixel = %v, want transparent {0,0,0,0}", px)
	}
	if px := getPixel(20, 20); px != (color.RGBA{255, 0, 0, 255}) {
		t.Errorf("overlay pixel above video = %v, want opaque red {255,0,0,255}", px)
	}

	// Pixel readback (canvas drawImage) must switch the element back to software.
	p.Eval(`document.getElementById('c').getContext('2d').drawImage(document.getElementById('v'), 0, 0)`)
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if len(getLayers()) == 0 && getPixel(100, 50).A == 255 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if ls := getLayers(); len(ls) != 0 {
		t.Errorf("after drawImage, video layers = %+v, want empty (software fallback)", ls)
	}
	if px := getPixel(100, 50); px.A != 255 {
		t.Errorf("after drawImage fallback, video pixel alpha = %d, want 255 (opaque software frame)", px.A)
	}

	// Reload /page, then verify CSS opacity < 1 disqualifies back to software.
	p.Navigate(srv.URL + "/page")
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ls := getLayers(); len(ls) == 1 && getPixel(100, 50) == (color.RGBA{0, 0, 0, 0}) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(getLayers()) != 1 {
		t.Fatalf("reload /page did not re-promote hardware layer")
	}
	p.Eval(`document.getElementById('v').style.opacity = '0.5'`)
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if len(getLayers()) == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if ls := getLayers(); len(ls) != 0 {
		t.Errorf("after opacity=0.5, video layers = %+v, want empty", ls)
	}

	// 4-layer cap per tab: 6 eligible videos must yield at most MaxVideoLayers (4).
	p.Navigate(srv.URL + "/six")
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(getLayers()) == MaxVideoLayers {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if ls := getLayers(); len(ls) != MaxVideoLayers {
		t.Errorf("with 6 videos, got %d layers, want cap %d", len(ls), MaxVideoLayers)
	}

	// Navigating away must release all hardware layers.
	p.Navigate(srv.URL + "/blank")
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if len(getLayers()) == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if ls := getLayers(); len(ls) != 0 {
		t.Errorf("after navigation away, got %d layers, want 0", len(ls))
	}
}
