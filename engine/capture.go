package engine

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/media/mstream"
	"browser/media/mstream/capturesrc"
	"browser/platform"
	"browser/profile"
	"browser/rtc"
	"browser/webapi"
)

// Media capture for pages: webapi.CaptureHost (navigator.mediaDevices),
// the permission flow of permissions.go, opening devices, and the capture
// registry that drives the indicators (Config.OnCaptureState) and
// Page.StopCapture. Owner: PERM-UI (videoconferencing design, seat 14).
//
// Threading: the CaptureHost methods and the prompt flow run on the page's
// event loop. Device enumeration, OS permission requests and opening run
// on short-lived goroutines and post back. The session registry is shared
// with capture goroutines (a device lost) and the UI (StopCapture), so it
// has its own mutex; OnCaptureState is called from whichever goroutine
// changed the state, serialized, and must not block.
//
// Lifetime: a session ends when every source of it has ended (the device
// is closed). mstream stops a source when its last track ends; the
// registry stops it when its document goes away (navigation, frame
// removal, tab close: captureDocGone), when the page closes, or on
// StopCapture. A document holding a live capture is not put
// in the back/forward cache.

// CaptureSources builds mstream sources for opened devices. WEB-MEDIA
// registers its adapters (constraints, scaling, frame-rate decimation) with
// SetCaptureSources; until then minimal built-in adapters are used.
//
// Contract: Stop closes the device before it returns and runs the OnEnded
// callbacks; a source whose device is lost ends itself. mstream stops a
// local source when its last track (clones included) ends.
type CaptureSources interface {
	Camera(dev platform.DeviceInfo, c mstream.Constraints) (mstream.Source, error)
	Microphone(dev platform.DeviceInfo, c mstream.Constraints) (mstream.Source, error)
	// Display wraps an opened screen, window or tab capture. surface is
	// "monitor", "window" or "browser"; label is the track label.
	Display(vc platform.VideoCapture, label, surface string, c mstream.Constraints) (mstream.Source, error)
}

var captureSources struct {
	mu sync.Mutex
	s  CaptureSources
}

// SetCaptureSources installs the source adapters (nil: the built-in ones).
func SetCaptureSources(s CaptureSources) {
	captureSources.mu.Lock()
	captureSources.s = s
	captureSources.mu.Unlock()
}

func currentCaptureSources() CaptureSources {
	captureSources.mu.Lock()
	defer captureSources.mu.Unlock()
	if captureSources.s != nil {
		return captureSources.s
	}
	return builtinSources{}
}

// pageCapture is a page's capture and permission state.
type pageCapture struct {
	// loop goroutine
	docs   map[*docState]*docPerm
	prompt *permPrompt   // the prompt being decided
	queue  []*permPrompt // waiting for the prompt or for the tab to be shown
	nextID uint64
	watch  *devWatch

	mu       sync.Mutex // sessions, state, closed
	sessions []*captureSession
	state    CaptureState
	closed   bool
	// grantDocs: top-level documents with an active "Allow this time" camera
	// or microphone grant (network policy, rtc.go); budget: the page level
	// of the WebRTC resource budget (rtc.go)
	grantDocs map[*docState]bool
	budget    *rtc.Budget
	notifyMu  sync.Mutex // serializes OnCaptureState calls
	// lastNotice: when OnCaptureNotice last fired (loop goroutine), so a
	// page retrying getUserMedia cannot flood the browser UI
	lastNotice time.Time
	// permSubs: PermissionStatus watchers (loop goroutine,
	// capturestate.go)
	permSubs map[uint64]permSub
	nextSub  uint64
	// blocked: kinds a block refused for blockedTop (under mu;
	// capturestate.go)
	blocked    [numPermFeatures]bool
	blockedTop string
	// tabAudio: the page's output taps for tab audio capture
	// (tabaudio.go)
	tabAudio tabAudioHub
}

// capReq is one getUserMedia or getDisplayMedia call.
type capReq struct {
	ds         *docState
	kinds      [numPermFeatures]bool
	creq       webapi.CaptureRequest
	dreq       webapi.DisplayRequest
	gesture    bool
	devs       []platform.DeviceInfo
	done       func(webapi.CaptureResult)
	finished   bool
	displayAud bool
}

func (r *capReq) display() bool { return r.kinds[featDisplayCapture] }

// permPrompt is one prompt (shown, or waiting) and the requests sharing it.
type permPrompt struct {
	ds      *docState
	kinds   [numPermFeatures]bool
	req     PermissionRequest
	cancel  chan struct{}
	shown   bool
	over    bool
	waiters []*capReq
	tokens  map[string]string // token -> backend device id
	disp    map[string]dispTarget
}

// dispTarget is a display source chosen by token.
type dispTarget struct {
	tab   bool
	sys   bool // the OS picker
	id    string
	kind  string // "monitor", "window"
	title string
}

// captureSession is the set of sources one request opened.
type captureSession struct {
	ds                  *docState // identity only off the loop
	top                 string
	camera, mic, screen bool
	surface             string
	sources             []mstream.Source
	tracks              []*mstream.Track
	kinds               []permFeature // per source
	ended               []bool        // per source
	stopping            bool
}

// ---------------------------------------------------------------------------
// webapi.CaptureHost

// CaptureAvailable reports whether navigator.mediaDevices may be exposed
// to this document: the WebRTC pref is on, the document is a secure
// context with a non-opaque origin (webapi checks it before installing the
// interface; requested in webapi/TODO.md).
func (h webHost) CaptureAvailable() bool {
	ds := h.ds
	if ds == nil || ds.org.IsOpaque() || !ds.secureContextChain() || ds.ipage != nil || ds.viewSource {
		return false
	}
	return ds.p.rtcPrefs().Enabled
}

