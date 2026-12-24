package engine

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"browser/internal/origin"
	"browser/netload"
	"browser/profile"
)

// Permission model for camera, microphone and display capture
// (videoconferencing design, section b' "Permission model"; owner:
// PERM-UI, seat 14). The broker runs on the page's event loop:
//
//  1. Requester binding: a request is evaluated for the calling document
//     at call time (fully active, non-opaque origin, secure context
//     including every ancestor, Permissions Policy: permpolicy.go). The
//     result is delivered only if the document is still current.
//  2. Whose permission: the top-level origin's. Decisions are stored per
//     top-level origin (camera, microphone: ask/allow/block) in the
//     profile's "mediaPermissions" prefs section; private profiles keep
//     prefs in memory, so nothing is written. "Allow this time" grants the
//     calling document until it goes away. Display capture is never
//     remembered.
//  3. Prompt: the UI draws it (Config.OnPermissionRequest); a nil hook
//     denies (missing UI is never approval). Pages of a hidden tab do not
//     prompt: the request waits until the tab is shown, and is dropped if
//     the document goes away first.
//  4. Abuse limits: one prompt per page at a time (a request that asks
//     no more than the pending prompt shares its result; others wait, at
//     most maxQueuedPrompts); three dismissals for one origin and kind
//     start a 7-day embargo (requests are denied without UI); at most
//     maxPromptsPerMinute prompts per document per minute; after a denial
//     or dismissal a document needs a user gesture to prompt again.
//     Display capture needs (and consumes) transient activation.
//  5. Revocation: Page.StopCapture ends every capture track of the page;
//     the capture registry (capture.go) drives Config.OnCaptureState.

// Permission names (PermissionName of the Permissions API).
const (
	PermissionCamera         = "camera"
	PermissionMicrophone     = "microphone"
	PermissionDisplayCapture = "display-capture"
)

// DeviceChoice is one device offered in the prompt's picker.
type DeviceChoice struct {
	Token   string // opaque, valid for this request only
	Label   string // from the OS (untrusted text: draw it as text only)
	Default bool   // the system default of its kind
}

// DisplayChoice is one source of the screen picker.
type DisplayChoice struct {
	Token string
	// Kind is "browser" (this tab), "monitor" or "window".
	Kind  string
	Title string // untrusted text (window titles)
	// Thumbnail returns a preview no larger than max, nil if none; it may
	// block (OS capture) and must not be called on the UI goroutine.
	Thumbnail func(max image.Point) *image.RGBA
}

// PermissionRequest asks the UI for a capture decision. It is shown for
// the page's tab only while that tab is selected.
type PermissionRequest struct {
	ID uint64
	// Origin is the requesting document's origin, TopOrigin the top-level
	// document's (serialized; the prompt names TopOrigin and, when they
	// differ, says that Origin asks).
	Origin, TopOrigin           string
	Camera, Microphone, Display bool
	Cameras, Microphones        []DeviceChoice
	// Displays are the picker's sources for a display request, the
	// current tab first. SystemPicker: the OS picks the screen or window
	// (portal, ScreenCaptureKit picker): offer it as one more choice
	// whose token is SystemPickerToken.
	Displays     []DisplayChoice
	SystemPicker bool
	// DisplayAudio: the page asked for audio with display capture.
	DisplayAudio bool
	// CanRemember: "Allow always" and a remembered "Block" may be
	// offered (camera and microphone requests).
	CanRemember bool
	// StorageAccess: Origin asks for its unpartitioned cookies while
	// TopOrigin is the top-level site (document.requestStorageAccess,
	// storageaccess.go). The prompt offers Allow and Block, both
	// remembered for 30 days; no device fields are set.
	StorageAccess bool
	// ClipboardRead: Origin asks to read the clipboard
	// (navigator.clipboard.readText, clipboard_perm.go). The prompt
	// offers Allow and Block, both remembered; no device fields are set.
	ClipboardRead bool
	// Notifications: Origin asks to show notifications
	// (Notification.requestPermission, notifications.go). The prompt
	// offers Allow and Block, both remembered; no device fields are set.
	Notifications bool
	// Cancel is closed when the request is withdrawn (the document went
	// away, the page closed): the UI drops the prompt; decide is then a
	// no-op.
	Cancel <-chan struct{}
}

