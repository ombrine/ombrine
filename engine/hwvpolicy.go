package engine

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/video"
	"browser/media/mstream"
	"browser/profile"
	"browser/rtc/pc"
)

// Hardware video policy (owner decision 2026-12-24): hardware and OS
// video decoders and encoders (VA-API, V4L2, Media Foundation,
// VideoToolbox: GPU drivers and OS codecs parsing untrusted video) are
// allowed by default only on the sites that need them most; elsewhere
// the pure-Go decoders (VP8, VP9, AV1) and the Go VP8 encoder run. This
// limits the attack surface while the sandboxed media helper is not
// everywhere yet.
//
//   - Global setting (about:settings "Hardware video", prefs extra
//     section "hwVideo", followed by private windows like other
//     settings): HWVideoOff (never), HWVideoSites (the default: the
//     built-in list and the sites the user allowed) and HWVideoAll.
//     The built-in list (HWVideoBuiltinSites) holds host names; the user
//     can remove any of them (and restore them). BROWSER_HWCODEC
//     (off|hardware|software, read by media/codec/video/hw) overrides
//     everything: when it is set, the per-site policy steps aside and
//     the codec layer applies the variable alone.
//   - Per-site permission "Hardware video" (allow, block, or default),
//     per registrable domain (profile.SiteKey) in the permission prefs
//     (extra section "hwVideoPermissions" of Profile.PermissionPrefs: a
//     container's own; private profiles keep it in memory, so private
//     windows never persist a grant). Allow adds a site, block removes a
//     built-in one and stops the prompt.
//   - Which site counts: the document (frame) whose media element,
//     MediaSource, WebCodecs codec, MediaRecorder or RTCPeerConnection
//     decodes or encodes. An embedded YouTube player on a blog is
//     youtube.com (allowed); the blog's own video is the blog. The
//     built-in list matches the frame's host or a parent domain
//     (meet.google.com does not cover google.com); permissions match
//     the frame's registrable domain. about:blank and srcdoc frames take
//     their creator's site (docState.jsSite, the origin). Internal pages,
//     view-source and the PDF viewer never use platform codecs.
//   - What the page sees is consistent per site (media/support/scope.go):
//     without permission, VP8/VP9/AV1 answers come from the Go decoders,
//     H.264 from a fixed set (so H.264-only pages try to play and the
//     prompt can appear), HEVC is unsupported, WebCodecs, WebRTC and
//     MediaRecorder offer no H.264, and nothing depends on the hardware.
//   - The prompt: when a media element's H.264 (or HEVC) video cannot
//     play on a site without permission, the engine calls
//     Config.OnHWVideoPrompt (the UI shows "This site's video needs
//     hardware decoding. Allow?"): only in HWVideoSites mode without
//     BROWSER_HWCODEC, when the site has no stored decision, a platform
//     decoder for the codec exists, the element was audible or the
//     frame had user activation (muted autoplay ads never prompt), not
//     in text mode, and at most once per site per browser session.
//   - Changes apply to new media sessions: playing media keeps its
//     decoder until reload. A page whose video was refused is reloaded
//     when a change lets that frame use hardware video (after Allow).

// HWVideoMode is the global hardware video setting.
type HWVideoMode string

const (
	HWVideoOff   HWVideoMode = "off"   // never: Go codecs only
	HWVideoSites HWVideoMode = "sites" // built-in list and allowed sites (the default)
	HWVideoAll   HWVideoMode = "all"   // every site
)

const (
	hwvModeKey       = "hwVideo"            // Profile.Prefs extra section (a setting)
	hwvPermKey       = "hwVideoPermissions" // Profile.PermissionPrefs extra section
	maxHWVPermSites  = 400
	maxHWVPrompted   = 4096
	maxHWVPageBlocks = 64
)

// HWVideoBuiltinSites is the built-in list of hosts allowed in
// HWVideoSites mode (each also covers its subdomains): video sites, and
// call services that need hardware or OS H.264 (Teams, Webex) or the
// hardware encoders. The user can remove any of them.
var HWVideoBuiltinSites = []string{
	// video
	"youtube.com", "youtube-nocookie.com", "instagram.com", "facebook.com", "tiktok.com", "twitch.tv",
	"vimeo.com", "dailymotion.com", "x.com", "twitter.com", "reddit.com",
	// calls
	"meet.google.com", "teams.microsoft.com", "teams.live.com", "webex.com", "zoom.us", "discord.com",
	"meet.jit.si", "whereby.com",
}