// RequestCapture implements getUserMedia's permission flow and opens the
// devices; done runs as a task of the document.
func (h webHost) RequestCapture(req webapi.CaptureRequest, done func(res webapi.CaptureResult)) {
	ds := h.ds
	r := &capReq{ds: ds, creq: req, done: done, gesture: req.UserGesture || ds.hasTransientActivation()}
	r.kinds[featCamera], r.kinds[featMicrophone] = req.Video, req.Audio
	ds.p.capt.start(r)
}

// RequestDisplayCapture implements getDisplayMedia: it needs transient
// activation, which it consumes; the choice is never remembered.
func (h webHost) RequestDisplayCapture(req webapi.DisplayRequest, done func(res webapi.CaptureResult)) {
	ds := h.ds
	r := &capReq{ds: ds, dreq: req, done: done, displayAud: req.Audio}
	r.kinds[featDisplayCapture] = true
	if !ds.consumeActivation() {
		r.finish(webapi.CaptureResult{ErrName: "InvalidStateError", ErrMessage: "getDisplayMedia() requires transient activation (user gesture)."})
		return
	}
	r.gesture = true
	ds.p.capt.start(r)
}

// PermissionState answers navigator.permissions.query for camera,
// microphone and display-capture.
func (h webHost) PermissionState(name string) string {
	f, ok := permFeatureByName(name)
	if !ok {
		return "denied"
	}
	return h.ds.permState(f)
}

// Devices lists the capture devices and audio outputs for the document:
// before permission one entry per kind with empty id and label; after,
// labels and per-origin ids.
func (h webHost) Devices(done func(devs []webapi.DeviceEntry)) {
	ds := h.ds
	p := ds.p
	camOK := ds.permState(featCamera) == "granted" || p.capt.liveKind(ds, featCamera)
	micOK := ds.permState(featMicrophone) == "granted" || p.capt.liveKind(ds, featMicrophone)
	if _, ok := ds.captureGate(featCamera); !ok {
		camOK = false
	}
	if _, ok := ds.captureGate(featMicrophone); !ok {
		micOK = false
	}
	top := ds.topOrigin()
	ps := p.prefStore()
	go func() {
		devs := enumerateDevices()
		salt := deviceSalt(ps)
		out := hashDevices(devs, salt, top, camOK, micOK)
		ds.post("media", func() { done(out) })
	}()
}

// WatchDevices calls fn when the device list changes and the document
// may learn it: while its page is visible, or while it holds a live
// capture; otherwise the change is reported when the page is shown.
func (h webHost) WatchDevices(fn func()) (cancel func()) {
	ds := h.ds
	return ds.p.capt.addDeviceWatcher(ds, fn)
}

// ---------------------------------------------------------------------------
// Device ids

// hashDevices maps backend devices to what a page sees.
func hashDevices(devs []platform.DeviceInfo, salt []byte, top string, camOK, micOK bool) []webapi.DeviceEntry {
	var out []webapi.DeviceEntry
	seen := map[string]bool{}
	for _, d := range devs {
		kind := pageDeviceKind(d.Kind)
		if kind == "" {
			continue
		}
		ok := camOK
		if d.Kind != platform.VideoInput {
			ok = micOK
		}
		if !ok {
			if !seen[kind] {
				seen[kind] = true
				out = append(out, webapi.DeviceEntry{Kind: kind})
			}
			continue
		}
		e := webapi.DeviceEntry{Kind: kind, Label: d.Label, DeviceID: deviceHash(salt, top, d.ID), GroupID: deviceHash(salt, top, groupOf(d))}
		out = append(out, e)
		if len(out) >= 256 {
			break
		}
	}
	return out
}

func pageDeviceKind(k platform.DeviceKind) string {
	switch k {
	case platform.VideoInput:
		return "videoinput"
	case platform.AudioInput:
		return "audioinput"
	case platform.AudioOutput:
		return "audiooutput"
	}
	return ""
}

// deviceHash is HMAC-SHA256(salt, top-level origin, backend id) in hex
// (64 characters, like Chromium's device ids). Group ids use the same
// function on the backend group id.
func deviceHash(salt []byte, top, id string) string {
	m := hmac.New(sha256.New, salt)
	m.Write([]byte(top))
	m.Write([]byte{0})
	m.Write([]byte(id))
	return hex.EncodeToString(m.Sum(nil))
}

// groupOf is the backend group id of d (its own id prefixed when the
// backend reports none, so that it never equals a device id).
func groupOf(d platform.DeviceInfo) string {
	if d.GroupID != "" {
		return d.GroupID
	}
	return "group:" + d.ID
}

// PageDeviceID implements webapi.CaptureIDHost: the id the document sees
// for a backend device or group id (track settings and capabilities).
func (h webHost) PageDeviceID(backendID string) string {
	if backendID == "" {
		return ""
	}
	ds := h.ds
	return deviceHash(deviceSalt(ds.p.prefStore()), ds.topOrigin(), backendID)
}

// enumerateTimeout bounds how long a page waits for the backend's device
// list: enumerateDevices() and getUserMedia always settle, even when the
// OS service hangs (PulseAudio, PipeWire, a wedged V4L2 driver).
var enumerateTimeout = 3 * time.Second

// enumState is the single enumeration in flight and the last result.
var enumState struct {
	mu      sync.Mutex
	running chan struct{} // closed when the running enumeration ends
	last    []platform.DeviceInfo
	have    bool
}

