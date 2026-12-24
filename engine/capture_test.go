package engine

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/media/codec/video"
	"browser/media/mstream"
	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
	"browser/webapi"
)

// Engine tests for the capture permission model (design b' "Permission
// model"; every row of seat 14's acceptance list).

// fakeCapture installs the synthetic devices for one test.
func fakeCapture(t *testing.T) *headless.CaptureSet {
	t.Helper()
	set, err := platform.UseFakeCapture(headless.CaptureOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { platform.SetCaptureBackend(nil) })
	return set
}

// promptRec records permission requests.
type promptRec struct {
	mu      sync.Mutex
	reqs    []PermissionRequest
	decides []func(PermissionDecision)
	ch      chan struct{}
}

func newPromptRec() *promptRec { return &promptRec{ch: make(chan struct{}, 64)} }

func (r *promptRec) hook(req PermissionRequest, decide func(PermissionDecision)) {
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.decides = append(r.decides, decide)
	r.mu.Unlock()
	r.ch <- struct{}{}
}

func (r *promptRec) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reqs)
}

// next waits for prompt number n (0-based).
func (r *promptRec) next(t *testing.T, n int) (PermissionRequest, func(PermissionDecision)) {
	t.Helper()
	deadline := time.After(testTimeout)
	for {
		r.mu.Lock()
		if len(r.reqs) > n {
			q, d := r.reqs[n], r.decides[n]
			r.mu.Unlock()
			return q, d
		}
		r.mu.Unlock()
		select {
		case <-r.ch:
		case <-deadline:
			t.Fatalf("no prompt %d", n)
		}
	}
}

// stateRec records OnCaptureState calls.
type stateRec struct {
	mu sync.Mutex
	s  []CaptureState
}

func (r *stateRec) add(s CaptureState) { r.mu.Lock(); r.s = append(r.s, s); r.mu.Unlock() }
func (r *stateRec) last() CaptureState {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.s) == 0 {
		return CaptureState{}
	}
	return r.s[len(r.s)-1]
}

type capPage struct {
	*testPage
	pr *promptRec
	st *stateRec
}

func newCapPage(t *testing.T, ui bool, mod ...func(*Config)) *capPage {
	cp := &capPage{pr: newPromptRec(), st: &stateRec{}}
	mods := append([]func(*Config){func(c *Config) {
		c.Profile = profile.OpenInMemory()
		c.OnCaptureState = cp.st.add
		if ui {
			c.OnPermissionRequest = cp.pr.hook
		}
	}}, mod...)
	cp.testPage = newTestPage(t, false, mods...)
	return cp
}

// docAt returns the document at a path of frame element ids ("" = top).
func docAt(d *Doc, path ...string) *docState {
	ds := d.ds
	for _, id := range path {
		if ds == nil {
			return nil
		}
		el := ds.doc.GetElementByID(id)
		if el == nil {
			return nil
		}
		ds = ds.frames[el]
	}
	return ds
}

// gum calls RequestCapture for the document at path.
func (cp *capPage) gum(req webapi.CaptureRequest, path ...string) chan webapi.CaptureResult {
	ch := make(chan webapi.CaptureResult, 1)
	cp.do(func(d *Doc) {
		ds := docAt(d, path...)
		if ds == nil {
			cp.t.Fatalf("no document at %v", path)
		}
		webHost{ds.h}.RequestCapture(req, func(r webapi.CaptureResult) { ch <- r })
	})
	return ch
}

func waitRes(t *testing.T, ch chan webapi.CaptureResult) webapi.CaptureResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(testTimeout):
		t.Fatal("no capture result")
	}
	return webapi.CaptureResult{}
}

func (cp *capPage) waitState(what string, cond func(CaptureState) bool) {
	cp.t.Helper()
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if cond(cp.CaptureState()) && cond(cp.st.last()) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	cp.t.Fatalf("capture state: %s not reached (now %+v, reported %+v)", what, cp.CaptureState(), cp.st.last())
}

func waitOpen(t *testing.T, set *headless.CaptureSet, id string, n int) {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for set.OpenCount(id) != n {
		if time.Now().After(deadline) {
			t.Fatalf("%s open count %d, want %d", id, set.OpenCount(id), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// hdrServer serves path -> (headers, body).
type hdrPage struct {
	hdr  map[string]string
	body string
}

func newHdrServer(t *testing.T, pages map[string]hdrPage) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pg, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		for k, v := range pg.hdr {
			w.Header().Set(k, v)
		}
		io.WriteString(w, pg.body)
	}))
	t.Cleanup(s.Close)
	return s
}