// hwvEnv reads BROWSER_HWCODEC (tests replace it).
var hwvEnv = func() string { return os.Getenv("BROWSER_HWCODEC") }

// HWVideoEnvOverride reports the BROWSER_HWCODEC value in force
// ("off", "hardware" or "software"); ok is false when it is unset or not
// one of those (as media/codec/video/hw reads it).
func HWVideoEnvOverride() (v string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(hwvEnv())) {
	case "off", "0", "none":
		return "off", true
	case "hardware":
		return "hardware", true
	case "software":
		return "software", true
	}
	return "", false
}

func validHWVideoMode(m HWVideoMode) bool {
	return m == HWVideoOff || m == HWVideoSites || m == HWVideoAll
}

type hwvSettings struct {
	Mode    HWVideoMode `json:"mode,omitempty"`
	Removed []string    `json:"removed,omitempty"` // built-in hosts the user removed
}

// hwvMem holds the state of pages without a profile (process lifetime).
var hwvMem struct {
	mu   sync.Mutex
	set  hwvSettings
	perm gpuPermData
}

// hwvSetMu serializes read-modify-write of the global setting.
var hwvSetMu sync.Mutex

func loadHWVSettings(ps *profile.PrefStore) hwvSettings {
	var d hwvSettings
	if ps == nil {
		hwvMem.mu.Lock()
		d = hwvMem.set
		d.Removed = slices.Clone(d.Removed)
		hwvMem.mu.Unlock()
	} else if raw := ps.Extra(hwvModeKey); len(raw) > 0 {
		_ = json.Unmarshal(raw, &d)
	}
	if !validHWVideoMode(d.Mode) {
		d.Mode = HWVideoSites
	}
	var rm []string
	for _, h := range d.Removed {
		if slices.Contains(HWVideoBuiltinSites, h) && !slices.Contains(rm, h) {
			rm = append(rm, h)
		}
	}
	d.Removed = rm
	return d
}

func saveHWVSettings(ps *profile.PrefStore, d hwvSettings) error {
	if ps == nil {
		hwvMem.mu.Lock()
		hwvMem.set = d
		hwvMem.mu.Unlock()
		return nil
	}
	var raw json.RawMessage
	if d.Mode != HWVideoSites || len(d.Removed) > 0 {
		sort.Strings(d.Removed)
		var err error
		if raw, err = json.Marshal(d); err != nil {
			return err
		}
	}
	return ps.SetExtra(hwvModeKey, raw)
}

// HWVideoModeOf returns the stored global setting of ps (HWVideoSites
// unless the user chose another), ignoring BROWSER_HWCODEC. ps nil: the
// in-memory setting of pages without a profile.
func HWVideoModeOf(ps *profile.PrefStore) HWVideoMode { return loadHWVSettings(ps).Mode }

// SetHWVideoMode stores the global setting (new media sessions follow
// it; pages whose video was refused are reloaded if it now plays).
func SetHWVideoMode(ps *profile.PrefStore, m HWVideoMode) error {
	if !validHWVideoMode(m) {
		return errors.New("engine: invalid hardware video mode")
	}
	hwvSetMu.Lock()
	d := loadHWVSettings(ps)
	changed := d.Mode != m
	d.Mode = m
	err := saveHWVSettings(ps, d)
	hwvSetMu.Unlock()
	if err == nil && changed {
		hwvPolicyChanged()
	}
	return err
}

// HWVideoBuiltinState is one built-in site and whether it is active.
type HWVideoBuiltinState struct {
	Host   string
	Active bool // false: removed by the user
}

// HWVideoBuiltins lists the built-in sites with their state, in list
// order.
func HWVideoBuiltins(ps *profile.PrefStore) []HWVideoBuiltinState {
	d := loadHWVSettings(ps)
	out := make([]HWVideoBuiltinState, 0, len(HWVideoBuiltinSites))
	for _, h := range HWVideoBuiltinSites {
		out = append(out, HWVideoBuiltinState{Host: h, Active: !slices.Contains(d.Removed, h)})
	}
	return out
}