// enumerateDevices lists the backend's devices, waiting at most
// enumerateTimeout; after that the last list (none: empty) stands in.
// One enumeration runs at a time, so a hanging backend does not pile up
// goroutines.
func enumerateDevices() []platform.DeviceInfo {
	enumState.mu.Lock()
	ch := enumState.running
	if ch == nil {
		ch = make(chan struct{})
		enumState.running = ch
		go func() {
			devs := enumerateDevicesNow()
			enumState.mu.Lock()
			enumState.last, enumState.have = devs, true
			enumState.running = nil
			enumState.mu.Unlock()
			close(ch)
		}()
	}
	enumState.mu.Unlock()
	t := time.NewTimer(enumerateTimeout)
	defer t.Stop()
	select {
	case <-ch:
	case <-t.C:
	}
	enumState.mu.Lock()
	defer enumState.mu.Unlock()
	return enumState.last
}

// enumerateDevicesNow lists the backend's devices, bounded, never
// panicking.
func enumerateDevicesNow() (devs []platform.DeviceInfo) {
	defer func() {
		if recover() != nil {
			devs = nil
		}
	}()
	d, err := platform.Devices()
	if err != nil {
		return nil
	}
	if len(d) > 256 {
		d = d[:256]
	}
	return d
}

// ---------------------------------------------------------------------------
// The flow

// finish delivers r's result once, as a task of its document (dropped if
// the document is gone; opened tracks are then stopped).
func (r *capReq) finish(res webapi.CaptureResult) {
	if r.finished {
		return
	}
	r.finished = true
	ds := r.ds
	if !ds.post("media", func() {
		if !ds.current() {
			stopTracks(res.Tracks)
			return
		}
		r.done(res)
	}) {
		stopTracks(res.Tracks)
	}
}

func (r *capReq) deny(msg string) {
	r.finish(webapi.CaptureResult{ErrName: "NotAllowedError", ErrMessage: msg})
}

func stopTracks(ts []*mstream.Track) {
	for _, t := range ts {
		t.Stop()
	}
}

// start runs the checks that need no device list, then enumerates.
func (c *pageCapture) start(r *capReq) {
	if !r.kinds[featCamera] && !r.kinds[featMicrophone] && !r.kinds[featDisplayCapture] {
		r.finish(webapi.CaptureResult{ErrName: "TypeError", ErrMessage: "At least one of audio and video must be requested"})
		return
	}
	for f := permFeature(0); f < numPermFeatures; f++ {
		if !r.kinds[f] {
			continue
		}
		if msg, ok := r.ds.captureGate(f); !ok {
			r.deny(msg)
			return
		}
	}
	if r.ds.topOrigin() == "" {
		r.deny("Permission denied")
		return
	}
	if r.display() {
		c.afterDevices(r)
		return
	}
	ds := r.ds
	go func() {
		devs := enumerateDevices()
		ds.p.post("media", func() {
			r.devs = devs
			c.afterDevices(r)
		})
	}()
}

// captureNoticeInterval bounds OnCaptureNotice calls per page.
const captureNoticeInterval = 10 * time.Second

// notice tells the UI that ds's request found no device (rate-limited).
func (c *pageCapture) notice(ds *docState, n CaptureNotice) {
	fn := ds.p.cfg.OnCaptureNotice
	now := permNow()
	if fn == nil || (!c.lastNotice.IsZero() && now.Sub(c.lastNotice) < captureNoticeInterval) {
		return
	}
	c.lastNotice = now
	n.Origin = ds.topOrigin()
	fn(n)
}

// afterDevices decides between stored decisions and a prompt.
func (c *pageCapture) afterDevices(r *capReq) {
	ds := r.ds
	if !ds.current() {
		return
	}
	if !r.display() {
		var n CaptureNotice
		for _, f := range []permFeature{featCamera, featMicrophone} {
			if r.kinds[f] && !hasDeviceKind(r.devs, featDeviceKind(f)) {
				n.NoCamera = n.NoCamera || f == featCamera
				n.NoMicrophone = n.NoMicrophone || f == featMicrophone
			}
		}
		if n.NoCamera || n.NoMicrophone {
			// Chromium: NotFoundError at once, no prompt; the permission
			// state stays "prompt". The browser UI says why.
			c.notice(ds, n)
			r.finish(webapi.CaptureResult{ErrName: "NotFoundError", ErrMessage: "Requested device not found"})
			return
		}
	}
	ps, top := ds.p.prefStore(), ds.topOrigin()
	var ask [numPermFeatures]bool
	need := false
	for _, f := range []permFeature{featCamera, featMicrophone} {
		if !r.kinds[f] {
			continue
		}
		switch MediaPermission(ps, top, f.String()) {
		case profile.ToggleBlock:
			var k [numPermFeatures]bool
			k[f] = true
			c.noteBlocked(ds.p, ds, k)
			r.deny("Permission denied")
			return
		case profile.ToggleAllow:
			continue
		}
		if c.sessionGranted(ds, f) {
			continue
		}
		ask[f], need = true, true
	}
	if r.display() {
		ask[featDisplayCapture], need = true, true
	}
	if !need {
		c.open(r, PermissionDecision{Allow: true}, nil)
		return
	}
	for _, f := range []permFeature{featCamera, featMicrophone} {
		if ask[f] && embargoed(ps, top, f.String()) {
			r.deny("Permission dismissed")
			return
		}
	}
	dp := c.docPerm(ds)
	if dp.needGesture && !r.gesture {
		r.deny("Permission denied")
		return
	}
	if ds.p.cfg.OnPermissionRequest == nil && !ds.p.fakeMediaUI() {
		r.deny("Permission denied") // no UI: never approval
		return
	}
	// share the pending prompt when it asks at least as much
	if pp := c.prompt; pp != nil && !pp.over && pp.ds == ds && covers(pp.kinds, ask) {
		pp.waiters = append(pp.waiters, r)
		return
	}
	for _, pp := range c.queue {
		if pp.ds == ds && covers(pp.kinds, ask) {
			pp.waiters = append(pp.waiters, r)
			return
		}
	}
	if len(c.queue) >= maxQueuedPrompts {
		r.deny("Permission denied")
		return
	}
	pp := &permPrompt{ds: ds, kinds: ask, cancel: make(chan struct{}), waiters: []*capReq{r}}
	c.queue = append(c.queue, pp)
	c.pump(ds.p)
}

