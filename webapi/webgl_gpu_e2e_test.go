//go:build gpue2e && linux

package webapi_test

// Real-GPU end-to-end test of worker WebGL (go test -tags gpue2e -run
// GPUE2E ./webapi): the test binary doubles as the GPU helper.

import (
	"os"
	"testing"
	"time"

	"browser/netload"
	"browser/platform/gpu/client"
	"browser/platform/gpu/helper"
	_ "browser/platform/gpu/helper/glesbackend" // the GPU server for the helper role
	"browser/webapi"
	"browser/webapi/webapitest"
	"browser/webgl"
)

func TestMain(m *testing.M) {
	if helper.IsHelperInvocation() {
		helper.Main()
		return
	}
	code := m.Run()
	client.Shutdown()
	os.Exit(code)
}

// gpuHost allows GPU WebGL (webapi.WebGLGPUPolicy).
type gpuHost struct{ *webapitest.Host }

func (gpuHost) WebGLUseGPU() bool { return true }

func TestGPUE2EWorkerOffscreenCanvas(t *testing.T) {
	if ok, why := client.Available(); !ok {
		t.Skip("GPU helper unavailable: " + why)
	}
	s := newWorkerServer(t, map[string]string{
		"/w.js": js + `
onmessage = e => {
	const oc = e.data === 'own' ? new OffscreenCanvas(16, 16) : e.data;
	const gl = oc.getContext('webgl2');
	gl.clearColor(0, 1, 0, 1);
	gl.clear(gl.COLOR_BUFFER_BIT);
	const px = new Uint8Array(4);
	gl.readPixels(0, 0, 1, 1, gl.RGBA, gl.UNSIGNED_BYTE, px);
	postMessage(px.join());
	gl.clearColor(0, 0, 1, 1);
	gl.clear(gl.COLOR_BUFFER_BIT); // presented at the end of the task
};`,
	})
	before := webgl.ReadGPUCounters()
	e := webapitest.New(t, `<!doctype html><body><canvas id=c width=16 height=16></canvas></body>`,
		webapitest.Options{URL: s.URL + "/page", Loader: netload.NewLoader(),
			WrapHost: func(h *webapitest.Host) webapi.Host { return gpuHost{h} }})
	t.Cleanup(e.W.Close)
	// an OffscreenCanvas of the worker's own
	e.Run(`var log = []; var w = new Worker('/w.js'); w.onmessage = e => log.push(e.data); w.postMessage('own');`)
	if got := waitLog(t, e, 1); got != "0,255,0,255" {
		t.Fatalf("worker readPixels %q", got)
	}
	after := webgl.ReadGPUCounters()
	if after.OnGPU != before.OnGPU+1 {
		t.Fatalf("worker context not on the GPU: %+v -> %+v", before, after)
	}
	// a transferred placeholder canvas
	e.Run(`var xfer = 'ok'; try { var oc = document.getElementById('c').transferControlToOffscreen(); w.postMessage(oc, [oc]); } catch (err) { xfer = err.name; }`)
	if x := e.String("xfer"); x != "ok" {
		t.Fatalf("transferControlToOffscreen/postMessage: %s", x)
	}
	if got := waitLog(t, e, 2); got != "0,255,0,255,0,255,0,255" {
		t.Fatalf("worker readPixels (transferred) %q", got)
	}
	after = webgl.ReadGPUCounters()
	if after.OnGPU != before.OnGPU+2 {
		t.Fatalf("transferred canvas context not on the GPU: %+v -> %+v", before, after)
	}
	c := e.Doc.GetElementByID("c")
	ok := e.Wait(5*time.Second, func() bool {
		img := e.W.CanvasBitmap(c)
		return img != nil && img.Rect.Dx() == 16 && img.Pix[2] == 255 && img.Pix[3] == 255
	})
	if !ok {
		img := e.W.CanvasBitmap(c)
		if img != nil {
			t.Fatalf("placeholder %v", img.Pix[:4])
		}
		t.Fatal("no placeholder frame")
	}
	if after.Lost != before.Lost {
		t.Errorf("GPU losses: %v", after.Details)
	}
}