// SetHWVideoBuiltin removes (active false) or restores a built-in site.
func SetHWVideoBuiltin(ps *profile.PrefStore, host string, active bool) error {
	if !slices.Contains(HWVideoBuiltinSites, host) {
		return errors.New("engine: not a built-in hardware video site")
	}
	hwvSetMu.Lock()
	d := loadHWVSettings(ps)
	had := slices.Contains(d.Removed, host)
	switch {
	case active && had:
		d.Removed = slices.DeleteFunc(d.Removed, func(h string) bool { return h == host })
	case !active && !had:
		d.Removed = append(d.Removed, host)
	default:
		hwvSetMu.Unlock()
		return nil
	}
	err := saveHWVSettings(ps, d)
	hwvSetMu.Unlock()
	if err == nil {
		hwvPolicyChanged()
	}
	return err
}

// RestoreHWVideoBuiltins puts every built-in site back on the list.
func RestoreHWVideoBuiltins(ps *profile.PrefStore) error {
	hwvSetMu.Lock()
	d := loadHWVSettings(ps)
	had := len(d.Removed) > 0
	d.Removed = nil
	err := saveHWVSettings(ps, d)
	hwvSetMu.Unlock()
	if err == nil && had {
		hwvPolicyChanged()
	}
	return err
}

// ---------------------------------------------------------------------------
// Per-site permission (the same record format as the GPU permission)

var hwvPermMu sync.Mutex

func loadHWVPermLocked(ps *profile.PrefStore) gpuPermData {
	var d gpuPermData
	if ps == nil {
		d = hwvMem.perm
	} else if raw := ps.Extra(hwvPermKey); len(raw) > 0 {
		_ = json.Unmarshal(raw, &d)
	}
	out := gpuPermData{}
	for k, v := range d.Sites {
		v.Value = validToggle(v.Value)
		if v.Value == "" || canonGPUSite(k) != k || len(out.Sites) >= maxHWVPermSites {
			continue
		}
		if out.Sites == nil {
			out.Sites = map[string]gpuPermRecord{}
		}
		out.Sites[k] = v
	}
	return out
}

func saveHWVPermLocked(ps *profile.PrefStore, d gpuPermData) error {
	if len(d.Sites) > maxHWVPermSites { // evict the oldest
		keys := make([]string, 0, len(d.Sites))
		for k := range d.Sites {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if a, b := d.Sites[keys[i]].At, d.Sites[keys[j]].At; a != b {
				return a < b
			}
			return keys[i] < keys[j]
		})
		for _, k := range keys[:len(keys)-maxHWVPermSites] {
			delete(d.Sites, k)
		}
	}
	if ps == nil {
		hwvMem.perm = d
		return nil
	}
	var raw json.RawMessage
	if len(d.Sites) > 0 {
		var err error
		if raw, err = json.Marshal(d); err != nil {
			return err
		}
	}
	return ps.SetExtra(hwvPermKey, raw)
}

func readHWVPerm(ps *profile.PrefStore) gpuPermData {
	hwvPermMu.Lock()
	defer hwvPermMu.Unlock()
	if ps == nil {
		hwvMem.mu.Lock()
		defer hwvMem.mu.Unlock()
	}
	return loadHWVPermLocked(ps)
}

// HWVideoPermission returns a site's stored "Hardware video" decision
// (a profile.SiteKey): allow, block or the default (unset).
func HWVideoPermission(ps *profile.PrefStore, site string) profile.Toggle {
	s := canonGPUSite(site)
	if s == "" {
		return profile.ToggleDefault
	}
	return readHWVPerm(ps).Sites[s].Value
}