// SystemPickerToken selects the OS picker in PermissionDecision.DisplaySource.
const SystemPickerToken = "system-picker"

// PermissionDecision is the user's answer. Dismissed: the prompt was
// closed without a choice (Escape, close button); it counts toward the
// embargo. Allow with Remember stores "allow" for the top-level origin,
// a refusal with Remember stores "block". Camera, Microphone and
// DisplaySource are tokens of the request ("" = the default device).
type PermissionDecision struct {
	Allow, Remember, Dismissed bool
	Camera, Microphone         string
	DisplaySource              string
	ShareAudio                 bool
}

// CaptureState is what the indicators show for a page: which devices are
// open (a device counts until it is really closed).
type CaptureState struct {
	Camera, Microphone, Screen bool
	// Surface is "browser", "monitor" or "window" while Screen.
	Surface string
	// Origin is the top-level origin of the capturing document.
	Origin string
	// CameraBlocked, MicrophoneBlocked: a request of this page was
	// refused by a block (stored, or chosen in the prompt) for
	// BlockedOrigin, the top-level origin, until the top-level document
	// changes or the block is lifted: the address bar offers to undo it
	// (Chromium's blocked-camera icon).
	CameraBlocked, MicrophoneBlocked bool
	BlockedOrigin                    string
}

// CaptureNotice is a capture failure the user can act on, for a hint in
// the browser UI (Config.OnCaptureNotice): getUserMedia asked for a camera
// or microphone and none is connected.
type CaptureNotice struct {
	NoCamera, NoMicrophone bool
	// Origin is the top-level origin of the requesting document.
	Origin string
}

// Any reports whether anything is captured.
func (s CaptureState) Any() bool { return s.Camera || s.Microphone || s.Screen }

// Abuse limits (design b' 4, Chromium's PermissionDecisionAutoBlocker).
const (
	embargoDismissals   = 3
	embargoDuration     = 7 * 24 * time.Hour
	maxPromptsPerMinute = 5
	maxQueuedPrompts    = 8
	maxPermOrigins      = 400 // stored decisions (prefs section is at most 64 KiB)
	maxEmbargoEntries   = 200
	mediaPermKey        = "mediaPermissions"
)

// permNow is the clock of the permission store and limits (tests).
var permNow = time.Now

// ---------------------------------------------------------------------------
// Stored decisions

type permRecord struct {
	Camera     profile.Toggle `json:"camera,omitempty"`
	Microphone profile.Toggle `json:"microphone,omitempty"`
	At         int64          `json:"at,omitempty"` // last change (Unix seconds), for eviction
}

type embargoRecord struct {
	Dismissals int   `json:"d,omitempty"`
	Until      int64 `json:"until,omitempty"` // Unix seconds; 0: not embargoed
	At         int64 `json:"at,omitempty"`
}

type permData struct {
	Origins map[string]permRecord    `json:"origins,omitempty"`
	Embargo map[string]embargoRecord `json:"embargo,omitempty"`
	// Salt keys the per-origin device ids (base64, 32 random bytes); a
	// new one makes every device id change (ResetMediaDeviceIDs).
	Salt string `json:"salt,omitempty"`
}

var permStore struct {
	mu sync.Mutex
	// mem holds the data of pages without a profile (process lifetime).
	mem permData
}