func covers(have, want [numPermFeatures]bool) bool {
	for i := range have {
		if want[i] && !have[i] {
			return false
		}
	}
	return true
}

func featDeviceKind(f permFeature) platform.DeviceKind {
	if f == featCamera {
		return platform.VideoInput
	}
	return platform.AudioInput
}

func hasDeviceKind(devs []platform.DeviceInfo, k platform.DeviceKind) bool {
	for _, d := range devs {
		if d.Kind == k {
			return true
		}
	}
	return false
}

// pump shows the next queued prompt when none is shown and the tab is
// visible.
func (c *pageCapture) pump(p *Page) {
	for c.prompt == nil && len(c.queue) > 0 && !p.hidden {
		pp := c.queue[0]
		c.queue[0] = nil // the array outlives the slice head; pp pins its document
		c.queue = c.queue[1:]
		if !pp.ds.current() {
			pp.withdraw()
			continue
		}
		c.show(p, pp)
	}
}

// show builds the request for pp and calls the UI.
func (c *pageCapture) show(p *Page, pp *permPrompt) {
	ds := pp.ds
	dp := c.docPerm(ds)
	if dp.rateLimited(permNow()) {
		for _, w := range pp.waiters {
			w.deny("Permission denied")
		}
		pp.withdraw()
		return
	}
	c.prompt = pp
	c.nextID++
	pp.tokens = map[string]string{}
	req := PermissionRequest{
		ID:          c.nextID,
		Origin:      ds.org.Serialize(),
		TopOrigin:   ds.topOrigin(),
		Camera:      pp.kinds[featCamera],
		Microphone:  pp.kinds[featMicrophone],
		Display:     pp.kinds[featDisplayCapture],
		CanRemember: !pp.kinds[featDisplayCapture],
		Cancel:      pp.cancel,
	}
	w0 := pp.waiters[0]
	for _, d := range w0.devs {
		switch {
		case d.Kind == platform.VideoInput && req.Camera:
			t := newToken()
			pp.tokens[t] = d.ID
			req.Cameras = append(req.Cameras, DeviceChoice{Token: t, Label: d.Label, Default: d.Default})
		case d.Kind == platform.AudioInput && req.Microphone:
			t := newToken()
			pp.tokens[t] = d.ID
			req.Microphones = append(req.Microphones, DeviceChoice{Token: t, Label: d.Label, Default: d.Default})
		}
	}
	if req.Display {
		req.DisplayAudio = w0.displayAud
		c.displayChoices(p, pp, w0, &req)
		return // displayChoices calls present
	}
	c.present(p, pp, req)
}

// present hands req to the UI.
func (c *pageCapture) present(p *Page, pp *permPrompt, req PermissionRequest) {
	if pp.over {
		return
	}
	pp.req = req
	pp.shown = true
	var once sync.Once
	decide := func(d PermissionDecision) {
		once.Do(func() {
			p.post("permission", func() { c.decided(p, pp, d) })
		})
	}
	h := p.cfg.OnPermissionRequest
	if p.fakeMediaUI() {
		h = AutoAcceptPermissions
	}
	if h == nil {
		c.decided(p, pp, PermissionDecision{})
		return
	}
	p.safely("permission prompt", func() { h(req, decide) })
}

// fakeMediaUI is Chromium's --use-fake-ui-for-media-stream (command-line
// switch of test harnesses): capture prompts are answered by
// AutoAcceptPermissions (default devices, first screen, never
// remembered). It applies only to pages of temporary profiles (in
// memory, or none), never to a user's profile on disk.
var fakeMediaUI atomic.Bool

// SetFakeMediaUI makes capture prompts of temporary profiles accept
// themselves (AutoAcceptPermissions).
func SetFakeMediaUI(on bool) { fakeMediaUI.Store(on) }

func (p *Page) fakeMediaUI() bool {
	return fakeMediaUI.Load() && (p.cfg.Profile == nil || p.cfg.Profile.InMemory())
}

// decided applies the user's decision.
func (c *pageCapture) decided(p *Page, pp *permPrompt, d PermissionDecision) {
	if pp.over {
		return
	}
	pp.over = true
	if c.prompt == pp {
		c.prompt = nil
	}
	ds := pp.ds
	ps, top := p.prefStore(), ds.topOrigin()
	dp := c.docPerm(ds)
	switch {
	case d.Allow:
		sessionGranted := false
		for _, f := range []permFeature{featCamera, featMicrophone} {
			if !pp.kinds[f] {
				continue
			}
			clearDismissals(ps, top, f.String())
			if d.Remember {
				_ = SetMediaPermission(ps, top, f.String(), profile.ToggleAllow)
			} else {
				dp.granted[f] = true
				sessionGranted = true
			}
		}
		if sessionGranted {
			trackPermPage(p) // ensure permission revocation reaches this page
			c.syncGrantDocs()
		}
		for _, w := range pp.waiters {
			c.open(w, d, pp)
		}
		c.permNotify(p)
	case d.Dismissed:
		dp.needGesture = true
		for _, f := range []permFeature{featCamera, featMicrophone} {
			if pp.kinds[f] {
				recordDismissal(ps, top, f.String())
			}
		}
		for _, w := range pp.waiters {
			w.deny("Permission dismissed")
		}
		c.permNotify(p)
	default:
		dp.needGesture = true
		for _, f := range []permFeature{featCamera, featMicrophone} {
			if !pp.kinds[f] {
				continue
			}
			clearDismissals(ps, top, f.String())
			if d.Remember {
				_ = SetMediaPermission(ps, top, f.String(), profile.ToggleBlock)
			}
		}
		for _, w := range pp.waiters {
			w.deny("Permission denied")
		}
		if !pp.kinds[featDisplayCapture] {
			c.noteBlocked(p, ds, pp.kinds)
		}
		c.permNotify(p)
	}
	close(pp.cancel)
	c.pump(p)
}