// SetHWVideoPermission stores a site's decision ("" forgets it).
func SetHWVideoPermission(ps *profile.PrefStore, site string, v profile.Toggle) error {
	s := canonGPUSite(site)
	if s == "" {
		return errors.New("engine: invalid site")
	}
	v = validToggle(v)
	changed := false
	err := func() error {
		hwvPermMu.Lock()
		defer hwvPermMu.Unlock()
		if ps == nil {
			hwvMem.mu.Lock()
			defer hwvMem.mu.Unlock()
		}
		d := loadHWVPermLocked(ps)
		changed = d.Sites[s].Value != v
		if !changed {
			return nil
		}
		if v == "" {
			delete(d.Sites, s)
		} else {
			if d.Sites == nil {
				d.Sites = map[string]gpuPermRecord{}
			}
			d.Sites[s] = gpuPermRecord{Value: v, At: permNow().Unix()}
		}
		return saveHWVPermLocked(ps, d)
	}()
	if err == nil && changed {
		hwvPolicyChanged()
	}
	return err
}

// ClearHWVideoPermissions forgets the decision of site ("" = of every
// site).
func ClearHWVideoPermissions(ps *profile.PrefStore, site string) error {
	if site != "" {
		return SetHWVideoPermission(ps, site, profile.ToggleDefault)
	}
	hwvPermMu.Lock()
	if ps == nil {
		hwvMem.mu.Lock()
	}
	had := len(loadHWVPermLocked(ps).Sites) > 0
	err := saveHWVPermLocked(ps, gpuPermData{})
	if ps == nil {
		hwvMem.mu.Unlock()
	}
	hwvPermMu.Unlock()
	if err == nil && had {
		hwvPolicyChanged()
	}
	return err
}

// HWVideoPermissionSites lists the sites with a stored decision, sorted.
func HWVideoPermissionSites(ps *profile.PrefStore) []GPUSiteSetting {
	d := readHWVPerm(ps)
	out := make([]GPUSiteSetting, 0, len(d.Sites))
	for s, r := range d.Sites {
		out = append(out, GPUSiteSetting{Site: s, Value: r.Value})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Site < out[j].Site })
	return out
}

// ---------------------------------------------------------------------------
// Decision

// hwvBuiltinMatch reports whether host is a built-in site (or a
// subdomain of one) that the user did not remove.
func hwvBuiltinMatch(host string, removed []string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" {
		return false
	}
	for _, e := range HWVideoBuiltinSites {
		if (host == e || strings.HasSuffix(host, "."+e)) && !slices.Contains(removed, e) {
			return true
		}
	}
	return false
}

// hwvDecide is the policy for a document whose host is host and site
// (registrable domain) site, under mode with the site's permission perm
// and whether the host is on the built-in list.
func hwvDecide(mode HWVideoMode, perm profile.Toggle, builtin bool) bool {
	switch mode {
	case HWVideoAll:
		return true
	case HWVideoSites:
		return perm == profile.ToggleAllow || (perm == profile.ToggleDefault && builtin)
	}
	return false
}

// hwvAllowed decides for a document's host and site with the global
// setting in global and the permissions in perms (any goroutine).
func hwvAllowed(global, perms *profile.PrefStore, host, site string) bool {
	if _, ok := HWVideoEnvOverride(); ok {
		return true // BROWSER_HWCODEC alone decides (media/codec/video/hw)
	}
	set := loadHWVSettings(global)
	switch set.Mode {
	case HWVideoOff:
		return false
	case HWVideoAll:
		return true
	}
	if !gpuSiteOK(site) {
		return false
	}
	return hwvDecide(set.Mode, HWVideoPermission(perms, site), hwvBuiltinMatch(host, set.Removed))
}

// HWVideoAllowedForURL is the decision for a top-level document at raw
// (the UI's site information); global holds the setting, perms the
// permissions (a tab's PermissionPrefs).
func HWVideoAllowedForURL(global, perms *profile.PrefStore, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return hwvAllowed(global, perms, u.Hostname(), profile.SiteKey(u))
}

// HWVideoBuiltinHost reports whether a host is covered by an active
// built-in entry (the UI's "on the built-in list" hint).
func HWVideoBuiltinHost(global *profile.PrefStore, host string) bool {
	return hwvBuiltinMatch(host, loadHWVSettings(global).Removed)
}