var camReq = webapi.CaptureRequest{Video: true, UserGesture: true}

func TestCaptureNoUIDenies(t *testing.T) {
	set := fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, false)
	cp.load(srv.URL + "/")
	r := waitRes(t, cp.gum(camReq))
	if r.ErrName != "NotAllowedError" || len(r.Tracks) != 0 {
		t.Fatalf("headless request: %+v", r)
	}
	if set.OpenCount(headless.FakeCameraID) != 0 {
		t.Fatal("camera opened without UI")
	}
}

func TestCaptureAllowOpensAndStops(t *testing.T) {
	set := fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x", "/other": "<p>y"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	ch := cp.gum(webapi.CaptureRequest{Video: true, Audio: true})
	req, decide := cp.pr.next(t, 0)
	if !req.Camera || !req.Microphone || req.Display || !req.CanRemember {
		t.Fatalf("request kinds: %+v", req)
	}
	if req.Origin != req.TopOrigin || req.TopOrigin != srv.URL {
		t.Fatalf("origins %q %q, want %q", req.Origin, req.TopOrigin, srv.URL)
	}
	if len(req.Cameras) != 1 || req.Cameras[0].Label == "" || len(req.Microphones) != 1 {
		t.Fatalf("device choices: %+v %+v", req.Cameras, req.Microphones)
	}
	if set.OpenCount(headless.FakeCameraID) != 0 {
		t.Fatal("device opened before the decision")
	}
	decide(PermissionDecision{Allow: true, Camera: req.Cameras[0].Token, Microphone: req.Microphones[0].Token})
	r := waitRes(t, ch)
	if r.ErrName != "" || len(r.Tracks) != 2 {
		t.Fatalf("result: %+v", r)
	}
	waitOpen(t, set, headless.FakeCameraID, 1)
	waitOpen(t, set, headless.FakeMicID, 1)
	cp.waitState("camera+mic", func(s CaptureState) bool { return s.Camera && s.Microphone && s.Origin == srv.URL })
	// the video track ending closes the camera; the indicator follows
	var video *mstream.Track
	for _, tr := range r.Tracks {
		if tr.Kind() == mstream.Video {
			video = tr
		}
	}
	video.Stop()
	waitOpen(t, set, headless.FakeCameraID, 0)
	cp.waitState("mic only", func(s CaptureState) bool { return !s.Camera && s.Microphone })
	// "allow this time" lasts for the document: no second prompt
	r2 := waitRes(t, cp.gum(webapi.CaptureRequest{Video: true}))
	if r2.ErrName != "" || cp.pr.count() != 1 {
		t.Fatalf("second request: %+v, prompts %d", r2, cp.pr.count())
	}
	// StopCapture ends everything, tracks report ended
	cp.StopCapture()
	waitOpen(t, set, headless.FakeCameraID, 0)
	waitOpen(t, set, headless.FakeMicID, 0)
	cp.waitState("none", func(s CaptureState) bool { return !s.Any() })
	for _, tr := range append(r.Tracks, r2.Tracks...) {
		if tr.ReadyState() != mstream.Ended {
			t.Fatal("track still live after StopCapture")
		}
	}
	// a new document of the same origin must ask again
	cp.load(srv.URL + "/other")
	cp.gum(webapi.CaptureRequest{Video: true})
	cp.pr.next(t, 1)
}

func TestCaptureNavigationEndsCapture(t *testing.T) {
	set := fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x", "/b": "<p>b"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	ch := cp.gum(camReq)
	_, decide := cp.pr.next(t, 0)
	decide(PermissionDecision{Allow: true})
	if r := waitRes(t, ch); len(r.Tracks) != 1 {
		t.Fatalf("result %+v", r)
	}
	waitOpen(t, set, headless.FakeCameraID, 1)
	cp.do(func(d *Doc) {
		if got := cp.captureBFBlockers(d.ds); len(got) == 0 {
			t.Error("live capture does not block the back/forward cache")
		}
	})
	cp.load(srv.URL + "/b")
	waitOpen(t, set, headless.FakeCameraID, 0)
	cp.waitState("none after navigation", func(s CaptureState) bool { return !s.Any() })
}