// canonPermOrigin returns the serialized http(s) origin of s ("" if s is
// not one).
func canonPermOrigin(s string) string {
	if s == "" || len(s) > 2048 {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	o := origin.FromURL(u)
	if o.IsOpaque() {
		return ""
	}
	return o.Serialize()
}

func validToggle(t profile.Toggle) profile.Toggle {
	if t == profile.ToggleAllow || t == profile.ToggleBlock {
		return t
	}
	return profile.ToggleDefault
}

// loadPermDataLocked reads the store of ps (nil: the process memory store),
// dropping invalid entries.
func loadPermDataLocked(ps *profile.PrefStore) permData {
	var d permData
	if ps == nil {
		d = permStore.mem
	} else if raw := ps.Extra(mediaPermKey); len(raw) > 0 {
		_ = json.Unmarshal(raw, &d)
	}
	out := permData{Salt: d.Salt}
	if b, err := base64.StdEncoding.DecodeString(d.Salt); err != nil || len(b) != 32 {
		out.Salt = ""
	}
	for k, v := range d.Origins {
		k2 := canonPermOrigin(k)
		if k2 == "" || k2 != k || len(out.Origins) >= maxPermOrigins {
			continue
		}
		v.Camera, v.Microphone = validToggle(v.Camera), validToggle(v.Microphone)
		if v.Camera == "" && v.Microphone == "" {
			continue
		}
		if out.Origins == nil {
			out.Origins = map[string]permRecord{}
		}
		out.Origins[k] = v
	}
	for k, v := range d.Embargo {
		o, kind, ok := strings.Cut(k, " ")
		if !ok || canonPermOrigin(o) != o || (kind != PermissionCamera && kind != PermissionMicrophone) ||
			len(out.Embargo) >= maxEmbargoEntries || v.Dismissals < 0 {
			continue
		}
		v.Dismissals = min(v.Dismissals, embargoDismissals)
		if out.Embargo == nil {
			out.Embargo = map[string]embargoRecord{}
		}
		out.Embargo[k] = v
	}
	return out
}

func savePermDataLocked(ps *profile.PrefStore, d permData) error {
	// bound: evict the oldest entries
	evict := func(n int, keys []string, at func(string) int64, del func(string)) {
		if len(keys) <= n {
			return
		}
		sort.Slice(keys, func(i, j int) bool {
			if a, b := at(keys[i]), at(keys[j]); a != b {
				return a < b
			}
			return keys[i] < keys[j]
		})
		for _, k := range keys[:len(keys)-n] {
			del(k)
		}
	}
	var ok, ek []string
	for k := range d.Origins {
		ok = append(ok, k)
	}
	for k := range d.Embargo {
		ek = append(ek, k)
	}
	evict(maxPermOrigins, ok, func(k string) int64 { return d.Origins[k].At }, func(k string) { delete(d.Origins, k) })
	evict(maxEmbargoEntries, ek, func(k string) int64 { return d.Embargo[k].At }, func(k string) { delete(d.Embargo, k) })
	if ps == nil {
		permStore.mem = d
		return nil
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return ps.SetExtra(mediaPermKey, raw)
}

// updatePermData applies fn to the store of ps and saves it.
func updatePermData(ps *profile.PrefStore, fn func(d *permData)) error {
	permStore.mu.Lock()
	defer permStore.mu.Unlock()
	d := loadPermDataLocked(ps)
	fn(&d)
	return savePermDataLocked(ps, d)
}

func readPermData(ps *profile.PrefStore) permData {
	permStore.mu.Lock()
	defer permStore.mu.Unlock()
	return loadPermDataLocked(ps)
}

// MediaPermission returns the stored decision of a top-level origin
// (serialized) for "camera" or "microphone": allow, block, or the
// default (ask). ps nil: the in-memory store of pages without a profile.
func MediaPermission(ps *profile.PrefStore, topOrigin, kind string) profile.Toggle {
	o := canonPermOrigin(topOrigin)
	if o == "" {
		return profile.ToggleDefault
	}
	r := readPermData(ps).Origins[o]
	switch kind {
	case PermissionCamera:
		return r.Camera
	case PermissionMicrophone:
		return r.Microphone
	}
	return profile.ToggleDefault
}

// SetMediaPermission stores a decision ("" = ask again). Setting a value
// lifts an embargo of the origin and kind.
func SetMediaPermission(ps *profile.PrefStore, topOrigin, kind string, v profile.Toggle) error {
	o := canonPermOrigin(topOrigin)
	if o == "" {
		return errors.New("engine: invalid origin")
	}
	if kind != PermissionCamera && kind != PermissionMicrophone {
		return errors.New("engine: invalid permission")
	}
	v = validToggle(v)
	changed := false
	defer func() {
		if changed {
			f, _ := permFeatureByName(kind)
			var kinds [numPermFeatures]bool
			kinds[f] = true
			mediaPermChanged(ps, o, kinds, v != profile.ToggleAllow)
		}
	}()
	return updatePermData(ps, func(d *permData) {
		r := d.Origins[o]
		if kind == PermissionCamera {
			changed = r.Camera != v
			r.Camera = v
		} else {
			changed = r.Microphone != v
			r.Microphone = v
		}
		if _, ok := d.Embargo[o+" "+kind]; ok {
			changed = true
		}
		r.At = permNow().Unix()
		if r.Camera == "" && r.Microphone == "" {
			delete(d.Origins, o)
		} else {
			if d.Origins == nil {
				d.Origins = map[string]permRecord{}
			}
			d.Origins[o] = r
		}
		delete(d.Embargo, o+" "+kind)
	})
}

// MediaSiteSetting is one origin's stored media permissions.
type MediaSiteSetting struct {
	Origin             string
	Camera, Microphone profile.Toggle
	// Embargoed lists the kinds denied without asking until EmbargoUntil
	// (three dismissed prompts).
	Embargoed    []string
	EmbargoUntil time.Time
}

// MediaPermissionSites lists the origins with stored decisions or an
// active embargo, sorted by origin.
func MediaPermissionSites(ps *profile.PrefStore) []MediaSiteSetting {
	d := readPermData(ps)
	m := map[string]*MediaSiteSetting{}
	get := func(o string) *MediaSiteSetting {
		if s := m[o]; s != nil {
			return s
		}
		s := &MediaSiteSetting{Origin: o}
		m[o] = s
		return s
	}
	for o, r := range d.Origins {
		s := get(o)
		s.Camera, s.Microphone = r.Camera, r.Microphone
	}
	now := permNow().Unix()
	for k, e := range d.Embargo {
		if e.Until <= now {
			continue
		}
		o, kind, _ := strings.Cut(k, " ")
		s := get(o)
		s.Embargoed = append(s.Embargoed, kind)
		if u := time.Unix(e.Until, 0); u.After(s.EmbargoUntil) {
			s.EmbargoUntil = u
		}
	}
	out := make([]MediaSiteSetting, 0, len(m))
	for _, s := range m {
		sort.Strings(s.Embargoed)
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Origin < out[j].Origin })
	return out
}

// ClearMediaPermissions forgets every stored decision and embargo of
// topOrigin ("" = of every origin).
func ClearMediaPermissions(ps *profile.PrefStore, topOrigin string) error {
	o := canonPermOrigin(topOrigin)
	if topOrigin != "" && o == "" {
		return errors.New("engine: invalid origin")
	}
	var revoke map[string][numPermFeatures]bool
	defer func() {
		for top, kinds := range revoke {
			mediaPermChanged(ps, top, kinds, true)
		}
	}()
	return updatePermData(ps, func(d *permData) {
		revoke = map[string][numPermFeatures]bool{}
		note := func(top string, r permRecord) {
			k := revoke[top]
			k[featCamera] = k[featCamera] || r.Camera != ""
			k[featMicrophone] = k[featMicrophone] || r.Microphone != ""
			revoke[top] = k
		}
		for top, r := range d.Origins {
			if o == "" || top == o {
				note(top, r)
			}
		}
		for k := range d.Embargo {
			if top, kind, _ := strings.Cut(k, " "); o == "" || top == o {
				r := permRecord{}
				if kind == PermissionCamera {
					r.Camera = profile.ToggleBlock
				} else {
					r.Microphone = profile.ToggleBlock
				}
				note(top, r)
			}
		}
		if o == "" {
			d.Origins, d.Embargo = nil, nil
			return
		}
		delete(d.Origins, o)
		delete(d.Embargo, o+" "+PermissionCamera)
		delete(d.Embargo, o+" "+PermissionMicrophone)
	})
}

// ResetMediaDeviceIDs draws a new device-id salt: every origin sees new
// device and group ids (call it when cookies and site data are cleared).
func ResetMediaDeviceIDs(ps *profile.PrefStore) error {
	return updatePermData(ps, func(d *permData) { d.Salt = newSalt() })
}

func newSalt() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return base64.StdEncoding.EncodeToString(b[:])
}