// hwvHost is the host name the built-in list is matched against: the
// document's URL host for http(s), else its origin's (about:blank,
// srcdoc and blob: documents of an http(s) origin).
func (ds *docState) hwvHost() string {
	if u := ds.url; u != nil && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) {
		return strings.ToLower(u.Hostname())
	}
	if !ds.org.IsOpaque() && (ds.org.Scheme() == "http" || ds.org.Scheme() == "https") {
		return strings.ToLower(ds.org.Host())
	}
	return ""
}

func (ds *docState) hwvInternal() bool { return ds.ipage != nil || ds.viewSource || ds.pdf != nil }

// hwVideoAllowed decides for ds (loop goroutine).
func (ds *docState) hwVideoAllowed() bool {
	if ds == nil || ds.p == nil || ds.hwvInternal() {
		return false
	}
	return hwvAllowed(ds.p.gpuGlobalPrefs(), ds.p.prefStore(), ds.hwvHost(), ds.jsSite)
}

// HardwareVideoAllowed implements webapi.HWVideoPolicy.
func (h webHost) HardwareVideoAllowed() bool {
	ds := h.ds
	v := ds.hwVideoAllowed()
	if ds != nil && ds.p != nil {
		ds.p.hwv.top.Store(ds.topDoc())
	}
	return v
}

// HWVideoPrompt is the "needs hardware decoding" prompt for the UI
// (Config.OnHWVideoPrompt).
type HWVideoPrompt struct {
	// Site is the frame's registrable domain the permission would be
	// stored for; TopSite the top-level document's (the UI drops the
	// prompt when the tab leaves it).
	Site, TopSite string
	Codec         string // canonical codec name (media.CodecH264, ...)
}

// pageHWV is a page's hardware video state.
type pageHWV struct {
	top     atomic.Pointer[docState] // top-level document of the last ask (any goroutine; UsesHWVideo)
	blocked map[*docState]bool       // documents whose video was refused (loop goroutine)
	tracked bool                     // in hwvPages
}

// hwvPrompted are the sites prompted in this browser session.
var hwvPrompted struct {
	mu sync.Mutex
	m  map[string]bool
}

// hwvPlatformDecodes reports whether a platform decoder exists for codec
// (only the hardware/OS backends register H.264 and HEVC; tests replace
// it).
var hwvPlatformDecodes = func(codec string) bool {
	return (codec == media.CodecH264 || codec == media.CodecHEVC) && video.Supported(codec)
}

// HardwareVideoNeeded implements webapi.HWVideoPolicy: a media element's
// video could not play without hardware video (loop goroutine).
func (h webHost) HardwareVideoNeeded(codec string, audible bool) {
	ds := h.ds
	if ds == nil || ds.p == nil || ds.hwvInternal() || ds.hwVideoAllowed() {
		return
	}
	p := ds.p
	p.hwvNoteBlocked(ds)
	if p.cfg.OnHWVideoPrompt == nil || p.cfg.TextMode {
		return
	}
	site := ds.jsSite
	if _, env := HWVideoEnvOverride(); env || !gpuSiteOK(site) || HWVideoModeOf(p.gpuGlobalPrefs()) != HWVideoSites {
		return
	}
	if HWVideoPermission(p.prefStore(), site) != profile.ToggleDefault || !hwvPlatformDecodes(codec) {
		return
	}
	if !audible && !ds.stickyActivation && !ds.stickyBeforeNav {
		return // muted autoplay (ads, previews) never prompts
	}
	hwvPrompted.mu.Lock()
	if hwvPrompted.m[site] || len(hwvPrompted.m) >= maxHWVPrompted {
		hwvPrompted.mu.Unlock()
		return
	}
	if hwvPrompted.m == nil {
		hwvPrompted.m = map[string]bool{}
	}
	hwvPrompted.m[site] = true
	hwvPrompted.mu.Unlock()
	fn := p.cfg.OnHWVideoPrompt
	ev := HWVideoPrompt{Site: site, TopSite: ds.topDoc().jsSite, Codec: codec}
	p.safely("hardware video prompt", func() { fn(ev) })
}

// hwvPages are the pages with refused video, rechecked on a change.
var hwvPages struct {
	mu sync.Mutex
	m  map[*Page]struct{}
}