// withdraw ends a prompt without a decision (its document went away or it
// was refused before showing).
func (pp *permPrompt) withdraw() {
	if pp.over {
		return
	}
	pp.over = true
	close(pp.cancel)
}

// ---------------------------------------------------------------------------
// Opening

// open opens the devices of r after permission (pp nil: stored grants).
func (c *pageCapture) open(r *capReq, d PermissionDecision, pp *permPrompt) {
	ds := r.ds
	if !ds.current() {
		return
	}
	if r.display() {
		c.openDisplay(r, d, pp)
		return
	}
	var camDev, micDev *platform.DeviceInfo
	if r.kinds[featCamera] {
		dev, err := pickDevice(r.devs, platform.VideoInput, r.creq.VideoConstraints, tokenID(pp, d.Camera), ds)
		if err != nil {
			r.finish(*err)
			return
		}
		camDev = dev
	}
	if r.kinds[featMicrophone] {
		dev, err := pickDevice(r.devs, platform.AudioInput, r.creq.AudioConstraints, tokenID(pp, d.Microphone), ds)
		if err != nil {
			r.finish(*err)
			return
		}
		micDev = dev
	}
	p := ds.p
	top := ds.topOrigin()
	cc, ac := r.creq.VideoConstraints, r.creq.AudioConstraints
	go func() {
		srcs, res := openDevices(camDev, micDev, cc, ac)
		if !p.post("media", func() {
			c.opened(r, top, srcs, res, camDev != nil, micDev != nil, false, "")
		}) {
			stopSources(srcs)
		}
	}()
}

func tokenID(pp *permPrompt, tok string) string {
	if pp == nil || tok == "" {
		return ""
	}
	return pp.tokens[tok]
}

// pickDevice chooses the device of kind: the prompt's choice, else the
// best device for the constraints (capturesrc.SelectSettings over the
// devices as the page sees them: per-origin deviceId and groupId hashes,
// the default device first so it wins ties).
func pickDevice(devs []platform.DeviceInfo, kind platform.DeviceKind, c mstream.Constraints, chosen string, ds *docState) (*platform.DeviceInfo, *webapi.CaptureResult) {
	var cands []platform.DeviceInfo
	for _, d := range devs {
		if d.Kind == kind {
			cands = append(cands, d)
		}
	}
	if len(cands) == 0 {
		return nil, &webapi.CaptureResult{ErrName: "NotFoundError", ErrMessage: "Requested device not found"}
	}
	if chosen != "" {
		for i := range cands {
			if cands[i].ID == chosen {
				return &cands[i], nil
			}
		}
	}
	for i := range cands {
		if cands[i].Default {
			d := cands[i]
			copy(cands[1:i+1], cands[:i])
			cands[0] = d
			break
		}
	}
	salt := deviceSalt(ds.p.prefStore())
	top := ds.topOrigin()
	page := make([]platform.DeviceInfo, len(cands))
	byID := make(map[string]int, len(cands))
	for i, d := range cands {
		d.ID, d.GroupID = deviceHash(salt, top, d.ID), deviceHash(salt, top, groupOf(d))
		page[i] = d
		byID[d.ID] = i
	}
	mk := mstream.Video
	if kind == platform.AudioInput {
		mk = mstream.Audio
	}
	id, _, oe := capturesrc.SelectSettings(page, mk, c)
	if oe != nil {
		return nil, &webapi.CaptureResult{ErrName: "OverconstrainedError", ErrMessage: oe.Message, Constraint: oe.Constraint}
	}
	if i, ok := byID[id]; ok {
		return &cands[i], nil
	}
	return &cands[0], nil
}

// openDevices asks the OS for permission and opens the devices (capture
// goroutine).
func openDevices(cam, mic *platform.DeviceInfo, cc, ac mstream.Constraints) (srcs []mstream.Source, res *webapi.CaptureResult) {
	defer func() {
		if v := recover(); v != nil {
			stopSources(srcs)
			srcs, res = nil, &webapi.CaptureResult{ErrName: "NotReadableError", ErrMessage: "Could not start source"}
		}
	}()
	fs := currentCaptureSources()
	if cam != nil {
		if err := platform.RequestOSCapturePermission(platform.VideoInput); err != nil {
			return nil, osDenied("camera")
		}
		s, err := fs.Camera(*cam, cc)
		if err != nil {
			return nil, openErr(err, "video")
		}
		srcs = append(srcs, s)
	}
	if mic != nil {
		if err := platform.RequestOSCapturePermission(platform.AudioInput); err != nil {
			stopSources(srcs)
			return nil, osDenied("microphone")
		}
		s, err := fs.Microphone(*mic, ac)
		if err != nil {
			stopSources(srcs)
			return nil, openErr(err, "audio")
		}
		srcs = append(srcs, s)
	}
	return srcs, nil
}

func osDenied(what string) *webapi.CaptureResult {
	return &webapi.CaptureResult{ErrName: "NotAllowedError", ErrMessage: "Permission denied by system"}
}

