package engine

import (
	htmltemplate "html/template"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"

	"browser/internal/i18n"
	"browser/netload"
	"browser/profile"
	"browser/rtc"
	"browser/rtc/mdns"
	"browser/rtc/pc"
)

// WebRTC wiring for pages (webapi.RTCHost) and the about:settings section
// "Camera, microphone and WebRTC". Owner: PERM-UI (videoconferencing
// design, seat 14).
//
// Exposure (design b' "Exposure", decisions D3 and D5): RTCPeerConnection
// exists only while the WebRTC pref is on (on by default since the owner
// decision of 2026-12-24; the about:settings switch turns it off), only in
// documents with a non-opaque origin,
// and only in secure contexts unless the user allowed insecure ones
// (rtc.Prefs.AllowInsecureContexts, Chromium's behaviour). The network
// layer (rtc.Net) is installed by the embedder with SetRTCNet; without one
// the globals stay hidden.

var rtcGlobal struct {
	mu       sync.Mutex
	net      rtc.Net
	defaults rtc.Prefs // pages without a profile
	budget   *rtc.Budget
	mdns     *mdns.Conn // process-wide responder, opened with the first exposed Env
	override *bool      // -webrtc / -no-webrtc: Enabled for this process
}

func init() { rtcGlobal.defaults = rtc.DefaultPrefs() }

// SetRTCNet installs the real network for peer connections (nil hides
// RTCPeerConnection again).
func SetRTCNet(n rtc.Net) {
	rtcGlobal.mu.Lock()
	rtcGlobal.net = n
	old := rtcGlobal.mdns
	rtcGlobal.mdns = nil
	rtcGlobal.mu.Unlock()
	if old != nil {
		old.Close()
	}
}

// SetDefaultRTCPrefs sets the WebRTC prefs of pages without a profile
// (headless tools, tests, demos).
func SetDefaultRTCPrefs(p rtc.Prefs) {
	rtcGlobal.mu.Lock()
	rtcGlobal.defaults = p
	rtcGlobal.mu.Unlock()
}

// SetRTCEnabledOverride turns WebRTC on or off for every page, profile or
// not, for this process (the -webrtc and -no-webrtc command-line flags),
// whatever the about:settings switch says; the other WebRTC settings
// (IP handling, proxy, insecure contexts) still come from the profile.
// nil removes the override.
func SetRTCEnabledOverride(on *bool) {
	rtcGlobal.mu.Lock()
	rtcGlobal.override = on
	rtcGlobal.mu.Unlock()
}

// rtcPrefs returns the page's WebRTC prefs.
func (p *Page) rtcPrefs() rtc.Prefs {
	rtcGlobal.mu.Lock()
	o, r := rtcGlobal.override, rtcGlobal.defaults
	rtcGlobal.mu.Unlock()
	if prof := p.cfg.Profile; prof != nil { // a setting: the profile's prefs, not the permission store
		r = rtc.ParsePrefs(prof.Prefs().Extra(rtc.PrefsKey))
	}
	if o != nil {
		r.Enabled = *o
	}
	return r
}

func processRTCBudget() *rtc.Budget {
	rtcGlobal.mu.Lock()
	defer rtcGlobal.mu.Unlock()
	if rtcGlobal.budget == nil {
		rtcGlobal.budget = rtc.NewBudget(nil, rtc.ProcessCaps(rtc.DefaultLimits()))
	}
	return rtcGlobal.budget
}

// rtcBudget is the page level of the WebRTC resource budget.
func (c *pageCapture) rtcBudget() *rtc.Budget {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.budget == nil {
		c.budget = rtc.NewBudget(processRTCBudget(), rtc.PageCaps(rtc.DefaultLimits()))
	}
	return c.budget
}