// hwvNoteBlocked remembers that ds's video was refused (loop goroutine).
func (p *Page) hwvNoteBlocked(ds *docState) {
	h := &p.hwv
	if h.blocked == nil {
		h.blocked = map[*docState]bool{}
	}
	if len(h.blocked) >= maxHWVPageBlocks {
		for d := range h.blocked {
			if !d.current() {
				delete(h.blocked, d)
			}
		}
	}
	if len(h.blocked) < maxHWVPageBlocks {
		h.blocked[ds] = true
	}
	if !h.tracked {
		h.tracked = true
		hwvPages.mu.Lock()
		if hwvPages.m == nil {
			hwvPages.m = map[*Page]struct{}{}
		}
		hwvPages.m[p] = struct{}{}
		hwvPages.mu.Unlock()
	}
}

// hwvDocGone forgets a destroyed document (doc.go destroy; as
// gpuDocGone: the map and the pointer kept it reachable).
func (p *Page) hwvDocGone(ds *docState) {
	delete(p.hwv.blocked, ds)
	p.hwv.top.CompareAndSwap(ds, nil)
}

// untrackHWVPage forgets p (Close).
func untrackHWVPage(p *Page) {
	hwvPages.mu.Lock()
	delete(hwvPages.m, p)
	hwvPages.mu.Unlock()
}

// hwvPolicyChanged rechecks the pages whose video was refused.
func hwvPolicyChanged() {
	hwvPages.mu.Lock()
	pages := make([]*Page, 0, len(hwvPages.m))
	for p := range hwvPages.m {
		pages = append(pages, p)
	}
	hwvPages.mu.Unlock()
	for _, p := range pages {
		if !p.post("hwvideo", p.hwvRecheck) {
			untrackHWVPage(p) // closed
		}
	}
}

// hwvReload reloads the page (tests replace it).
var hwvReload = func(p *Page) { p.reload() }

// hwvRecheck reloads p when a current document whose video was refused
// may now use hardware video (loop goroutine).
func (p *Page) hwvRecheck() {
	h := &p.hwv
	reload := false
	for ds := range h.blocked {
		if !ds.current() {
			delete(h.blocked, ds)
			continue
		}
		if ds.hwVideoAllowed() {
			reload = true
		}
	}
	if reload {
		clear(h.blocked)
		hwvReload(p)
	}
}

// UsesHWVideo reports whether the page's current top-level document (or
// one of its frames) asked about or used video codecs (any goroutine;
// the site-info popup shows the hardware video permission then).
func (p *Page) UsesHWVideo() bool {
	t := p.hwv.top.Load()
	return t != nil && t == p.running.Load()
}

// ---------------------------------------------------------------------------
// WebRTC

// hwvRTCProbe returns the codec probe and NoPlatformVideo hook of a
// document's peer connections: on a site without hardware video, H.264
// and HEVC are neither offered nor accepted (they have no Go codec) and
// VP8/VP9/AV1 decode in Go. Evaluated at each call (any goroutine), so a
// changed setting applies to the next negotiation.
func (ds *docState) hwvRTCProbe() (pc.CodecProbe, func() bool) {
	if ds == nil || ds.p == nil {
		return nil, nil
	}
	global, perms, host, site, internal := ds.p.gpuGlobalPrefs(), ds.p.prefStore(), ds.hwvHost(), ds.jsSite, ds.hwvInternal()
	allowed := func() bool { return !internal && hwvAllowed(global, perms, host, site) }
	probe := func(kind mstream.Kind, send bool) []string {
		names := hwvRegistryCodecs(kind, send)
		if kind != mstream.Video || allowed() {
			return names
		}
		return slices.DeleteFunc(names, func(n string) bool {
			n = strings.ToLower(n)
			return n == media.CodecH264 || n == media.CodecHEVC
		})
	}
	return probe, func() bool { return !allowed() }
}

// hwvRegistryCodecs is rtc/pc's default probe: the codec registries
// (tests replace it).
var hwvRegistryCodecs = func(kind mstream.Kind, send bool) []string {
	switch kind {
	case mstream.Audio:
		if send {
			return audio.EncoderCodecs()
		}
		return audio.Codecs()
	case mstream.Video:
		if send {
			return video.EncoderCodecs()
		}
		return video.Codecs()
	}
	return nil
}
