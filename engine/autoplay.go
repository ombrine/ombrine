package engine

import (
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"sync/atomic"

	"browser/dom"
	"browser/internal/i18n"
	"browser/profile"
	"browser/webapi"
)

// Autoplay setting (as Firefox's): a global setting plus per-site
// exceptions, applied by top-level site (frames follow their page's
// setting, and the "autoplay" permissions-policy feature still gates
// cross-origin frames, media.go HasStickyActivation).
//
//   - Allow: media and AudioContext start with sound without a user
//     gesture (Chromium's no-user-gesture-required).
//   - Standard: Chromium's autoplay policy (muted video may autoplay;
//     sound needs sticky user activation).
//   - Block audio: muted video may autoplay; sound needs a direct gesture
//     (the element's controls, or play() / resume() while the frame has
//     transient activation). An earlier click elsewhere does not count.
//   - Block audio and video (the default): the autoplay attribute is
//     ignored (the poster or first frame loads, as with preload=metadata,
//     and the default controls are shown so a click plays the video);
//     play() needs a direct gesture, even muted.
//
// In both block modes MediaStream playback (video calls) stays exempt
// while the page captures, or while its top-level origin has camera or
// microphone permission (saved, or allowed this time), as in Firefox;
// AudioContext likewise.
//
// Storage: the global setting is the "autoplay" prefs section, the
// exceptions the "autoplaySites" section (profile.PrefStore extras).
// Neither is a private-local section, so a private window starts from
// the regular profile's setting and an exception set from a private
// window's site information stays in its in-memory prefs
// (profile/privatelink.go). Pages without a profile, and processes that
// call ForceAutoplayMode (test harnesses, headless output), use their
// own mode. A page reads the setting once per top-level document: a
// change applies from the next navigation or reload.

// AutoplayMode is an autoplay setting.
type AutoplayMode string

const (
	AutoplayUnset      AutoplayMode = ""            // per site: use the global setting
	AutoplayAllow      AutoplayMode = "allow"       // audio and video without a gesture
	AutoplayStandard   AutoplayMode = "standard"    // Chromium's policy
	AutoplayBlockAudio AutoplayMode = "block-audio" // muted video only
	AutoplayBlockAll   AutoplayMode = "block"       // no autoplay
)

// DefaultAutoplayMode is the global setting until the user chooses one.
const DefaultAutoplayMode = AutoplayBlockAll

// AutoplayModes lists the settable modes, most permissive first.
var AutoplayModes = []AutoplayMode{AutoplayAllow, AutoplayStandard, AutoplayBlockAudio, AutoplayBlockAll}

const (
	autoplayKey      = "autoplay"
	autoplaySitesKey = "autoplaySites"
	maxAutoplaySites = 2000
)

func validAutoplayMode(m AutoplayMode) bool {
	switch m {
	case AutoplayAllow, AutoplayStandard, AutoplayBlockAudio, AutoplayBlockAll:
		return true
	}
	return false
}

// AutoplayModeLabel is the UI name of a mode.
func AutoplayModeLabel(m AutoplayMode) string {
	switch m {
	case AutoplayAllow:
		return i18n.T("autoplay.allow", "Allow audio and video")
	case AutoplayStandard:
		return i18n.T("autoplay.standard", "Limit sound until you interact with the page")
	case AutoplayBlockAudio:
		return i18n.T("autoplay.block_audio", "Block audio")
	case AutoplayBlockAll:
		return i18n.T("autoplay.block_all", "Block audio and video")
	}
	return ""
}

// autoplayForced is the mode ForceAutoplayMode set ("" none).
var autoplayForced atomic.Value // AutoplayMode

// ForceAutoplayMode makes every page of the process use m, whatever the
// profile's setting (AutoplayUnset lifts it). Test harnesses and headless
// output use AutoplayStandard, so their results match Chromium's.
func ForceAutoplayMode(m AutoplayMode) {
	if m != AutoplayUnset && !validAutoplayMode(m) {
		return
	}
	autoplayForced.Store(m)
}