// RTCEnv implements webapi.RTCHost: the environment of the document's
// peer connections, nil when it may not use WebRTC.
func (h webHost) RTCEnv() *pc.Env {
	ds := h.ds
	// webapi asks while the window is created, before the document is
	// installed as current (Page.install), so only unloaded documents
	// are refused here.
	if ds == nil || ds.unloaded || ds.org.IsOpaque() || ds.ipage != nil || ds.viewSource || ds.pdf != nil {
		return nil
	}
	p := ds.p
	prefs := p.rtcPrefs()
	if !prefs.Enabled {
		return nil
	}
	if !prefs.AllowInsecureContexts && !ds.secureContextChain() {
		return nil
	}
	rtcGlobal.mu.Lock()
	n := rtcGlobal.net
	rtcGlobal.mu.Unlock()
	if n == nil {
		return nil
	}
	md := rtcMDNS(n)
	top := ds.topOrigin()
	topDoc := ds.top()
	ps := p.prefStore()
	docSpace := ds.addrSpace
	var topURL *url.URL
	if topDoc != nil && topDoc.url != nil {
		u := *topDoc.url
		topURL = &u
	}
	c := &p.capt
	policy := func() rtc.Policy {
		prefs := p.rtcPrefs()
		hasCap := MediaPermission(ps, top, PermissionCamera) == profile.ToggleAllow ||
			MediaPermission(ps, top, PermissionMicrophone) == profile.ToggleAllow || c.docGranted(topDoc)
		pol := prefs.BasePolicy(hasCap, proxied(topURL))
		pol.AllowLoopback = docSpace == netload.AddressLoopback
		pol.Block = func(host string, port uint16, kind string) bool { return rtcBlocked(docSpace, host, port, kind) }
		return pol
	}
	codecs, noPlatform := ds.hwvRTCProbe() // hwvpolicy.go: per-site hardware video
	return &pc.Env{
		Codecs:          codecs,
		NoPlatformVideo: noPlatform,
		Net:             n,
		Clock:           rtc.SystemClock,
		Policy:          policy,
		Post:            func(fn func()) { ds.post("networking", fn) },
		Budget:          c.rtcBudget(),
		Limits:          rtc.DefaultLimits(),
		MDNS:            md,
		Audio:           rtcAudioEngine(), // remote audio plays through elements (rtcaudio.go)
	}
}

// rtcMDNS returns the process's mDNS responder for host candidate names
// (nil when n has no multicast). It opens no socket until a name is
// registered, and is created only once a document may use WebRTC.
func rtcMDNS(n rtc.Net) *mdns.Conn {
	rtcGlobal.mu.Lock()
	defer rtcGlobal.mu.Unlock()
	if rtcGlobal.mdns == nil {
		rtcGlobal.mdns, _ = mdns.Open(n, mdns.LimitsFrom(rtc.DefaultLimits()))
	}
	return rtcGlobal.mdns
}

// proxied reports whether requests to u go through a proxy (the loader
// uses the environment's proxy settings).
func proxied(u *url.URL) bool {
	if u == nil {
		return false
	}
	pu, err := http.ProxyFromEnvironment(&http.Request{URL: u})
	return err == nil && pu != nil
}

// rtcBlocked is the destination policy for ICE servers and candidates
// (design b' "Network policy"): port 0, Fetch bad ports for servers, cloud
// metadata addresses, and private or loopback servers named by a public
// document are refused; loopback candidates only for loopback documents.
// Host names are checked again on the resolved address by rtc/ice.
func rtcBlocked(doc netload.AddressSpace, host string, port uint16, kind string) bool {
	if port == 0 {
		return true
	}
	server := kind == "stun" || kind == "turn"
	if server && netload.IsBadPort(int(port)) {
		return true
	}
	h := strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	ip, err := netip.ParseAddr(h)
	if err != nil {
		if strings.EqualFold(h, "localhost") || strings.HasSuffix(strings.ToLower(h), ".localhost") {
			return doc != netload.AddressLoopback
		}
		return false // names: checked on the resolved address
	}
	if netload.IsCloudMetadataIP(ip) {
		return true
	}
	sp := netload.ClassifyIP(ip)
	switch {
	case sp == netload.AddressLoopback:
		return doc != netload.AddressLoopback
	case server && sp == netload.AddressPrivate:
		return doc == netload.AddressPublic || doc == netload.AddressUnknown
	}
	return false
}

// docGranted reports an active "Allow this time" camera or microphone
// grant for top's document tree (goroutine-safe).
func (c *pageCapture) docGranted(top *docState) bool {
	if top == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.grantDocs[top]
}

