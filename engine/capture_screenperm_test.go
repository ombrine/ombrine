package engine

import (
	"sync"
	"testing"

	"browser/platform"
	"browser/webapi"
)

// permRecorder records the OS permission requests of a capture backend.
type permRecorder struct {
	platform.CaptureBackend
	mu    sync.Mutex
	kinds []platform.DeviceKind
}

func (r *permRecorder) RequestOSCapturePermission(k platform.DeviceKind) error {
	r.mu.Lock()
	r.kinds = append(r.kinds, k)
	r.mu.Unlock()
	return r.CaptureBackend.RequestOSCapturePermission(k)
}

// TestScreenShareNoCameraPermission: sharing a screen must not ask the
// OS for camera access (macOS showed a camera TCC prompt for a screen
// share, dogfood F-5); screen recording has its own permission, checked
// by the backend when the capture opens.
func TestScreenShareNoCameraPermission(t *testing.T) {
	set := fakeCapture(t)
	rec := &permRecorder{CaptureBackend: set}
	platform.SetCaptureBackend(rec)
	srv := newServer(t, map[string]string{"/": "<title>S</title><p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	ch := make(chan webapi.CaptureResult, 1)
	cp.do(func(d *Doc) {
		d.ds.notifyActivation()
		webHost{d.ds.h}.RequestDisplayCapture(webapi.DisplayRequest{Video: true}, func(r webapi.CaptureResult) { ch <- r })
	})
	req, decide := cp.pr.next(t, 0)
	token := ""
	for _, d := range req.Displays {
		if d.Kind == "monitor" {
			token = d.Token
		}
	}
	if token == "" {
		t.Fatalf("no screen offered: %+v", req.Displays)
	}
	decide(PermissionDecision{Allow: true, DisplaySource: token})
	r := waitRes(t, ch)
	if r.ErrName != "" || len(r.Tracks) != 1 {
		t.Fatalf("screen share failed: %+v", r)
	}
	rec.mu.Lock()
	kinds := append([]platform.DeviceKind(nil), rec.kinds...)
	rec.mu.Unlock()
	for _, k := range kinds {
		if k == platform.VideoInput || k == platform.AudioInput {
			t.Fatalf("screen share asked the OS for %v permission", k)
		}
	}
	cp.StopDisplayCapture()
	waitEnded(t, r.Tracks)
}