// openErr maps a capture error to the DOMException Chromium reports.
func openErr(err error, kind string) *webapi.CaptureResult {
	var oc *mstream.OverconstrainedError
	switch {
	case errors.As(err, &oc):
		return &webapi.CaptureResult{ErrName: "OverconstrainedError", ErrMessage: oc.Message, Constraint: oc.Constraint}
	case errors.Is(err, platform.ErrCaptureDenied):
		return &webapi.CaptureResult{ErrName: "NotAllowedError", ErrMessage: "Permission denied by system"}
	case errors.Is(err, platform.ErrDeviceNotFound):
		return &webapi.CaptureResult{ErrName: "NotFoundError", ErrMessage: "Requested device not found"}
	}
	return &webapi.CaptureResult{ErrName: "NotReadableError", ErrMessage: "Could not start " + kind + " source"}
}

func stopSources(srcs []mstream.Source) {
	for _, s := range srcs {
		if s != nil {
			safeStop(s)
		}
	}
}

func safeStop(s mstream.Source) {
	defer func() { _ = recover() }()
	s.Stop()
}

// opened registers the opened sources as a session and delivers tracks
// (loop goroutine).
func (c *pageCapture) opened(r *capReq, top string, srcs []mstream.Source, res *webapi.CaptureResult, cam, mic, screen bool, surface string) {
	if res != nil {
		r.finish(*res)
		return
	}
	if !r.ds.current() || r.finished {
		stopSources(srcs)
		return
	}
	s := &captureSession{ds: r.ds, top: top, camera: cam, mic: mic, screen: screen, surface: surface,
		sources: srcs, ended: make([]bool, len(srcs))}
	for _, src := range srcs {
		k := featCamera
		switch {
		case screen:
			k = featDisplayCapture
		case src.Kind() == mstream.Audio:
			k = featMicrophone
		}
		s.kinds = append(s.kinds, k)
	}
	for _, src := range srcs {
		s.tracks = append(s.tracks, mstream.NewTrack(src))
	}
	if !c.register(r.ds.p, s) {
		stopSources(srcs)
		r.finish(webapi.CaptureResult{ErrName: "AbortError", ErrMessage: "The page is closing"})
		return
	}
	r.finish(webapi.CaptureResult{Tracks: append([]*mstream.Track(nil), s.tracks...)})
}

// ---------------------------------------------------------------------------
// Session registry

// register adds s and hooks its sources' and tracks' ends.
func (c *pageCapture) register(p *Page, s *captureSession) bool {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return false
	}
	c.sessions = append(c.sessions, s)
	c.mu.Unlock()
	trackPermPage(p) // revocation reaches the page (capturestate.go)
	for i, src := range s.sources {
		i := i
		src.OnEnded(func() { c.sourceEnded(p, s, i) })
	}
	c.notify(p)
	return true
}

// sourceEnded marks source i of s ended (idempotent); the session ends
// with its last source.
func (c *pageCapture) sourceEnded(p *Page, s *captureSession, i int) {
	c.mu.Lock()
	if i < 0 || i >= len(s.ended) || s.ended[i] {
		c.mu.Unlock()
		return
	}
	s.ended[i] = true
	t := s.tracks[i]
	all := true
	for _, e := range s.ended {
		all = all && e
	}
	if all {
		for j, x := range c.sessions {
			if x == s {
				c.sessions = slices.Delete(c.sessions, j, j+1) // zeroes the tail: s pins its document
				break
			}
		}
	}
	c.mu.Unlock()
	t.Stop() // the track ends with its source ("ended", no way to refuse)
	c.notify(p)
}

// stopSessions stops the sessions matching keep==false.
func (c *pageCapture) stopSessions(p *Page, match func(s *captureSession) bool) {
	c.mu.Lock()
	var stop []*captureSession
	for _, s := range c.sessions {
		if match(s) && !s.stopping {
			s.stopping = true
			stop = append(stop, s)
		}
	}
	c.mu.Unlock()
	for _, s := range stop {
		for i, src := range s.sources {
			safeStop(src)
			c.sourceEnded(p, s, i)
		}
	}
}

// computeState derives the indicator state (c.mu held).
func (c *pageCapture) computeStateLocked() CaptureState {
	var st CaptureState
	for _, s := range c.sessions {
		for i, e := range s.ended {
			if e {
				continue
			}
			switch s.kinds[i] {
			case featCamera:
				st.Camera = true
			case featMicrophone:
				st.Microphone = true
			case featDisplayCapture:
				st.Screen = true
				if st.Surface == "" {
					st.Surface = s.surface
				}
			}
			if st.Origin == "" {
				st.Origin = s.top
			}
		}
	}
	st.CameraBlocked, st.MicrophoneBlocked = c.blocked[featCamera], c.blocked[featMicrophone]
	if st.CameraBlocked || st.MicrophoneBlocked {
		st.BlockedOrigin = c.blockedTop
	}
	return st
}

// notify recomputes the state and reports a change to the UI.
func (c *pageCapture) notify(p *Page) {
	c.notifyMu.Lock()
	defer c.notifyMu.Unlock()
	c.mu.Lock()
	st := c.computeStateLocked()
	changed := st != c.state
	c.state = st
	c.mu.Unlock()
	if changed && p.cfg.OnCaptureState != nil {
		func() {
			defer func() { _ = recover() }()
			p.cfg.OnCaptureState(st)
		}()
	}
}

// liveKind reports whether ds holds a live capture of f (loop goroutine).
func (c *pageCapture) liveKind(ds *docState, f permFeature) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.sessions {
		if s.ds != ds {
			continue
		}
		for i, e := range s.ended {
			if !e && s.kinds[i] == f {
				return true
			}
		}
	}
	return false
}