// syncGrantDocs refreshes the goroutine-safe set of top-level documents
// holding an active "Allow this time" camera or microphone grant.
// Called on the event loop whenever dp.granted or c.docs changes.
func (c *pageCapture) syncGrantDocs() {
	var m map[*docState]bool
	for d, dp := range c.docs {
		if dp.granted[featCamera] || dp.granted[featMicrophone] {
			if top := d.top(); top != nil && !top.unloaded {
				if m == nil {
					m = map[*docState]bool{}
				}
				m[top] = true
			}
		}
	}
	c.mu.Lock()
	c.grantDocs = m
	c.mu.Unlock()
}

// ---------------------------------------------------------------------------
// about:settings: "Camera, microphone and WebRTC"

const permSettingsTmpl = `
{{define "s-media"}}
<form action="about:settings" method="get" data-apply="change" id="media-rtc">{{.C.Hidden}}<input type="hidden" name="op" value="rtc">
<div class="opt"><span class="lab">{{T "settings.media.rtc" "Real-time communication (WebRTC)"}}<div class="desc">{{T "settings.media.rtc_desc" "Lets sites make video calls and use your camera, microphone and screen when you allow it."}}</div></span><input type="checkbox" name="enabled"{{if .R.Enabled}} checked{{end}}></div>
<div class="opt"><span class="lab">{{T "settings.media.iph" "Network addresses used for calls"}}<div class="desc">{{T "settings.media.iph_desc" "Which of your network addresses a call may use. “Default” uses all of them only on sites you allowed to use your camera or microphone."}}</div></span><select name="iph">{{range .IPH}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
<div class="opt"><span class="lab">{{T "settings.media.insecure" "Allow calls on insecure (HTTP) pages"}}<div class="desc">{{T "settings.media.insecure_desc" "As in Chrome. Off: only HTTPS pages and localhost can make calls."}}</div></span><input type="checkbox" name="insecure"{{if .R.AllowInsecureContexts}} checked{{end}}></div>
<div class="opt"><span class="lab">{{T "settings.media.directudp" "Send calls directly when a proxy is set"}}<div class="desc">{{T "settings.media.directudp_desc" "Off: with a proxy, calls go only through relay servers reached via the proxy, so your address is not revealed."}}</div></span><input type="checkbox" name="directudp"{{if .R.DirectUDPWithProxy}} checked{{end}}></div>
</form>
<h3 class="sub">{{T "settings.media.cam_mic" "Camera and microphone"}}</h3>
{{if not .Sites}}<p class="note">{{T "settings.media.none" "No site has a saved camera or microphone permission. Sites ask when they want to use them."}}</p>{{else}}
{{range .Sites}}<form action="about:settings" method="get" data-apply="change" class="sgrid" id="media-{{.ID}}">{{$.C.Hidden}}<input type="hidden" name="op" value="site"><input type="hidden" name="origin" value="{{.Origin}}">
<span class="sname">{{.Origin}}{{if .Embargo}}<div class="desc">{{T "settings.perm.embargo" "Blocked from asking until {date} (prompts were dismissed)" "date" .Embargo}}</div>{{end}}</span>
<label>{{T "settings.media.camera" "Camera"}} <select name="camera"><option value=""{{if eq .Camera ""}} selected{{end}}>{{T "common.ask" "Ask"}}</option><option value="allow"{{if eq .Camera "allow"}} selected{{end}}>{{T "common.allow" "Allow"}}</option><option value="block"{{if eq .Camera "block"}} selected{{end}}>{{T "common.block" "Block"}}</option></select></label>
<label>{{T "settings.media.microphone" "Microphone"}} <select name="microphone"><option value=""{{if eq .Microphone ""}} selected{{end}}>{{T "common.ask" "Ask"}}</option><option value="allow"{{if eq .Microphone "allow"}} selected{{end}}>{{T "common.allow" "Allow"}}</option><option value="block"{{if eq .Microphone "block"}} selected{{end}}>{{T "common.block" "Block"}}</option></select></label>
<button name="do2" value="reset" type="submit" aria-label="{{T "settings.media.reset_label" "Reset the camera and microphone permissions of {site}" "site" .Origin}}">{{T "common.reset" "Reset"}}</button></form>
{{end}}{{end}}
<form action="about:settings" method="get" style="margin-top:12px" id="media-ids">{{.C.Hidden}}<input type="hidden" name="op" value="ids">
<div class="opt"><span class="lab">{{T "settings.media.ids" "Reset device identifiers"}}<div class="desc">{{T "settings.media.ids_desc" "Sites see new IDs for your cameras and microphones (also done when you clear cookies and site data)."}}</div></span><button type="submit">{{T "common.reset" "Reset"}}</button></div></form>
{{end}}`