// deviceSalt returns the salt of ps, creating it on first use.
func deviceSalt(ps *profile.PrefStore) []byte {
	permStore.mu.Lock()
	defer permStore.mu.Unlock()
	d := loadPermDataLocked(ps)
	if d.Salt == "" {
		d.Salt = newSalt()
		_ = savePermDataLocked(ps, d)
	}
	b, _ := base64.StdEncoding.DecodeString(d.Salt)
	return b
}

// embargoed reports whether kind is embargoed for topOrigin now.
func embargoed(ps *profile.PrefStore, topOrigin, kind string) bool {
	e, ok := readPermData(ps).Embargo[topOrigin+" "+kind]
	return ok && e.Until > permNow().Unix()
}

// recordDismissal counts a dismissed prompt; the third starts the
// embargo.
func recordDismissal(ps *profile.PrefStore, topOrigin, kind string) {
	if canonPermOrigin(topOrigin) != topOrigin {
		return
	}
	_ = updatePermData(ps, func(d *permData) {
		k := topOrigin + " " + kind
		e := d.Embargo[k]
		now := permNow()
		if e.Until != 0 && e.Until <= now.Unix() {
			e = embargoRecord{} // an expired embargo starts over
		}
		e.Dismissals++
		e.At = now.Unix()
		if e.Dismissals >= embargoDismissals {
			e.Dismissals = embargoDismissals
			e.Until = now.Add(embargoDuration).Unix()
		}
		if d.Embargo == nil {
			d.Embargo = map[string]embargoRecord{}
		}
		d.Embargo[k] = e
	})
}