// docLive reports whether ds or one of its frames holds a live capture.
func (c *pageCapture) docLive(ds *docState) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.sessions {
		for d := s.ds; d != nil; d = d.parent {
			if d == ds {
				return true
			}
		}
	}
	return false
}

// CaptureState returns what the page captures now (goroutine-safe).
func (p *Page) CaptureState() CaptureState {
	p.capt.mu.Lock()
	defer p.capt.mu.Unlock()
	return p.capt.state
}

// StopCapture ends every capture track of the page (the indicator's stop
// control): the devices are closed and the page's tracks fire "ended".
// Goroutine-safe.
func (p *Page) StopCapture() {
	p.capt.stopSessions(p, func(*captureSession) bool { return true })
}

// StopDisplayCapture ends the page's screen, window and tab captures
// only (the "Stop sharing" control).
func (p *Page) StopDisplayCapture() {
	p.capt.stopSessions(p, func(s *captureSession) bool { return s.screen })
}

// ---------------------------------------------------------------------------
// Lifecycle hooks (called from doc.go, page.go, bfcache.go)

// captureDocGone ends everything of ds: its captures, prompts and queued
// requests (doc.go destroy).
func (p *Page) captureDocGone(ds *docState) {
	c := &p.capt
	c.stopSessions(p, func(s *captureSession) bool { return s.ds == ds })
	if pp := c.prompt; pp != nil && pp.ds == ds {
		c.prompt = nil
		pp.withdraw()
	}
	q := c.queue[:0]
	for _, pp := range c.queue {
		if pp.ds == ds {
			pp.withdraw()
			continue
		}
		q = append(q, pp)
	}
	clear(c.queue[len(q):]) // withdrawn prompts pin their documents
	c.queue = q
	granted := false
	if dp := c.docs[ds]; dp != nil {
		granted = dp.granted[featCamera] || dp.granted[featMicrophone]
	}
	delete(c.docs, ds)
	if granted || ds.parent == nil {
		c.syncGrantDocs()
	}
	c.dropPermSubs(ds)
	if granted {
		c.permNotify(p) // the grant went away with its document
	}
	if ds.parent == nil {
		c.clearBlocked(p) // a new top-level document
	}
	if w := c.watch; w != nil {
		w.dropDoc(ds)
		if len(w.subs) == 0 {
			// the platform's watcher holds the page: without this a page
			// that used navigator.mediaDevices was never freed (a closing
			// page cannot post the subscription's own cancel)
			w.cancel()
			c.watch = nil
		}
	}
	c.pump(p)
}

// captureVisible is called when the page is shown or hidden
// (page.go SetVisible): queued prompts and device changes wait for it.
func (p *Page) captureVisible(visible bool) {
	if !visible {
		return
	}
	p.capt.pump(p)
	if w := p.capt.watch; w != nil {
		w.flush(p)
	}
}

// captureClose stops every capture when the page closes (page.go Close;
// goroutine-safe, after the loop ended).
func (p *Page) captureClose() {
	c := &p.capt
	c.mu.Lock()
	c.closed = true
	c.grantDocs = nil
	c.mu.Unlock()
	untrackPermPage(p)
	p.StopCapture()
	if w := c.watch; w != nil { // (the loop has exited)
		w.cancel()
		c.watch = nil
	}
}