func forcedAutoplayMode() AutoplayMode {
	m, _ := autoplayForced.Load().(AutoplayMode)
	return m
}

// autoplayMu serializes read-modify-write of both sections.
var autoplayMu sync.Mutex

type autoplayGlobal struct {
	Mode AutoplayMode `json:"mode,omitempty"`
}

type autoplaySites struct {
	Sites map[string]autoplaySite `json:"sites,omitempty"`
}

type autoplaySite struct {
	Mode AutoplayMode `json:"mode"`
	At   int64        `json:"at,omitempty"` // unix seconds of the last change (eviction order)
}

// AutoplayGlobalMode returns the global setting of ps (DefaultAutoplayMode
// unless the user chose another; also for ps nil).
func AutoplayGlobalMode(ps *profile.PrefStore) AutoplayMode {
	if ps == nil {
		return DefaultAutoplayMode
	}
	var g autoplayGlobal
	if raw := ps.Extra(autoplayKey); len(raw) > 0 {
		_ = json.Unmarshal(raw, &g)
	}
	if !validAutoplayMode(g.Mode) {
		return DefaultAutoplayMode
	}
	return g.Mode
}

// SetAutoplayGlobalMode stores the global setting.
func SetAutoplayGlobalMode(ps *profile.PrefStore, m AutoplayMode) error {
	if ps == nil {
		return errors.New("engine: no profile")
	}
	if !validAutoplayMode(m) {
		return errors.New("engine: invalid autoplay mode")
	}
	autoplayMu.Lock()
	defer autoplayMu.Unlock()
	if AutoplayGlobalMode(ps) == m {
		return nil
	}
	raw, err := json.Marshal(autoplayGlobal{Mode: m})
	if err != nil {
		return err
	}
	return ps.SetExtra(autoplayKey, raw)
}

func loadAutoplaySites(ps *profile.PrefStore) map[string]autoplaySite {
	var d autoplaySites
	if ps != nil {
		if raw := ps.Extra(autoplaySitesKey); len(raw) > 0 {
			_ = json.Unmarshal(raw, &d)
		}
	}
	out := map[string]autoplaySite{}
	for k, v := range d.Sites {
		if validAutoplayMode(v.Mode) && canonGPUSite(k) == k && k != "file:" && len(out) < maxAutoplaySites {
			out[k] = v
		}
	}
	return out
}

func saveAutoplaySites(ps *profile.PrefStore, sites map[string]autoplaySite) error {
	if len(sites) > maxAutoplaySites { // evict the oldest
		keys := make([]string, 0, len(sites))
		for k := range sites {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if a, b := sites[keys[i]].At, sites[keys[j]].At; a != b {
				return a < b
			}
			return keys[i] < keys[j]
		})
		for _, k := range keys[:len(keys)-maxAutoplaySites] {
			delete(sites, k)
		}
	}
	var raw json.RawMessage
	if len(sites) > 0 {
		var err error
		if raw, err = json.Marshal(autoplaySites{Sites: sites}); err != nil {
			return err
		}
	}
	return ps.SetExtra(autoplaySitesKey, raw)
}

// AutoplaySiteMode returns a site's exception (AutoplayUnset: none).
func AutoplaySiteMode(ps *profile.PrefStore, site string) AutoplayMode {
	s := canonGPUSite(site)
	if s == "" || ps == nil {
		return AutoplayUnset
	}
	return loadAutoplaySites(ps)[s].Mode
}