func TestCaptureStoredDecisions(t *testing.T) {
	set := fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	ps := cp.cfg.Profile.Prefs()
	cp.load(srv.URL + "/")
	if err := SetMediaPermission(ps, srv.URL, PermissionCamera, profile.ToggleBlock); err != nil {
		t.Fatal(err)
	}
	if r := waitRes(t, cp.gum(camReq)); r.ErrName != "NotAllowedError" {
		t.Fatalf("blocked: %+v", r)
	}
	if err := SetMediaPermission(ps, srv.URL, PermissionCamera, profile.ToggleAllow); err != nil {
		t.Fatal(err)
	}
	if r := waitRes(t, cp.gum(camReq)); len(r.Tracks) != 1 {
		t.Fatalf("allowed: %+v", r)
	}
	if cp.pr.count() != 0 {
		t.Fatal("stored decisions prompted")
	}
	waitOpen(t, set, headless.FakeCameraID, 1)
	// "Allow always" from the prompt is stored; "Block" with Remember too
	ch := cp.gum(webapi.CaptureRequest{Audio: true, UserGesture: true})
	_, decide := cp.pr.next(t, 0)
	decide(PermissionDecision{Allow: false, Remember: true})
	if r := waitRes(t, ch); r.ErrName != "NotAllowedError" {
		t.Fatalf("block: %+v", r)
	}
	if v := MediaPermission(ps, srv.URL, PermissionMicrophone); v != profile.ToggleBlock {
		t.Fatalf("stored microphone = %q", v)
	}
	sites := MediaPermissionSites(ps)
	if len(sites) != 1 || sites[0].Camera != profile.ToggleAllow || sites[0].Microphone != profile.ToggleBlock {
		t.Fatalf("sites: %+v", sites)
	}
}

func TestCaptureEmbargo(t *testing.T) {
	fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	now := time.Now()
	permNow = func() time.Time { return now }
	t.Cleanup(func() { permNow = time.Now })
	for i := 0; i < embargoDismissals; i++ {
		ch := cp.gum(camReq)
		_, decide := cp.pr.next(t, i)
		decide(PermissionDecision{Dismissed: true})
		if r := waitRes(t, ch); r.ErrName != "NotAllowedError" || r.ErrMessage != "Permission dismissed" {
			t.Fatalf("dismissal %d: %+v", i, r)
		}
		now = now.Add(time.Minute) // stay under the rate limit
	}
	r := waitRes(t, cp.gum(camReq))
	if r.ErrName != "NotAllowedError" || r.ErrMessage != "Permission dismissed" || cp.pr.count() != embargoDismissals {
		t.Fatalf("embargoed request: %+v, prompts %d", r, cp.pr.count())
	}
	cp.do(func(d *Doc) {
		if s := d.ds.permState(featCamera); s != "denied" {
			t.Errorf("embargoed state %q", s)
		}
	})
	// the microphone is not embargoed
	cp.gum(webapi.CaptureRequest{Audio: true, UserGesture: true})
	cp.pr.next(t, embargoDismissals)
	cp.pr.decides[embargoDismissals](PermissionDecision{})
	// seven days later it asks again
	now = now.Add(embargoDuration + time.Hour)
	cp.gum(camReq)
	cp.pr.next(t, embargoDismissals+1)
}

func TestCaptureGestureAfterDenial(t *testing.T) {
	fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	ch := cp.gum(webapi.CaptureRequest{Video: true}) // on load: no gesture needed
	_, decide := cp.pr.next(t, 0)
	decide(PermissionDecision{})
	waitRes(t, ch)
	r := waitRes(t, cp.gum(webapi.CaptureRequest{Video: true}))
	if r.ErrName != "NotAllowedError" || cp.pr.count() != 1 {
		t.Fatalf("re-prompt without gesture: %+v", r)
	}
	cp.gum(camReq)
	cp.pr.next(t, 1)
}

func TestCaptureRateLimit(t *testing.T) {
	fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	for i := 0; i < maxPromptsPerMinute; i++ {
		ch := cp.gum(camReq)
		_, decide := cp.pr.next(t, i)
		decide(PermissionDecision{})
		waitRes(t, ch)
	}
	r := waitRes(t, cp.gum(camReq))
	if r.ErrName != "NotAllowedError" || cp.pr.count() != maxPromptsPerMinute {
		t.Fatalf("over the rate limit: %+v, prompts %d", r, cp.pr.count())
	}
}