var permSettingsT = htmltemplate.Must(htmltemplate.New("media").Funcs(i18n.Funcs()).Parse(permSettingsTmpl))

type mediaSiteRow struct {
	ID, Origin, Camera, Microphone, Embargo string
}

type optLV struct {
	V, L string
	Sel  bool
}

func renderMediaSettings(c *SettingsContext) htmltemplate.HTML {
	var ps *profile.PrefStore
	if c.Prefs != nil {
		ps = c.Prefs
	}
	r := rtc.DefaultPrefs()
	if ps != nil {
		r = rtc.ParsePrefs(ps.Extra(rtc.PrefsKey))
	}
	iph := []optLV{
		{rtc.IPHandlingDefault, i18n.T("common.default", "Default"), false},
		{rtc.IPHandlingPublicInterfaceOnly, i18n.T("settings.media.iph_public", "Public address only"), false},
		{rtc.IPHandlingDisableNonProxiedUDP, i18n.T("settings.media.iph_relay", "Relay or proxy only"), false},
	}
	for i := range iph {
		iph[i].Sel = iph[i].V == r.IPHandling
	}
	var rows []mediaSiteRow
	for i, s := range MediaPermissionSites(ps) {
		row := mediaSiteRow{ID: itoa(i), Origin: s.Origin, Camera: string(s.Camera), Microphone: string(s.Microphone)}
		if len(s.Embargoed) > 0 {
			row.Embargo = i18n.Format(i18n.DateTime(s.EmbargoUntil.Local()))
		}
		rows = append(rows, row)
		if len(rows) >= 200 {
			break
		}
	}
	var b strings.Builder
	if err := permSettingsT.ExecuteTemplate(&b, "s-media", map[string]any{"C": c, "R": r, "IPH": iph, "Sites": rows}); err != nil {
		return ""
	}
	return htmltemplate.HTML(b.String())
}

func mediaSettingsAction(c *SettingsContext, f url.Values) string {
	ps := c.Prefs
	if ps == nil {
		return ""
	}
	switch f.Get("op") {
	case "rtc":
		r := rtc.ParsePrefs(ps.Extra(rtc.PrefsKey))
		if on := f.Get("enabled") == "on"; on != r.Enabled || r.EnabledChosen {
			r.Enabled, r.EnabledChosen = on, true // stored only once the switch was used
		}
		r.AllowInsecureContexts = f.Get("insecure") == "on"
		r.DirectUDPWithProxy = f.Get("directudp") == "on"
		if v := f.Get("iph"); v != "" {
			r.IPHandling = v
		}
		return savedMsg(ps.SetExtra(rtc.PrefsKey, r.Marshal()))
	case "site":
		o := canonPermOrigin(f.Get("origin"))
		if o == "" {
			return invalidSiteMsg()
		}
		if f.Get("do2") == "reset" {
			if err := ClearMediaPermissions(ps, o); err != nil {
				return savedMsg(err)
			}
			return i18n.T("settings.media.reset_done", "Reset the camera and microphone permissions of {site}.", "site", o)
		}
		if err := SetMediaPermission(ps, o, PermissionCamera, profile.Toggle(f.Get("camera"))); err != nil {
			return savedMsg(err)
		}
		return savedMsg(SetMediaPermission(ps, o, PermissionMicrophone, profile.Toggle(f.Get("microphone"))))
	case "ids":
		if err := ResetMediaDeviceIDs(ps); err != nil {
			return savedMsg(err)
		}
		return i18n.T("settings.media.ids_done", "Sites will see new device identifiers.")
	}
	return ""
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "media", Title: "Camera, microphone and WebRTC", TitleMsg: i18n.M("settings.section.media", "Camera, microphone and WebRTC"), Group: "Privacy and security", Order: 610,
		Render: renderMediaSettings, Action: mediaSettingsAction})
}