// SetAutoplaySiteMode stores a site's exception (a profile.SiteKey, URL
// or host name); AutoplayUnset removes it.
func SetAutoplaySiteMode(ps *profile.PrefStore, site string, m AutoplayMode) error {
	s := canonGPUSite(site)
	if s == "" || s == "file:" {
		return errors.New("engine: invalid site")
	}
	if ps == nil {
		return errors.New("engine: no profile")
	}
	if m != AutoplayUnset && !validAutoplayMode(m) {
		return errors.New("engine: invalid autoplay mode")
	}
	autoplayMu.Lock()
	defer autoplayMu.Unlock()
	sites := loadAutoplaySites(ps)
	if sites[s].Mode == m {
		return nil
	}
	if m == AutoplayUnset {
		delete(sites, s)
	} else {
		sites[s] = autoplaySite{Mode: m, At: permNow().Unix()}
	}
	return saveAutoplaySites(ps, sites)
}

// AutoplaySiteSetting is one exception.
type AutoplaySiteSetting struct {
	Site string
	Mode AutoplayMode
}

// AutoplaySites lists the exceptions, sorted by site.
func AutoplaySites(ps *profile.PrefStore) []AutoplaySiteSetting {
	sites := loadAutoplaySites(ps)
	out := make([]AutoplaySiteSetting, 0, len(sites))
	for s, v := range sites {
		out = append(out, AutoplaySiteSetting{Site: s, Mode: v.Mode})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Site < out[j].Site })
	return out
}

// AutoplayModeFor is the mode in force for a top-level site: its
// exception, else the global setting.
func AutoplayModeFor(ps *profile.PrefStore, site string) AutoplayMode {
	if m := AutoplaySiteMode(ps, site); m != AutoplayUnset {
		return m
	}
	return AutoplayGlobalMode(ps)
}

// autoplayMode is the mode of ds's page (loop goroutine), read once per
// top-level document.
func (ds *docState) autoplayMode() AutoplayMode {
	if autoplayNoGesture.Load() || ds.p.cfg.AutoplayWithoutGesture {
		return AutoplayAllow
	}
	if m := forcedAutoplayMode(); m != AutoplayUnset {
		return m
	}
	top := ds.topDoc()
	if !top.autoplayKnown {
		m := AutoplayStandard
		if pr := ds.p.cfg.Profile; pr != nil && top.ipage == nil && !top.viewSource && top.pdf == nil {
			m = AutoplayModeFor(pr.Prefs(), top.jsSite)
		}
		top.autoplay, top.autoplayKnown = m, true
	}
	return top.autoplay
}

// AutoplayPolicy implements webapi.AutoplayPolicyHost.
func (h webHost) AutoplayPolicy() webapi.AutoplayPolicy {
	switch h.ds.autoplayMode() {
	case AutoplayAllow:
		return webapi.AutoplayPolicyAllow
	case AutoplayBlockAudio:
		return webapi.AutoplayPolicyBlockAudio
	case AutoplayBlockAll:
		return webapi.AutoplayPolicyBlockAll
	}
	return webapi.AutoplayPolicyStandard
}

// CapturePermitted implements webapi.AutoplayPolicyHost: the top-level
// origin may use the camera or the microphone (saved, or allowed this
// time in a current document of the page).
func (h webHost) CapturePermitted() bool {
	ds := h.ds
	top := ds.topOrigin()
	if top == "" {
		return false
	}
	ps := ds.p.prefStore()
	if MediaPermission(ps, top, PermissionCamera) == profile.ToggleAllow || MediaPermission(ps, top, PermissionMicrophone) == profile.ToggleAllow {
		return true
	}
	return ds.p.capt.sessionGranted(ds, featCamera) || ds.p.capt.sessionGranted(ds, featMicrophone)
}

// AutoplayBlocked implements webapi.AutoplayPolicyHost: a video whose
// autoplay attribute the setting refused shows the default controls, so
// a click on it plays it (the page's own controls usually expect it to
// play by itself).
func (h webHost) AutoplayBlocked(n *dom.Node) {
	if n == nil || !n.IsHTMLElement("video") {
		return
	}
	u := mediaUIOf(n)
	if u.ctl == 0 {
		u.ctl = 1
		h.ds.p.dirty = true
	}
}