func TestCaptureSharedPrompt(t *testing.T) {
	set := fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	a := cp.gum(webapi.CaptureRequest{Video: true, Audio: true})
	cp.pr.next(t, 0)
	b := cp.gum(webapi.CaptureRequest{Video: true})
	cp.idle()
	if cp.pr.count() != 1 {
		t.Fatalf("second request prompted again (%d prompts)", cp.pr.count())
	}
	cp.pr.decides[0](PermissionDecision{Allow: true})
	ra, rb := waitRes(t, a), waitRes(t, b)
	if len(ra.Tracks) != 2 || len(rb.Tracks) != 1 {
		t.Fatalf("shared results: %+v / %+v", ra, rb)
	}
	// both requests share the one open camera (capturesrc share.go)
	waitOpen(t, set, headless.FakeCameraID, 1)
	cp.StopCapture()
	waitOpen(t, set, headless.FakeCameraID, 0)
}

func TestCaptureHiddenTabWaits(t *testing.T) {
	fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	cp.SetVisible(false)
	ch := cp.gum(camReq)
	cp.waitFor("queued prompt", func(d *Doc) bool { return len(cp.capt.queue) == 1 })
	if cp.pr.count() != 0 {
		t.Fatal("hidden tab prompted")
	}
	cp.SetVisible(true)
	_, decide := cp.pr.next(t, 0)
	decide(PermissionDecision{Allow: true})
	if r := waitRes(t, ch); len(r.Tracks) != 1 {
		t.Fatalf("after showing the tab: %+v", r)
	}
	cp.StopCapture()
}

func TestCaptureDocumentGoneBeforeDecision(t *testing.T) {
	set := fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x", "/b": "<p>b"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	ch := cp.gum(camReq)
	req, decide := cp.pr.next(t, 0)
	cp.load(srv.URL + "/b")
	select {
	case <-req.Cancel:
	case <-time.After(testTimeout):
		t.Fatal("prompt not withdrawn when its document went away")
	}
	decide(PermissionDecision{Allow: true, Remember: true})
	cp.idle()
	select {
	case r := <-ch:
		t.Fatalf("result delivered to a gone document: %+v", r)
	default:
	}
	if set.OpenCount(headless.FakeCameraID) != 0 || cp.capt.sessionCount() != 0 {
		t.Fatal("device opened for a gone document")
	}
	if MediaPermission(cp.cfg.Profile.Prefs(), srv.URL, PermissionCamera) != profile.ToggleDefault {
		t.Fatal("decision of a withdrawn prompt stored")
	}
}