// clearDismissals forgets the dismissal count after a decision.
func clearDismissals(ps *profile.PrefStore, topOrigin, kind string) {
	if _, ok := readPermData(ps).Embargo[topOrigin+" "+kind]; !ok {
		return
	}
	_ = updatePermData(ps, func(d *permData) { delete(d.Embargo, topOrigin+" "+kind) })
}

// ---------------------------------------------------------------------------
// Per-document state and checks

// docPerm is a document's permission state (loop goroutine).
type docPerm struct {
	header      *permPolicy           // Permissions-Policy header (permpolicy.go)
	granted     [numPermFeatures]bool // "Allow this time" grants of this document
	needGesture bool                  // denied or dismissed: prompting needs a user gesture
	prompts     []time.Time           // prompt times within the last minute
}

// docPerm returns ds's state, creating it.
func (c *pageCapture) docPerm(ds *docState) *docPerm {
	if c.docs == nil {
		c.docs = map[*docState]*docPerm{}
	}
	dp := c.docs[ds]
	if dp == nil {
		dp = &docPerm{}
		c.docs[ds] = dp
	}
	return dp
}

// prefStore is the store of the page's permission decisions and device-id
// salt (nil without a profile): a container tab's own
// (profile.Profile.PermissionPrefs), else the profile's prefs.
func (p *Page) prefStore() *profile.PrefStore {
	if p.cfg.Profile == nil {
		return nil
	}
	return p.cfg.Profile.PermissionPrefs()
}