// captureBFBlockers reports why ds cannot enter the back/forward cache
// (bfcache.go bfBlockers).
func (p *Page) captureBFBlockers(ds *docState) []string {
	c := &p.capt
	if c.docLive(ds) {
		return []string{"media-device-access"}
	}
	if pp := c.prompt; pp != nil && !pp.over && pp.ds == ds {
		return []string{"masked"} // a pending permission prompt
	}
	for _, pp := range c.queue {
		if pp.ds == ds {
			return []string{"masked"}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Device change notifications

type devWatch struct {
	cancel  func()
	subs    map[uint64]devSub
	next    uint64
	pending bool
}

type devSub struct {
	ds *docState
	fn func()
}

// addDeviceWatcher registers fn for ds (loop goroutine).
func (c *pageCapture) addDeviceWatcher(ds *docState, fn func()) func() {
	p := ds.p
	if c.watch == nil {
		w := &devWatch{subs: map[uint64]devSub{}}
		c.watch = w
		w.cancel = platform.WatchDevices(func() {
			p.post("media", func() { w.changed(p) })
		})
	}
	w := c.watch
	if len(w.subs) >= 64 {
		return func() {}
	}
	w.next++
	id := w.next
	w.subs[id] = devSub{ds: ds, fn: fn}
	return func() {
		p.post("media", func() {
			delete(w.subs, id)
			if len(w.subs) == 0 && c.watch == w {
				w.cancel()
				c.watch = nil
			}
		})
	}
}

func (w *devWatch) changed(p *Page) {
	if p.hidden {
		w.pending = true
	}
	for _, s := range w.subs {
		if !s.ds.current() {
			continue
		}
		if p.hidden && !p.capt.docLive(s.ds) {
			continue
		}
		fn := s.fn
		p.safely("devicechange", fn)
	}
}

func (w *devWatch) flush(p *Page) {
	if !w.pending {
		return
	}
	w.pending = false
	for _, s := range w.subs {
		if s.ds.current() && !p.capt.docLive(s.ds) {
			fn := s.fn
			p.safely("devicechange", fn)
		}
	}
}

func (w *devWatch) dropDoc(ds *docState) {
	for id, s := range w.subs {
		if s.ds == ds {
			delete(w.subs, id)
		}
	}
}

// ---------------------------------------------------------------------------
// Display capture

// displayChoices fills the picker's sources: this tab first (unless the
// page excluded it), then the OS sources; OS enumeration runs off the
// loop.
func (c *pageCapture) displayChoices(p *Page, pp *permPrompt, r *capReq, req *PermissionRequest) {
	pp.disp = map[string]dispTarget{}
	if r.dreq.SelfBrowserSurface != "exclude" {
		t := newToken()
		pp.disp[t] = dispTarget{tab: true, title: p.title}
		thumb := p.tabThumbnail(image.Pt(320, 200))
		req.Displays = append(req.Displays, DisplayChoice{Token: t, Kind: "browser", Title: p.title,
			Thumbnail: func(max image.Point) *image.RGBA { return thumb }})
	}
	base := *req
	go func() {
		srcs, sys, sc := osDisplaySources()
		p.post("permission", func() {
			if pp.over {
				return
			}
			out := base
			out.Displays = append([]DisplayChoice(nil), base.Displays...)
			for _, s := range srcs {
				t := newToken()
				kind := s.Kind.String()
				pp.disp[t] = dispTarget{id: s.ID, kind: kind, title: s.Title}
				id := s.ID
				out.Displays = append(out.Displays, DisplayChoice{Token: t, Kind: kind, Title: s.Title,
					Thumbnail: func(max image.Point) *image.RGBA {
						if sc == nil {
							return nil
						}
						defer func() { _ = recover() }()
						m, err := sc.Thumbnail(id, max)
						if err != nil {
							return nil
						}
						return m
					}})
			}
			if sys {
				out.SystemPicker = true
				pp.disp[SystemPickerToken] = dispTarget{sys: true, kind: "monitor"}
			}
			if len(out.Displays) == 0 && !out.SystemPicker {
				for _, w := range pp.waiters {
					w.finish(webapi.CaptureResult{ErrName: "NotFoundError", ErrMessage: "Requested device not found"})
				}
				pp.over = true
				if c.prompt == pp {
					c.prompt = nil
				}
				close(pp.cancel)
				c.pump(p)
				return
			}
			c.present(p, pp, out)
		})
	}()
}

// osDisplaySources lists the OS screens and windows (bounded).
func osDisplaySources() (srcs []platform.DisplaySource, sys bool, sc platform.ScreenCapturer) {
	defer func() {
		if recover() != nil {
			srcs, sys, sc = nil, false, nil
		}
	}()
	sc, err := platform.ScreenCapture(nil)
	if err != nil || sc == nil {
		return nil, false, nil
	}
	if sc.SystemPicker() {
		return nil, true, sc
	}
	srcs, err = sc.Sources()
	if err != nil {
		return nil, false, sc
	}
	if len(srcs) > 64 {
		srcs = srcs[:64]
	}
	for i := range srcs {
		srcs[i].Title = clipTitle(srcs[i].Title)
	}
	return srcs, false, sc
}

func clipTitle(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	return s
}

// openDisplay opens the chosen display source.
func (c *pageCapture) openDisplay(r *capReq, d PermissionDecision, pp *permPrompt) {
	ds := r.ds
	p := ds.p
	var tgt dispTarget
	ok := false
	if pp != nil {
		tgt, ok = pp.disp[d.DisplaySource]
	}
	if !ok {
		r.deny("Permission denied")
		return
	}
	top := ds.topOrigin()
	vc := r.dreq.VideoConstraints
	if tgt.tab {
		src := newTabCaptureSource(p, vc)
		srcs := []mstream.Source{src}
		if r.displayAud && d.ShareAudio {
			// "Share tab audio": what the page plays (tabaudio.go),
			// audio first as getTracks() orders it
			srcs = []mstream.Source{newTabAudioSource(p, src.label), src}
		}
		c.opened(r, top, srcs, nil, false, false, true, "browser")
		return
	}
	go func() {
		var srcs []mstream.Source
		res := func() (res *webapi.CaptureResult) {
			defer func() {
				if recover() != nil {
					res = &webapi.CaptureResult{ErrName: "NotReadableError", ErrMessage: "Could not start video source"}
				}
			}()
			// No camera permission here: screen recording has its own OS
			// permission, which the backend checks when the capture opens
			// (macOS: CGRequestScreenCaptureAccess; ErrCaptureDenied maps to
			// NotAllowedError in openErr). Asking for VideoInput showed a
			// camera prompt for a screen share (dogfood F-5).
			sc, err := platform.ScreenCapture(nil)
			if err != nil {
				return openErr(err, "video")
			}
			id := tgt.id
			if tgt.sys {
				id = ""
			}
			cap, err := sc.Open(id, 30, true)
			if err != nil {
				return openErr(err, "video")
			}
			label := "screen:0:0"
			if tgt.kind == "window" {
				label = fmt.Sprintf("window:%s:0", sanitizeLabelID(tgt.id))
			}
			s, err := currentCaptureSources().Display(cap, label, tgt.kind, vc)
			if err != nil {
				_ = cap.Close()
				return openErr(err, "video")
			}
			srcs = append(srcs, s)
			return nil
		}()
		surface := tgt.kind
		if !p.post("media", func() {
			c.opened(r, top, srcs, res, false, false, true, surface)
		}) {
			stopSources(srcs)
		}
	}()
}

// sanitizeLabelID returns the label id of a platform source id: the part
// after its last colon ("win:window:197184" -> "197184"), letters and
// digits only, at most 32 bytes. Like Chromium the label is the
// DesktopMediaID string ("window:197184:0"), never the window title, which
// would tell the page what other applications show.
func sanitizeLabelID(s string) string {
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		s = s[i+1:]
	}
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < 32; i++ {
		if c := s[i]; c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// sessionsFor is used by tests: the live sessions of ds.
func (c *pageCapture) sessionCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sessions)
}