func TestCaptureNoDevice(t *testing.T) {
	set := fakeCapture(t)
	set.Unplug(headless.FakeCameraID)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	var mu sync.Mutex
	var notices []CaptureNotice
	cp := newCapPage(t, true, func(c *Config) {
		c.OnCaptureNotice = func(n CaptureNotice) { mu.Lock(); notices = append(notices, n); mu.Unlock() }
	})
	cp.load(srv.URL + "/")
	state := func() (s string) {
		cp.do(func(d *Doc) { s = webHost{d.ds.h}.PermissionState("camera") })
		return
	}
	// Chromium: "prompt" before anything was asked, even with no camera
	if s := state(); s != "prompt" {
		t.Fatalf("state before request %q", s)
	}
	if r := waitRes(t, cp.gum(camReq)); r.ErrName != "NotFoundError" || cp.pr.count() != 0 {
		t.Fatalf("no camera: %+v", r)
	}
	if s := state(); s != "prompt" {
		t.Fatalf("state after NotFoundError %q", s)
	}
	// a retry inside the interval: still NotFoundError, no second notice
	if r := waitRes(t, cp.gum(camReq)); r.ErrName != "NotFoundError" {
		t.Fatalf("retry: %+v", r)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(notices) != 1 || !notices[0].NoCamera || notices[0].NoMicrophone || notices[0].Origin != srv.URL {
		t.Fatalf("notices %+v", notices)
	}
}

func TestCaptureOSDenied(t *testing.T) {
	set := fakeCapture(t)
	set.Deny(platform.VideoInput, true)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	ch := cp.gum(camReq)
	_, decide := cp.pr.next(t, 0)
	decide(PermissionDecision{Allow: true})
	if r := waitRes(t, ch); r.ErrName != "NotAllowedError" || r.ErrMessage != "Permission denied by system" {
		t.Fatalf("OS refusal: %+v", r)
	}
}

func TestCapturePermissionsPolicyFrames(t *testing.T) {
	fakeCapture(t)
	a := newServer(t, map[string]string{"/leaf": "<p>leaf"})
	pagesB := map[string]string{
		"/child": "<p>child",
		"/nest":  `<iframe id=n src="` + a.URL + `/leaf"></iframe>`,
		"/nest2": `<iframe id=n allow="camera" src="` + a.URL + `/leaf"></iframe>`,
	}
	b2 := newServer(t, pagesB)
	top := `<iframe id=f1 src="` + b2.URL + `/child"></iframe>` +
		`<iframe id=f2 allow="camera" src="` + b2.URL + `/child"></iframe>` +
		`<iframe id=f3 allow="camera" src="` + b2.URL + `/nest"></iframe>` +
		`<iframe id=f4 allow="camera; microphone" src="` + b2.URL + `/nest2"></iframe>` +
		`<iframe id=f5 src="/leaf"></iframe>`
	a2 := newServer(t, map[string]string{"/": top, "/leaf": "<p>leaf"})
	cp := newCapPage(t, true)
	cp.load(a2.URL + "/")
	cp.waitFor("frames", func(d *Doc) bool {
		return docAt(d, "f4", "n") != nil && docAt(d, "f3", "n") != nil && docAt(d, "f5") != nil
	})
	// f5 is same origin as the top; the nested leaves are of a third
	// origin (a)
	cp.do(func(d *Doc) {
		check := func(want bool, f permFeature, path ...string) {
			ds := docAt(d, path...)
			if got := ds.featureEnabled(f); got != want {
				t.Errorf("%v %v enabled = %v, want %v (origin %v)", path, f, got, want, ds.org)
			}
		}
		check(true, featCamera)
		check(false, featCamera, "f1")
		check(true, featCamera, "f2")
		check(false, featMicrophone, "f2")
		check(false, featCamera, "f3", "n")
		check(true, featCamera, "f4", "n")
		check(false, featMicrophone, "f4", "n") // not delegated at the second level
		check(true, featCamera, "f5")           // same origin inherits
		check(true, featDisplayCapture, "f5")
		check(false, featDisplayCapture, "f2")
	})
	if r := waitRes(t, cp.gum(camReq, "f1")); r.ErrName != "NotAllowedError" || cp.pr.count() != 0 {
		t.Fatalf("frame without allow: %+v", r)
	}
	cp.gum(camReq, "f2")
	req, decide := cp.pr.next(t, 0)
	if req.TopOrigin != a2.URL || req.Origin != b2.URL {
		t.Fatalf("embedded request origins %q (top %q)", req.Origin, req.TopOrigin)
	}
	decide(PermissionDecision{})
	cp.do(func(d *Doc) {
		if s := (webHost{docAt(d, "f1").h}).PermissionState("camera"); s != "denied" {
			t.Errorf("policy-denied frame state %q", s)
		}
	})
}

func TestCapturePermissionsPolicyHeader(t *testing.T) {
	fakeCapture(t)
	child := newHdrServer(t, map[string]hdrPage{"/c": {body: "<p>c"}})
	pages := map[string]hdrPage{
		"/none": {hdr: map[string]string{"Permissions-Policy": "camera=()"}, body: "<p>x"},
		"/self": {hdr: map[string]string{"Permissions-Policy": "camera=(self)"},
			body: `<iframe id=f allow="camera" src="` + child.URL + `/c"></iframe>`},
		"/deleg": {hdr: map[string]string{"Permissions-Policy": `camera=(self "` + child.URL + `")`},
			body: `<iframe id=f allow="camera" src="` + child.URL + `/c"></iframe>`},
		"/bad": {hdr: map[string]string{"Permissions-Policy": "camera=(self"}, body: "<p>bad"},
	}
	srv := newHdrServer(t, pages)
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/none")
	cp.do(func(d *Doc) {
		if d.ds.featureEnabled(featCamera) || !d.ds.featureEnabled(featMicrophone) {
			t.Error("camera=() not applied to the top-level document")
		}
	})
	if r := waitRes(t, cp.gum(camReq)); r.ErrName != "NotAllowedError" {
		t.Fatalf("header-denied: %+v", r)
	}
	cp.load(srv.URL + "/self")
	cp.waitFor("frame", func(d *Doc) bool { return docAt(d, "f") != nil })
	cp.do(func(d *Doc) {
		if !d.ds.featureEnabled(featCamera) || docAt(d, "f").featureEnabled(featCamera) {
			t.Error("camera=(self) must keep the feature for itself only")
		}
	})
	cp.load(srv.URL + "/deleg")
	cp.waitFor("frame", func(d *Doc) bool { return docAt(d, "f") != nil })
	cp.do(func(d *Doc) {
		if !docAt(d, "f").featureEnabled(featCamera) {
			t.Error("delegation by header + allow failed")
		}
	})
	cp.load(srv.URL + "/bad")
	cp.do(func(d *Doc) {
		if !d.ds.featureEnabled(featCamera) {
			t.Error("an unparsable header must be ignored")
		}
	})
	if !cp.logs.has("Permissions-Policy") && len(cp.logs.get("error")) == 0 {
		t.Log("no console error for the bad header (logs:", cp.logs.get(""), ")")
	}
}

func TestCaptureInsecureAndOpaque(t *testing.T) {
	p := newTestPage(t, false)
	p.do(func(d *Doc) {
		for u, want := range map[string]bool{
			"https://a.example/": true, "http://127.0.0.1:8000/": true, "http://localhost/": true,
			"http://a.example/": false, "data:text/html,x": false,
		} {
			ds := p.newDoc(mustURL(t, u))
			if got := ds.secureContextChain(); got != want {
				t.Errorf("%s secure = %v, want %v", u, got, want)
			}
			ds.destroy()
		}
	})
}

func TestCaptureDeviceIDs(t *testing.T) {
	fakeCapture(t)
	srvA := newServer(t, map[string]string{"/": "<p>a"})
	srvB := newServer(t, map[string]string{"/": "<p>b"})
	prof := profile.OpenInMemory()
	devs := func(cp *capPage) []webapi.DeviceEntry {
		ch := make(chan []webapi.DeviceEntry, 1)
		cp.do(func(d *Doc) { webHost{d.ds.h}.Devices(func(e []webapi.DeviceEntry) { ch <- e }) })
		select {
		case e := <-ch:
			return e
		case <-time.After(testTimeout):
			t.Fatal("no device list")
		}
		return nil
	}
	cp := newCapPage(t, true, func(c *Config) { c.Profile = prof })
	cp.load(srvA.URL + "/")
	before := devs(cp)
	kinds := map[string]int{}
	for _, e := range before {
		kinds[e.Kind]++
		if e.DeviceID != "" || e.Label != "" || e.GroupID != "" {
			t.Fatalf("device details before permission: %+v", e)
		}
	}
	if kinds["videoinput"] != 1 || kinds["audioinput"] != 1 {
		t.Fatalf("pre-permission kinds: %v", kinds)
	}
	ps := prof.Prefs()
	for _, o := range []string{srvA.URL, srvB.URL} {
		_ = SetMediaPermission(ps, o, PermissionCamera, profile.ToggleAllow)
		_ = SetMediaPermission(ps, o, PermissionMicrophone, profile.ToggleAllow)
	}
	camID := func(es []webapi.DeviceEntry) string {
		for _, e := range es {
			if e.Kind == "videoinput" {
				if len(e.DeviceID) != 64 || e.Label == "" {
					t.Fatalf("granted entry: %+v", e)
				}
				return e.DeviceID
			}
		}
		t.Fatal("no camera")
		return ""
	}
	idA := camID(devs(cp))
	cp.load(srvB.URL + "/")
	idB := camID(devs(cp))
	if idA == idB {
		t.Fatal("device ids equal across origins")
	}
	// the deviceId constraint takes the per-origin id
	exact := mstream.Constraints{Basic: mstream.ConstraintSet{"deviceId": {Exact: []string{idA}}}}
	if r := waitRes(t, cp.gum(webapi.CaptureRequest{Video: true, VideoConstraints: exact})); r.ErrName != "OverconstrainedError" || r.Constraint != "deviceId" {
		t.Fatalf("other origin's id accepted: %+v", r)
	}
	ok := mstream.Constraints{Basic: mstream.ConstraintSet{"deviceId": {Exact: []string{idB}}}}
	if r := waitRes(t, cp.gum(webapi.CaptureRequest{Video: true, VideoConstraints: ok})); len(r.Tracks) != 1 {
		t.Fatalf("own id refused: %+v", r)
	}
	cp.StopCapture()
	if err := ResetMediaDeviceIDs(ps); err != nil {
		t.Fatal(err)
	}
	if camID(devs(cp)) == idB {
		t.Fatal("device ids survive a reset")
	}
}

// TestCaptureConstraintSelection: getUserMedia constraints pick the
// camera format (capturesrc), and constraints no device satisfies fail
// with OverconstrainedError naming the constraint.
func TestCaptureConstraintSelection(t *testing.T) {
	fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, false, func(c *Config) { c.OnPermissionRequest = AutoAcceptPermissions })
	cp.load(srv.URL + "/")
	num := func(v float64) *float64 { return &v }
	hd := mstream.Constraints{Basic: mstream.ConstraintSet{"width": {IdealNum: num(1280)}, "height": {IdealNum: num(720)}}}
	r := waitRes(t, cp.gum(webapi.CaptureRequest{Video: true, VideoConstraints: hd}))
	if len(r.Tracks) != 1 {
		t.Fatalf("ideal 1280x720: %+v", r)
	}
	if st := r.Tracks[0].Settings(); st.Width != 1280 || st.Height != 720 || st.DeviceID == "" {
		t.Errorf("ideal 1280x720 got %+v", st)
	}
	cp.StopCapture()
	big := mstream.Constraints{Basic: mstream.ConstraintSet{"width": {Min: num(4000)}}}
	if r := waitRes(t, cp.gum(webapi.CaptureRequest{Video: true, VideoConstraints: big})); r.ErrName != "OverconstrainedError" || r.Constraint != "width" {
		t.Fatalf("min width 4000: %+v", r)
	}
}