// topOrigin is the serialized origin of ds's top-level document ("" if
// opaque).
func (ds *docState) topOrigin() string {
	t := ds.top()
	if t == nil || t.org.IsOpaque() {
		return ""
	}
	return canonPermOrigin(t.org.Serialize())
}

// secureContextChain reports whether ds and every ancestor are secure
// contexts with non-opaque origins (HTML "secure context" for windows).
func (ds *docState) secureContextChain() bool {
	for d, i := ds, 0; d != nil; d, i = d.parent, i+1 {
		if i > maxPPDepth || d.org.IsOpaque() {
			return false
		}
		u, err := url.Parse(d.org.Serialize())
		if err != nil || !netload.IsPotentiallyTrustworthy(u) {
			return false
		}
	}
	return true
}

// captureGate checks requester binding for capture of feature f: current
// document, non-opaque origin, secure context chain, Permissions Policy.
// It returns the DOMException message on failure.
func (ds *docState) captureGate(f permFeature) (string, bool) {
	switch {
	case ds == nil || !ds.current() || ds.unloading:
		return "The document is not fully active.", false
	case ds.org.IsOpaque() || !ds.secureContextChain():
		return "Permission denied", false
	case ds.viewSource || ds.ipage != nil || ds.pdf != nil:
		return "Permission denied", false
	case !ds.featureEnabled(f):
		return "Permission denied", false
	}
	return "", true
}

// permState is the Permissions API state of f for ds: granted, denied or
// prompt.
func (ds *docState) permState(f permFeature) string {
	if _, ok := ds.captureGate(f); !ok {
		return "denied"
	}
	if f == featDisplayCapture {
		return "prompt" // never remembered
	}
	top := ds.topOrigin()
	if top == "" {
		return "denied"
	}
	ps := ds.p.prefStore()
	switch MediaPermission(ps, top, f.String()) {
	case profile.ToggleAllow:
		return "granted"
	case profile.ToggleBlock:
		return "denied"
	}
	if ds.p.capt.sessionGranted(ds, f) {
		return "granted"
	}
	if embargoed(ps, top, f.String()) {
		return "denied"
	}
	return "prompt"
}

// sessionGranted reports an "Allow this time" grant of f to a document of
// the page with ds's top-level origin.
func (c *pageCapture) sessionGranted(ds *docState, f permFeature) bool {
	top := ds.topOrigin()
	for d, dp := range c.docs {
		if dp.granted[f] && d.current() && d.topOrigin() == top {
			return true
		}
	}
	return false
}

// rateLimited records a prompt for dp and reports whether it exceeds the
// per-minute limit.
func (dp *docPerm) rateLimited(now time.Time) bool {
	keep := dp.prompts[:0]
	for _, t := range dp.prompts {
		if now.Sub(t) < time.Minute {
			keep = append(keep, t)
		}
	}
	dp.prompts = keep
	if len(dp.prompts) >= maxPromptsPerMinute {
		return true
	}
	dp.prompts = append(dp.prompts, now)
	return false
}

// newToken returns a random opaque token for the prompt's choices.
func newToken() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// AutoAcceptPermissions is a Config.OnPermissionRequest for temporary
// test profiles only (Chromium's --use-fake-ui-for-media-stream, the
// interop harness): it allows every request with the default devices and
// the first screen (else the first display source), without
// remembering. Never install it for a user's profile.
func AutoAcceptPermissions(r PermissionRequest, decide func(PermissionDecision)) {
	d := PermissionDecision{Allow: true, ShareAudio: r.DisplayAudio}
	if len(r.Displays) > 0 {
		// Chromium's fake UI shares a screen (the fake one with fake
		// devices); "this tab" only when no screen is offered (a headless
		// page paints no frames to capture)
		d.DisplaySource = r.Displays[0].Token
		for _, x := range r.Displays {
			if x.Kind == "monitor" {
				d.DisplaySource = x.Token
				break
			}
		}
	} else if r.SystemPicker {
		d.DisplaySource = SystemPickerToken
	}
	decide(d)
}
