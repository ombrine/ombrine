package engine

import (
	"testing"
	"time"

	"browser/profile"
	"browser/rtc"
	"browser/rtc/pc"
	"browser/webapi"
)

// TestRTCAllowThisTimeScopedToDocument verifies that an "Allow this time"
// camera/microphone grant relaxes the WebRTC ICE address policy only for
// that document (and its frame tree), not for later documents navigated to
// on the same origin in the same tab, nor after permission revocation.
func TestRTCAllowThisTimeScopedToDocument(t *testing.T) {
	fakeCapture(t)
	SetRTCNet(pc.SystemNet())
	t.Cleanup(func() { SetRTCNet(nil) })

	s := newServer(t, map[string]string{
		"/a": `<!doctype html><body><p>doc A</p></body>`,
		"/b": `<!doctype html><body><p>doc B</p></body>`,
	})
	cp := newCapPage(t, true)
	cp.load(s.URL + "/a")

	getPolicy := func() rtc.Policy {
		var pol rtc.Policy
		cp.do(func(d *Doc) {
			env := webHost{d.ds.h}.RTCEnv()
			if env == nil {
				t.Fatal("RTCEnv returned nil on secure loopback page")
			}
			pol = env.Policy()
		})
		return pol
	}

	// Before any grant: mDNS host obfuscation is on.
	if pol := getPolicy(); !pol.MDNSHost || pol.IPHandling != rtc.DefaultRouteAndPrivate {
		t.Fatalf("before grant: policy = %+v, want MDNSHost=true DefaultRouteAndPrivate", pol)
	}

	// Grant camera with "Allow this time" (Remember: false).
	done := make(chan webapi.CaptureResult, 1)
	cp.do(func(d *Doc) {
		webHost{d.ds.h}.RequestCapture(webapi.CaptureRequest{Video: true, UserGesture: true}, func(res webapi.CaptureResult) {
			done <- res
		})
	})
	_, decide := cp.pr.next(t, 0)
	decide(PermissionDecision{Allow: true, Remember: false})
	select {
	case res := <-done:
		if res.ErrName != "" {
			t.Fatalf("RequestCapture failed: %s: %s", res.ErrName, res.ErrMessage)
		}
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for RequestCapture")
	}

	// While in doc A with the session grant, AllInterfaces is allowed.
	if pol := getPolicy(); pol.MDNSHost || pol.IPHandling != rtc.AllInterfaces {
		t.Fatalf("with Allow-this-time in doc A: policy = %+v, want MDNSHost=false AllInterfaces", pol)
	}

	// Stop the capture and navigate to another document on the same origin.
	cp.StopCapture()
	cp.load(s.URL + "/b")

	// Doc B must not inherit doc A's "Allow this time" grant.
	if pol := getPolicy(); !pol.MDNSHost || pol.IPHandling != rtc.DefaultRouteAndPrivate {
		t.Errorf("after navigating to doc B (same origin): policy = %+v, want MDNSHost=true DefaultRouteAndPrivate", pol)
	}

	// Also verify revoking a session grant on the same document revokes the
	// relaxed ICE address policy immediately.
	done2 := make(chan webapi.CaptureResult, 1)
	cp.do(func(d *Doc) {
		webHost{d.ds.h}.RequestCapture(webapi.CaptureRequest{Video: true, UserGesture: true}, func(res webapi.CaptureResult) {
			done2 <- res
		})
	})
	_, decide2 := cp.pr.next(t, 1)
	decide2(PermissionDecision{Allow: true, Remember: false})
	select {
	case res := <-done2:
		if res.ErrName != "" {
			t.Fatalf("second RequestCapture failed: %s: %s", res.ErrName, res.ErrMessage)
		}
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for second RequestCapture")
	}
	if pol := getPolicy(); pol.MDNSHost || pol.IPHandling != rtc.AllInterfaces {
		t.Fatalf("with Allow-this-time in doc B: policy = %+v, want AllInterfaces", pol)
	}
	var top string
	var ps *profile.PrefStore
	cp.do(func(d *Doc) {
		top = d.ds.topOrigin()
		ps = d.ds.p.prefStore()
	})
	if err := SetMediaPermission(ps, top, PermissionCamera, profile.ToggleBlock); err != nil {
		t.Fatal(err)
	}
	cp.idle()
	if pol := getPolicy(); !pol.MDNSHost || pol.IPHandling != rtc.DefaultRouteAndPrivate {
		t.Errorf("after revoking permission on doc B: policy = %+v, want MDNSHost=true DefaultRouteAndPrivate", pol)
	}
}