func TestCapturePermissionStateAPI(t *testing.T) {
	fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	ps := cp.cfg.Profile.Prefs()
	state := func(n string) (s string) {
		cp.do(func(d *Doc) { s = webHost{d.ds.h}.PermissionState(n) })
		return
	}
	if s := state("camera"); s != "prompt" {
		t.Fatalf("initial %q", s)
	}
	_ = SetMediaPermission(ps, srv.URL, PermissionCamera, profile.ToggleAllow)
	_ = SetMediaPermission(ps, srv.URL, PermissionMicrophone, profile.ToggleBlock)
	if a, b, c := state("camera"), state("microphone"), state("display-capture"); a != "granted" || b != "denied" || c != "prompt" {
		t.Fatalf("states %q %q %q", a, b, c)
	}
}

func TestCaptureProfileStorage(t *testing.T) {
	fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { prof.Close() })
	cp := newCapPage(t, true, func(c *Config) { c.Profile = prof })
	cp.load(srv.URL + "/")
	ch := cp.gum(camReq)
	_, decide := cp.pr.next(t, 0)
	decide(PermissionDecision{Allow: true, Remember: true})
	waitRes(t, ch)
	cp.StopCapture()
	b, _ := os.ReadFile(filepath.Join(dir, "prefs.json"))
	if !strings.Contains(string(b), mediaPermKey) || !strings.Contains(string(b), srv.URL) {
		t.Fatalf("decision not saved: %s", b)
	}
	// a private profile keeps it in memory only
	priv := profile.OpenPrivate(profile.DefaultPrefs(), nil)
	if !priv.InMemory() {
		t.Fatal("private profile on disk")
	}
	if err := SetMediaPermission(priv.Prefs(), srv.URL, PermissionCamera, profile.ToggleAllow); err != nil {
		t.Fatal(err)
	}
	if MediaPermission(priv.Prefs(), srv.URL, PermissionCamera) != profile.ToggleAllow {
		t.Fatal("private decision not kept for the session")
	}
}

func TestPermStoreHostileData(t *testing.T) {
	ps := profile.NewMemoryPrefs(profile.DefaultPrefs())
	raw := `{"origins":{"https://ok.example":{"camera":"allow"},"javascript:alert(1)":{"camera":"allow"},` +
		`"https://ok.example/path":{"camera":"allow"},"https://x.example":{"camera":"maybe"}},` +
		`"embargo":{"https://ok.example camera":{"d":99,"until":1},"bad":{"d":1}},"salt":"short"}`
	if err := ps.SetExtra(mediaPermKey, []byte(raw)); err != nil {
		t.Fatal(err)
	}
	sites := MediaPermissionSites(ps)
	if len(sites) != 1 || sites[0].Origin != "https://ok.example" {
		t.Fatalf("sites from hostile data: %+v", sites)
	}
	if len(deviceSalt(ps)) != 32 {
		t.Fatal("bad salt kept")
	}
	// the store stays bounded
	for i := 0; i < maxPermOrigins+50; i++ {
		_ = SetMediaPermission(ps, fmt.Sprintf("https://s%d.example", i), PermissionCamera, profile.ToggleAllow)
	}
	if n := len(MediaPermissionSites(ps)); n > maxPermOrigins {
		t.Fatalf("%d stored origins", n)
	}
	if len(ps.Extra(mediaPermKey)) > 64<<10 {
		t.Fatal("prefs section over its limit")
	}
}

// frameSink counts frames.
type frameSink struct {
	mu sync.Mutex
	n  int
	w  int
}

func (s *frameSink) OnFrame(f *video.Frame, _ time.Time) {
	s.mu.Lock()
	s.n++
	s.w = f.Width
	s.mu.Unlock()
}

func TestDisplayCaptureThisTab(t *testing.T) {
	fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<title>Tab</title><p style='background:red;height:300px'>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	ch := make(chan webapi.CaptureResult, 1)
	gdm := func() {
		cp.do(func(d *Doc) {
			webHost{d.ds.h}.RequestDisplayCapture(webapi.DisplayRequest{Video: true}, func(r webapi.CaptureResult) { ch <- r })
		})
	}
	gdm()
	if r := waitRes(t, ch); r.ErrName != "InvalidStateError" {
		t.Fatalf("without activation: %+v", r)
	}
	cp.do(func(d *Doc) { d.ds.notifyActivation() })
	gdm()
	req, decide := cp.pr.next(t, 0)
	if !req.Display || req.CanRemember || len(req.Displays) == 0 || req.Displays[0].Kind != "browser" {
		t.Fatalf("display request: %+v", req)
	}
	cp.do(func(d *Doc) {
		if d.ds.hasTransientActivation() {
			t.Error("activation not consumed")
		}
	})
	decide(PermissionDecision{Allow: true, DisplaySource: req.Displays[0].Token})
	r := waitRes(t, ch)
	if len(r.Tracks) != 1 || r.Tracks[0].Kind() != mstream.Video {
		t.Fatalf("tab capture result: %+v", r)
	}
	if !strings.HasPrefix(r.Tracks[0].Label(), "web-contents-media-stream://") {
		t.Errorf("label %q", r.Tracks[0].Label())
	}
	cp.waitState("screen", func(s CaptureState) bool { return s.Screen && s.Surface == "browser" && !s.Camera })
	sink := &frameSink{}
	r.Tracks[0].Source().AddVideoSink(sink, mstream.Wants{})
	cp.do(func(d *Doc) { d.ds.p.dirty = true })
	deadline := time.Now().Add(testTimeout)
	for {
		sink.mu.Lock()
		n, w := sink.n, sink.w
		sink.mu.Unlock()
		if n > 0 {
			if w != 800 {
				t.Errorf("tab frame width %d", w)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no tab frames")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := MediaPermissionSites(cp.cfg.Profile.Prefs()); len(got) != 0 {
		t.Fatalf("display capture remembered: %+v", got)
	}
	cp.StopDisplayCapture()
	cp.waitState("none", func(s CaptureState) bool { return !s.Any() })
	if r.Tracks[0].ReadyState() != mstream.Ended {
		t.Fatal("tab track live after stop")
	}
}

func TestCapturePageCloseStops(t *testing.T) {
	set := fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	ch := cp.gum(webapi.CaptureRequest{Audio: true, Video: true})
	_, decide := cp.pr.next(t, 0)
	decide(PermissionDecision{Allow: true})
	waitRes(t, ch)
	waitOpen(t, set, headless.FakeMicID, 1)
	cp.Close()
	waitOpen(t, set, headless.FakeMicID, 0)
	waitOpen(t, set, headless.FakeCameraID, 0)
	if s := cp.st.last(); s.Any() {
		t.Fatalf("indicator after close: %+v", s)
	}
}

func TestCaptureAutoAccept(t *testing.T) {
	set := fakeCapture(t)
	srv := newServer(t, map[string]string{"/": "<p>x"})
	cp := newCapPage(t, false, func(c *Config) { c.OnPermissionRequest = AutoAcceptPermissions })
	cp.load(srv.URL + "/")
	if r := waitRes(t, cp.gum(webapi.CaptureRequest{Video: true, Audio: true})); len(r.Tracks) != 2 {
		t.Fatalf("auto-accept: %+v", r)
	}
	if MediaPermission(cp.cfg.Profile.Prefs(), srv.URL, PermissionCamera) != profile.ToggleDefault {
		t.Fatal("auto-accept remembered a decision")
	}
	waitOpen(t, set, headless.FakeCameraID, 1)
	cp.StopCapture()
	waitOpen(t, set, headless.FakeCameraID, 0)
}

func TestSanitizeLabelID(t *testing.T) {
	for in, want := range map[string]string{
		"win:window:197184":            "197184",
		"x11:window:0x1a00007":         "0x1a00007",
		"197184":                       "197184",
		"mac:window:42/../x":           "42x",
		"":                             "",
		"win:window:":                  "",
		"a:" + strings.Repeat("9", 64): strings.Repeat("9", 32),
	} {
		if got := sanitizeLabelID(in); got != want {
			t.Errorf("sanitizeLabelID(%q) = %q, want %q", in, got, want)
		}
	}
}
